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

func TestMapperGlobalAndServiceThreadKeyAttributesAndAdvanced(t *testing.T) {
	cfg := config.Config{
		ThreadKeyAttributes: []string{"order.id", "app.order_id"},
		ThreadKeyName:       "order",
		Advanced: policy.AdvancedPatterns{
			Include: []string{"POST /*"},
		},
		Services: map[string]config.ServiceConfig{
			"payments": {
				ThreadKeyAttributes: []string{"payment.order_id"},
			},
			"support": {
				ThreadKeyAttributes: []string{"ticket.id"},
				ThreadKeyName:       "ticket",
			},
		},
		Rows: []policy.OperationRule{
			{
				Service:            "payments",
				Operation:          "POST /special",
				Ticked:             true,
				StepName:           "special_step",
				ThreadKeyAttribute: "run.id",
			},
		},
	}
	compiled, err := cfg.Validate()
	if err != nil {
		t.Fatal(err)
	}
	m := New(cfg, compiled, tally.NewStore(24))

	req := &coltracepb.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{
			// Checkout span matched via [advanced] include using second global fallback attr (app.order_id) -> order:42
			{
				Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{strAttr("service.name", "checkout")}},
				ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
					TraceId:    []byte{10, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1},
					SpanId:     []byte{1, 0, 0, 0, 0, 0, 0, 1},
					Name:       "POST /orders",
					Attributes: []*commonpb.KeyValue{strAttr("app.order_id", "42")},
				}}}},
			},
			// Payments span using service attr (payment.order_id) inherits global thread_key_name ("order") -> order:42
			{
				Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{strAttr("service.name", "payments")}},
				ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{
					{
						TraceId:    []byte{10, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2},
						SpanId:     []byte{1, 0, 0, 0, 0, 0, 0, 2},
						Name:       "POST /charge",
						Attributes: []*commonpb.KeyValue{strAttr("payment.order_id", "42")},
					},
					// Row-level override -> run:R-9
					{
						TraceId:    []byte{10, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3},
						SpanId:     []byte{1, 0, 0, 0, 0, 0, 0, 3},
						Name:       "POST /special",
						Attributes: []*commonpb.KeyValue{strAttr("run.id", "R-9"), strAttr("payment.order_id", "42")},
					},
				}}},
			},
			// Support span with ticket.id -> ticket:T-7; second span without ticket.id falls back to global order.id -> order:42
			{
				Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{strAttr("service.name", "support")}},
				ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{
					{
						TraceId:    []byte{10, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4},
						SpanId:     []byte{1, 0, 0, 0, 0, 0, 0, 4},
						Name:       "POST /tickets",
						Attributes: []*commonpb.KeyValue{strAttr("ticket.id", "T-7"), strAttr("order.id", "42")},
					},
					{
						TraceId:    []byte{10, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5},
						SpanId:     []byte{1, 0, 0, 0, 0, 0, 0, 5},
						Name:       "POST /escalate",
						Attributes: []*commonpb.KeyValue{strAttr("order.id", "42")},
					},
				}}},
			},
		},
	}

	res := m.MapRequest(req)
	if len(res.Steps) != 5 {
		t.Fatalf("expected 5 steps, got %d", len(res.Steps))
	}
	wantKeys := []string{"order:42", "order:42", "run:R-9", "ticket:T-7", "order:42"}
	for i, want := range wantKeys {
		if res.Steps[i].ThreadKey != want {
			t.Fatalf("step[%d] (%s) ThreadKey = %q, want %q", i, res.Steps[i].StepName, res.Steps[i].ThreadKey, want)
		}
		if res.Steps[i].CompleteThread {
			t.Fatalf("step[%d] (%s) should stay open across traces (CompleteThread=true)", i, res.Steps[i].StepName)
		}
	}
}

func TestMapperUntickedParentPropagatesGlobalKeyToChildSpans(t *testing.T) {
	cfg := config.Config{
		ThreadKeyAttributes: []string{"order.id"},
		Rows: []policy.OperationRule{
			{Service: "inventory", Operation: "reserve_stock", Ticked: true, StepName: "stock_reserved"},
		},
	}
	compiled, err := cfg.Validate()
	if err != nil {
		t.Fatal(err)
	}
	m := New(cfg, compiled, tally.NewStore(24))

	traceID := []byte{20, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	parentSpanID := []byte{1, 1, 1, 1, 1, 1, 1, 1}

	// First batch: unticked HTTP gateway span carries order.id.
	batch1 := &coltracepb.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{strAttr("service.name", "gateway")}},
			ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
				TraceId:    traceID,
				SpanId:     parentSpanID,
				Name:       "POST /checkout",
				Attributes: []*commonpb.KeyValue{strAttr("order.id", "ORD-55")},
			}}}},
		}},
	}
	res1 := m.MapRequest(batch1)
	if res1.DroppedSpans != 1 || len(res1.Steps) != 0 {
		t.Fatalf("expected unticked parent to be dropped, got %+v", res1)
	}

	// Second batch: captured child span in same trace has no order.id, inherits order:ORD-55 via LRU.
	batch2 := &coltracepb.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{strAttr("service.name", "inventory")}},
			ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
				TraceId:      traceID,
				SpanId:       []byte{2, 2, 2, 2, 2, 2, 2, 2},
				ParentSpanId: parentSpanID,
				Name:         "reserve_stock",
			}}}},
		}},
	}
	res2 := m.MapRequest(batch2)
	if len(res2.Steps) != 1 || res2.Steps[0].ThreadKey != "order:ORD-55" {
		t.Fatalf("expected child span to inherit order:ORD-55, got %+v", res2.Steps)
	}
}

func TestMapperResourceThreadKeyMarksSpans(t *testing.T) {
	cfg := config.Config{
		Rows: []policy.OperationRule{
			{Service: "worker", Operation: "GET /health", Ticked: false},
		},
	}
	compiled, err := cfg.Validate()
	if err != nil {
		t.Fatal(err)
	}
	m := New(cfg, compiled, tally.NewStore(24))

	req := &coltracepb.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{
				strAttr("service.name", "worker"),
				strAttr("threadify.thread_key", "session:sess-1"),
			}},
			ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{
				{
					TraceId: []byte{30, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1},
					SpanId:  []byte{1, 1, 1, 1, 1, 1, 1, 1},
					Name:    "process_job",
				},
				{
					TraceId: []byte{30, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2},
					SpanId:  []byte{2, 2, 2, 2, 2, 2, 2, 2},
					Name:    "GET /health",
				},
			}}},
		}},
	}

	res := m.MapRequest(req)
	if res.TotalSpans != 2 || res.DroppedSpans != 1 || len(res.Steps) != 1 {
		t.Fatalf("expected 1 captured and 1 explicitly unticked span, got %+v", res)
	}
	if res.Steps[0].StepName != "process_job" || res.Steps[0].ThreadKey != "session:sess-1" || res.Steps[0].CompleteThread {
		t.Fatalf("unexpected resource-marked step: %+v", res.Steps[0])
	}
}

func TestMapperHeaderThreadKeyPrecedence(t *testing.T) {
	cfg := config.Config{
		ThreadKeyAttributes: []string{"order.id"},
		ThreadKeyName:       "order",
		UseThreadKeyHeader:  true,
		Advanced: policy.AdvancedPatterns{
			Include: []string{"*"},
		},
	}
	compiled, err := cfg.Validate()
	if err != nil {
		t.Fatal(err)
	}
	m := New(cfg, compiled, tally.NewStore(24))

	traceA := []byte{40, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1}
	traceB := []byte{40, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2}
	traceC := []byte{40, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3}

	req := &coltracepb.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{strAttr("service.name", "api")}},
			ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{
				// No span key -> uses header ("99" + thread_key_name "order" => "order:99")
				{TraceId: traceA, SpanId: []byte{1, 1, 1, 1, 1, 1, 1, 1}, Name: "step_a"},
				// Second trace with no span key -> merges into same "order:99"
				{TraceId: traceB, SpanId: []byte{2, 2, 2, 2, 2, 2, 2, 2}, Name: "step_b"},
				// Explicit attribute on traceC wins over header; sibling in traceC follows it
				{TraceId: traceC, SpanId: []byte{3, 3, 3, 3, 3, 3, 3, 3}, Name: "step_c_parent", Attributes: []*commonpb.KeyValue{strAttr("order.id", "override")}},
				{TraceId: traceC, SpanId: []byte{4, 4, 4, 4, 4, 4, 4, 4}, ParentSpanId: []byte{3, 3, 3, 3, 3, 3, 3, 3}, Name: "step_c_child"},
			}}},
		}},
	}

	res := m.MapRequestWithOptions(req, RequestOptions{HeaderThreadKey: "99"})
	if len(res.Steps) != 4 {
		t.Fatalf("expected 4 steps, got %d", len(res.Steps))
	}
	wantKeys := []string{"order:99", "order:99", "order:override", "order:override"}
	for i, want := range wantKeys {
		if res.Steps[i].ThreadKey != want {
			t.Fatalf("step[%d] (%s) ThreadKey = %q, want %q", i, res.Steps[i].StepName, res.Steps[i].ThreadKey, want)
		}
		if res.Steps[i].CompleteThread {
			t.Fatalf("step[%d] (%s) should not auto-complete", i, res.Steps[i].StepName)
		}
	}
}

func TestSpanStatusMatchesSDKStatuses(t *testing.T) {
	ctx := map[string]string{}
	failed := &tracepb.Span{Status: &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR, Message: "carrier timeout"}}
	if got := spanStatus(failed, ctx); got != "error" || ctx["error"] != "carrier timeout" {
		t.Fatalf("span error: got status %q, context %v", got, ctx)
	}
	for _, code := range []tracepb.Status_StatusCode{tracepb.Status_STATUS_CODE_UNSET, tracepb.Status_STATUS_CODE_OK} {
		if got := spanStatus(&tracepb.Span{Status: &tracepb.Status{Code: code}}, ctx); got != "success" {
			t.Fatalf("%v: got %q", code, got)
		}
	}
}
