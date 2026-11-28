"""Parse the Muse.ai Usage panel text.

muse.ai publishes no usage API: the numbers are the dialog rendered by
Settings → Usage, localized into English, Traditional Chinese and Simplified
Chinese. This module is pure text handling so it is unit-testable without a
browser; ``quota.py`` drives the page and delegates parsing here.
"""

from __future__ import annotations

import re
import unicodedata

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


