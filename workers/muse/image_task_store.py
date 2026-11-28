"""Durable registry and runner for asynchronous Muse image jobs."""

from __future__ import annotations

import asyncio
import json
import logging
import os
import time
import uuid
from contextlib import aclosing
from pathlib import Path
from typing import Dict, List, Optional

from .driver_base import MuseDriver
from .image_tasks import (
    STATUS_COMPLETED,
    STATUS_FAILED,
    STATUS_INTERRUPTED,
    STATUS_PROCESSING,
    STATUS_QUEUED,
    TERMINAL_STATUSES,
    ImageTask,
    default_media_root,
    task_ttl_seconds,
)
from .media_protocol import ImageCompletedEvent, ImageProgressEvent, ImageRequest
from .protocol import ChatErrorEvent

logger = logging.getLogger("muse_worker.image_jobs")


class ImageTaskRegistry:
    """Durable image task records plus in-process job handles."""

    def __init__(self, root: Optional[Path] = None, blobs=None) -> None:
        from .job_store import BlobStore

        self.root = Path(root) if root is not None else default_media_root()
        self.job_dir = self.root / "image_jobs"
        self.blobs = blobs if blobs is not None else BlobStore(self.root)
        self._tasks: Dict[str, ImageTask] = {}
        self._handles: Dict[str, object] = {}
        self._load_all()

    def _path(self, task_id: str) -> Path:
        return self.job_dir / f"{task_id}.json"

    def _load_all(self) -> None:
        try:
            files: List[Path] = sorted(self.job_dir.glob("*.json")) if self.job_dir.exists() else []
        except OSError as exc:
            logger.warning("image task directory unreadable: %s", exc)
            return
        for path in files:
            try:
                task = ImageTask.from_dict(json.loads(path.read_text(encoding="utf-8")))
            except Exception as exc:  # noqa: BLE001
                logger.warning("image task record %s unreadable (%s)", path.name, type(exc).__name__)
                continue
            if not task.id:
                continue
            if task.status not in TERMINAL_STATUSES:
                # Never silently re-run: upstream may already have billed it.
                task.status = STATUS_INTERRUPTED
                task.stage = "interrupted"
                task.error = "worker restarted while the task was running"
                task.error_code = "job_interrupted"
                task.updated_at = time.time()
                self._persist(task)
            self._tasks[task.id] = task

    def _persist(self, task: ImageTask) -> None:
        try:
            self.job_dir.mkdir(parents=True, exist_ok=True)
            tmp = self._path(task.id).with_suffix(".tmp")
            tmp.write_text(json.dumps(task.to_dict(), ensure_ascii=False), encoding="utf-8")
            os.replace(tmp, self._path(task.id))
        except OSError as exc:
            logger.warning("image task record %s could not be persisted: %s", task.id, exc)

    def create(self, task: ImageTask) -> ImageTask:
        now = time.time()
        if not task.id:
            task.id = f"img_{uuid.uuid4().hex[:16]}"
        task.created_at = task.created_at or now
        task.updated_at = now
        task.status = STATUS_QUEUED
        task.stage = STATUS_QUEUED
        self._tasks[task.id] = task
        self._persist(task)
        return task

    def update(self, task: ImageTask) -> ImageTask:
        task.updated_at = time.time()
        self._tasks[task.id] = task
        self._persist(task)
        return task

    def get(self, task_id: str, caller_id: str = "") -> Optional[ImageTask]:
        task = self._tasks.get(task_id)
        if task is None:
            return None
        if caller_id and task.caller_id and task.caller_id != caller_id:
            return None
        return task

    def find_by_key(self, key_hash: str) -> Optional[ImageTask]:
        if not key_hash:
            return None
        for task in self._tasks.values():
            if task.idempotency_key == key_hash:
                return task
        return None

    def active_count(self) -> int:
        return sum(1 for task in self._tasks.values() if task.status not in TERMINAL_STATUSES)

    def register_handle(self, task_id: str, handle: object) -> None:
        self._handles[task_id] = handle

    def forget_handle(self, task_id: str) -> None:
        self._handles.pop(task_id, None)

    def has_handle(self, task_id: str) -> bool:
        return task_id in self._handles

    def list(self, caller_id: str, limit: int = 50) -> List[ImageTask]:
        items = [t for t in self._tasks.values() if not caller_id or t.caller_id == caller_id]
        items.sort(key=lambda t: t.created_at, reverse=True)
        return items[: max(1, limit)]

    def purge_expired(self) -> int:
        deadline = time.time() - task_ttl_seconds()
        removed = 0
        for task_id, task in list(self._tasks.items()):
            if task.status in TERMINAL_STATUSES and task.updated_at < deadline and not self.has_handle(task_id):
                self._tasks.pop(task_id, None)
                self._drop_blobs(task)
                try:
                    self._path(task_id).unlink()
                except OSError as exc:
                    logger.warning("image task record %s could not be removed: %s", task_id, exc)
                removed += 1
        return removed

    def _drop_blobs(self, task: ImageTask) -> None:
        result = task.result or {}
        for item in result.get("data") or []:
            if isinstance(item, dict) and item.get("media_id"):
                self.blobs.discard(str(item["media_id"]))


def spawn(driver: MuseDriver, registry: ImageTaskRegistry, request: ImageRequest, task: ImageTask) -> None:
    """Start a job in the background; the route returns before it finishes."""
    handle = asyncio.create_task(run_image_task(driver, registry, request, task))
    registry.register_handle(task.id, handle)
    handle.add_done_callback(lambda _done: registry.forget_handle(task.id))


async def run_image_task(
    driver: MuseDriver,
    registry: ImageTaskRegistry,
    request: ImageRequest,
    task: ImageTask,
) -> None:
    """Drive one image job to a terminal record; never re-runs on failure."""
    stream = driver.image_edit(request) if request.is_edit else driver.image_generation(request)
    try:
        async with aclosing(stream) as events:
            async for event in events:
                if isinstance(event, ImageProgressEvent):
                    task.status = STATUS_PROCESSING
                    task.stage = event.stage or "processing"
                    registry.update(task)
                    continue
                if isinstance(event, ImageCompletedEvent):
                    task.status = STATUS_COMPLETED
                    task.stage = "completed"
                    task.progress = 100
                    task.result = {
                        "created": int(time.time()),
                        "usage": event.usage or {},
                        "data": event.images,
                        "thread_url": event.thread_url,
                    }
                    registry.update(task)
                    return
                if isinstance(event, ChatErrorEvent):
                    task.status = STATUS_FAILED
                    task.stage = "failed"
                    task.error, task.error_code = event.error, event.code
                    registry.update(task)
                    return
    except asyncio.CancelledError:
        task.status = STATUS_FAILED
        task.stage = "cancelled"
        task.error, task.error_code = "job cancelled", "job_cancelled"
        registry.update(task)
        raise
    except Exception as exc:  # noqa: BLE001
        logger.warning("image task %s failed (%s)", task.id, type(exc).__name__, exc_info=True)
        task.status = STATUS_FAILED
        task.stage = "failed"
        task.error, task.error_code = "Muse image task failed", "browser_error"
        registry.update(task)
        return
    if task.status not in TERMINAL_STATUSES:
        task.status = STATUS_FAILED
        task.stage = "failed"
        task.error, task.error_code = "driver ended without completed", "incomplete_stream"
        registry.update(task)
