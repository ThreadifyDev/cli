// Package cli manages an existing Engine without starting server dependencies.
package cli

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ThreadifyDev/cli/internal/sdkpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

const (
	maxResponse         = 16 << 20
	maxGRPCMessageBytes = 2 << 20
	closeSessionTimeout = 2 * time.Second
	grpcService         = "threadify.v1.ThreadifyService"
	sessionMetadataKey  = "x-threadify-session"
)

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

var errInvalidEngineURL = errors.New("engine URL must be an HTTP(S) base URL without credentials, query or fragment")

func engineURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errInvalidEngineURL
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

func parseGRPCTarget(raw string) (target, prefix string, creds credentials.TransportCredentials, err error) {
	trimmed := strings.TrimSpace(raw)
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", "", nil, errInvalidEngineURL
	}
	if err := grpcValidateBaseURL(u, trimmed); err != nil {
		return "", "", nil, err
	}
	port, err := grpcValidatePort(u)
	if err != nil {
		return "", "", nil, err
	}
	port, creds = grpcTransportCreds(u.Scheme, port)
	return "dns:///" + net.JoinHostPort(u.Hostname(), port), strings.TrimRight(u.EscapedPath(), "/"), creds, nil
}

func grpcHasDisallowedURLParts(u *url.URL, trimmed string) bool {
	return u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(trimmed, "#")
}

func grpcValidateBaseURL(u *url.URL, trimmed string) error {
	if u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || grpcHasDisallowedURLParts(u, trimmed) {
		return errInvalidEngineURL
	}
	return nil
}

func grpcValidatePort(u *url.URL) (string, error) {
	if strings.HasSuffix(u.Host, ":") {
		return "", fmt.Errorf("engine URL has empty port")
	}
	port := u.Port()
	if port != "" {
		p, convErr := strconv.Atoi(port)
		if convErr != nil || p < 1 || p > 65535 {
			return "", fmt.Errorf("engine URL has invalid port %q", port)
		}
	}
	return port, nil
}

func grpcTransportCreds(scheme, port string) (string, credentials.TransportCredentials) {
	if scheme == "https" {
		if port == "" {
			port = "443"
		}
		return port, credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12})
	}
	if port == "" {
		port = "80"
	}
	return port, insecure.NewCredentials()
}

func grpcMethodPath(prefix, method string) string {
	return prefix + "/" + grpcService + "/" + method
}

func operationErrorMessage(resp *sdkpb.OperationResponse) string {
	if msg := strings.TrimSpace(resp.GetMessage()); msg != "" {
		return msg
	}
	if code := strings.TrimSpace(resp.GetCode()); code != "" {
		return code
	}
	if st := strings.TrimSpace(resp.GetStatus()); st != "" {
		return fmt.Sprintf("status %q", st)
	}
	return "unknown error"
}

func redactError(err error, key string) error {
	if err == nil || key == "" || !strings.Contains(err.Error(), key) {
		return err
	}
	if s, ok := status.FromError(err); ok {
		redacted := status.Error(s.Code(), redact(s.Message(), key))
		if !strings.Contains(redacted.Error(), key) {
			return redacted
		}
	}
	return errors.New(redact(err.Error(), key))
}

// Each invocation uses one gRPC channel, one Engine session, and one operation.
// Do not retry writes: a lost acknowledgement must not create another thread or rulebook.
func (c client) rpc(ctx context.Context, method string, req proto.Message) (json.RawMessage, error) {
	target, prefix, creds, err := parseGRPCTarget(c.base)
	if err != nil {
		return nil, err
	}
	conn, err := grpc.NewClient(target,
		grpc.WithTransportCredentials(creds),
		grpc.WithDisableRetry(),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallRecvMsgSize(maxGRPCMessageBytes),
			grpc.MaxCallSendMsgSize(maxGRPCMessageBytes),
		),
	)
	if err != nil {
		return nil, fmt.Errorf("Engine gRPC: %w", redactError(err, c.key))
	}
	defer conn.Close()

	callCtx := ctx
	if c.timeout > 0 {
		var cancel context.CancelFunc
		callCtx, cancel = context.WithTimeout(ctx, c.timeout)
		defer cancel()
	}

	connectResp := &sdkpb.OperationResponse{}
	if err := conn.Invoke(callCtx, grpcMethodPath(prefix, "Connect"), &sdkpb.ConnectRequest{
		ApiKey:           c.key,
		ServiceName:      "threadify-cli",
		SubscribedEvents: []string{},
	}, connectResp); err != nil {
		return nil, fmt.Errorf("Engine gRPC connect: %w", redactError(err, c.key))
	}
	if connectResp.GetStatus() != "success" {
		return nil, fmt.Errorf("Engine: %s", redact(operationErrorMessage(connectResp), c.key))
	}
	sessionID := connectResp.GetSessionId()
	if sessionID == "" {
		return nil, fmt.Errorf("Engine gRPC connect: server returned empty session ID")
	}
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), closeSessionTimeout)
		defer closeCancel()
		closeCtx = metadata.AppendToOutgoingContext(closeCtx, sessionMetadataKey, sessionID)
		_ = conn.Invoke(closeCtx, grpcMethodPath(prefix, "CloseConnection"), &sdkpb.EmptyRequest{}, &sdkpb.OperationResponse{})
	}()

	opCtx := metadata.AppendToOutgoingContext(callCtx, sessionMetadataKey, sessionID)
	resp := &sdkpb.OperationResponse{}
	if err := conn.Invoke(opCtx, grpcMethodPath(prefix, method), req, resp); err != nil {
		return nil, fmt.Errorf("operation acknowledgement unavailable (outcome may be unknown): %w", redactError(err, c.key))
	}
	if resp.GetStatus() != "success" {
		return nil, fmt.Errorf("Engine: %s", redact(operationErrorMessage(resp), c.key))
	}
	raw, err := json.Marshal(resp.GetData().AsMap())
	if err != nil {
		return nil, fmt.Errorf("encode Engine gRPC response: %w", err)
	}
	return json.RawMessage(raw), nil
}

func redact(message, key string) string {
	if key == "" {
		return message
	}
	return strings.ReplaceAll(message, key, "[redacted]")
}
