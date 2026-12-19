"""Hatch VM filesystem client and inline image attachment encoder."""

from __future__ import annotations

import base64
import io
from typing import Any, List
from urllib.parse import parse_qsl, quote, urlparse

from PIL import Image

from .browser_session import DriverFailure
from .image_flow import sniff_image_type
from .media_protocol import MediaAttachment
from .noise_transport import HatchConnection


def normalize_gateway_path(value: str) -> str:
    text = value.strip().split("?", 1)[0].split("#", 1)[0]
    if text.startswith("sandbox://"):
        text = text[len("sandbox://"):]
    elif text.startswith("file://"):
        text = text[len("file://"):]
    text = text.replace("\\", "/").lstrip("/")
    parts = [part for part in text.split("/") if part]
    if not parts:
        return ""
    if "workspace" in parts:
        parts = parts[parts.index("workspace"):]
    elif parts[0] in {"home", "Users"} and len(parts) >= 3:
        parts = parts[2:]
    return "/".join(parts)


class MuseFilesystem:
    """Minimal Hatch RPC client for reading generated media from the VM."""

    def __init__(self, conn: HatchConnection) -> None:
        self.conn = conn

    async def raw(self, path: str, *, timeout: float = 300.0) -> bytes:
        normalized = normalize_gateway_path(path)
        if not normalized:
            raise ValueError("empty gateway media path")
        route = "/fs/raw/" + quote(normalized, safe="/")
        response = await self.conn.request("GET", route, {}, extra_headers=[], timeout=timeout)
        response.raise_for_status()
        return response.body

    async def idea_media(self, handle: str, params: dict[str, str] | None = None, *, timeout: float = 300.0) -> bytes:
        route = "/api/idea-cards/media/" + quote(handle, safe="")
        response = await self.conn.request("GET", route, params or {}, timeout=timeout)
        response.raise_for_status()
        return response.body

    async def idea_media_from_url(self, value: str, *, timeout: float = 300.0) -> bytes:
        parsed = urlparse(value)
        path = parsed.path if parsed.scheme else value.split("?", 1)[0]
        marker = "/idea-cards/media/"
        if marker not in path:
            raise ValueError("not an idea-cards media URL")
        handle = path.split(marker, 1)[1].strip("/")
        if not handle:
            raise ValueError("idea-cards media handle is empty")
        query = parsed.query if parsed.scheme else (value.split("?", 1)[1] if "?" in value else "")
        return await self.idea_media(handle, dict(parse_qsl(query, keep_blank_values=True)), timeout=timeout)


def _prepare_attachment(att: MediaAttachment, max_dimension: int = 2048, target_bytes: int = 3_500_000) -> tuple[bytes, str, str]:
    raw = att.decoded_bytes()
    if not raw:
        raise DriverFailure("reference image payload is empty", "invalid_request", 400)
    mime = att.content_type or sniff_image_type(raw) or "image/png"
    filename = att.filename or "reference.png"
    if len(raw) <= target_bytes:
        return raw, mime, filename

    with Image.open(io.BytesIO(raw)) as img:
        img.load()
        if max(img.size) > max_dimension:
            img.thumbnail((max_dimension, max_dimension), Image.Resampling.LANCZOS)
        has_alpha = img.mode in ("RGBA", "LA") or (img.mode == "P" and "transparency" in img.info)
        if has_alpha:
            out = io.BytesIO()
            img.save(out, format="WEBP", quality=88, method=6)
            return out.getvalue(), "image/webp", filename.rsplit(".", 1)[0] + ".webp"
        rgb = img.convert("RGB")
        quality = 90
        data = b""
        while quality >= 55:
            out = io.BytesIO()
            rgb.save(out, format="JPEG", quality=quality, optimize=True)
            data = out.getvalue()
            if len(data) <= target_bytes:
                break
            quality -= 8
        return data, "image/jpeg", filename.rsplit(".", 1)[0] + ".jpg"


def build_chat_items(references: List[MediaAttachment], prompt: str) -> List[dict[str, Any]]:
    """Build `/chat/stream` items list with optional inline base64 reference images."""
    items: List[dict[str, Any]] = []
    for att in references:
        data, mime, filename = _prepare_attachment(att)
        items.append({
            "type": "image",
            "mime_type": mime,
            "data_base64": base64.b64encode(data).decode("ascii"),
            "filename": filename,
        })
    items.append({"type": "text", "text": prompt})
    return items
