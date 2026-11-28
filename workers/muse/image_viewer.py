"""Fetch the full-size picture behind a chat thumbnail.

muse.ai has rendered only a ~498px blob thumbnail inside the chat bubble since
2026-11-19; the original is loaded by the image viewer. Parity with muse2api
#62: click the bubble's viewer button, read the largest picture that appears,
close the viewer, and fall back to the thumbnail when that is impossible.

Every step is best-effort: a viewer that will not open is a logged fallback,
never a lost generation.
"""

from __future__ import annotations

import asyncio
import json
import logging
import time
from typing import Awaitable, Callable, Optional, Tuple

logger = logging.getLogger("muse_worker.viewer")

# A thumbnail's long edge; anything at or above this is already the original.
FULL_IMAGE_MIN_LONG_EDGE = 1000
VIEWER_TIMEOUT = float(20.0)
VIEWER_POLL = 0.5
VIEWER_STABLE_READS = 2

OPEN_VIEWER_JS = """(src) => {
    const img = [...document.querySelectorAll('img')]
        .find(m => (m.currentSrc || m.src || '') === src);
    if (!img) return 'no-thumbnail';
    const box = img.closest('[data-testid^="hatch-chat-attachment-presentation-"]');
    const button = img.closest('button,[role=button]');
    if (!button || !box || !box.contains(button)) return 'no-button';
    if (button.disabled || button.getAttribute('aria-disabled') === 'true') return 'disabled';
    button.click();
    return 'clicked';
}"""

VIEWER_IMG_JS = """(src, minW) => {
    let best = null;
    document.querySelectorAll('img').forEach(m => {
        const s = m.currentSrc || m.src || '';
        if (!s || s === src || !m.complete || !(m.naturalWidth > minW)) return;
        if (m.closest('[data-testid^="hatch-chat-attachment-presentation-"]')) return;
        const area = m.naturalWidth * m.naturalHeight;
        if (!best || area > best.area) {
            best = {src: s, w: m.naturalWidth, h: m.naturalHeight, area,
                    dialog: !!m.closest('[role=dialog],[aria-modal=true]')};
        }
    });
    return best ? JSON.stringify(best) : '';
}"""

CLOSE_VIEWER_JS = """() => {
    const target = document.activeElement || document.body;
    ['keydown', 'keyup'].forEach(kind => target.dispatchEvent(new KeyboardEvent(kind, {
        key: 'Escape', code: 'Escape', keyCode: 27, which: 27, bubbles: true, cancelable: true,
    })));
    return true;
}"""


async def close_viewer(page) -> None:
    try:
        await page.evaluate(CLOSE_VIEWER_JS)
    except Exception as exc:  # noqa: BLE001
        logger.debug("closing the Muse image viewer failed (%s)", type(exc).__name__)


async def full_image_src(page, src: str, width: int, height: int,
                         timeout: float = VIEWER_TIMEOUT) -> Optional[dict]:
    """Largest picture behind ``src``, or None to keep using the thumbnail."""
    if not src or not width or max(width, height) >= FULL_IMAGE_MIN_LONG_EDGE:
        return None
    try:
        opened = await page.evaluate(OPEN_VIEWER_JS, src)
    except Exception as exc:  # noqa: BLE001
        opened = "error: %s" % type(exc).__name__
    if opened != "clicked":
        logger.warning("image is only %sx%s and the viewer did not open (%s); returning the thumbnail",
                       width, height, opened)
        return None
    best, stable = None, 0
    deadline = time.monotonic() + timeout
    try:
        while time.monotonic() < deadline:
            await asyncio.sleep(VIEWER_POLL)
            try:
                raw = await page.evaluate(VIEWER_IMG_JS, src, width)
                current = json.loads(raw) if raw else None
            except Exception:  # noqa: BLE001
                current = None
            if not current:
                continue
            if best and current.get("src") == best.get("src"):
                stable += 1
            else:
                best, stable = current, 0
            if stable >= VIEWER_STABLE_READS:
                break
    finally:
        await close_viewer(page)
    if not best:
        logger.warning("no picture larger than %sx%s appeared in the viewer; returning the thumbnail",
                       width, height)
    return best


async def fetch_full_image(
    page,
    read_bytes: Callable[[str], Awaitable[Tuple[bytes, str]]],
    src: str,
    width: int,
    height: int,
    timeout: float = VIEWER_TIMEOUT,
) -> Optional[Tuple[bytes, str, int, int]]:
    """Return (bytes, mime, width, height) for the original, or None."""
    best = await full_image_src(page, src, width, height, timeout)
    if not best:
        return None
    try:
        data, mime = await read_bytes(best["src"])
    except Exception as exc:  # noqa: BLE001
        logger.warning("original image could not be read (%s); returning the thumbnail",
                       type(exc).__name__)
        return None
    if not mime.startswith("image/"):
        return None
    return data, mime, int(best.get("w") or 0), int(best.get("h") or 0)
