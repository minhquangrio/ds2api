"""Streaming event helpers for Hatch Noise chat, image, and video execution."""

from __future__ import annotations

import asyncio
from typing import Any, AsyncIterator, List

from .browser_session import DriverFailure
from .noise_media import MediaRef, extract_media_refs
from .noise_transport import CHAT_CAPABILITIES, HatchConnection, NoiseRpcError


def subscribe_params(session_id: str) -> dict[str, Any]:
    return {
        "session_id": session_id,
        "after_stream_seq": 0,
        "after_chat_event_seq": 0,
        "capabilities": list(CHAT_CAPABILITIES),
    }


def extract_transcript_text(payload: dict[str, Any]) -> str:
    transcript = payload.get("transcript")
    if not isinstance(transcript, dict):
        return ""
    parts: List[str] = []
    for msg in transcript.get("messages") or []:
        if not isinstance(msg, dict) or msg.get("role") != "assistant":
            continue
        for block in msg.get("content") or []:
            if isinstance(block, dict) and block.get("type") == "text" and isinstance(block.get("text"), str):
                parts.append(block["text"])
    return "".join(parts)


def extract_history_text(history: Any) -> str:
    if not isinstance(history, dict):
        return ""
    events = (history.get("result") or {}).get("chat_events") or []
    parts: List[str] = []
    for ev in events:
        if isinstance(ev, dict) and ev.get("role") == "assistant":
            text = ev.get("display_text") or (ev.get("payload") or {}).get("content") or ""
            if isinstance(text, str) and text.strip():
                parts.append(text.strip())
    return "\n\n".join(parts)


async def _subscribe_thread(conn: HatchConnection, session_id: str) -> AsyncIterator[dict]:
    """Subscribe to a newly started thread, retrying brief 404/502/503 startup races."""
    params = subscribe_params(session_id)
    for attempt in range(4):
        yielded = False
        try:
            async for ev in conn.subscribe("POST", "/chat/subscribe", params):
                yielded = True
                yield ev
            return
        except NoiseRpcError as exc:
            if yielded or exc.rpc_status not in {404, 502, 503} or attempt == 3:
                raise
            await asyncio.sleep(0.5)


async def stream_chat_deltas(conn: HatchConnection, session_id: str) -> AsyncIterator[tuple[str, bool]]:
    """Yield `(text_delta, is_final_chunk)` pairs from `/chat/subscribe` + history fallback."""
    emitted_chunks: List[str] = []
    emitted_by_msg: dict[str, bool] = {}
    last_msg_id: str | None = None

    async for ev in _subscribe_thread(conn, session_id):
        ev_name = ev.get("event")
        pl = ev.get("payload") or {}
        if ev_name == "delta.text_append":
            msg_id = str(pl.get("message_id") or "")
            delta = pl.get("text") or ""
            if delta:
                if last_msg_id and msg_id != last_msg_id and emitted_chunks:
                    emitted_chunks.append("\n\n")
                    yield "\n\n", False
                last_msg_id = msg_id
                emitted_by_msg[msg_id] = True
                emitted_chunks.append(delta)
                yield delta, False
        elif ev_name == "delta.message_done":
            msg_id = str(pl.get("message_id") or "")
            if pl.get("status") in {"failed", "error", "cancelled"}:
                raise DriverFailure("Muse generation failed", "upstream_error", 502)
            if not emitted_by_msg.get(msg_id):
                fallback = extract_transcript_text(pl)
                if fallback:
                    if last_msg_id and msg_id != last_msg_id and emitted_chunks:
                        emitted_chunks.append("\n\n")
                        yield "\n\n", False
                    last_msg_id = msg_id
                    emitted_by_msg[msg_id] = True
                    emitted_chunks.append(fallback)
                    yield fallback, False
        elif ev_name == "task.status":
            status = str(pl.get("status") or "").lower()
            if status in {"failed", "error", "cancelled"}:
                raise DriverFailure(f"Muse task ended with status={status}", "upstream_error", 502)
            if status in {"completed", "done"}:
                break

    full_text = "".join(emitted_chunks)
    if not full_text:
        hist = await conn.request("GET", "/chat/history", {"session_id": session_id, "limit": 20})
        hist.raise_for_status()
        full_text = extract_history_text(hist.json())
        if full_text:
            yield full_text, False
    if not full_text:
        raise DriverFailure("Muse returned an empty response", "upstream_timeout", 504)
    yield full_text, True


async def collect_media_refs(
    conn: HatchConnection, session_id: str, target_kind: str, *, poll_fallback: bool = False
) -> List[MediaRef]:
    """Wait for generated image or video references on a Hatch session."""
    presentation_refs: List[MediaRef] = []
    other_refs: List[MediaRef] = []
    task_completed = False

    async for ev in _subscribe_thread(conn, session_id):
        ev_name = ev.get("event")
        pl = ev.get("payload") or {}
        if ev_name == "delta.presentation" and pl.get("kind") == target_kind:
            presentation_refs.extend(extract_media_refs(pl, target_kind))
        elif ev_name in {"delta.message_done", "message.assistant"}:
            other_refs.extend(extract_media_refs(pl, target_kind))
        elif ev_name == "task.status":
            status = str(pl.get("status") or "").lower()
            if status in {"failed", "error", "cancelled"}:
                raise DriverFailure(f"Muse task ended with status={status}", "upstream_error", 502)
            if status in {"completed", "done"}:
                task_completed = True
                break

    hist_resp = await conn.request("GET", "/chat/history", {"session_id": session_id, "limit": 40})
    hist_resp.raise_for_status()
    hist_refs = extract_media_refs(hist_resp.json(), target_kind)
    max_polls = 3 if task_completed else 10**6
    polls = 0
    while poll_fallback and not presentation_refs and not other_refs and not hist_refs and polls < max_polls:
        polls += 1
        await asyncio.sleep(2.0 if task_completed else 3.0)
        hist_resp = await conn.request("GET", "/chat/history", {"session_id": session_id, "limit": 40})
        hist_resp.raise_for_status()
        hist_refs = extract_media_refs(hist_resp.json(), target_kind)

    merged: dict[str, MediaRef] = {}
    for ref in [*presentation_refs, *other_refs, *hist_refs]:
        merged.setdefault(ref.identity, ref)
    return list(merged.values())
