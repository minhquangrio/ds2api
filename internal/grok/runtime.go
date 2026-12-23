package grok

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"ds2api/internal/config"
	"ds2api/internal/proxyrotate"
)

type StoreSnapshotter interface {
	Snapshot() config.Config
}

type GrokConfigReader interface {
	GrokConfig() config.GrokConfig
}

// Runtime caches initialized Grok clients per account identifier.
type Runtime struct {
	mu      sync.RWMutex
	clients map[string]*Client
}

var defaultRuntime = &Runtime{
	clients: make(map[string]*Client),
}

// DefaultRuntime returns the shared Grok client runtime.
func DefaultRuntime() *Runtime {
	return defaultRuntime
}

// InvalidateClient closes and evicts the cached client for an account.
func (r *Runtime) InvalidateClient(id string) {
	id = normalizeAccountID(id)
	r.mu.Lock()
	existing, found := r.clients[id]
	if found {
		delete(r.clients, id)
	}
	r.mu.Unlock()
	if found && existing != nil {
		if err := existing.Close(); err != nil {
			config.Logger.Warn("[grok] failed to close invalidated client", "id", id, "error", err)
		}
	}
}

// EvictClient removes a client from the cache and closes it after 30s so active streams drain cleanly.
func (r *Runtime) EvictClient(id string) {
	id = normalizeAccountID(id)
	r.mu.Lock()
	existing, found := r.clients[id]
	if found {
		delete(r.clients, id)
	}
	r.mu.Unlock()
	if found && existing != nil {
		time.AfterFunc(30*time.Second, func() {
			if err := existing.Close(); err != nil {
				config.Logger.Warn("[grok] deferred client close failed", "id", id, "error", err)
			}
		})
	}
}

// GetClient returns a cached or newly created Grok Client for the given account.
func (r *Runtime) GetClient(ctx context.Context, acc config.Account, store any) (*Client, error) {
	rawCookies := strings.TrimSpace(acc.Cookies)
	if rawCookies == "" {
		rawCookies = strings.TrimSpace(acc.Token)
	}
	if rawCookies == "" {
		return nil, errors.New("grok account has no SSO token or cookies configured")
	}

	id := normalizeAccountID(acc.Identifier())
	proxyURL := resolveProxyURL(ctx, acc, store)
	opts := buildClientOptions(acc, proxyURL, store)

	r.mu.RLock()
	existing, found := r.clients[id]
	r.mu.RUnlock()
	if found && existing.Matches(rawCookies, proxyURL, opts) {
		return existing, nil
	}

	client, err := NewClient(rawCookies, opts)
	if err != nil {
		return nil, fmt.Errorf("failed to create grok client: %w", err)
	}

	r.mu.Lock()
	if current, ok := r.clients[id]; ok && current.Matches(rawCookies, proxyURL, opts) {
		r.mu.Unlock()
		if closeErr := client.Close(); closeErr != nil {
			config.Logger.Warn("[grok] failed to close duplicate client", "id", id, "error", closeErr)
		}
		return current, nil
	}
	old := r.clients[id]
	r.clients[id] = client
	r.mu.Unlock()

	if old != nil && old != client {
		if closeErr := old.Close(); closeErr != nil {
			config.Logger.Warn("[grok] failed to close replaced client", "id", id, "error", closeErr)
		}
	}
	return client, nil
}

func normalizeAccountID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return "default"
	}
	return id
}

func resolveProxyURL(ctx context.Context, acc config.Account, store any) string {
	proxyID := strings.TrimSpace(acc.ProxyID)
	if proxyID == "" || store == nil {
		return ""
	}
	snap, ok := store.(StoreSnapshotter)
	if !ok {
		return ""
	}
	resolved, found, err := proxyrotate.ResolveProxyID(ctx, snap.Snapshot(), proxyID)
	if err != nil || !found {
		return ""
	}
	return formatProxyURL(resolved)
}

func formatProxyURL(p config.Proxy) string {
	p = config.NormalizeProxy(p)
	scheme := strings.ToLower(strings.TrimSpace(p.Type))
	if scheme == "socks5h" || scheme == "" {
		scheme = "socks5"
	}
	u := &url.URL{
		Scheme: scheme,
		Host:   fmt.Sprintf("%s:%d", p.Host, p.Port),
	}
	if p.Username != "" {
		u.User = url.UserPassword(p.Username, p.Password)
	}
	return u.String()
}

func buildClientOptions(acc config.Account, proxyURL string, store any) ClientOptions {
	opts := ClientOptions{
		Proxy:      proxyURL,
		Tier:       config.NormalizeGrokTier(acc.GrokTier),
		EnableNSFW: true,
		Temporary:  true,
	}
	var gcfg config.GrokConfig
	if reader, ok := store.(GrokConfigReader); ok {
		gcfg = reader.GrokConfig()
	} else if snap, ok := store.(StoreSnapshotter); ok {
		gcfg = snap.Snapshot().Grok
	}
	opts.CFClearance = strings.TrimSpace(gcfg.CFClearance)
	opts.UserAgent = strings.TrimSpace(gcfg.UserAgent)
	if gcfg.DynamicStatsig != nil {
		opts.DynamicStatsig = *gcfg.DynamicStatsig
	}
	if gcfg.EnableNSFW != nil {
		opts.EnableNSFW = *gcfg.EnableNSFW
	}
	if gcfg.ThinkingSummary != nil {
		opts.ThinkingSummary = *gcfg.ThinkingSummary
	}
	if gcfg.ShowSearchSources != nil {
		opts.ShowSearchSources = *gcfg.ShowSearchSources
	}
	if gcfg.Temporary != nil {
		opts.Temporary = *gcfg.Temporary
	}
	return opts
}
