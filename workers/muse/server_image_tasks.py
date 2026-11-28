"""Asynchronous image task routes for the Muse worker (``/v1/images/tasks``).

A single image generation can exceed a reverse proxy or a Vercel function
budget, so callers can queue the work and poll instead. The worker keeps the
durable record; the gateway only proxies and enforces caller ownership.

Routes:
  POST /v1/images/tasks              queue one generation/edit
  GET  /v1/images/tasks              list this caller's tasks
  GET  /v1/images/tasks/{task_id}    read one task, including finished media
"""

from __future__ import annotations

import logging
import time
from typing import Optional, Tuple

from aiohttp import web

from .driver_base import MuseDriver
from .http_common import (
    DRIVER_KEY,
    SECRET_KEY,
    check_auth,
    error_response,
    IMAGE_STORE_KEY,
    read_json,
    unauthorized,
)
from .image_task_store import ImageTaskRegistry, spawn
from .image_tasks import (
    STATUS_COMPLETED,
    ImageTask,
    key_digest,
    queue_capacity,
    request_digest,
    validate_image_request,
)
from .media_protocol import ImageRequest

logger = logging.getLogger("muse_worker.image_tasks.http")

MAX_IDEMPOTENCY_KEY = 256


def _registry(request: web.Request) -> ImageTaskRegistry:
    return request.app[IMAGE_STORE_KEY]


def task_payload(task: ImageTask) -> dict:
    """One task record; finished results carry the media the caller asked for."""
    body = {
        "status": "ok",
        "id": task.id,
        "task_id": task.id,
        "object": "image.task",
        "task_status": task.status,
        "stage": task.stage,
        "model": task.model,
        "progress": task.progress,
        "created_at": task.created_at,
        "updated_at": task.updated_at,
        "response_format": task.response_format,
    }
    if task.error:
        body["error"] = task.error
        body["error_code"] = task.error_code
    if task.status == STATUS_COMPLETED and task.result:
        body["result"] = task.result
        body["created"] = task.result.get("created") or int(time.time())
        body["data"] = task.result.get("data") or []
        body["usage"] = task.result.get("usage") or {}
        if task.result.get("thread_url"):
            body["thread_url"] = task.result["thread_url"]
    return body


def _bad_request(message: str) -> web.Response:
    return error_response(message, "invalid_request", 400)


async def queue_image_request(
    request: web.Request,
    image_request: ImageRequest,
    edit: bool,
    idempotency_key: str,
) -> Tuple[Optional[ImageTask], Optional[web.Response]]:
    """Validate, deduplicate and start one job. Returns (task, error response)."""
    if edit:
        image_request.mode = "edit"
    invalid = validate_image_request(image_request, edit)
    if invalid:
        return None, _bad_request(invalid)

    key = (idempotency_key or "").strip()
    if len(key) > MAX_IDEMPOTENCY_KEY:
        return None, _bad_request("Idempotency-Key too long")
    key_hash = key_digest(key)
    digest = request_digest(image_request)

    registry = _registry(request)
    existing = registry.find_by_key(key_hash)
    if existing is not None:
        if existing.request_hash and existing.request_hash != digest:
            return None, error_response(
                "Idempotency-Key reused with a different request", "conflict", 409)
        return existing, None

    if registry.active_count() >= queue_capacity():
        return None, error_response("image queue is full; retry later", "queue_full", 429)

    task = registry.create(ImageTask(
        caller_id=image_request.caller_id,
        request_id=image_request.request_id,
        model=image_request.model,
        prompt=image_request.prompt,
        response_format=image_request.response_format,
        idempotency_key=key_hash,
        request_hash=digest,
    ))
    driver: MuseDriver = request.app[DRIVER_KEY]
    spawn(driver, registry, image_request, task)
    return registry.get(task.id) or task, None


async def handle_create_generation_task(request: web.Request) -> web.Response:
    return await _create_task(request, edit=False)


async def handle_create_edit_task(request: web.Request) -> web.Response:
    return await _create_task(request, edit=True)


async def _create_task(request: web.Request, edit: bool) -> web.Response:
    if not check_auth(request, request.app[SECRET_KEY]):
        return unauthorized()
    payload, error = await read_json(request)
    if error is not None:
        return error
    try:
        image_request = ImageRequest.from_dict(payload)
    except Exception as exc:  # noqa: BLE001
        return _bad_request(f"invalid image request: {exc}")
    task, failure = await queue_image_request(
        request, image_request, edit, request.headers.get("Idempotency-Key", ""))
    if failure is not None:
        return failure
    return web.json_response(task_payload(task), status=202)


def _owned_task(request: web.Request) -> Tuple[Optional[ImageTask], Optional[web.Response]]:
    if not check_auth(request, request.app[SECRET_KEY]):
        return None, unauthorized()
    task_id = (request.match_info.get("task_id") or "").strip()
    caller_id = (request.query.get("caller_id") or "").strip()
    if not task_id:
        return None, _bad_request("task id is required")
    task = _registry(request).get(task_id, caller_id)
    if task is None:
        return None, error_response("image task not found", "not_found", 404)
    return task, None


async def handle_image_task_status(request: web.Request) -> web.Response:
    task, error = _owned_task(request)
    if error is not None:
        return error
    return web.json_response(task_payload(task))


async def handle_image_task_list(request: web.Request) -> web.Response:
    if not check_auth(request, request.app[SECRET_KEY]):
        return unauthorized()
    caller_id = (request.query.get("caller_id") or "").strip()
    try:
        limit = int(request.query.get("limit") or "50")
    except ValueError:
        limit = 50
    tasks = _registry(request).list(caller_id, limit=limit)
    return web.json_response({"status": "ok", "data": [task_payload(task) for task in tasks]})


def add_image_task_routes(app: web.Application) -> None:
    app.router.add_post("/v1/images/tasks", handle_create_generation_task)
    app.router.add_post("/v1/images/tasks/edits", handle_create_edit_task)
    app.router.add_get("/v1/images/tasks", handle_image_task_list)
    app.router.add_get("/v1/images/tasks/{task_id}", handle_image_task_status)
