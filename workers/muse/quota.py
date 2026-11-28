"""Read a Muse.ai account's usage allowance from the Settings panel.

muse.ai publishes no usage API. The numbers live in Settings → Usage as
`Free plan / Weekly limit resets on Sep 30 / 1% used / Additional tokens …
(2B tokens left)`, localized into English, Traditional Chinese and Simplified
Chinese. Parity with muse2api's engine.quota(): open a disposable browser
context, click the Settings entry and its menu item, parse the dialog, then
throw the context away so a half-closed React menu cannot poison the next read.

A plan label alone is never treated as success: without a "used" percentage the
caller keeps its previous cache instead of showing invented numbers.
"""

from __future__ import annotations

import asyncio
import json
import logging
import re
import time

from .browser_session import DriverFailure
from .quota_text import parse_quota_text

logger = logging.getLogger("muse_worker.quota")

DOCK_TIMEOUT = float(30000)
DIALOG_TIMEOUT = float(15.0)
POLL_SECONDS = float(0.2)
# muse.ai intermittently renders "Something went wrong" / "Connection error"
# instead of the app; a reload usually recovers it.
HEALTH_ATTEMPTS = 10
HEALTH_TIMEOUT = float(15.0)
TOTAL_BUDGET = float(50.0)

# The app rendered an error shell instead of the workspace.
UNHEALTHY_JS = """() => {
    const text = (document.body && document.body.innerText) || "";
    return /Something went wrong|Connection error/i.test(text);
}"""

# The dock only exists after hydration; waiting on it avoids clicking a page
# that is still server-rendered.
DOCK_READY_JS = """() => {
    const visible = e => e && e.getClientRects().length > 0 &&
        getComputedStyle(e).visibility !== 'hidden';
    return [...document.querySelectorAll('[data-testid="hatch-dock-more"]')].some(visible)
        || [...document.querySelectorAll('button,[role=button]')].some(e =>
            visible(e) && ['Settings', '設定', '设置'].includes((e.getAttribute('aria-label') || '').trim()));
}"""

# Bottom-left dock: "more" button, or a button labelled Settings in any locale.
SETTINGS_BUTTON_JS = """() => {
    const visible = e => e && e.getClientRects().length > 0 &&
        getComputedStyle(e).visibility !== 'hidden';
    const labels = ['Settings', '設定', '设置'];
    const dock = [...document.querySelectorAll('[data-testid="hatch-dock-more"]')].find(visible);
    const labelled = [...document.querySelectorAll('button,[role=button]')].find(e =>
        visible(e) && labels.includes((e.getAttribute('aria-label') || '').trim()));
    const target = dock || labelled;
    if (!target) return null;
    const r = target.getBoundingClientRect();
    return {x: Math.round(r.x + r.width / 2), y: Math.round(r.y + r.height / 2)};
}"""

# Menu items may carry a shortcut suffix, for example "設定Ctrl+,".
SETTINGS_ITEM_JS = """() => {
    const visible = e => e && e.getClientRects().length > 0 &&
        getComputedStyle(e).visibility !== 'hidden';
    const labels = ['Settings', '設定', '设置'];
    const exact = e => labels.includes((e.textContent || '').trim());
    const item = [...document.querySelectorAll('[role=menuitem]')].find(e =>
        visible(e) && (exact(e) || [...e.querySelectorAll('span,div')].some(exact)))
        || [...document.querySelectorAll('[role=menu] button,[role=menu] span,[role=menu] div')]
            .find(e => visible(e) && exact(e));
    if (!item) return null;
    const r = item.getBoundingClientRect();
    return {x: Math.round(r.x + r.width / 2), y: Math.round(r.y + r.height / 2)};
}"""

DIALOG_TEXT_JS = """() => {
    const d = [...document.querySelectorAll('[role=dialog],[aria-modal=true]')]
        .find(e => e.getClientRects().length > 0 && getComputedStyle(e).visibility !== 'hidden');
    return d ? (d.innerText || '') : '';
}"""

CLOSE_UI_JS = """() => {
    const target = document.activeElement || document.body;
    ['keydown', 'keyup'].forEach(kind => target.dispatchEvent(new KeyboardEvent(kind, {
        key: 'Escape', code: 'Escape', keyCode: 27, which: 27, bubbles: true, cancelable: true,
    })));
    return true;
}"""


async def _click_dock(page) -> bool:
    """Open the dock menu.

    Two paths are tried because neither is reliable on its own: focusing the
    trigger and pressing Enter works even when a reveal wrapper intercepts
    pointer events, while a coordinate click is what opens it when the wrapper
    is mid-animation. `aria-expanded` is the only honest success signal.
    """
    trigger = page.locator('[data-testid="hatch-dock-more"]')
    if await trigger.count() == 0:
        return False
    try:
        await trigger.first.focus(timeout=4000)
        await page.keyboard.press("Enter")
    except Exception as exc:  # noqa: BLE001
        logger.debug("keyboard open failed (%s)", type(exc).__name__)
    if await page.evaluate(SETTINGS_ITEM_JS):
        return True
    try:
        box = await trigger.first.bounding_box()
    except Exception:  # noqa: BLE001
        box = None
    if box:
        await page.mouse.click(box["x"] + box["width"] / 2, box["y"] + box["height"] / 2)
    return True


async def _menu_point(page):
    """Centre of the Settings menu item, once the portal has rendered."""
    return await page.evaluate(SETTINGS_ITEM_JS)


async def _open_settings_item(page, point) -> None:
    """Click the Settings menu item, preferring the real element over a point."""
    item = page.locator('[role=menuitem]').filter(has_text=re.compile(r"^(Settings|設定|设置)$"))
    if await item.count() > 0:
        try:
            await item.first.click(timeout=5000)
            return
        except Exception as exc:  # noqa: BLE001
            logger.debug("menu item click failed (%s); using coordinates", type(exc).__name__)
    await page.mouse.click(point["x"], point["y"])


async def wait_for_app(page, deadline: float) -> None:
    """Reload until the Muse app shell is healthy, or give up.

    An error shell has no dock, so clicking it can only time out; reloading is
    the only recovery. The budget is bounded because a hard upstream outage
    must surface as quota_error instead of hanging the request.
    """
    last_error = "Muse app did not become ready"
    for _ in range(HEALTH_ATTEMPTS):
        if time.monotonic() >= deadline:
            break
        try:
            await page.goto("https://muse.ai/", wait_until="domcontentloaded", timeout=45000)
        except Exception as exc:  # noqa: BLE001
            last_error = f"Muse app did not load ({type(exc).__name__})"
            logger.warning("loading muse.ai failed (%s)", type(exc).__name__)
            await asyncio.sleep(1.0)
            continue
        if "login" in (page.url or "").lower():
            raise DriverFailure("Muse session redirected to login", "session_expired", 401)
        try:
            remaining = max(1.0, (deadline - time.monotonic()) * 1000)
            await page.wait_for_function(DOCK_READY_JS, timeout=min(HEALTH_TIMEOUT * 1000, remaining))
        except Exception:  # noqa: BLE001
            last_error = "Muse app did not become ready"
            await asyncio.sleep(0.5)
            continue
        if not await page.evaluate(UNHEALTHY_JS):
            return
        logger.warning("muse.ai rendered an error shell; reloading")
        await asyncio.sleep(0.5)
    raise TimeoutError(last_error)


async def _app_healthy(page) -> bool:
    """True when the workspace shell is rendered and has not crashed."""
    try:
        if await page.evaluate(UNHEALTHY_JS):
            return False
        return bool(await page.evaluate(SETTINGS_BUTTON_JS))
    except Exception:  # noqa: BLE001
        return False


async def dismiss_ui(page) -> None:
    """A failed lookup can leave a menu open; close menus and dialogs."""
    for _ in range(2):
        try:
            await page.evaluate(CLOSE_UI_JS)
        except Exception as exc:  # noqa: BLE001
            logger.debug("dismissing the Muse settings UI failed (%s)", type(exc).__name__)
            return
        await asyncio.sleep(0.1)


async def read_quota(page, budget: float = TOTAL_BUDGET) -> dict:
    """Open Settings → Usage and parse it. Raises TimeoutError when unreadable.

    Every failure mode seen upstream is retried: an error shell instead of the
    app, a dock that disappears mid-click, and a Settings click that crashes the
    page ("Something went wrong"). The whole call is bounded by ``budget`` so an
    upstream outage surfaces as ``quota_error`` instead of hanging the admin
    request.
    """
    deadline = time.monotonic() + budget
    last_error = "Muse Settings entry was not found"
    need_reload = True
    try:
        while time.monotonic() < deadline:
            if need_reload:
                try:
                    await wait_for_app(page, deadline)
                except TimeoutError as exc:
                    last_error = str(exc)
                    break
                need_reload = False
            if not await _click_dock(page):
                last_error = "Muse Settings entry was not found"
                need_reload = True
                continue
            # The menu renders in a portal; give Radix a few frames to mount.
            point = None
            for _ in range(10):
                await asyncio.sleep(0.2)
                point = await _menu_point(page)
                if point:
                    break
            if not point:
                # A crashed page loses the dock as well, so reload next round.
                last_error = "Muse Settings menu item was not found"
                need_reload = not await _app_healthy(page)
                await dismiss_ui(page)
                await asyncio.sleep(0.4)
                continue
            await _open_settings_item(page, point)
            panel_deadline = min(deadline, time.monotonic() + DIALOG_TIMEOUT)
            while time.monotonic() < panel_deadline:
                parsed = parse_quota_text(await page.evaluate(DIALOG_TEXT_JS) or "")
                if parsed["found"]:
                    return parsed
                await asyncio.sleep(POLL_SECONDS)
            last_error = "usage panel did not show a used percentage"
            need_reload = not await _app_healthy(page)
            await dismiss_ui(page)
            await asyncio.sleep(0.4)
        raise TimeoutError(last_error)
    finally:
        await dismiss_ui(page)
