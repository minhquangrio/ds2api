"""Request/task records for the Muse asynchronous image API.

Parity with muse2api's ``/v1/images/tasks``: the gateway returns a task id
immediately, the worker keeps the record and the bytes, and polling never
re-runs a generation that upstream may already have billed. Persistence and
job execution live in ``image_task_store``.
"""

from __future__ import annotations

import hashlib
import json
import logging
import os
from dataclasses import asdict, dataclass
from pathlib import Path
from typing import Dict, Optional

from .chat_js import IMAGE_MODELS
from .media_protocol import ImageRequest

logger = logging.getLogger("muse_worker.image_tasks")

STATUS_QUEUED = "queued"
STATUS_PROCESSING = "processing"
STATUS_COMPLETED = "completed"
STATUS_FAILED = "failed"
STATUS_INTERRUPTED = "interrupted"
TERMINAL_STATUSES = {STATUS_COMPLETED, STATUS_FAILED, STATUS_INTERRUPTED}

MAX_IMAGES = int(os.getenv("MUSE_IMAGE_MAX_N", "4"))
MAX_REFERENCE_BYTES = int(os.getenv("MUSE_REFERENCE_MAX_BYTES", str(16 << 20)))
RESPONSE_FORMATS = {"b64_json", "url"}


def queue_capacity() -> int:
    try:
        value = int(os.getenv("MUSE_IMAGE_QUEUE_MAX", "8"))
    except ValueError:
        value = 8
    return max(1, value)


def validate_image_request(request: ImageRequest, edit: bool) -> Optional[str]:
    if request.model not in IMAGE_MODELS:
        return f"image transport accepts muse-image only, got {request.model!r}"
    if not request.prompt.strip():
        return "prompt must not be empty"
    if request.n < 1 or request.n > MAX_IMAGES:
        return f"n must be between 1 and {MAX_IMAGES}"
    if request.response_format not in RESPONSE_FORMATS:
        return "response_format must be b64_json or url"
    if edit and not request.references:
        return "an image edit needs at least one reference image"
    for item in request.references:
        if not item.data_base64:
            return "reference image payload is empty"
        if len(item.data_base64) * 3 // 4 > MAX_REFERENCE_BYTES:
            return "reference image exceeds the configured size limit"
    return None


def default_media_root() -> Path:
    raw = os.getenv("MUSE_MEDIA_DIR", "").strip()
    if raw:
        return Path(raw).expanduser()
    return Path(__file__).resolve().parents[2] / "data" / "muse_media"


def task_ttl_seconds() -> int:
    try:
        hours = int(os.getenv("MUSE_MEDIA_TTL_HOURS", "24"))
    except ValueError:
        hours = 24
    return max(60, hours * 3600)


@dataclass
class ImageTask:
    """One asynchronous image generation or edit."""

    id: str = ""
    status: str = STATUS_QUEUED
    stage: str = STATUS_QUEUED
    caller_id: str = ""
    request_id: str = ""
    model: str = "muse-image"
    prompt: str = ""
    progress: int = 0
    created_at: float = 0.0
    updated_at: float = 0.0
    error: Optional[str] = None
    error_code: Optional[str] = None
    response_format: str = "b64_json"
    idempotency_key: str = ""
    request_hash: str = ""
    result: Optional[Dict[str, object]] = None

    def to_dict(self) -> Dict[str, object]:
        return asdict(self)

    @classmethod
    def from_dict(cls, data: Dict[str, object]) -> "ImageTask":
        data = data or {}
        return cls(
            id=str(data.get("id", "")).strip(),
            status=str(data.get("status", STATUS_QUEUED)).strip() or STATUS_QUEUED,
            stage=str(data.get("stage", STATUS_QUEUED)).strip() or STATUS_QUEUED,
            caller_id=str(data.get("caller_id", "")).strip(),
            request_id=str(data.get("request_id", "")).strip(),
            model=str(data.get("model", "muse-image")).strip() or "muse-image",
            prompt=str(data.get("prompt", "")),
            progress=int(data.get("progress") or 0),
            created_at=float(data.get("created_at") or 0.0),
            updated_at=float(data.get("updated_at") or 0.0),
            error=data.get("error"),
            error_code=data.get("error_code"),
            response_format=str(data.get("response_format", "b64_json")).strip() or "b64_json",
            idempotency_key=str(data.get("idempotency_key", "")),
            request_hash=str(data.get("request_hash", "")),
            result=data.get("result") if isinstance(data.get("result"), dict) else None,
        )


def request_digest(request: ImageRequest) -> str:
    """Stable hash of everything that changes the requested picture."""
    payload = {
        "model": request.model,
        "prompt": request.prompt,
        "mode": request.mode,
        "n": request.n,
        "size": request.size,
        "response_format": request.response_format,
        "references": [
            (item.filename, item.content_type, hashlib.sha256(item.decoded_bytes()).hexdigest())
            for item in request.references
        ],
    }
    raw = json.dumps(payload, sort_keys=True, ensure_ascii=False)
    return hashlib.sha256(raw.encode("utf-8")).hexdigest()


def key_digest(key: str) -> str:
    return hashlib.sha256(key.encode("utf-8")).hexdigest() if key else ""


