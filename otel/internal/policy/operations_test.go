package policy

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestOperationNameNormalisation(t *testing.T) {
	cases := []struct {
		spanName   string
		httpRoute  string
		httpMethod string
		want       string
	}{
		{"GET", "/orders/{id}", "GET", "GET /orders/{id}"},
		{"GET", "/orders/:id", "post", "POST /orders/:id"},
		{"GET", "GET /orders/:id", "GET", "GET /orders/:id"},
		{"GET /orders/12345", "", "", "GET /orders/:id"},
		{"POST /orders/550e8400-e29b-41d4-a716-446655440000/refund?reason=late", "", "", "POST /orders/:id/refund"},
		{"GET /api/v2/users/507f1f77bcf86cd799439011", "", "", "GET /api/v2/users/:id"},
		{"GET /orders/ord_9f8a7b6c12/items", "", "", "GET /orders/:id/items"},
		{"charge_card", "", "", "charge_card"},
		{"order.550e8400-e29b-41d4-a716-446655440000", "", "", "order.:id"},
		{"", "", "", "unknown"},
	}
	for _, tc := range cases {
		got := OperationName(tc.spanName, tc.httpRoute, tc.httpMethod)
		require.Equal(t, tc.want, got, "input=(%q, %q, %q)", tc.spanName, tc.httpRoute, tc.httpMethod)
	}
}

func TestFormatThreadKey(t *testing.T) {
	require.Equal(t, "order:12345", FormatThreadKey("order.id", "12345"))
	require.Equal(t, "order:12345", FormatThreadKey("order_id", "12345"))
	require.Equal(t, "checkout.order:abc", FormatThreadKey("checkout.order.id", "abc"))
	require.Equal(t, "correlation_key:xyz", FormatThreadKey("correlation_key", "xyz"))
	require.Equal(t, "", FormatThreadKey("order.id", ""))
	require.Equal(t, "", FormatThreadKey("", "123"))
}

func TestCompiledTeamPolicyPrecedence(t *testing.T) {
	// Empty config: unmarked spans dropped, marked spans ticked by default.
	empty, err := CompileTeamPolicy(TeamConfig{})
	require.NoError(t, err)
	require.False(t, empty.Evaluate("checkout", "POST /orders", false).Capture)
	require.True(t, empty.Evaluate("checkout", "charge_card", true).Capture)

	// Explicit rows override defaults, including unticking a marked span!
	policy, err := CompileTeamPolicy(TeamConfig{
		Rows: []OperationRule{
			{Service: "checkout", Operation: "POST /orders", Ticked: true, StepName: "order_placed", ThreadKeyAttribute: "order.id"},
			{Service: "billing", Operation: "POST /orders", Ticked: false},
			{Service: "noisy-lib", Operation: "lib.marked_span", Ticked: false},
		},
		Advanced: AdvancedPatterns{
			Include: []string{"POST /api/*"},
			Exclude: []string{"POST /api/health*"},
		},
	})
	require.NoError(t, err)

	// Service-scoped: same operation on two services has independent state.
	d1 := policy.Evaluate("checkout", "POST /orders", false)
	require.True(t, d1.Capture)
	require.Equal(t, "order_placed", d1.StepName)
	require.Equal(t, "order.id", d1.ThreadKeyAttribute)

	d2 := policy.Evaluate("billing", "POST /orders", false)
	require.False(t, d2.Capture)

	// Explicitly unticked marked span is dropped.
	d3 := policy.Evaluate("noisy-lib", "lib.marked_span", true)
	require.False(t, d3.Capture)
	require.True(t, d3.ExplicitRow)

	// Unlisted marked span is still captured by default.
	d4 := policy.Evaluate("payments", "charge_card", true)
	require.True(t, d4.Capture)
	require.False(t, d4.ExplicitRow)

	// Advanced patterns match unmarked spans without explicit rows.
	d5 := policy.Evaluate("gateway", "POST /api/refunds", false)
	require.True(t, d5.Capture)
	require.Equal(t, "POST /api/*", d5.MatchedAdvanced)

	d6 := policy.Evaluate("gateway", "POST /api/healthz", false)
	require.False(t, d6.Capture)
}

func TestServiceScopedAdvancedPatterns(t *testing.T) {
	p, err := CompileTeamPolicy(TeamConfig{
		Rows: []OperationRule{
			{Service: "payments", Operation: "GET /health", Ticked: true, StepName: "explicit_health"},
		},
		Advanced: AdvancedPatterns{
			Include: []string{"POST /shared/*"},
			Exclude: []string{"GET /health*"},
		},
		ServiceAdvanced: map[string]AdvancedPatterns{
			"payments": {
				Include: []string{"GET /*", "POST /refunds*"},
				Exclude: []string{"POST /shared/internal*"},
			},
		},
	})
	require.NoError(t, err)

	// Explicit row still wins over global exclude.
	dExplicit := p.Evaluate("payments", "GET /health", false)
	require.True(t, dExplicit.Capture)
	require.Equal(t, "explicit_health", dExplicit.StepName)

	// Global exclude protects service-scoped include too.
	require.False(t, p.Evaluate("payments", "GET /healthz", false).Capture)

	// Service-scoped include matches payments, not billing.
	dPay := p.Evaluate("payments", "POST /refunds/create", false)
	require.True(t, dPay.Capture)
	require.Equal(t, "POST /refunds*", dPay.MatchedAdvanced)
	require.False(t, p.Evaluate("billing", "POST /refunds/create", false).Capture)

	// Service-scoped exclude drops payments match from global include, but does not affect billing.
	require.False(t, p.Evaluate("payments", "POST /shared/internal/check", false).Capture)
	require.True(t, p.Evaluate("billing", "POST /shared/internal/check", false).Capture)
}

func TestBuildTeamOperationsViewAndRulebookWarnings(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	first := now.Add(-24 * time.Hour)
	last := now.Add(-5 * time.Minute)

	cfg := TeamConfig{
		TeamID:   "team-1",
		Revision: "rev-1",
		Rows: []OperationRule{
			{Service: "checkout", Operation: "POST /orders", Ticked: true, StepName: "order_created", ThreadKeyAttribute: "order.id"},
		},
	}
	tallies := []ObservedOperation{
		{
			Service:         "checkout",
			Operation:       "POST /orders",
			SpanCount:       1000,
			TraceCount:      1000,
			DefaultStepName: "POST /orders",
			AttributeCounts: map[string]int64{"order.id": 980, "http.method": 1000},
			FirstSeenAt:     &first,
			LastSeenAt:      &last,
		},
		{
			Service:         "payments",
			Operation:       "charge_card",
			SpanCount:       200,
			TraceCount:      200,
			Marked:          true,
			DefaultStepName: "charge_card",
			AttributeCounts: map[string]int64{"order.id": 200},
			FirstSeenAt:     &first,
			LastSeenAt:      &last,
		},
		{
			Service:         "checkout",
			Operation:       "GET /health",
			SpanCount:       5000,
			TraceCount:      5000,
			DefaultStepName: "GET /health",
			FirstSeenAt:     &first,
			LastSeenAt:      &last,
		},
	}
	rbSteps := map[string][]RulebookRef{
		"order_created": {{ID: "rb-1", Name: "refunds"}},
		"charge_card":   {{ID: "rb-1", Name: "refunds"}},
		"issue_refund":  {{ID: "rb-1", Name: "refunds"}},
	}

	view := BuildTeamOperationsView(cfg, tallies, rbSteps, 24, now)
	require.Equal(t, int64(1200), view.EstimatedThreadsPerDay)
	require.Equal(t, int64(1200), view.EstimatedSpansPerDay)
	require.Len(t, view.Operations, 3)

	// Only "issue_refund" is unproduced (order_created is ticked, charge_card is marked).
	require.Len(t, view.UnproducedRulebookSteps, 1)
	require.Equal(t, "issue_refund", view.UnproducedRulebookSteps[0].StepName)
	require.Equal(t, "refunds", view.UnproducedRulebookSteps[0].Rulebooks[0].Name)

	// Check attribute percentage on POST /orders.
	var ordersRow OperationView
	for _, op := range view.Operations {
		if op.Operation == "POST /orders" {
			ordersRow = op
		}
	}
	require.True(t, ordersRow.Ticked)
	require.Len(t, ordersRow.UsedByRulebooks, 1)
	require.Equal(t, "refunds", ordersRow.UsedByRulebooks[0].Name)
	var orderIDAttr AttributeStat
	for _, a := range ordersRow.Attributes {
		if a.Name == "order.id" {
			orderIDAttr = a
		}
	}
	require.Equal(t, 98.0, orderIDAttr.Percent)
}
