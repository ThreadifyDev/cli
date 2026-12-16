package forwarder

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/ThreadifyDev/cli/otel/internal/mapper"
	"github.com/ThreadifyDev/cli/otel/internal/sdkpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

const (
	defaultRequestTimeout = 15 * time.Second
	closeSessionTimeout   = 2 * time.Second
	maxGRPCMessageBytes   = 2 << 20
	grpcService           = "threadify.v1.ThreadifyService"
	sessionMetadataKey    = "x-threadify-session"
)

// Stats snapshots forwarder runtime counters for the admin /status endpoint.
type Stats struct {
	EngineURL      string `json:"engine_url"`
	Connected      bool   `json:"connected"`
	ReceivedSpans  int64  `json:"received_spans"`
	ForwardedSpans int64  `json:"forwarded_spans"`
	DroppedSpans   int64  `json:"dropped_spans"`
	FailedSpans    int64  `json:"failed_spans"`
	LastError      string `json:"last_error,omitempty"`
}

// EngineForwarder delivers mapped OTel steps to a Threadify Engine over native
// gRPC (threadify.v1.ThreadifyService).
type EngineForwarder struct {
	engineURL string
	apiKey    string
	timeout   time.Duration

	// Optional test hooks for custom TLS roots or gRPC dial options.
	tlsConfig *tls.Config
	dialOpts  []grpc.DialOption

	connMu     sync.Mutex
	channel    *grpc.ClientConn
	pathPrefix string
	sessionID  string
	tokenCache map[string]string
	lastErrMu  sync.RWMutex
	lastErr    string
	connected  atomic.Bool
	received   atomic.Int64
	forwarded  atomic.Int64
	dropped    atomic.Int64
	failed     atomic.Int64
}

// New creates a new EngineForwarder targeting engineURL with apiKey.
func New(engineURL, apiKey string) *EngineForwarder {
	return &EngineForwarder{
		engineURL:  strings.TrimRight(strings.TrimSpace(engineURL), "/"),
		apiKey:     apiKey,
		timeout:    defaultRequestTimeout,
		tokenCache: make(map[string]string),
	}
}

// RecordDropped increments received/dropped counters for locally filtered spans.
func (f *EngineForwarder) RecordDropped(count int) {
	if count <= 0 {
		return
	}
	f.received.Add(int64(count))
	f.dropped.Add(int64(count))
}

// Connect verifies connectivity and authenticates a gRPC session with the
// Engine immediately, recording any failure in Stats().LastError so callers
// (such as `threadify-otel test` or `start` preflight) don't wait for the
// first span to discover a bad URL or API key.
func (f *EngineForwarder) Connect(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	f.connMu.Lock()
	defer f.connMu.Unlock()

	if err := f.ensureConnectedLocked(ctx); err != nil {
		f.setLastError(f.redact(err.Error()))
		return err
	}
	f.setLastError("")
	return nil
}

// ForwardBatch delivers all matched steps in order to the Engine.
func (f *EngineForwarder) ForwardBatch(ctx context.Context, steps []mapper.MappedStep) error {
	if len(steps) == 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	f.received.Add(int64(len(steps)))

	var firstErr error
	for _, st := range steps {
		if err := f.forwardOne(ctx, st); err != nil {
			f.failed.Add(1)
			f.setLastError(f.redact(err.Error()))
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		f.forwarded.Add(1)
	}
	return firstErr
}

// Stats returns a point-in-time snapshot of forwarder health and counters.
func (f *EngineForwarder) Stats() Stats {
	f.lastErrMu.RLock()
	lastErr := f.lastErr
	f.lastErrMu.RUnlock()
	return Stats{
		EngineURL:      f.engineURL,
		Connected:      f.connected.Load(),
		ReceivedSpans:  f.received.Load(),
		ForwardedSpans: f.forwarded.Load(),
		DroppedSpans:   f.dropped.Load(),
		FailedSpans:    f.failed.Load(),
		LastError:      lastErr,
	}
}

// Close releases the Engine RPC session (best-effort) and closes the gRPC channel.
func (f *EngineForwarder) Close() error {
	f.connMu.Lock()
	ch := f.channel
	sid := f.sessionID
	prefix := f.pathPrefix
	f.channel = nil
	f.sessionID = ""
	f.connected.Store(false)
	f.connMu.Unlock()

	if ch == nil {
		return nil
	}
	if sid != "" {
		closeCtx, cancel := context.WithTimeout(context.Background(), closeSessionTimeout)
		closeCtx = metadata.AppendToOutgoingContext(closeCtx, sessionMetadataKey, sid)
		_ = ch.Invoke(closeCtx, grpcMethodPath(prefix, "CloseConnection"), &sdkpb.EmptyRequest{}, &sdkpb.OperationResponse{})
		cancel()
	}
	return ch.Close()
}

func (f *EngineForwarder) forwardOne(ctx context.Context, st mapper.MappedStep) error {
	f.connMu.Lock()
	defer f.connMu.Unlock()

	if err := f.ensureConnectedLocked(ctx); err != nil {
		return err
	}

	threadID, err := f.resolveThreadIDLocked(ctx, st)
	if err != nil {
		return err
	}

	req, err := buildRecordThreadEventRequest(st, threadID)
	if err != nil {
		return fmt.Errorf("record step %q: %w", st.StepName, err)
	}

	resp, err := f.invokeWithReconnectLocked(ctx, "RecordThreadEvent", req)
	if err != nil {
		return fmt.Errorf("record step %q: %w", st.StepName, err)
	}

	if st.CompleteThread {
		f.completeThreadLocked(ctx, threadID, resp)
	}

	f.setLastError("")
	return nil
}

func (f *EngineForwarder) resolveThreadIDLocked(ctx context.Context, st mapper.MappedStep) (string, error) {
	if st.ThreadToken == "" {
		return st.ThreadID, nil
	}
	if cached, ok := f.tokenCache[st.ThreadToken]; ok {
		return cached, nil
	}
	joinResp, err := f.invokeWithReconnectLocked(ctx, "JoinThread", &sdkpb.JoinThreadRequest{
		ThreadToken: st.ThreadToken,
	})
	if err != nil {
		return "", fmt.Errorf("join thread via token: %w", err)
	}
	joinedID := extractStringField(joinResp, "threadId")
	if joinedID == "" {
		return "", fmt.Errorf("join thread returned empty threadId")
	}
	f.tokenCache[st.ThreadToken] = joinedID
	return joinedID, nil
}

func buildRecordThreadEventRequest(st mapper.MappedStep, threadID string) (*sdkpb.RecordThreadEventRequest, error) {
	req := &sdkpb.RecordThreadEventRequest{
		StepName:       st.StepName,
		Type:           "step",
		StartedAt:      st.StartedAt,
		FinishedAt:     st.FinishedAt,
		Context:        st.Context,
		Status:         st.Status,
		ServiceName:    st.ServiceName,
		IdempotencyKey: st.IdempotencyKey,
	}
	if len(st.Refs) > 0 {
		req.Refs = st.Refs
	}
	if st.InvocationID != "" {
		req.InvocationId = st.InvocationID
	}
	if len(st.SubSteps) > 0 {
		subSteps, err := convertSubSteps(st.SubSteps)
		if err != nil {
			return nil, err
		}
		req.SubSteps = subSteps
	}
	if threadID != "" {
		req.ThreadId = threadID
	} else {
		req.ThreadKey = st.ThreadKey
		req.Thread = &sdkpb.ThreadOptions{
			Label:        st.Label,
			RulebookName: st.RulebookName,
			Role:         st.Role,
			Refs:         st.Refs,
			Tags:         st.Tags,
		}
	}
	return req, nil
}

func (f *EngineForwarder) completeThreadLocked(ctx context.Context, threadID string, resp *sdkpb.OperationResponse) {
	resolvedID := threadID
	if resolvedID == "" {
		resolvedID = extractStringField(resp, "threadId")
	}
	if resolvedID == "" {
		return
	}
	_, _ = f.invokeWithReconnectLocked(ctx, "CloseThread", &sdkpb.CloseThreadRequest{
		ThreadId: resolvedID,
		Status:   "completed",
		Reason:   "OTel trace completed",
	})
}

type parsedEngineEndpoint struct {
	target     string
	pathPrefix string
	useTLS     bool
}

func parseEngineURL(raw string) (parsedEngineEndpoint, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return parsedEngineEndpoint{}, fmt.Errorf("engine URL is required")
	}
	if strings.IndexFunc(trimmed, unicode.IsSpace) >= 0 {
		return parsedEngineEndpoint{}, fmt.Errorf("engine URL must not contain whitespace")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return parsedEngineEndpoint{}, fmt.Errorf("invalid engine URL: %w", err)
	}
	if err := validateEngineURL(u, trimmed); err != nil {
		return parsedEngineEndpoint{}, err
	}
	port, err := resolveEnginePort(u)
	if err != nil {
		return parsedEngineEndpoint{}, err
	}

	return parsedEngineEndpoint{
		target:     "dns:///" + net.JoinHostPort(u.Hostname(), port),
		pathPrefix: strings.TrimRight(u.EscapedPath(), "/"),
		useTLS:     u.Scheme == "https",
	}, nil
}

func validateEngineURL(u *url.URL, raw string) error {
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("engine URL scheme must be http or https, got %q", u.Scheme)
	}
	if u.Hostname() == "" {
		return fmt.Errorf("engine URL must include a host")
	}
	if u.User != nil {
		return fmt.Errorf("engine URL must not include user credentials")
	}
	if u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "?") {
		return fmt.Errorf("engine URL must not include a query string")
	}
	if u.Fragment != "" || strings.Contains(raw, "#") {
		return fmt.Errorf("engine URL must not include a fragment")
	}
	return nil
}

func resolveEnginePort(u *url.URL) (string, error) {
	if strings.HasSuffix(u.Host, ":") {
		return "", fmt.Errorf("engine URL has empty port")
	}
	port := u.Port()
	if port != "" {
		p, err := strconv.Atoi(port)
		if err != nil || p < 1 || p > 65535 {
			return "", fmt.Errorf("engine URL has invalid port %q", port)
		}
		return port, nil
	}
	if u.Scheme == "https" {
		return "443", nil
	}
	return "80", nil
}

func grpcMethodPath(prefix, method string) string {
	return prefix + "/" + grpcService + "/" + method
}

func (f *EngineForwarder) dialChannel(ep parsedEngineEndpoint) (*grpc.ClientConn, error) {
	var creds credentials.TransportCredentials
	if ep.useTLS {
		var tlsCfg *tls.Config
		if f.tlsConfig != nil {
			tlsCfg = f.tlsConfig.Clone()
			if tlsCfg.MinVersion == 0 {
				tlsCfg.MinVersion = tls.VersionTLS12
			}
		} else {
			tlsCfg = &tls.Config{MinVersion: tls.VersionTLS12}
		}
		creds = credentials.NewTLS(tlsCfg)
	} else {
		creds = insecure.NewCredentials()
	}

	opts := []grpc.DialOption{
		grpc.WithTransportCredentials(creds),
		grpc.WithDisableRetry(),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallRecvMsgSize(maxGRPCMessageBytes),
			grpc.MaxCallSendMsgSize(maxGRPCMessageBytes),
		),
	}
	if len(f.dialOpts) > 0 {
		opts = append(opts, f.dialOpts...)
	}
	return grpc.NewClient(ep.target, opts...)
}

func (f *EngineForwarder) ensureConnectedLocked(ctx context.Context) error {
	if f.channel != nil && f.sessionID != "" {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	if f.channel == nil {
		ep, err := parseEngineURL(f.engineURL)
		if err != nil {
			f.connected.Store(false)
			return f.redactError(err)
		}
		ch, err := f.dialChannel(ep)
		if err != nil {
			f.connected.Store(false)
			return fmt.Errorf("dial Engine gRPC: %w", f.redactError(err))
		}
		f.channel = ch
		f.pathPrefix = ep.pathPrefix
	}

	callCtx, cancel := f.callContext(ctx, false)
	defer cancel()

	resp := &sdkpb.OperationResponse{}
	err := f.channel.Invoke(callCtx, grpcMethodPath(f.pathPrefix, "Connect"), &sdkpb.ConnectRequest{
		ApiKey:           f.apiKey,
		ServiceName:      "threadify-otel",
		SubscribedEvents: []string{},
	}, resp)
	if err != nil {
		f.resetChannelLocked()
		return fmt.Errorf("authenticate Engine gRPC: %w", f.redactError(err))
	}
	if resp.GetStatus() != "success" {
		f.resetChannelLocked()
		return fmt.Errorf("authenticate Engine gRPC: %w", f.domainRejection("Connect", resp))
	}
	if resp.GetSessionId() == "" {
		f.resetChannelLocked()
		return fmt.Errorf("authenticate Engine gRPC: engine returned empty sessionId")
	}

	f.sessionID = resp.GetSessionId()
	f.connected.Store(true)
	return nil
}

func (f *EngineForwarder) resetChannelLocked() {
	f.connected.Store(false)
	f.sessionID = ""
	if f.channel != nil {
		_ = f.channel.Close()
		f.channel = nil
	}
}

func (f *EngineForwarder) invokeWithReconnectLocked(ctx context.Context, method string, req proto.Message) (*sdkpb.OperationResponse, error) {
	resp, err := f.invokeSessionRPCLocked(ctx, method, req)
	if err == nil {
		return resp, nil
	}
	if ctx.Err() != nil || !isRecoverableGRPCError(err) {
		return nil, f.redactError(err)
	}

	// Recoverable session/transport failure (e.g., idle session expiry or Engine restart).
	// Re-authenticate once and retry the idempotent RPC.
	if status.Code(err) == codes.Unavailable {
		f.resetChannelLocked()
	} else {
		f.sessionID = ""
		f.connected.Store(false)
	}
	if connErr := f.ensureConnectedLocked(ctx); connErr != nil {
		return nil, f.redactError(connErr)
	}

	resp, retryErr := f.invokeSessionRPCLocked(ctx, method, req)
	if retryErr != nil {
		if status.Code(retryErr) == codes.Unavailable {
			f.resetChannelLocked()
		} else if isRecoverableGRPCError(retryErr) {
			f.sessionID = ""
			f.connected.Store(false)
		}
		return nil, f.redactError(retryErr)
	}
	return resp, nil
}

func (f *EngineForwarder) invokeSessionRPCLocked(ctx context.Context, method string, req proto.Message) (*sdkpb.OperationResponse, error) {
	if f.channel == nil || f.sessionID == "" {
		return nil, status.Error(codes.Unavailable, "Engine gRPC session not connected")
	}
	callCtx, cancel := f.callContext(ctx, true)
	defer cancel()

	resp := &sdkpb.OperationResponse{}
	if err := f.channel.Invoke(callCtx, grpcMethodPath(f.pathPrefix, method), req, resp); err != nil {
		return nil, err
	}
	if resp.GetStatus() != "success" {
		return nil, f.domainRejection(method, resp)
	}
	return resp, nil
}

func (f *EngineForwarder) callContext(ctx context.Context, withSession bool) (context.Context, context.CancelFunc) {
	timeout := f.timeout
	if timeout <= 0 {
		timeout = defaultRequestTimeout
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	if withSession && f.sessionID != "" {
		callCtx = metadata.AppendToOutgoingContext(callCtx, sessionMetadataKey, f.sessionID)
	}
	return callCtx, cancel
}

type domainRejectionError struct {
	method  string
	code    string
	message string
}

func (e *domainRejectionError) Error() string {
	msg := strings.TrimSpace(e.message)
	if msg == "" {
		msg = strings.TrimSpace(e.code)
	}
	if msg == "" {
		msg = "unknown error"
	}
	return fmt.Sprintf("engine rejected %s: %s", e.method, msg)
}

func (f *EngineForwarder) domainRejection(method string, resp *sdkpb.OperationResponse) error {
	return &domainRejectionError{
		method:  method,
		code:    f.redact(resp.GetCode()),
		message: f.redact(resp.GetMessage()),
	}
}

func isRecoverableGRPCError(err error) bool {
	if err == nil {
		return false
	}
	code := status.Code(err)
	return code == codes.Unauthenticated || code == codes.Unavailable
}

func (f *EngineForwarder) redact(s string) string {
	if f.apiKey == "" {
		return s
	}
	return strings.ReplaceAll(s, f.apiKey, "[redacted]")
}

func (f *EngineForwarder) redactError(err error) error {
	if err == nil || f.apiKey == "" {
		return err
	}
	if !strings.Contains(err.Error(), f.apiKey) {
		return err
	}
	if s, ok := status.FromError(err); ok {
		redacted := status.Error(s.Code(), f.redact(s.Message()))
		if !strings.Contains(redacted.Error(), f.apiKey) {
			return redacted
		}
	}
	return errors.New(f.redact(err.Error()))
}

func extractStringField(resp *sdkpb.OperationResponse, key string) string {
	if resp == nil || resp.GetData() == nil {
		return ""
	}
	v, ok := resp.GetData().GetFields()[key]
	if !ok || v == nil {
		return ""
	}
	return v.GetStringValue()
}

func convertSubSteps(in []mapper.SubStep) ([]*sdkpb.SubStep, error) {
	if len(in) == 0 {
		return nil, nil
	}
	out := make([]*sdkpb.SubStep, 0, len(in))
	for _, sub := range in {
		payload, err := toProtoStruct(sub.Payload)
		if err != nil {
			return nil, fmt.Errorf("sub-step %q: %w", sub.Name, err)
		}
		out = append(out, &sdkpb.SubStep{
			Name:       sub.Name,
			Status:     sub.Status,
			Payload:    payload,
			RecordedAt: sub.RecordedAt,
		})
	}
	return out, nil
}

func toProtoStruct(m map[string]any) (*structpb.Struct, error) {
	if len(m) == 0 {
		return nil, nil
	}
	if s, err := structpb.NewStruct(m); err == nil {
		return s, nil
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return nil, fmt.Errorf("normalize payload: %w", err)
	}
	var normalized map[string]any
	if err := json.Unmarshal(raw, &normalized); err != nil {
		return nil, fmt.Errorf("normalize payload: %w", err)
	}
	s, err := structpb.NewStruct(normalized)
	if err != nil {
		return nil, fmt.Errorf("encode payload: %w", err)
	}
	return s, nil
}

func (f *EngineForwarder) setLastError(msg string) {
	f.lastErrMu.Lock()
	f.lastErr = msg
	f.lastErrMu.Unlock()
}
