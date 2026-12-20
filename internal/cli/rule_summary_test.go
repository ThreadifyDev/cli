package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRuleSummaryCommands(t *testing.T) {
	var lastMethod, lastPath string
	var lastBody []byte

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastMethod = r.Method
		lastPath = r.URL.Path
		lastBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/graphql":
			_, _ = w.Write([]byte(`{
				"data": {
					"rulebook": {
						"rulebook": {
							"id": "rb-1",
							"name": "payout_release",
							"latestVersion": 1,
							"liveVersion": 1,
							"processSummary": {
								"summary": "All payouts require review.",
								"sourceLabel": "Payout runbook",
								"translations": [
									{ "requirement": "Require review", "implementation": "Rule require-review on release", "rules": ["require-review"] }
								],
								"assumptions": ["Settlement arrives by webhook"],
								"exceptions": [{ "scope": "channel=sandbox", "reason": "Synthetic test" }]
							}
						},
						"version": {
							"id": "v-1",
							"version": 1,
							"name": "payout_release",
							"status": "live",
							"source": "",
							"sourceFormat": "code",
							"compiled": "",
							"contentHash": "abc"
						},
						"reach": { "followingLatest": [], "pinned": [], "hiddenImporters": 0 }
					}
				}
			}`))
		case r.Method == http.MethodPut && r.URL.Path == "/v1/rulebooks/payout_release/summary":
			var req rulebookProcessSummaryDTO
			_ = json.Unmarshal(lastBody, &req)
			_ = json.NewEncoder(w).Encode(rulebookProcessSummaryRespDTO{
				Rulebook:       rulebookRulebookDTO{ID: "rb-1", Name: "payout_release", LatestVersion: 1},
				ProcessSummary: &req,
			})
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/rulebooks/payout_release/summary":
			_, _ = w.Write([]byte(`{"rulebook":{"id":"rb-1","name":"payout_release","latestVersion":1},"processSummary":null}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	baseArgs := []string{"--url", srv.URL, "--key", "test-key"}

	t.Run("show text summary", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		err := runRuleCommand(context.Background(), "summary", append(append([]string{}, baseArgs...), "payout_release"), strings.NewReader(""), &out, &errBuf)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		got := out.String()
		for _, want := range []string{"All payouts require review.", "Payout runbook", "Require review", "require-review", "channel=sandbox"} {
			if !strings.Contains(got, want) {
				t.Fatalf("expected %q in output, got:\n%s", want, got)
			}
		}
	})

	t.Run("set structured summary from stdin", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		stdinJSON := `{"summary":"Batch and single releases need review.","sourceLabel":"Agent summary","translations":[{"requirement":"Review before release","implementation":"Check succeeded('review')","rules":["require-review"]}]}`
		args := append(append([]string{}, baseArgs...), "payout_release", "--stdin", "--json")
		err := runRuleCommand(context.Background(), "summary", args, strings.NewReader(stdinJSON), &out, &errBuf)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if lastMethod != http.MethodPut || lastPath != "/v1/rulebooks/payout_release/summary" {
			t.Fatalf("unexpected request: %s %s", lastMethod, lastPath)
		}
		if !strings.Contains(out.String(), `"Batch and single releases need review."`) {
			t.Fatalf("unexpected json output: %s", out.String())
		}
	})

	t.Run("set simple summary with flags", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		args := append(append([]string{}, baseArgs...), "payout_release", "--summary", "Simple summary", "--source", "Team notes")
		err := runRuleCommand(context.Background(), "summary", args, strings.NewReader(""), &out, &errBuf)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if lastMethod != http.MethodPut {
			t.Fatalf("expected PUT, got %s", lastMethod)
		}
		if !strings.Contains(out.String(), "Saved process summary") {
			t.Fatalf("unexpected output: %s", out.String())
		}
	})

	t.Run("remove summary", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		args := append(append([]string{}, baseArgs...), "payout_release", "--remove")
		err := runRuleCommand(context.Background(), "summary", args, strings.NewReader(""), &out, &errBuf)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if lastMethod != http.MethodDelete || lastPath != "/v1/rulebooks/payout_release/summary" {
			t.Fatalf("unexpected request: %s %s", lastMethod, lastPath)
		}
		if !strings.Contains(out.String(), "Removed process summary") {
			t.Fatalf("unexpected output: %s", out.String())
		}
	})

	t.Run("rejects conflicting flags", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		args := append(append([]string{}, baseArgs...), "payout_release", "--remove", "--summary", "bad")
		err := runRuleCommand(context.Background(), "summary", args, strings.NewReader(""), &out, &errBuf)
		if err == nil {
			t.Fatal("expected error for conflicting flags")
		}
	})
}
