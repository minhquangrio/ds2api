package netsafe

import (
	"errors"
	"net"
	"testing"
)

func TestCheckHostBlocksLocalTargets(t *testing.T) {
	original := lookupIP
	t.Cleanup(func() { lookupIP = original })
	lookupIP = func(host string) ([]net.IP, error) {
		switch host {
		case "rebind.example.com":
			return []net.IP{net.ParseIP("10.0.0.7")}, nil
		case "public.example.com":
			return []net.IP{net.ParseIP("93.184.216.34")}, nil
		default:
			return nil, errors.New("no such host")
		}
	}

	blocked := []string{
		"127.0.0.1",
		"0.0.0.0",
		"::1",
		"169.254.169.254",
		"10.1.2.3",
		"192.168.1.10",
		"172.16.0.5",
		"100.64.0.1",
		"localhost",
		"api.localhost",
		"metadata.google.internal",
		"service.local",
		"rebind.example.com",
	}
	for _, host := range blocked {
		if err := CheckHost(host); err == nil {
			t.Fatalf("expected %q to be blocked", host)
		} else if !errors.Is(err, ErrBlockedTarget) {
			t.Fatalf("expected ErrBlockedTarget for %q, got %v", host, err)
		}
	}

	allowed := []string{"api.openai.com", "93.184.216.34", "public.example.com", "2606:4700:4700::1111"}
	for _, host := range allowed {
		if err := CheckHost(host); err != nil {
			t.Fatalf("expected %q to be allowed, got %v", host, err)
		}
	}
}

func TestCheckURLRejectsBadSchemesAndHosts(t *testing.T) {
	original := lookupIP
	t.Cleanup(func() { lookupIP = original })
	lookupIP = func(string) ([]net.IP, error) { return nil, errors.New("no resolution in tests") }

	for _, raw := range []string{
		"",
		"ftp://example.com/models",
		"file:///etc/passwd",
		"http://127.0.0.1:8080/v1",
		"http://[::1]/v1",
		"https://169.254.169.254/latest/meta-data",
		"http://localhost:5001",
		"https:///models",
	} {
		if err := CheckURL(raw); err == nil {
			t.Fatalf("expected %q to be rejected", raw)
		}
	}

	if err := CheckURL("https://api.example.com/v1"); err != nil {
		t.Fatalf("expected public URL to pass, got %v", err)
	}
}

func TestCheckSelfTestHostAllowsLoopbackOnly(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "::1", "localhost", "app.example.com", "93.184.216.34"} {
		if err := CheckSelfTestHost(host); err != nil {
			t.Fatalf("expected self-test host %q to be allowed, got %v", host, err)
		}
	}
	for _, host := range []string{"169.254.169.254", "10.0.0.5", "192.168.1.1", "100.64.1.1", "metadata.google.internal", "svc.internal"} {
		if err := CheckSelfTestHost(host); err == nil {
			t.Fatalf("expected self-test host %q to be blocked", host)
		}
	}
}

func TestAllowPrivateOutboundOptOut(t *testing.T) {
	t.Setenv("DS2API_ALLOW_PRIVATE_UPSTREAM", "1")
	if err := CheckHost("127.0.0.1"); err != nil {
		t.Fatalf("expected opt-out to allow loopback, got %v", err)
	}
	if err := CheckURL("http://192.168.0.10:4000/v1"); err != nil {
		t.Fatalf("expected opt-out to allow private URL, got %v", err)
	}
}
