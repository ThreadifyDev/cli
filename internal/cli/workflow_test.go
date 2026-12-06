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
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWorkflowInitAndOfflineSetup(t *testing.T) {
	tmp := t.TempDir()
	wd, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(tmp))
	t.Cleanup(func() { _ = os.Chdir(wd) })

	// Offline setup writes embedded workflows.d.ts and isolated tsconfig
	var out, errOut bytes.Buffer
	require.NoError(t, Run(context.Background(), []string{"workflow", "setup"}, strings.NewReader(""), &out, &errOut))
	dtsBytes, err := os.ReadFile(filepath.Join(tmp, ".threadify", "workflows.d.ts"))
	require.NoError(t, err)
	require.Contains(t, string(dtsBytes), `declare module "@threadify/workflows"`)

	// Init creates starter and compiles cleanly
	out.Reset()
	errOut.Reset()
	require.NoError(t, Run(context.Background(), []string{"workflow", "init", "notify-slack", "--json"}, strings.NewReader(""), &out, &errOut))
	starterPath := filepath.Join(tmp, "threadify", "workflows", "notify-slack.workflow.ts")
	require.FileExists(t, starterPath)
	require.FileExists(t, filepath.Join(tmp, "threadify", "workflows", "tsconfig.json"))

	compiled, err := compileWorkflowFile(starterPath)
	require.NoError(t, err)
	require.Equal(t, "notify-slack", compiled.Name)
	require.Equal(t, []string{"notify_downstream"}, compiled.DeclaredSteps)

	// Re-init fails without overwriting
	err = Run(context.Background(), []string{"workflow", "init", "notify-slack"}, strings.NewReader(""), &out, &errOut)
	require.Error(t, err)
	require.Contains(t, err.Error(), "already exists")

	// Mixed app directory safety: setup never clobbers mixed TS directory
	mixedDir := filepath.Join(tmp, "src")
	require.NoError(t, os.MkdirAll(mixedDir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(mixedDir, "app.ts"), []byte("export const x = 1;"), 0644))
	createdPath, created, err := installWorkflowDirConfig(tmp, mixedDir, filepath.Join(tmp, ".threadify", "workflows.d.ts"))
	require.NoError(t, err)
	require.False(t, created)
	require.Empty(t, createdPath)
}

func TestCompileWorkflowRejectsForbiddenImports(t *testing.T) {
	for _, pkg := range []string{"@threadify/sdk", "@threadify/rules", "@threadify/profiles"} {
		t.Run(pkg, func(t *testing.T) {
			src := `import { x } from "` + pkg + `";
import { workflow } from "@threadify/workflows";
export default workflow("bad", { run() {} });`
			_, err := compileWorkflowSource(src, "bad.workflow.ts")
			require.Error(t, err)
			require.Contains(t, err.Error(), pkg)
		})
	}
}

type fakeWorkflowEngine struct {
	mu        sync.Mutex
	workflows map[string]*workflowDefDTO
	versions  map[string]map[int]*workflowVersionDTO
	runs      []workflowRunDTO
	graph     workflowFlowGraphDTO
}

func newFakeWorkflowEngine() *fakeWorkflowEngine {
	return &fakeWorkflowEngine{
		workflows: map[string]*workflowDefDTO{},
		versions:  map[string]map[int]*workflowVersionDTO{},
	}
}

func (e *fakeWorkflowEngine) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		defer e.mu.Unlock()

		switch {
		case r.Method == "GET" && r.URL.Path == "/workflows/sdk":
			w.Header().Set("ETag", `"wf-sdk-v1"`)
			_, _ = w.Write([]byte(embeddedWorkflowsDTS))
			return

		case r.Method == "POST" && r.URL.Path == "/v1/workflows/sync":
			var req workflowSyncRequest
			require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			name := extractWorkflowName(req.Source, req.Compiled)
			steps := extractWorkflowDeclaredSteps(req.Compiled)
			hash := hashText(req.Source + "\x00" + req.Compiled)
			wf, ok := e.workflows[name]
			if !ok {
				status := "draft"
				var liveVer *int
				if req.Publish {
					status = "live"
					v := 1
					liveVer = &v
				}
				wf = &workflowDefDTO{ID: "wf-" + name, Name: name, LatestVersion: 1, LiveVersion: liveVer}
				ver := &workflowVersionDTO{
					ID: "wv-" + name + "-1", WorkflowID: wf.ID, Name: name, Version: 1,
					Status: status, Source: req.Source, Compiled: req.Compiled, ContentHash: hash, DeclaredSteps: steps,
				}
				e.workflows[name] = wf
				e.versions[name] = map[int]*workflowVersionDTO{1: ver}
				_ = json.NewEncoder(w).Encode(workflowSyncRespDTO{Workflow: *wf, Version: *ver, Created: true})
				return
			}
			if !req.Force && req.BaseVersion != nil && *req.BaseVersion != wf.LatestVersion {
				w.WriteHeader(409)
				_ = json.NewEncoder(w).Encode(workflowConflictDTO{
					Message:             "conflict",
					ExpectedBaseVersion: *req.BaseVersion,
					RemoteLatestVersion: wf.LatestVersion,
				})
				return
			}
			next := wf.LatestVersion + 1
			wf.LatestVersion = next
			status := "draft"
			if req.Publish {
				status = "live"
				wf.LiveVersion = &next
			}
			ver := &workflowVersionDTO{
				ID: "wv-" + name + "-next", WorkflowID: wf.ID, Name: name, Version: next,
				Status: status, Source: req.Source, Compiled: req.Compiled, ContentHash: hash, DeclaredSteps: steps,
			}
			e.versions[name][next] = ver
			_ = json.NewEncoder(w).Encode(workflowSyncRespDTO{Workflow: *wf, Version: *ver, Created: false})
			return

		case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/v1/workflows/") && strings.HasSuffix(r.URL.Path, "/status"):
			parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
			name := parts[2]
			wf := e.workflows[name]
			ver := e.versions[name][wf.LatestVersion]
			ver.Status = "live"
			lv := ver.Version
			wf.LiveVersion = &lv
			_ = json.NewEncoder(w).Encode(workflowDetailDTO{Workflow: *wf, Version: *ver})
			return

		case r.Method == "POST" && r.URL.Path == "/v1/workflows/test":
			var req struct {
				Compiled string         `json:"compiled"`
				MockHTTP map[string]any `json:"mockHttp"`
			}
			require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			name := extractWorkflowName("", req.Compiled)
			steps := extractWorkflowDeclaredSteps(req.Compiled)
			var testSteps []workflowTestStepDTO
			for i, s := range steps {
				testSteps = append(testSteps, workflowTestStepDTO{
					Seq: i + 1, StepName: s, IdempotencyKey: "wf:dry:" + s, Context: map[string]any{"ok": true},
				})
			}
			_ = json.NewEncoder(w).Encode(workflowTestRespDTO{
				Workflow:      name,
				DeclaredSteps: steps,
				Steps:         testSteps,
				HTTPCalls:     []workflowTestHTTPCallDTO{{Seq: 1, StepName: "post_slack", Method: "POST", URL: "https://hooks.slack.com/t", Status: 200, Mocked: len(req.MockHTTP) > 0}},
				ExtractedRefs: map[string]string{"slack_msg": "m1"},
				DurationMs:    4,
			})
			return

		case r.Method == "POST" && r.URL.Path == "/graphql":
			var req struct {
				Query     string         `json:"query"`
				Variables map[string]any `json:"variables"`
			}
			require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			switch {
			case strings.Contains(req.Query, "workflowFlowGraph"):
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"workflowFlowGraph": e.graph}})
			case strings.Contains(req.Query, "workflowRuns"):
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"workflowRuns": e.runs}})
			case strings.Contains(req.Query, "workflows("):
				var items []workflowDefDTO
				for _, wf := range e.workflows {
					items = append(items, *wf)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
					"workflows": workflowListDTO{Items: items, TotalCount: len(items)},
				}})
			case strings.Contains(req.Query, "workflow("):
				name, _ := req.Variables["name"].(string)
				wf := e.workflows[name]
				if wf == nil {
					_ = json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]string{{"message": `Workflow "` + name + `" not found`}}})
					return
				}
				verNum := wf.LatestVersion
				if v, ok := req.Variables["version"].(float64); ok && v > 0 {
					verNum = int(v)
				}
				ver := e.versions[name][verNum]
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
					"workflow": workflowDetailDTO{Workflow: *wf, Version: *ver},
				}})
			}
			return
		}
		w.WriteHeader(404)
	}
}

func TestWorkflowEndToEndCLICommands(t *testing.T) {
	eng := newFakeWorkflowEngine()
	eng.runs = []workflowRunDTO{
		{ID: "run-1", WorkflowName: "notify_slack", WorkflowVersion: 1, Status: "completed", TriggerType: "step.success", TriggerThreadID: "th-1"},
	}
	eng.graph = workflowFlowGraphDTO{
		Contract: "orders",
		Summary:  flowGraphSummaryDTO{Rulebooks: 1, Rules: 2, Workflows: 1, Inputs: 1, Steps: 2},
		Nodes: []flowGraphNodeDTO{
			{ID: "input:orders:checkout", Kind: "input", Label: "checkout", Contract: "orders"},
			{ID: "step:orders:order_paid", Kind: "step", Label: "order_paid", Contract: "orders"},
			{ID: "rule:orders:check_paid", Kind: "rule", Label: "orders.check_paid", Contract: "orders"},
			{ID: "workflow:notify_slack", Kind: "workflow", Label: "notify_slack", Status: "live", Version: 1},
			{ID: "step:orders:customer_notified", Kind: "step", Label: "customer_notified", Contract: "orders"},
			{ID: "rule:orders:check_notified", Kind: "rule", Label: "orders.check_notified", Contract: "orders"},
		},
		Edges: []flowGraphEdgeDTO{
			{From: "input:orders:checkout", To: "step:orders:order_paid", Kind: "maps_to_step"},
			{From: "step:orders:order_paid", To: "rule:orders:check_paid", Kind: "evaluates_rule", Label: "on"},
			{From: "rule:orders:check_paid", To: "workflow:notify_slack", Kind: "triggers_workflow", Label: "triggerWorkflow"},
			{From: "workflow:notify_slack", To: "step:orders:customer_notified", Kind: "records_step", Label: "workflow/notify_slack"},
			{From: "step:orders:customer_notified", To: "rule:orders:check_notified", Kind: "evaluates_rule", Label: "on"},
		},
		Warnings: []flowGraphWarningDTO{
			{Code: "potential_cycle", Severity: "warning", Message: "cycle detected"},
		},
	}

	srv := httptest.NewServer(eng.handler(t))
	defer srv.Close()

	tmp := t.TempDir()
	wd, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(tmp))
	t.Cleanup(func() { _ = os.Chdir(wd) })

	t.Setenv("THREADIFY_ENGINE_URL", srv.URL)
	t.Setenv("THREADIFY_API_KEY", "test-key")

	wfDir := filepath.Join(tmp, "threadify", "workflows")
	require.NoError(t, os.MkdirAll(wfDir, 0755))
	wfPath := filepath.Join(wfDir, "notify_slack.workflow.ts")
	src1 := `import { workflow } from "@threadify/workflows";
export default workflow("notify_slack", {
  async run(ctx) {
    await ctx.step("post_slack", async () => ({ ok: true, orderId: ctx.input.orderId }));
  }
});
`
	require.NoError(t, os.WriteFile(wfPath, []byte(src1), 0644))

	run := func(stdin string, args ...string) string {
		var out, errOut bytes.Buffer
		err := Run(context.Background(), args, strings.NewReader(stdin), &out, &errOut)
		require.NoError(t, err, "args=%v stderr=%s", args, errOut.String())
		return out.String()
	}

	// 1. workflow test with --input
	testOut := run("", "workflow", "test", wfPath, "--input", `{"orderId":"ord_1"}`, "--mock-http", `{"https://hooks.slack.com/t":{"status":200}}`, "--json")
	require.Contains(t, testOut, `"post_slack"`)
	require.Contains(t, testOut, `"mocked": true`)

	// 2. workflow sync (single file draft) + publish
	syncOut := run("", "workflow", "sync", wfPath, "--json")
	require.Contains(t, syncOut, `"status": "draft"`)
	pubOut := run("", "workflow", "publish", "notify_slack", "--version", "1", "--json")
	require.Contains(t, pubOut, `"status": "live"`)

	// 3. Edit locally -> diff -> folder sync with --yes --publish
	src2 := strings.ReplaceAll(src1, `"post_slack"`, `"post_slack_v2"`)
	require.NoError(t, os.WriteFile(wfPath, []byte(src2), 0644))

	diffOut := run("", "workflow", "diff", wfPath)
	require.Contains(t, diffOut, `post_slack_v2`)

	folderOut := run("", "workflow", "sync", wfDir, "--yes", "--publish", "--json")
	require.Contains(t, folderOut, `"synced": 1`)

	// 4. Remote diff v1 vs v2
	remoteDiff := run("", "workflow", "diff", "notify_slack@v1", "notify_slack@v2")
	require.Contains(t, remoteDiff, `post_slack_v2`)

	// 5. Pull
	require.NoError(t, os.Remove(wfPath))
	pullOut := run("", "workflow", "pull", "notify_slack", "--dir", wfDir, "--json")
	require.Contains(t, pullOut, `"version": 2`)
	require.FileExists(t, wfPath)

	// 6. Runs
	runsOut := run("", "workflow", "runs", "notify_slack")
	require.Contains(t, runsOut, "run-1")
	require.Contains(t, runsOut, "completed")

	// 7. Graph (ASCII tree & JSON)
	graphText := run("", "workflow", "graph", "--contract", "orders")
	require.Contains(t, graphText, "System Flow Graph (orders)")
	require.Contains(t, graphText, "triggerWorkflow")
	require.Contains(t, graphText, "notify_slack")
	require.Contains(t, graphText, "customer_notified")
	require.Contains(t, graphText, "orders.check_notified")
	require.Contains(t, graphText, "potential_cycle")

	graphJSON := run("", "workflow", "graph", "--contract", "orders", "--include-drafts", "--json")
	require.Contains(t, graphJSON, `"workflow:notify_slack"`)
}
