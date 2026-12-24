package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

	if !strings.Contains(dts, "interface ThreadifyAppSteps {") {
		t.Fatalf("expected ThreadifyAppSteps interface in dts:\n%s", dts)
	}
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
		ctx.triggerJob('notify_slack', {});
		ctx.triggerStep("fulfill_paid_order", { orderId: "2" });
	`
	names := extractTriggeredJobNames(src)
	if len(names) != 2 || names[0] != "fulfill_paid_order" || names[1] != "notify_slack" {
		t.Fatalf("unexpected triggered job names: %v", names)
	}
	refs := extractTriggeredTargetRefs(src)
	if len(refs) != 2 || refs[0].Kind != "app" || refs[1].Kind != "hosted" {
		t.Fatalf("unexpected triggered target refs: %+v", refs)
	}
}

func TestWarnUnknownTriggeredJobsDiscoversLocalProjectJobs(t *testing.T) {
	project := t.TempDir()
	jobsDir := filepath.Join(project, defaultJobsDir)
	rulesDir := filepath.Join(project, defaultRulebooksDir)
	if err := os.MkdirAll(jobsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(rulesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	jobSrc := `import { job } from "@threadify/jobs";
export default job("bar", { description: "Local sibling job", run() {} });
`
	if err := os.WriteFile(filepath.Join(jobsDir, "bar.job.ts"), []byte(jobSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	ruleSrc := `import { rulebook, buildRule } from "@threadify/rules";
export default rulebook("foo", [
  buildRule("trigger local job", {
    on: "order_paid",
    check(ctx) {
      ctx.triggerJob("bar", {});
    },
  }),
]);
`
	rulePath := filepath.Join(rulesDir, "foo.rulebook.ts")
	if err := os.WriteFile(rulePath, []byte(ruleSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"jobs": map[string]any{"items": []any{}, "totalCount": 0},
			},
		})
	}))
	defer srv.Close()

	c := &client{base: srv.URL, key: "test-key", timeout: 5 * time.Second}
	var stderr bytes.Buffer
	warnUnknownTriggeredJobs(context.Background(), c, rulePath, false, &stderr)
	if stderr.Len() != 0 {
		t.Fatalf("expected no unknown-job warning for local hosted job bar, got:\n%s", stderr.String())
	}

	// Calling triggerStep for a hosted job should warn with guidance to use triggerJob.
	wrongKindPath := filepath.Join(rulesDir, "wrong_kind.rulebook.ts")
	wrongKindSrc := strings.Replace(ruleSrc, `ctx.triggerJob("bar"`, `ctx.triggerStep("bar"`, 1)
	if err := os.WriteFile(wrongKindPath, []byte(wrongKindSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	warnUnknownTriggeredJobs(context.Background(), c, wrongKindPath, false, &stderr)
	if !strings.Contains(stderr.String(), `use triggerJob`) {
		t.Fatalf("expected wrong-kind warning for triggerStep on hosted job bar, got:\n%s", stderr.String())
	}

	// Verify an actually unknown hosted job still warns.
	stderr.Reset()
	unknownRulePath := filepath.Join(rulesDir, "unknown.rulebook.ts")
	unknownRuleSrc := strings.Replace(ruleSrc, `"bar"`, `"missing_job"`, 1)
	if err := os.WriteFile(unknownRulePath, []byte(unknownRuleSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	warnUnknownTriggeredJobs(context.Background(), c, unknownRulePath, false, &stderr)
	if !strings.Contains(stderr.String(), `triggerJob("missing_job")`) {
		t.Fatalf("expected warning for missing_job, got:\n%s", stderr.String())
	}
}
