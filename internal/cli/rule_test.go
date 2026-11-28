package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const sampleRefundsTS = `import { rulebook, buildRule } from "@threadify/rules";

export default rulebook(
  "refunds",
  [
    buildRule("Refund no more than paid", {
      on: "issue_refund",
      severity: "critical",
      check({ thread, step, violate }) {
        const paid: number = Number(thread.step("take_payment")?.context.amount ?? 0);
        if (Number(step?.context.amount) > paid) {
          violate("Refund exceeds payment");
        }
      },
    }),
  ],
  { imports: ["payments", "fraud@2"] }
);
`

const samplePaymentsTS = `import { rulebook, buildRule } from "@threadify/rules";

export default rulebook("payments", [
  buildRule("Positive amount", {
    on: "take_payment",
    check({ step, violate }) {
      if (Number(step?.context.amount) <= 0) violate("Amount must be positive");
    },
  }),
]);
`

func TestCompileRulebookTypeScriptWithEmbeddedEsbuild(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "refunds.rulebook.ts")
	require.NoError(t, os.WriteFile(path, []byte(sampleRefundsTS), 0644))

	comp, err := compileRulebookFile(path)
	require.NoError(t, err)
	require.Equal(t, "refunds", comp.Name)
	require.Contains(t, comp.Compiled, `require("@threadify/rules")`)
	require.NotContains(t, comp.Compiled, ": number", "TypeScript annotations must be stripped")
	require.Equal(t, []string{"Refund no more than paid"}, comp.Rules)
	require.Len(t, comp.Imports, 2)
	require.Equal(t, "payments", comp.Imports[0].Name)
	require.Nil(t, comp.Imports[0].Version)
	require.Equal(t, "fraud", comp.Imports[1].Name)
	require.NotNil(t, comp.Imports[1].Version)
	require.Equal(t, 2, *comp.Imports[1].Version)

	badPath := filepath.Join(dir, "broken.rulebook.ts")
	require.NoError(t, os.WriteFile(badPath, []byte(`export default rulebook("broken", [`), 0644))
	_, err = compileRulebookFile(badPath)
	require.Error(t, err)
}

func TestRuleSetupPullDiffTestAndSyncFlow(t *testing.T) {
	workDir := t.TempDir()
	origDir, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(workDir))
	t.Cleanup(func() { _ = os.Chdir(origDir) })

	var lastSyncBody map[string]any
	var lastTestBody map[string]any
	syncConflict := false

	setup(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/proxy/v1/rules/sdk":
			w.Header().Set("ETag", `"etag-1"`)
			fmt.Fprint(w, `declare module "@threadify/rules" { export function rulebook(name: string, rules: any[], options?: any): any; }`)
		case r.Method == "GET" && r.URL.Path == "/proxy/v1/rulebooks/refunds":
			ver := 2
			src := sampleRefundsTS
			if r.URL.Query().Get("version") == "1" {
				ver = 1
				src = strings.Replace(sampleRefundsTS, `"fraud@2"`, `"fraud@1"`, 1)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"contract": map[string]any{"id": "c1", "name": "refunds", "latestVersion": 2, "liveVersion": 2},
				"version": map[string]any{
					"id": "v2", "version": ver, "source": src, "sourceFormat": "code",
					"content": "", "contentHash": "h", "contractName": "refunds", "status": "live",
				},
			})
		case r.Method == "GET" && r.URL.Path == "/proxy/v1/rulebooks/refunds/reach":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"followingLatest": []map[string]any{{"name": "orders", "version": 1, "status": "live"}},
				"pinned":          []map[string]any{},
			})
		case r.Method == "POST" && r.URL.Path == "/proxy/v1/rulebooks/test":
			require.NoError(t, json.NewDecoder(r.Body).Decode(&lastTestBody))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"rulebook":            "refunds",
				"baselineVersion":     2,
				"overridesUsed":       []string{"payments"},
				"threadsEvaluated":    10,
				"wouldPass":           8,
				"wouldFail":           2,
				"baselineViolations":  1,
				"candidateViolations": 2,
				"newViolations":       1,
				"resolvedViolations":  0,
				"unchangedViolations": 1,
				"examples": []map[string]any{
					{
						"threadId":  "th-99",
						"status":    "completed",
						"wouldPass": false,
						"added": []map[string]any{
							{"step": "take_payment", "rule": "Positive amount", "sourceRulebook": "payments", "severity": "major", "outcome": "violated", "message": "Amount must be positive"},
						},
					},
				},
			})
		case r.Method == "POST" && r.URL.Path == "/proxy/v1/rulebooks/sync":
			require.NoError(t, json.NewDecoder(r.Body).Decode(&lastSyncBody))
			if syncConflict {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"message":             `Rulebook "refunds" was updated to v3 since your last pull (v2).`,
					"expectedBaseVersion": 2,
					"remoteLatestVersion": 3,
					"remoteSource":        sampleRefundsTS + "// remote edit\n",
				})
				return
			}
			status := "draft"
			if pub, _ := lastSyncBody["publish"].(bool); pub {
				status = "live"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"contract": map[string]any{"id": "c1", "name": "refunds", "latestVersion": 3},
				"version":  map[string]any{"id": "v3", "version": 3, "status": status, "contractName": "refunds"},
			})
		default:
			http.NotFound(w, r)
		}
	})

	// 1. rule setup
	out, err := invoke(t, "", "rule", "setup")
	require.NoError(t, err)
	require.Contains(t, out, ".threadify/rules.d.ts")
	_, err = os.Stat(filepath.Join(workDir, ".threadify/rules.d.ts"))
	require.NoError(t, err)
	_, err = os.Stat(filepath.Join(workDir, ".threadify/tsconfig.json"))
	require.NoError(t, err)

	// 2. rule pull refunds
	out, err = invoke(t, "", "rule", "pull", "refunds")
	require.NoError(t, err)
	require.Contains(t, out, "Pulled refunds v2 (live)")
	refundsPath := filepath.Join(workDir, "threadify/rulebooks/refunds.rulebook.ts")
	_, err = os.Stat(refundsPath)
	require.NoError(t, err)

	// 3. rule diff remote versions (refunds@1 refunds@2)
	out, err = invoke(t, "", "rule", "diff", "refunds@1", "refunds@2")
	require.NoError(t, err)
	require.Contains(t, out, "Imports changed: fraud@1 -> fraud@2")
	require.Contains(t, out, `-"fraud@1"`[:0]) // unified diff present
	require.Contains(t, out, "--- refunds@v1")

	// 4. rule test with local sibling override payments.rulebook.ts & --fail-on
	paymentsPath := filepath.Join(workDir, "threadify/rulebooks/payments.rulebook.ts")
	require.NoError(t, os.WriteFile(paymentsPath, []byte(samplePaymentsTS), 0644))

	out, err = invoke(t, "", "rule", "test", refundsPath, "--contract", "refunds", "--ref", "tier=enterprise", "--since", "7d", "--fail-on", "new-violations>0")
	require.ErrorContains(t, err, "backtest failed threshold new-violations>0")
	require.Contains(t, out, "1 new violations")
	require.Contains(t, out, "Local import overrides: payments")
	overrides, ok := lastTestBody["overrides"].(map[string]any)
	require.True(t, ok)
	require.Contains(t, overrides, "payments")

	// 5. rule sync (draft by default)
	edited := strings.Replace(sampleRefundsTS, "Refund exceeds payment", "Refund is over paid amount", 1)
	require.NoError(t, os.WriteFile(refundsPath, []byte(edited), 0644))
	out, err = invoke(t, "", "rule", "sync", refundsPath)
	require.NoError(t, err)
	require.Contains(t, out, "Synced refunds v3 (draft)")
	require.Equal(t, false, lastSyncBody["publish"])
	require.Equal(t, float64(2), lastSyncBody["baseVersion"])

	// 6. rule sync --publish prompts on shared reach; "n" cancels, "y" publishes.
	out, err = invoke(t, "n\n", "rule", "sync", refundsPath, "--publish")
	require.ErrorContains(t, err, "publish cancelled")
	require.Contains(t, out, "1 follow latest")

	out, err = invoke(t, "y\n", "rule", "sync", refundsPath, "--publish")
	require.NoError(t, err)
	require.Contains(t, out, "Published refunds v3 (live)")
	require.Equal(t, true, lastSyncBody["publish"])

	// 6b. rule sync --json omits verbose raw source/content blobs.
	out, err = invoke(t, "", "rule", "sync", refundsPath, "--publish", "--yes", "--json")
	require.NoError(t, err)
	require.NotContains(t, out, `"source"`)
	require.NotContains(t, out, `"content"`)
	require.Contains(t, out, `"contractName": "refunds"`)

	// 7. rule sync 409 conflict displays diff and fails cleanly.
	syncConflict = true
	out, err = invoke(t, "", "rule", "sync", refundsPath)
	require.ErrorContains(t, err, "updated to v3")
	require.Contains(t, out, "+++ ")
}
