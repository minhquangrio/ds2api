# DS2API 接口文档

语言 / Language: [中文](API.md) | [English](API.en.md)

本文档描述当前 Go 代码库的实际 API 行为。

文档导航：[总览](README.MD) / [架构说明](docs/ARCHITECTURE.md) / [部署指南](docs/DEPLOY.md) / [测试指南](docs/TESTING.md)

---

## 目录

- [基础信息](#基础信息)
- [配置最佳实践](#配置最佳实践)
- [鉴权规则](#鉴权规则)
- [路由总览](#路由总览)
- [健康检查](#健康检查)
- [OpenAI 兼容接口](#openai-兼容接口)
- [Claude 兼容接口](#claude-兼容接口)
- [Gemini 兼容接口](#gemini-兼容接口)
- [Ollama 兼容接口](#ollama-兼容接口)
- [Admin 接口](#admin-接口)
- [错误响应格式](#错误响应格式)
- [cURL 示例](#curl-示例)

---

## 基础信息

| 项目 | 说明 |
| --- | --- |
| Base URL | `http://localhost:5001` 或你的部署域名 |
| 默认 Content-Type | `application/json` |
| 健康检查 | `GET /healthz`、`GET /readyz` |
| CORS | 已启用（统一覆盖 `/v1/*`、`/anthropic/*`、`/v1beta/models/*`、`/api/*`、`/admin/*`；浏览器有 `Origin` 时回显该 Origin，否则为 `*`；默认允许 `Content-Type`, `Authorization`, `X-API-Key`, `X-Ds2-Target-Account`, `X-Ds2-Source`, `X-Vercel-Protection-Bypass`, `X-Goog-Api-Key`, `Anthropic-Version`, `Anthropic-Beta`，并会放行预检里声明的第三方请求头，如 `x-stainless-*`；Vercel 上 `/v1/chat/completions` 的 Node Runtime 也对齐相同行为；内部专用头 `X-Ds2-Internal-Token` 仍被拦截；不透明的 `null` Origin 一律不允许；设置 `DS2API_CORS_ALLOWED_ORIGINS` 可启用严格白名单；`/admin/*` 响应带 `Cache-Control: no-store`） |

- 所有 JSON 请求体都必须是合法 UTF-8；非法字节序列会在入站阶段被拒绝为 `400 invalid json`。

### 3.0 接口适配层说明

- OpenAI / Claude / Gemini 三套协议已统一挂在同一 `chi` 路由树上，由 `internal/server/router.go` 负责装配。
- 适配器层职责收敛为：**请求归一化 → DeepSeek 调用 → 协议形态渲染**，减少历史版本中“同能力多处实现”的分叉。
- Tool Calling 的解析策略在 Go 与 Node Runtime 间保持一致：推荐模型输出半角管道符 EPSE 外壳 `<|EPSE|tool_calls>` → `<|EPSE|invoke name="...">` → `<|EPSE|parameter name="...">`；兼容层也接受 EPSE wrapper 别名 `<epse|tool_calls>`、`<|tool_calls>`、常见 EPSE 分隔符漏写形态（如 `<|EPSE tool_calls>`）、`EPSE` 与工具标签名黏连的常见 typo（如 `<EPSEtool_calls>`）、控制分隔符漂移（如 `<EPSE␂tool_calls>` / 原始 STX `\x02`）、CJK 尖括号、全角感叹号、顿号、PascalCase 本地名、弯引号属性值与属性尾部分隔符漂移（如 `<EPS|parameter name="command"|>...〈/EPS|parameter〉` / `<！EPSE！invoke name=“Bash”>` / `<、EPSE、tool_calls>` / `<DSmartToolCalls>` / `<EPSEtool_calls※>`）、任意协议前缀壳（如 `<proto💥tool_calls>`），以及旧式 canonical XML `<tool_calls>` → `<invoke name="...">` → `<parameter name="...">`。实现上采用结构扫描：只要固定本地标签名是 `tool_calls` / `invoke` / `parameter`，标签名前或标签名后的非结构性分隔符会在解析入口归一化；CDATA 开头也会容错 `<！[CDATA[` / `<、[CDATA[` 这类分隔符漂移；只有 `tool_calls` wrapper 或可修复的缺失 opening wrapper 会进入工具路径，裸 `<invoke>` 不计为已支持语法；流式场景继续执行防泄漏筛分。若参数体本身是合法 JSON 字面量（如 `123`、`true`、`null`、数组或对象），会按结构化值输出，不再一律当作字符串；显式空字符串和纯空白参数会结构化保留为空字符串，是否拒绝缺参由工具执行侧决定；完整但 malformed 的 wrapper 会作为普通文本释放，不会吞掉或伪造成工具调用；若 CDATA 偶发漏闭合，则会在最终 parse / flush 恢复阶段做窄修复，尽量保住已完整包裹的外层工具调用。
- `Admin API` 将配置与运行时策略分开：`/admin/config*` 管静态配置，`/admin/settings*` 管运行时行为。
- 当上游返回 thinking-only 响应（模型输出了推理链但无可见文本）时，Go 主路径与 Vercel Node 流式路径都会先自动重试一次：以多轮对话 follow-up 方式追加 prompt 后缀 `"Previous reply had no visible output. Please regenerate the visible final answer or tool call now."` 并设置 `parent_message_id` 在同一 DeepSeek session 内让模型重新输出；同账号重试最大 1 次。若同账号重试后仍即将返回 `429 upstream_empty_output`，托管账号模式会在返回 429 前自动切换到下一个可用账号，新建 session，用原始 payload 再 fresh retry 一次。
- 引用标记处理边界：流式输出默认隐藏 `[citation:N]` / `[reference:N]` 这类上游内部占位符；非流式输出默认把 DeepSeek 搜索引用标记转换为 Markdown 引用链接。

---

## 配置最佳实践

推荐把 `config.json` 作为唯一配置源：

```bash
cp config.example.json config.json
# 编辑 config.json（keys/accounts）
```

按部署方式使用：

- 本地运行：直接读取 `config.json`
- Docker / Vercel：从 `config.json` 生成 Base64，填入 `DS2API_CONFIG_JSON`，也可以直接填原始 JSON

```bash
DS2API_CONFIG_JSON="$(base64 < config.json | tr -d '\n')"
```

Vercel 一键部署可先只填 `DS2API_ADMIN_KEY`，部署后在 `/admin` 导入配置，再通过 “Vercel 同步” 写回环境变量。

---

## 鉴权规则

### 业务接口（`/v1/*`、`/anthropic/*`、`/v1beta/models/*`）

支持两种传参方式：

| 方式 | 示例 |
| --- | --- |
| Bearer Token | `Authorization: Bearer <token>` |
| API Key Header | `x-api-key: <token>`（无 `Bearer` 前缀） |
| Gemini 兼容 | `x-goog-api-key: <token>` 或 `?key=<token>` / `?api_key=<token>` |

**鉴权行为**：

- token 在 `config.keys` 中 → **托管账号模式**，自动轮询选择账号
- token 不在 `config.keys` 中 → **直通 token 模式**，直接作为 DeepSeek token 使用

**可选请求头**：`X-Ds2-Target-Account: <email_or_mobile>` — 指定使用某个托管账号；如果目标账号不存在，或管理账号队列已耗尽，相关业务请求会返回 `429`，当前不会附带 `Retry-After` 头。若账号存在但登录/刷新失败，则返回对应的 `401` 或上游错误。未指定目标账号时，托管账号模式的 completion 空输出 429 会先尝试切到另一个可用账号 fresh retry 一次；指定目标账号或无其他可用账号时不会切号。
Gemini 兼容客户端还可以使用 `x-goog-api-key`、`?key=` 或 `?api_key=` 作为凭据来源。

### Admin 接口（`/admin/*`）

| 端点 | 鉴权 |
| --- | --- |
| `POST /admin/login` | 无需鉴权 |
| `GET /admin/verify` | `Authorization: Bearer <jwt>`（仅 JWT） |
| 其他 `/admin/*` | `Authorization: Bearer <jwt>` 或 `Authorization: Bearer <admin_key>`（直传管理密钥） |

---

## 路由总览

| 方法 | 路径 | 鉴权 | 说明 |
| --- | --- | --- | --- |
| GET | `/healthz` | 无 | 存活探针 |
| HEAD | `/healthz` | 无 | 存活探针（无响应体） |
| GET | `/readyz` | 无 | 就绪探针 |
| HEAD | `/readyz` | 无 | 就绪探针（无响应体） |
| GET | `/v1/models` | 无 | OpenAI 模型列表 |
| GET | `/v1/models/{id}` | 无 | OpenAI 单模型查询（支持 alias 入参） |
| POST | `/v1/chat/completions` | 业务 | OpenAI 对话补全 |
| POST | `/v1/responses` | 业务 | OpenAI Responses 接口（流式/非流式） |
| GET | `/v1/responses/{response_id}` | 业务 | 查询已生成 response（内存 TTL） |
| POST | `/v1/embeddings` | 业务 | OpenAI Embeddings 接口 |
| POST | `/v1/files` | 业务 | OpenAI Files 上传（multipart/form-data） |
| GET | `/v1/files/{file_id}` | 业务 | 查询已上传文件状态 |
| POST | `/v1/images/generations` | 业务 | Muse 文生图（OpenAI Images 兼容） |
| POST | `/v1/images/edits` | 业务 | Muse 参考图编辑（multipart 或 JSON data URI） |
| GET | `/v1/images/media/{media_id}` | 业务 | 取回本次生成的图片字节（按调用方隔离） |
| POST | `/v1/images/tasks` | 业务 | 异步图片任务（`/v1/images/tasks/edits` 为参考图编辑），立即 202 |
| GET | `/v1/images/tasks` | 业务 | 列出本调用方的图片任务 |
| GET | `/v1/images/tasks/{task_id}` | 业务 | 轮询图片任务；完成后返回 `data[]` |
| POST | `/v1/videos` | 业务 | 提交 Muse 异步视频任务（别名 `/v1/videos/generations`） |
| GET | `/v1/videos` | 业务 | 列出本调用方的视频任务 |
| GET | `/v1/videos/{video_id}` | 业务 | 轮询视频任务状态（别名 `/v1/videos/generations/{id}`） |
| GET | `/v1/videos/{video_id}/content` | 业务 | 下载已完成的视频字节 |
| GET | `/anthropic/v1/models` | 无 | Claude 模型列表 |
| POST | `/anthropic/v1/messages` | 业务 | Claude 消息接口 |
| POST | `/anthropic/v1/messages/count_tokens` | 业务 | Claude token 计数 |
| POST | `/v1/messages` | 业务 | Claude 消息快捷路径 |
| POST | `/messages` | 业务 | Claude 消息快捷路径 |
| POST | `/v1/messages/count_tokens` | 业务 | Claude token 计数快捷路径 |
| POST | `/messages/count_tokens` | 业务 | Claude token 计数快捷路径 |
| POST | `/v1beta/models/{model}:generateContent` | 业务 | Gemini 非流式 |
| POST | `/v1beta/models/{model}:streamGenerateContent` | 业务 | Gemini 流式 |
| POST | `/v1/models/{model}:generateContent` | 业务 | Gemini 非流式兼容路径 |
| POST | `/v1/models/{model}:streamGenerateContent` | 业务 | Gemini 流式兼容路径 |
| GET | `/api/version` | 无 | Ollama 版本接口 |
| GET | `/api/tags` | 无 | Ollama 模型列表 |
| POST | `/api/show` | 无 | Ollama 单模型能力查询（返回 `id` 与 `capabilities`） |
| POST | `/admin/login` | 无 | 管理登录 |
| GET | `/admin/verify` | JWT | 校验管理 JWT |
| GET | `/admin/vercel/config` | Admin | 读取 Vercel 预配置 |
| GET | `/admin/config` | Admin | 读取配置（脱敏） |
| POST | `/admin/config` | Admin | 更新配置 |
| GET | `/admin/settings` | Admin | 读取运行时设置 |
| PUT | `/admin/settings` | Admin | 更新运行时设置（热更新） |
| POST | `/admin/settings/password` | Admin | 更新 Admin 密码并使旧 JWT 失效 |
| POST | `/admin/config/import` | Admin | 导入配置（merge/replace） |
| GET | `/admin/config/export` | Admin | 导出完整配置（含 `config`/`json`/`base64`） |
| POST | `/admin/keys` | Admin | 添加 API key（可附 name/remark） |
| PUT | `/admin/keys/{key}` | Admin | 更新 API key 备注信息 |
| DELETE | `/admin/keys/{key}` | Admin | 删除 API key |
| GET | `/admin/proxies` | Admin | 代理列表 |
| POST | `/admin/proxies` | Admin | 添加代理 |
| PUT | `/admin/proxies/{proxyID}` | Admin | 更新代理（留空 password 表示保留原密码） |
| DELETE | `/admin/proxies/{proxyID}` | Admin | 删除代理（自动解绑引用该代理的账号） |
| POST | `/admin/proxies/test` | Admin | 测试代理连通性 |
| POST | `/admin/proxies/{proxyID}/refresh` | Admin | 强制轮换代理立即取新出口节点 |
| GET | `/admin/accounts` | Admin | 分页账号列表 |
| POST | `/admin/accounts` | Admin | 添加账号 |
| PUT | `/admin/accounts/{identifier}` | Admin | 更新账号 name/remark |
| DELETE | `/admin/accounts/{identifier}` | Admin | 删除账号 |
| GET | `/admin/accounts/{identifier}/quota` | Admin | 查询 Gemini 账号配额与 5 小时用量 |
| PUT | `/admin/accounts/{identifier}/proxy` | Admin | 为账号绑定/解绑代理 |
| GET | `/admin/queue/status` | Admin | 账号队列状态 |
| POST | `/admin/accounts/test` | Admin | 测试单个账号 |
| POST | `/admin/accounts/test-all` | Admin | 测试全部账号 |
| POST | `/admin/accounts/sessions/delete-all` | Admin | 删除某账号的全部会话 |
| POST | `/admin/import` | Admin | 批量导入 keys/accounts |
| POST | `/admin/test` | Admin | 测试当前 API 可用性 |
| POST | `/admin/dev/raw-samples/capture` | Admin | 直接发起一次请求并保存为 raw sample |
| GET | `/admin/dev/raw-samples/query` | Admin | 按问题关键词查询当前内存抓包链 |
| POST | `/admin/dev/raw-samples/save` | Admin | 把命中的内存抓包链保存为 raw sample |
| POST | `/admin/vercel/sync` | Admin | 同步配置到 Vercel |
| GET | `/admin/vercel/status` | Admin | Vercel 同步状态 |
| POST | `/admin/vercel/status` | Admin | Vercel 同步状态 / 草稿对比 |
| GET | `/admin/export` | Admin | 导出配置 JSON/Base64 |
| GET | `/admin/dev/captures` | Admin | 查看本地抓包记录 |
| DELETE | `/admin/dev/captures` | Admin | 清空本地抓包记录 |
| GET | `/admin/chat-history` | Admin | 查看服务器端对话记录 |
| DELETE | `/admin/chat-history` | Admin | 清空服务器端对话记录 |
| GET | `/admin/chat-history/{id}` | Admin | 查看单条服务器端对话记录 |
| DELETE | `/admin/chat-history/{id}` | Admin | 删除单条服务器端对话记录 |
| PUT | `/admin/chat-history/settings` | Admin | 更新对话记录保留条数 |
| GET | `/admin/version` | Admin | 查询当前版本与最新 Release |

OpenAI `/v1/*` 仍是规范路径。对于只配置 DS2API 根地址的客户端，同一套 OpenAI handler 也通过根路径快捷路由暴露：`/models`、`/models/{id}`、`/chat/completions`、`/responses`、`/responses/{response_id}`、`/embeddings`、`/files`、`/files/{file_id}`。

服务器端记录本质上是 DeepSeek 上游响应归档：OpenAI Chat、OpenAI Responses、Claude Messages、Gemini GenerateContent 等直连 DeepSeek 的生成接口，在收到上游响应后会于各协议回译/裁剪前写入记录；列表按请求创建时间倒序展示，流式请求会在生成过程中持续刷新状态与详情。WebUI「API 测试」发出的请求也会进入该记录。

---

## 健康检查

### `GET /healthz`

```json
{"status": "ok"}
```

### `GET /readyz`

```json
{"status": "ready"}
```

---

## OpenAI 兼容接口

### `GET /v1/models`

无需鉴权。返回当前支持的 DeepSeek 原生模型列表。

**响应示例**：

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

> 说明：`/v1/models` 返回的是规范化后的模型 ID（DeepSeek 原生模型 + Gemini 标准模型）；常见 alias 仅用于请求入参解析，不会在该接口中单独展开返回。带 `-nothinking` 后缀的模型表示无论请求里是否显式开启 thinking / reasoning，都会强制关闭思考输出。

### 模型 alias 解析策略

对 `chat` / `responses` / `embeddings` 的 `model` 字段采用“宽进严出”：

1. 先匹配 DeepSeek 原生模型。
2. 再匹配 `model_aliases` 精确映射。
3. 如果请求名以 `-nothinking` 结尾，则在最终解析出的规范模型上追加对应的无思考变体。
4. 仍未命中则返回 `invalid_request_error`。当前不会按未知模型家族做启发式兜底；需要新增兼容名时请通过 `model_aliases` 明确配置。

当前内置默认 alias 来自 `internal/config/models.go`，`config.model_aliases` 会在运行时覆盖或补充同名映射。节选：

- OpenAI / Codex：`gpt-4o`、`gpt-4.1`、`gpt-5`、`gpt-5.5`、`gpt-5-codex`、`gpt-5.3-codex`、`codex-mini-latest`
- OpenAI reasoning：`o1`、`o3`、`o3-deep-research`、`o4-mini`
- Claude：`claude-opus-4-6`、`claude-sonnet-4-6`、`claude-haiku-4-5`、`claude-3-5-sonnet-latest`
- Gemini 标准模型：`gemini-pro`、`gemini-flash`、`gemini-flash-lite`
- Gemini 兼容别名（均解析到上面三个标准模型之一）：历史版本命名 `gemini-3.1-pro`、`gemini-3-pro`、`gemini-3-flash`、`gemini-3.1-flash`、`gemini-3.1-flash-lite`、`gemini-2.5-pro`、`gemini-2.5-flash`、`gemini-2.5-flash-lite`、`gemini-2.0-flash`、`gemini-2.0-flash-lite`、`gemini-1.5-pro`、`gemini-1.5-flash`；以及档位命名 `gemini-pro-plus`、`gemini-pro-advanced`、`gemini-flash-plus`、`gemini-flash-advanced`、`gemini-flash-lite-plus`、`gemini-flash-lite-advanced`、`gemini-pro-vision`、`gemini-pro-latest`、`gemini-flash-latest`
- 其他内置精确 alias：`llama-3.1-70b-instruct`、`qwen-max`

上述 alias 若在请求名后追加 `-nothinking` 后缀，也会映射到对应的强制关闭 thinking 版本。
当前视觉能力仅对应 `deepseek-v4-vision` / `deepseek-v4-vision-nothinking`，不会解析出独立的 `vision-search` 变体。

退役历史模型（如 `claude-1.*`、`claude-2.*`、`claude-instant-*`、`gpt-3.5*`）会被显式拒绝。

### `POST /v1/chat/completions`

> 路径说明：除规范路径 `/v1/chat/completions` 外，也支持根路径快捷别名 `/chat/completions`。在 Vercel Runtime 上，`vercel.json` 仅把规范路径 `/v1/chat/completions` 重写到 Node 流式桥接；根路径快捷别名仍走 Go 主链路。因此 Vercel 上需要实时流式时请使用 `/v1/chat/completions`。

**请求头**：

```http
Authorization: Bearer your-api-key
Content-Type: application/json
```

**请求体**：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `model` | string | ✅ | 支持 DeepSeek 原生模型 + 常见 alias（如 `gpt-5.5`、`gpt-5.4-mini`、`gpt-5.3-codex`、`o3`、`claude-opus-4-6`、`claude-sonnet-4-6`、`gemini-2.5-pro`、`gemini-3.1-pro`、`gemini-3-flash` 等）；若模型名带 `-nothinking` 后缀，则强制关闭 thinking / reasoning |
| `messages` | array | ✅ | OpenAI 风格消息数组 |
| `stream` | boolean | ❌ | 默认 `false` |
| `tools` | array | ❌ | Function Calling 定义 |
| `temperature` 等 | any | ❌ | 兼容透传字段（最终效果由上游决定） |

#### 非流式响应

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
        "content": "最终回复",
        "reasoning_content": "思考内容（开启 thinking 时）"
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

#### 流式响应（`stream=true`）

SSE 格式：每段为 `data: <json>\n\n`，结束为 `data: [DONE]`。

```text
data: {"id":"...","object":"chat.completion.chunk","choices":[{"delta":{"role":"assistant"},"index":0}]}

data: {"id":"...","object":"chat.completion.chunk","choices":[{"delta":{"reasoning_content":"..."},"index":0}]}

data: {"id":"...","object":"chat.completion.chunk","choices":[{"delta":{"content":"..."},"index":0}]}

data: {"id":"...","object":"chat.completion.chunk","choices":[{"delta":{},"index":0,"finish_reason":"stop"}],"usage":{...}}

data: [DONE]
```

**字段说明**：

- 首个 delta 包含 `role: assistant`
- 开启 thinking 时会输出 `delta.reasoning_content`
- 普通文本输出 `delta.content`
- 最后一段包含 `finish_reason` 和 `usage`
- token 计数基于本地标准化估算（通过字符/词长估算 prompt/completion/reasoning token 数）；失败/中断型结束（例如 `response.failed`）可能不会携带 `usage`

#### Tool Calls

当请求中含 `tools` 时，DS2API 做防泄漏处理：

**非流式**：识别到工具调用时，返回 `message.tool_calls`，设置 `finish_reason=tool_calls`，`message.content=null`。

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

**流式**：命中高置信特征后立即输出 `delta.tool_calls`（不等待完整工具参数闭合），并持续发送 arguments 增量；已确认的工具调用片段不会回流到 `delta.content`。

补充说明：

- **非代码块上下文**下，工具负载即使与普通文本混合，也会按特征识别并产出可执行 tool call（前后普通文本仍可透传）。
- 解析器当前把推荐半角管道符 EPSE 外壳（`<|EPSE|tool_calls>` / `<|EPSE|invoke name="...">` / `<|EPSE|parameter name="...">`）、EPSE wrapper 别名（`<epse|tool_calls>`、`<|tool_calls>`）、常见 EPSE 分隔符漏写形态（如 `<|EPSE tool_calls>` / `<|EPSE invoke>` / `<|EPSE parameter>`）、`EPSE` 与工具标签名黏连的常见 typo（如 `<EPSEtool_calls>` / `<EPSEinvoke>` / `<EPSEparameter>`）、控制分隔符漂移（如 `<EPSE␂tool_calls>` / 原始 STX `\x02`）、CJK 尖括号、全角感叹号、顿号、PascalCase 本地名、弯引号属性值与属性尾部分隔符漂移（如 `<EPS|parameter name="command"|>...〈/EPS|parameter〉` / `<！EPSE！invoke name=“Bash”>` / `<、EPSE、tool_calls>` / `<DSmartToolCalls>` / `<EPSEtool_calls※>`）、任意协议前缀壳（如 `<proto💥tool_calls>`）和旧式 canonical XML 工具块（`<tool_calls>` / `<invoke name="...">` / `<parameter name="...">`）作为可执行调用解析；这些非结构性分隔符壳会先归一化回 XML，内部仍以 XML 解析语义为准，CDATA 开头也会容错 `<！[CDATA[` / `<、[CDATA[`。旧式 `<tools>`、`<tool_call>`、`<tool_name>`、`<param>`、`<function_call>`、`tool_use`、antml 风格与纯 JSON `tool_calls` 片段默认都会按普通文本处理；完整但 malformed 的 wrapper 同样会作为普通文本释放。
- 解析层不会因为参数值为空而丢弃工具调用；显式空字符串或纯空白参数会按空字符串进入结构化 `tool_calls`。Prompt 会要求模型不要主动输出空参数，缺参/空命令的拒绝应由工具执行侧或客户端 schema 校验负责。
- 当最终可见正文为空但思维链里包含可执行工具调用时，Chat / Responses 会在收尾阶段补发标准 OpenAI `tool_calls` / `function_call` 输出；如果客户端未开启 thinking / reasoning，该思维链只用于检测，不会作为可见正文或 `reasoning_content` 暴露。
- Markdown fenced code block（例如 ```json ... ```）和行内 code span（例如 `` `<tool_calls>...</tool_calls>` ``）中的 `tool_calls` 仅视为示例文本，不会被执行。

---

### `GET /v1/models/{id}`

无需鉴权。入参支持 alias（例如 `gpt-4o`），返回的是映射后的 DeepSeek 模型对象。

### `POST /v1/responses`

OpenAI Responses 风格接口，兼容 `input` 或 `messages`。

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `model` | string | ✅ | 支持原生模型 + alias 自动映射 |
| `input` | string/array/object | ❌ | 与 `messages` 二选一 |
| `messages` | array | ❌ | 与 `input` 二选一 |
| `instructions` | string | ❌ | 自动前置为 system 消息 |
| `stream` | boolean | ❌ | 默认 `false` |
| `tools` | array | ❌ | 与 chat 同样的工具识别与转译策略（含代码块示例豁免） |
| `tool_choice` | string/object | ❌ | 支持 `auto`/`none`/`required` 与强制函数（`{"type":"function","name":"..."}`） |

**非流式响应**：返回标准 `response` 对象，`id` 形如 `resp_xxx`，并写入内存 TTL 存储。
当 `tool_choice=required` 且未产出有效工具调用时，返回 HTTP `422`（`error.code=tool_choice_violation`）。

**流式响应（SSE）**：最小事件序列如下。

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

流式场景下若 `tool_choice=required` 违规，会返回 `response.failed` 后结束（不再发送 `response.completed`）。

> 当前版本说明：解析层默认“尽量提取结构化 tool call”，未启用基于 `tools` allow-list 的硬拒绝；是否执行仍应由你的工具执行器做白名单校验。

### `GET /v1/responses/{response_id}`

需要业务鉴权。查询 `POST /v1/responses` 生成并缓存的 response 对象（按调用方鉴权隔离，仅同一 key/token 可读取）。

> 当前为内存 TTL 存储，默认过期时间 `900s`（可用 `responses.store_ttl_seconds` 调整）。

### `POST /v1/embeddings`

需要业务鉴权。返回 OpenAI Embeddings 兼容结构。

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `model` | string | ✅ | 支持原生模型 + alias 自动映射 |
| `input` | string/array | ✅ | 支持字符串、字符串数组、token 数组 |

> 需配置 `embeddings.provider`。当前支持：`mock` / `deterministic` / `builtin`（三者都走同一套本地确定性实现）。未配置或不支持时返回标准错误结构（HTTP 501）。

### `POST /v1/images/generations` / `POST /v1/images/edits`

需要业务鉴权。由 **muse** provider 提供（需配置 `muse` 与 worker，账号 `provider: "muse"` + `hatch_sess` cookie）。返回 OpenAI Images 兼容结构。

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `model` | string | ✅ | 必须是 `muse-image`（或 `muse/image`、`image`）；文本/视频模型返回 400 `unsupported_model` |
| `prompt` | string | ✅ | 生成或编辑指令，空值返回 400 |
| `n` | int | ❌ | 1–4（`DS2API_IMAGES_MAX_N` / worker `MUSE_IMAGE_MAX_N` 可下调），默认 1 |
| `size` | string | ❌ | `1024x1024` 形式或 `auto`；其他格式返回 400 |
| `aspect_ratio` | string | ❌ | `1:1` / `16:9` / `9:16` / `4:3` / `3:4` 等；写入上游指令 |
| `response_format` | string | ❌ | `b64_json`（默认）或 `url` |
| `async` | bool | ❌ | `true` 时改走任务队列，立即返回 202 与 task id（等价 `POST /v1/images/tasks`） |
| `idempotency_key` | string | ❌ | 与 `Idempotency-Key` 头同义；同 key 同请求复用一个任务 |
| `image` / `file` | 文件或 data URI | edits 必填 | 参考图：multipart 字段 `image`/`image[]`/`file`/`file[]`，或 JSON `data:image/...;base64,` 字符串（数组亦可） |

约束与行为：

- 非 muse provider 调用这两个入口返回 400 `unsupported_provider`，不会静默落到 DeepSeek。
- `/v1/images/edits` 也接受 JSON（用 `data:` URI 传参考图）；`/v1/images/generations` 只接受 JSON。
- 参考图上限 16 MiB/张（`MUSE_REFERENCE_MAX_BYTES`），请求体上限 100 MiB。
- 结果只包含本次生成：worker 打开全新 thread（非空即 `thread_isolation_error`），只读最后一个 agent 气泡内的图片，用户上传预览不会被当输出；参考图上传无可见回执时返回 502 `upload_unconfirmed`，且不会提交 prompt。
- `response_format=url` 时 `data[i].url` 指向本网关 `GET /v1/images/media/{media_id}`，仅生成者可用（他人 404）；媒体归属表是进程内 TTL（默认 30 分钟），多实例/Vercel 部署请用 `b64_json`。
- 媒体不套用文本的空输出重试：提交后超时只返回失败（上游可能已计费），只有提交前的 429 才轮换账号。
- `size` / `aspect_ratio` 会随请求结构传给 worker（muse.ai 输入框本身无独立参数），图片 `prompt` 按调用方原文透传，不再额外拼接包裹或构图/去水印模板句。
- 图片返回原图尺寸：muse.ai 自 2026-11-19 起在聊天气泡里只画约 498px 的缩略图；worker 会点开图片查看器取更大的那张，取不到时回退缩略图并在 worker 日志记一条。
- ⚠️ 媒体 DOM 选择器尚未用真实 Muse 账号验证，上线前请运行 `python scripts/muse_media_live_check.py`。

### `POST /v1/images/tasks` / `POST /v1/images/tasks/edits`

需要业务鉴权，只由 muse provider 服务；请求体与上面的 `generations` / `edits` 相同。用于反向代理或 Vercel 函数超时短于一次生图的场景：立即返回 202，由 worker 在后台完成并持久化。

```
POST /v1/images/tasks
Idempotency-Key: optional-string

{"model":"muse-image","prompt":"a red fox","n":1,"aspect_ratio":"3:4"}
-> 202 {"id":"img_…","task_id":"img_…","object":"image.task","status":"queued","progress":0,"created_at":…}
```

- `status` 为任务生命周期：`queued` / `processing` / `completed` / `failed` / `interrupted`；完成前响应里没有 `data`。
- 相同 `Idempotency-Key` + 相同请求返回同一个任务；同 key 不同请求返回 409 `conflict`。
- 队列满（默认 8 个排队+运行中的任务，`MUSE_IMAGE_QUEUE_MAX`）返回 429 `queue_full`。
- worker 重启不会重跑：进行中的任务变 `interrupted`（`error_code=job_interrupted`），结果字节仍在 `MUSE_MEDIA_DIR` 中按 TTL 保留。

### `GET /v1/images/tasks/{task_id}` / `GET /v1/images/tasks`

需要业务鉴权，按调用方隔离（worker 校验 `caller_id`，他人查询为 404）。轮询返回任务对象；`completed` 时附带 `data[]`，元素结构与同步图片接口一致（`b64_json`，或 `response_format=url` 时指向本网关 `/v1/images/media/{media_id}`）。`GET /v1/images/tasks` 列出本调用方最新的任务（`?limit=`，默认 50）。

### `POST /v1/videos` / `GET /v1/videos[/{id}][/content]`

需要业务鉴权，同样只由 muse provider 服务（模型须为 `muse-video`）。视频是异步任务：提交立即返回 id，由 worker 在后台驱动浏览器完成并持久化状态。

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `model` | string | ✅ | `muse-video` |
| `prompt` | string | ✅ | 视频指令 |
| `seconds` | int | ❌ | 1–60，其他值返回 400；写入上游指令（muse.ai 无时长参数） |
| `size` | string | ❌ | 构图/画幅提示，写入上游指令 |
| `aspect_ratio` | string | ❌ | `16:9` / `9:16` 等，写入上游指令 |
| `input_reference` / `image` | file | ❌ | 参考帧（multipart）；多张时第一张为首帧 |

- `POST /v1/videos` 返回 201 与 `{id, object:"video", status, progress, created_at, ...}`；状态为 `queued`/`processing`/`completed`/`failed`/`interrupted`。`/v1/videos/generations` 与 `/v1/videos/generations/{id}` 是等价别名。
- `GET /v1/videos/{id}` 与 `GET /v1/videos/{id}/content` 按调用方隔离：worker 校验 `caller_id`，他人查询为 404；未完成取内容返回 409 `job_incomplete`。
- worker 重启不会悄悄重跑：运行中的任务变成 `interrupted`（`error_code=job_interrupted`），结果字节保存在 `MUSE_MEDIA_DIR`（默认 24 小时 TTL）。

### `POST /v1/files`

需要业务鉴权。兼容 OpenAI Files 上传接口，当前仅支持 `multipart/form-data`。

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `file` | file | ✅ | 上传文件二进制 |
| `purpose` | string | ❌ | 透传到上游用途字段 |

约束与行为：

- 请求必须为 `multipart/form-data`，否则返回 `400`。
- 请求体总大小上限 **100 MiB**（超限返回 `413`）。
- 成功返回 OpenAI `file` 对象（`id/object/bytes/filename/purpose/status` 等字段），并附带 `account_id` 便于定位来源账号。

### `GET /v1/files/{file_id}`

需要业务鉴权。查询 DeepSeek 上传文件的当前状态，并返回 OpenAI `file` 对象；未找到匹配文件时返回 `404`。

---

## Claude 兼容接口

除标准路径 `/anthropic/v1/*` 外，还支持快捷路径 `/v1/messages`、`/messages`、`/v1/messages/count_tokens`、`/messages/count_tokens`。
实现上统一走 OpenAI Chat Completions 解析与回译链路，避免多套解析逻辑分叉维护。

### `GET /anthropic/v1/models`

无需鉴权。

**响应示例**：

```json
{
  "object": "list",
  "data": [
    {"id": "claude-sonnet-4-6", "object": "model", "created": 1715635200, "owned_by": "anthropic"},
    {"id": "claude-sonnet-4-6-nothinking", "object": "model", "created": 1715635200, "owned_by": "anthropic"},
    {"id": "claude-haiku-4-5", "object": "model", "created": 1715635200, "owned_by": "anthropic"},
    {"id": "claude-haiku-4-5-nothinking", "object": "model", "created": 1715635200, "owned_by": "anthropic"},
    {"id": "claude-opus-4-6", "object": "model", "created": 1715635200, "owned_by": "anthropic"},
    {"id": "claude-opus-4-6-nothinking", "object": "model", "created": 1715635200, "owned_by": "anthropic"}
  ],
  "first_id": "claude-opus-4-6",
  "last_id": "claude-3-haiku-20240307-nothinking",
  "has_more": false
}
```

> 说明：示例仅展示部分模型；实际返回除当前主别名外，还包含 Claude 4.x snapshots、3.x 历史模型 ID 与常见别名，并为这些可映射模型额外提供 `-nothinking` 变体。

### `POST /anthropic/v1/messages`

**请求头**：

```http
x-api-key: your-api-key
Content-Type: application/json
anthropic-version: 2023-06-01
```

> `anthropic-version` 可省略，服务端会自动补为 `2023-06-01`。

**请求体**：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `model` | string | ✅ | 例如 `claude-sonnet-4-6` / `claude-opus-4-6` / `claude-haiku-4-5`（兼容 `claude-sonnet-4-5`、`claude-3-5-haiku-latest`），并支持历史 Claude 模型 ID；若模型名带 `-nothinking` 后缀，则强制关闭 thinking / reasoning |
| `messages` | array | ✅ | Claude 风格消息数组 |
| `max_tokens` | number | ❌ | 缺省自动补 `8192`；当前实现不会硬性截断上游输出 |
| `stream` | boolean | ❌ | 默认 `false` |
| `system` | string | ❌ | 可选系统提示 |
| `tools` | array | ❌ | Claude tool 定义 |
| `thinking` | object | ❌ | Anthropic thinking 配置；会转译为下游 reasoning 控制，`-nothinking` 模型会忽略 |
| `temperature` | number | ❌ | 透传到下游；若同时提供 `top_p`，以 `temperature` 为准 |
| `top_p` | number | ❌ | 当未提供 `temperature` 时透传到下游 |
| `stop_sequences` | array | ❌ | 透传到下游停用序列 |
| `tool_choice` | string/object | ❌ | 支持 `auto` / `none` / `required` / `{"type":"function","name":"..."}`，并会转译为下游工具选择 |

> 说明：上述 `thinking`、`temperature`、`top_p`、`stop_sequences`、`tool_choice` 都会走兼容层转译；最终是否生效仍取决于当前模型和上游能力。`temperature` 与 `top_p` 同时存在时，`temperature` 优先。

#### 非流式响应

```json
{
  "id": "msg_1738400000000000000",
  "type": "message",
  "role": "assistant",
  "model": "claude-sonnet-4-6",
  "content": [
    {"type": "text", "text": "回复内容"}
  ],
  "stop_reason": "end_turn",
  "stop_sequence": null,
  "usage": {
    "input_tokens": 12,
    "output_tokens": 34
  }
}
```

若识别到工具调用，`stop_reason=tool_use`，`content` 中返回 `tool_use` block。

#### 流式响应（`stream=true`）

SSE 使用 `event:` + `data:` 双行格式，JSON 中保留 `type` 字段。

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

**说明**：

- 默认支持 thinking 的模型会输出 `thinking` block / `thinking_delta`；请求显式关闭 thinking 或使用 `-nothinking` 模型时不会输出
- 带 `-nothinking` 后缀的模型会强制关闭 thinking，即使请求显式传了 `thinking` / `reasoning` / `reasoning_effort` 也不会输出 `thinking_delta`
- 不会输出 `signature_delta`（上游 DeepSeek 未提供可验证签名）
- `tools` 场景优先避免泄露原始工具 JSON，不强制发送 `input_json_delta`

### `POST /anthropic/v1/messages/count_tokens`

**请求**：

```json
{
  "model": "claude-sonnet-4-6",
  "messages": [
    {"role": "user", "content": "你好"}
  ]
}
```

**响应**：

```json
{
  "input_tokens": 5
}
```

---

## Gemini 兼容接口

支持路径：

- `/v1beta/models/{model}:generateContent`
- `/v1beta/models/{model}:streamGenerateContent`
- `/v1/models/{model}:generateContent`（兼容路径）
- `/v1/models/{model}:streamGenerateContent`（兼容路径）

鉴权方式同业务接口（`Authorization: Bearer <token>` 或 `x-api-key`）。
实现上统一走 OpenAI Chat Completions 解析与回译链路，避免多套解析逻辑分叉维护。

### `POST /v1beta/models/{model}:generateContent`

请求体兼容 Gemini `contents` / `tools` 字段，模型名可用 alias 自动映射到 DeepSeek 模型；若路径中的模型名带 `-nothinking` 后缀，则最终会映射到对应的无思考模型。

响应为 Gemini 兼容结构，核心字段包括：

- `candidates[].content.parts[].text`
- `candidates[].content.parts[].thought=true`（thinking 输出）
- `candidates[].content.parts[].functionCall`（工具调用时）
- `usageMetadata`（`promptTokenCount` / `candidatesTokenCount` / `totalTokenCount`）

### `POST /v1beta/models/{model}:streamGenerateContent`

返回 SSE（`text/event-stream`），每个 chunk 为一条 `data: <json>`：

- 常规文本：持续返回增量文本 chunk
- thinking：持续返回 `parts[].thought=true` 的增量 chunk
- `tools` 场景：会缓冲并在结束时输出 `functionCall` 结构
- 结束 chunk：包含 `finishReason: "STOP"` 与 `usageMetadata`
- token 计数基于本地标准化估算（通过字符/词长估算 prompt/completion/reasoning token 数）

### Gemini Web 上游流控保护与自动切号重试机制

当使用 Google Gemini Web 上游（`gemini` 提供商）时，若高频并发请求触发 Google 临时流控：

- **错误识别**：解析器会自动识别上游返回的 `BardErrorInfo: [1095]` 状态码。
- **自动冷却 (Cooldown)**：触发流控的账号将自动进入冷却状态，时长由环境变量 `DS2API_GEMINI_COOLDOWN_SECONDS` 控制（默认 `60` 秒）。冷却期间该账号暂停调度。
- **自动切号重试 (Auto-switch Retry)**：
  - 非流式请求：自动切换至账号池中的下一个可用 Gemini 账号重试，上限为 `min(可用账号数, 5)` 次。
  - 流式请求：采用首块缓冲机制（Buffer-until-first-chunk），在向下游客户端发送首个 SSE 数据块前发生 1095 错误时，安全切换账号重试。
  - **流式中途截断处理**：若 1095 错误发生在数据已开始向客户端传输的中途，连接会中止并返回截断错误 `gemini upstream throttled mid-stream (BardErrorInfo 1095); output truncated`，避免客户端误将残缺内容当作完整回复。
- **全冷却错误映射**：若账号池中所有 Gemini 账号均在冷却中，接口返回 HTTP `429 Too Many Requests`，OpenAI 兼容错误码为 `all_gemini_accounts_cooling_down`。
- **请求超时时间 (Timeout)**：Gemini Web 客户端请求超时由环境变量 `DS2API_GEMINI_TIMEOUT_SECONDS` 控制（默认 `300` 秒 / 5 分钟），有效支持大长文本提示词（如小说翻译/长文处理）所需的耗时生成，避免触发 `context deadline exceeded`。

---

## Ollama 兼容接口

- `POST /api/show` 请求体：`{"model":"<model-id>"}`。
- 响应字段使用小写 `id`（不是 `ID`），并返回 `capabilities` 数组，便于与 Ollama 风格客户端/严格 schema 对齐。

示例响应：

```json
{
  "id": "deepseek-v4-flash",
  "capabilities": ["tools", "thinking"]
}
```

## Admin 接口

### `POST /admin/login`

无需鉴权。

**请求**：

```json
{
  "admin_key": "admin",
  "expire_hours": 24
}
```

`expire_hours` 可省略，默认 `24`。

**响应**：

```json
{
  "success": true,
  "token": "<jwt>",
  "expires_in": 86400
}
```

### `GET /admin/verify`

需要 JWT：`Authorization: Bearer <jwt>`

**响应**：

```json
{
  "valid": true,
  "expires_at": 1738400000,
  "remaining_seconds": 72000
}
```

### `GET /admin/vercel/config`

返回 Vercel 预配置状态。优先读取环境变量，其次回退到已保存的 `vercel` 配置块。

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

返回脱敏后的配置，包含 `keys` 与 `api_keys`。

```json
{
  "keys": ["k1", "k2"],
  "api_keys": [
    {"key": "k1", "name": "主 Key", "remark": "生产流量"},
    {"key": "k2", "name": "备用 Key", "remark": "压测"}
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

只更新 `keys`、`api_keys`、`accounts`、`model_aliases`。
如果同时发送 `api_keys` 与 `keys`，优先保留 `api_keys` 中的结构化 `name` / `remark`；`keys` 仅作为旧格式兼容回退。

**请求**：

```json
{
  "keys": ["k1", "k2"],
  "api_keys": [
    {"key": "k1", "name": "主 Key", "remark": "生产流量"},
    {"key": "k2", "name": "备用 Key", "remark": "压测"}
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

读取运行时设置与状态，返回：

- `success`
- `admin`（`has_password_hash`、`jwt_expire_hours`、`jwt_valid_after_unix`、`default_password_warning`）
- `runtime`（`account_max_inflight`、`account_max_queue`、`global_max_inflight`、`token_refresh_interval_hours`）
- `responses` / `embeddings`
- `auto_delete`（`mode`：`none` / `single` / `all`；旧配置 `sessions=true` 仍按 `all` 处理）
- `current_input_file`（`enabled` 默认返回 `false`、`min_chars`）
- `thinking_injection`（`enabled` 默认返回 `false`、`prompt`、`default_prompt`）
- `expert_prompt_segment`（`enabled` 默认返回 `true`、`max_chars`）
- `auto_route_vision`（`enabled` 默认返回 `false`）
- `model_aliases`
- `env_backed`、`needs_vercel_sync`
- `toolcall` 策略已固定为 `feature_match + high`，不再通过 settings 返回或修改

### `PUT /admin/settings`

热更新运行时设置。支持更新：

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
- `toolcall` 策略已固定，不再作为可写入字段

### `POST /admin/settings/password`

更新管理密码并使旧 JWT 失效。

请求示例：

```json
{"new_password":"your-new-password"}
```

也兼容 `{"password":"your-new-password"}`。

### `POST /admin/config/import`

导入完整配置，支持：

- `mode=merge`（默认）
- `mode=replace`

请求可直接传配置对象，或使用 `{"config": {...}, "mode":"merge"}` 包裹格式。
也支持在查询参数里传 `?mode=merge` / `?mode=replace`。
`replace` 模式会按完整配置结构替换（保留 Vercel 同步元信息）；`merge` 模式会合并 `keys`、`api_keys`、`accounts`、`model_aliases`，并覆盖 `admin`、`runtime`、`responses`、`embeddings` 中的非空字段。`auto_delete`、`current_input_file` 建议通过 `/admin/settings` 或配置文件管理；`compat` 与 `toolcall` 相关字段会被忽略。

> 注意：`merge` 模式不会更新 `auto_delete`、`current_input_file`。

### `GET /admin/config/export`

导出完整配置，返回 `config`、`json`、`base64` 三种格式。

响应示例：


> 注：`_vercel_sync_hash` 和 `_vercel_sync_time` 为内部同步元数据字段，用于 Vercel 配置漂移检测。

### `POST /admin/keys`

```json
{"key": "new-api-key", "name": "主 Key", "remark": "生产流量"}
```

**响应**：`{"success": true, "total_keys": 3}`

### `PUT /admin/keys/{key}`

更新指定 API key 的 `name` / `remark`，路径参数中的 `key` 为只读标识，不可修改。

```json
{"name": "备用 Key", "remark": "压测"}
```

**响应**：`{"success": true, "total_keys": 3}`

### `DELETE /admin/keys/{key}`

**响应**：`{"success": true, "total_keys": 2}`

### `GET /admin/proxies`

列出代理配置（密码与轮换 key 不回传，仅返回 `has_password` / `rotate.has_key` 标记）。每个节点带 `mode`：`static` 或 `rotate`；轮换节点还会返回 `rotate.lease`（当前出口 IP、端口、协议、`expires_at`、`remaining_seconds`、`fetch_count`、`last_error`）。

### `POST /admin/proxies`

新增代理。请求体支持 `id`（可选，未传则自动生成）、`name`、`type`（`http` / `https` / `socks5` / `socks5h`）、`host`、`port`、`username`、`password`。

轮换代理（proxy xoay）改为提交嵌套对象 `rotate`，此时 `host` / `port` / `username` / `password` 会被忽略并清空：

| 字段 | 说明 |
| --- | --- |
| `rotate.provider` | `proxyxoay`（默认）/ `bestproxy` / `custom` |
| `rotate.endpoint` | 覆盖预设的取 IP 接口，必须是 http(s) 绝对地址；`custom` 时必填 |
| `rotate.key` | `keyxoay`，购买轮换 key 后拿到的密钥（必填，只写不回读） |
| `rotate.network` | 对应 `nhamang`，默认 `random` |
| `rotate.province` | 对应 `tinhthanh`，默认 `0`（随机） |
| `rotate.protocol` | 使用返回值中的 `http`（默认）还是 `socks5` |
| `rotate.whitelist` | 对应 `whitelist`，逗号分隔的 IPv4 白名单 |
| `rotate.ttl_seconds` | 接口未报存活时间时的兜底有效期，默认 300 |
| `rotate.min_remaining_seconds` | 提前多少秒续期，默认 60 |

也接受扁平写法：`rotate_provider`、`rotate_endpoint`、`rotate_key`、`rotate_network`、`rotate_province`、`rotate_protocol`、`rotate_whitelist`、`rotate_ttl_seconds`、`rotate_min_remaining_seconds`。

示例：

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

更新指定代理。若请求中 `password` 为空字符串，则保留原密码；`rotate.key` 与 `rotate.endpoint` 同理（留空表示保留）。`rotate` 字段的三种语义：

- 请求体不出现 `rotate`：保持原有模式（轮换或静态）不变；
- `"rotate": null` 或空对象：切回静态模式，并丢弃 lease；
- `"rotate": {...}`：切换到轮换模式。

### `POST /admin/proxies/{proxyID}/refresh`

强制该轮换节点立刻向服务商取一个新出口并返回结果；静态节点返回 400，取不到新节点返回 502（同时保留旧 lease 的判断在业务侧生效）。

### `DELETE /admin/proxies/{proxyID}`

删除代理，并自动清空所有引用该代理账号的 `proxy_id`，同时释放该代理的轮换 lease。

### `POST /admin/proxies/test`

测试代理连通性：传 `proxy_id` 时测试已保存代理；不传时按请求体代理字段做临时连通性测试。轮换代理会先解析当前 lease（必要时取新节点）再发起连通性测试，响应中的 `rotated_endpoint` 即实际测试的出口。

### `GET /admin/accounts`

**查询参数**：

| 参数 | 默认 | 范围 |
| --- | --- | --- |
| `page` | `1` | ≥ 1 |
| `page_size` | `10` | 1–5000 |
| `q` | 空 | 按 identifier / email / mobile 过滤 |

**响应**：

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

### `POST /admin/accounts`

```json
{"email": "user@example.com", "password": "pwd"}
```

**响应**：`{"success": true, "total_accounts": 6}`

### `PUT /admin/accounts/{identifier}`

更新指定账号的 `name` / `remark`。路径参数中的 `identifier` 可以是 email 或 mobile，且不可修改。

```json
{"name": "主账号", "remark": "团队共享"}
```

**响应**：`{"success": true, "total_accounts": 6}`

### `GET /admin/accounts/{identifier}/quota`

查询指定账号的用量。Gemini 返回 5 小时 / 周度窗口与分模型配额；Muse 返回 muse.ai Settings → Usage 面板的套餐、周用量与附加 token 余额（`provider: "muse"`）。

**权限**：Admin

**查询参数**：

| 参数 | 类型 | 说明 |
| --- | --- | --- |
| `refresh` | boolean | 是否强制刷新（跳过 45 秒服务端缓存）。传 `true` 触发即时向上游查询。 |

Muse 账号的响应结构不同（muse.ai 不提供 5 小时窗口与分模型配额）：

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

- `weekly_used_pct` / `extra_used_pct` 是上游面板的百分比原值；`found=false` 且带 `quota_error` 表示面板没读到用量（只读到套餐名），此时管理端保留上一次结果而不是显示编造值。
- cookie 失效返回 `401` 与 `status: "expired"`；`provider: "muse"` 的账号每次查询都会新开浏览器上下文读面板，耗时数秒。


**响应示例**：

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

批量查询所有 Gemini 账号的配额与用量概况。

**权限**：Admin

**查询参数**：

| 参数 | 类型 | 说明 |
| --- | --- | --- |
| `refresh` | boolean | 是否强制刷新（跳过服务端缓存）。传 `true` 触发即时向上游查询。 |

**响应示例**：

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

`identifier` 可为 email、mobile，或 token-only 账号的合成标识（`token:<hash>`）。

**响应**：`{"success": true, "total_accounts": 5}`

### `PUT /admin/accounts/{identifier}/proxy`

更新指定账号绑定代理。

- 请求体：`{"proxy_id":"..."}`；
- `proxy_id` 传空字符串时表示解绑代理；
- `identifier` 支持 email / mobile / token-only 合成标识。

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

| 字段 | 说明 |
| --- | --- |
| `available` | 仍有剩余并发槽位的账号数 |
| `in_use` | 当前已占用的 in-flight 槽位数 |
| `total` | 总账号数 |
| `available_accounts` | 仍有剩余并发槽位的账号 ID 列表 |
| `in_use_accounts` | 当前处于使用中的账号 ID 列表 |
| `max_inflight_per_account` | 每账号并发上限 |
| `global_max_inflight` | 全局并发上限 |
| `recommended_concurrency` | 建议并发值（`total × max_inflight_per_account`） |
| `waiting` | 当前等待中的请求数 |
| `max_queue_size` | 等待队列上限 |

### `POST /admin/accounts/test`

| 字段 | 必填 | 说明 |
| --- | --- | --- |
| `identifier` | ✅ | email / mobile / token-only 合成标识 |
| `model` | ❌ | 默认 `deepseek-v4-flash` |
| `message` | ❌ | 空字符串时仅测试会话创建 |

**响应**：

```json
{
  "account": "user@example.com",
  "success": true,
  "response_time": 1240,
  "message": "API 测试成功（仅会话创建）",
  "model": "deepseek-v4-flash",
  "session_count": 0,
  "config_writable": true,
  "config_warning": ""
}
```

如果传入 `message`，还会附带 `thinking`（当上游返回思考内容时）。

当部署环境配置文件路径不可写（例如容器内默认 `/app/config.json` 只读）时，登录与会话测试仍可继续；此时会返回 `config_warning` 提示 token 仅保存在内存、重启后丢失。

### `POST /admin/accounts/test-all`

可选请求字段：`model`

```json
{
  "total": 5,
  "success": 4,
  "failed": 1,
  "results": [...]
}
```

内部并发上限当前固定为 5。

### `POST /admin/accounts/sessions/delete-all`

清空指定账号的所有 DeepSeek 会话。请求体示例：

```json
{"identifier":"user@example.com"}
```

响应：

```json
{"success": true, "message": "删除成功"}
```

如果账号不存在或删除失败，`success` 会是 `false`，`message` 会返回错误原因。

### `POST /admin/import`

批量导入 keys 与 accounts。

**请求**：

```json
{
  "keys": ["k1", "k2"],
  "accounts": [
    {"email": "user@example.com", "password": "pwd", "token": ""}
  ]
}
```

**响应**：

```json
{
  "success": true,
  "imported_keys": 2,
  "imported_accounts": 1
}
```

### `POST /admin/test`

测试当前 API 可用性（通过自身接口调用）。

| 字段 | 必填 | 默认值 |
| --- | --- | --- |
| `model` | ❌ | `deepseek-v4-flash` |
| `message` | ❌ | `你好` |
| `api_key` | ❌ | 配置中第一个 key |

**响应**：

```json
{
  "success": true,
  "status_code": 200,
  "response": {"id": "..."}
}
```

### `POST /admin/dev/raw-samples/capture`

直接通过服务自身发起一次 `/v1/chat/completions` 请求，并把请求元信息和上游原始 SSE 保存到 `tests/raw_stream_samples/<sample-id>/`。

常用请求字段：

| 字段 | 必填 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `message` | 否 | `你好` | 便捷单轮用户消息 |
| `messages` | 否 | 自动由 `message` 生成 | OpenAI 风格消息数组 |
| `model` | 否 | `deepseek-v4-flash` | 目标模型 |
| `stream` | 否 | `true` | 建议保留流式，以记录原始 SSE |
| `api_key` | 否 | 配置中第一个 key | 调用业务接口使用的 key |
| `sample_id` | 否 | 自动生成 | 样本目录名 |

成功时会在响应头里附带：

- `X-Ds2-Sample-Id`
- `X-Ds2-Sample-Dir`
- `X-Ds2-Sample-Meta`
- `X-Ds2-Sample-Upstream`

如果请求本身成功，但当前进程没有记录到新的上游抓包，会返回：

```json
{"detail":"no upstream capture was recorded"}
```

### `GET /admin/dev/raw-samples/query`

按关键词查询当前进程内存里的抓包记录，并按 `chat_session_id` 归并 `completion + continue` 链。

**查询参数**：

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `q` | 空 | 按请求体/响应体关键词模糊匹配 |
| `limit` | `20` | 返回链条数上限 |

**响应字段**包含：

- `items[].chain_key`
- `items[].capture_ids`
- `items[].round_count`
- `items[].initial_label`
- `items[].request_preview`
- `items[].response_preview`

### `POST /admin/dev/raw-samples/save`

把当前内存中的某条抓包链落盘为 `tests/raw_stream_samples/<sample-id>/`。

支持以下任一种选中方式：

```json
{"chain_key":"session:xxxx","sample_id":"tmp-from-memory"}
```

```json
{"capture_id":"cap_xxx","sample_id":"tmp-from-memory"}
```

```json
{"query":"广州天气","sample_id":"tmp-from-memory"}
```

成功响应会返回 `sample_id`、`dir`、`meta_path`、`upstream_path`。

### `POST /admin/vercel/sync`

| 字段 | 必填 | 说明 |
| --- | --- | --- |
| `vercel_token` | ❌ | 空或 `__USE_PRECONFIG__` 则读环境变量，再回退到已保存配置 |
| `project_id` | ❌ | 空则读 `VERCEL_PROJECT_ID`，再回退到已保存配置 |
| `team_id` | ❌ | 空则读 `VERCEL_TEAM_ID`，再回退到已保存配置 |
| `auto_validate` | ❌ | 默认 `true` |
| `save_credentials` | ❌ | 默认 `true`；保存本次显式填写的 Vercel 凭据，供下次同步复用 |

**成功响应**：

```json
{
  "success": true,
  "validated_accounts": 3,
  "message": "配置已同步，正在重新部署...",
  "deployment_url": "https://..."
}
```

或需要手动部署：

```json
{
  "success": true,
  "validated_accounts": 3,
  "message": "配置已同步到 Vercel，请手动触发重新部署",
  "manual_deploy_required": true
}
```

失败校验的账号会通过 `failed_accounts` 返回；成功保存到 Vercel 的凭据会通过 `saved_credentials` 返回。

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

`POST /admin/vercel/status` 还可以携带 `config_override`，用于对比“草稿配置”和当前已同步配置。

### `GET /admin/export`

```json
{
  "json": "{...}",
  "base64": "ey4uLn0="
}
```

该接口与 `GET /admin/config/export` 返回相同内容，只是路径更短。

### `GET /admin/version`

查询当前构建版本与 GitHub 最新 Release：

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

如果 GitHub API 不可用，响应里会额外包含 `check_error`，但 HTTP 状态仍为 200。

### `GET /admin/dev/captures`

查看本地抓包状态与最近记录（需 Admin 鉴权）：

- `enabled`
- `limit`
- `max_body_bytes`
- `items`

### `DELETE /admin/dev/captures`

清空抓包记录，返回：

```json
{"success":true,"detail":"capture logs cleared"}
```

### `GET /admin/usage`

查询持久化 Token 消耗账本与多维聚合统计数据（需 Admin 鉴权）。数据由后台每 5 秒（`DS2API_USAGE_LEDGER_FLUSH_MS`）异步落盘。

**查询参数**：

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `range` | `all` | 时间预设：`15m`、`1h`、`24h`、`7d`、`30d`、`all`、`custom` |
| `start` | 空 | 毫秒时间戳（当 `range=custom` 时生效） |
| `end` | 空 | 毫秒时间戳（当 `range=custom` 时生效） |
| `tz` | `0` | 客户端时区偏移量（分钟，即 `new Date().getTimezoneOffset()`） |
| `model` | 空 | 按模型名称精确过滤 |
| `account` | 空 | 按账号标识（identifier）精确过滤 |
| `caller` | 空 | 按调用凭据（API key 等）精确过滤 |
| `limit` | `100` | 返回最近明细条数上限（最大 100） |

**缓存策略**：
支持标准 `ETag` 与 `If-None-Match`。若当前筛选范围内账本 revision 无变化，接口直接返回 `304 Not Modified`。

**响应示例**：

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

手动触发从现有对话历史（`chat-history`）向持久化账本的一次性回填（需 Admin 鉴权）。该操作具备幂等性，已回填记录不会重复计入。

---

### `GET /admin/network-detect`

探测网关节点的出口网络环境（需 Admin 鉴权）。

**响应内容**：
- `ipv4`: 公网 IPv4 地址、探测延迟及数据源。
- `ipv6`: 公网 IPv6 地址及探测延迟。
- `cloudflare`: 出口经过的 Cloudflare 数据中心代号（`colo`，如 `HKG`、`SJC`）、地理位置（`loc`）及 WARP 状态。
- `dns`: 网关主机通过系统指令/配置文件解析出的当前可用 DNS 服务器列表。
- `platforms`: 针对 DeepSeek API、Gemini API、Google 连接性（204）、Cloudflare Trace 的并发连通性检测与真实往返延迟。
- `os`: 网关宿主操作系统类型（`windows`, `linux`, `darwin`）。

---

### GitHub 图床接口 (`/admin/image-bed/*`)

基于个人 GitHub 仓库的轻量化图床服务（需 Admin 鉴权，配置保存于 `data/image_bed.json`）：

- `GET /admin/image-bed/config`: 获取当前图床配置（Token 脱敏显示）。
- `PUT /admin/image-bed/config`: 保存图床配置（`owner`, `repository`, `path_prefix`, `token`）。
- `DELETE /admin/image-bed/config`: 清空图床配置。
- `POST /admin/image-bed/validate`: 校验配置的 GitHub 仓库连通性与写入权限。
- `POST /admin/image-bed/upload`: 上传图片（接收 Base64/Data URL），自动按年/月/日分目录存储，返回原始 GitHub URL 及 jsDelivr CDN 加速链接。
- `GET /admin/image-bed/history`: 查询最近上传的图片历史（最多保留 100 条）。
- `DELETE /admin/image-bed/history/{id}`: 删除单条历史记录（支持带参数 `?delete_remote=true` 同步删除 GitHub 仓库源文件）。
- `DELETE /admin/image-bed/history`: 清空全部本地上传历史记录。

---

### 第三方上游服务商接口 (`/admin/providers/*`)

管理兼容 OpenAI 协议的第三方 API 渠道（需 Admin 鉴权，配置保存于 `data/external_providers.json`）：

- `GET /admin/providers`: 列出所有第三方服务商、已同步模型数及 Token 脱敏状态。
- `POST /admin/providers`: 添加第三方服务商（`name`, `base_url`, `token`, `enabled`）。
- `GET /admin/providers/{id}`: 查询单个服务商详情。
- `PUT /admin/providers/{id}`: 更新服务商配置。
- `DELETE /admin/providers/{id}`: 删除服务商配置。
- `POST /admin/providers/{id}/sync`: 探测并自动拉取上游 `/models` 列表并规范化入库。
- `POST /admin/providers/{id}/inspect`: 对上游模型实测工具调用（Tools）、深度推理（Reasoning）与视觉多模态（Vision）支持度。

---

### Codex / ChatGPT OAuth 接口 (`/admin/codex/*`)

通过官方 OpenAI OAuth PKCE 接入 ChatGPT Plus / Pro / Team 账号：

- `POST /admin/codex/login/start`: 发起 OAuth PKCE 登录会话，支持指定回调监听端口 `port`（默认 1455），返回 `session_id`、`authorize_url` 与 `state`。
- `POST /admin/codex/login/poll`: 轮询登录状态。当用户完成授权跳转后，服务自动换取 Token 并添加或更新上游账号池。
- `POST /admin/codex/login/complete`: 适用于无头环境或远程部署，手动提交浏览器授权回调链接（含 `code` 与 `state`）完成令牌交换。
- `POST /admin/codex/login/cancel`: 取消正在进行的登录会话。
- `GET /admin/codex/accounts`: 获取当前所有已接入的 Codex 账号状态、到期时间与套餐类型。
- `POST /admin/codex/accounts/refresh`: 强制使用 Refresh Token 刷新账号的 Access Token 凭据。
- `POST /admin/codex/accounts/test`: 向 Codex 上游发送轻量模型探测请求，测量延迟与凭据有效性。
- `DELETE /admin/codex/accounts`: 从账号池中解绑并移除指定的 Codex 账号。

### Codex 原生 Responses 协议透传 (`POST /codex/v1/responses`)

支持直接以 OpenAI Responses 官方请求体格式调用 Codex 运行时，具备双向流式 SSE 与原生工具调用能力。


**响应**：

```json
{
  "success": true,
  "imported": 42,
  "skipped": 0,
  "total": 42
}
```

---

## 错误响应格式

兼容路由（`/v1/*`、`/anthropic/*`）统一使用以下结构：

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

Admin 接口保持 `{"detail":"..."}`。

Gemini 路由使用 Google 风格错误结构：

```json
{
  "error": {
    "code": 400,
    "message": "invalid json",
    "status": "INVALID_ARGUMENT"
  }
}
```

建议客户端处理逻辑：检查 HTTP 状态码 + 解析 `error` 或 `detail` 字段。

**常见状态码**：

| 状态码 | 说明 |
| --- | --- |
| `401` | 鉴权失败（key/token 无效，或 Admin JWT 过期） |
| `429` | 请求过多（超出并发上限 + 等待队列，或上游账号 thinking-only 后仍无可见输出；托管账号模式会先尝试一次切号 fresh retry；当前不附带 `Retry-After` 头） |
| `503` | 模型不可用或上游服务异常 |

---

## cURL 示例

### OpenAI 非流式

```bash
curl http://localhost:5001/v1/chat/completions \
  -H "Authorization: Bearer your-api-key" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "deepseek-v4-flash",
    "messages": [{"role": "user", "content": "你好"}],
    "stream": false
  }'
```

### OpenAI 流式

```bash
curl http://localhost:5001/v1/chat/completions \
  -H "Authorization: Bearer your-api-key" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "deepseek-v4-pro",
    "messages": [{"role": "user", "content": "解释一下量子纠缠"}],
    "stream": true
  }'
```

### OpenAI Responses（流式）

```bash
curl http://localhost:5001/v1/responses \
  -H "Authorization: Bearer your-api-key" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "gpt-5.3-codex",
    "input": "写一个 golang 的 hello world",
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
    "input": ["第一段文本", "第二段文本"]
  }'
```

### OpenAI 带搜索

```bash
curl http://localhost:5001/v1/chat/completions \
  -H "Authorization: Bearer your-api-key" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "deepseek-v4-flash-search",
    "messages": [{"role": "user", "content": "今天的新闻"}],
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
    "messages": [{"role": "user", "content": "北京今天天气怎么样？"}],
    "tools": [
      {
        "type": "function",
        "function": {
          "name": "get_weather",
          "description": "获取指定城市的天气",
          "parameters": {
            "type": "object",
            "properties": {
              "city": {"type": "string", "description": "城市名"}
            },
            "required": ["city"]
          }
        }
      }
    ]
  }'
```

### Gemini 非流式

```bash
curl "http://localhost:5001/v1beta/models/gemini-2.5-pro:generateContent" \
  -H "Authorization: Bearer your-api-key" \
  -H "Content-Type: application/json" \
  -d '{
    "contents": [
      {
        "role": "user",
        "parts": [{"text": "用三句话介绍 Go 语言"}]
      }
    ]
  }'
```

### Gemini 流式

```bash
curl "http://localhost:5001/v1beta/models/gemini-2.5-flash:streamGenerateContent" \
  -H "Authorization: Bearer your-api-key" \
  -H "Content-Type: application/json" \
  -d '{
    "contents": [
      {
        "role": "user",
        "parts": [{"text": "写一个简短摘要"}]
      }
    ]
  }'
```

### Claude 非流式

```bash
curl http://localhost:5001/anthropic/v1/messages \
  -H "x-api-key: your-api-key" \
  -H "Content-Type: application/json" \
  -H "anthropic-version: 2023-06-01" \
  -d '{
    "model": "claude-sonnet-4-6",
    "max_tokens": 1024,
    "messages": [{"role": "user", "content": "你好"}]
  }'
```

### Claude 流式

```bash
curl http://localhost:5001/anthropic/v1/messages \
  -H "x-api-key: your-api-key" \
  -H "Content-Type: application/json" \
  -H "anthropic-version: 2023-06-01" \
  -d '{
    "model": "claude-opus-4-6",
    "max_tokens": 1024,
    "messages": [{"role": "user", "content": "解释相对论"}],
    "stream": true
  }'
```

### Admin 登录

```bash
curl http://localhost:5001/admin/login \
  -H "Content-Type: application/json" \
  -d '{"admin_key": "admin"}'
```

### 指定账号请求

```bash
curl http://localhost:5001/v1/chat/completions \
  -H "Authorization: Bearer your-api-key" \
  -H "X-Ds2-Target-Account: user@example.com" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "deepseek-v4-flash",
    "messages": [{"role": "user", "content": "你好"}]
  }'
```
