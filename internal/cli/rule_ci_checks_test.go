package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func writeTempRulebook(t *testing.T, dir, name, body string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o755))
	p := filepath.Join(dir, name+".rulebook.ts")
	require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
	return p
}

func TestRuleTestMultiFailOnOrderIndependenceStrictAndMinThreads(t *testing.T) {
	var mockResp backtestRespDTO
	var syncHits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/rulebooks/sync" {
			syncHits.Add(1)
			w.WriteHeader(http.StatusOK)
			return
		}
		var req struct{ Query string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		if strings.Contains(req.Query, "rulesSdk") {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"rulesSdk": map[string]string{"etag": "e1", "types": `declare module "@threadify/rules" { export function rulebook(n: string, r: any[], o?: any): any; export function buildRule(n: string, o: any): any; }`},
			}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"rulebookTest": mockResp}})
	}))
	defer srv.Close()

	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("THREADIFY_CLI_CONFIG", filepath.Join(root, "cli.yaml"))
	t.Setenv("THREADIFY_API_URL", srv.URL)
	t.Setenv("THREADIFY_API_KEY", "tfy_test_key")

	rbFile := writeTempRulebook(t, "threadify/rulebooks", "release_process", `import { rulebook, buildRule } from "@threadify/rules";
export default rulebook("release_process", [
  buildRule("require-review", { on: "release", check() {} }),
]);`)

	// 1. Two thresholds, 4 new violations and 0 deprecated imports -> fails whichever threshold appears first!
	v1 := 1
	mockResp = backtestRespDTO{
		Rulebook: "release_process", ResolvedRulebook: "release_process", BaselineVersion: &v1,
		ThreadsMatched: 24, ThreadsEvaluated: 24, WouldPass: 20, WouldFail: 4,
		CandidateViolations: 4, NewViolations: 4,
		Candidate: backtestSideSummaryDTO{Matched: 24, Evaluated: 24},
		Baseline:  &backtestSideSummaryDTO{Matched: 24, Evaluated: 24},
	}
	_, err := invoke(t, "", "rule", "test", rbFile, "--fail-on", "new-violations>0", "--fail-on", "deprecated-imports")
	require.ErrorContains(t, err, "new-violations>0 (actual: 4)")

	_, err = invoke(t, "", "rule", "test", rbFile, "--fail-on", "deprecated-imports", "--fail-on", "new-violations>0")
	require.ErrorContains(t, err, "new-violations>0 (actual: 4)")

	// When BOTH thresholds trip, EVERY failed condition is printed in one run.
	mockResp.DeprecatedImports = []deprecatedImportWarningDTO{{Name: "old_policy", Version: &v1}}
	_, err = invoke(t, "", "rule", "test", rbFile, "--fail-on", "deprecated-imports", "--fail-on", "new-violations>0")
	require.Error(t, err)
	require.Contains(t, err.Error(), "deprecated-imports")
	require.Contains(t, err.Error(), "new-violations>0 (actual: 4)")

	// 2. Empty selection: exploratory run passes (exit 0); --strict and --min-threads fail explicitly!
	mockResp = backtestRespDTO{Rulebook: "release_process", ResolvedRulebook: "release_process"}
	out, err := invoke(t, "", "rule", "test", rbFile)
	require.NoError(t, err)
	require.Contains(t, out, "no threads matched")

	_, err = invoke(t, "", "rule", "test", rbFile, "--strict")
	require.ErrorContains(t, err, "no matching threads found")

	_, err = invoke(t, "", "rule", "test", rbFile, "--min-threads", "5")
	require.ErrorContains(t, err, "required at least 5")

	// 3. Incomplete baseline or missing mandatory trigger evidence fails --strict and states why.
	mockResp = backtestRespDTO{
		Rulebook: "release_process", ThreadsMatched: 24, ThreadsEvaluated: 24, WouldPass: 24,
		Candidate: backtestSideSummaryDTO{Matched: 24, Evaluated: 24, Incomplete: 24, MissingEvidence: []string{"before_decision"}},
		Baseline:  &backtestSideSummaryDTO{Matched: 24, Evaluated: 24, Errored: 1},
	}
	_, err = invoke(t, "", "rule", "test", rbFile, "--strict")
	require.Error(t, err)
	require.Contains(t, err.Error(), "24 candidate thread(s) had incomplete evidence (before_decision)")
	require.Contains(t, err.Error(), "1 baseline thread(s) had replay errors")

	// 4. Invalid --fail-on on rule sync fails BEFORE uploading or mutating lockfile!
	_, err = invoke(t, "", "rule", "sync", rbFile, "--fail-on", "bad-expr???")
	require.ErrorContains(t, err, "invalid --fail-on")
	require.Equal(t, int32(0), syncHits.Load(), "rule sync must validate --fail-on before uploading")

	// 5. Per-side truncation is printed explicitly when candidate/baseline are truncated.
	mockResp = backtestRespDTO{
		Rulebook: "release_process", ThreadsMatched: 600, ThreadsEvaluated: 500, Truncated: true, WouldPass: 500,
		Candidate: backtestSideSummaryDTO{Matched: 600, Evaluated: 500, Truncated: true},
		Baseline:  &backtestSideSummaryDTO{Matched: 600, Evaluated: 500, Truncated: true},
	}
	out, err = invoke(t, "", "rule", "test", rbFile, "--min-threads", "100", "--strict")
	require.NoError(t, err)
	require.Contains(t, out, "Candidate completeness: truncated (500/600 evaluated)")
	require.Contains(t, out, "Baseline completeness: truncated (500/600 evaluated)")
}

func TestDiscoverLocalOverridesSkipsVersionPinnedImports(t *testing.T) {
	dir := t.TempDir()
	writeTempRulebook(t, dir, "org_policy", `import { rulebook, buildRule } from "@threadify/rules";
export default rulebook("org_policy", [buildRule("r1", { on: "s1", check() {} })]);`)
	writeTempRulebook(t, dir, "shared_unpinned", `import { rulebook, buildRule } from "@threadify/rules";
export default rulebook("shared_unpinned", [buildRule("r2", { on: "s1", check() {} })]);`)
	rootFile := writeTempRulebook(t, dir, "app", `import { rulebook } from "@threadify/rules";
export default rulebook("app", [], { imports: ["org_policy@1", "shared_unpinned"] });`)

	comp, err := compileRulebookFile(rootFile)
	require.NoError(t, err)
	overrides, err := discoverLocalOverrides(rootFile, comp.Imports)
	require.NoError(t, err)
	require.Contains(t, overrides, "shared_unpinned")
	require.NotContains(t, overrides, "org_policy", "pinned import org_policy@1 must not be clobbered by local working tree")
}

func TestRuleTestDecisionMockAndRedecideFlags(t *testing.T) {
	var receivedInput map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var req struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		if strings.Contains(req.Query, "rulesSdk") {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"rulesSdk": map[string]string{"etag": "e1", "types": `declare module "@threadify/rules" { export function rulebook(n: string, r: any[], o?: any): any; export function buildRule(n: string, o: any): any; }`},
			}})
			return
		}
		receivedInput, _ = req.Variables["input"].(map[string]any)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"rulebookTest": backtestRespDTO{
			Rulebook: "refunds", ResolvedRulebook: "refunds",
			ThreadsMatched: 3, ThreadsEvaluated: 3, WouldPass: 3,
			Candidate: backtestSideSummaryDTO{Matched: 3, Evaluated: 3},
		}}})
	}))
	defer srv.Close()

	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("THREADIFY_CLI_CONFIG", filepath.Join(root, "cli.yaml"))
	t.Setenv("THREADIFY_API_URL", srv.URL)
	t.Setenv("THREADIFY_API_KEY", "tfy_test_key")

	rbFile := writeTempRulebook(t, "threadify/rulebooks", "refunds", `import { rulebook, buildRule } from "@threadify/rules";
export default rulebook("refunds", [
  buildRule("fraud-gate", { before: "issue_refund", check() {} }),
]);`)
	mockFile := filepath.Join(root, "mock-decisions.json")
	require.NoError(t, os.WriteFile(mockFile, []byte(`{"fraud-gate":{"suspicious":false}}`), 0o644))

	out, err := invoke(t, "", "rule", "test", rbFile, "--mock-decisions", mockFile, "--redecide")
	require.NoError(t, err)
	require.Contains(t, out, "3 of 3 threads would pass")
	require.Equal(t, true, receivedInput["redecide"])
	mocks, ok := receivedInput["mockDecisions"].(map[string]any)
	require.True(t, ok, "expected mockDecisions map in GraphQL input: %+v", receivedInput)
	require.Equal(t, map[string]any{"suspicious": false}, mocks["fraud-gate"])

	// Inline JSON also works without --redecide.
	receivedInput = nil
	_, err = invoke(t, "", "rule", "test", rbFile, "--mock-decisions", `{"suspicious":true}`)
	require.NoError(t, err)
	_, hasRedecide := receivedInput["redecide"]
	require.False(t, hasRedecide)
	require.Equal(t, map[string]any{"suspicious": true}, receivedInput["mockDecisions"])
}
