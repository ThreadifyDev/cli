package forwarder

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ThreadifyDev/cli/otel/internal/mapper"
	"github.com/gorilla/websocket"
)

const (
	defaultRequestTimeout = 15 * time.Second
	maxWSMessageBytes     = 16 << 20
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

// EngineForwarder delivers mapped OTel steps to a Threadify Engine over its
// standard WebSocket protocol (/threads).
type EngineForwarder struct {
	engineURL string
	apiKey    string
	timeout   time.Duration

	connMu      sync.Mutex
	conn        *websocket.Conn
	tokenCache  map[string]string
	lastErrMu   sync.RWMutex
	lastErr     string
	connected   atomic.Bool
	received    atomic.Int64
	forwarded   atomic.Int64
	dropped     atomic.Int64
	failed      atomic.Int64
}

// New creates a new EngineForwarder targeting engineURL with apiKey.
func New(engineURL, apiKey string) *EngineForwarder {
	return &EngineForwarder{
		engineURL:  strings.TrimRight(engineURL, "/"),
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

// ForwardBatch delivers all matched steps in order to the Engine.
func (f *EngineForwarder) ForwardBatch(ctx context.Context, steps []mapper.MappedStep) error {
	if len(steps) == 0 {
		return nil
	}
	f.received.Add(int64(len(steps)))

	var firstErr error
	for _, st := range steps {
		if err := f.forwardOne(ctx, st); err != nil {
			f.failed.Add(1)
			f.setLastError(err.Error())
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

// Close terminates any open WebSocket connection cleanly.
func (f *EngineForwarder) Close() error {
	f.connMu.Lock()
	defer f.connMu.Unlock()
	f.connected.Store(false)
	if f.conn != nil {
		err := f.conn.Close()
		f.conn = nil
		return err
	}
	return nil
}

func (f *EngineForwarder) forwardOne(ctx context.Context, st mapper.MappedStep) error {
	f.connMu.Lock()
	defer f.connMu.Unlock()

	if err := f.ensureConnectedLocked(ctx); err != nil {
		return err
	}

	threadID := st.ThreadID
	if st.ThreadToken != "" {
		if cached, ok := f.tokenCache[st.ThreadToken]; ok {
			threadID = cached
		} else {
			joinReply, err := f.exchangeWithReconnectLocked(ctx, map[string]any{
				"action":      "joinThread",
				"threadToken": st.ThreadToken,
			})
			if err != nil {
				return fmt.Errorf("join thread via token: %w", err)
			}
			var jr struct {
				ThreadID string `json:"threadId"`
			}
			if err := json.Unmarshal(joinReply, &jr); err != nil || jr.ThreadID == "" {
				return fmt.Errorf("join thread returned empty threadId")
			}
			f.tokenCache[st.ThreadToken] = jr.ThreadID
			threadID = jr.ThreadID
		}
	}

	msg := map[string]any{
		"action":         "recordThreadEvent",
		"stepName":       st.StepName,
		"type":           "step",
		"startedAt":      st.StartedAt,
		"finishedAt":     st.FinishedAt,
		"context":        st.Context,
		"status":         st.Status,
		"serviceName":    st.ServiceName,
		"idempotencyKey": st.IdempotencyKey,
	}
	if len(st.Refs) > 0 {
		msg["refs"] = st.Refs
	}
	if st.InvocationID != "" {
		msg["invocationId"] = st.InvocationID
	}
	if len(st.SubSteps) > 0 {
		msg["subSteps"] = st.SubSteps
	}

	if threadID != "" {
		msg["threadId"] = threadID
	} else {
		msg["threadKey"] = st.ThreadKey
		msg["thread"] = map[string]any{
			"label":        st.Label,
			"rulebookName": st.RulebookName,
			"role":         st.Role,
			"refs":         st.Refs,
			"tags":         st.Tags,
		}
	}

	raw, err := f.exchangeWithReconnectLocked(ctx, msg)
	if err != nil {
		return fmt.Errorf("record step %q: %w", st.StepName, err)
	}

	if st.CompleteThread {
		resolvedID := threadID
		if resolvedID == "" {
			var rr struct {
				ThreadID string `json:"threadId"`
			}
			_ = json.Unmarshal(raw, &rr)
			resolvedID = rr.ThreadID
		}
		if resolvedID != "" {
			_, _ = f.exchangeWithReconnectLocked(ctx, map[string]any{
				"action":   "threadEnd",
				"threadId": resolvedID,
				"status":   "completed",
				"reason":   "OTel trace completed",
			})
		}
	}

	f.setLastError("")
	return nil
}

func (f *EngineForwarder) ensureConnectedLocked(ctx context.Context) error {
	if f.conn != nil {
		return nil
	}
	wsEndpoint := "ws" + strings.TrimPrefix(f.engineURL, "http") + "/threads"
	dialer := websocket.Dialer{HandshakeTimeout: f.timeout}
	conn, resp, err := dialer.DialContext(ctx, wsEndpoint, nil)
	if err != nil {
		if resp != nil && resp.Body != nil {
			resp.Body.Close()
		}
		f.connected.Store(false)
		return fmt.Errorf("dial Engine WebSocket %s: %w", wsEndpoint, err)
	}
	conn.SetReadLimit(maxWSMessageBytes)
	f.conn = conn

	if _, err := f.exchangeLocked(ctx, map[string]any{
		"action":           "connect",
		"apiKey":           f.apiKey,
		"serviceName":      "threadify-otel",
		"subscribedEvents": []string{},
	}); err != nil {
		_ = f.conn.Close()
		f.conn = nil
		f.connected.Store(false)
		return fmt.Errorf("authenticate Engine WebSocket: %w", err)
	}
	f.connected.Store(true)
	return nil
}

func (f *EngineForwarder) exchangeWithReconnectLocked(ctx context.Context, msg map[string]any) (json.RawMessage, error) {
	reply, err := f.exchangeLocked(ctx, msg)
	if err == nil {
		return reply, nil
	}
	// Reset broken socket and retry once (safe because steps carry deterministic idempotency keys).
	if f.conn != nil {
		_ = f.conn.Close()
		f.conn = nil
	}
	f.connected.Store(false)
	if connErr := f.ensureConnectedLocked(ctx); connErr != nil {
		return nil, err
	}
	return f.exchangeLocked(ctx, msg)
}

func (f *EngineForwarder) exchangeLocked(ctx context.Context, msg map[string]any) (json.RawMessage, error) {
	deadline := time.Now().Add(f.timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = f.conn.SetWriteDeadline(deadline)
	_ = f.conn.SetReadDeadline(deadline)

	if err := f.conn.WriteJSON(msg); err != nil {
		return nil, err
	}
	wantAction, _ := msg["action"].(string)
	for {
		_, data, err := f.conn.ReadMessage()
		if err != nil {
			return nil, err
		}
		var env struct {
			Action  string `json:"action"`
			Status  string `json:"status"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal(data, &env); err != nil {
			return nil, err
		}
		if env.Action == "error" || (env.Action == wantAction && env.Status != "success") {
			return nil, fmt.Errorf("engine rejected %s: %s", wantAction, strings.ReplaceAll(env.Message, f.apiKey, "[redacted]"))
		}
		if env.Action == wantAction {
			return data, nil
		}
	}
}

func (f *EngineForwarder) setLastError(msg string) {
	f.lastErrMu.Lock()
	f.lastErr = msg
	f.lastErrMu.Unlock()
}
