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
