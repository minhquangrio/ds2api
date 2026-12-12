# Đánh giá bảo mật — DS2API (Web Admin + HTTP API)

- **Ngày:** 2026-11-24
- **Commit được kiểm tra:** `c1328a8` (nhánh `main`, worktree sạch)
- **Phạm vi:** mã nguồn Go (`cmd/`, `internal/`), React admin (`webui/src` → `static/admin`), cấu hình triển khai (`Dockerfile`, `docker-compose.yml`, `vercel.json`, `api/`, `start.mjs`), `go.mod` / `package-lock.json`, lịch sử git.
- **Phương pháp:** review mã nguồn (white-box), đối chiếu luồng dữ liệu từ điểm vào HTTP → middleware → handler → nơi lưu trữ; kiểm tra lịch sử git để tìm bí mật bị commit; không chạy pentest trên instance thật.
- **Giới hạn:** không có URL/staging để test thực tế (header, TLS, hành vi runtime); không có kết quả quét CVE online. Các kết luận dưới đây dựa trên mã nguồn đã đọc.

## 1. Kết luận tổng quan

**Mức rủi ro tổng thể: CAO (High) — chủ yếu do cấu hình mặc định và bí mật đã bị lộ, không phải do lỗi thiết kế xác thực.**

Phần lõi xác thực được viết đúng hơn mặt bằng chung: admin **fail-closed** (không cấu hình khóa thì mọi request admin trả 401), so sánh khóa bằng `subtle.ConstantTimeCompare`, JWT kiểm tra chữ ký bằng `hmac.Equal` + `exp` + `iat` cutoff, mọi route admin đều nằm sau middleware `RequireAdmin`, phục vụ file tĩnh chống path traversal, và **không dùng cookie phiên** nên CSRF gần như không áp dụng.

Điểm yếu tập trung ở 4 nhóm:

1. **Bí mật thật đã nằm trong lịch sử git** (số điện thoại, mật khẩu tài khoản, API key) — phải thu hồi ngay, không chỉ xóa file.
2. **Bề mặt quản trị dùng mặc định yếu**: `docker-compose.yml` mặc định `DS2API_ADMIN_KEY=ds2api`, `start.mjs` mặc định `admin` (và in ra console), `X-Ds2-Internal-Token` mặc định `admin` trên Vercel.
3. **Không có rate limit cho `/admin/login`**, trong khi khóa JWT HMAC lại chính là `DS2API_ADMIN_KEY` → brute-force online hoặc giả mạo token offline nếu khóa yếu.
4. **Thiếu lớp phòng thủ cơ bản**: không security header, không giới hạn body trước xác thực (100 MiB), không re-auth cho thao tác nguy hiểm (đổi mật khẩu admin, export toàn bộ credential).

Với một deployment mặc định (compose/`start.mjs`, mở cổng ra Internet), kẻ tấn công không cần lỗi 0-day: đoán được khóa admin mặc định → chiếm toàn bộ panel → đọc hết mật khẩu/cookie/token của 10 tài khoản và mọi API key.

## 2. Bảng tổng hợp phát hiện

| ID | Mức | Tiêu đề | Vị trí chính |
|----|-----|---------|--------------|
| C-1 | Critical | Credential thật bị commit vào `config.json` trong lịch sử git | commit `2fe86da` |
| C-2 | Critical | Khóa admin mặc định/đoán được trên các đường deploy phổ biến | `docker-compose.yml:18`, `start.mjs:36`, `.env.example:9` |
| H-1 | High | `/admin/login` không rate-limit + JWT secret = khóa admin | `handler_auth.go:48-66`, `admin.go:47-57` |
| H-2 | High | DoS trước xác thực: buffer JSON 100 MiB + `timeout(0)` | `json_utf8.go:26,103-118`, `router.go:98` |
| H-3 | High | Không re-auth: đổi mật khẩu admin/import có thể chiếm quyền vĩnh viễn | `handler_settings_write.go:116-140`, `handler_config_import.go:101-109` |
| H-4 | High | `/admin/config/export` trả toàn bộ mật khẩu/cookie/token dạng plaintext | `handler_config_read.go:61-73` |
| H-5 | High | SSRF sau đăng nhập + rò rỉ API key/token qua `Host`/`base_url` | `handler_accounts_testing.go:287-310`, `extprovider/discover.go:33-86` |
| H-6 | High | `X-Ds2-Internal-Token` mặc định `admin` trên Vercel → lộ `deepseek_token` của pool | `vercel_stream.go:343-351`, `http_internal.js:158-160` |
| M-1 | Medium | CORS echo mọi `Origin` (kể cả `/admin/*`), chấp nhận `null`, bật Private Network | `router.go:297-339` |
| M-2 | Medium | Không có security header nào (CSP, XFO, nosniff, HSTS, Referrer-Policy) | `router.go:91-98`, `webui/handler.go:346-431` |
| M-3 | Medium | API key nằm trong URL path `/admin/keys/{key}` → vào access log | `configmgmt/routes.go:15-17` |
| M-4 | Medium | JWT + API key lưu `localStorage`; draft không xóa khi logout | `Login.jsx:12,30-32`, `useAdminConfig.js:17,31-41` |
| M-5 | Medium | Mật khẩu admin hash bằng SHA-256 không salt | `admin.go:196-203` |
| M-6 | Medium | Bind `0.0.0.0`, không TLS, thiếu Read/Write/Idle timeout | `cmd/ds2api/main.go:37-41` |
| M-7 | Medium | Import `mode=replace` có thể xóa `admin.password_hash` → khóa toàn bộ admin | `handler_config_import.go:48-55` |
| M-8 | Medium | Vercel sync nhận `config_override` tùy ý và lưu `vercel_token` từ client | `handler_vercel.go:280-294` |
| M-9 | Medium | Container chạy root, FS ghi được, không `cap_drop`/`read_only` | `docker-compose.yml:6` |
| L-1 | Low | `middleware.RealIP` tin `X-Forwarded-For` vô điều kiện | `router.go:93` |
| L-2 | Low | `WriteUnhandledError` trả `err.Error()` cho client | `router.go:427-431` |
| L-3 | Low | `maskSecretPreview` lộ 4 ký tự; secret rất ngắn lộ gần hết | `shared/helpers.go:342-351` |
| L-4 | Low | Font Google tải từ CDN bên thứ ba, không SRI | `webui/index.html:32-34` |
| L-5 | Low | `href` lấy từ API không allowlist scheme | `DashboardShell.jsx:301`, `CodexLoginModal.jsx:203` |
| L-6 | Low | Tự `npm ci` + build lúc khởi động (supply chain) | `webui/build.go:63-102` |
| L-7 | Low | Nhánh rewrite config cũ dùng `0644` | `config/store.go:134-137` |
| L-8 | Low | Codex OAuth: `port` do client chọn, không giới hạn session | `codex/handler_login.go:31-50` |
| L-9 | Low | UI fail-open khi `/admin/verify` lỗi mạng | `useAdminAuth.js:40-53` |
| I-1 | Info | React 18/Tailwind 3 lệch major; binary `ds2api` không bị track | `package-lock.json`, `.gitignore` |

## 3. Chi tiết phát hiện

### C-1 — Credential thật nằm trong lịch sử git (Critical)

**Bằng chứng:** `git show 2fe86da:config.json` trả về cấu hình thật (số điện thoại dạng `182****918`, mật khẩu tài khoản DeepSeek và 2 API key dạng `tetr...`). File này chỉ bị xóa ở commit `af9be25`, **chưa purge khỏi history**; commit vẫn nằm trên `main`, `dev`, `backup-before-v3.6.0`, `Ver1530` và đã đẩy lên `origin` (`github.com/minhquangrio/ds2api`) và `upstream`.

**Tác động:** bất kỳ ai có quyền đọc repo (hoặc bản fork/clone cũ) đều lấy được mật khẩu tài khoản + API key đang/đã dùng. Mật khẩu `tetr...` còn được dùng làm API key → khả năng tái sử dụng mật khẩu ở nơi khác rất cao.

**Khắc phục (làm ngay, theo thứ tự):**
1. Đổi mật khẩu tài khoản DeepSeek liên quan và **thu hồi/toàn bộ API key** `tetr...` (kể cả key không còn dùng).
2. Kiểm tra log truy cập DeepSeek của tài khoản đó trong khoảng từ commit đến nay.
3. Purge history: `git filter-repo --path config.json --invert-paths` (hoặc BFG), force-push **tất cả** nhánh/tag, thông báo cho maintainer upstream/fork, và coi như bí mật đã lộ vĩnh viễn (revoke là biện pháp chính, purge chỉ là dọn dẹp).
4. Thêm CI secret-scanning (gitleaks/trufflehog) để chặn tái phạm.

### C-2 — Khóa admin mặc định/đoán được (Critical)

**Bằng chứng:**
- `docker-compose.yml:18` → `DS2API_ADMIN_KEY=${DS2API_ADMIN_KEY:-ds2api}` (mặc định `ds2api`).
- `start.mjs:36` → `process.env.DS2API_ADMIN_KEY || 'admin'`, và `start.mjs:385` **in khóa ra console**.
- `.env.example:9` → `change-me`.
- `internal/httpapi/openai/chat/vercel_stream.go:343-351` và `internal/js/chat-stream/http_internal.js:158-160` → secret nội bộ mặc định là literal `"admin"`.

**Tác động:** `POST /admin/login {"admin_key":"ds2api"}` (hoặc `admin`) trả JWT admin → toàn quyền đọc/ghi cấu hình, xem mật khẩu/cookie/tài khoản, đổi mật khẩu admin, export credential. Không cần bất kỳ kỹ thuật nào khác.

**Khắc phục:** bỏ mọi giá trị mặc định; nếu thiếu `DS2API_ADMIN_KEY` (và không có `admin.password_hash`) thì **từ chối khởi động** thay vì chạy với khóa đoán được. Thêm kiểm tra chặn danh sách đen `admin`, `ds2api`, `change-me`, `password`, độ dài < 16. Không in khóa ra console.

### H-1 — Brute-force `/admin/login` + JWT secret dùng chung khóa admin (High)

**Bằng chứng:** `internal/httpapi/admin/auth/routes.go:14` đăng ký `POST /login` công khai; `handler_auth.go:48-66` chỉ so sánh khóa, không đếm lần sai, không delay, không lockout (toàn bộ chuỗi middleware `router.go:91-98` không có rate limit). `internal/auth/admin.go:47-57`: `jwtSecret()` = `DS2API_JWT_SECRET` → `password_hash` → `DS2API_ADMIN_KEY`. Token do `CreateJWTWithStore` ký HS256 bằng secret đó (`admin.go:93-101, 219-223`).

**Tác động:**
- Online: thử khóa không giới hạn (kể cả từ nhiều IP, và CORS cho phép đọc kết quả từ trình duyệt nạn nhân — xem M-1).
- Offline: nếu khóa admin yếu, kẻ tấn công lấy được 1 JWT hợp lệ bất kỳ (hoặc tự tạo header/payload) rồi brute-force HMAC offline → ký token admin giả **không cần chạm vào server**.
- `expire_hours` do client gửi không bị chặn (`handler_auth.go:52,57`): có khóa là tạo được token sống hàng trăm năm.

**Khắc phục:** rate limit theo IP + theo khóa (token bucket, ví dụ 5 lần/phút, trễ tăng dần, lockout 15 phút); **bắt buộc** `DS2API_JWT_SECRET` riêng, ngẫu nhiên ≥ 32 byte, không suy ra từ mật khẩu; clamp `expire_hours` theo cấu hình.

### H-2 — DoS trước xác thực (High)

**Bằng chứng:** `internal/httpapi/requestbody/json_utf8.go:26` đặt `maxJSONUTF8ValidationSize = 100 << 20`; middleware này chạy **toàn cục** (`router.go:97`) và với mọi path `/admin/` (dòng 96-97) sẽ `io.ReadAll` toàn bộ body (dòng 107) **trước khi** `RequireAdmin` chạy. `router.go:98` gọi `timeout(0)` → `timeout()` trả về no-op (`router.go:151-156`), nên không có deadline phía server. Các handler admin dùng `json.NewDecoder(r.Body)` trần, không `MaxBytesReader` (`handler_auth.go:50`, `handler_config_import.go:13`, `handler_settings_write.go:15`, …).

**Tác động:** vài request `POST /admin/login` với body 100 MB (không cần đúng khóa) là đủ đẩy heap lên hàng GB → OOM/ngắt dịch vụ. Đây là kịch bản tấn công rẻ nhất vào một gateway công khai.

**Khắc phục:** `http.MaxBytesReader` 64 KB cho toàn bộ `/admin/*` (và 4–8 KB cho body login) **trước** middleware đọc body; giảm ngưỡng validate UTF-8 xuống mức thực tế của từng route; bật `middleware.Timeout` cho route không stream.

### H-3 — Thiếu re-auth cho thao tác đặc quyền (High)

**Bằng chứng:**
- `handler_settings_write.go:116-140`: `POST /admin/settings/password` chỉ cần `new_password`; không yêu cầu mật khẩu hiện tại.
- `handler_config_import.go:101-109`: `POST /admin/config/import?mode=merge` ghi thẳng `admin.password_hash` và `admin.jwt_valid_after_unix` từ body.
- `admin.go:133-146`: `jwt_valid_after_unix` chỉ chặn token có `iat <= giá trị`; đặt về `1` sẽ **tái kích hoạt** các token đã bị thu hồi.

**Tác động:** một JWT bị lộ (XSS, máy trạm nhiễm, log) → đổi mật khẩu admin sang giá trị tự chọn → chiếm quyền vĩnh viễn, đồng thời vô hiệu hóa cơ chế "force relogin"/thu hồi phiên. Nếu `DS2API_JWT_SECRET` đã đặt cố định, việc reset `jwt_valid_after_unix` còn làm sống lại token cũ.

**Khắc phục:** bắt buộc nhập lại mật khẩu/khóa hiện tại (hoặc re-auth ngắn hạn) cho đổi mật khẩu, export, import; cấm `admin.password_hash`, `admin.jwt_valid_after_unix`, `vercel.token` trong payload import/sync; không cho `jwt_valid_after_unix` lùi về sau.

### H-4 — `/admin/config/export` trả toàn bộ bí mật (High)

**Bằng chứng:** `handler_config_read.go:61-73` trả `"config": snap` (snapshot đầy đủ) + `json` + `base64`. `ExportJSONAndBase64` (`config/store.go:328-337`) chỉ xóa `Account.Token`, còn lại vẫn có `accounts[].password`, `cookies`, `codex_refresh_token`, `codex_id_token`, `proxies[].password`, `rotate.key`, `vercel.token`, mọi API key và `admin.password_hash`. Đây là **GET** và không có `Cache-Control: no-store` (không middleware nào set header cache cho API).

**Tác động:** một token admin (hoặc URL export bị cache/log) → toàn bộ credential của mọi upstream (DeepSeek, Codex/OpenAI, GitHub image bed, Vercel) + hash admin để crack offline (hash này còn là khóa HMAC JWT).

**Khắc phục:** yêu cầu re-auth; mặc định trả bản đã che bí mật, chỉ trả plaintext khi có tham số rõ ràng + audit log; luôn set `Cache-Control: no-store` cho `/admin/*`; cân nhắc mã hóa phần bí mật trong file export.

### H-5 — SSRF sau đăng nhập + rò rỉ khóa (High)

Ba đường độc lập, đều yêu cầu đã đăng nhập admin (vì vậy là High, không Critical):

1. **`POST /admin/test`** (`handler_accounts_testing.go:287-310`): URL được dựng từ `r.Host` (`fmt.Sprintf("%s://%s/v1/chat/completions", scheme, host)`), gắn `Authorization: Bearer <API key đầu tiên>` rồi trả nguyên body lỗi. Gửi `Host: 169.254.169.254` hoặc host nội bộ → server gửi khóa API thật tới đó và phản hồi lại nội dung.
2. **External provider** (`extprovider/discover.go:33-86`): `NormalizeBaseURL` chỉ ép scheme `http(s)`, không chặn loopback/link-local/RFC1918; lỗi trả `upstream returned status %d: %s` kèm tới 2 MiB body. `updateProvider` giữ token cũ → `PUT base_url=http://attacker/` + sync là **gửi token đã lưu tới host của kẻ tấn công**.
3. **Rotating proxy** (`config/validation.go:98-103`, `proxyrotate/fetch.go:33-60`): `endpoint` nhận URL bất kỳ, trả 180 byte body trong thông báo lỗi.

**Tác động:** quét mạng nội bộ/metadata cloud từ server, lấy nội dung dịch vụ nội bộ, và làm lộ khóa API/upstream token.

**Khắc phục:** resolve host rồi chặn loopback/link-local/private/metadata; allowlist scheme + host; không bao giờ trả body upstream cho client (`detail` chỉ là thông báo chung); không dùng `r.Host` làm đích gọi ra — dùng base URL từ cấu hình; bắt nhập lại token khi đổi host.

### H-6 — Secret nội bộ mặc định `admin` trên Vercel (High)

**Bằng chứng:** `vercel_stream.go:343-351` trả `"admin"` khi thiếu `DS2API_VERCEL_INTERNAL_SECRET` **và** `DS2API_ADMIN_KEY`; `http_internal.js:158-160` dùng cùng fallback. Các endpoint `?__stream_prepare=1`/`__stream_pow`/`__stream_switch`/`__stream_release` chỉ kiểm tra header này (`vercel_stream.go:29-34, 151-156`).

**Tác động:** trên deployment Vercel chưa đặt 2 biến trên, người có 1 API key hợp lệ của gateway có thể gọi `__stream_prepare` với `x-ds2-internal-token: admin` và nhận về `deepseek_token` của tài khoản pool (cùng `payload`, `base_headers`) → vượt khỏi giới hạn gateway, dùng trực tiếp tài khoản DeepSeek. `__stream_switch` còn cho phép disable/ban tài khoản.

**Khắc phục:** xóa fallback; nếu secret trống thì trả 500/503 (fail-closed) và log cảnh báo; yêu cầu secret ≥ 32 byte ngẫu nhiên; tách khỏi `DS2API_ADMIN_KEY`.

### M-1 — CORS quá mở (Medium)

`router.go:308-324` phản chiếu nguyên `Origin` cho **mọi** route (kể cả `/admin/*`), trả `*` khi không có Origin, chấp nhận `Origin: null`, và bật `Access-Control-Allow-Private-Network` khi được yêu cầu. Không có `Access-Control-Allow-Credentials` → không thể tự gắn cookie, và vì auth dùng Bearer trong `localStorage` nên **không phải lỗ hổng CSRF trực tiếp**. Tác động thực tế: (a) `/admin/login` trở thành oracle đọc được từ mọi website → brute-force phân tán qua trình duyệt nạn nhân; (b) token bị lộ có thể replay từ bất kỳ origin nào; (c) `null` origin làm vô hiệu mọi kiểm tra "null origin" sau này. Việc echo `Access-Control-Request-Headers` không nguy hiểm hơn CORS mở, nhưng denylist hiện tại chỉ có `x-ds2-internal-token` — phải bảo trì khi thêm header nội bộ.

**Sửa:** allowlist origin cố định (hoặc chỉ bật CORS cho `/v1/*`, tắt cho `/admin/*`), từ chối `null`, bỏ Private Network grant.

### M-2 — Không có security header (Medium)

Không có `Content-Security-Policy`, `X-Frame-Options`, `X-Content-Type-Options`, `Referrer-Policy`, `Strict-Transport-Security` ở bất kỳ đâu (router không set; `webui/handler.go` chỉ set `Content-Type`/`Cache-Control`; `vercel.json` chỉ có `Cache-Control`). `/admin` do đó **framable** → clickjacking vào một UI đang giữ token (mở panel trong iframe, dụ admin bấm "xóa tài khoản"/"export"), và không có CSP để giảm thiệt hại nếu có XSS. Lưu ý `welcomeHTML` có `<script>` inline nên CSP cần nonce hoặc `'unsafe-inline'` cho trang landing.

**Sửa:** middleware set header (`X-Frame-Options: DENY`, `frame-ancestors 'none'`, `nosniff`, `Referrer-Policy: no-referrer`, `Permissions-Policy`), CSP nonce-based cho `/admin`, HSTS khi chạy sau TLS.

### M-3 — API key trong URL path (Medium)

`configmgmt/routes.go:15-17`: `PUT/DELETE /admin/keys/{key}` — chính API key là path param. `internal/server/router.go:183-193` chỉ redact query `key`/`api_key`, còn chi logger của chi ghi `r.RequestURI` (đã kiểm tra `chi@v5.2.5/middleware/logger.go:118`) → **API key nằm trong access log**, log reverse proxy/APM, và lịch sử trình duyệt. **Sửa:** định danh key bằng id mờ (hash) hoặc gửi key trong body/header; thêm redaction path segment nếu chưa đổi được API.

### M-4 — Lưu token trong web storage (Medium)

`Login.jsx:12` mặc định `remember = true` → JWT vào `localStorage` (sống qua restart). `useAdminConfig.js:17` ghi **toàn bộ** response `/admin/config` (gồm `api_keys` plaintext) vào `localStorage['ds2api_env_config_draft_v1']`, còn `useAdminAuth.js:18-24` khi logout **không xóa** draft này → sau khi "đăng xuất", máy vẫn giữ API key còn hiệu lực. **Sửa:** mặc định `remember=false`, chuyển sang cookie `HttpOnly; Secure; SameSite=Strict` (hoặc rút ngắn TTL + rotation), xóa toàn bộ `localStorage` liên quan khi logout và khi nhận 401.

### M-5 — Hash mật khẩu admin không salt (Medium)

`admin.go:196-203`: `sha256(raw)` → `sha256:<hex>`. Không salt, không KDF → nếu `config.json` hoặc bản export bị lộ, crack rất nhanh (GPU hàng tỷ thử/giây). Thêm nữa hash này là khóa HMAC JWT (H-1). **Sửa:** Argon2id/bcrypt với cost phù hợp; giữ tương thích verify với hash cũ và tự nâng cấp khi đăng nhập.

### M-6 — Transport và timeout (Medium)

`cmd/ds2api/main.go:37-41`: bind `0.0.0.0`, `ListenAndServe` (không TLS), chỉ có `ReadHeaderTimeout`; thiếu `ReadTimeout/WriteTimeout/IdleTimeout`. `main.go:42-56` còn in URL LAN. Admin key/JWT đi plaintext trong LAN. **Sửa:** hỗ trợ TLS trực tiếp hoặc tài liệu hóa bắt buộc đặt sau reverse proxy + HSTS; thêm timeout; mặc định bind `127.0.0.1` trừ khi đặt `DS2API_BIND`.

### M-7 — Import `replace` gây lockout (Medium)

`handler_config_import.go:48-55`: `next = incoming.Clone()` nên payload thiếu `admin` sẽ xóa `password_hash`; `validateSettingsConfig` không bắt buộc có hash. Kèm việc xóa `keys` → mất toàn bộ API key. **Sửa:** luôn giữ block `Admin` hiện tại trừ khi có yêu cầu đổi credential đã re-auth; từ chối import nếu kết quả không còn cách đăng nhập admin.

### M-8 — Vercel sync thiếu kiểm soát (Medium)

`handler_vercel.go:280-294`: `config_override` được unmarshal thẳng vào `config.Config` (gồm `admin.password_hash`, `api_keys`, accounts) rồi đẩy lên project; `save_credentials` mặc định true → ghi `vercel_token` do client gửi vào config; `project_id` nối trực tiếp vào path API không escape. **Sửa:** chỉ sync snapshot đã validate của server, cấm block `admin` trong override, mặc định không lưu token, `url.PathEscape` id.

### M-9 — Container chạy root (Medium)

`docker-compose.yml:6` `user: "0:0"` vô hiệu hóa `USER ds2api` trong Dockerfile; không `read_only`, `cap_drop`, `no-new-privileges`; bind-mount `config.json` + `data`. **Sửa:** bỏ `user: "0:0"`, thêm `read_only: true`, `tmpfs: /tmp`, `cap_drop: [ALL]`, `security_opt: [no-new-privileges:true]`.

### Low / Info (tóm tắt)

- **L-1** `RealIP` tin `X-Forwarded-For` (`router.go:93`) → log IP giả; sẽ phá rate limit ở H-1 nếu triển khai sau. Chỉ bật khi có proxy tin cậy.
- **L-2** `WriteUnhandledError` trả `err.Error()` (`router.go:427-431`) → lộ đường dẫn/chi tiết nội bộ.
- **L-3** `maskSecretPreview` (`shared/helpers.go:342-351`) lộ 2 ký tự đầu + 2 cuối; secret 5 ký tự lộ 4.
- **L-4** Google Fonts từ CDN (`webui/index.html:32-34`, `static/admin/index.html:32-34`) → lộ IP admin, là đường chèn CSS từ bên ngoài, phá CSP chặt. Nên self-host Inter.
- **L-5** `href={release_url}`/`authorize_url` không kiểm tra scheme (`DashboardShell.jsx:301`, `CodexLoginModal.jsx:203`); React 18.3 chỉ cảnh báo với `javascript:` → allowlist `https:`.
- **L-6** `webui/build.go` chạy `npm ci` + build lúc khởi động nếu thiếu `static/admin` → thực thi postinstall script với quyền server; nên build trong CI, runtime chỉ đọc.
- **L-7** `config/store.go:134-137` ghi lại `config.json` với `0644` ở nhánh legacy (`"test_status"`); các lần ghi khác đã đúng `0600` + atomic (`store_env_writeback.go:39-88`).
- **L-8** Codex OAuth bind `127.0.0.1:<port>` do client chọn, không giới hạn session (TTL 15 phút) → cạn fd/goroutine, squat port.
- **L-9** `useAdminAuth.js:40-53` chấp nhận token khi `fetch('/admin/verify')` ném lỗi (fail-open ở UI).
- **I-1** `ds2api` binary 34 MB tồn tại trong worktree nhưng **không** bị track (`.gitignore:39-40`) — sạch. Dependency Go hiện đại, không thấy CVE đã biết trong phạm vi kiểm tra; nhánh fork `sardanioss/*` (quic-go/utls) không map được advisory upstream → coi là chưa xác minh.

## 4. Những điểm đã kiểm tra và đạt yêu cầu

- **Admin fail-closed:** không có `DS2API_ADMIN_KEY` và không có `password_hash` → mọi request admin 401; chỉ `/admin/login` và `/admin/verify` là public (`admin/handler.go:60-78`).
- **So sánh bí mật an toàn:** `subtle.ConstantTimeCompare` cho khóa và hash (`admin.go:186, 214-216`); JWT verify dùng `hmac.Equal`, kiểm tra `exp` và `iat > jwt_valid_after` (`admin.go:108-147`).
- **Toàn bộ route admin nằm trong nhóm `RequireAdmin`**, không có endpoint admin "quên" middleware.
- **CSRF:** không dùng cookie phiên ở bất kỳ đâu → request cross-site không tự mang credential; cộng với CORS không `Allow-Credentials`.
- **Path traversal:** phục vụ `/admin/*` có `isPathInsideRoot` + `filepath.Clean`, chặn cả `..\` trên Windows (`webui/handler.go:400-439`); rawsample/imagebed sanitize id/tên file.
- **XSS:** không có `dangerouslySetInnerHTML`, `innerHTML`, `eval`, `new Function`, `document.write` trong `webui/src`; chat history/log/error render bằng text node. Không có `postMessage`/`window.name`/beacon.
- **Build output:** không có `.map`/`sourceMappingURL` trong `static/admin`, không có secret hardcode trong bundle (chỉ placeholder `ghp_xxxxxxxxxxxx`).
- **Ghi file cấu hình:** atomic tmp + `chmod 0600` + rename, thư mục `0700` (`store_env_writeback.go`), có test hồi quy.
- **Header xác thực không bị log:** logger không log header/body, có redaction query `key`/`api_key`, bỏ qua GET chat-history.
- **Giới hạn body ở `/v1/*`:** mọi endpoint OpenAI/Claude/Gemini/embeddings/images/videos/files đều dùng `MaxBytesReader`.
- **Không có `InsecureSkipVerify` mặc định**; upstream TLS ≥ 1.2.
- **Không có credential thật trong các file đang được track** (chỉ trong history — xem C-1).

## 5. Kế hoạch khắc phục theo ưu tiên

**P0 — trong 24–48 giờ**

1. Thu hồi/đổi mật khẩu tài khoản DeepSeek bị lộ và toàn bộ API key `tetr...`; purge history + force-push (C-1).
2. Đặt `DS2API_ADMIN_KEY` ngẫu nhiên ≥ 32 byte (ưu tiên `admin.password_hash` Argon2id), `DS2API_JWT_SECRET` **riêng** ≥ 32 byte; bỏ mặc định `admin`/`ds2api`/`change-me` trong compose/start.mjs; fail-closed khi thiếu (C-2, H-1, H-6).
3. Đặt `DS2API_VERCEL_INTERNAL_SECRET` riêng nếu chạy Vercel (H-6).
4. Nếu instance đang public: tạm chặn `/admin/*` theo IP allowlist/reverse proxy cho tới khi vá xong P1.

**P1 — trong 1 tuần**

5. Rate limit + lockout cho `/admin/login`; clamp `expire_hours` (H-1).
6. `MaxBytesReader` cho `/admin/*` trước khi đọc body; bật timeout cho route không stream (H-2).
7. Re-auth bắt buộc cho đổi mật khẩu admin, export, import; cấm `admin.*`/`vercel.token` trong import & Vercel override (H-3, M-7, M-8).
8. `Cache-Control: no-store` + che bí mật mặc định cho `/admin/config/export` (H-4).
9. Chặn private/loopback/link-local cho extprovider, rotate proxy, `/admin/test`; bỏ echo body upstream; không dùng `r.Host` (H-5).
10. Middleware security header + CSP; giới hạn CORS cho `/admin/*` (M-1, M-2).
11. TLS/reverse proxy + HSTS; thêm Read/Write/Idle timeout (M-6).

**P2 — trong 1 tháng**

12. Bỏ API key khỏi URL path; redaction path trong log (M-3).
13. Chuyển JWT sang cookie HttpOnly/SameSite hoặc rút ngắn TTL; dọn `localStorage` khi logout (M-4).
14. Argon2id cho mật khẩu admin (M-5).
15. Hardening container: non-root, read-only FS, cap_drop, digest-pinned image (M-9).
16. Các mục Low: self-host font, allowlist scheme cho `href`, secret scanning CI, build webui trong CI, `0644` → `0600`.

## 6. Ghi chú kiểm chứng

Mọi phát hiện mức Critical/High đều đã được đối chiếu trực tiếp với mã nguồn tại commit `c1328a8`, gồm cả việc chạy thử các lệnh chỉ-đọc:

- `git show 2fe86da:config.json` — xác nhận C-1.
- Đọc `internal/auth/admin.go`, `internal/httpapi/admin/**`, `internal/server/router.go`, `internal/httpapi/requestbody/json_utf8.go`, `internal/webui/handler.go`, `webui/src/**`, `docker-compose.yml`, `start.mjs`, `internal/js/chat-stream/http_internal.js`.
- `grep` toàn repo cho `dangerouslySetInnerHTML|innerHTML|eval(|new Function|Set-Cookie|Content-Security-Policy|X-Frame-Options|Access-Control-Allow-Credentials`.

Không thay đổi file mã nguồn nào trong quá trình đánh giá.

## 7. Trạng thái vá (áp dụng 2026-11-25)

Các fix dưới đây đã được implement trong thay đổi kèm theo báo cáo này; 4 quality gate của repo (`lint.sh`, line-gate, `run-unit-all.sh` Go+Node+Python, `npm run build --prefix webui`) đều pass.

| Phát hiện | Fix đã áp dụng |
|-----------|----------------|
| C-2 | `docker-compose.yml` yêu cầu bắt buộc `DS2API_ADMIN_KEY` (`:?`), thêm `cap_drop: [ALL]` + `no-new-privileges`; `start.mjs` sinh khóa ngẫu nhiên 32 byte thay vì `'admin'` và không còn in khóa cố định; `auth.WarnInsecureAdminConfig` cảnh báo khóa placeholder/yếu lúc khởi động |
| H-1 | Rate-limit theo IP cho `POST /admin/login` (8 lần/phút, `Retry-After: 60`, key = peer IP, bỏ qua XFF) + clamp `expire_hours ≤ 720`; docs khuyến nghị `DS2API_JWT_SECRET` riêng |
| H-2 | `MaxBytesReader` trước xác thực: 8 KiB cho `/admin/login|verify`, 16 MiB cho `/admin/*` khác; `ReadTimeout` 60s + `IdleTimeout` 120s + `MaxHeaderBytes` trong `main.go` |
| H-3 | `POST /admin/settings/password` bắt buộc `current_password` đúng (test 400/401); webui thêm ô xác nhận; config import (merge/replace) **không** còn ghi được `admin.password_hash` / `jwt_valid_after_unix` |
| H-5 | Package mới `internal/netsafe`: chặn loopback/RFC1918/link-local/CGNAT/multicast + tên `.local/.internal/.localhost` cho extprovider `base_url` (validate + re-check khi sync/inspect), proxy ad-hoc test; `/admin/test` chỉ gọi được chính máy (loopback/localhost) nhờ `CheckSelfTestHost`; opt-out `DS2API_ALLOW_PRIVATE_UPSTREAM=1` |
| H-6 | Bỏ literal `"admin"` trong `vercelInternalSecret()` (Go) và `internalSecret()` (Node): thiếu cả 2 env → internal endpoints fail-closed 401 + warn lúc boot |
| M-1 | CORS: không bao giờ echo `Origin: null`; cho phép pin allow-list qua `DS2API_CORS_ALLOWED_ORIGINS` |
| M-2 | Middleware `securityHeaders`: `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy: no-referrer`, `Permissions-Policy`, CSP `frame-ancestors 'none'`, HSTS khi https/proxy https |
| M-3 | Logger redact `REDACTED` cho path segment `/admin/keys/{key}` (kèm sửa `RequestURI` bản clone) |
| M-4 | `Login.jsx` mặc định `remember=false` (sessionStorage); logout xóa cả draft `ds2api_env_config_draft_v1`; auth verify fail-closed khi lỗi mạng; `safeHref()` chống `javascript:` cho `release_url`/`authorize_url` |
| M-7 | Import `mode=replace` giữ nguyên block `Admin` hiện tại (chống lockout) |
| L-3 | `previewBody` cắt lỗi upstream của extprovider còn 300 byte; `proxyrotate` không còn phản chiếu body lỗi |
| L-7 | Nhánh rewrite `test_status` dùng `writeConfigBytes` (atomic, 0600; fallback in-place cho Windows) |
| I (info) | `WriteUnhandledError` log chi tiết, trả message chung; docs (`DEPLOY*.md`, `API*.md`, `.env.example`) đã đồng bộ biến mới: `DS2API_JWT_SECRET`, `DS2API_CORS_ALLOWED_ORIGINS`, `DS2API_ALLOW_PRIVATE_UPSTREAM` |

**Chưa vá trong thay đổi này (còn mở):**

- **C-1 nằm ngoài code**: vẫn phải tự tay đổi mật khẩu DeepSeek + thu hồi API key `tetr…` và purge history git.
- H-4 (che bí mật mặc định trong `/admin/config/export` + re-auth) — cần thiết kế lại luồng export, đề xuất làm riêng.
- M-5 (Argon2id thay SHA-256 hash), M-6 (TLS trực tiếp), M-8 (siết Vercel `config_override`), M-9 (bỏ `user: "0:0"` — đang giữ vì bind-mount owner), L-4 (self-host font), L-6 (build webui trong CI thay vì auto-build), L-8 (cap session Codex OAuth), P2 còn lại.
