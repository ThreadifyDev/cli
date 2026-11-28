// Package cli manages an existing Engine without starting server dependencies.
package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

const maxResponse = 16 << 20

type client struct {
	base, key string
	timeout   time.Duration
}

func engineURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("engine URL must be an HTTP(S) base URL without credentials, query or fragment")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func (c client) requestRaw(ctx context.Context, method, path, contentType string, body []byte) (int, http.Header, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("X-API-Key", c.key)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("User-Agent", "threadify")
	h := &http.Client{Timeout: c.timeout, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := h.Do(req)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("Engine request failed: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return resp.StatusCode, resp.Header, nil, err
	}
	if len(data) > maxResponse {
		return resp.StatusCode, resp.Header, nil, fmt.Errorf("Engine response exceeds 16 MiB")
	}
	return resp.StatusCode, resp.Header, data, nil
}

func (c client) request(ctx context.Context, method, path, contentType string, body []byte) (json.RawMessage, error) {
	status, _, data, err := c.requestRaw(ctx, method, path, contentType, body)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("Engine HTTP %d: %s", status, redact(string(data), c.key))
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return json.RawMessage(`{"ok":true}`), nil
	}
	if !json.Valid(data) {
		return nil, fmt.Errorf("Engine returned invalid JSON")
	}
	return data, nil
}

func (c client) graphql(ctx context.Context, query string, variables map[string]any) (json.RawMessage, error) {
	body, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return nil, err
	}
	data, err := c.request(ctx, "POST", "/graphql", "application/json", body)
	if err != nil {
		return nil, err
	}
	var envelope struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err = json.Unmarshal(data, &envelope); err != nil {
		return nil, err
	}
	if len(envelope.Errors) > 0 {
		return nil, fmt.Errorf("GraphQL: %s", redact(envelope.Errors[0].Message, c.key))
	}
	if len(envelope.Data) == 0 {
		return nil, fmt.Errorf("GraphQL response has no data")
	}
	return envelope.Data, nil
}

// Each invocation uses one connection and one operation. Do not retry writes:
// a lost acknowledgement must not create another thread or contract.
func (c client) websocket(ctx context.Context, operation map[string]any) (json.RawMessage, error) {
	endpoint := "ws" + strings.TrimPrefix(c.base, "http") + "/threads"
	dialer := websocket.Dialer{HandshakeTimeout: c.timeout}
	conn, resp, err := dialer.DialContext(ctx, endpoint, nil)
	if err != nil {
		if resp != nil && resp.Body != nil {
			resp.Body.Close()
		}
		return nil, fmt.Errorf("Engine WebSocket: %w", err)
	}
	defer conn.Close()
	conn.SetReadLimit(maxResponse)
	deadline := time.Now().Add(c.timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	conn.SetReadDeadline(deadline)
	conn.SetWriteDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	exchange := func(message map[string]any) (json.RawMessage, error) {
		if err := conn.WriteJSON(message); err != nil {
			return nil, err
		}
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return nil, fmt.Errorf("operation acknowledgement unavailable (outcome may be unknown): %w", err)
			}
			var reply struct {
				Action  string `json:"action"`
				Status  string `json:"status"`
				Message string `json:"message"`
			}
			if err := json.Unmarshal(data, &reply); err != nil {
				return nil, err
			}
			if reply.Action == "error" || (reply.Action == message["action"] && reply.Status != "success") {
				return nil, fmt.Errorf("Engine: %s", redact(reply.Message, c.key))
			}
			if reply.Action == message["action"] {
				return data, nil
			}
		}
	}
	if _, err := exchange(map[string]any{"action": "connect", "apiKey": c.key, "serviceName": "threadify-cli", "subscribedEvents": []string{}}); err != nil {
		return nil, err
	}
	return exchange(operation)
}

func redact(message, key string) string {
	if key == "" {
		return message
	}
	return strings.ReplaceAll(message, key, "[redacted]")
}
