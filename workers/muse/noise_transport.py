"""Encrypted WebSocket connection multiplexing Hatch RPC streams over Noise XX."""

from __future__ import annotations

import asyncio
import json
import uuid
from dataclasses import dataclass, field
from typing import AsyncIterator
from urllib.parse import urlencode

try:
    from asyncio import timeout as async_timeout
except ImportError:
    from async_timeout import timeout as async_timeout

import websockets

from .browser_session import DriverFailure
from .noise_crypto import NoiseXXInitiator, make_message1_payload
from .noise_rpc import CHAT_CAPABILITIES, NoiseProtocolError, NoiseRpcError, NoiseTransport, RpcResponse
from .noise_wire import ApplicationResponse, Header

__all__ = [
    "CHAT_CAPABILITIES",
    "HatchConnection",
    "NoiseProtocolError",
    "NoiseRpcError",
    "NoiseTransport",
    "RpcResponse",
]


@dataclass
class _StreamState:
    method: str
    queue: asyncio.Queue = field(default_factory=asyncio.Queue)


class HatchConnection:
    """Multiplexed Noise RPC WebSocket connection to Hatch VM."""

    def __init__(self, ws, transport: NoiseTransport, *, locale: str = "en-US") -> None:
        self.ws = ws
        self.transport = transport
        self.locale = locale
        self._streams: dict[int, _StreamState] = {}
        self._send_lock = asyncio.Lock()
        self._closed = asyncio.Event()
        self._fatal: BaseException | None = None
        self._receiver_task = asyncio.create_task(self._receiver_loop(), name="muse-hatch-noise-receiver")

    @classmethod
    async def connect(
        cls,
        ws_url: str,
        *,
        locale: str = "en-US",
        timeout: float = 15.0,
        proxy: str | None = None,
    ) -> HatchConnection:
        try:
            ws = await websockets.connect(
                ws_url,
                max_size=None,
                open_timeout=timeout,
                ping_interval=20,
                ping_timeout=20,
                proxy=proxy,
            )
        except ImportError as exc:
            raise DriverFailure(f"WebSocket proxy support is unavailable: {exc}", "proxy_error", 502) from exc
        except Exception as exc:
            if proxy:
                raise DriverFailure(f"Muse WebSocket connect failed via proxy: {exc}", "proxy_error", 502) from exc
            raise NoiseProtocolError(f"Muse WebSocket connect failed: {exc}") from exc

        noise = NoiseXXInitiator()
        _, payload1 = make_message1_payload()
        try:
            await ws.send(noise.write_message1(payload1))
            message2 = await asyncio.wait_for(ws.recv(), timeout)
            if not isinstance(message2, (bytes, bytearray)):
                raise NoiseProtocolError("expected binary Noise handshake message2")
            noise.read_message2(bytes(message2))
            await ws.send(noise.write_message3(b""))
            tx, rx = noise.split()
            return cls(ws, NoiseTransport(tx, rx), locale=locale)
        except Exception:
            await ws.close()
            raise

    def _headers(self, *, json_body: bool, extra: list[Header] | None = None) -> list[Header]:
        headers: list[Header] = [Header("Content-Type", "application/json")] if json_body else []
        headers.extend([
            Header("x-request-id", str(uuid.uuid4())),
            Header("x-app-id", "hatch-web"),
            Header("Accept-Language", self.locale),
        ])
        if extra:
            headers.extend(extra)
        return headers

    async def _receiver_loop(self) -> None:
        try:
            async for message in self.ws:
                if not isinstance(message, (bytes, bytearray)):
                    continue
                frame = self.transport.decrypt_ws_frame(bytes(message))
                if frame is None:
                    continue
                state = self._streams.get(frame.stream_id)
                if state is not None:
                    await state.queue.put(frame)
        except asyncio.CancelledError:
            raise
        except BaseException as exc:
            self._fatal = exc
        finally:
            self._closed.set()
            for state in list(self._streams.values()):
                await state.queue.put(None)

    async def _open(
        self,
        method: str,
        path: str,
        *,
        body: bytes,
        json_body: bool,
        service: str,
        extra_headers: list[Header] | None,
    ) -> tuple[int, _StreamState]:
        if self._closed.is_set():
            raise NoiseProtocolError(f"Noise connection is closed: {self._fatal!r}")
        async with self._send_lock:
            stream_id, frames = self.transport.encrypt_request(
                method=method,
                path=path,
                headers=self._headers(json_body=json_body, extra=extra_headers),
                body=body,
                service=service,
            )
            state = _StreamState(method=method)
            self._streams[stream_id] = state
            try:
                for frame in frames:
                    await self.ws.send(frame)
            except BaseException:
                self._streams.pop(stream_id, None)
                raise
        return stream_id, state

    @staticmethod
    def _encode_request(method: str, path: str, params: dict | None) -> tuple[str, bytes, bool]:
        if method.upper() == "GET":
            query = urlencode(params or {}, doseq=True)
            if query:
                path = f"{path}{'&' if '?' in path else '?'}{query}"
            return path, b"", False
        body = json.dumps(params or {}, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
        return path, body, True

    async def request(
        self,
        method: str,
        path: str,
        params: dict | None = None,
        *,
        service: str = "daemon",
        extra_headers: list[Header] | None = None,
        timeout: float = 60.0,
    ) -> RpcResponse:
        path, body, json_body = self._encode_request(method, path, params)
        stream_id, state = await self._open(
            method.upper(), path, body=body, json_body=json_body,
            service=service, extra_headers=extra_headers,
        )
        status, headers, chunks = 0, [], bytearray()
        try:
            async with async_timeout(timeout):
                while True:
                    frame = await state.queue.get()
                    if frame is None:
                        raise NoiseProtocolError(f"Noise connection closed during {state.method}: {self._fatal!r}")
                    if frame.kind == "reset":
                        code, reason = frame.payload
                        raise NoiseRpcError(f"Hatch stream reset code={code}: {reason}")
                    if frame.kind == "response":
                        resp: ApplicationResponse = frame.payload
                        status, headers = resp.status, resp.headers or []
                        chunks += resp.body
                        if resp.end_body:
                            break
                    elif frame.kind == "body_chunk":
                        data, end_body = frame.payload
                        chunks += data
                        if end_body:
                            break
        finally:
            self._streams.pop(stream_id, None)
        return RpcResponse(status=status, headers=headers, body=bytes(chunks))

    async def subscribe(
        self,
        method: str,
        path: str,
        params: dict | None = None,
        *,
        service: str = "daemon",
        extra_headers: list[Header] | None = None,
        timeout: float | None = None,
    ) -> AsyncIterator[dict]:
        path, body, json_body = self._encode_request(method, path, params)
        stream_id, state = await self._open(
            method.upper(), path, body=body, json_body=json_body,
            service=service, extra_headers=extra_headers,
        )
        buffer = bytearray()
        try:
            while True:
                frame = await (
                    state.queue.get() if timeout is None else asyncio.wait_for(state.queue.get(), timeout)
                )
                if frame is None:
                    raise NoiseProtocolError(f"Noise connection closed during subscription: {self._fatal!r}")
                if frame.kind == "reset":
                    code, reason = frame.payload
                    raise NoiseRpcError(f"Hatch subscription reset code={code}: {reason}")
                end_body = False
                if frame.kind == "response":
                    resp: ApplicationResponse = frame.payload
                    if resp.status >= 400:
                        raise NoiseRpcError(
                            f"Hatch subscription HTTP {resp.status}: {resp.body[:400]!r}",
                            status=resp.status, body=resp.body,
                        )
                    buffer += resp.body
                    end_body = resp.end_body
                elif frame.kind == "body_chunk":
                    data, end_body = frame.payload
                    buffer += data
                else:
                    continue

                while b"\n" in buffer:
                    line, _, rest = buffer.partition(b"\n")
                    buffer[:] = rest
                    if line.strip():
                        yield json.loads(line)
                if end_body:
                    if buffer.strip():
                        yield json.loads(buffer)
                    return
        finally:
            self._streams.pop(stream_id, None)

    async def close(self) -> None:
        if not self._closed.is_set():
            await self.ws.close()
        if not self._receiver_task.done():
            self._receiver_task.cancel()
            try:
                await self._receiver_task
            except asyncio.CancelledError:
                pass
