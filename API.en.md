# DS2API API Reference

Language: [中文](API.md) | [English](API.en.md)

This document describes the actual behavior of the current Go codebase.

Docs: [Overview](README.en.md) / [Architecture](docs/ARCHITECTURE.en.md) / [Deployment](docs/DEPLOY.en.md) / [Testing](docs/TESTING.md)

---

## Table of Contents

- [Basics](#basics)
- [Configuration Best Practice](#configuration-best-practice)
- [Authentication](#authentication)
- [Route Index](#route-index)
- [Health Endpoints](#health-endpoints)
- [OpenAI-Compatible API](#openai-compatible-api)
- [Claude-Compatible API](#claude-compatible-api)
- [Gemini-Compatible API](#gemini-compatible-api)
- [Ollama API](#ollama-api)
- [Admin API](#admin-api)
- [Error Payloads](#error-payloads)
- [cURL Examples](#curl-examples)

---

## Basics

| Item | Details |
| --- | --- |
| Base URL | `http://localhost:5001` or your deployment domain |
| Default Content-Type | `application/json` |
| Health probes | `GET /healthz`, `GET /readyz` |
| CORS | Enabled (uniformly covers `/v1/*`, `/anthropic/*`, `/v1beta/models/*`, `/api/*`, and `/admin/*`; echoes the browser `Origin` when present, otherwise `*`; default allow-list includes `Content-Type`, `Authorization`, `X-API-Key`, `X-Ds2-Target-Account`, `X-Ds2-Source`, `X-Vercel-Protection-Bypass`, `X-Goog-Api-Key`, `Anthropic-Version`, `Anthropic-Beta`, and also accepts third-party preflight-requested headers such as `x-stainless-*`; `/v1/chat/completions` on Vercel Node Runtime matches the same behavior; internal-only `X-Ds2-Internal-Token` remains blocked; the opaque `null` Origin is never allowed, and `DS2API_CORS_ALLOWED_ORIGINS` can pin a strict allow-list. `/admin/*` responses carry `Cache-Control: no-store`) |

- All JSON request bodies must be valid UTF-8; malformed byte sequences are rejected on ingress with `400 invalid json`.

### 3.0 Adapter-Layer Notes

- OpenAI / Claude / Gemini protocols are now mounted on one shared `chi` router tree assembled in `internal/server/router.go`.
- Adapter responsibilities are streamlined to: **request normalization → DeepSeek invocation → protocol-shaped rendering**, reducing legacy split-logic paths.
- Tool-calling semantics are aligned between Go and Node runtime: models should output the halfwidth-pipe EPSE shell `<|EPSE|tool_calls>` → `<|EPSE|invoke name="...">` → `<|EPSE|parameter name="...">`; DS2API also accepts EPSE wrapper aliases such as `<epse|tool_calls>` and `<|tool_calls>`, common EPSE separator drift such as `<|EPSE tool_calls>`, collapsed EPSE local names such as `<EPSEtool_calls>`, control-separator drift such as `<EPSE␂tool_calls>` / raw STX `\x02`, CJK angle bracket, fullwidth-bang / ideographic-comma separator drift, PascalCase local-name drift, and trailing attribute separator drift such as `<EPS|parameter name="command"|>...〈/EPS|parameter〉`, `<！EPSE！invoke name=“Bash”>`, `<、EPSE、tool_calls>`, `<DSmartToolCalls>`, or `<EPSEtool_calls※>`, arbitrary protocol prefixes such as `<proto💥tool_calls>`, and legacy canonical XML `<tool_calls>` → `<invoke name="...">` → `<parameter name="...">`. The scanner normalizes fixed local names (`tool_calls` / `invoke` / `parameter`) with non-structural separators before or after them back to XML before parsing, and also tolerates CDATA opener drift such as `<！[CDATA[` / `<、[CDATA[`; only wrapped tool blocks or the narrow missing-opening-wrapper repair path enter the tool path, while bare `<invoke>` does not count as supported syntax. JSON literal parameter bodies are preserved as structured values, explicit empty or whitespace-only parameters are preserved as empty strings, malformed complete wrappers are released as plain text, and loose CDATA is narrowly repaired at final parse/flush when it can preserve a complete outer tool call.
- `Admin API` separates static config from runtime policy: `/admin/config*` for configuration state, `/admin/settings*` for runtime behavior.
- When upstream returns a thinking-only response with no visible text, the Go main path and the Vercel Node streaming path retry once in the same DeepSeek session: it appends the prompt suffix `"Previous reply had no visible output. Please regenerate the visible final answer or tool call now."` and sets `parent_message_id`. If that same-account retry would still end as `429 upstream_empty_output`, managed-account mode switches to the next available account, creates a fresh session, and retries the original payload once before returning 429.
- Citation/reference marker boundary: streaming output hides upstream `[citation:N]` / `[reference:N]` placeholders by default; non-stream output converts DeepSeek search reference markers into Markdown links.

---

## Configuration Best Practice

Use `config.json` as the single source of truth:

```bash
cp config.example.json config.json
# Edit config.json (keys/accounts)
```

Use it per deployment mode:

- Local run: read `config.json` directly
- Docker / Vercel: generate Base64 from `config.json`, then set `DS2API_CONFIG_JSON`, or paste raw JSON directly

```bash
DS2API_CONFIG_JSON="$(base64 < config.json | tr -d '\n')"
```

For Vercel one-click bootstrap, you can set only `DS2API_ADMIN_KEY` first, then import config at `/admin` and sync env vars from the "Vercel Sync" page.

---

## Authentication

### Business Endpoints (`/v1/*`, `/anthropic/*`, `/v1beta/models/*`)

Two header formats accepted:

| Method | Example |
| --- | --- |
| Bearer Token | `Authorization: Bearer <token>` |
| API Key Header | `x-api-key: <token>` (no `Bearer` prefix) |
| Gemini-compatible | `x-goog-api-key: <token>` or `?key=<token>` / `?api_key=<token>` |

**Auth behavior**:

- Token is in `config.keys` → **Managed account mode**: DS2API auto-selects an account via rotation
- Token is not in `config.keys` → **Direct token mode**: treated as a DeepSeek token directly

**Optional header**: `X-Ds2-Target-Account: <email_or_mobile>` — Pin a specific managed account; if the target account does not exist or the managed-account queue is exhausted, the request returns `429`, and current responses do not include `Retry-After`. If the account exists but login/refresh fails, the request returns the underlying `401` or upstream error. Without a pinned target, managed-account completion requests try one alternate-account fresh retry before returning an empty-output 429; pinned-target requests and requests with no other available account do not switch.
Gemini-compatible clients can also send `x-goog-api-key`, `?key=`, or `?api_key=` as the caller credential source.

### Admin Endpoints (`/admin/*`)

| Endpoint | Auth |
| --- | --- |
| `POST /admin/login` | Public |
| `GET /admin/verify` | `Authorization: Bearer <jwt>` (JWT only) |
| Other `/admin/*` | `Authorization: Bearer <jwt>` or `Authorization: Bearer <admin_key>` |

---

## Route Index

| Method | Path | Auth | Description |
| --- | --- | --- | --- |
| GET | `/healthz` | None | Liveness probe |
| HEAD | `/healthz` | None | Liveness probe (no body) |
| GET | `/readyz` | None | Readiness probe |
| HEAD | `/readyz` | None | Readiness probe (no body) |
| GET | `/v1/models` | None | OpenAI model list |
| GET | `/v1/models/{id}` | None | OpenAI single-model query (alias accepted) |
| POST | `/v1/chat/completions` | Business | OpenAI chat completions |
| POST | `/v1/responses` | Business | OpenAI Responses API (stream/non-stream) |
| GET | `/v1/responses/{response_id}` | Business | Query stored response (in-memory TTL) |
| POST | `/v1/embeddings` | Business | OpenAI Embeddings API |
| POST | `/v1/files` | Business | OpenAI Files upload (multipart/form-data) |
| GET | `/v1/files/{file_id}` | Business | Retrieve uploaded file status |
| POST | `/v1/images/generations` | Business | Muse text-to-image (OpenAI Images compatible) |
| POST | `/v1/images/edits` | Business | Muse reference-image edit (multipart or JSON data URI) |
| GET | `/v1/images/media/{media_id}` | Business | Fetch bytes of an image generated for this caller |
| POST | `/v1/images/tasks` | Business | Async image task (`/v1/images/tasks/edits` for reference edits), answers 202 immediately |
| GET | `/v1/images/tasks` | Business | List this caller's image tasks |
| GET | `/v1/images/tasks/{task_id}` | Business | Poll an image task; finished tasks carry `data[]` |
| POST | `/v1/videos` | Business | Submit an async Muse video job (alias `/v1/videos/generations`) |
| GET | `/v1/videos` | Business | List this caller's video jobs |
| GET | `/v1/videos/{video_id}` | Business | Poll a video job (alias `/v1/videos/generations/{id}`) |
| GET | `/v1/videos/{video_id}/content` | Business | Download the finished video bytes |
| GET | `/anthropic/v1/models` | None | Claude model list |
| POST | `/anthropic/v1/messages` | Business | Claude messages |
| POST | `/anthropic/v1/messages/count_tokens` | Business | Claude token counting |
| POST | `/v1/messages` | Business | Claude shortcut path |
| POST | `/messages` | Business | Claude shortcut path |
| POST | `/v1/messages/count_tokens` | Business | Claude token counting shortcut |
| POST | `/messages/count_tokens` | Business | Claude token counting shortcut |
| POST | `/v1beta/models/{model}:generateContent` | Business | Gemini non-stream |
| POST | `/v1beta/models/{model}:streamGenerateContent` | Business | Gemini stream |
| POST | `/v1/models/{model}:generateContent` | Business | Gemini non-stream compat path |
| POST | `/v1/models/{model}:streamGenerateContent` | Business | Gemini stream compat path |
| GET | `/api/version` | None | Ollama version endpoint |
| GET | `/api/tags` | None | Ollama model list |
| POST | `/api/show` | None | Ollama model capability query (returns `id` + `capabilities`) |
| POST | `/admin/login` | None | Admin login |
| GET | `/admin/verify` | JWT | Verify admin JWT |
| GET | `/admin/vercel/config` | Admin | Read preconfigured Vercel creds |
| GET | `/admin/config` | Admin | Read sanitized config |
| POST | `/admin/config` | Admin | Update config |
| GET | `/admin/settings` | Admin | Read runtime settings |
| PUT | `/admin/settings` | Admin | Update runtime settings (hot reload) |
| POST | `/admin/settings/password` | Admin | Update admin password and invalidate old JWTs |
| POST | `/admin/config/import` | Admin | Import config (merge/replace) |
| GET | `/admin/config/export` | Admin | Export full config (`config`/`json`/`base64`) |
| POST | `/admin/keys` | Admin | Add API key (optional `name`/`remark`) |
| PUT | `/admin/keys/{key}` | Admin | Update API key metadata |
| DELETE | `/admin/keys/{key}` | Admin | Delete API key |
| GET | `/admin/proxies` | Admin | List proxies |
| POST | `/admin/proxies` | Admin | Add proxy |
| PUT | `/admin/proxies/{proxyID}` | Admin | Update proxy (empty password keeps old secret) |
| DELETE | `/admin/proxies/{proxyID}` | Admin | Delete proxy (auto-unbind referenced accounts) |
| POST | `/admin/proxies/test` | Admin | Test proxy connectivity |
| POST | `/admin/proxies/{proxyID}/refresh` | Admin | Force a rotating proxy to fetch a new exit node |
| GET | `/admin/accounts` | Admin | Paginated account list |
| POST | `/admin/accounts` | Admin | Add account |
| PUT | `/admin/accounts/{identifier}` | Admin | Update account name/remark |
| DELETE | `/admin/accounts/{identifier}` | Admin | Delete account |
| GET | `/admin/accounts/{identifier}/quota` | Admin | Query Gemini account quota and 5h usage |
| PUT | `/admin/accounts/{identifier}/proxy` | Admin | Bind/unbind proxy for an account |
| GET | `/admin/queue/status` | Admin | Account queue status |
| POST | `/admin/accounts/test` | Admin | Test one account |
| POST | `/admin/accounts/test-all` | Admin | Test all accounts |
| POST | `/admin/accounts/sessions/delete-all` | Admin | Delete all sessions for one account |
| POST | `/admin/import` | Admin | Batch import keys/accounts |
| POST | `/admin/test` | Admin | Test API through service |
| POST | `/admin/dev/raw-samples/capture` | Admin | Fire one request and persist it as a raw sample |
| GET | `/admin/dev/raw-samples/query` | Admin | Search current in-memory capture chains by prompt keyword |
| POST | `/admin/dev/raw-samples/save` | Admin | Persist a selected in-memory capture chain as a raw sample |
| POST | `/admin/vercel/sync` | Admin | Sync config to Vercel |
| GET | `/admin/vercel/status` | Admin | Vercel sync status |
| POST | `/admin/vercel/status` | Admin | Vercel sync status / draft compare |
| GET | `/admin/export` | Admin | Export config JSON/Base64 |
| GET | `/admin/dev/captures` | Admin | Read local packet-capture entries |
| DELETE | `/admin/dev/captures` | Admin | Clear local packet-capture entries |
| GET | `/admin/chat-history` | Admin | Read server-side conversation history |
| DELETE | `/admin/chat-history` | Admin | Clear server-side conversation history |
| GET | `/admin/chat-history/{id}` | Admin | Read one server-side conversation entry |
| DELETE | `/admin/chat-history/{id}` | Admin | Delete one server-side conversation entry |
| PUT | `/admin/chat-history/settings` | Admin | Update conversation history retention limit |
| GET | `/admin/version` | Admin | Check current version and latest Release |

OpenAI `/v1/*` paths are canonical. For clients configured with the bare DS2API service URL, the same OpenAI handlers are also exposed through root shortcuts: `/models`, `/models/{id}`, `/chat/completions`, `/responses`, `/responses/{response_id}`, `/embeddings`, `/files`, and `/files/{file_id}`.

---

## Health Endpoints

### `GET /healthz`

```json
{"status": "ok"}
```

### `GET /readyz`

```json
{"status": "ready"}
```

---

## OpenAI-Compatible API

### `GET /v1/models`

No auth required. Returns the currently supported DeepSeek native model list.

**Response**:

```json
{
  "object": "list",
  "data": [
    {"id": "deepseek-v4-flash", "object": "model", "created": 1677610602, "owned_by": "deepseek", "permission": []},
    {"id": "deepseek-v4-flash-nothinking", "object": "model", "created": 1677610602, "owned_by": "deepseek", "permission": []},
    {"id": "deepseek-v4-pro", "object": "model", "created": 1677610602, "owned_by": "deepseek", "permission": []},
    {"id": "deepseek-v4-pro-nothinking", "object": "model", "created": 1677610602, "owned_by": "deepseek", "permission": []},
    {"id": "deepseek-v4-flash-search", "object": "model", "created": 1677610602, "owned_by": "deepseek", "permission": []},
    {"id": "deepseek-v4-flash-search-nothinking", "object": "model", "created": 1677610602, "owned_by": "deepseek", "permission": []},
    {"id": "deepseek-v4-vision", "object": "model", "created": 1677610602, "owned_by": "deepseek", "permission": []},
    {"id": "deepseek-v4-vision-nothinking", "object": "model", "created": 1677610602, "owned_by": "deepseek", "permission": []},
    {"id": "gemini-pro", "object": "model", "created": 1677610602, "owned_by": "google", "permission": []},
    {"id": "gemini-pro-nothinking", "object": "model", "created": 1677610602, "owned_by": "google", "permission": []},
    {"id": "gemini-flash", "object": "model", "created": 1677610602, "owned_by": "google", "permission": []},
    {"id": "gemini-flash-nothinking", "object": "model", "created": 1677610602, "owned_by": "google", "permission": []},
    {"id": "gemini-flash-lite", "object": "model", "created": 1677610602, "owned_by": "google", "permission": []},
    {"id": "gemini-flash-lite-nothinking", "object": "model", "created": 1677610602, "owned_by": "google", "permission": []}
  ]
}
```

> Note: `/v1/models` returns canonical model IDs (native DeepSeek models plus the standard Gemini models). Common aliases are accepted on input only and are not expanded here. A `-nothinking` suffix forces thinking / reasoning off regardless of what the request asks for.

> Note: `/v1/models` returns normalized DeepSeek native model IDs. Common aliases are accepted only as request input and are not expanded as separate items in this endpoint.

### Model Alias Resolution

For `chat` / `responses` / `embeddings`, DS2API follows a wide-input/strict-output policy:

1. Match DeepSeek native model IDs first.
2. Then match exact keys in `model_aliases`.
3. If the request name ends with `-nothinking`, resolve the base alias and append the corresponding no-thinking variant.
4. If still unmatched, return `invalid_request_error`. Unknown model families are not guessed heuristically; add explicit compatibility names through `model_aliases`.

Built-in aliases come from `internal/config/models.go`; `config.model_aliases` can override or add mappings at runtime. Excerpt:

- OpenAI / Codex: `gpt-4o`, `gpt-4.1`, `gpt-5`, `gpt-5.5`, `gpt-5-codex`, `gpt-5.3-codex`, `codex-mini-latest`
- OpenAI reasoning: `o1`, `o3`, `o3-deep-research`, `o4-mini`
- Claude: `claude-opus-4-6`, `claude-sonnet-4-6`, `claude-haiku-4-5`, `claude-3-5-sonnet-latest`
- Gemini standard models: `gemini-pro`, `gemini-flash`, `gemini-flash-lite`
- Gemini compatibility aliases (each resolves to one of the three above): versioned names `gemini-3.1-pro`, `gemini-3-pro`, `gemini-3-flash`, `gemini-3.1-flash`, `gemini-3.1-flash-lite`, `gemini-2.5-pro`, `gemini-2.5-flash`, `gemini-2.5-flash-lite`, `gemini-2.0-flash`, `gemini-2.0-flash-lite`, `gemini-1.5-pro`, `gemini-1.5-flash`; and tier names `gemini-pro-plus`, `gemini-pro-advanced`, `gemini-flash-plus`, `gemini-flash-advanced`, `gemini-flash-lite-plus`, `gemini-flash-lite-advanced`, `gemini-pro-vision`, `gemini-pro-latest`, `gemini-flash-latest`
- Other exact built-in aliases: `llama-3.1-70b-instruct`, `qwen-max`

Aliases with a `-nothinking` suffix also map to the corresponding forced no-thinking DeepSeek model.

Current vision support resolves only to `deepseek-v4-vision` and does not expose a separate `vision-search` variant.

Retired historical families such as `claude-1.*`, `claude-2.*`, `claude-instant-*`, and `gpt-3.5*` are explicitly rejected.

### `POST /v1/chat/completions`

> Path note: besides the canonical `/v1/chat/completions`, DS2API also accepts the root shortcut `/chat/completions`. On Vercel Runtime, `vercel.json` rewrites only the canonical `/v1/chat/completions` path to the Node streaming bridge; the root shortcut stays on the Go primary path. Use `/v1/chat/completions` on Vercel when real-time streaming is required.

**Headers**:

```http
Authorization: Bearer your-api-key
Content-Type: application/json
```

**Request body**:

| Field | Type | Required | Notes |
| --- | --- | --- | --- |
| `model` | string | ✅ | DeepSeek native models + common aliases (`gpt-5.5`, `gpt-5.4-mini`, `gpt-5.3-codex`, `o3`, `claude-opus-4-6`, `gemini-2.5-pro`, `gemini-3.1-pro`, `gemini-3-flash`, etc.); `-nothinking` suffixes force thinking / reasoning off |
| `messages` | array | ✅ | OpenAI-style messages |
| `stream` | boolean | ❌ | Default `false` |
| `tools` | array | ❌ | Function calling schema |
| `temperature`, etc. | any | ❌ | Accepted but final behavior depends on upstream |

#### Non-Stream Response

```json
{
  "id": "<chat_session_id>",
  "object": "chat.completion",
  "created": 1738400000,
  "model": "deepseek-v4-pro",
  "choices": [
    {
      "index": 0,
      "message": {
        "role": "assistant",
        "content": "final response",
        "reasoning_content": "reasoning trace (when thinking is enabled)"
      },
      "finish_reason": "stop"
    }
  ],
  "usage": {
    "prompt_tokens": 10,
    "completion_tokens": 20,
    "total_tokens": 30,
    "completion_tokens_details": {
      "reasoning_tokens": 5
    }
  }
}
```

#### Streaming (`stream=true`)

SSE format: each frame is `data: <json>\n\n`, terminated by `data: [DONE]`.

```text
data: {"id":"...","object":"chat.completion.chunk","choices":[{"delta":{"role":"assistant"},"index":0}]}

data: {"id":"...","object":"chat.completion.chunk","choices":[{"delta":{"reasoning_content":"..."},"index":0}]}

data: {"id":"...","object":"chat.completion.chunk","choices":[{"delta":{"content":"..."},"index":0}]}

data: {"id":"...","object":"chat.completion.chunk","choices":[{"delta":{},"index":0,"finish_reason":"stop"}],"usage":{...}}

data: [DONE]
```

**Field notes**:

- First delta includes `role: assistant`
- When thinking is enabled, the stream may emit `delta.reasoning_content`
- Text emits `delta.content`
- Last chunk includes `finish_reason` and `usage`
- Token counting is calculated via normalized local estimation (estimating prompt, completion, and reasoning tokens based on character/word counts); failed/interrupted endings (for example `response.failed`) may not include `usage`

#### Tool Calls

When `tools` is present, DS2API performs anti-leak handling:

**Non-stream**: If detected, returns `message.tool_calls`, `finish_reason=tool_calls`, `message.content=null`.

```json
{
  "choices": [
    {
      "index": 0,
      "message": {
        "role": "assistant",
        "content": null,
        "tool_calls": [
          {
            "id": "call_xxx",
            "type": "function",
            "function": {
              "name": "get_weather",
              "arguments": "{\"city\":\"beijing\"}"
            }
          }
        ]
      },
      "finish_reason": "tool_calls"
    }
  ]
}
```

**Stream**: Once high-confidence toolcall features are matched, DS2API emits `delta.tool_calls` immediately (without waiting for full argument closure), then keeps sending argument deltas; confirmed tool-call fragments are not forwarded as `delta.content`.

Additional notes:

- The parser treats the recommended halfwidth-pipe EPSE shell tool blocks (`<|EPSE|tool_calls>` / `<|EPSE|invoke name="...">` / `<|EPSE|parameter name="...">`), EPSE wrapper aliases (`<epse|tool_calls>`, `<|tool_calls>`), common EPSE separator drift (`<|EPSE tool_calls>` / `<|EPSE invoke>` / `<|EPSE parameter>`), collapsed EPSE local names (`<EPSEtool_calls>` / `<EPSEinvoke>` / `<EPSEparameter>`), control-separator drift (`<EPSE␂tool_calls>` / raw STX `\x02`), CJK angle bracket, fullwidth-bang / ideographic-comma separator drift, PascalCase local-name drift, and trailing attribute separator drift (`<EPS|parameter name="command"|>...〈/EPS|parameter〉` / `<！EPSE！invoke name=“Bash”>` / `<、EPSE、tool_calls>` / `<DSmartToolCalls>` / `<EPSEtool_calls※>`), arbitrary protocol prefixes (`<proto💥tool_calls>`), and legacy canonical XML tool blocks (`<tool_calls>` / `<invoke name="...">` / `<parameter name="...">`) as executable tool calls. These shells normalize non-structural separators back to XML first, while internal parsing remains XML-based; CDATA opener drift such as `<！[CDATA[` / `<、[CDATA[` is also normalized for parameter bodies. Legacy `<tools>`, `<tool_call>`, `<tool_name>`, `<param>`, `<function_call>`, `tool_use`, antml variants, and standalone JSON `tool_calls` payloads are treated as plain text; complete but malformed wrappers are also released as plain text.
- The parser no longer drops tool calls solely because parameter values are empty; explicit empty strings or whitespace-only parameters become empty strings in structured `tool_calls`. Prompting still tells the model not to emit blank parameters, and missing/empty argument rejection belongs in the tool executor or client schema validation.
- If the final visible response text is empty but the reasoning stream contains an executable tool call, Chat / Responses emits a standard OpenAI `tool_calls` / `function_call` output during finalization. If thinking/reasoning was not enabled by the client, that reasoning text is used only for detection and is not exposed as visible text or `reasoning_content`.
- `tool_calls` shown inside fenced markdown code blocks (for example, ```json ... ```) are treated as examples, not executable calls.

---

### `GET /v1/models/{id}`

No auth required. Alias values are accepted as path params (for example `gpt-4o`), and the returned object is the mapped DeepSeek model.

### `POST /v1/responses`

OpenAI Responses-style endpoint, accepting either `input` or `messages`.

| Field | Type | Required | Notes |
| --- | --- | --- | --- |
| `model` | string | ✅ | Supports native models + alias mapping |
| `input` | string/array/object | ❌ | One of `input` or `messages` is required |
| `messages` | array | ❌ | One of `input` or `messages` is required |
| `instructions` | string | ❌ | Prepended as a system message |
| `stream` | boolean | ❌ | Default `false` |
| `tools` | array | ❌ | Same tool detection/translation policy as chat |
| `tool_choice` | string/object | ❌ | Supports `auto`/`none`/`required` and forced function selection (`{"type":"function","name":"..."}`) |

**Non-stream**: Returns a standard `response` object with an ID like `resp_xxx`, and stores it in in-memory TTL cache.
If `tool_choice=required` and no valid tool call is produced, DS2API returns HTTP `422` (`error.code=tool_choice_violation`).

**Stream (SSE)**: minimal event sequence:

```text
event: response.created
data: {"type":"response.created","id":"resp_xxx","status":"in_progress",...}

event: response.output_item.added
data: {"type":"response.output_item.added","response_id":"resp_xxx","item":{"type":"message|function_call",...},...}

event: response.content_part.added
data: {"type":"response.content_part.added","response_id":"resp_xxx","part":{"type":"output_text",...},...}

event: response.output_text.delta
data: {"type":"response.output_text.delta","response_id":"resp_xxx","item_id":"msg_xxx","output_index":0,"content_index":0,"delta":"..."}

event: response.function_call_arguments.delta
data: {"type":"response.function_call_arguments.delta","response_id":"resp_xxx","call_id":"call_xxx","delta":"..."}

event: response.function_call_arguments.done
data: {"type":"response.function_call_arguments.done","response_id":"resp_xxx","call_id":"call_xxx","name":"tool","arguments":"{...}"}

event: response.content_part.done
data: {"type":"response.content_part.done","response_id":"resp_xxx",...}

event: response.output_item.done
data: {"type":"response.output_item.done","response_id":"resp_xxx","item":{"type":"message|function_call",...},...}

event: response.completed
data: {"type":"response.completed","response":{...}}

data: [DONE]
```

If `tool_choice=required` is violated in stream mode, DS2API emits `response.failed` then `[DONE]` (no `response.completed`).

> Current behavior: the parser tries to extract structured tool calls and does not enforce a hard allow-list reject; your tool executor should still validate against a whitelist before executing.

### `GET /v1/responses/{response_id}`

Business auth required. Fetches cached responses created by `POST /v1/responses` (caller-scoped; only the same key/token can read).

> Backed by in-memory TTL store. Default TTL is `900s` (configurable via `responses.store_ttl_seconds`).

### `POST /v1/embeddings`

Business auth required. Returns OpenAI-compatible embeddings shape.

| Field | Type | Required | Notes |
| --- | --- | --- | --- |
| `model` | string | ✅ | Supports native models + alias mapping |
| `input` | string/array | ✅ | Supports string, string array, token array |

> Requires `embeddings.provider`. Current supported values: `mock` / `deterministic` / `builtin` (all three use the same local deterministic implementation). If missing/unsupported, returns standard error shape with HTTP 501.

### `POST /v1/images/generations` / `POST /v1/images/edits`

Requires business auth. Served by the **muse** provider (configure `muse` plus the worker and an account with `provider: "muse"` and its `hatch_sess` cookie). Returns an OpenAI Images compatible body.

| Field | Type | Required | Notes |
| --- | --- | --- | --- |
| `model` | string | ✅ | Must be `muse-image` (or `muse/image`, `image`); chat/video models return 400 `unsupported_model` |
| `prompt` | string | ✅ | Generation or edit instruction; empty is 400 |
| `n` | int | ❌ | 1–4 (lowerable via `DS2API_IMAGES_MAX_N` / worker `MUSE_IMAGE_MAX_N`), default 1 |
| `size` | string | ❌ | `1024x1024` style or `auto`; other values are 400 |
| `aspect_ratio` | string | ❌ | `1:1` / `16:9` / `9:16` / `4:3` / `3:4` etc.; written into the upstream instruction |
| `response_format` | string | ❌ | `b64_json` (default) or `url` |
| `async` | bool | ❌ | `true` queues the job and answers 202 with a task id (same as `POST /v1/images/tasks`) |
| `idempotency_key` | string | ❌ | Same meaning as the `Idempotency-Key` header; an identical retry reuses one task |
| `image` / `file` | file or data URI | required for edits | Reference image as multipart fields `image`/`image[]`/`file`/`file[]`, or a JSON `data:image/...;base64,` string (array allowed) |

Behaviour and limits:

- Any other provider hitting these routes gets 400 `unsupported_provider`; requests never fall through to DeepSeek.
- `/v1/images/edits` also accepts JSON with data-URI references; `/v1/images/generations` is JSON only.
- References are capped at 16 MiB each (`MUSE_REFERENCE_MAX_BYTES`); the whole request body at 100 MiB.
- Only media from this call is returned: the worker opens a fresh thread (a non-empty baseline fails as `thread_isolation_error`), reads images from the last agent bubble only, and refuses to submit when the reference upload gets no visible acknowledgement (502 `upload_unconfirmed`).
- With `response_format=url`, `data[i].url` points at this gateway's `GET /v1/images/media/{media_id}`, readable only by the caller that generated it (others get 404). That ownership table is an in-process TTL (30 minutes by default), so use `b64_json` on multi-instance or Vercel deployments.
- Media never inherits the text empty-output retry: a timeout after submission only reports failure (the upstream job may already be billed); a pre-submission 429 rotates account.
- `size` / `aspect_ratio` are not upstream parameters: the muse.ai composer only takes text, so the gateway turns them into composition direction inside the prompt instead of dropping them silently.
- Images come back at full size: since 2026-11-19 muse.ai paints only a ~498px thumbnail in chat, so the worker opens the image viewer, keeps the larger picture, and falls back to the thumbnail (with a worker log line) when the viewer will not open.
- ⚠️ The media DOM selectors are not yet verified against a live Muse.ai account. Run `python scripts/muse_media_live_check.py` before publishing the capability.

### `POST /v1/images/tasks` / `POST /v1/images/tasks/edits`

Business auth, muse provider only; the body is the same as `generations` / `edits`. Use it when a reverse proxy or a serverless function budget is shorter than one generation: the call answers 202 immediately and the worker finishes and persists the job.

```
POST /v1/images/tasks
Idempotency-Key: optional-string

{"model":"muse-image","prompt":"a red fox","n":1,"aspect_ratio":"3:4"}
-> 202 {"id":"img_…","task_id":"img_…","object":"image.task","status":"queued","progress":0,"created_at":…}
```

- `status` is the job lifecycle: `queued` / `processing` / `completed` / `failed` / `interrupted`; there is no `data` before completion.
- The same `Idempotency-Key` with the same request returns the same task; a changed body under the same key returns 409 `conflict`.
- When the queue is full (default 8 queued plus running jobs, `MUSE_IMAGE_QUEUE_MAX`) the call returns 429 `queue_full`.
- A worker restart never re-runs work: in-flight tasks become `interrupted` (`error_code=job_interrupted`), and result bytes stay in `MUSE_MEDIA_DIR` under the TTL.

### `GET /v1/images/tasks/{task_id}` / `GET /v1/images/tasks`

Business auth, caller-scoped (the worker checks `caller_id`; a foreign caller gets 404). Polling returns the task object; once `completed` it carries `data[]` with the same item shape as the synchronous images endpoint (`b64_json`, or a gateway `/v1/images/media/{media_id}` URL for `response_format=url`). `GET /v1/images/tasks` lists this caller's newest tasks (`?limit=`, default 50).

### `POST /v1/videos` / `GET /v1/videos[/{id}][/content]`

Business auth, muse provider only (`model` must be `muse-video`). Video is an asynchronous job: submit returns an id immediately, the worker drives the browser in the background and persists the state.

| Field | Type | Required | Notes |
| --- | --- | --- | --- |
| `model` | string | ✅ | `muse-video` |
| `prompt` | string | ✅ | Video instruction |
| `seconds` | int | ❌ | 1–60; anything else is 400. Written into the instruction (muse.ai has no length parameter) |
| `size` | string | ❌ | Framing hint, written into the instruction |
| `aspect_ratio` | string | ❌ | `16:9` / `9:16` etc., written into the instruction |
| `input_reference` / `image` | file | ❌ | Reference frame (multipart); with several images the first is the opening frame |

- `POST /v1/videos` returns 201 with `{id, object:"video", status, progress, created_at, ...}`; status is `queued`/`processing`/`completed`/`failed`/`interrupted`. `/v1/videos/generations` and `/v1/videos/generations/{id}` are equivalent aliases.
- `GET /v1/videos/{id}` and `.../content` are caller-scoped: the worker checks `caller_id`, a foreign caller gets 404, and unfinished jobs return 409 `job_incomplete`.
- A worker restart never silently re-runs work: in-flight jobs become `interrupted` (`error_code=job_interrupted`), and result bytes live in `MUSE_MEDIA_DIR` (24-hour TTL by default).

### `POST /v1/files`

Business auth required. OpenAI Files-compatible upload endpoint; currently only `multipart/form-data` is supported.

| Field | Type | Required | Notes |
| --- | --- | --- | --- |
| `file` | file | ✅ | Binary payload |
| `purpose` | string | ❌ | Forwarded purpose field |

Constraints and behavior:

- `Content-Type` must be `multipart/form-data` (otherwise `400`).
- Total request size limit is **100 MiB** (over-limit returns `413`).
- Success returns an OpenAI `file` object (`id/object/bytes/filename/purpose/status`, etc.) and includes `account_id` for source-account tracing.

### `GET /v1/files/{file_id}`

Business auth required. Retrieves the current DeepSeek upload status for a file and returns an OpenAI `file` object. Returns `404` when no matching file is found.

---

## Claude-Compatible API

Besides `/anthropic/v1/*`, DS2API also supports shortcut paths: `/v1/messages`, `/messages`, `/v1/messages/count_tokens`, `/messages/count_tokens`.
Implementation-wise this path is unified on the OpenAI Chat Completions parse-and-translate pipeline to avoid maintaining divergent parsing chains.

### `GET /anthropic/v1/models`

No auth required.

**Response**:

```json
{
  "object": "list",
  "data": [
    {"id": "claude-sonnet-4-6", "object": "model", "created": 1715635200, "owned_by": "anthropic"},
    {"id": "claude-haiku-4-5", "object": "model", "created": 1715635200, "owned_by": "anthropic"},
    {"id": "claude-opus-4-6", "object": "model", "created": 1715635200, "owned_by": "anthropic"}
  ],
  "first_id": "claude-opus-4-6",
  "last_id": "claude-3-haiku-20240307",
  "has_more": false
}
```

> Note: the example is partial; besides the current primary aliases, the real response also includes Claude 4.x snapshots plus historical 3.x IDs and common aliases.

### `POST /anthropic/v1/messages`

**Headers**:

```http
x-api-key: your-api-key
Content-Type: application/json
anthropic-version: 2023-06-01
```

> `anthropic-version` is optional; DS2API auto-fills `2023-06-01` when absent.

**Request body**:

| Field | Type | Required | Notes |
| --- | --- | --- | --- |
| `model` | string | ✅ | For example `claude-sonnet-4-6` / `claude-opus-4-6` / `claude-haiku-4-5` (compatible with `claude-3-5-haiku-latest`), plus historical Claude model IDs |
| `messages` | array | ✅ | Claude-style messages |
| `max_tokens` | number | ❌ | Auto-filled to `8192` when omitted; not strictly enforced by upstream bridge |
| `stream` | boolean | ❌ | Default `false` |
| `system` | string | ❌ | Optional system prompt |
| `tools` | array | ❌ | Claude tool schema |
| `thinking` | object | ❌ | Anthropic thinking config; translated into downstream reasoning control, and ignored by `-nothinking` models |
| `temperature` | number | ❌ | Passed through to the downstream bridge; if `temperature` and `top_p` are both present, `temperature` wins |
| `top_p` | number | ❌ | Passed through when `temperature` is absent |
| `stop_sequences` | array | ❌ | Passed through as downstream stop sequences |
| `tool_choice` | string/object | ❌ | Supports `auto` / `none` / `required` / `{"type":"function","name":"..."}` and is translated to downstream tool choice |

> Note: `thinking`, `temperature`, `top_p`, `stop_sequences`, and `tool_choice` are translated through the compatibility bridge. Final behavior still depends on the selected model and upstream support. When both `temperature` and `top_p` are present, `temperature` takes precedence.

#### Non-Stream Response

```json
{
  "id": "msg_1738400000000000000",
  "type": "message",
  "role": "assistant",
  "model": "claude-sonnet-4-6",
  "content": [
    {"type": "text", "text": "response"}
  ],
  "stop_reason": "end_turn",
  "stop_sequence": null,
  "usage": {
    "input_tokens": 12,
    "output_tokens": 34
  }
}
```

If tool use is detected, `stop_reason` becomes `tool_use` and `content` contains `tool_use` blocks.

#### Streaming (`stream=true`)

SSE uses paired `event:` + `data:` lines. Event type is also in JSON `type`.

```text
event: message_start
data: {"type":"message_start","message":{...}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}

event: ping
data: {"type":"ping"}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":12}}

event: message_stop
data: {"type":"message_stop"}
```

**Notes**:

- Models that support thinking emit `thinking` blocks / `thinking_delta` by default; explicit thinking disablement or `-nothinking` models suppress them
- `signature_delta` is not emitted (DeepSeek does not provide verifiable thinking signatures)
- In `tools` mode, the stream avoids leaking raw tool JSON and does not force `input_json_delta`

### `POST /anthropic/v1/messages/count_tokens`

**Request**:

```json
{
  "model": "claude-sonnet-4-6",
  "messages": [
    {"role": "user", "content": "Hello"}
  ]
}
```

**Response**:

```json
{
  "input_tokens": 5
}
```

---

## Gemini-Compatible API

Supported paths:

- `/v1beta/models/{model}:generateContent`
- `/v1beta/models/{model}:streamGenerateContent`
- `/v1/models/{model}:generateContent` (compat path)
- `/v1/models/{model}:streamGenerateContent` (compat path)

Authentication is the same as other business routes (`Authorization: Bearer <token>` or `x-api-key`).
Implementation-wise this path is unified on the OpenAI Chat Completions parse-and-translate pipeline to avoid maintaining divergent parsing chains.

### `POST /v1beta/models/{model}:generateContent`

Request body accepts Gemini-style `contents` / `tools`. Model names can use aliases and are mapped to DeepSeek models.

Response uses Gemini-compatible fields, including:

- `candidates[].content.parts[].text`
- `candidates[].content.parts[].thought=true` for thinking output
- `candidates[].content.parts[].functionCall` (when tool call is produced)
- `usageMetadata` (`promptTokenCount` / `candidatesTokenCount` / `totalTokenCount`)

### `POST /v1beta/models/{model}:streamGenerateContent`

Returns SSE (`text/event-stream`), each chunk as `data: <json>`:

- regular text: incremental text chunks
- thinking: incremental chunks with `parts[].thought=true`
- `tools` mode: buffered and emitted as `functionCall` at finalize phase
- final chunk: includes `finishReason: "STOP"` and `usageMetadata`
- Token counting is calculated via normalized local estimation (estimating prompt, completion, and reasoning tokens based on character/word counts)

### Gemini Web Upstream Throttling Protection and Auto-Retry Mechanism

When using Google Gemini Web upstream (`gemini` provider), rapid concurrent requests may trigger temporary anti-spam/rate-limiting:

- **Error Detection**: The parser automatically identifies upstream `BardErrorInfo: [1095]` envelopes.
- **Auto Cooldown**: The affected account is temporarily placed into cooldown. The duration is configured via `DS2API_GEMINI_COOLDOWN_SECONDS` (default `60` seconds). Cooled-down accounts are temporarily skipped from scheduling.
- **Auto-Switch Retry**:
  - Non-streaming requests: Automatically switches to the next available Gemini account in the pool, retrying up to `min(available_accounts, 5)` times.
  - Streaming requests: Uses buffer-until-first-chunk protection. If error 1095 occurs before the first chunk is sent to the client, it safely switches accounts and retries.
  - **Mid-stream Truncation Behavior**: If 1095 occurs after SSE bytes have already started streaming, the stream terminates with an explicit truncation error (`gemini upstream throttled mid-stream (BardErrorInfo 1095); output truncated`) rather than finishing cleanly with `finishReason: "STOP"`, preventing clients from treating truncated text as complete.
- **Exhaustion Mapping**: If all Gemini accounts in the pool are currently cooling down, the endpoint responds with HTTP `429 Too Many Requests` and error code `all_gemini_accounts_cooling_down`.
- **Request Timeout**: Upstream Gemini Web client timeout is configured via `DS2API_GEMINI_TIMEOUT_SECONDS` (default `300` seconds / 5 minutes), accommodating lengthy generations (such as novel translation or long document synthesis) without prematurely firing `context deadline exceeded`.

---

## Ollama API

- `POST /api/show` request body: `{"model":"<model-id>"}`.
- Response uses lowercase `id` (not `ID`) and includes `capabilities` for Ollama-style clients and strict schemas.

Example response:

```json
{
  "id": "deepseek-v4-flash",
  "capabilities": ["tools", "thinking"]
}
```

## Admin API

### `POST /admin/login`

Public endpoint.

**Request**:

```json
{
  "admin_key": "admin",
  "expire_hours": 24
}
```

`expire_hours` is optional, default `24`.

**Response**:

```json
{
  "success": true,
  "token": "<jwt>",
  "expires_in": 86400
}
```

### `GET /admin/verify`

Requires JWT: `Authorization: Bearer <jwt>`

**Response**:

```json
{
  "valid": true,
  "expires_at": 1738400000,
  "remaining_seconds": 72000
}
```

### `GET /admin/vercel/config`

Returns Vercel preconfiguration status. Environment variables are preferred, then the saved `vercel` config block is used as a fallback.

```json
{
  "has_token": true,
  "token_preview": "vc****en",
  "token_source": "config",
  "project_id": "prj_xxx",
  "team_id": null
}
```

### `GET /admin/config`

Returns sanitized config, including both `keys` and `api_keys`.

```json
{
  "keys": ["k1", "k2"],
  "api_keys": [
    {"key": "k1", "name": "Primary", "remark": "Production"},
    {"key": "k2", "name": "Backup", "remark": "Load test"}
  ],
  "env_backed": false,
  "env_source_present": true,
  "env_writeback_enabled": true,
  "config_path": "/data/config.json",
  "vercel": {
    "has_token": true,
    "token_preview": "vc****en",
    "project_id": "prj_xxx",
    "team_id": ""
  },
  "accounts": [
    {
      "identifier": "user@example.com",
      "email": "user@example.com",
      "mobile": "",
      "has_password": true,
      "has_token": true,
      "token_preview": "abcde..."
    }
  ],
  "model_aliases": {
    "claude-sonnet-4-6": "deepseek-v4-flash",
    "claude-opus-4-6": "deepseek-v4-pro"
  }
}
```

### `POST /admin/config`

Only updates `keys`, `api_keys`, `accounts`, and `model_aliases`.
If both `api_keys` and `keys` are sent, the structured `api_keys` entries win so `name` / `remark` metadata is preserved; `keys` remains a legacy fallback.

**Request**:

```json
{
  "keys": ["k1", "k2"],
  "api_keys": [
    {"key": "k1", "name": "Primary", "remark": "Production"},
    {"key": "k2", "name": "Backup", "remark": "Load test"}
  ],
  "accounts": [
    {"email": "user@example.com", "password": "pwd", "token": ""}
  ],
  "model_aliases": {
    "claude-sonnet-4-6": "deepseek-v4-flash",
    "claude-opus-4-6": "deepseek-v4-pro"
  }
}
```

### `GET /admin/settings`

Reads runtime settings and status, including:

- `success`
- `admin` (`has_password_hash`, `jwt_expire_hours`, `jwt_valid_after_unix`, `default_password_warning`)
- `runtime` (`account_max_inflight`, `account_max_queue`, `global_max_inflight`, `token_refresh_interval_hours`)
- `responses` / `embeddings`
- `auto_delete` (`mode`: `none` / `single` / `all`; legacy `sessions=true` is still treated as `all`)
- `current_input_file` (`enabled` defaults to `false`, plus `min_chars`)
- `thinking_injection` (`enabled` defaults to `false`, `prompt`, and `default_prompt`)
- `expert_prompt_segment` (`enabled` defaults to `true`, plus `max_chars`)
- `auto_route_vision` (`enabled` defaults to `false`)
- `model_aliases`
- `env_backed`, `needs_vercel_sync`
- `toolcall` policy is fixed to `feature_match + high` and is no longer returned or editable via settings

### `PUT /admin/settings`

Hot-updates runtime settings. Supported fields:

- `admin.jwt_expire_hours`
- `runtime.account_max_inflight` / `runtime.account_max_queue` / `runtime.global_max_inflight` / `runtime.token_refresh_interval_hours`
- `responses.store_ttl_seconds`
- `embeddings.provider`
- `auto_delete.mode`
- `current_input_file.enabled` / `current_input_file.min_chars`
- `thinking_injection.enabled` / `thinking_injection.prompt`
- `expert_prompt_segment.enabled` / `expert_prompt_segment.max_chars`
- `auto_route_vision.enabled`
- `model_aliases`
- `toolcall` policy is fixed and is no longer writable through settings

### `POST /admin/settings/password`

Updates admin password and invalidates existing JWTs.

Request example:

```json
{"new_password":"your-new-password"}
```

It also accepts `{"password":"your-new-password"}`.

### `POST /admin/config/import`

Imports full config with:

- `mode=merge` (default)
- `mode=replace`

The request can send config directly, or wrapped as `{"config": {...}, "mode":"merge"}`.
Query params `?mode=merge` / `?mode=replace` are also supported.
`replace` mode replaces the full config shape while preserving Vercel sync metadata. `merge` mode merges `keys`, `api_keys`, `accounts`, and `model_aliases`, and overwrites non-empty fields under `admin`, `runtime`, `responses`, and `embeddings`. Manage `auto_delete` and `current_input_file` via `/admin/settings` or the config file; legacy `compat` and `toolcall` fields are ignored.

> Note: `merge` mode does not update `auto_delete` or `current_input_file`.

### `GET /admin/config/export`

Exports full config in three forms: `config`, `json`, and `base64`.

### `POST /admin/keys`

```json
{"key": "new-api-key", "name": "Primary", "remark": "Production"}
```

**Response**: `{"success": true, "total_keys": 3}`

### `PUT /admin/keys/{key}`

Updates the `name` / `remark` of the specified API key. The path `key` is read-only and cannot be changed.

```json
{"name": "Backup", "remark": "Load test"}
```

**Response**: `{"success": true, "total_keys": 3}`

### `DELETE /admin/keys/{key}`

**Response**: `{"success": true, "total_keys": 2}`

### `GET /admin/proxies`

Lists proxy configs. Secrets are never returned: passwords surface as `has_password`, rotating keys as `rotate.has_key` plus a masked `rotate.key_preview`. Every entry carries `mode` (`static` or `rotate`); rotating entries also expose `rotate.lease` with the live exit node (`host`, `port`, `type`, `expires_at`, `remaining_seconds`, `fetch_count`, `network`, `location`, `last_error`).

### `POST /admin/proxies`

Adds a proxy. Request accepts `id` (optional; auto-generated when omitted), `name`, `type` (`http` / `https` / `socks5` / `socks5h`), `host`, `port`, `username`, `password`.

For a rotating proxy, send the nested `rotate` object instead; `host` / `port` / `username` / `password` are then ignored and cleared:

| Field | Meaning |
| --- | --- |
| `rotate.provider` | `proxyxoay` (default) / `bestproxy` / `custom` |
| `rotate.endpoint` | Overrides the preset fetch URL; must be an absolute http(s) URL, required for `custom` |
| `rotate.key` | The `keyxoay` secret issued on purchase (required, write-only) |
| `rotate.network` | Maps to `nhamang`, default `random` |
| `rotate.province` | Maps to `tinhthanh`, default `0` (random) |
| `rotate.protocol` | Use the returned `http` (default) or `socks5` endpoint |
| `rotate.whitelist` | Maps to `whitelist`: comma separated IPv4 allow list |
| `rotate.ttl_seconds` | Fallback lease when the API reports no lifetime, default 300 |
| `rotate.min_remaining_seconds` | Renew this many seconds before expiry, default 60 |

Flat keys are also accepted: `rotate_provider`, `rotate_endpoint`, `rotate_key`, `rotate_network`, `rotate_province`, `rotate_protocol`, `rotate_whitelist`, `rotate_ttl_seconds`, `rotate_min_remaining_seconds`.

Example:

```json
{
  "name": "VN rotate",
  "rotate": {
    "provider": "proxyxoay",
    "key": "keyxoay...",
    "network": "random",
    "province": "0",
    "protocol": "http",
    "whitelist": "1.2.3.4"
  }
}
```

### `PUT /admin/proxies/{proxyID}`

Updates a proxy. An empty `password` keeps the stored secret; the same rule applies to `rotate.key` and `rotate.endpoint`. The `rotate` field has three meanings:

- absent from the body: the entry keeps its current mode;
- `"rotate": null` (or an empty object): switch back to static and drop the lease;
- `"rotate": {...}`: switch to rotating mode.

### `POST /admin/proxies/{proxyID}/refresh`

Forces a rotating entry to fetch a new exit node immediately. Returns 400 for a static entry and 502 when the provider cannot supply a node.

### `DELETE /admin/proxies/{proxyID}`

Deletes a proxy, automatically clears `proxy_id` on all accounts that reference it, and forgets its rotating lease.

### `POST /admin/proxies/test`

Tests proxy connectivity: provide `proxy_id` to test a saved proxy; omit it to run a one-off test using proxy fields in the request body. A rotating proxy is resolved first (fetching a node if needed), and `rotated_endpoint` reports the node that was actually tested.

### `GET /admin/accounts`

**Query params**:

| Param | Default | Range |
| --- | --- | --- |
| `page` | `1` | ≥ 1 |
| `page_size` | `10` | 1–5000 |
| `q` | empty | Filter by identifier / email / mobile |

**Response**:

```json
{
  "items": [
    {
      "identifier": "user@example.com",
      "email": "user@example.com",
      "mobile": "",
      "has_password": true,
      "has_token": true,
      "token_preview": "abc...",
      "test_status": "ok"
    }
  ],
  "total": 25,
  "page": 1,
  "page_size": 10,
  "total_pages": 3
}
```

Returned items also include `test_status`, usually `ok` or `failed`.

### `POST /admin/accounts`

```json
{"email": "user@example.com", "password": "pwd"}
```

**Response**: `{"success": true, "total_accounts": 6}`

### `PUT /admin/accounts/{identifier}`

Updates the `name` / `remark` of the specified account. The path `identifier` can be email or mobile and cannot be changed.

```json
{"name": "Primary account", "remark": "Shared with the team"}
```

**Response**: `{"success": true, "total_accounts": 6}`

### `GET /admin/accounts/{identifier}/quota`

Queries one account usage. Gemini returns 5-hour and weekly windows plus per-model quotas; Muse returns the plan, weekly usage and extra-token balance from the muse.ai Settings to Usage panel (`provider: "muse"`).

**Permissions**: Admin

**Query Parameters**:

| Parameter | Type | Description |
| --- | --- | --- |
| `refresh` | boolean | Whether to force-refresh (bypassing the 45s server cache). Pass `true` to query upstream immediately. |

A Muse account answers with a different shape (muse.ai publishes no 5-hour window or per-model quotas):

```json
{
  "identifier": "Muse 1",
  "provider": "muse",
  "status": "ok",
  "plan": "Free plan",
  "weekly_reset": "Sep 30",
  "weekly_used_pct": 1,
  "extra_left": "2B tokens left",
  "extra_used_pct": 0,
  "extra_expires": "never",
  "found": true,
  "checked_at": 1795847415,
  "session_status": "assigned",
  "vm_state": "RUNNING"
}
```

- `weekly_used_pct` / `extra_used_pct` are the percentages upstream printed. `found=false` with `quota_error` means the panel only showed a plan label; the console keeps its previous reading instead of inventing a value.
- An expired cookie answers `401` with `status: "expired"`. Each query opens a fresh browser context to read the panel, so it takes seconds.


**Example Response**:

```json
{
  "identifier": "gemini-account-1",
  "provider": "gemini",
  "tier": {
    "id": 2,
    "label": "PRO"
  },
  "usage": {
    "tier": { "id": 2, "label": "PRO" },
    "use_overage_ai_credits": false,
    "current_5h": {
      "type": 1,
      "window": "5h",
      "remaining_credits": 45,
      "usage_percentage": 10,
      "reset_at": "2026-09-21T18:00:00Z",
      "reset_timestamp": 1741234567
    },
    "weekly": {
      "type": 2,
      "window": "weekly",
      "remaining_credits": 200,
      "usage_percentage": 25,
      "reset_at": "2026-09-28T00:00:00Z",
      "reset_timestamp": 1741839000
    },
    "ai_credits_remaining": 15
  },
  "quotas": {
    "1-4": {
      "action_id": 4,
      "quota_id": "1-4",
      "label": "Gemini Pro [1-4]",
      "remaining": 45,
      "total": 50,
      "reset_time": 1741234567,
      "usage_percentage": 10.0,
      "usage_level": 0.1,
      "is_unlimited": false
    },
    "1-11": {
      "action_id": 11,
      "quota_id": "1-11",
      "label": "Gemini Flash [1-11]",
      "remaining": 100,
      "total": 100,
      "reset_time": 1741234567,
      "usage_percentage": 0.0,
      "usage_level": 0.0,
      "is_unlimited": false
    },
    "2-11": {
      "action_id": 11,
      "quota_id": "2-11",
      "label": "Gemini Flash [2-11]",
      "remaining": 100,
      "total": 100,
      "reset_time": 1741234567,
      "usage_percentage": 0.0,
      "usage_level": 0.0,
      "is_unlimited": false
    },
    "6-11": {
      "action_id": 11,
      "quota_id": "6-11",
      "label": "Gemini Flash [6-11]",
      "remaining": 100,
      "total": 100,
      "reset_time": 1741234567,
      "usage_percentage": 0.0,
      "usage_level": 0.0,
      "is_unlimited": false
    },
    "6-6": {
      "action_id": 6,
      "quota_id": "6-6",
      "label": "Gemini Pro [6-6]",
      "remaining": 50,
      "total": 50,
      "reset_time": 1741234567,
      "usage_percentage": 0.0,
      "usage_level": 0.0,
      "is_unlimited": false
    },
    "1-15": {
      "action_id": 15,
      "quota_id": "1-15",
      "label": "Gemini Flash Thinking [1-15]",
      "remaining": 50,
      "total": 50,
      "reset_time": 1741234567,
      "usage_percentage": 0.0,
      "usage_level": 0.0,
      "is_unlimited": false
    }
  },
  "extra_features": {
    "is_blocked": false,
    "usage_percentage": 0.0,
    "reset_time": 0,
    "reset_at": ""
  },
  "fetched_at": "2026-09-21T20:30:00Z"
}
```

### `GET /admin/accounts/gemini/quotas`

Query quota and usage summaries for all Gemini accounts in batch.

**Permission**: Admin

**Query Parameters**:

| Parameter | Type | Description |
| --- | --- | --- |
| `refresh` | boolean | Whether to force refresh (bypassing server-side cache). Pass `true` to immediately query upstream. |

**Response Example**:

```json
{
  "total": 2,
  "accounts": [
    {
      "identifier": "gemini-account-1",
      "name": "Gemini 1",
      "email": "user1@gmail.com",
      "enabled": true,
      "muted": false,
      "quota": {
        "identifier": "gemini-account-1",
        "provider": "gemini",
        "tier": {
          "id": 2,
          "label": "PRO"
        },
        "usage": {
          "tier": { "id": 2, "label": "PRO" },
          "use_overage_ai_credits": false,
          "current_5h": {
            "type": 1,
            "window": "5h",
            "remaining_credits": 45,
            "usage_percentage": 10,
            "reset_at": "2026-09-21T18:00:00Z",
            "reset_timestamp": 1741234567
          },
          "weekly": {
            "type": 2,
            "window": "weekly",
            "remaining_credits": 200,
            "usage_percentage": 25,
            "reset_at": "2026-09-28T00:00:00Z",
            "reset_timestamp": 1741839000
          },
          "ai_credits_remaining": 15
        },
        "quotas": {
          "1-4": {
            "action_id": 4,
            "quota_id": "1-4",
            "label": "Gemini Pro [1-4]",
            "remaining": 45,
            "total": 50,
            "reset_time": 1741234567,
            "usage_percentage": 10.0,
            "usage_level": 0.1,
            "is_unlimited": false
          }
        },
        "extra_features": {
          "is_blocked": false,
          "usage_percentage": 0.0,
          "reset_time": 0,
          "reset_at": ""
        },
        "fetched_at": "2026-09-21T20:30:00Z"
      }
    },
    {
      "identifier": "gemini-account-2",
      "name": "Gemini 2",
      "email": "user2@gmail.com",
      "enabled": true,
      "muted": false,
      "error": "cookies not configured"
    }
  ]
}
```

### `DELETE /admin/accounts/{identifier}`

`identifier` can be email, mobile, or the synthetic id for token-only accounts (`token:<hash>`).

**Response**: `{"success": true, "total_accounts": 5}`

### `PUT /admin/accounts/{identifier}/proxy`

Updates proxy binding for a specific account.

- Request body: `{"proxy_id":"..."}`.
- Use empty `proxy_id` to unbind proxy.
- `identifier` supports email / mobile / token-only synthetic id.

### `GET /admin/queue/status`

```json
{
  "available": 3,
  "in_use": 1,
  "total": 4,
  "available_accounts": ["a@example.com"],
  "in_use_accounts": ["b@example.com"],
  "max_inflight_per_account": 2,
  "global_max_inflight": 8,
  "recommended_concurrency": 8,
  "waiting": 0,
  "max_queue_size": 8
}
```

| Field | Description |
| --- | --- |
| `available` | Accounts that still have spare inflight capacity |
| `in_use` | Number of occupied in-flight slots |
| `total` | Total accounts |
| `available_accounts` | List of account IDs with remaining inflight capacity |
| `in_use_accounts` | List of account IDs currently in use |
| `max_inflight_per_account` | Per-account inflight limit |
| `global_max_inflight` | Global inflight limit |
| `recommended_concurrency` | Suggested concurrency (`total × max_inflight_per_account`) |
| `waiting` | Number of queued requests currently waiting |
| `max_queue_size` | Waiting queue limit |

### `POST /admin/accounts/test`

| Field | Required | Notes |
| --- | --- | --- |
| `identifier` | ✅ | email / mobile / token-only synthetic id |
| `model` | ❌ | default `deepseek-v4-flash` |
| `message` | ❌ | if empty, only session creation is tested |

**Response**:

```json
{
  "account": "user@example.com",
  "success": true,
  "response_time": 1240,
  "message": "API test successful (session creation only)",
  "model": "deepseek-v4-flash",
  "session_count": 0,
  "config_writable": true,
  "config_warning": ""
}
```

If a `message` is provided, `thinking` may also be included when the upstream response carries reasoning text.

When the configured file path is not writable (for example, read-only `/app/config.json` inside some containers), login/session testing still proceeds; `config_warning` is returned to indicate token persistence failed and the token is memory-only until restart.

### `POST /admin/accounts/test-all`

Optional request field: `model`.

```json
{
  "total": 5,
  "success": 4,
  "failed": 1,
  "results": [...]
}
```

The internal concurrency limit is currently fixed at 5.

### `POST /admin/accounts/sessions/delete-all`

Deletes all DeepSeek sessions for a specific account. Request example:

```json
{"identifier":"user@example.com"}
```

Response:

```json
{"success": true, "message": "删除成功"}
```

If the account is missing or deletion fails, `success` becomes `false` and `message` contains the error.
The current handler returns the Chinese literal `删除成功` on success.

### `POST /admin/import`

Batch import keys and accounts.

**Request**:

```json
{
  "keys": ["k1", "k2"],
  "accounts": [
    {"email": "user@example.com", "password": "pwd", "token": ""}
  ]
}
```

**Response**:

```json
{
  "success": true,
  "imported_keys": 2,
  "imported_accounts": 1
}
```

### `POST /admin/test`

Test API availability through the service itself.

| Field | Required | Default |
| --- | --- | --- |
| `model` | ❌ | `deepseek-v4-flash` |
| `message` | ❌ | `你好` |
| `api_key` | ❌ | First key in config |

**Response**:

```json
{
  "success": true,
  "status_code": 200,
  "response": {"id": "..."}
}
```

### `POST /admin/dev/raw-samples/capture`

Internally issues one `/v1/chat/completions` request through the service, then persists the request metadata and raw upstream SSE into `tests/raw_stream_samples/<sample-id>/`.

Common request fields:

| Field | Required | Default | Notes |
| --- | --- | --- | --- |
| `message` | No | `你好` | Convenience single-turn user message |
| `messages` | No | Auto-derived from `message` | OpenAI-style message array |
| `model` | No | `deepseek-v4-flash` | Target model |
| `stream` | No | `true` | Recommended to keep streaming enabled so raw SSE is recorded |
| `api_key` | No | First configured key | Business API key to use |
| `sample_id` | No | Auto-generated | Sample directory name |

On success, the response headers include:

- `X-Ds2-Sample-Id`
- `X-Ds2-Sample-Dir`
- `X-Ds2-Sample-Meta`
- `X-Ds2-Sample-Upstream`

If the request itself succeeds but the process did not record a new upstream capture, the endpoint returns:

```json
{"detail":"no upstream capture was recorded"}
```

### `GET /admin/dev/raw-samples/query`

Searches the current process's in-memory capture entries and groups `completion + continue` rounds by `chat_session_id`.

**Query parameters**:

| Param | Default | Notes |
| --- | --- | --- |
| `q` | empty | Fuzzy match against request/response text |
| `limit` | `20` | Max number of chains returned |

**Response fields** include:

- `items[].chain_key`
- `items[].capture_ids`
- `items[].round_count`
- `items[].initial_label`
- `items[].request_preview`
- `items[].response_preview`

### `POST /admin/dev/raw-samples/save`

Persists one selected in-memory capture chain into `tests/raw_stream_samples/<sample-id>/`.

Any one of these selectors is accepted:

```json
{"chain_key":"session:xxxx","sample_id":"tmp-from-memory"}
```

```json
{"capture_id":"cap_xxx","sample_id":"tmp-from-memory"}
```

```json
{"query":"Guangzhou weather","sample_id":"tmp-from-memory"}
```

The success payload includes `sample_id`, `dir`, `meta_path`, and `upstream_path`.

### `POST /admin/vercel/sync`

| Field | Required | Notes |
| --- | --- | --- |
| `vercel_token` | ❌ | If empty or `__USE_PRECONFIG__`, read env, then saved config |
| `project_id` | ❌ | Fallback: `VERCEL_PROJECT_ID`, then saved config |
| `team_id` | ❌ | Fallback: `VERCEL_TEAM_ID`, then saved config |
| `auto_validate` | ❌ | Default `true` |
| `save_credentials` | ❌ | Default `true`; saves explicitly supplied Vercel credentials for the next sync |

**Success response**:

```json
{
  "success": true,
  "validated_accounts": 3,
  "message": "Config synced, redeploying...",
  "deployment_url": "https://..."
}
```

Or manual deploy required:

```json
{
  "success": true,
  "validated_accounts": 3,
  "message": "Config synced to Vercel, please trigger redeploy manually",
  "manual_deploy_required": true
}
```

Failed account checks are returned in `failed_accounts`, and any saved Vercel credentials are returned in `saved_credentials`.

### `GET /admin/vercel/status`

```json
{
  "synced": true,
  "last_sync_time": 1738400000,
  "has_synced_before": true,
  "env_backed": false,
  "config_hash": "....",
  "last_synced_hash": "....",
  "draft_hash": "....",
  "draft_differs": false
}
```

`POST /admin/vercel/status` can also accept `config_override` to compare a draft config against the current synced config.

### `GET /admin/export`

```json
{
  "json": "{...}",
  "base64": "ey4uLn0="
}
```

This is the same payload as `GET /admin/config/export`, just with a shorter path.

### `GET /admin/version`

Checks the current build version and the latest GitHub Release:

```json
{
  "success": true,
  "current_version": "3.0.0",
  "current_tag": "v3.0.0",
  "source": "file:VERSION",
  "checked_at": "2026-03-29T00:00:00Z",
  "latest_tag": "v3.0.0",
  "latest_version": "3.0.0",
  "release_url": "https://github.com/CJackHwang/ds2api/releases/tag/v3.0.0",
  "published_at": "2026-03-28T12:00:00Z",
  "has_update": false
}
```

If GitHub API access fails, the response includes `check_error` while still returning HTTP 200.

### `GET /admin/dev/captures`

Reads local packet-capture status and recent entries (Admin auth required):

- `enabled`
- `limit`
- `max_body_bytes`
- `items`

### `DELETE /admin/dev/captures`

Clears packet-capture entries:

```json
{"success":true,"detail":"capture logs cleared"}
```

### `GET /admin/usage`

Query persistent token usage ledger and multidimensional aggregations (Admin auth required). Data is flushed to disk asynchronously every 5 seconds (`DS2API_USAGE_LEDGER_FLUSH_MS`).

**Query Parameters**:

| Parameter | Default | Description |
| --- | --- | --- |
| `range` | `all` | Time preset: `15m`, `1h`, `24h`, `7d`, `30d`, `all`, `custom` |
| `start` | empty | Millisecond timestamp (effective when `range=custom`) |
| `end` | empty | Millisecond timestamp (effective when `range=custom`) |
| `tz` | `0` | Client timezone offset in minutes (`new Date().getTimezoneOffset()`) |
| `model` | empty | Filter by exact model name |
| `account` | empty | Filter by account identifier |
| `caller` | empty | Filter by caller identity (API key, etc.) |
| `limit` | `100` | Max recent request log entries to return (capped at 100) |

**Caching**:
Supports standard `ETag` and `If-None-Match`. When the ledger revision has not changed within the filtered scope, the API returns `304 Not Modified`.

**Example Response**:

```json
{
  "totals": {
    "requests": 150,
    "success": 145,
    "errors": 4,
    "stopped": 1,
    "prompt_tokens": 12000,
    "completion_tokens": 25000,
    "reasoning_tokens": 5000,
    "total_tokens": 37000,
    "avg_latency_ms": 1250,
    "tokens_per_sec": 42.5,
    "success_rate": 97
  },
  "timeline": [
    {
      "start_ms": 1741230000000,
      "end_ms": 1741233600000,
      "requests": 25,
      "prompt": 2000,
      "completion": 4000,
      "reasoning": 800,
      "total": 6000,
      "count": 25,
      "avg_latency_ms": 1100,
      "models": ["deepseek-chat"]
    }
  ],
  "models": [
    {
      "name": "deepseek-chat",
      "requests": 120,
      "prompt_tokens": 10000,
      "completion_tokens": 20000,
      "reasoning_tokens": 0,
      "total_tokens": 30000,
      "percentage": 81
    }
  ],
  "recent": [
    {
      "id": "req-1",
      "at": 1741234567000,
      "model": "deepseek-chat",
      "status": "success",
      "status_code": 200,
      "elapsed_ms": 1200,
      "prompt_tokens": 150,
      "completion_tokens": 350,
      "reasoning_tokens": 0,
      "total_tokens": 500,
      "account_id": "user@example.com",
      "caller_id": "sk-xxx",
      "surface": "openai_chat",
      "stream": true
    }
  ]
}
```

### `POST /admin/usage/backfill`

Manually trigger a one-time idempotent backfill from existing chat history logs into the persistent usage ledger (Admin auth required). Already backfilled records are skipped.

**Response**:

```json
{
  "success": true,
  "imported": 42,
  "skipped": 0,
  "total": 42
}
```

---

## Error Payloads

Compatible routes (`/v1/*`, `/anthropic/*`) use the same error envelope:

```json
{
  "error": {
    "message": "...",
    "type": "invalid_request_error",
    "code": "invalid_request",
    "param": null
  }
}
```

Admin routes keep `{"detail":"..."}`.

Gemini routes use Google-style errors:

```json
{
  "error": {
    "code": 400,
    "message": "invalid json",
    "status": "INVALID_ARGUMENT"
  }
}
```

Clients should handle HTTP status code plus `error` / `detail` fields.

**Common status codes**:

| Code | Meaning |
| --- | --- |
| `401` | Authentication failed (invalid key/token, or expired admin JWT) |
| `429` | Too many requests (exceeded inflight + queue capacity, or upstream thinking-only output with no visible answer; managed-account mode first tries one alternate-account fresh retry; current responses do not include `Retry-After`) |
| `503` | Model unavailable or upstream error |

---

## cURL Examples

### OpenAI Non-Stream

```bash
curl http://localhost:5001/v1/chat/completions \
  -H "Authorization: Bearer your-api-key" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "deepseek-v4-flash",
    "messages": [{"role": "user", "content": "Hello"}],
    "stream": false
  }'
```

### OpenAI Stream

```bash
curl http://localhost:5001/v1/chat/completions \
  -H "Authorization: Bearer your-api-key" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "deepseek-v4-pro",
    "messages": [{"role": "user", "content": "Explain quantum entanglement"}],
    "stream": true
  }'
```

### OpenAI Responses (Stream)

```bash
curl http://localhost:5001/v1/responses \
  -H "Authorization: Bearer your-api-key" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "gpt-5-codex",
    "input": "Write a hello world in golang",
    "stream": true
  }'
```

### OpenAI Embeddings

```bash
curl http://localhost:5001/v1/embeddings \
  -H "Authorization: Bearer your-api-key" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "gpt-4o",
    "input": ["first text", "second text"]
  }'
```

### OpenAI with Search

```bash
curl http://localhost:5001/v1/chat/completions \
  -H "Authorization: Bearer your-api-key" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "deepseek-v4-flash-search",
    "messages": [{"role": "user", "content": "Latest news today"}],
    "stream": true
  }'
```

### OpenAI Tool Calling

```bash
curl http://localhost:5001/v1/chat/completions \
  -H "Authorization: Bearer your-api-key" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "deepseek-v4-flash",
    "messages": [{"role": "user", "content": "What is the weather in Beijing?"}],
    "tools": [
      {
        "type": "function",
        "function": {
          "name": "get_weather",
          "description": "Get weather for a city",
          "parameters": {
            "type": "object",
            "properties": {
              "city": {"type": "string", "description": "City name"}
            },
            "required": ["city"]
          }
        }
      }
    ]
  }'
```

### Gemini Non-Stream

```bash
curl "http://localhost:5001/v1beta/models/gemini-2.5-pro:generateContent" \
  -H "Authorization: Bearer your-api-key" \
  -H "Content-Type: application/json" \
  -d '{
    "contents": [
      {
        "role": "user",
        "parts": [{"text": "Introduce Go in three sentences"}]
      }
    ]
  }'
```

### Gemini Stream

```bash
curl "http://localhost:5001/v1beta/models/gemini-2.5-flash:streamGenerateContent" \
  -H "Authorization: Bearer your-api-key" \
  -H "Content-Type: application/json" \
  -d '{
    "contents": [
      {
        "role": "user",
        "parts": [{"text": "Write a short summary"}]
      }
    ]
  }'
```

### Claude Non-Stream

```bash
curl http://localhost:5001/anthropic/v1/messages \
  -H "x-api-key: your-api-key" \
  -H "Content-Type: application/json" \
  -H "anthropic-version: 2023-06-01" \
  -d '{
    "model": "claude-sonnet-4-6",
    "max_tokens": 1024,
    "messages": [{"role": "user", "content": "Hello"}]
  }'
```

### Claude Stream

```bash
curl http://localhost:5001/anthropic/v1/messages \
  -H "x-api-key: your-api-key" \
  -H "Content-Type: application/json" \
  -H "anthropic-version: 2023-06-01" \
  -d '{
    "model": "claude-opus-4-6",
    "max_tokens": 1024,
    "messages": [{"role": "user", "content": "Explain relativity"}],
    "stream": true
  }'
```

### Admin Login

```bash
curl http://localhost:5001/admin/login \
  -H "Content-Type: application/json" \
  -d '{"admin_key": "admin"}'
```

### Pin Specific Account

```bash
curl http://localhost:5001/v1/chat/completions \
  -H "Authorization: Bearer your-api-key" \
  -H "X-Ds2-Target-Account: user@example.com" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "deepseek-v4-flash",
    "messages": [{"role": "user", "content": "Hello"}]
  }'
```
