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
)

func TestWebhookInitTestSyncAndPullCLI(t *testing.T) {
	tmp := t.TempDir()
	origWD, _ := os.Getwd()
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	var syncedCompiled, syncedSource string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/webhooks/sdk":
			w.Header().Set("ETag", `"wh-etag-1"`)
			_, _ = w.Write([]byte(embeddedWebhooksDTS))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/webhooks/types":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"connected": true,
				"sources":   []string{"fused: billing-sdk"},
				"events":    []string{"stripe.charge.disputed", "stripe.charge.succeeded"},
				"types":     "import \"@threadify/webhooks\";\ndeclare module \"@threadify/webhooks\" { interface WebhookEvents { \"stripe.charge.disputed\": Record<string, any>; \"stripe.charge.succeeded\": Record<string, any>; } }\n",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/webhooks/test":
			var req struct {
				Compiled string         `json:"compiled"`
				Event    string         `json:"event"`
				Payload  map[string]any `json:"payload"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(req.Compiled, `@threadify/webhooks`) {
				t.Fatalf("expected compiled bundle to import @threadify/webhooks, got:\n%s", req.Compiled)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"handler": map[string]any{
					"name":   "stripe-charges",
					"events": []string{"stripe.charge.disputed", "stripe.charge.succeeded"},
				},
				"event": req.Event,
				"output": map[string]any{
					"step":       "charge_disputed",
					"status":     "failed",
					"thread":     map[string]any{"refKey": "order_id", "value": "ord_1"},
					"context":    map[string]string{"chargeId": "ch_1", "amount": "4200"},
					"durationMs": 1,
				},
				"threadResolution": map[string]any{
					"action":   "join_existing",
					"threadId": "th_ord_1",
					"rulebook": "order_flow",
					"label":    "Order #1",
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/webhooks/sync":
			var req struct {
				Source   string `json:"source"`
				Compiled string `json:"compiled"`
				Publish  bool   `json:"publish"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatal(err)
			}
			syncedSource = req.Source
			syncedCompiled = req.Compiled
			liveVer := 1
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"created": true,
				"handler": map[string]any{
					"id":            "wh-1",
					"name":          "stripe-charges",
					"enabled":       true,
					"latestVersion": 1,
					"liveVersion":   &liveVer,
					"events":        []string{"stripe.charge.disputed", "stripe.charge.succeeded"},
				},
				"version": map[string]any{
					"id":          "ver-1",
					"version":     1,
					"status":      "live",
					"events":      []string{"stripe.charge.disputed", "stripe.charge.succeeded"},
					"source":      req.Source,
					"contentHash": localSourceHash(req.Source),
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/webhooks/stripe-charges":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"handler": map[string]any{"name": "stripe-charges", "latestVersion": 1},
				"version": map[string]any{
					"version":     1,
					"status":      "live",
					"source":      syncedSource,
					"contentHash": localSourceHash(syncedSource),
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var out, errOut bytes.Buffer
	// 1. `threadify webhook init stripe-charges`
	if err := Run(context.Background(), []string{"webhook", "init", "stripe-charges", "--api-url", srv.URL, "--key", "tlk_test"}, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatalf("webhook init failed: %v\nstderr: %s", err, errOut.String())
	}
	whFile := filepath.Join("threadify", "webhooks", "stripe-charges.webhook.ts")
	rawTS, err := os.ReadFile(whFile)
	if err != nil {
		t.Fatalf("expected %s to exist: %v", whFile, err)
	}
	if !strings.Contains(string(rawTS), `on: ["stripe.charge.disputed", "stripe.charge.succeeded"]`) {
		t.Fatalf("expected multi-event on[] starter in %s, got:\n%s", whFile, string(rawTS))
	}
	eventTypes, err := os.ReadFile(filepath.Join(".threadify", "types", "webhook-events.d.ts"))
	if err != nil || !strings.Contains(string(eventTypes), `"stripe.charge.disputed"`) {
		t.Fatalf("expected generated webhook-events.d.ts, got err=%v content=%s", err, string(eventTypes))
	}

	// 2. `threadify webhook test`
	out.Reset()
	errOut.Reset()
	if err := Run(context.Background(), []string{
		"webhook", "test", whFile,
		"--event", "stripe.charge.disputed",
		"--payload", `{"data":{"object":{"id":"ch_1","amount":4200,"metadata":{"order_id":"ord_1"}}}}`,
		"--api-url", srv.URL, "--key", "tlk_test",
	}, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatalf("webhook test failed: %v\nstderr: %s", err, errOut.String())
	}
	if !strings.Contains(out.String(), `would record step charge_disputed (failed`) ||
		!strings.Contains(out.String(), `order_id=ord_1`) ||
		!strings.Contains(out.String(), `joins existing thread th_ord_1 (rulebook: order_flow, label: Order #1)`) {
		t.Fatalf("unexpected webhook test output:\n%s", out.String())
	}

	// 3. `threadify webhook sync --publish`
	out.Reset()
	errOut.Reset()
	if err := Run(context.Background(), []string{
		"webhook", "sync", whFile, "--publish",
		"--api-url", srv.URL, "--key", "tlk_test",
	}, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatalf("webhook sync failed: %v\nstderr: %s", err, errOut.String())
	}
	if syncedCompiled == "" || !strings.Contains(out.String(), `Published stripe-charges v1 (live)`) {
		t.Fatalf("unexpected webhook sync output:\n%s", out.String())
	}

	// 4. Forbidden cross-package import is rejected by esbuild compiler
	if _, err := compileWebhookSource(`import { job } from "@threadify/jobs";`, "bad.webhook.ts"); err == nil {
		t.Fatal("expected importing @threadify/jobs inside a webhook to fail")
	}
}

func TestWebhookFindFilesDotRoot(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, rel := range []string{
		"root.webhook.ts",
		filepath.Join("nested", "sub.webhook.ts"),
		filepath.Join("nested", "ignore.ts"),
		filepath.Join(".hidden", "secret.webhook.ts"),
		filepath.Join("node_modules", "pkg", "dep.webhook.ts"),
	} {
		if err := os.MkdirAll(filepath.Dir(rel), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(rel, []byte("export {};"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	files, err := webhookFindFiles(".")
	if err != nil {
		t.Fatalf("webhookFindFiles(\".\") failed: %v", err)
	}
	want := []string{filepath.Join("nested", "sub.webhook.ts"), "root.webhook.ts"}
	if len(files) != len(want) || files[0] != want[0] || files[1] != want[1] {
		t.Fatalf("webhookFindFiles(\".\") = %v, want %v", files, want)
	}
}

func TestWebhookTestSummaryRulebookWarningAndSkip(t *testing.T) {
	render := func(raw string) string {
		t.Helper()
		var parsed webhookTestRespDTO
		if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		webhookPrintTestSummary(parsed, &out)
		return out.String()
	}
	const warning = "starts a thread with no rulebook"

	// Joining a thread today doesn't rule out the event arriving first tomorrow.
	joined := render(`{"output":{"step":"sso_configured","thread":{"refKey":"threadify.thread_key","value":"workspace:globex"}},
		"threadResolution":{"action":"join_existing","threadId":"b2f1aef8","label":"Onboard globex"}}`)
	for _, want := range []string{"joins existing thread b2f1aef8 (no rulebook, label: Onboard globex)", warning, "opens workspace:globex with a rulebook would be refused"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in:\n%s", want, joined)
		}
	}
	byRef := render(`{"output":{"step":"s","thread":{"refKey":"order_id","value":"1"}},"threadResolution":{"action":"start_new"}}`)
	if !strings.Contains(byRef, warning) || strings.Contains(byRef, "refused") {
		t.Errorf("a ref match should warn without the thread key conflict:\n%s", byRef)
	}
	for name, raw := range map[string]string{
		"rulebook named": `{"output":{"step":"s","thread":{"refKey":"order_id","value":"1","rulebook":"orders"}}}`,
		"no correlation": `{"output":{"step":"s","thread":{}}}`,
	} {
		if got := render(raw); strings.Contains(got, "Warning") {
			t.Errorf("%s: unexpected warning:\n%s", name, got)
		}
	}
	skipped := render(`{"handler":{"name":"okta-sso"},"event":"okta.user.activated","output":{"skip":"not an admin"}}`)
	if !strings.Contains(skipped, "okta.user.activated would be skipped") || !strings.Contains(skipped, "not an admin") || strings.Contains(skipped, "record step") {
		t.Errorf("unexpected skip summary:\n%s", skipped)
	}
}
