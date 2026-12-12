package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"ds2api/internal/account"
	"ds2api/internal/auth"
	"ds2api/internal/chathistory"
	"ds2api/internal/config"
	dsclient "ds2api/internal/deepseek/client"
	"ds2api/internal/httpapi/admin"
	"ds2api/internal/httpapi/claude"
	"ds2api/internal/httpapi/gemini"
	"ds2api/internal/httpapi/ollama"
	"ds2api/internal/httpapi/openai/chat"
	"ds2api/internal/httpapi/openai/embeddings"
	"ds2api/internal/httpapi/openai/files"
	"ds2api/internal/httpapi/openai/images"
	"ds2api/internal/httpapi/openai/responses"
	"ds2api/internal/httpapi/openai/shared"
	"ds2api/internal/httpapi/openai/videos"
	"ds2api/internal/httpapi/requestbody"
	"ds2api/internal/usageledger"
	"ds2api/internal/webui"
)

type App struct {
	Store    *config.Store
	Pool     *account.Pool
	Resolver *auth.Resolver
	DS       *dsclient.Client
	Router   http.Handler
	Ledger   *usageledger.Store
}

func NewApp() (*App, error) {
	store, err := config.LoadStoreWithError()
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	if config.IsVercel() &&
		strings.TrimSpace(os.Getenv("DS2API_VERCEL_INTERNAL_SECRET")) == "" &&
		strings.TrimSpace(os.Getenv("DS2API_ADMIN_KEY")) == "" {
		config.Logger.Warn("[vercel] DS2API_VERCEL_INTERNAL_SECRET is not set; the internal stream endpoints (__stream_*) will reject every request until it is configured")
	}
	pool := account.NewPool(store)
	var dsClient *dsclient.Client
	resolver := auth.NewResolver(store, pool, func(ctx context.Context, acc config.Account) (string, error) {
		return dsClient.Login(ctx, acc)
	})
	dsClient = dsclient.NewClient(store, resolver)
	if err := dsClient.PreloadPow(context.Background()); err != nil {
		config.Logger.Warn("[PoW] init failed", "error", err)
	} else {
		config.Logger.Info("[PoW] pure Go solver ready")
	}
	chatHistoryStore := chathistory.New(config.ChatHistoryPath())
	if err := chatHistoryStore.Err(); err != nil {
		config.Logger.Warn("[chat_history] unavailable", "path", chatHistoryStore.Path(), "error", err)
	}

	usageLedger := usageledger.New(config.UsageLedgerPath())
	if err := usageLedger.Err(); err != nil {
		config.Logger.Warn("[usage_ledger] unavailable", "path", usageLedger.Path(), "error", err)
	} else if err := usageLedger.BackfillFromHistory(chatHistoryStore); err != nil {
		config.Logger.Warn("[usage_ledger] backfill failed", "error", err)
	}

	contentStore := files.NewMemoryContentStore(100<<20, 30*time.Minute)

	modelsHandler := &shared.ModelsHandler{Store: store}
	chatHandler := &chat.Handler{Store: store, Auth: resolver, DS: dsClient, ChatHistory: chatHistoryStore, UsageLedger: usageLedger, ContentStore: contentStore}
	responsesHandler := &responses.Handler{Store: store, Auth: resolver, DS: dsClient, ChatHistory: chatHistoryStore, UsageLedger: usageLedger, ContentStore: contentStore}
	filesHandler := &files.Handler{Store: store, Auth: resolver, DS: dsClient, ChatHistory: chatHistoryStore, ContentStore: contentStore}
	embeddingsHandler := &embeddings.Handler{Store: store, Auth: resolver, DS: dsClient, ChatHistory: chatHistoryStore, UsageLedger: usageLedger}
	imagesHandler := &images.Handler{Store: store, Auth: resolver, ChatHistory: chatHistoryStore, UsageLedger: usageLedger, Ownership: images.NewMediaOwnership(0)}
	videosHandler := &videos.Handler{Store: store, Auth: resolver, ChatHistory: chatHistoryStore, UsageLedger: usageLedger}
	claudeHandler := &claude.Handler{Store: store, Auth: resolver, DS: dsClient, OpenAI: chatHandler, ChatHistory: chatHistoryStore, UsageLedger: usageLedger}
	geminiHandler := &gemini.Handler{Store: store, Auth: resolver, DS: dsClient, OpenAI: chatHandler, ChatHistory: chatHistoryStore, UsageLedger: usageLedger}
	ollamaHandler := &ollama.Handler{Store: store}
	webuiHandler := webui.NewHandler()
	adminHandler := &admin.Handler{Store: store, Pool: pool, DS: dsClient, OpenAI: chatHandler, ChatHistory: chatHistoryStore, UsageLedger: usageLedger, WebUIFallback: webuiHandler.HandleAdminFallback}

	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	r.Use(filteredLogger())
	r.Use(middleware.Recoverer)
	r.Use(securityHeaders)
	r.Use(adminNoStore)
	r.Use(cors)
	r.Use(requestbody.ValidateJSONUTF8)
	r.Use(timeout(0))

	healthzHandler := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}
	readyzHandler := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ready"}`))
	}
	r.Get("/healthz", healthzHandler)
	r.Head("/healthz", healthzHandler)
	r.Get("/readyz", readyzHandler)
	r.Head("/readyz", readyzHandler)
	r.Get("/v1/models", modelsHandler.ListModels)
	r.Get("/v1/models/{model_id}", modelsHandler.GetModel)
	r.Post("/v1/chat/completions", chatHandler.ChatCompletions)
	r.Post("/v1/responses", responsesHandler.Responses)
	r.Get("/v1/responses/{response_id}", responsesHandler.GetResponseByID)
	r.Post("/codex/v1/responses", responsesHandler.CodexResponsesPassthrough)
	r.Post("/v1/files", filesHandler.UploadFile)
	r.Get("/v1/files/{file_id}", filesHandler.RetrieveFile)
	r.Post("/v1/embeddings", embeddingsHandler.Embeddings)
	// Root OpenAI aliases support clients configured with the bare DS2API service URL.
	r.Get("/models", modelsHandler.ListModels)
	r.Get("/models/{model_id}", modelsHandler.GetModel)
	r.Post("/chat/completions", chatHandler.ChatCompletions)
	r.Post("/responses", responsesHandler.Responses)
	r.Get("/responses/{response_id}", responsesHandler.GetResponseByID)
	r.Post("/files", filesHandler.UploadFile)
	r.Get("/files/{file_id}", filesHandler.RetrieveFile)
	r.Post("/embeddings", embeddingsHandler.Embeddings)
	claude.RegisterRoutes(r, claudeHandler)
	gemini.RegisterRoutes(r, geminiHandler)
	ollama.RegisterRoutes(r, ollamaHandler)
	images.RegisterRoutes(r, imagesHandler)
	videos.RegisterRoutes(r, videosHandler)
	r.Route("/admin", func(ar chi.Router) {
		admin.RegisterRoutes(ar, adminHandler)
	})
	webui.RegisterRoutes(r, webuiHandler)
	r.NotFound(func(w http.ResponseWriter, req *http.Request) {
		if strings.HasPrefix(req.URL.Path, "/admin/") && webuiHandler.HandleAdminFallback(w, req) {
			return
		}
		http.NotFound(w, req)
	})

	return &App{Store: store, Pool: pool, Resolver: resolver, DS: dsClient, Router: r, Ledger: usageLedger}, nil
}

func timeout(d time.Duration) func(http.Handler) http.Handler {
	if d <= 0 {
		return func(next http.Handler) http.Handler { return next }
	}
	return middleware.Timeout(d)
}

func filteredLogger() func(http.Handler) http.Handler {
	color := !isWindowsRuntime()
	base := &middleware.DefaultLogFormatter{
		Logger:  log.New(os.Stdout, "", log.LstdFlags),
		NoColor: !color,
	}
	return middleware.RequestLogger(&filteredLogFormatter{base: base})
}

func isWindowsRuntime() bool {
	return runtime.GOOS == "windows"
}

type filteredLogFormatter struct {
	base *middleware.DefaultLogFormatter
}

func (f *filteredLogFormatter) NewLogEntry(r *http.Request) middleware.LogEntry {
	if r != nil && r.Method == http.MethodGet {
		path := strings.TrimSpace(r.URL.Path)
		if path == "/admin/chat-history" || strings.HasPrefix(path, "/admin/chat-history/") {
			return noopLogEntry{}
		}
	}
	if r != nil && r.URL != nil {
		cloned := *r
		clonedURL := *r.URL
		changed := false
		if redactedPath, ok := redactAdminKeyPath(clonedURL.Path); ok {
			clonedURL.Path = redactedPath
			clonedURL.RawPath = ""
			changed = true
		}
		if redactedQuery, ok := redactSensitiveQueryParams(&clonedURL); ok {
			clonedURL.RawQuery = redactedQuery
			changed = true
		}
		if changed {
			cloned.URL = &clonedURL
			cloned.RequestURI = clonedURL.RequestURI()
			return f.base.NewLogEntry(&cloned)
		}
	}
	return f.base.NewLogEntry(r)
}

// redactAdminKeyPath hides the plaintext API key that the admin key-management
// routes carry as a path segment (PUT/DELETE /admin/keys/{key}). Without this,
// every rename or delete of a gateway key writes a live credential into the
// access log, the reverse-proxy log and any log shipper attached to stdout.
func redactAdminKeyPath(path string) (string, bool) {
	const prefix = "/admin/keys/"
	if !strings.HasPrefix(path, prefix) {
		return "", false
	}
	rest := strings.TrimPrefix(path, prefix)
	if rest == "" || rest == "REDACTED" || strings.HasPrefix(rest, "REDACTED/") {
		return "", false
	}
	parts := strings.SplitN(rest, "/", 2)
	parts[0] = "REDACTED"
	return prefix + strings.Join(parts, "/"), true
}

type noopLogEntry struct{}

func (noopLogEntry) Write(_ int, _ int, _ http.Header, _ time.Duration, _ interface{}) {}

func (noopLogEntry) Panic(_ interface{}, _ []byte) {}

func redactSensitiveQueryParams(u *url.URL) (string, bool) {
	if u == nil || u.RawQuery == "" {
		return "", false
	}
	values, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return redactSensitiveRawQueryParams(u.RawQuery)
	}
	changed := false
	for name, vals := range values {
		if !isSensitiveQueryParam(name) {
			continue
		}
		for i := range vals {
			vals[i] = "REDACTED"
		}
		values[name] = vals
		changed = true
	}
	if !changed {
		return "", false
	}
	return values.Encode(), true
}

func redactSensitiveRawQueryParams(rawQuery string) (string, bool) {
	if rawQuery == "" {
		return "", false
	}
	var b strings.Builder
	b.Grow(len(rawQuery))
	changed := false
	start := 0
	for i := 0; i <= len(rawQuery); i++ {
		if i < len(rawQuery) && rawQuery[i] != '&' && rawQuery[i] != ';' {
			continue
		}
		segment := rawQuery[start:i]
		b.WriteString(redactSensitiveRawQuerySegment(segment, &changed))
		if i < len(rawQuery) {
			b.WriteByte(rawQuery[i])
		}
		start = i + 1
	}
	if !changed {
		return "", false
	}
	return b.String(), true
}

func redactSensitiveRawQuerySegment(segment string, changed *bool) string {
	if segment == "" {
		return segment
	}
	name := segment
	valueStart := -1
	if eq := strings.IndexByte(segment, '='); eq >= 0 {
		name = segment[:eq]
		valueStart = eq + 1
	}
	decodedName, err := url.QueryUnescape(name)
	if err != nil {
		decodedName = name
	}
	if !isSensitiveQueryParam(decodedName) {
		return segment
	}
	if changed != nil {
		*changed = true
	}
	if valueStart < 0 {
		return name + "=REDACTED"
	}
	return segment[:valueStart] + "REDACTED"
}

func isSensitiveQueryParam(name string) bool {
	return strings.EqualFold(name, "key") || strings.EqualFold(name, "api_key")
}

var defaultCORSAllowHeaders = []string{
	"Content-Type",
	"Authorization",
	"X-API-Key",
	"X-Ds2-Target-Account",
	"X-Ds2-Source",
	"X-Vercel-Protection-Bypass",
	"X-Goog-Api-Key",
	"Anthropic-Version",
	"Anthropic-Beta",
}

var blockedCORSRequestHeaders = map[string]struct{}{
	"x-ds2-internal-token": {},
}

// securityHeaders applies baseline browser hardening. The admin panel keeps a
// long-lived bearer token in web storage, so it must never be frameable and its
// responses must not be MIME-sniffed into something executable.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		h.Set("Content-Security-Policy", "frame-ancestors 'none'")
		if requestIsHTTPS(r) {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}

func requestIsHTTPS(r *http.Request) bool {
	if r == nil {
		return false
	}
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

// adminNoStore keeps admin API payloads (which carry plaintext API keys,
// account metadata and key previews) out of browser and intermediary caches.
// Static admin assets set their own Cache-Control downstream and overwrite this.
func adminNoStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r != nil && r.URL != nil && isAdminPath(r.URL.Path) {
			w.Header().Set("Cache-Control", "no-store, must-revalidate")
			w.Header().Set("Pragma", "no-cache")
		}
		next.ServeHTTP(w, r)
	})
}

func isAdminPath(path string) bool {
	return path == "/admin" || strings.HasPrefix(path, "/admin/")
}

func cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setCORSHeaders(w, r)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// setCORSHeaders mirrors the caller's Origin (the API is used from native
// clients and browser front-ends alike). DS2API_CORS_ALLOWED_ORIGINS can pin an
// explicit allow-list for deployments that do not want open CORS, and the
// always-opaque "null" origin is never echoed.
func setCORSHeaders(w http.ResponseWriter, r *http.Request) {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		w.Header().Set("Access-Control-Allow-Origin", "*")
	} else if !corsOriginAllowed(origin) {
		return
	} else {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		addVaryHeaderToken(w.Header(), "Origin")
	}
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS, PUT, DELETE")
	w.Header().Set("Access-Control-Allow-Headers", buildCORSAllowHeaders(r))
	w.Header().Set("Access-Control-Max-Age", "600")
	addVaryHeaderToken(w.Header(), "Access-Control-Request-Headers")
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("Access-Control-Request-Private-Network")), "true") {
		w.Header().Set("Access-Control-Allow-Private-Network", "true")
		addVaryHeaderToken(w.Header(), "Access-Control-Request-Private-Network")
	}
}

func corsOriginAllowed(origin string) bool {
	if origin == "" || strings.EqualFold(origin, "null") {
		return false
	}
	allowed := strings.TrimSpace(os.Getenv("DS2API_CORS_ALLOWED_ORIGINS"))
	if allowed == "" {
		return true
	}
	for _, candidate := range strings.Split(allowed, ",") {
		if strings.EqualFold(strings.TrimSpace(candidate), origin) {
			return true
		}
	}
	return false
}

func buildCORSAllowHeaders(r *http.Request) string {
	names := make([]string, 0, len(defaultCORSAllowHeaders)+4)
	seen := make(map[string]struct{}, len(defaultCORSAllowHeaders)+4)
	for _, name := range defaultCORSAllowHeaders {
		appendCORSHeaderName(&names, seen, name)
	}
	if r == nil {
		return strings.Join(names, ", ")
	}
	for _, name := range splitCORSRequestHeaders(r.Header.Get("Access-Control-Request-Headers")) {
		appendCORSHeaderName(&names, seen, name)
	}
	return strings.Join(names, ", ")
}

func splitCORSRequestHeaders(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		name := strings.TrimSpace(part)
		if !isValidCORSHeaderToken(name) {
			continue
		}
		if _, blocked := blockedCORSRequestHeaders[strings.ToLower(name)]; blocked {
			continue
		}
		out = append(out, name)
	}
	return out
}

func appendCORSHeaderName(dst *[]string, seen map[string]struct{}, name string) {
	name = strings.TrimSpace(name)
	if !isValidCORSHeaderToken(name) {
		return
	}
	key := strings.ToLower(name)
	if _, blocked := blockedCORSRequestHeaders[key]; blocked {
		return
	}
	if _, ok := seen[key]; ok {
		return
	}
	seen[key] = struct{}{}
	*dst = append(*dst, name)
}

func isValidCORSHeaderToken(v string) bool {
	if v == "" {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			continue
		}
		switch c {
		case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
			continue
		default:
			return false
		}
	}
	return true
}

func addVaryHeaderToken(h http.Header, token string) {
	if h == nil {
		return
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return
	}
	current := h.Values("Vary")
	seen := map[string]struct{}{}
	merged := make([]string, 0, len(current)+1)
	for _, value := range current {
		for _, part := range strings.Split(value, ",") {
			name := strings.TrimSpace(part)
			if name == "" {
				continue
			}
			key := strings.ToLower(name)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			merged = append(merged, name)
		}
	}
	key := strings.ToLower(token)
	if _, ok := seen[key]; !ok {
		merged = append(merged, token)
	}
	h.Set("Vary", strings.Join(merged, ", "))
}

func WriteUnhandledError(w http.ResponseWriter, err error) {
	// Log the detail, never the wire: error strings from config loading can
	// contain absolute paths, env names and upstream URLs.
	config.Logger.Error("[server] unhandled error", "error", err)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusInternalServerError)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"type": "api_error", "message": "Internal Server Error"}})
}
