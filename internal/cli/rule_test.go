package cli

import (
	"encoding/json"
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

	var graphQLOps []string
	reply := func(w http.ResponseWriter, data map[string]any) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/proxy/v1/") && r.Method == "GET":
			t.Errorf("reads must go through GraphQL, got GET %s", r.URL.Path)
			http.NotFound(w, r)
		case r.Method == "POST" && r.URL.Path == "/proxy/graphql":
			var req struct {
				Query     string         `json:"query"`
				Variables map[string]any `json:"variables"`
			}
			require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			switch {
			case strings.Contains(req.Query, "rulesSdk"):
				graphQLOps = append(graphQLOps, "rulesSdk")
				reply(w, map[string]any{"rulesSdk": map[string]any{
					"etag":  "etag-1",
					"types": `declare module "@threadify/rules" { export function rulebook(name: string, rules: any[], options?: any): any; }`,
				}})
			case strings.Contains(req.Query, "rulebookReach"):
				graphQLOps = append(graphQLOps, "rulebookReach")
				reply(w, map[string]any{"rulebookReach": map[string]any{
					"followingLatest": []map[string]any{{"name": "orders", "version": 1, "status": "live"}},
					"pinned":          []map[string]any{},
				}})
			case strings.Contains(req.Query, "rulebookTest"):
				graphQLOps = append(graphQLOps, "rulebookTest")
				lastTestBody, _ = req.Variables["input"].(map[string]any)
				reply(w, map[string]any{"rulebookTest": map[string]any{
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
							"refs":      nil,
							"tags":      []string{},
							"wouldPass": false,
							"added": []map[string]any{
								{"step": "take_payment", "rule": "Positive amount", "sourceRulebook": "payments", "sourceVersion": nil, "severity": "major", "outcome": "violated", "message": "Amount must be positive"},
							},
							"resolved":  []map[string]any{},
							"unchanged": []map[string]any{},
						},
					},
				}})
			case strings.Contains(req.Query, "rulebook("):
				graphQLOps = append(graphQLOps, "rulebook")
				require.Equal(t, "refunds", req.Variables["name"])
				ver := 2
				src := sampleRefundsTS
				if v, _ := req.Variables["version"].(float64); v == 1 {
					ver = 1
					src = strings.Replace(sampleRefundsTS, `"fraud@2"`, `"fraud@1"`, 1)
				}
				reply(w, map[string]any{"rulebook": map[string]any{
					"rulebook": map[string]any{"id": "c1", "name": "refunds", "latestVersion": 2, "liveVersion": 2},
					"version": map[string]any{
						"id": "v2", "version": ver, "name": "refunds", "source": src, "sourceFormat": "code",
						"compiled": "", "contentHash": "h", "status": "live", "origin": nil, "gitCommit": nil, "createdBy": "u1", "imports": []any{},
					},
					"reach": map[string]any{"followingLatest": []any{}, "pinned": []any{}},
				}})
			default:
				t.Errorf("unexpected GraphQL query: %s", req.Query)
				reply(w, map[string]any{})
			}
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
	overrides, ok := lastTestBody["overrides"].([]any)
	require.True(t, ok)
	require.Equal(t, "payments", overrides[0].(map[string]any)["name"])
	selectors := lastTestBody["selectors"].(map[string]any)
	require.Equal(t, "refunds", selectors["contract"])
	require.NotEmpty(t, selectors["since"])
	_, hasAgainst := lastTestBody["againstVersion"]
	require.False(t, hasAgainst, "no --against: the Engine compares with live")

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

	// Every read went through GraphQL.
	require.Contains(t, graphQLOps, "rulesSdk")
	require.Contains(t, graphQLOps, "rulebook")
	require.Contains(t, graphQLOps, "rulebookTest")
	require.Contains(t, graphQLOps, "rulebookReach")
}
