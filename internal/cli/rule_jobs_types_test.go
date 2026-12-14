package cli

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestGenerateRulebookJobsDTS_IncludesAppJobInputSchema(t *testing.T) {
	dts := generateRulebookJobsDTS([]jobTypeSummary{
		{
			Name:        "fulfill_paid_order",
			Kind:        "app",
			Description: "Reserve stock and dispatch",
			InputSchema: json.RawMessage(`{"type":"object","required":["orderId","sku"],"properties":{"orderId":{"type":"string"},"sku":{"type":"string"},"priority":{"type":"number"}}}`),
		},
		{
			Name:        "notify_slack",
			Kind:        "hosted",
			Description: "Post alert to Slack",
		},
	})

	if !strings.Contains(dts, `[app job] Reserve stock and dispatch`) {
		t.Fatalf("expected app job doc comment in dts:\n%s", dts)
	}
	if !strings.Contains(dts, `"fulfill_paid_order": { "orderId": string; "priority"?: number; "sku": string };`) {
		t.Fatalf("expected typed input interface for app job in dts:\n%s", dts)
	}
	if !strings.Contains(dts, `"notify_slack": Record<string, Json>;`) {
		t.Fatalf("expected fallback Record<string, Json> for hosted job in dts:\n%s", dts)
	}
}

func TestExtractTriggeredJobNames(t *testing.T) {
	src := `
		ctx.triggerStep("fulfill_paid_order", { orderId: "1" });
		ctx.triggerStep('notify_slack', {});
		ctx.triggerStep("fulfill_paid_order", { orderId: "2" });
	`
	names := extractTriggeredJobNames(src)
	if len(names) != 2 || names[0] != "fulfill_paid_order" || names[1] != "notify_slack" {
		t.Fatalf("unexpected triggered job names: %v", names)
	}
}
