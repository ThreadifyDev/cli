package mapper

import (
	"testing"

	"github.com/ThreadifyDev/cli/otel/internal/config"
	"github.com/ThreadifyDev/cli/otel/internal/policy"
	"github.com/ThreadifyDev/cli/otel/internal/tally"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

func strAttr(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
}

func TestMapperDefaultDenyTickedMarkedAndStrip(t *testing.T) {
	cfg := config.Config{
		StripAttributes: []string{"http.request.header.authorization", "secret.token"},
		Refs:            map[string]string{"customer.id": "customer_id"},
		Rows: []policy.OperationRule{
			{
				Service:            "payments",
				Operation:          "POST /refunds/:id",
				Ticked:             true,
				StepName:           "issue_refund",
				ThreadKeyAttribute: "order.id",
				Contract:           "refund_review",
			},
		},
	}
	compiled, err := cfg.Validate()
	if err != nil {
		t.Fatal(err)
	}
	ts := tally.NewStore(24)
	m := New(cfg, compiled, ts)

	traceID := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	req := &coltracepb.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{
			{
				Resource: &resourcepb.Resource{
					Attributes: []*commonpb.KeyValue{strAttr("service.name", "payments")},
				},
				ScopeSpans: []*tracepb.ScopeSpans{
					{
						Spans: []*tracepb.Span{
							{
								TraceId: traceID,
								SpanId:  []byte{1, 1, 1, 1, 1, 1, 1, 1},
								Name:    "GET /health",
							},
							{
								TraceId: traceID,
								SpanId:  []byte{2, 2, 2, 2, 2, 2, 2, 2},
								Name:    "POST /refunds/12345",
								Attributes: []*commonpb.KeyValue{
									strAttr("http.request.method", "POST"),
									strAttr("http.route", "/refunds/12345"),
									strAttr("order.id", "ORD-99"),
									strAttr("customer.id", "CUST-7"),
									strAttr("http.request.header.authorization", "Bearer super-secret"),
									strAttr("secret.token", "nope"),
								},
							},
							{
								TraceId: traceID,
								SpanId:  []byte{3, 3, 3, 3, 3, 3, 3, 3},
								Name:    "custom_audit",
								Attributes: []*commonpb.KeyValue{
									strAttr("threadify.step_name", "audit_recorded"),
								},
							},
						},
					},
				},
			},
		},
	}

	res := m.MapRequest(req)
	if res.TotalSpans != 3 || res.DroppedSpans != 1 || len(res.Steps) != 2 {
		t.Fatalf("unexpected batch counts: total=%d dropped=%d steps=%d", res.TotalSpans, res.DroppedSpans, len(res.Steps))
	}

	refund := res.Steps[0]
	if refund.StepName != "issue_refund" {
		t.Fatalf("step name = %q, want issue_refund", refund.StepName)
	}
	if refund.ThreadKey != "order:ORD-99" {
		t.Fatalf("thread key = %q, want order:ORD-99", refund.ThreadKey)
	}
	if refund.ContractName != "refund_review" {
		t.Fatalf("contract = %q, want refund_review", refund.ContractName)
	}
	if refund.Refs["customer_id"] != "CUST-7" {
		t.Fatalf("refs = %+v, want customer_id=CUST-7", refund.Refs)
	}
	if _, leaked := refund.Context["http.request.header.authorization"]; leaked {
		t.Fatalf("stripped authorization header leaked into context")
	}
	if _, leaked := refund.Context["secret.token"]; leaked {
		t.Fatalf("stripped secret.token leaked into context")
	}

	// Sibling marked span in the same single-key trace inherits order:ORD-99.
	audit := res.Steps[1]
	if audit.StepName != "audit_recorded" || audit.ThreadKey != "order:ORD-99" {
		t.Fatalf("audit step = (%q, %q), want (audit_recorded, order:ORD-99)", audit.StepName, audit.ThreadKey)
	}

	// Tally recorded all 3 observed operations (even the dropped GET /health) without stripped attr names.
	snap := ts.Snapshot()
	if len(snap) != 3 {
		t.Fatalf("expected 3 tallied operations, got %d", len(snap))
	}
}
