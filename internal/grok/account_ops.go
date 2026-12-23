package grok

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"time"

	httpcloak "github.com/sardanioss/httpcloak/client"
)

func encodeGRPCWebFrame(proto []byte) []byte {
	frame := make([]byte, 5+len(proto))
	frame[0] = 0x00
	binary.BigEndian.PutUint32(frame[1:5], uint32(len(proto)))
	copy(frame[5:], proto)
	return frame
}

func buildAcceptTOSPayload() []byte {
	return encodeGRPCWebFrame([]byte{0x10, 0x01})
}

func buildNSFWMgmtPayload(enabled bool) []byte {
	const name = "always_show_nsfw_content"
	inner := append([]byte{0x0a, byte(len(name))}, []byte(name)...)
	val := byte(0x00)
	if enabled {
		val = 0x01
	}
	proto := []byte{0x0a, 0x02, 0x10, val, 0x12, byte(len(inner))}
	proto = append(proto, inner...)
	return encodeGRPCWebFrame(proto)
}

func randIntRange(minVal, maxVal int) int {
	if maxVal <= minVal {
		return minVal
	}
	n, err := rand.Int(rand.Reader, big.NewInt(int64(maxVal-minVal+1)))
	if err != nil {
		return minVal
	}
	return minVal + int(n.Int64())
}

func buildSetBirthPayload() map[string]any {
	now := time.Now().UTC()
	y := now.Year() - randIntRange(20, 48)
	m := randIntRange(1, 12)
	d := randIntRange(1, 28)
	hr := randIntRange(0, 23)
	mn := randIntRange(0, 59)
	sc := randIntRange(0, 59)
	ms := randIntRange(0, 999)
	return map[string]any{
		"birthDate": fmt.Sprintf("%04d-%02d-%02dT%02d:%02d:%02d.%03dZ", y, m, d, hr, mn, sc, ms),
	}
}

func (c *Client) postGRPCWeb(ctx context.Context, targetURL, origin, referer string, frame []byte) error {
	c.mu.RLock()
	cloak := c.cloakClient
	closed := c.closed
	timeout := c.opts.Timeout
	c.mu.RUnlock()
	if closed || cloak == nil {
		return errors.New("grok client closed")
	}

	headers := c.httpHeaders("application/grpc-web+proto", origin, referer)
	headers["X-Grpc-Web"] = []string{"1"}
	headers["X-User-Agent"] = []string{"connect-es/2.1.0"}

	req := &httpcloak.Request{
		Method:  http.MethodPost,
		URL:     targetURL,
		Headers: headers,
		Body:    bytes.NewReader(frame),
		Timeout: timeout,
	}
	resp, err := cloak.Do(ctx, req)
	if err != nil {
		return &UpstreamError{Status: http.StatusBadGateway, Code: "transport_error", Message: err.Error()}
	}
	defer closeCloakResp(resp)

	body, _ := resp.Bytes()
	if resp.StatusCode != http.StatusOK {
		excerpt := strings.TrimSpace(string(body))
		if len(excerpt) > 300 {
			excerpt = excerpt[:300]
		}
		return &UpstreamError{
			Status:  resp.StatusCode,
			Message: fmt.Sprintf("grok grpc-web returned %d: %s", resp.StatusCode, excerpt),
			Body:    excerpt,
		}
	}
	if gs := strings.TrimSpace(resp.GetHeader("grpc-status")); gs != "" && gs != "0" {
		gm := strings.TrimSpace(resp.GetHeader("grpc-message"))
		return &UpstreamError{
			Status:  http.StatusBadGateway,
			Message: fmt.Sprintf("grok grpc error status=%s msg=%s", gs, gm),
		}
	}
	return nil
}

// EnableNSFWSequence runs accept_tos -> set_birth_date -> enable_nsfw on a Grok account.
func (c *Client) EnableNSFWSequence(ctx context.Context) error {
	if err := c.postGRPCWeb(ctx, AcceptTOSEndpoint, AccountsBaseURL, AccountsBaseURL+"/accept-tos", buildAcceptTOSPayload()); err != nil {
		return err
	}
	if _, err := c.DoPostJSON(ctx, SetBirthEndpoint, BaseURL, BaseURL+"/?_s=data", buildSetBirthPayload()); err != nil {
		var ue *UpstreamError
		if !errors.As(err, &ue) || ue.Status != http.StatusTooManyRequests || !strings.Contains(strings.ToLower(ue.Body), "birth-date-change-limit-reached") {
			return err
		}
	}
	return c.postGRPCWeb(ctx, NSFWMgmtEndpoint, BaseURL, BaseURL+"/?_s=data", buildNSFWMgmtPayload(true))
}
