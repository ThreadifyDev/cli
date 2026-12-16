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
				Rulebook:           "refund_review",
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
	if refund.RulebookName != "refund_review" {
		t.Fatalf("rulebook = %q, want refund_review", refund.RulebookName)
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

func TestMapperServiceScopedStripRefsAndAdvanced(t *testing.T) {
	cfg := config.Config{
		StripAttributes: []string{"http.request.header.authorization"},
		Refs: map[string]string{
			"customer.id": "customer_id",
			"account.id":  "account_id",
		},
		Services: map[string]config.ServiceConfig{
			"payments": {
				StripAttributes: []string{"card.last4"},
				Refs: map[string]string{
					"payment.id": "payment_id",
					"account.id": "billing_account_id",
				},
				Advanced: policy.AdvancedPatterns{
					Include: []string{"POST /charges*"},
				},
			},
		},
		Rows: []policy.OperationRule{
			{Service: "billing", Operation: "POST /charges", Ticked: true, StepName: "billing_charge"},
		},
	}
	compiled, err := cfg.Validate()
	if err != nil {
		t.Fatal(err)
	}
	ts := tally.NewStore(24)
	m := New(cfg, compiled, ts)

	req := &coltracepb.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{
			{
				Resource: &resourcepb.Resource{
					Attributes: []*commonpb.KeyValue{strAttr("service.name", "payments")},
				},
				ScopeSpans: []*tracepb.ScopeSpans{{
					Spans: []*tracepb.Span{{
						TraceId: []byte{2, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16},
						SpanId:  []byte{1, 1, 1, 1, 1, 1, 1, 1},
						Name:    "POST /charges",
						Attributes: []*commonpb.KeyValue{
							strAttr("customer.id", "CUST-1"),
							strAttr("payment.id", "PAY-9"),
							strAttr("account.id", "ACC-5"),
							strAttr("card.last4", "4242"),
							strAttr("http.request.header.authorization", "Bearer secret"),
						},
					}},
				}},
			},
			{
				Resource: &resourcepb.Resource{
					Attributes: []*commonpb.KeyValue{strAttr("service.name", "billing")},
				},
				ScopeSpans: []*tracepb.ScopeSpans{{
					Spans: []*tracepb.Span{{
						TraceId: []byte{3, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16},
						SpanId:  []byte{2, 2, 2, 2, 2, 2, 2, 2},
						Name:    "POST /charges",
						Attributes: []*commonpb.KeyValue{
							strAttr("customer.id", "CUST-2"),
							strAttr("payment.id", "PAY-10"),
							strAttr("account.id", "ACC-6"),
							strAttr("card.last4", "1111"),
							strAttr("http.request.header.authorization", "Bearer secret2"),
						},
					}},
				}},
			},
		},
	}

	res := m.MapRequest(req)
	if len(res.Steps) != 2 {
		t.Fatalf("expected 2 steps, got %d", len(res.Steps))
	}

	payStep := res.Steps[0]
	if _, leaked := payStep.Context["card.last4"]; leaked {
		t.Fatalf("payments-scoped card.last4 leaked into context")
	}
	if _, leaked := payStep.Context["http.request.header.authorization"]; leaked {
		t.Fatalf("global authorization header leaked into payments context")
	}
	if payStep.Refs["payment_id"] != "PAY-9" || payStep.Refs["customer_id"] != "CUST-1" || payStep.Refs["billing_account_id"] != "ACC-5" {
		t.Fatalf("unexpected payments refs: %+v", payStep.Refs)
	}

	billStep := res.Steps[1]
	if billStep.Context["card.last4"] != "1111" {
		t.Fatalf("expected billing NOT to strip payments-scoped card.last4, got context=%+v", billStep.Context)
	}
	if _, leaked := billStep.Context["http.request.header.authorization"]; leaked {
		t.Fatalf("global authorization header leaked into billing context")
	}
	if _, leakedRef := billStep.Refs["payment_id"]; leakedRef {
		t.Fatalf("payments-scoped ref leaked into billing: %+v", billStep.Refs)
	}
	if billStep.Refs["account_id"] != "ACC-6" || billStep.Refs["customer_id"] != "CUST-2" {
		t.Fatalf("unexpected billing refs: %+v", billStep.Refs)
	}
}
