// Package netsafe centralizes outbound-target validation for
// administrator-configured upstreams (external providers, rotating proxy
// control endpoints and the admin "test API" self-check).
//
// The gateway lets an admin point it at arbitrary upstreams, so a naive
// implementation turns every such setting into a server-side request forgery
// primitive: a base_url of http://169.254.169.254/... or http://127.0.0.1:<port>
// would make the server talk to cloud metadata or loopback-only services and
// echo the response back to the caller. CheckURL/CheckHost refuse targets that
// resolve to loopback, private, link-local, CGNAT, multicast or unspecified
// addresses, while leaving normal public upstreams untouched.
//
// Operators who really need a private upstream (for example a LiteLLM instance
// on the same LAN) can opt out with DS2API_ALLOW_PRIVATE_UPSTREAM=1.
package netsafe

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
)

// ErrBlockedTarget is returned when an outbound target is refused. Callers can
// wrap it with errors.Is and should surface it as a client error.
var ErrBlockedTarget = errors.New("outbound target is not allowed")

// lookupIP is a seam so tests can avoid real DNS resolution.
var lookupIP = net.LookupIP

// AllowPrivateOutbound reports whether the operator opted out of the
// private-address guard via DS2API_ALLOW_PRIVATE_UPSTREAM.
func AllowPrivateOutbound() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("DS2API_ALLOW_PRIVATE_UPSTREAM"))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// CheckURL validates that rawURL is an absolute http(s) URL whose host is safe
// to dial. It does not perform the request itself.
func CheckURL(rawURL string) error {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return fmt.Errorf("%w: empty URL", ErrBlockedTarget)
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("%w: invalid URL", ErrBlockedTarget)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return fmt.Errorf("%w: only http and https are supported", ErrBlockedTarget)
	}
	host := parsed.Hostname()
	if host == "" {
		return fmt.Errorf("%w: URL has no host", ErrBlockedTarget)
	}
	if err := CheckHost(host); err != nil {
		return err
	}
	return nil
}

// CheckHost validates a bare host (DNS name or IP literal) as an outbound
// destination.
func CheckHost(host string) error {
	host = strings.TrimSpace(strings.Trim(strings.TrimSpace(host), "[]"))
	if host == "" {
		return fmt.Errorf("%w: empty host", ErrBlockedTarget)
	}
	if AllowPrivateOutbound() {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil {
		if blockedIP(ip) {
			return fmt.Errorf("%w: %s is a loopback/private/link-local address", ErrBlockedTarget, host)
		}
		return nil
	}
	if blockedHostname(host) {
		return fmt.Errorf("%w: %s points at a local service", ErrBlockedTarget, host)
	}
	// Resolve and refuse when any answer lands in a blocked range. A DNS
	// failure is not a security decision here: the subsequent dial reports it.
	ips, err := lookupIP(host)
	if err != nil {
		return nil
	}
	for _, ip := range ips {
		if blockedIP(ip) {
			return fmt.Errorf("%w: %s resolves to a loopback/private address", ErrBlockedTarget, host)
		}
	}
	return nil
}

// CheckSelfTestHost validates the host used by the admin "test API" self-call.
// Loopback is intentionally allowed: calling the gateway on 127.0.0.1/localhost
// is the whole point of that button. Everything else that blockedIP refuses
// (metadata, RFC1918, CGNAT) and internal-only DNS names are rejected, so an
// admin session cannot use the button to make the server fetch an internal
// service and reflect its response (the request carries a real API key).
func CheckSelfTestHost(host string) error {
	host = strings.TrimSpace(strings.Trim(strings.TrimSpace(host), "[]"))
	if host == "" {
		return fmt.Errorf("%w: empty host", ErrBlockedTarget)
	}
	if AllowPrivateOutbound() {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() {
			return nil
		}
		if blockedIP(ip) {
			return fmt.Errorf("%w: %s is a private/link-local address", ErrBlockedTarget, host)
		}
		return nil
	}
	lower := strings.ToLower(strings.TrimSuffix(host, "."))
	if lower == "localhost" {
		return nil
	}
	if blockedHostname(lower) {
		return fmt.Errorf("%w: %s points at a local service", ErrBlockedTarget, host)
	}
	return nil
}

func blockedHostname(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "localhost" {
		return true
	}
	for _, suffix := range []string{".localhost", ".local", ".internal", ".localdomain", ".home.arpa"} {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

func blockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	// 100.64.0.0/10 (RFC 6598 carrier-grade NAT, used by some cloud metadata
	// proxies) and 169.254.0.0/16 are already covered by IsPrivate for the
	// latter, but the CGNAT range is not.
	if v4 := ip.To4(); v4 != nil && v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
		return true
	}
	return false
}
