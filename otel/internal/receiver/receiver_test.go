package receiver

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ThreadifyDev/cli/otel/internal/config"
	"github.com/ThreadifyDev/cli/otel/internal/forwarder"
	"github.com/ThreadifyDev/cli/otel/internal/mapper"
	"github.com/ThreadifyDev/cli/otel/internal/policy"
	"github.com/ThreadifyDev/cli/otel/internal/tally"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
)

type stubForwarder struct {
	steps   []mapper.MappedStep
	dropped int
}

func (f *stubForwarder) RecordDropped(n int) { f.dropped += n }
func (f *stubForwarder) ForwardBatch(_ context.Context, steps []mapper.MappedStep) error {
	f.steps = append(f.steps, steps...)
	return nil
}
func (f *stubForwarder) Stats() forwarder.Stats {
	return forwarder.Stats{
		EngineURL:      "https://engine.test",
		Connected:      true,
		ReceivedSpans:  int64(len(f.steps) + f.dropped),
		ForwardedSpans: int64(len(f.steps)),
		DroppedSpans:   int64(f.dropped),
	}
}

func TestOTLPHTTPAndAdminEndpoints(t *testing.T) {
	cfg := config.Config{
		Rows: []policy.OperationRule{
			{Service: "checkout", Operation: "charge_card", Ticked: true, StepName: "payment_charged"},
		},
	}
	compiled, err := cfg.Validate()
	if err != nil {
		t.Fatal(err)
	}
	ts := tally.NewStore(24)
	m := mapper.New(cfg, compiled, ts)
	fwd := &stubForwarder{}
	srv := NewServer(m, ts, fwd, "test")

	reqPB := &coltracepb.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{
				{Key: "service.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "checkout"}}},
			}},
			ScopeSpans: []*tracepb.ScopeSpans{{
				Spans: []*tracepb.Span{
					{TraceId: []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}, SpanId: []byte{1, 1, 1, 1, 1, 1, 1, 1}, Name: "charge_card"},
					{TraceId: []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}, SpanId: []byte{2, 2, 2, 2, 2, 2, 2, 2}, Name: "SELECT 1"},
				},
			}},
		}},
	}
	raw, err := proto.Marshal(reqPB)
	if err != nil {
		t.Fatal(err)
	}

	var gzBuf bytes.Buffer
	gz := gzip.NewWriter(&gzBuf)
	_, _ = gz.Write(raw)
	_ = gz.Close()

	httpReq := httptest.NewRequest(http.MethodPost, "/v1/traces", &gzBuf)
	httpReq.Header.Set("Content-Type", "application/x-protobuf")
	httpReq.Header.Set("Content-Encoding", "gzip")
	w := httptest.NewRecorder()
	srv.HTTPHandler().ServeHTTP(w, httpReq)

	if w.Code != http.StatusOK {
		t.Fatalf("HTTP status = %d, body = %s", w.Code, w.Body.String())
	}
	if w.Header().Get("X-Threadify-Filtered-Spans") != "1" {
		t.Fatalf("filtered header = %q, want 1", w.Header().Get("X-Threadify-Filtered-Spans"))
	}
	if len(fwd.steps) != 1 || fwd.steps[0].StepName != "payment_charged" {
		t.Fatalf("forwarded steps = %+v", fwd.steps)
	}

	// Verify gRPC Export path too.
	if _, err := srv.Export(context.Background(), reqPB); err != nil {
		t.Fatalf("gRPC Export failed: %v", err)
	}
	if len(fwd.steps) != 2 || fwd.dropped != 2 {
		t.Fatalf("after gRPC export: steps=%d dropped=%d", len(fwd.steps), fwd.dropped)
	}

	// Verify admin /status & /operations.
	sw := httptest.NewRecorder()
	srv.AdminHandler().ServeHTTP(sw, httptest.NewRequest(http.MethodGet, "/status", nil))
	if sw.Code != http.StatusOK {
		t.Fatalf("/status code = %d", sw.Code)
	}
	var statusPayload map[string]any
	if err := json.Unmarshal(sw.Body.Bytes(), &statusPayload); err != nil {
		t.Fatal(err)
	}
	if statusPayload["forwarded_spans"].(float64) != 2 || statusPayload["dropped_spans"].(float64) != 2 {
		t.Fatalf("unexpected /status payload: %+v", statusPayload)
	}

	ow := httptest.NewRecorder()
	srv.AdminHandler().ServeHTTP(ow, httptest.NewRequest(http.MethodGet, "/operations", nil))
	if ow.Code != http.StatusOK {
		t.Fatalf("/operations code = %d", ow.Code)
	}
	var opsView policy.TeamOperationsResponse
	if err := json.Unmarshal(ow.Body.Bytes(), &opsView); err != nil {
		t.Fatal(err)
	}
	if len(opsView.Operations) != 2 {
		t.Fatalf("expected 2 observed operations, got %d", len(opsView.Operations))
	}
}

func TestOTLPThreadKeyHeaderOptInHTTPAndGRPC(t *testing.T) {
	makeReq := func(traceByte byte) *coltracepb.ExportTraceServiceRequest {
		return &coltracepb.ExportTraceServiceRequest{
			ResourceSpans: []*tracepb.ResourceSpans{{
				Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{
					{Key: "service.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "checkout"}}},
				}},
				ScopeSpans: []*tracepb.ScopeSpans{{
					Spans: []*tracepb.Span{
						{TraceId: []byte{traceByte, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}, SpanId: []byte{1, 1, 1, 1, 1, 1, 1, 1}, Name: "charge_card"},
						{TraceId: []byte{traceByte, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}, SpanId: []byte{2, 2, 2, 2, 2, 2, 2, 2}, Name: "SELECT 1"},
					},
				}},
			}},
		}
	}

	// 1. Default (thread_key_header unset): header is ignored and spans fall back to trace:<id>.
	cfgDefault := config.Config{
		Rows: []policy.OperationRule{
			{Service: "checkout", Operation: "charge_card", Ticked: true, StepName: "payment_charged"},
		},
	}
	compiledDefault, err := cfgDefault.Validate()
	if err != nil {
		t.Fatal(err)
	}
	fwdDefault := &stubForwarder{}
	srvDefault := NewServer(mapper.New(cfgDefault, compiledDefault, tally.NewStore(24)), tally.NewStore(24), fwdDefault, "test")

	raw1, _ := proto.Marshal(makeReq(1))
	httpReq1 := httptest.NewRequest(http.MethodPost, "/v1/traces", bytes.NewReader(raw1))
	httpReq1.Header.Set("Content-Type", "application/x-protobuf")
	httpReq1.Header.Set("X-Threadify-Thread-Key", "session:ignored")
	w1 := httptest.NewRecorder()
	srvDefault.HTTPHandler().ServeHTTP(w1, httpReq1)
	if w1.Code != http.StatusOK || len(fwdDefault.steps) != 1 {
		t.Fatalf("unexpected default HTTP result: code=%d steps=%+v", w1.Code, fwdDefault.steps)
	}
	if fwdDefault.steps[0].ThreadKey == "session:ignored" {
		t.Fatalf("expected thread_key_header to be opt-in and ignored by default")
	}

	// 2. Opt-in use_thread_key_header enabled: X-Threadify-Thread-Key HTTP header and gRPC metadata merge separate traces.
	cfgOptIn := config.Config{
		UseThreadKeyHeader: true,
		Rows: []policy.OperationRule{
			{Service: "checkout", Operation: "charge_card", Ticked: true, StepName: "payment_charged"},
		},
	}
	compiledOptIn, err := cfgOptIn.Validate()
	if err != nil {
		t.Fatal(err)
	}
	fwdOptIn := &stubForwarder{}
	srvOptIn := NewServer(mapper.New(cfgOptIn, compiledOptIn, tally.NewStore(24)), tally.NewStore(24), fwdOptIn, "test")

	raw2, _ := proto.Marshal(makeReq(2))
	httpReq2 := httptest.NewRequest(http.MethodPost, "/v1/traces", bytes.NewReader(raw2))
	httpReq2.Header.Set("Content-Type", "application/x-protobuf")
	httpReq2.Header.Set("X-Threadify-Thread-Key", "session:abc")
	w2 := httptest.NewRecorder()
	srvOptIn.HTTPHandler().ServeHTTP(w2, httpReq2)
	if w2.Code != http.StatusOK || w2.Header().Get("X-Threadify-Filtered-Spans") != "1" {
		t.Fatalf("unexpected opt-in HTTP result: code=%d filtered=%q", w2.Code, w2.Header().Get("X-Threadify-Filtered-Spans"))
	}

	grpcCtx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-threadify-thread-key", "session:abc"))
	if _, err := srvOptIn.Export(grpcCtx, makeReq(3)); err != nil {
		t.Fatalf("gRPC Export failed: %v", err)
	}

	if len(fwdOptIn.steps) != 2 || fwdOptIn.dropped != 2 {
		t.Fatalf("expected 2 forwarded + 2 dropped spans, got steps=%d dropped=%d", len(fwdOptIn.steps), fwdOptIn.dropped)
	}
	for i, st := range fwdOptIn.steps {
		if st.ThreadKey != "session:abc" {
			t.Fatalf("step[%d] ThreadKey = %q, want session:abc", i, st.ThreadKey)
		}
		if st.CompleteThread {
			t.Fatalf("step[%d] should not auto-complete when correlated by header", i)
		}
	}
}
