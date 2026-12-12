package extprovider

import (
	"errors"
	"net/url"
	"strings"

	"ds2api/internal/netsafe"
)

func NormalizeBaseURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}

	if !strings.HasPrefix(raw, "http://") && !strings.HasPrefix(raw, "https://") {
		raw = "https://" + raw
	}

	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}

	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""

	path := strings.TrimRight(u.Path, "/")
	if strings.HasSuffix(path, "/models") {
		path = strings.TrimSuffix(path, "/models")
	} else if strings.HasSuffix(path, "/responses") {
		path = strings.TrimSuffix(path, "/responses")
	}

	path = strings.TrimRight(path, "/")
	if path == "" {
		path = "/v1"
	}
	u.Path = path

	res := u.String()
	return strings.TrimRight(res, "/")
}

// ValidateBaseURL normalizes raw and refuses targets that would turn a provider
// setting into a server-side request forgery primitive (loopback, RFC1918,
// link-local/metadata addresses). See internal/netsafe for the opt-out switch.
func ValidateBaseURL(raw string) (string, error) {
	normalized := NormalizeBaseURL(raw)
	if normalized == "" {
		return "", errors.New("valid base_url is required")
	}
	if err := netsafe.CheckURL(normalized); err != nil {
		return "", err
	}
	return normalized, nil
}

// ValidateStoredBaseURL re-checks a persisted provider before it is used for an
// outbound request, so a config file edited outside the console cannot bypass
// the console-side validation.
func ValidateStoredBaseURL(raw string) error {
	if _, err := ValidateBaseURL(raw); err != nil {
		return err
	}
	return nil
}
