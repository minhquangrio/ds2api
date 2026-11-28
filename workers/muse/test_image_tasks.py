"""Offline tests for asynchronous image tasks and full-size retrieval.

Covers the muse2api-parity surface only: the durable task registry, the
``/v1/images/tasks`` routes (idempotency, ownership, queue cap), and the viewer
that upgrades a chat thumbnail to the original picture. No network, no Chromium.
"""

from __future__ import annotations

import asyncio
import base64
import tempfile
from pathlib import Path

import pytest
from aiohttp import web
from aiohttp.test_utils import AioHTTPTestCase

from .driver_mock import MockMuseDriver
from .image_task_store import ImageTaskRegistry
from .image_tasks import (
    ImageTask,
    key_digest,
    queue_capacity,
    validate_image_request,
)
from .image_viewer import (
    CLOSE_VIEWER_JS,
    OPEN_VIEWER_JS,
    VIEWER_IMG_JS,
    fetch_full_image,
    full_image_src,
)
from .job_store import BlobStore, JobRegistry
from .media_protocol import ImageRequest
from .mock_media import build_png_bytes
from .protocol import AccountInfo
from .server import create_app

PNG = build_png_bytes()
PNG_B64 = base64.b64encode(PNG).decode("ascii")
ACCOUNT = {"account_id": "acc", "cookies": "hatch_sess=ok"}
HEADERS = {"X-Worker-Secret": "test-secret-123"}


def image_payload(prompt: str = "a red fox", **extra) -> dict:
    return {"request_id": "r", "account": ACCOUNT, "model": "muse-image",
            "prompt": prompt, "caller_id": "caller:me", **extra}


# --------------------------------------------------------------------------
# Registry


def test_registry_is_durable_and_owner_scoped() -> None:
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        store = ImageTaskRegistry(root, BlobStore(root))
        task = store.create(ImageTask(caller_id="caller:me", prompt="cat"))
        store.update(task)

        assert store.get(task.id, "caller:me") is not None
        assert store.get(task.id, "caller:other") is None
        assert [t.id for t in store.list("caller:me")] == [task.id]

        revived = ImageTaskRegistry(root, BlobStore(root)).get(task.id, "caller:me")
        assert revived is not None
        # A restart never pretends an interrupted generation is still running.
        assert revived.status == "interrupted" and revived.error_code == "job_interrupted"


def test_registry_matches_idempotency_keys() -> None:
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        store = ImageTaskRegistry(root, BlobStore(root))
        task = store.create(ImageTask(caller_id="caller:me", idempotency_key=key_digest("k1")))
        assert store.find_by_key(key_digest("k1")) is task
        assert store.find_by_key(key_digest("k2")) is None
        assert store.find_by_key("") is None


def test_registry_purges_expired_media() -> None:
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        store = ImageTaskRegistry(root, BlobStore(root))
        task = store.create(ImageTask(caller_id="caller:me"))
        media_id = store.blobs.store(PNG, "image/png")
        task.status = "completed"
        task.result = {"data": [{"media_id": media_id}]}
        store.update(task)
        # A terminal record older than the TTL is eligible for cleanup.
        task.updated_at = 1.0

        assert store.purge_expired() == 1
        assert store.blobs.read(media_id) is None


def test_queue_capacity_defaults_to_eight(monkeypatch) -> None:
    monkeypatch.delenv("MUSE_IMAGE_QUEUE_MAX", raising=False)
    assert queue_capacity() == 8
    monkeypatch.setenv("MUSE_IMAGE_QUEUE_MAX", "2")
    assert queue_capacity() == 2
    monkeypatch.setenv("MUSE_IMAGE_QUEUE_MAX", "nonsense")
    assert queue_capacity() == 8


def test_validate_image_request_rejects_bad_jobs() -> None:
    base = ImageRequest(request_id="r", account=AccountInfo("acc", "hatch_sess=ok"), prompt="cat")
    assert validate_image_request(base, edit=False) is None
    assert "muse-image" in (validate_image_request(ImageRequest(
        request_id="r", account=base.account, prompt="cat", model="muse-spark"), False) or "")
    assert "n must be" in (validate_image_request(ImageRequest(
        request_id="r", account=base.account, prompt="cat", n=9), False) or "")
    assert "reference" in (validate_image_request(base, edit=True) or "")


# --------------------------------------------------------------------------
# Routes


class ImageTaskServerTestCase(AioHTTPTestCase):
    async def get_application(self) -> web.Application:
        root = Path(tempfile.mkdtemp())
        self.store = JobRegistry(root, BlobStore(root))
        self.driver = MockMuseDriver(chunk_delay=0.001)
        return create_app(driver=self.driver, secret="test-secret-123", store=self.store)

    async def _wait(self, task_id: str, caller: str = "caller:me") -> dict:
        body: dict = {}
        for _ in range(60):
            resp = await self.client.get(
                f"/v1/images/tasks/{task_id}?caller_id={caller}", headers=HEADERS)
            body = await resp.json()
            if body.get("task_status") in ("completed", "failed", "interrupted"):
                return body
            await asyncio.sleep(0.02)
        return body

    async def test_create_poll_and_result(self) -> None:
        resp = await self.client.post("/v1/images/tasks", json=image_payload(), headers=HEADERS)
        assert resp.status == 202
        created = await resp.json()
        assert created["task_status"] == "queued" and created["object"] == "image.task"
        assert "data" not in created

        done = await self._wait(created["id"])
        assert done["task_status"] == "completed" and done["progress"] == 100
        item = done["data"][0]
        assert base64.b64decode(item["b64_json"]) == PNG
        assert item["content_type"] == "image/png"

    async def test_idempotency_key_reuses_the_task_and_rejects_a_changed_body(self) -> None:
        headers = {**HEADERS, "Idempotency-Key": "k1"}
        first = await self.client.post("/v1/images/tasks", json=image_payload(), headers=headers)
        second = await self.client.post("/v1/images/tasks", json=image_payload(), headers=headers)
        assert (await first.json())["id"] == (await second.json())["id"]

        changed = await self.client.post(
            "/v1/images/tasks", json=image_payload("a blue fox"), headers=headers)
        assert changed.status == 409
        assert (await changed.json())["code"] == "conflict"

    async def test_owner_isolation_and_listing(self) -> None:
        created = await (await self.client.post(
            "/v1/images/tasks", json=image_payload(), headers=HEADERS)).json()
        await self._wait(created["id"])

        foreign = await self.client.get(
            f"/v1/images/tasks/{created['id']}?caller_id=caller:other", headers=HEADERS)
        assert foreign.status == 404

        listed = await self.client.get("/v1/images/tasks?caller_id=caller:me", headers=HEADERS)
        assert [t["id"] for t in (await listed.json())["data"]] == [created["id"]]

    async def test_edit_task_requires_references(self) -> None:
        resp = await self.client.post("/v1/images/tasks/edits", json=image_payload(), headers=HEADERS)
        assert resp.status == 400
        assert "reference" in (await resp.json())["error"]

    async def test_queue_full_answers_429(self) -> None:
        self.driver.chunk_delay = 0.3
        responses = [await self.client.post("/v1/images/tasks", json=image_payload(f"cat {i}"),
                                            headers=HEADERS) for i in range(queue_capacity() + 1)]
        assert responses[-1].status == 429
        assert (await responses[-1].json())["code"] == "queue_full"


# --------------------------------------------------------------------------
# Viewer


class ViewerPage:
    """Dispatches on JS constant identity, like the engine fakes."""

    def __init__(self, opens: str = "clicked", full: dict | None = None) -> None:
        self.opens = opens
        self.full = full
        self.closed = 0
        self.reads = 0

    async def evaluate(self, script, *args):
        if script == OPEN_VIEWER_JS:
            return self.opens
        if script == VIEWER_IMG_JS:
            self.reads += 1
            return json_dumps(self.full)
        if script == CLOSE_VIEWER_JS:
            self.closed += 1
            return True
        raise AssertionError(script)


def json_dumps(value) -> str:
    import json

    return json.dumps(value) if value else ""


@pytest.mark.asyncio
async def test_viewer_is_skipped_for_an_already_large_image() -> None:
    page = ViewerPage()
    assert await full_image_src(page, "blob:x", 1344, 1792) is None
    assert page.reads == 0


@pytest.mark.asyncio
async def test_viewer_returns_the_largest_picture(monkeypatch) -> None:
    import workers.muse.image_viewer as viewer

    monkeypatch.setattr(viewer, "VIEWER_POLL", 0.001)
    monkeypatch.setattr(viewer, "VIEWER_TIMEOUT", 0.2)
    page = ViewerPage(full={"src": "blob:full", "w": 1344, "h": 1792, "area": 1, "dialog": True})
    best = await full_image_src(page, "blob:thumb", 498, 664)
    assert best and best["src"] == "blob:full" and page.closed == 1


@pytest.mark.asyncio
async def test_viewer_falls_back_when_it_will_not_open(monkeypatch) -> None:
    page = ViewerPage(opens="no-button", full={"src": "blob:full", "w": 1, "h": 1, "area": 1})
    assert await full_image_src(page, "blob:thumb", 498, 664) is None


@pytest.mark.asyncio
async def test_fetch_full_image_returns_bytes_and_dimensions() -> None:
    page = ViewerPage(full={"src": "blob:full", "w": 1344, "h": 1792, "area": 9})

    async def read(src: str):
        assert src == "blob:full"
        return PNG, "image/png"

    result = await fetch_full_image(page, read, "blob:thumb", 498, 664)
    assert result is not None
    data, mime, width, height = result
    assert data == PNG and mime == "image/png" and (width, height) == (1344, 1792)


# --------------------------------------------------------------------------
# Quota panel parsing


def test_quota_parser_reads_the_english_panel() -> None:
    from .quota_text import parse_quota_text

    parsed = parse_quota_text("""Account
someone@example.com
Usage
Free plan
Weekly limit resets on Sep 30
1% used
Additional tokens
Never expires
0% used (2B tokens left)
Language
English
""")
    assert parsed["plan"] == "Free plan"
    assert parsed["weekly_reset"] == "Sep 30"
    assert parsed["weekly_used_pct"] == 1
    assert parsed["extra_used_pct"] == 0
    assert parsed["extra_left"] == "2B tokens left"
    assert parsed["extra_expires"] == "never"
    assert parsed["found"] is True


def test_quota_parser_reads_the_localized_panel() -> None:
    from .quota_text import parse_quota_text

    traditional = parse_quota_text("""帳號
usage
Free plan
每週上限將於 Sep 30 重設
已使用 1%
額外 tokens
永不過期
已使用 0% (2B tokens left)
語言
""")
    assert traditional["weekly_used_pct"] == 1
    assert traditional["extra_left"] == "2B tokens left"

    simplified = parse_quota_text("""用量
Free plan
每周上限将于 Sep 30 重置
已使用 12%
额外 tokens
永不过期
已使用 3% (500M tokens left)
语言
""")
    assert simplified["weekly_used_pct"] == 12
    assert simplified["extra_used_pct"] == 3
    assert simplified["extra_left"] == "500M tokens left"


def test_quota_parser_never_invents_a_percentage() -> None:
    from .quota_text import parse_quota_text

    # A plan label alone is not a successful read: the caller keeps its cache.
    parsed = parse_quota_text("Usage\nFree plan\nAdditional tokens\nNever expires\n")
    assert parsed["plan"] == "Free plan"
    assert parsed["found"] is False
    assert "weekly_used_pct" not in parsed


def test_probe_quota_flag_reads_the_usage_fixture() -> None:
    driver = MockMuseDriver(chunk_delay=0)

    async def run() -> tuple[dict, dict]:
        account = AccountInfo("acc", "hatch_sess=ok")
        plain = await driver.probe_account(account)
        with_quota = await driver.probe_account(account, check_quota=True)
        return plain.to_dict(), with_quota.to_dict()

    plain, with_quota = asyncio.run(run())
    assert "weekly_used_pct" not in (plain["quota"] or {})
    assert with_quota["quota"]["weekly_used_pct"] == 1
    assert with_quota["quota"]["plan"] == "Free plan"


def test_quota_probe_does_not_require_a_vm(monkeypatch) -> None:
    """A workspace being replaced must not turn a valid cookie into 'expired'.

    muse.ai answers `status: "unavailable"` while a VM is reassigned; a quota
    read only needs an authenticated page, so it must still succeed.
    """
    from contextlib import asynccontextmanager

    from . import driver_engine as engine
    from .driver_engine import EngineMuseDriver
    from .protocol import AccountInfo

    class FakeResponse:
        status = 200

        async def json(self):
            return {"status": "unavailable", "vm_resolution_issue": {"kind": "retryable"}}

    class FakeContext:
        async def new_page(self):
            return FakePage()

    class FakePage:
        url = "https://muse.ai/"

    @asynccontextmanager
    async def fake_context_only(self, account):
        yield FakeContext()

    async def fake_payload(context):
        return await FakeResponse().json()

    async def fake_read_quota(page):
        return {"plan": "Free plan", "weekly_used_pct": 49, "found": True}

    monkeypatch.setattr(engine.BrowserSessions, "context_only", fake_context_only)
    monkeypatch.setattr(engine.BrowserSessions, "_session_payload", staticmethod(fake_payload))
    monkeypatch.setattr(engine, "read_quota", fake_read_quota)

    driver = EngineMuseDriver()
    result = asyncio.run(driver._probe_with_quota(AccountInfo("acc", "hatch_sess=ok")))

    # The cookie is valid, so the probe succeeds even though no VM is assigned.
    assert result.status == "ok"
    assert result.quota["weekly_used_pct"] == 49
    assert result.quota["session_status"] == "unavailable"
