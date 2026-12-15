// Package cli manages an existing Engine without starting server dependencies.
package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

const maxResponse = 16 << 20

type httpError struct {
	Status int
	Body   string
}

func (e *httpError) Error() string {
	return fmt.Sprintf("Engine HTTP %d: %s", e.Status, e.Body)
}

type client struct {
	base, key string
	timeout   time.Duration
}

type clientFlags struct {
	endpoint string
	key      string
	timeout  time.Duration
}

func addClientFlags(fs *flag.FlagSet, cfg *clientFlags) {
	defaultTimeout := cfg.timeout
	if defaultTimeout <= 0 {
		defaultTimeout = 30 * time.Second
	}
	fs.StringVar(&cfg.endpoint, "engine-url", "", "Engine base URL")
	fs.StringVar(&cfg.endpoint, "api-url", "", "Engine base URL")
	fs.StringVar(&cfg.endpoint, "url", "", "Engine base URL")
	fs.StringVar(&cfg.key, "key", "", "API key override (prefer stdin or environment to avoid shell history)")
	fs.DurationVar(&cfg.timeout, "timeout", defaultTimeout, "request timeout")
}

func resolveEndpoint(cfg configuration, endpoint string) string {
	base := cfg.EngineURL
	if env := os.Getenv("THREADIFY_ENGINE_URL"); env != "" {
		base = env
	}
	if env := os.Getenv("THREADIFY_API_URL"); env != "" {
		base = env
	}
	if endpoint != "" {
		base = endpoint
	}
	return base
}

func resolveClientFromConfig(cfg configuration, flags clientFlags) (client, string, error) {
	base := resolveEndpoint(cfg, flags.endpoint)
	if base == "" {
		return client{}, "", fmt.Errorf("set an Engine URL with `threadify config set api-url URL` or `threadify login --api-url URL`")
	}
	var err error
	base, err = engineURL(base)
	if err != nil {
		return client{}, "", err
	}
	keySource := "flag"
	key := flags.key
	if key == "" && base == cfg.EngineURL {
		key = cfg.APIKey
		keySource = "saved_api_key"
		if cfg.CredentialID != "" {
			keySource = "managed_cli_login"
		}
	}
	if key == "" {
		key = os.Getenv("THREADIFY_API_KEY")
		keySource = "THREADIFY_API_KEY"
	}
	if key == "" {
		return client{}, "", fmt.Errorf("set THREADIFY_API_KEY or run `threadify login` / `threadify config set --api-key-stdin` for this Engine")
	}
	return client{base: base, key: key, timeout: flags.timeout}, keySource, nil
}

func resolveClient(flags clientFlags) (client, error) {
	cfg, err := readConfig()
	if err != nil {
		return client{}, err
	}
	c, _, err := resolveClientFromConfig(cfg, flags)
	return c, err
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
		return nil, &httpError{Status: status, Body: redact(string(data), c.key)}
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return json.RawMessage(`{"ok":true}`), nil
	}
	if !json.Valid(data) {
		return nil, fmt.Errorf("Engine returned invalid JSON")
	}
	return data, nil
}

type graphQLError struct {
	Message    string `json:"message"`
	Extensions struct {
		Status int `json:"status"`
	} `json:"extensions"`
}

func (e *graphQLError) Error() string { return "GraphQL: " + e.Message }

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
		Errors []graphQLError  `json:"errors"`
	}
	if err = json.Unmarshal(data, &envelope); err != nil {
		return nil, err
	}
	if len(envelope.Errors) > 0 {
		first := envelope.Errors[0]
		first.Message = redact(first.Message, c.key)
		return nil, &first
	}
	if len(envelope.Data) == 0 {
		return nil, fmt.Errorf("GraphQL response has no data")
	}
	return envelope.Data, nil
}

// Each invocation uses one connection and one operation. Do not retry writes:
// a lost acknowledgement must not create another thread or rulebook.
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
