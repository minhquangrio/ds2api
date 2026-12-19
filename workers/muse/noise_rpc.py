"""Noise RPC error types, response wrapper, and transport encoder/decoder."""

from __future__ import annotations

import json
from dataclasses import dataclass

from .browser_session import DriverFailure
from .noise_crypto import CipherState, EMPTY_AD
from .noise_wire import (
    ApplicationRequest,
    DecodedServiceFrame,
    Header,
    NoiseReassembler,
    SERVICE_AUTHD,
    SERVICE_DAEMON,
    SERVICE_SENTINEL,
    SERVICE_VAULT,
    decode_service_frame,
    decode_service_response,
    encode_service_frame_request,
    encode_service_request,
    split_noise_payload,
)

SERVICES = {
    "daemon": SERVICE_DAEMON,
    "sentinel": SERVICE_SENTINEL,
    "vault": SERVICE_VAULT,
    "authd": SERVICE_AUTHD,
}

CHAT_CAPABILITIES = [
    "chat_cancel",
    "delta_stream",
    "custom_reactions",
    "custom_reactions_facebook_thumbs_up_v1",
]


class NoiseProtocolError(DriverFailure):
    def __init__(self, message: str) -> None:
        super().__init__(message, "upstream_error", 502)


class NoiseRpcError(DriverFailure):
    def __init__(self, message: str, *, status: int = 502, body: bytes = b"") -> None:
        code, http_status = "upstream_error", 502
        if status == 401:
            code, http_status = "session_expired", 401
        elif status == 429:
            code, http_status = "rate_limit_exceeded", 429
        elif status == 404:
            code, http_status = "not_found", 404
        super().__init__(message, code, http_status)
        self.rpc_status = status
        self.body = body


@dataclass(slots=True)
class RpcResponse:
    status: int
    headers: list[Header]
    body: bytes

    def json(self):
        return json.loads(self.body.decode("utf-8")) if self.body else None

    def text(self) -> str:
        return self.body.decode("utf-8", "replace")

    def raise_for_status(self) -> RpcResponse:
        if self.status >= 400:
            raise NoiseRpcError(
                f"Hatch RPC returned HTTP {self.status}: {self.text()[:400]}",
                status=self.status,
                body=self.body,
            )
        return self


class NoiseTransport:
    """Encrypts outgoing RPC requests and decrypts incoming WebSocket frames."""

    def __init__(self, tx: CipherState, rx: CipherState) -> None:
        self.tx = tx
        self.rx = rx
        self.next_stream_id = 1
        self.reassembler = NoiseReassembler()

    def encrypt_request(
        self,
        *,
        method: str,
        path: str,
        headers: list[Header],
        body: bytes,
        service: str = "daemon",
    ) -> tuple[int, list[bytes]]:
        stream_id = self.next_stream_id
        self.next_stream_id += 1
        app = ApplicationRequest(method, path, headers, body, True)
        service_frame = encode_service_frame_request(stream_id, app)
        envelope = encode_service_request(SERVICES[service], service_frame)
        encrypted = [self.tx.encrypt_with_ad(EMPTY_AD, chunk) for chunk in split_noise_payload(envelope)]
        return stream_id, encrypted

    def decrypt_ws_frame(self, encrypted: bytes) -> DecodedServiceFrame | None:
        raw_chunk = self.rx.decrypt_with_ad(EMPTY_AD, encrypted)
        assembled = self.reassembler.feed(raw_chunk)
        if assembled is None:
            return None
        return decode_service_frame(decode_service_response(assembled))
