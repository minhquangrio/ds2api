"""Pure-network Muse driver using Noise XX + Hatch WebSocket RPC (no Chromium)."""

from __future__ import annotations

import asyncio
import base64
from contextlib import asynccontextmanager
from dataclasses import replace
import logging
import os
import time
import uuid
from typing import Any, AsyncIterator, List

try:
    from asyncio import timeout as async_timeout
except ImportError:
    from async_timeout import timeout as async_timeout

from .browser_session import DriverFailure
from .chat_js import CHAT_MODELS, IMAGE_MODELS, VIDEO_MODELS
from .driver_base import DriverEvent, ImageDriverEvent, MuseDriver, VideoDriverEvent
from .image_flow import DEFAULT_IMAGE_TIMEOUT, DEFAULT_MAX_IMAGE_BYTES, media_public_url
from .job_store import STATUS_COMPLETED, STATUS_FAILED, shared_store
from .media_protocol import (
    ImageCompletedEvent,
    ImageItem,
    ImageProgressEvent,
    ImageRequest,
    VideoRequest,
    VideoTask,
)
from .noise_auth import MuseBootstrap, MuseSessionAuth
from .noise_flow import collect_media_refs, stream_chat_deltas
from .noise_media import (
    MuseFilesystem,
    build_chat_items,
    download_media_ref,
    read_image_dimensions,
)
from .noise_transport import CHAT_CAPABILITIES, HatchConnection, NoiseRpcError
from .protocol import (
    AccountInfo,
    ChatCompletedEvent,
    ChatDeltaEvent,
    ChatErrorEvent,
    ChatRequest,
    ProbeResult,
)
from .video_flow import DEFAULT_MAX_VIDEO_BYTES, DEFAULT_VIDEO_TIMEOUT, progress_for

logger = logging.getLogger("muse_worker.noise")
DEFAULT_CHAT_TIMEOUT = float(os.getenv("MUSE_CHAT_TIMEOUT", "120"))


class NoiseMuseDriver(MuseDriver):
    """Chat, image, and video driver over Muse/Hatch Noise RPC without a browser."""

    def __init__(self, blobs=None) -> None:
        self._account_locks: dict[str, asyncio.Lock] = {}
        self._blobs = blobs

    def _device_id_for(self, account: AccountInfo) -> str:
        account_key = (account.account_id or "").strip() or "default"
        return str(uuid.uuid5(uuid.NAMESPACE_URL, f"ds2api-muse:{account_key}"))

    def account_lock(self, account: AccountInfo) -> asyncio.Lock:
        return self._account_locks.setdefault(account.account_id or "default", asyncio.Lock())

    def blobs(self):
        current = getattr(self, "_blobs", None)
        if current is None:
            current = shared_store().blobs
            self._blobs = current
        return current

    async def _wait_daemon_ready(self, conn: HatchConnection, attempts: int = 12) -> None:
        last_exc: Exception | None = None
        for idx in range(attempts):
            try:
                resp = await conn.request("POST", "/api/ping", {}, timeout=10.0)
                if resp.status < 400:
                    return
                if resp.status not in {502, 503, 504}:
                    resp.raise_for_status()
                last_exc = NoiseRpcError(f"Hatch ping returned HTTP {resp.status}", status=resp.status, body=resp.body)
            except NoiseRpcError as exc:
                if exc.rpc_status not in {502, 503, 504}:
                    raise
                last_exc = exc
            if idx + 1 < attempts:
                await asyncio.sleep(0.8)
        if last_exc is not None:
            raise last_exc

    @asynccontextmanager
    async def _hatch(self, account: AccountInfo, *, wake: bool = True):
        auth = MuseSessionAuth(account.cookies, proxy=account.proxy)
        conn: HatchConnection | None = None
        try:
            boot: MuseBootstrap = await auth.bootstrap_hatch(wake=wake, require_assigned=True)
            conn = await HatchConnection.connect(
                boot.websocket_url(), locale=boot.locale, proxy=auth.proxy
            )
            if wake:
                await self._wait_daemon_ready(conn)
            yield auth, boot, conn, MuseFilesystem(conn)
        finally:
            if conn is not None:
                await conn.close()
            await auth.close()

    async def _start_thread(self, conn: HatchConnection, account: AccountInfo, items: List[dict[str, Any]]) -> str:
        session_id = str(uuid.uuid4())
        payload = {
            "items": items,
            "node_id": self._device_id_for(account),
            "capabilities": list(CHAT_CAPABILITIES),
            "session_id": session_id,
        }
        async with async_timeout(30.0):
            async for ack in conn.subscribe("POST", "/chat/stream", payload):
                if isinstance(ack, dict) and ack.get("session_id"):
                    return str(ack["session_id"])
                break
        return session_id

    async def chat_completion(self, request: ChatRequest) -> AsyncIterator[DriverEvent]:
        if request.model not in CHAT_MODELS:
            yield ChatErrorEvent("Muse worker only supports chat models", "unsupported_model", 400)
            return
        async with self.account_lock(request.account):
            try:
                async with async_timeout(DEFAULT_CHAT_TIMEOUT):
                    async with self._hatch(request.account, wake=True) as (auth, _boot, conn, _fs):
                        session_id = await self._start_thread(conn, request.account, build_chat_items([], request.prompt))
                        async for chunk, is_final in stream_chat_deltas(conn, session_id):
                            if is_final:
                                yield ChatCompletedEvent(text=chunk, cookies=auth.cookie_header() or None)
                            else:
                                yield ChatDeltaEvent(text_delta=chunk)
            except DriverFailure as exc:
                yield ChatErrorEvent(str(exc), exc.code, exc.status)
            except TimeoutError:
                yield ChatErrorEvent("Muse generation timed out", "upstream_timeout", 504)
            except asyncio.CancelledError:
                raise
            except Exception as exc:
                logger.warning("Muse noise chat failed (%s)", type(exc).__name__, exc_info=True)
                yield ChatErrorEvent("Muse RPC operation failed", "upstream_error", 502)

    async def image_generation(self, request: ImageRequest) -> AsyncIterator[ImageDriverEvent]:
        async for event in self._run_image(request):
            yield event

    async def image_edit(self, request: ImageRequest) -> AsyncIterator[ImageDriverEvent]:
        if not request.references:
            yield ChatErrorEvent("an image edit needs at least one reference image", "missing_reference", 400)
            return
        async for event in self._run_image(request):
            yield event

    async def _run_image(self, request: ImageRequest) -> AsyncIterator[ImageDriverEvent]:
        if request.model not in IMAGE_MODELS:
            yield ChatErrorEvent("Muse image transport accepts muse-image only", "unsupported_model", 400)
            return
        async with self.account_lock(request.account):
            try:
                async with async_timeout(DEFAULT_IMAGE_TIMEOUT):
                    async with self._hatch(request.account, wake=True) as (auth, boot, conn, fs):
                        items = build_chat_items(request.references, request.prompt)
                        session_id = await self._start_thread(conn, request.account, items)
                        yield ImageProgressEvent(stage="submitted", detail=request.mode)
                        refs = await collect_media_refs(conn, session_id, "image")
                        if not refs:
                            raise DriverFailure("Muse returned no usable image for this request", "media_empty", 502)
                        blobs = self.blobs()
                        results: List[dict[str, Any]] = []
                        for ref in refs[: request.n]:
                            data, mime = await download_media_ref(
                                fs, auth, ref, DEFAULT_MAX_IMAGE_BYTES, gateway_url=boot.gateway_url
                            )
                            w, h = read_image_dimensions(data, ref.width, ref.height)
                            entry = ImageItem(
                                b64_json=base64.b64encode(data).decode("ascii"),
                                content_type=mime,
                                width=w,
                                height=h,
                            )
                            if request.response_format == "url" and blobs is not None:
                                entry.media_id = blobs.store(data, mime)
                                entry.url = media_public_url(entry.media_id)
                                if entry.url:
                                    entry.b64_json = None
                            results.append(entry.to_dict())
                        yield ImageCompletedEvent(
                            finish_reason="stop",
                            images=results,
                            cookies=auth.cookie_header() or None,
                            usage={"images": len(results)},
                        )
            except DriverFailure as exc:
                yield ChatErrorEvent(str(exc), exc.code, exc.status)
            except TimeoutError:
                yield ChatErrorEvent("Muse image generation timed out", "upstream_timeout", 504)
            except asyncio.CancelledError:
                raise
            except Exception as exc:
                logger.warning("Muse noise image failed (%s)", type(exc).__name__, exc_info=True)
                yield ChatErrorEvent("Muse RPC operation failed", "upstream_error", 502)

    async def video_generation(self, request: VideoRequest) -> AsyncIterator[VideoDriverEvent]:
        if request.model not in VIDEO_MODELS:
            yield ChatErrorEvent("Muse video transport accepts muse-video only", "unsupported_model", 400)
            return
        task = VideoTask(
            caller_id=request.caller_id,
            request_id=request.request_id,
            model=request.model,
            prompt=request.prompt,
            duration=request.duration,
        )
        blobs = self.blobs()
        try:
            async with self.account_lock(request.account):
                async with async_timeout(DEFAULT_VIDEO_TIMEOUT + 60):
                    async with self._hatch(request.account, wake=True) as (auth, boot, conn, fs):
                        task.status = "processing"
                        for stage in ("opening_thread", "uploading_reference", "submitting_prompt"):
                            if stage == "uploading_reference" and not request.references:
                                continue
                            task.stage, task.progress = stage, progress_for(stage)
                            yield replace(task)
                        items = build_chat_items(request.references, request.prompt)
                        session_id = await self._start_thread(conn, request.account, items)

                        task.stage, task.progress = "waiting_media", progress_for("waiting_media")
                        yield replace(task)
                        refs = await collect_media_refs(conn, session_id, "video", poll_fallback=True)
                        if not refs:
                            raise DriverFailure("Muse produced no video stream in time", "media_empty", 502)

                        task.stage, task.progress = "downloading_media", progress_for("downloading_media")
                        yield replace(task)
                        data, content_type = await download_media_ref(
                            fs, auth, refs[0], DEFAULT_MAX_VIDEO_BYTES, gateway_url=boot.gateway_url
                        )
                        if blobs is not None:
                            task.media_id = blobs.store(data, content_type)
                        task.content_type, task.size_bytes = content_type, len(data)
                        task.status, task.stage, task.progress = STATUS_COMPLETED, "completed", 100
                        task.updated_at = time.time()
                        yield replace(task)
        except DriverFailure as exc:
            task.status, task.stage, task.error, task.error_code = STATUS_FAILED, "failed", str(exc), exc.code
            yield replace(task)
        except TimeoutError:
            task.status, task.stage = STATUS_FAILED, "failed"
            task.error, task.error_code = "Muse video generation timed out", "upstream_timeout"
            yield replace(task)
        except asyncio.CancelledError:
            task.status, task.stage = STATUS_FAILED, "cancelled"
            task.error, task.error_code = "job cancelled before completion", "job_cancelled"
            yield replace(task)
            raise
        except Exception as exc:
            logger.warning("Muse noise video failed (%s)", type(exc).__name__, exc_info=True)
            task.status, task.stage = STATUS_FAILED, "failed"
            task.error, task.error_code = "Muse RPC operation failed", "upstream_error"
            yield replace(task)

    async def probe_account(self, account: AccountInfo, check_quota: bool = False) -> ProbeResult:
        async with self.account_lock(account):
            try:
                async with async_timeout(45):
                    async with self._hatch(account, wake=False) as (_auth, boot, conn, _fs):
                        ping = await conn.request("POST", "/api/ping", {})
                        ping.raise_for_status()
                        quota: dict[str, Any] = {"session_status": boot.session_status}
                        if boot.vm_state:
                            quota["vm_state"] = boot.vm_state
                        if check_quota:
                            quota["quota_error"] = "usage panel is unavailable in noise driver"
                        return ProbeResult("ok", account.account_id, quota=quota)
            except DriverFailure as exc:
                status = "expired" if exc.status == 401 else "error"
                return ProbeResult(status, account.account_id, error=str(exc))
            except Exception as exc:
                logger.warning("Muse noise probe failed (%s)", type(exc).__name__)
                return ProbeResult("error", account.account_id, error="Muse session probe failed")
