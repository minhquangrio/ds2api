package grok

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/google/uuid"
)

const (
	BaseURL         = "https://grok.com"
	AssetsCDN       = "https://assets.grok.com"
	ConsoleBaseURL  = "https://console.x.ai"
	AccountsBaseURL = "https://accounts.x.ai"

	ChatEndpoint             = BaseURL + "/rest/app-chat/conversations/new"
	AssetsUploadEndpoint     = BaseURL + "/rest/app-chat/upload-file"
	AssetsListEndpoint       = BaseURL + "/rest/assets"
	AssetsDeleteEndpoint     = BaseURL + "/rest/assets-metadata"
	RateLimitsEndpoint       = BaseURL + "/rest/rate-limits"
	AcceptTOSEndpoint        = AccountsBaseURL + "/auth_mgmt.AuthManagement/SetTosAcceptedVersion"
	NSFWMgmtEndpoint         = BaseURL + "/auth_mgmt.AuthManagement/UpdateUserFeatureControls"
	SetBirthEndpoint         = BaseURL + "/rest/auth/set-birth-date"
	MediaPostEndpoint        = BaseURL + "/rest/media/post/create"
	MediaPostLinkEndpoint    = BaseURL + "/rest/media/post/create-link"
	VideoUpscaleEndpoint     = BaseURL + "/rest/media/video/upscale"
	WSImagineEndpoint        = "wss://grok.com/ws/imagine/listen"
	ConsoleResponsesEndpoint = ConsoleBaseURL + "/v1/responses"

	defaultUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/136.0.0.0 Safari/537.36"
	staticStatsigID  = "ZTpUeXBlRXJyb3I6IENhbm5vdCByZWFkIHByb3BlcnRpZXMgb2YgdW5kZWZpbmVkIChyZWFkaW5nICdjaGlsZE5vZGVzJyk="
	sentryBaggage    = "sentry-environment=production,sentry-release=d6add6fb0460641fd482d767a335ef72b9b6abb8,sentry-public_key=b311e0f2690c81f25e2c4cf6d4f7ce1c"
)

var cfClearanceRe = regexp.MustCompile(`(?i)(?:^|;\s*)cf_clearance=([^;]*)`)

// ParsedCredentials holds the SSO token and optional cookie metadata extracted
// from an account's cookies/token field.
type ParsedCredentials struct {
	SSOToken     string
	ExtraCookies string
	CFClearance  string
	UserID       string
}

// ParseSSOToken parses either a bare SSO token, "sso=<tok>", a full browser
// cookie string, or a JSON object containing sso/token/cookies.
func ParseSSOToken(raw string) ParsedCredentials {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ParsedCredentials{}
	}
	if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
		var obj map[string]any
		if err := json.Unmarshal([]byte(s), &obj); err == nil {
			for _, key := range []string{"cookies", "cookie", "sso", "token", "value"} {
				if v, ok := obj[key].(string); ok && strings.TrimSpace(v) != "" {
					s = strings.TrimSpace(v)
					break
				}
			}
		}
	}

	// Single bare token without '=' or ';'
	if !strings.Contains(s, "=") && !strings.Contains(s, ";") {
		tok := strings.TrimSpace(strings.TrimPrefix(s, "Bearer "))
		return ParsedCredentials{SSOToken: tok}
	}

	var (
		ssoTok      string
		ssoRW       string
		cfClearance string
		userID      string
		extras      []string
	)
	for _, part := range strings.Split(s, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		eq := strings.IndexByte(part, '=')
		if eq <= 0 {
			continue
		}
		k := strings.TrimSpace(part[:eq])
		v := strings.TrimSpace(part[eq+1:])
		lk := strings.ToLower(k)
		switch lk {
		case "sso":
			ssoTok = v
		case "sso-rw":
			ssoRW = v
		case "cf_clearance":
			cfClearance = v
		case "x-userid":
			userID = v
			extras = append(extras, k+"="+v)
		default:
			extras = append(extras, k+"="+v)
		}
	}
	if ssoTok == "" {
		ssoTok = ssoRW
	}
	return ParsedCredentials{
		SSOToken:     ssoTok,
		ExtraCookies: strings.Join(extras, "; "),
		CFClearance:  cfClearance,
		UserID:       userID,
	}
}

// BuildSSOCookie constructs the Cookie header with sso, sso-rw, extra cookies, and cf_clearance.
func BuildSSOCookie(creds ParsedCredentials, globalCFClearance string) string {
	var parts []string
	if creds.SSOToken != "" {
		parts = append(parts, "sso="+creds.SSOToken, "sso-rw="+creds.SSOToken)
	}
	if creds.ExtraCookies != "" {
		parts = append(parts, creds.ExtraCookies)
	}
	effCF := strings.TrimSpace(creds.CFClearance)
	if effCF == "" {
		effCF = strings.TrimSpace(globalCFClearance)
	}
	if effCF != "" {
		// Replace any existing cf_clearance in ExtraCookies if needed
		joined := strings.Join(parts, "; ")
		if cfClearanceRe.MatchString(joined) {
			return cfClearanceRe.ReplaceAllString(joined, "${1}cf_clearance="+effCF)
		}
		parts = append(parts, "cf_clearance="+effCF)
	}
	return strings.Join(parts, "; ")
}

func randomASCII(chars string, n int) string {
	var b strings.Builder
	b.Grow(n)
	max := big.NewInt(int64(len(chars)))
	for i := 0; i < n; i++ {
		idx, err := rand.Int(rand.Reader, max)
		if err != nil {
			b.WriteByte(chars[i%len(chars)])
			continue
		}
		b.WriteByte(chars[idx.Int64()])
	}
	return b.String()
}

// StatsigID generates the x-statsig-id header expected by grok.com.
func StatsigID(dynamic bool) string {
	if !dynamic {
		return staticStatsigID
	}
	choice, _ := rand.Int(rand.Reader, big.NewInt(2))
	var msg string
	if choice != nil && choice.Int64() == 0 {
		msg = fmt.Sprintf("x1:TypeError: Cannot read properties of null (reading 'children['%s']')", randomASCII("abcdefghijklmnopqrstuvwxyz0123456789", 5))
	} else {
		msg = fmt.Sprintf("x1:TypeError: Cannot read properties of undefined (reading '%s')", randomASCII("abcdefghijklmnopqrstuvwxyz", 10))
	}
	return base64.StdEncoding.EncodeToString([]byte(msg))
}

func sameOriginSite(origin, referer string) string {
	ou, err1 := url.Parse(origin)
	ru, err2 := url.Parse(referer)
	if err1 == nil && err2 == nil && ou.Hostname() != "" && ou.Hostname() == ru.Hostname() {
		return "same-origin"
	}
	return "same-site"
}

// BuildHTTPHeaders builds Grok Web reverse-proxy headers.
func BuildHTTPHeaders(creds ParsedCredentials, globalCF, ua, contentType, origin, referer string, dynamicStatsig bool) map[string][]string {
	if origin == "" {
		origin = BaseURL
	}
	if referer == "" {
		referer = BaseURL + "/"
	}
	if ua == "" {
		ua = defaultUserAgent
	}
	accept := "*/*"
	fetchDest := "empty"
	if contentType == "image/jpeg" || contentType == "image/png" || contentType == "video/mp4" || contentType == "video/webm" {
		accept = "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,image/apng,*/*;q=0.8"
		fetchDest = "document"
	}
	h := map[string][]string{
		"Accept":           {accept},
		"Accept-Language":  {"zh-CN,zh;q=0.9,en;q=0.8"},
		"Baggage":          {sentryBaggage},
		"Origin":           {origin},
		"Priority":         {"u=1, i"},
		"Referer":          {referer},
		"Sec-Fetch-Dest":   {fetchDest},
		"Sec-Fetch-Mode":   {"cors"},
		"Sec-Fetch-Site":   {sameOriginSite(origin, referer)},
		"User-Agent":       {ua},
		"x-statsig-id":     {StatsigID(dynamicStatsig)},
		"x-xai-request-id": {uuid.NewString()},
	}
	if contentType != "" {
		h["Content-Type"] = []string{contentType}
	}
	if cookie := BuildSSOCookie(creds, globalCF); cookie != "" {
		h["Cookie"] = []string{cookie}
	}
	return h
}

// BuildConsoleHeaders builds headers for console.x.ai/v1/responses requests.
func BuildConsoleHeaders(creds ParsedCredentials, globalCF, ua string) map[string][]string {
	if ua == "" {
		ua = defaultUserAgent
	}
	h := map[string][]string{
		"Accept":          {"*/*"},
		"Accept-Language": {"zh-CN,zh;q=0.9,en;q=0.8"},
		"Authorization":   {"Bearer anonymous"},
		"Content-Type":    {"application/json"},
		"Origin":          {ConsoleBaseURL},
		"Priority":        {"u=1, i"},
		"Referer":         {ConsoleBaseURL + "/"},
		"Sec-Fetch-Dest":  {"empty"},
		"Sec-Fetch-Mode":  {"cors"},
		"Sec-Fetch-Site":  {"same-origin"},
		"User-Agent":      {ua},
		"x-cluster":       {"https://us-east-1.api.x.ai"},
	}
	if cookie := BuildSSOCookie(creds, globalCF); cookie != "" {
		h["Cookie"] = []string{cookie}
	}
	return h
}

// BuildWSHeaders builds HTTP headers for wss://grok.com/ws/imagine/listen upgrade.
func BuildWSHeaders(creds ParsedCredentials, globalCF, ua, origin string) http.Header {
	if ua == "" {
		ua = defaultUserAgent
	}
	if origin == "" {
		origin = BaseURL
	}
	h := http.Header{}
	h.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
	h.Set("Cache-Control", "no-cache")
	h.Set("Origin", origin)
	h.Set("Pragma", "no-cache")
	h.Set("User-Agent", ua)
	if cookie := BuildSSOCookie(creds, globalCF); cookie != "" {
		h.Set("Cookie", cookie)
	}
	return h
}
