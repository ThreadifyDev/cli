package forwarder

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ThreadifyDev/cli/otel/internal/mapper"
	"github.com/ThreadifyDev/cli/otel/internal/sdkpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

type recordedCall struct {
	Method    string
	SessionID string
	Req       proto.Message
}

type fakeEngine struct {
	mu       sync.Mutex
	calls    []recordedCall
	rawPaths []string
	sessions map[string]bool
	seq      atomic.Int64
	apiKey   string

	onConnect           func(ctx context.Context, req *sdkpb.ConnectRequest) (*sdkpb.OperationResponse, error)
	onJoinThread        func(ctx context.Context, req *sdkpb.JoinThreadRequest, sessionID string) (*sdkpb.OperationResponse, error)
	onRecordThreadEvent func(ctx context.Context, req *sdkpb.RecordThreadEventRequest, sessionID string) (*sdkpb.OperationResponse, error)
	onCloseThread       func(ctx context.Context, req *sdkpb.CloseThreadRequest, sessionID string) (*sdkpb.OperationResponse, error)
	onCloseConnection   func(ctx context.Context, req *sdkpb.EmptyRequest, sessionID string) (*sdkpb.OperationResponse, error)
}

func newFakeEngine(apiKey string) *fakeEngine {
	return &fakeEngine{
		apiKey:   apiKey,
		sessions: make(map[string]bool),
	}
}

func (e *fakeEngine) grpcServer() *grpc.Server {
	srv := grpc.NewServer()
	desc := grpc.ServiceDesc{
		ServiceName: grpcService,
		HandlerType: (*any)(nil),
		Methods: []grpc.MethodDesc{
			{
				MethodName: "Connect",
				Handler: func(_ any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
					req := &sdkpb.ConnectRequest{}
					if err := dec(req); err != nil {
						return nil, err
					}
					return e.handleConnect(ctx, req)
				},
			},
			{
				MethodName: "JoinThread",
				Handler: func(_ any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
					req := &sdkpb.JoinThreadRequest{}
					if err := dec(req); err != nil {
						return nil, err
					}
					return e.handleJoinThread(ctx, req)
				},
			},
			{
				MethodName: "RecordThreadEvent",
				Handler: func(_ any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
					req := &sdkpb.RecordThreadEventRequest{}
					if err := dec(req); err != nil {
						return nil, err
					}
					return e.handleRecordThreadEvent(ctx, req)
				},
			},
			{
				MethodName: "CloseThread",
				Handler: func(_ any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
					req := &sdkpb.CloseThreadRequest{}
					if err := dec(req); err != nil {
						return nil, err
					}
					return e.handleCloseThread(ctx, req)
				},
			},
			{
				MethodName: "CloseConnection",
				Handler: func(_ any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
					req := &sdkpb.EmptyRequest{}
					if err := dec(req); err != nil {
						return nil, err
					}
					return e.handleCloseConnection(ctx, req)
				},
			},
		},
	}
	srv.RegisterService(&desc, e)
	return srv
}

func startH2CEngine(t *testing.T, eng *fakeEngine, prefix string) string {
	t.Helper()
	gs := eng.grpcServer()
	var handler http.Handler = gs
	if prefix != "" {
		handler = http.StripPrefix(prefix, gs)
	}
	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		eng.recordRawPath(r.URL.Path)
		handler.ServeHTTP(w, r)
	})

	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)

	httpSrv := &http.Server{
		Handler:   wrapped,
		Protocols: protocols,
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen h2c: %v", err)
	}
	go func() { _ = httpSrv.Serve(ln) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(ctx)
		gs.Stop()
		_ = ln.Close()
	})
	return "http://" + ln.Addr().String() + prefix
}

func startTLSEngine(t *testing.T, eng *fakeEngine, prefix string) (string, *tls.Config) {
	t.Helper()
	gs := eng.grpcServer()
	var handler http.Handler = gs
	if prefix != "" {
		handler = http.StripPrefix(prefix, gs)
	}
	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		eng.recordRawPath(r.URL.Path)
		handler.ServeHTTP(w, r)
	})

	srv := httptest.NewUnstartedServer(wrapped)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(func() {
		srv.Close()
		gs.Stop()
	})

	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	tlsCfg := &tls.Config{
		RootCAs:    pool,
		MinVersion: tls.VersionTLS12,
	}
	return srv.URL + prefix, tlsCfg
}

func incomingSessionID(ctx context.Context) string {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return ""
	}
	vals := md.Get(sessionMetadataKey)
	if len(vals) == 0 {
		return ""
	}
	return vals[0]
}

func (e *fakeEngine) recordCall(method, sid string, req proto.Message) {
	e.mu.Lock()
	e.calls = append(e.calls, recordedCall{
		Method:    method,
		SessionID: sid,
		Req:       proto.Clone(req),
	})
	e.mu.Unlock()
}

func (e *fakeEngine) recordRawPath(p string) {
	e.mu.Lock()
	e.rawPaths = append(e.rawPaths, p)
	e.mu.Unlock()
}

func (e *fakeEngine) snapshotCalls() []recordedCall {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]recordedCall, len(e.calls))
	copy(out, e.calls)
	return out
}

func (e *fakeEngine) snapshotRawPaths() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]string, len(e.rawPaths))
	copy(out, e.rawPaths)
	return out
}

func (e *fakeEngine) countMethod(method string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, c := range e.calls {
		if c.Method == method {
			n++
		}
	}
	return n
}

func (e *fakeEngine) expireAllSessions() {
	e.mu.Lock()
	e.sessions = make(map[string]bool)
	e.mu.Unlock()
}

func (e *fakeEngine) activeSessions() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.sessions)
}

func (e *fakeEngine) validateSession(ctx context.Context) (string, error) {
	sid := incomingSessionID(ctx)
	e.mu.Lock()
	ok := sid != "" && e.sessions[sid]
	e.mu.Unlock()
	if !ok {
		return sid, status.Error(codes.Unauthenticated, "RPC session missing or expired")
	}
	return sid, nil
}

func mustStruct(t *testing.T, m map[string]any) *structpb.Struct {
	t.Helper()
	s, err := structpb.NewStruct(m)
	if err != nil {
		t.Fatalf("structpb.NewStruct: %v", err)
	}
	return s
}

func structOrPanic(m map[string]any) *structpb.Struct {
	s, err := structpb.NewStruct(m)
	if err != nil {
		panic(err)
	}
	return s
}

func (e *fakeEngine) handleConnect(ctx context.Context, req *sdkpb.ConnectRequest) (*sdkpb.OperationResponse, error) {
	e.recordCall("Connect", "", req)
	e.mu.Lock()
	hook := e.onConnect
	e.mu.Unlock()
	if hook != nil {
		return hook(ctx, req)
	}
	if req.GetApiKey() == "" {
		return nil, status.Error(codes.Unauthenticated, "provide a service API key")
	}
	if req.GetApiKey() != e.apiKey {
		return &sdkpb.OperationResponse{
			Status:  "error",
			Code:    "unauthorized",
			Message: "invalid API key: " + req.GetApiKey(),
		}, nil
	}
	sid := fmt.Sprintf("sess-%d", e.seq.Add(1))
	e.mu.Lock()
	e.sessions[sid] = true
	e.mu.Unlock()
	return &sdkpb.OperationResponse{
		Status:    "success",
		SessionId: sid,
		Data:      structOrPanic(map[string]any{"action": "connect", "status": "success", "sessionId": sid}),
	}, nil
}

func (e *fakeEngine) handleJoinThread(ctx context.Context, req *sdkpb.JoinThreadRequest) (*sdkpb.OperationResponse, error) {
	sid, err := e.validateSession(ctx)
	e.recordCall("JoinThread", sid, req)
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	hook := e.onJoinThread
	e.mu.Unlock()
	if hook != nil {
		return hook(ctx, req, sid)
	}
	return &sdkpb.OperationResponse{
		Status: "success",
		Data: structOrPanic(map[string]any{
			"action":   "joinThread",
			"status":   "success",
			"threadId": "thr-joined-" + req.GetThreadToken(),
		}),
	}, nil
}

func (e *fakeEngine) handleRecordThreadEvent(ctx context.Context, req *sdkpb.RecordThreadEventRequest) (*sdkpb.OperationResponse, error) {
	sid, err := e.validateSession(ctx)
	e.recordCall("RecordThreadEvent", sid, req)
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	hook := e.onRecordThreadEvent
	e.mu.Unlock()
	if hook != nil {
		return hook(ctx, req, sid)
	}
	tid := req.GetThreadId()
	if tid == "" {
		tid = "thr-created-1"
	}
	return &sdkpb.OperationResponse{
		Status: "success",
		Data: structOrPanic(map[string]any{
			"action":   "recordThreadEvent",
			"status":   "success",
			"threadId": tid,
			"stepId":   "step-1",
		}),
	}, nil
}

func (e *fakeEngine) handleCloseThread(ctx context.Context, req *sdkpb.CloseThreadRequest) (*sdkpb.OperationResponse, error) {
	sid, err := e.validateSession(ctx)
	e.recordCall("CloseThread", sid, req)
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	hook := e.onCloseThread
	e.mu.Unlock()
	if hook != nil {
		return hook(ctx, req, sid)
	}
	return &sdkpb.OperationResponse{
		Status: "success",
		Data: structOrPanic(map[string]any{
			"action":       "threadEnd",
			"status":       "success",
			"threadStatus": req.GetStatus(),
		}),
	}, nil
}

func (e *fakeEngine) handleCloseConnection(ctx context.Context, req *sdkpb.EmptyRequest) (*sdkpb.OperationResponse, error) {
	sid, err := e.validateSession(ctx)
	e.recordCall("CloseConnection", sid, req)
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	delete(e.sessions, sid)
	hook := e.onCloseConnection
	e.mu.Unlock()
	if hook != nil {
		return hook(ctx, req, sid)
	}
	return &sdkpb.OperationResponse{
		Status: "success",
		Data:   structOrPanic(map[string]any{"action": "closeConnection", "status": "success"}),
	}, nil
}

func TestForwarderHTTPDirectConnectRecordCloseThreadAndCloseConnection(t *testing.T) {
	const apiKey = "sk_live_direct_secret"
	eng := newFakeEngine(apiKey)
	baseURL := startH2CEngine(t, eng, "")

	fwd := New(baseURL, apiKey)

	type nestedMeta struct {
		Attempt int    `json:"attempt"`
		Region  string `json:"region"`
	}
	step := mapper.MappedStep{
		TraceID:        "trace-1",
		SpanID:         "span-1",
		ThreadKey:      "order:991",
		Label:          "POST /checkout",
		RulebookName:   "checkout-flow",
		Role:           "owner",
		Tags:           []string{"prod", "payments"},
		Refs:           map[string]string{"order_id": "991", "otel_trace_id": "trace-1"},
		StepName:       "charge_card",
		Status:         "success",
		ServiceName:    "checkout-svc",
		IdempotencyKey: "otel:trace-1:span-1",
		InvocationID:   "inv-42",
		StartedAt:      "2026-12-16T10:00:00Z",
		FinishedAt:     "2026-12-16T10:00:01Z",
		Context:        map[string]string{"currency": "USD", "amount": "4999"},
		SubSteps: []mapper.SubStep{
			{
				Name:       "gateway_call",
				Status:     "success",
				RecordedAt: "2026-12-16T10:00:00.5Z",
				Payload: map[string]any{
					"ok":     true,
					"count":  int64(3),
					"codes":  []string{"A1", "B2"},
					"scores": map[string]int{"risk": 12},
					"byte":   uint8(7),
					"meta":   nestedMeta{Attempt: 2, Region: "us-east"},
				},
			},
			{
				Name:       "empty_event",
				Status:     "success",
				RecordedAt: "2026-12-16T10:00:00.7Z",
			},
		},
		CompleteThread: true,
	}

	if err := fwd.ForwardBatch(context.Background(), []mapper.MappedStep{step}); err != nil {
		t.Fatalf("ForwardBatch failed: %v", err)
	}
	fwd.RecordDropped(4)

	st := fwd.Stats()
	if !st.Connected {
		t.Fatalf("expected Connected=true, got false")
	}
	if st.EngineURL != baseURL {
		t.Fatalf("EngineURL = %q, want %q", st.EngineURL, baseURL)
	}
	if st.ReceivedSpans != 5 || st.ForwardedSpans != 1 || st.DroppedSpans != 4 || st.FailedSpans != 0 || st.LastError != "" {
		t.Fatalf("unexpected stats: %+v", st)
	}

	if err := fwd.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if err := fwd.Close(); err != nil {
		t.Fatalf("second Close failed: %v", err)
	}
	if fwd.Stats().Connected {
		t.Fatalf("expected Connected=false after Close")
	}
	if eng.activeSessions() != 0 {
		t.Fatalf("expected 0 active sessions after CloseConnection, got %d", eng.activeSessions())
	}

	calls := eng.snapshotCalls()
	if len(calls) != 4 {
		t.Fatalf("expected 4 RPC calls (Connect, RecordThreadEvent, CloseThread, CloseConnection), got %d: %+v", len(calls), calls)
	}

	// 1. Connect
	if calls[0].Method != "Connect" {
		t.Fatalf("call[0] = %s, want Connect", calls[0].Method)
	}
	connReq := calls[0].Req.(*sdkpb.ConnectRequest)
	if connReq.GetApiKey() != apiKey || connReq.GetServiceName() != "threadify-otel" || len(connReq.GetSubscribedEvents()) != 0 {
		t.Fatalf("unexpected ConnectRequest: %+v", connReq)
	}

	// 2. RecordThreadEvent
	if calls[1].Method != "RecordThreadEvent" || calls[1].SessionID != "sess-1" {
		t.Fatalf("call[1] = (%s, sid=%q), want (RecordThreadEvent, sess-1)", calls[1].Method, calls[1].SessionID)
	}
	recReq := calls[1].Req.(*sdkpb.RecordThreadEventRequest)
	if recReq.GetThreadId() != "" || recReq.GetThreadKey() != "order:991" {
		t.Fatalf("unexpected thread target: id=%q key=%q", recReq.GetThreadId(), recReq.GetThreadKey())
	}
	if recReq.GetStepName() != "charge_card" || recReq.GetType() != "step" || recReq.GetStatus() != "success" {
		t.Fatalf("unexpected step fields: %+v", recReq)
	}
	if recReq.GetServiceName() != "checkout-svc" || recReq.GetIdempotencyKey() != "otel:trace-1:span-1" || recReq.GetInvocationId() != "inv-42" {
		t.Fatalf("unexpected metadata fields: %+v", recReq)
	}
	if recReq.GetStartedAt() != "2026-12-16T10:00:00Z" || recReq.GetFinishedAt() != "2026-12-16T10:00:01Z" {
		t.Fatalf("unexpected timestamps: %q -> %q", recReq.GetStartedAt(), recReq.GetFinishedAt())
	}
	if recReq.GetContext()["currency"] != "USD" || recReq.GetContext()["amount"] != "4999" {
		t.Fatalf("unexpected context: %+v", recReq.GetContext())
	}
	if recReq.GetRefs()["order_id"] != "991" || recReq.GetRefs()["otel_trace_id"] != "trace-1" {
		t.Fatalf("unexpected refs: %+v", recReq.GetRefs())
	}
	opts := recReq.GetThread()
	if opts == nil || opts.GetLabel() != "POST /checkout" || opts.GetRulebookName() != "checkout-flow" || opts.GetRole() != "owner" {
		t.Fatalf("unexpected ThreadOptions: %+v", opts)
	}
	if len(opts.GetTags()) != 2 || opts.GetTags()[0] != "prod" || opts.GetTags()[1] != "payments" {
		t.Fatalf("unexpected ThreadOptions.Tags: %+v", opts.GetTags())
	}
	if opts.GetRefs()["order_id"] != "991" {
		t.Fatalf("unexpected ThreadOptions.Refs: %+v", opts.GetRefs())
	}
	if len(recReq.GetSubSteps()) != 2 {
		t.Fatalf("expected 2 sub-steps, got %d", len(recReq.GetSubSteps()))
	}
	sub0 := recReq.GetSubSteps()[0]
	if sub0.GetName() != "gateway_call" || sub0.GetStatus() != "success" || sub0.GetRecordedAt() != "2026-12-16T10:00:00.5Z" {
		t.Fatalf("unexpected sub0: %+v", sub0)
	}
	payloadMap := sub0.GetPayload().AsMap()
	if payloadMap["ok"] != true || payloadMap["count"] != float64(3) || payloadMap["byte"] != float64(7) {
		t.Fatalf("unexpected sub0 payload scalars: %+v", payloadMap)
	}
	codesSlice, ok := payloadMap["codes"].([]any)
	if !ok || len(codesSlice) != 2 || codesSlice[0] != "A1" || codesSlice[1] != "B2" {
		t.Fatalf("unexpected sub0 payload codes: %#v", payloadMap["codes"])
	}
	scoresMap, ok := payloadMap["scores"].(map[string]any)
	if !ok || scoresMap["risk"] != float64(12) {
		t.Fatalf("unexpected sub0 payload scores: %#v", payloadMap["scores"])
	}
	metaMap, ok := payloadMap["meta"].(map[string]any)
	if !ok || metaMap["attempt"] != float64(2) || metaMap["region"] != "us-east" {
		t.Fatalf("unexpected sub0 payload meta: %#v", payloadMap["meta"])
	}
	if recReq.GetSubSteps()[1].GetPayload() != nil {
		t.Fatalf("expected nil payload on empty_event sub-step, got %+v", recReq.GetSubSteps()[1].GetPayload())
	}

	// 3. CloseThread
	if calls[2].Method != "CloseThread" || calls[2].SessionID != "sess-1" {
		t.Fatalf("call[2] = (%s, sid=%q), want (CloseThread, sess-1)", calls[2].Method, calls[2].SessionID)
	}
	closeThreadReq := calls[2].Req.(*sdkpb.CloseThreadRequest)
	if closeThreadReq.GetThreadId() != "thr-created-1" || closeThreadReq.GetStatus() != "completed" || closeThreadReq.GetReason() != "OTel trace completed" {
		t.Fatalf("unexpected CloseThreadRequest: %+v", closeThreadReq)
	}

	// 4. CloseConnection
	if calls[3].Method != "CloseConnection" || calls[3].SessionID != "sess-1" {
		t.Fatalf("call[3] = (%s, sid=%q), want (CloseConnection, sess-1)", calls[3].Method, calls[3].SessionID)
	}
}

func TestForwarderHTTPSTLSWithProxyPrefix(t *testing.T) {
	const apiKey = "sk_live_tls_proxy"
	eng := newFakeEngine(apiKey)
	baseURL, tlsCfg := startTLSEngine(t, eng, "/proxy/threadify")

	// Trailing slash should be trimmed cleanly.
	fwd := New(baseURL+"/", apiKey)
	fwd.tlsConfig = tlsCfg

	step := mapper.MappedStep{
		ThreadKey:   "order:tls-1",
		StepName:    "tls_step",
		Status:      "success",
		ServiceName: "billing",
	}
	if err := fwd.ForwardBatch(context.Background(), []mapper.MappedStep{step}); err != nil {
		t.Fatalf("TLS ForwardBatch failed: %v", err)
	}
	if !fwd.Stats().Connected || fwd.Stats().ForwardedSpans != 1 {
		t.Fatalf("unexpected stats: %+v", fwd.Stats())
	}
	if err := fwd.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	paths := eng.snapshotRawPaths()
	wantPaths := []string{
		"/proxy/threadify/threadify.v1.ThreadifyService/Connect",
		"/proxy/threadify/threadify.v1.ThreadifyService/RecordThreadEvent",
		"/proxy/threadify/threadify.v1.ThreadifyService/CloseConnection",
	}
	if len(paths) != len(wantPaths) {
		t.Fatalf("raw paths = %v, want %v", paths, wantPaths)
	}
	for i, want := range wantPaths {
		if paths[i] != want {
			t.Fatalf("raw path[%d] = %q, want %q", i, paths[i], want)
		}
	}
}

func TestForwarderJoinThreadAndTokenCache(t *testing.T) {
	const apiKey = "sk_live_join_cache"
	eng := newFakeEngine(apiKey)
	baseURL := startH2CEngine(t, eng, "")

	fwd := New(baseURL, apiKey)
	t.Cleanup(func() { _ = fwd.Close() })

	steps := []mapper.MappedStep{
		{
			ThreadToken: "invite-tok-1",
			StepName:    "step_one",
			Status:      "success",
			ServiceName: "partner-svc",
		},
		{
			ThreadToken: "invite-tok-1",
			StepName:    "step_two",
			Status:      "success",
			ServiceName: "partner-svc",
		},
	}
	if err := fwd.ForwardBatch(context.Background(), steps); err != nil {
		t.Fatalf("ForwardBatch failed: %v", err)
	}

	if eng.countMethod("JoinThread") != 1 {
		t.Fatalf("JoinThread count = %d, want 1 (tokenCache should be reused)", eng.countMethod("JoinThread"))
	}
	if eng.countMethod("RecordThreadEvent") != 2 {
		t.Fatalf("RecordThreadEvent count = %d, want 2", eng.countMethod("RecordThreadEvent"))
	}

	for _, c := range eng.snapshotCalls() {
		if c.Method == "RecordThreadEvent" {
			req := c.Req.(*sdkpb.RecordThreadEventRequest)
			if req.GetThreadId() != "thr-joined-invite-tok-1" {
				t.Fatalf("ThreadId = %q, want thr-joined-invite-tok-1", req.GetThreadId())
			}
			if req.GetThreadKey() != "" || req.GetThread() != nil {
				t.Fatalf("expected ThreadKey and Thread to be omitted when ThreadId is set: key=%q thread=%+v", req.GetThreadKey(), req.GetThread())
			}
		}
	}

	// Empty threadId returned by JoinThread must fail and not populate cache.
	eng.mu.Lock()
	eng.onJoinThread = func(_ context.Context, _ *sdkpb.JoinThreadRequest, _ string) (*sdkpb.OperationResponse, error) {
		return &sdkpb.OperationResponse{
			Status: "success",
			Data:   mustStruct(t, map[string]any{"action": "joinThread", "status": "success"}),
		}, nil
	}
	eng.mu.Unlock()

	err := fwd.ForwardBatch(context.Background(), []mapper.MappedStep{
		{ThreadToken: "empty-id-tok", StepName: "bad_join", Status: "success"},
	})
	if err == nil || !strings.Contains(err.Error(), "empty threadId") {
		t.Fatalf("expected empty threadId error, got %v", err)
	}
	if _, cached := fwd.tokenCache["empty-id-tok"]; cached {
		t.Fatalf("empty threadId token should not be cached")
	}
}

func TestForwarderReconnectOnUnauthenticated(t *testing.T) {
	const apiKey = "sk_live_reauth"
	eng := newFakeEngine(apiKey)
	baseURL := startH2CEngine(t, eng, "")

	fwd := New(baseURL, apiKey)
	t.Cleanup(func() { _ = fwd.Close() })

	step1 := mapper.MappedStep{ThreadKey: "k1", StepName: "s1", Status: "success"}
	if err := fwd.ForwardBatch(context.Background(), []mapper.MappedStep{step1}); err != nil {
		t.Fatalf("step1 failed: %v", err)
	}

	// Simulate Engine 60s idle session reaper expiring sess-1.
	eng.expireAllSessions()

	step2 := mapper.MappedStep{ThreadKey: "k2", StepName: "s2", Status: "success"}
	if err := fwd.ForwardBatch(context.Background(), []mapper.MappedStep{step2}); err != nil {
		t.Fatalf("step2 after session expiry should succeed via reconnect, got: %v", err)
	}

	st := fwd.Stats()
	if !st.Connected || st.ForwardedSpans != 2 || st.FailedSpans != 0 {
		t.Fatalf("unexpected stats after Unauthenticated recovery: %+v", st)
	}
	if eng.countMethod("Connect") != 2 {
		t.Fatalf("Connect count = %d, want 2", eng.countMethod("Connect"))
	}
	if eng.countMethod("RecordThreadEvent") != 3 {
		t.Fatalf("RecordThreadEvent count = %d, want 3 (step1 + expired attempt + retried step2)", eng.countMethod("RecordThreadEvent"))
	}

	// Verify the final RecordThreadEvent used the new session ID sess-2.
	calls := eng.snapshotCalls()
	last := calls[len(calls)-1]
	if last.Method != "RecordThreadEvent" || last.SessionID != "sess-2" {
		t.Fatalf("last call = (%s, sid=%q), want (RecordThreadEvent, sess-2)", last.Method, last.SessionID)
	}

	// Persistent Unauthenticated must retry at most once and leave Connected=false.
	eng.mu.Lock()
	eng.onRecordThreadEvent = func(_ context.Context, _ *sdkpb.RecordThreadEventRequest, _ string) (*sdkpb.OperationResponse, error) {
		return nil, status.Error(codes.Unauthenticated, "still expired for "+apiKey)
	}
	eng.mu.Unlock()

	err := fwd.ForwardBatch(context.Background(), []mapper.MappedStep{{ThreadKey: "k3", StepName: "s3", Status: "success"}})
	if err == nil {
		t.Fatalf("expected error on persistent Unauthenticated")
	}
	if strings.Contains(err.Error(), apiKey) {
		t.Fatalf("apiKey leaked in error: %v", err)
	}
	if eng.countMethod("Connect") != 3 {
		t.Fatalf("Connect count = %d, want 3 (only one reconnect attempt)", eng.countMethod("Connect"))
	}
	if fwd.Stats().Connected {
		t.Fatalf("expected Connected=false after failed retry")
	}
}

func TestForwarderReconnectOnUnavailable(t *testing.T) {
	const apiKey = "sk_live_unavail"
	eng := newFakeEngine(apiKey)
	baseURL := startH2CEngine(t, eng, "")

	fwd := New(baseURL, apiKey)
	t.Cleanup(func() { _ = fwd.Close() })

	if err := fwd.ForwardBatch(context.Background(), []mapper.MappedStep{{ThreadKey: "k1", StepName: "s1", Status: "success"}}); err != nil {
		t.Fatalf("initial step failed: %v", err)
	}

	var failedOnce atomic.Bool
	eng.mu.Lock()
	eng.onRecordThreadEvent = func(_ context.Context, req *sdkpb.RecordThreadEventRequest, _ string) (*sdkpb.OperationResponse, error) {
		if failedOnce.CompareAndSwap(false, true) {
			return nil, status.Error(codes.Unavailable, "engine restarting")
		}
		return &sdkpb.OperationResponse{
			Status: "success",
			Data:   structOrPanic(map[string]any{"action": "recordThreadEvent", "status": "success", "threadId": "thr-2"}),
		}, nil
	}
	eng.mu.Unlock()

	if err := fwd.ForwardBatch(context.Background(), []mapper.MappedStep{{ThreadKey: "k2", StepName: "s2", Status: "success"}}); err != nil {
		t.Fatalf("step2 after transient Unavailable should succeed via reconnect, got: %v", err)
	}

	st := fwd.Stats()
	if !st.Connected || st.ForwardedSpans != 2 || st.FailedSpans != 0 {
		t.Fatalf("unexpected stats after Unavailable recovery: %+v", st)
	}
	if eng.countMethod("Connect") != 2 {
		t.Fatalf("Connect count = %d, want 2", eng.countMethod("Connect"))
	}
	if eng.countMethod("RecordThreadEvent") != 3 {
		t.Fatalf("RecordThreadEvent count = %d, want 3", eng.countMethod("RecordThreadEvent"))
	}

	// Cancelled caller context must NOT trigger reconnect/retry.
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := fwd.ForwardBatch(cancelledCtx, []mapper.MappedStep{{ThreadKey: "k3", StepName: "s3", Status: "success"}}); err == nil {
		t.Fatalf("expected error on cancelled context")
	}
	if eng.countMethod("Connect") != 2 {
		t.Fatalf("Connect count changed on cancelled context: got %d, want 2", eng.countMethod("Connect"))
	}
}

func TestForwarderDomainRejectionAndNonRecoverableErrorsDoNotRetry(t *testing.T) {
	const apiKey = "sk_live_domain_secret_987"
	eng := newFakeEngine(apiKey)
	baseURL := startH2CEngine(t, eng, "")

	fwd := New(baseURL, apiKey)
	t.Cleanup(func() { _ = fwd.Close() })

	// Establish initial healthy session.
	if err := fwd.ForwardBatch(context.Background(), []mapper.MappedStep{{ThreadKey: "k1", StepName: "ok_step", Status: "success"}}); err != nil {
		t.Fatalf("initial step failed: %v", err)
	}

	// Domain rejection: gRPC OK with Status="error" echoing apiKey.
	eng.mu.Lock()
	eng.onRecordThreadEvent = func(_ context.Context, _ *sdkpb.RecordThreadEventRequest, _ string) (*sdkpb.OperationResponse, error) {
		return &sdkpb.OperationResponse{
			Status:  "error",
			Code:    "invalid_step",
			Message: "step rejected for key " + apiKey,
		}, nil
	}
	eng.mu.Unlock()

	err := fwd.ForwardBatch(context.Background(), []mapper.MappedStep{{ThreadKey: "k2", StepName: "bad_step", Status: "success"}})
	if err == nil {
		t.Fatalf("expected domain rejection error")
	}
	if strings.Contains(err.Error(), apiKey) {
		t.Fatalf("returned error leaked apiKey: %q", err.Error())
	}
	if !strings.Contains(err.Error(), "[redacted]") {
		t.Fatalf("expected [redacted] in error, got: %q", err.Error())
	}

	st := fwd.Stats()
	if !st.Connected {
		t.Fatalf("domain rejection must preserve Connected=true")
	}
	if st.FailedSpans != 1 || st.ForwardedSpans != 1 {
		t.Fatalf("unexpected stats after domain rejection: %+v", st)
	}
	if strings.Contains(st.LastError, apiKey) || !strings.Contains(st.LastError, "[redacted]") {
		t.Fatalf("LastError must redact apiKey, got: %q", st.LastError)
	}
	if eng.countMethod("Connect") != 1 {
		t.Fatalf("Connect count = %d, want 1 (no reconnect on domain rejection)", eng.countMethod("Connect"))
	}
	if eng.countMethod("RecordThreadEvent") != 2 {
		t.Fatalf("RecordThreadEvent count = %d, want 2 (no retry on domain rejection)", eng.countMethod("RecordThreadEvent"))
	}

	// Non-recoverable gRPC errors must also neither retry nor tear down session.
	nonRecoverable := []codes.Code{
		codes.InvalidArgument,
		codes.PermissionDenied,
		codes.ResourceExhausted,
		codes.DeadlineExceeded,
	}
	expectedRecCalls := 2
	expectedFailed := int64(1)
	for _, code := range nonRecoverable {
		eng.mu.Lock()
		eng.onRecordThreadEvent = func(_ context.Context, _ *sdkpb.RecordThreadEventRequest, _ string) (*sdkpb.OperationResponse, error) {
			return nil, status.Errorf(code, "denied %s", apiKey)
		}
		eng.mu.Unlock()

		err := fwd.ForwardBatch(context.Background(), []mapper.MappedStep{{ThreadKey: "k-err", StepName: "err_step", Status: "success"}})
		expectedRecCalls++
		expectedFailed++
		if err == nil {
			t.Fatalf("expected error for code %v", code)
		}
		if strings.Contains(err.Error(), apiKey) {
			t.Fatalf("code %v leaked apiKey in error: %q", code, err.Error())
		}
		st = fwd.Stats()
		if !st.Connected {
			t.Fatalf("code %v must preserve Connected=true", code)
		}
		if st.FailedSpans != expectedFailed {
			t.Fatalf("code %v FailedSpans = %d, want %d", code, st.FailedSpans, expectedFailed)
		}
		if strings.Contains(st.LastError, apiKey) {
			t.Fatalf("code %v leaked apiKey in LastError: %q", code, st.LastError)
		}
		if eng.countMethod("Connect") != 1 {
			t.Fatalf("code %v triggered reconnect: Connect count = %d", code, eng.countMethod("Connect"))
		}
		if eng.countMethod("RecordThreadEvent") != expectedRecCalls {
			t.Fatalf("code %v triggered retry: RecordThreadEvent count = %d, want %d", code, eng.countMethod("RecordThreadEvent"), expectedRecCalls)
		}
	}

	// Next valid step reuses the still-open session and clears LastError.
	eng.mu.Lock()
	eng.onRecordThreadEvent = nil
	eng.mu.Unlock()

	if err := fwd.ForwardBatch(context.Background(), []mapper.MappedStep{{ThreadKey: "k3", StepName: "recovered", Status: "success"}}); err != nil {
		t.Fatalf("subsequent step on preserved session failed: %v", err)
	}
	if eng.countMethod("Connect") != 1 {
		t.Fatalf("Connect count = %d, want 1", eng.countMethod("Connect"))
	}
	if fwd.Stats().LastError != "" {
		t.Fatalf("expected LastError to be cleared after success, got %q", fwd.Stats().LastError)
	}
}

func TestForwarderConnectFailuresAndRedaction(t *testing.T) {
	t.Run("OperationResponseError", func(t *testing.T) {
		const badKey = "sk_live_wrong_key_123"
		eng := newFakeEngine("sk_live_expected")
		baseURL := startH2CEngine(t, eng, "")

		fwd := New(baseURL, badKey)
		t.Cleanup(func() { _ = fwd.Close() })

		err := fwd.ForwardBatch(context.Background(), []mapper.MappedStep{{ThreadKey: "k1", StepName: "s1", Status: "success"}})
		if err == nil {
			t.Fatalf("expected Connect error")
		}
		if strings.Contains(err.Error(), badKey) || !strings.Contains(err.Error(), "[redacted]") {
			t.Fatalf("expected redacted Connect error, got: %q", err.Error())
		}
		st := fwd.Stats()
		if st.Connected || st.FailedSpans != 1 {
			t.Fatalf("unexpected stats: %+v", st)
		}
		if strings.Contains(st.LastError, badKey) || !strings.Contains(st.LastError, "[redacted]") {
			t.Fatalf("expected redacted LastError, got: %q", st.LastError)
		}
	})

	t.Run("GRPCUnauthenticated", func(t *testing.T) {
		const key = "sk_live_unauth_echo"
		eng := newFakeEngine(key)
		eng.onConnect = func(_ context.Context, req *sdkpb.ConnectRequest) (*sdkpb.OperationResponse, error) {
			return nil, status.Errorf(codes.Unauthenticated, "malformed credential %s", req.GetApiKey())
		}
		baseURL := startH2CEngine(t, eng, "")

		fwd := New(baseURL, key)
		t.Cleanup(func() { _ = fwd.Close() })

		err := fwd.ForwardBatch(context.Background(), []mapper.MappedStep{{ThreadKey: "k1", StepName: "s1", Status: "success"}})
		if err == nil {
			t.Fatalf("expected Connect gRPC Unauthenticated error")
		}
		if strings.Contains(err.Error(), key) || !strings.Contains(err.Error(), "[redacted]") {
			t.Fatalf("expected redacted gRPC Unauthenticated error, got: %q", err.Error())
		}
		st := fwd.Stats()
		if st.Connected || st.FailedSpans != 1 {
			t.Fatalf("unexpected stats: %+v", st)
		}
		if strings.Contains(st.LastError, key) {
			t.Fatalf("LastError leaked apiKey: %q", st.LastError)
		}
	})

	t.Run("EmptySessionID", func(t *testing.T) {
		const key = "sk_live_empty_sid"
		eng := newFakeEngine(key)
		eng.onConnect = func(_ context.Context, _ *sdkpb.ConnectRequest) (*sdkpb.OperationResponse, error) {
			return &sdkpb.OperationResponse{Status: "success", SessionId: ""}, nil
		}
		baseURL := startH2CEngine(t, eng, "")

		fwd := New(baseURL, key)
		t.Cleanup(func() { _ = fwd.Close() })

		err := fwd.ForwardBatch(context.Background(), []mapper.MappedStep{{ThreadKey: "k1", StepName: "s1", Status: "success"}})
		if err == nil || !strings.Contains(err.Error(), "empty sessionId") {
			t.Fatalf("expected empty sessionId error, got %v", err)
		}
		if fwd.Stats().Connected {
			t.Fatalf("expected Connected=false on empty sessionId")
		}
	})

	t.Run("EmptyAPIKeyDoesNotCorruptError", func(t *testing.T) {
		eng := newFakeEngine("sk_live_expected")
		baseURL := startH2CEngine(t, eng, "")

		fwd := New(baseURL, "")
		t.Cleanup(func() { _ = fwd.Close() })

		err := fwd.ForwardBatch(context.Background(), []mapper.MappedStep{{ThreadKey: "k1", StepName: "s1", Status: "success"}})
		if err == nil {
			t.Fatalf("expected Connect error for empty API key")
		}
		if strings.Contains(err.Error(), "[redacted]") {
			t.Fatalf("empty apiKey should not corrupt error message: %q", err.Error())
		}
		if !strings.Contains(err.Error(), "provide a service API key") {
			t.Fatalf("unexpected error message: %q", err.Error())
		}
		if fwd.Stats().Connected {
			t.Fatalf("expected Connected=false on empty API key")
		}
	})
}

func TestParseEngineURLDefaultsAndPrefixes(t *testing.T) {
	cases := []struct {
		raw        string
		wantTarget string
		wantPrefix string
		wantTLS    bool
	}{
		{
			raw:        "http://engine.local",
			wantTarget: "dns:///engine.local:80",
			wantPrefix: "",
			wantTLS:    false,
		},
		{
			raw:        "https://engine.example.com/",
			wantTarget: "dns:///engine.example.com:443",
			wantPrefix: "",
			wantTLS:    true,
		},
		{
			raw:        "https://engine.example.com/proxy/threadify/",
			wantTarget: "dns:///engine.example.com:443",
			wantPrefix: "/proxy/threadify",
			wantTLS:    true,
		},
		{
			raw:        "http://[::1]:8080/api",
			wantTarget: "dns:///[::1]:8080",
			wantPrefix: "/api",
			wantTLS:    false,
		},
	}

	for _, tc := range cases {
		ep, err := parseEngineURL(tc.raw)
		if err != nil {
			t.Fatalf("parseEngineURL(%q) unexpected error: %v", tc.raw, err)
		}
		if ep.target != tc.wantTarget || ep.pathPrefix != tc.wantPrefix || ep.useTLS != tc.wantTLS {
			t.Fatalf("parseEngineURL(%q) = %+v, want target=%q prefix=%q tls=%v",
				tc.raw, ep, tc.wantTarget, tc.wantPrefix, tc.wantTLS)
		}
	}
}

func TestForwarderCloseThreadBestEffort(t *testing.T) {
	const apiKey = "sk_live_best_effort"
	eng := newFakeEngine(apiKey)
	eng.onCloseThread = func(_ context.Context, _ *sdkpb.CloseThreadRequest, _ string) (*sdkpb.OperationResponse, error) {
		return &sdkpb.OperationResponse{
			Status:  "error",
			Code:    "already_closed",
			Message: "thread already ended",
		}, nil
	}
	baseURL := startH2CEngine(t, eng, "")

	fwd := New(baseURL, apiKey)
	t.Cleanup(func() { _ = fwd.Close() })

	step := mapper.MappedStep{
		ThreadKey:      "order:closed",
		StepName:       "final_step",
		Status:         "success",
		CompleteThread: true,
	}
	if err := fwd.ForwardBatch(context.Background(), []mapper.MappedStep{step}); err != nil {
		t.Fatalf("best-effort CloseThread error should not fail step: %v", err)
	}
	st := fwd.Stats()
	if !st.Connected || st.ForwardedSpans != 1 || st.FailedSpans != 0 {
		t.Fatalf("unexpected stats: %+v", st)
	}
	if eng.countMethod("CloseThread") != 1 {
		t.Fatalf("CloseThread count = %d, want 1", eng.countMethod("CloseThread"))
	}
}

func TestForwarderInvalidEngineURLs(t *testing.T) {
	cases := []string{
		"",
		"   ",
		"://missing-scheme",
		"ws://127.0.0.1:8080",
		"wss://engine.example.com",
		"ftp://engine.example.com",
		"http://",
		"https:///only-path",
		"http://user:pass@127.0.0.1:8080",
		"https://engine.example.com?foo=bar",
		"https://engine.example.com?",
		"https://engine.example.com#section",
		"https://engine.example.com#",
		"http://127.0.0.1:99999",
		"http://127.0.0.1:",
		"http://127.0.0.1:8080/bad path",
	}

	for _, rawURL := range cases {
		t.Run(fmt.Sprintf("url=%q", rawURL), func(t *testing.T) {
			fwd := New(rawURL, "sk_live_test")
			err := fwd.ForwardBatch(context.Background(), []mapper.MappedStep{{ThreadKey: "k1", StepName: "s1", Status: "success"}})
			if err == nil {
				t.Fatalf("expected error for invalid URL %q, got nil", rawURL)
			}
			st := fwd.Stats()
			if st.Connected || st.FailedSpans != 1 || st.ForwardedSpans != 0 {
				t.Fatalf("unexpected stats for %q: %+v", rawURL, st)
			}
			if closeErr := fwd.Close(); closeErr != nil {
				t.Fatalf("Close failed for invalid URL %q: %v", rawURL, closeErr)
			}
		})
	}
}

func TestForwarderEagerConnectAndFailureStats(t *testing.T) {
	eng := newFakeEngine("sk_good_key")
	srv := eng.grpcServer()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() { srv.Stop(); _ = lis.Close() })

	url := "http://" + lis.Addr().String()

	good := New(url, "sk_good_key")
	if err := good.Connect(context.Background()); err != nil {
		t.Fatalf("Connect with valid key failed: %v", err)
	}
	st := good.Stats()
	if !st.Connected || st.LastError != "" || st.ReceivedSpans != 0 {
		t.Fatalf("unexpected stats after Connect: %+v", st)
	}
	if err := good.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if eng.activeSessions() != 0 {
		t.Fatalf("expected session closed after Close, active=%d", eng.activeSessions())
	}

	bad := New(url, "sk_wrong_secret")
	defer bad.Close()
	err = bad.Connect(context.Background())
	if err == nil {
		t.Fatal("expected Connect error for wrong API key")
	}
	st = bad.Stats()
	if st.Connected || st.LastError == "" {
		t.Fatalf("expected disconnected with LastError populated, got %+v", st)
	}
	if strings.Contains(st.LastError, "sk_wrong_secret") {
		t.Fatalf("LastError leaked raw API key: %q", st.LastError)
	}
}
