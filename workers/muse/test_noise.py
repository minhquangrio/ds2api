"""Offline unit tests for the pure-network Noise/Hatch Muse driver."""

from __future__ import annotations

import base64
from contextlib import asynccontextmanager
import os
import tempfile
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

import pytest

from .browser_session import DriverFailure
from .driver_noise import NoiseMuseDriver
from .job_store import BlobStore, STATUS_COMPLETED
from .media_protocol import ImageCompletedEvent, ImageRequest, MediaAttachment, VideoRequest, VideoTask
from .mock_media import MOCK_VIDEO_BYTES, build_png_bytes
from .noise_auth import MuseBootstrap, parse_noise_cookies, validate_proxy
from .noise_crypto import CipherState, NoiseXXInitiator, hkdf_noise, make_message1_payload, nonce12
from .noise_media import MediaRef, build_chat_items, extract_media_refs, normalize_gateway_path
from .noise_transport import NoiseRpcError, RpcResponse
from .noise_wire import (
    ApplicationRequest,
    ApplicationResponse,
    Header,
    NoiseReassembler,
    decode_service_frame,
    encode_service_frame_request,
    f_bytes,
    f_varint,
    split_noise_payload,
)
from .protocol import AccountInfo, ChatCompletedEvent, ChatDeltaEvent, ChatErrorEvent, ChatRequest
from .server import DRIVER_KEY, create_app

PNG = build_png_bytes()
PNG_B64 = base64.b64encode(PNG).decode("ascii")


def test_parse_noise_cookies_formats() -> None:
    hdr = parse_noise_cookies("datr=xyz; hatch_sess=abc123")
    assert {c["name"]: c["value"] for c in hdr} == {"datr": "xyz", "hatch_sess": "abc123"}

    js_dict = parse_noise_cookies('{"hatch_sess": "tok1", "theme": "dark"}')
    assert {c["name"]: c["value"] for c in js_dict} == {"hatch_sess": "tok1", "theme": "dark"}

    netscape = (
        "# Netscape HTTP Cookie File\n"
        ".muse.ai\tTRUE\t/\tTRUE\t1800000000\thatch_sess\tnet_tok\n"
        ".muse.ai\tTRUE\t/\tTRUE\t1800000000\tdatr\tnet_datr\n"
    )
    ns = parse_noise_cookies(netscape)
    assert {c["name"]: c["value"] for c in ns} == {"hatch_sess": "net_tok", "datr": "net_datr"}

    with pytest.raises(DriverFailure) as exc:
        parse_noise_cookies("datr=only")
    assert exc.value.code == "missing_credentials" and exc.value.status == 401


def test_validate_proxy_accepts_supported_and_rejects_bad() -> None:
    assert validate_proxy(None) is None
    assert validate_proxy("  ") is None
    assert validate_proxy("http://127.0.0.1:8080") == "http://127.0.0.1:8080"
    assert validate_proxy("socks5://127.0.0.1:1080") == "socks5h://127.0.0.1:1080"
    assert validate_proxy("socks5h://127.0.0.1:1080") == "socks5h://127.0.0.1:1080"
    with pytest.raises(DriverFailure) as exc:
        validate_proxy("ftp://127.0.0.1:21")
    assert exc.value.code == "proxy_error"


def test_noise_crypto_cipher_and_handshake_helpers() -> None:
    k1, k2 = hkdf_noise(b"ck" * 16, b"ikm" * 10, 2)
    assert len(k1) == 32 and len(k2) == 32 and k1 != k2
    assert nonce12(1) == b"\x00" * 11 + b"\x01"

    tx = CipherState(k1)
    rx = CipherState(k1)
    ct = tx.encrypt_with_ad(b"ad", b"hello hatch")
    assert rx.decrypt_with_ad(b"ad", ct) == b"hello hatch"

    nonce, msg1_pl = make_message1_payload()
    assert len(nonce) == 32 and msg1_pl.startswith(b"\x0a\x20")
    init = NoiseXXInitiator()
    m1 = init.write_message1(msg1_pl)
    assert len(m1) > 32


def test_noise_wire_roundtrip_and_reassembly() -> None:
    req = ApplicationRequest("POST", "/chat/stream", [Header("x-test", "1")], b"{}", True)
    frame_bytes = encode_service_frame_request(7, req)
    assert b"/chat/stream" in frame_bytes

    payload = b"A" * 140_000
    chunks = split_noise_payload(payload)
    assert len(chunks) >= 3
    reassembler = NoiseReassembler()
    assembled = None
    for chunk in chunks:
        assembled = reassembler.feed(chunk)
    assert assembled == payload

    resp_pb = f_varint(1, 200) + f_bytes(3, b'{"ok":true}') + f_varint(4, 1)
    decoded = decode_service_frame(f_varint(1, 5) + f_bytes(3, resp_pb))
    assert decoded.stream_id == 5 and decoded.kind == "response"
    assert isinstance(decoded.payload, ApplicationResponse)
    assert decoded.payload.status == 200 and decoded.payload.body == b'{"ok":true}'


def test_extract_media_refs_ignores_user_inputs() -> None:
    history = {
        "ok": True,
        "result": {
            "chat_events": [
                {
                    "event_name": "message.user",
                    "role": "user",
                    "payload": {
                        "role": "user",
                        "metadata": {
                            "attachments": [
                                {"kind": "image", "path": "workspace/user/ref.jpg", "mime_type": "image/jpeg"}
                            ]
                        },
                    },
                },
                {
                    "event_name": "delta.presentation",
                    "role": "assistant",
                    "payload": {
                        "kind": "image",
                        "data": {
                            "images": [
                                {
                                    "mime": "image/png",
                                    "path": "sandbox://workspace/out/gen.png",
                                    "width": 8,
                                    "height": 8,
                                    "variants": {"original": "https://vm1.metaaivm.com/media/raw/workspace/out/gen.png"},
                                }
                            ]
                        },
                    },
                },
            ]
        },
    }
    refs = extract_media_refs(history, "image")
    assert len(refs) == 1
    assert refs[0].path == "sandbox://workspace/out/gen.png"
    assert normalize_gateway_path(refs[0].path or "") == "workspace/out/gen.png"

    items = build_chat_items([MediaAttachment("ref.png", "image/png", PNG_B64)], "edit this")
    assert len(items) == 2 and items[0]["type"] == "image" and items[1]["text"] == "edit this"


class _FakeConn:
    def __init__(self, subscribe_map, request_map) -> None:
        self.subscribe_map = subscribe_map
        self.request_map = request_map

    async def subscribe(self, method: str, path: str, params=None):
        items = self.subscribe_map.get(path, [])
        for item in items:
            yield item

    async def request(self, method: str, path: str, params=None, **kwargs):
        handler = self.request_map.get(path)
        if callable(handler):
            return handler(path, params)
        return self.request_map[path]


def _make_driver_with_fakes(subscribe_map, request_map, blobs=None) -> NoiseMuseDriver:
    driver = NoiseMuseDriver(blobs=blobs)
    fake_auth = SimpleNamespace(
        proxy=None,
        cookie_header=lambda: "hatch_sess=renewed",
        browser=SimpleNamespace(),
    )
    fake_boot = MuseBootstrap(
        gateway_url="https://vm1.metaaivm.com",
        vm_name="vm1",
        admission="adm",
        locale="en-US",
        session_status="assigned",
        vm_state="RUNNING",
    )
    fake_conn = _FakeConn(subscribe_map, request_map)

    class _FakeFs:
        async def raw(self, path: str, **kwargs) -> bytes:
            return request_map["__fs_raw__"](path)

    @asynccontextmanager
    async def _fake_hatch(account: AccountInfo, *, wake: bool = True):
        parse_noise_cookies(account.cookies)
        yield fake_auth, fake_boot, fake_conn, _FakeFs()

    driver._hatch = _fake_hatch  # type: ignore[method-assign]
    return driver


@pytest.mark.asyncio
async def test_noise_driver_chat_streaming_and_errors() -> None:
    sub = {
        "/chat/stream": [{"session_id": "sid-1"}],
        "/chat/subscribe": [
            {"event": "delta.message_start", "payload": {"message_id": "m1"}},
            {"event": "delta.text_append", "payload": {"message_id": "m1", "text": "Hello "}},
            {"event": "delta.text_append", "payload": {"message_id": "m1", "text": "world"}},
            {"event": "delta.message_done", "payload": {"message_id": "m1", "status": "completed"}},
            {"event": "task.status", "payload": {"status": "completed"}},
        ],
    }
    driver = _make_driver_with_fakes(sub, {})
    req = ChatRequest(request_id="r1", account=AccountInfo("a1", "hatch_sess=ok"), model="muse-spark", prompt="hi")
    events = [e async for e in driver.chat_completion(req)]
    deltas = [e.text_delta for e in events if isinstance(e, ChatDeltaEvent)]
    done = [e for e in events if isinstance(e, ChatCompletedEvent)]
    assert "".join(deltas) == "Hello world"
    assert len(done) == 1 and done[0].cookies == "hatch_sess=renewed"

    bad_req = ChatRequest(request_id="r2", account=AccountInfo("a1", "hatch_sess=ok"), model="muse-image", prompt="hi")
    bad_events = [e async for e in driver.chat_completion(bad_req)]
    assert isinstance(bad_events[0], ChatErrorEvent) and bad_events[0].status == 400


@pytest.mark.asyncio
async def test_noise_driver_image_generation_and_edit() -> None:
    sub = {
        "/chat/stream": [{"session_id": "sid-img"}],
        "/chat/subscribe": [
            {
                "event": "delta.presentation",
                "payload": {
                    "kind": "image",
                    "data": {"images": [{"mime": "image/png", "path": "sandbox://workspace/img1.png", "width": 8, "height": 8}]},
                },
            },
            {"event": "task.status", "payload": {"status": "completed"}},
        ],
    }
    reqs = {
        "/chat/history": RpcResponse(200, [], b'{"ok":true,"result":{"chat_events":[]}}'),
        "__fs_raw__": lambda _path: PNG,
    }
    with tempfile.TemporaryDirectory() as tmp:
        blobs = BlobStore(Path(tmp))
        driver = _make_driver_with_fakes(sub, reqs, blobs=blobs)
        img_req = ImageRequest(
            request_id="ri",
            account=AccountInfo("a1", "hatch_sess=ok"),
            model="muse-image",
            prompt="draw a star",
            response_format="url",
        )
        events = [e async for e in driver.image_generation(img_req)]
        comp = [e for e in events if isinstance(e, ImageCompletedEvent)]
        assert len(comp) == 1
        item = comp[0].images[0]
        assert item["content_type"] == "image/png" and item["width"] == 8 and item["height"] == 8
        assert item["media_id"] and blobs.read(item["media_id"]) == PNG

        edit_no_ref = ImageRequest(request_id="re", account=AccountInfo("a1", "hatch_sess=ok"), model="muse-image", prompt="edit", mode="edit")
        edit_err = [e async for e in driver.image_edit(edit_no_ref)]
        assert isinstance(edit_err[0], ChatErrorEvent) and edit_err[0].code == "missing_reference"


@pytest.mark.asyncio
async def test_noise_driver_video_and_probe() -> None:
    sub = {
        "/chat/stream": [{"session_id": "sid-vid"}],
        "/chat/subscribe": [
            {
                "event": "delta.presentation",
                "payload": {"kind": "video", "data": {"videos": [{"mime": "video/mp4", "path": "sandbox://workspace/vid.mp4"}]}},
            },
            {"event": "task.status", "payload": {"status": "completed"}},
        ],
    }
    reqs = {
        "/chat/history": RpcResponse(200, [], b'{"ok":true,"result":{"chat_events":[]}}'),
        "/api/ping": RpcResponse(200, [], b'{"ok":true}'),
        "__fs_raw__": lambda _path: MOCK_VIDEO_BYTES,
    }
    with tempfile.TemporaryDirectory() as tmp:
        blobs = BlobStore(Path(tmp))
        driver = _make_driver_with_fakes(sub, reqs, blobs=blobs)
        vid_req = VideoRequest(request_id="rv", account=AccountInfo("a1", "hatch_sess=ok"), model="muse-video", prompt="clip", caller_id="c1")
        updates = [e async for e in driver.video_generation(vid_req)]
        final_tasks = [e for e in updates if isinstance(e, VideoTask) and e.status == STATUS_COMPLETED]
        assert len(final_tasks) == 1
        assert final_tasks[0].media_id and blobs.read(final_tasks[0].media_id) == MOCK_VIDEO_BYTES

        probe = await driver.probe_account(AccountInfo("a1", "hatch_sess=ok"), check_quota=True)
        assert probe.status == "ok" and probe.quota is not None and "quota_error" in probe.quota


def test_server_selects_noise_driver_via_env() -> None:
    with patch.dict(os.environ, {"MUSE_WORKER_DRIVER": "noise"}):
        app = create_app()
        assert isinstance(app[DRIVER_KEY], NoiseMuseDriver)


@pytest.mark.asyncio
async def test_noise_driver_video_completed_without_media_fails_promptly() -> None:
    sub = {
        "/chat/stream": [{"session_id": "sid-empty-vid"}],
        "/chat/subscribe": [{"event": "task.status", "payload": {"status": "completed"}}],
    }
    reqs = {"/chat/history": RpcResponse(200, [], b'{"ok":true,"result":{"chat_events":[]}}')}
    driver = _make_driver_with_fakes(sub, reqs)
    vid_req = VideoRequest(request_id="rv2", account=AccountInfo("a1", "hatch_sess=ok"), model="muse-video", prompt="clip", caller_id="c1")

    async def fast_sleep(_sec: float) -> None:
        return None

    with patch("workers.muse.noise_flow.asyncio.sleep", side_effect=fast_sleep):
        updates = [e async for e in driver.video_generation(vid_req)]
    assert updates[-1].status == "failed" and updates[-1].error_code == "media_empty"


def test_noise_driver_per_account_device_id_and_host_cookie() -> None:
    driver = NoiseMuseDriver()
    d1 = driver._device_id_for(AccountInfo("acc-one", "hatch_sess=1"))
    d2 = driver._device_id_for(AccountInfo("acc-two", "hatch_sess=2"))
    assert d1 == driver._device_id_for(AccountInfo("acc-one", "hatch_sess=1"))
    assert d1 != d2

    parsed = parse_noise_cookies("__Host-hatch_one_tap=abc; hatch_sess=xyz")
    host_cookie = next(c for c in parsed if c["name"] == "__Host-hatch_one_tap")
    assert host_cookie["domain"] == "muse.ai" and host_cookie["path"] == "/"


@pytest.mark.asyncio
async def test_noise_driver_waits_for_daemon_ping_ready() -> None:
    driver = NoiseMuseDriver()
    calls = 0

    class _FlakyPingConn:
        async def request(self, method: str, path: str, params=None, **kwargs):
            nonlocal calls
            calls += 1
            if calls < 3:
                raise NoiseRpcError("starting", status=502)
            return RpcResponse(200, [], b'{"ok":true}')

    async def fast_sleep(_sec: float) -> None:
        return None

    with patch("workers.muse.driver_noise.asyncio.sleep", side_effect=fast_sleep):
        await driver._wait_daemon_ready(_FlakyPingConn())  # type: ignore[arg-type]
    assert calls == 3
