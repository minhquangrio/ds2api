package grok

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	httpcloak "github.com/sardanioss/httpcloak/client"
	"golang.org/x/net/proxy"

	"ds2api/internal/config"
)

// ClientOptions configures a Grok HTTP/WS client instance.
type ClientOptions struct {
	Proxy             string
	Timeout           time.Duration
	Tier              string
	CFClearance       string
	UserAgent         string
	DynamicStatsig    bool
	EnableNSFW        bool
	ThinkingSummary   bool
	ShowSearchSources bool
	Temporary         bool
}

// Client manages HTTP and WebSocket calls to grok.com and console.x.ai for one account.
type Client struct {
	mu          sync.RWMutex
	rawCookies  string
	creds       ParsedCredentials
	proxyURL    string
	opts        ClientOptions
	cloakClient *httpcloak.Client
	wsDialer    *websocket.Dialer
	closed      bool
}

// NewClient creates a Grok client using httpcloak TLS fingerprinting and optional proxy routing.
func NewClient(rawCookies string, opts ClientOptions) (*Client, error) {
	creds := ParseSSOToken(rawCookies)
	if creds.SSOToken == "" {
		return nil, errors.New("grok account has no valid SSO token")
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	opts.Timeout = timeout
	opts.Tier = config.NormalizeGrokTier(opts.Tier)

	cloakOpts := []httpcloak.Option{
		httpcloak.WithTimeout(timeout),
		httpcloak.WithForceHTTP2(),
		httpcloak.WithTLSOnly(),
	}
	if opts.Proxy != "" {
		cloakOpts = append(cloakOpts, httpcloak.WithTCPProxy(opts.Proxy))
	}
	cloak := httpcloak.NewClient("chrome-150-windows", cloakOpts...)

	return &Client{
		rawCookies:  rawCookies,
		creds:       creds,
		proxyURL:    opts.Proxy,
		opts:        opts,
		cloakClient: cloak,
		wsDialer:    buildWSDialer(opts.Proxy, timeout),
	}, nil
}

func buildWSDialer(proxyURL string, timeout time.Duration) *websocket.Dialer {
	dialer := &websocket.Dialer{
		HandshakeTimeout: 30 * time.Second,
	}
	if timeout > 0 && timeout < dialer.HandshakeTimeout {
		dialer.HandshakeTimeout = timeout
	}
	trimmed := strings.TrimSpace(proxyURL)
	if trimmed == "" {
		return dialer
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return dialer
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme == "socks5" || scheme == "socks5h" {
		var auth *proxy.Auth
		if u.User != nil {
			pw, _ := u.User.Password()
			auth = &proxy.Auth{User: u.User.Username(), Password: pw}
		}
		if socksDialer, err := proxy.SOCKS5("tcp", u.Host, auth, &net.Dialer{Timeout: 20 * time.Second}); err == nil {
			dialer.NetDialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
				return socksDialer.Dial(network, addr)
			}
		}
		return dialer
	}
	dialer.Proxy = http.ProxyURL(u)
	return dialer
}

// Close closes the underlying httpcloak client.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	if c.cloakClient != nil {
		c.cloakClient.Close()
	}
	return nil
}

// Matches reports whether this cached client still matches the account credentials and options.
func (c *Client) Matches(rawCookies, proxyURL string, opts ClientOptions) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return !c.closed &&
		c.rawCookies == rawCookies &&
		c.proxyURL == proxyURL &&
		c.opts.CFClearance == opts.CFClearance &&
		c.opts.UserAgent == opts.UserAgent &&
		c.opts.DynamicStatsig == opts.DynamicStatsig &&
		c.opts.EnableNSFW == opts.EnableNSFW &&
		c.opts.ThinkingSummary == opts.ThinkingSummary &&
		c.opts.ShowSearchSources == opts.ShowSearchSources &&
		c.opts.Temporary == opts.Temporary
}

// Options returns a copy of this client's configuration options.
func (c *Client) Options() ClientOptions {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.opts
}

// Creds returns parsed SSO credentials for this client.
func (c *Client) Creds() ParsedCredentials {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.creds
}

func (c *Client) httpHeaders(contentType, origin, referer string) map[string][]string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return BuildHTTPHeaders(c.creds, c.opts.CFClearance, c.opts.UserAgent, contentType, origin, referer, c.opts.DynamicStatsig)
}

func (c *Client) consoleHeaders() map[string][]string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return BuildConsoleHeaders(c.creds, c.opts.CFClearance, c.opts.UserAgent)
}

func (c *Client) wsHeaders(origin string) http.Header {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return BuildWSHeaders(c.creds, c.opts.CFClearance, c.opts.UserAgent, origin)
}

func closeCloakResp(resp *httpcloak.Response) {
	if resp == nil {
		return
	}
	if err := resp.Close(); err != nil {
		config.Logger.Warn("[grok] failed to close response body", "error", err)
	}
}

// DoPostJSON sends a JSON POST request and returns the raw response body.
func (c *Client) DoPostJSON(ctx context.Context, targetURL, origin, referer string, payload any) ([]byte, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	c.mu.RLock()
	cloak := c.cloakClient
	closed := c.closed
	timeout := c.opts.Timeout
	c.mu.RUnlock()
	if closed || cloak == nil {
		return nil, errors.New("grok client closed")
	}

	req := &httpcloak.Request{
		Method:  http.MethodPost,
		URL:     targetURL,
		Headers: c.httpHeaders("application/json", origin, referer),
		Body:    bytes.NewReader(raw),
		Timeout: timeout,
	}
	resp, err := cloak.Do(ctx, req)
	if err != nil {
		return nil, &UpstreamError{Status: http.StatusBadGateway, Code: "transport_error", Message: err.Error()}
	}
	defer closeCloakResp(resp)

	body, err := resp.Bytes()
	if err != nil {
		return nil, &UpstreamError{Status: http.StatusBadGateway, Code: "read_error", Message: err.Error()}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		excerpt := strings.TrimSpace(string(body))
		if len(excerpt) > 400 {
			excerpt = excerpt[:400]
		}
		return nil, &UpstreamError{
			Status:  resp.StatusCode,
			Message: fmt.Sprintf("grok upstream returned %d: %s", resp.StatusCode, excerpt),
			Body:    excerpt,
		}
	}
	return body, nil
}

// DoPostStream sends a streaming JSON POST request to grok.com or console.x.ai.
func (c *Client) DoPostStream(ctx context.Context, targetURL, origin, referer string, payload any, useConsole bool) (*httpcloak.StreamResponse, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	c.mu.RLock()
	cloak := c.cloakClient
	closed := c.closed
	timeout := c.opts.Timeout
	c.mu.RUnlock()
	if closed || cloak == nil {
		return nil, errors.New("grok client closed")
	}

	headers := c.httpHeaders("application/json", origin, referer)
	if useConsole {
		headers = c.consoleHeaders()
	}
	req := &httpcloak.Request{
		Method:  http.MethodPost,
		URL:     targetURL,
		Headers: headers,
		Body:    bytes.NewReader(raw),
		Timeout: timeout,
	}
	resp, err := cloak.DoStream(ctx, req)
	if err != nil {
		return nil, &UpstreamError{Status: http.StatusBadGateway, Code: "transport_error", Message: err.Error()}
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp, 4096))
		if closeErr := resp.Close(); closeErr != nil {
			config.Logger.Warn("[grok] failed to close non-200 stream response", "error", closeErr)
		}
		excerpt := strings.TrimSpace(string(body))
		if len(excerpt) > 400 {
			excerpt = excerpt[:400]
		}
		return nil, &UpstreamError{
			Status:  resp.StatusCode,
			Message: fmt.Sprintf("grok stream returned %d: %s", resp.StatusCode, excerpt),
			Body:    excerpt,
		}
	}
	return resp, nil
}

// DoGetBytes downloads raw bytes from a Grok asset or remote URL.
func (c *Client) DoGetBytes(ctx context.Context, targetURL, origin, referer string) ([]byte, string, error) {
	c.mu.RLock()
	cloak := c.cloakClient
	closed := c.closed
	timeout := c.opts.Timeout
	c.mu.RUnlock()
	if closed || cloak == nil {
		return nil, "", errors.New("grok client closed")
	}

	headers := c.httpHeaders("", origin, referer)
	headers["Sec-Fetch-Dest"] = []string{"document"}
	headers["Sec-Fetch-Mode"] = []string{"navigate"}
	headers["Sec-Fetch-Site"] = []string{"none"}
	delete(headers, "Origin")

	req := &httpcloak.Request{
		Method:  http.MethodGet,
		URL:     targetURL,
		Headers: headers,
		Timeout: timeout,
	}
	resp, err := cloak.Do(ctx, req)
	if err != nil {
		return nil, "", &UpstreamError{Status: http.StatusBadGateway, Code: "transport_error", Message: err.Error()}
	}
	defer closeCloakResp(resp)

	body, err := resp.Bytes()
	if err != nil {
		return nil, "", &UpstreamError{Status: http.StatusBadGateway, Code: "read_error", Message: err.Error()}
	}
	if resp.StatusCode != http.StatusOK {
		excerpt := strings.TrimSpace(string(body))
		if len(excerpt) > 400 {
			excerpt = excerpt[:400]
		}
		return nil, "", &UpstreamError{
			Status:  resp.StatusCode,
			Message: fmt.Sprintf("grok asset download returned %d", resp.StatusCode),
			Body:    excerpt,
		}
	}
	ct := strings.TrimSpace(strings.Split(resp.GetHeader("Content-Type"), ";")[0])
	return body, ct, nil
}

// DialWS opens a WebSocket connection to wss://grok.com/ws/imagine/listen.
func (c *Client) DialWS(ctx context.Context, wsURL string) (*websocket.Conn, *http.Response, error) {
	c.mu.RLock()
	dialer := c.wsDialer
	closed := c.closed
	c.mu.RUnlock()
	if closed || dialer == nil {
		return nil, nil, errors.New("grok client closed")
	}
	return dialer.DialContext(ctx, wsURL, c.wsHeaders(BaseURL))
}
