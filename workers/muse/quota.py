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
import unicodedata

logger = logging.getLogger("muse_worker.quota")

CLICK_TIMEOUT = float(8.0)
DIALOG_TIMEOUT = float(12.0)
POLL_SECONDS = float(0.2)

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

PLAN_LABEL = re.compile(r".{1,60}?(?:\s+plan|計劃|计划|方案)", re.I)
RESET_EN = re.compile(r"Weekly limit resets? on ([^\n]+)", re.I)
RESET_ZH = re.compile(
    r"(?:每(?:週|周|星期)|週|周)(?:上限|限額|限额|額度|额度)"
    r"(?:會|会|將|将)?(?:於|于|在)\s*([^\n]+?)\s*(?:重設|重置)")
EXTRA_TOKENS = re.compile(
    r"^(?:(?:Additional|Extra)\s+tokens"
    r"|(?:額外|额外|追加)(?:的)?\s*(?:符元|符記|代幣|代币|令牌|憑證|凭证|tokens))",
    re.I)
PERCENT_EN = re.compile(r"(\d+(?:\.\d+)?)\s*%\s*(?:used\b|已(?:使)?用)", re.I)
PERCENT_ZH = re.compile(r"已(?:使)?用\s*(\d+(?:\.\d+)?)\s*%")
LEFT_PARENS = re.compile(r"\(([^)]+)\)")
NEVER_EXPIRES = re.compile(r"Never expires|永不過期|永不过期", re.I)
USAGE_HEADINGS = ("usage", "用量", "使用量")
STOP_HEADINGS = ("language", "语言", "語言")


def _is_heading(line: str, headings: tuple[str, ...]) -> bool:
    return line.lower() in headings


def _percentage(line: str):
    match = PERCENT_EN.search(line) or PERCENT_ZH.search(line)
    if not match:
        return None
    value = float(match.group(1))
    if not 0 <= value <= 100:
        return None
    return int(value) if value.is_integer() else value


def parse_quota_text(raw: str) -> dict:
    """Parse the Usage dialog text in any of the three supported locales."""
    normalized = unicodedata.normalize("NFKC", raw or "")
    lines = [line.strip() for line in normalized.splitlines() if line.strip()]
    # Skip account/profile text that appears before the Usage section.
    start = next((i + 1 for i, line in enumerate(lines) if _is_heading(line, USAGE_HEADINGS)), 0)
    lines = lines[start:]
    stop = next((i for i, line in enumerate(lines) if _is_heading(line, STOP_HEADINGS)), len(lines))
    lines = lines[:stop]

    result: dict = {"raw": "\n".join(lines[:40])}
    for line in lines:
        if PLAN_LABEL.fullmatch(line):
            result["plan"] = line
            break

    text = "\n".join(lines)
    reset = RESET_EN.search(text) or RESET_ZH.search(text)
    if reset:
        result["weekly_reset"] = reset.group(1).strip()

    extra_at = next((i for i, line in enumerate(lines) if EXTRA_TOKENS.match(line)), len(lines))
    for line in lines[:extra_at]:
        value = _percentage(line)
        if value is not None:
            result["weekly_used_pct"] = value
            break
    for line in lines[extra_at:]:
        value = _percentage(line)
        if value is not None:
            result["extra_used_pct"] = value
            left = LEFT_PARENS.search(line)
            if left:
                result["extra_left"] = left.group(1).strip()
            break
    if NEVER_EXPIRES.search(text):
        result["extra_expires"] = "never"

    # A plan label alone is not a successful read; the caller keeps its cache.
    result["found"] = "weekly_used_pct" in result
    return result


async def _click_when_found(page, script: str, error: str, timeout: float = CLICK_TIMEOUT) -> None:
    deadline = time.monotonic() + timeout
    while True:
        point = await page.evaluate(script)
        if isinstance(point, str):
            point = json.loads(point) if point else None
        if point:
            await page.mouse.click(point["x"], point["y"])
            return
        if time.monotonic() >= deadline:
            raise TimeoutError(error)
        await asyncio.sleep(0.15)


async def dismiss_ui(page) -> None:
    """A failed lookup can leave a menu open; close menus and dialogs."""
    for _ in range(2):
        try:
            await page.evaluate(CLOSE_UI_JS)
        except Exception as exc:  # noqa: BLE001
            logger.debug("dismissing the Muse settings UI failed (%s)", type(exc).__name__)
            return
        await asyncio.sleep(0.1)


async def read_quota(page) -> dict:
    """Open Settings → Usage and parse it. Raises TimeoutError when unreadable."""
    try:
        await _click_when_found(page, SETTINGS_BUTTON_JS, "Muse Settings entry was not found")
        await _click_when_found(page, SETTINGS_ITEM_JS, "Muse Settings menu item was not found")
        deadline = time.monotonic() + DIALOG_TIMEOUT
        while True:
            parsed = parse_quota_text(await page.evaluate(DIALOG_TEXT_JS) or "")
            if parsed["found"]:
                return parsed
            if time.monotonic() >= deadline:
                raise TimeoutError("usage panel did not show a used percentage")
            await asyncio.sleep(POLL_SECONDS)
    finally:
        await dismiss_ui(page)
