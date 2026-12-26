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

func TestJobInitAndOfflineSetup(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("THREADIFY_CLI_CONFIG", filepath.Join(tmp, "cli.yaml"))
	t.Setenv("THREADIFY_API_URL", "")
	t.Setenv("THREADIFY_ENGINE_URL", "")
	t.Setenv("THREADIFY_API_KEY", "")
	wd, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(tmp))
	t.Cleanup(func() { _ = os.Chdir(wd) })

	// Offline setup writes embedded jobs.d.ts and isolated tsconfig
	var out, errOut bytes.Buffer
	require.NoError(t, Run(context.Background(), []string{"job", "setup"}, strings.NewReader(""), &out, &errOut))
	dtsBytes, err := os.ReadFile(filepath.Join(tmp, ".threadify", "jobs.d.ts"))
	require.NoError(t, err)
	require.Contains(t, string(dtsBytes), `declare module "@threadify/jobs"`)
	require.Contains(t, string(dtsBytes), `readonly decide: JobDecide;`)
	require.Contains(t, string(dtsBytes), `JobRepoHandle`)
	require.Contains(t, string(dtsBytes), `JobDocHandle`)
	require.Contains(t, string(dtsBytes), `DecisionQuestion`)

	// Init creates starter and compiles cleanly
	out.Reset()
	errOut.Reset()
	require.NoError(t, Run(context.Background(), []string{"job", "init", "notify-slack", "--json"}, strings.NewReader(""), &out, &errOut))
	starterPath := filepath.Join(tmp, "threadify", "jobs", "notify-slack.job.ts")
	require.FileExists(t, starterPath)
	require.FileExists(t, filepath.Join(tmp, "threadify", "jobs", "tsconfig.json"))

	compiled, err := compileJobFile(starterPath)
	require.NoError(t, err)
	require.Equal(t, "notify-slack", compiled.Name)
	require.Equal(t, []string{"notify_downstream"}, compiled.DeclaredSteps)

	// Re-init fails without overwriting
	err = Run(context.Background(), []string{"job", "init", "notify-slack"}, strings.NewReader(""), &out, &errOut)
	require.Error(t, err)
	require.Contains(t, err.Error(), "already exists")

	// Mixed app directory safety: setup never clobbers mixed TS directory
	mixedDir := filepath.Join(tmp, "src")
	require.NoError(t, os.MkdirAll(mixedDir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(mixedDir, "app.ts"), []byte("export const x = 1;"), 0644))
	createdPath, created, err := installJobDirConfig(tmp, mixedDir, filepath.Join(tmp, ".threadify", "jobs.d.ts"))
	require.NoError(t, err)
	require.False(t, created)
	require.Empty(t, createdPath)
}

func TestCompileJobRejectsForbiddenImports(t *testing.T) {
	for _, pkg := range []string{"@threadify/sdk", "@threadify/rules", "@threadify/profiles"} {
		t.Run(pkg, func(t *testing.T) {
			src := `import { x } from "` + pkg + `";
import { job } from "@threadify/jobs";
export default job("bad", { run() {} });`
			_, err := compileJobSource(src, "bad.job.ts")
			require.Error(t, err)
			require.Contains(t, err.Error(), pkg)
		})
	}
}

type fakeJobEngine struct {
	mu       sync.Mutex
	jobs     map[string]*jobDefDTO
	versions map[string]map[int]*jobVersionDTO
	runs     []jobRunDTO
	graph    jobFlowGraphDTO
}

func newFakeJobEngine() *fakeJobEngine {
	return &fakeJobEngine{
		jobs:     map[string]*jobDefDTO{},
		versions: map[string]map[int]*jobVersionDTO{},
	}
}

func (e *fakeJobEngine) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		defer e.mu.Unlock()

		switch {
		case r.Method == "GET" && r.URL.Path == "/jobs/sdk":
			w.Header().Set("ETag", `"wf-sdk-v1"`)
			_, _ = w.Write([]byte(embeddedJobsDTS))
			return

		case r.Method == "POST" && r.URL.Path == "/v1/jobs/sync":
			var req jobSyncRequest
			require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			d := parseDefinition(req.Source, req.Compiled, "job")
			name := d.name
			steps := d.callbackNames(d.field(d.options, "run"), "step")
			hash := hashText(req.Source + "\x00" + req.Compiled)
			wf, ok := e.jobs[name]
			if !ok {
				status := "draft"
				var liveVer *int
				if req.Publish {
					status = "live"
					v := 1
					liveVer = &v
				}
				wf = &jobDefDTO{ID: "wf-" + name, Name: name, LatestVersion: 1, LiveVersion: liveVer}
				ver := &jobVersionDTO{
					ID: "wv-" + name + "-1", JobID: wf.ID, Name: name, Version: 1,
					Status: status, Source: req.Source, Compiled: req.Compiled, ContentHash: hash, DeclaredSteps: steps,
				}
				e.jobs[name] = wf
				e.versions[name] = map[int]*jobVersionDTO{1: ver}
				_ = json.NewEncoder(w).Encode(jobSyncRespDTO{Job: *wf, Version: *ver, Created: true})
				return
			}
			if !req.Force && req.BaseVersion != nil && *req.BaseVersion != wf.LatestVersion {
				w.WriteHeader(409)
				_ = json.NewEncoder(w).Encode(jobConflictDTO{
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
			ver := &jobVersionDTO{
				ID: "wv-" + name + "-next", JobID: wf.ID, Name: name, Version: next,
				Status: status, Source: req.Source, Compiled: req.Compiled, ContentHash: hash, DeclaredSteps: steps,
			}
			e.versions[name][next] = ver
			_ = json.NewEncoder(w).Encode(jobSyncRespDTO{Job: *wf, Version: *ver, Created: false})
			return

		case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/v1/jobs/") && strings.HasSuffix(r.URL.Path, "/status"):
			parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
			name := parts[2]
			wf := e.jobs[name]
			ver := e.versions[name][wf.LatestVersion]
			ver.Status = "live"
			lv := ver.Version
			wf.LiveVersion = &lv
			_ = json.NewEncoder(w).Encode(jobDetailDTO{Job: *wf, Version: *ver})
			return

		case r.Method == "POST" && r.URL.Path == "/v1/jobs/test":
			var req struct {
				Compiled string         `json:"compiled"`
				MockHTTP map[string]any `json:"mockHttp"`
			}
			require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			d := parseDefinition("", req.Compiled, "job")
			name := d.name
			steps := d.callbackNames(d.field(d.options, "run"), "step")
			var testSteps []jobTestStepDTO
			for i, s := range steps {
				testSteps = append(testSteps, jobTestStepDTO{
					Seq: i + 1, StepName: s, IdempotencyKey: "wf:dry:" + s, Context: map[string]any{"ok": true},
				})
			}
			_ = json.NewEncoder(w).Encode(jobTestRespDTO{
				Job:           name,
				DeclaredSteps: steps,
				Steps:         testSteps,
				HTTPCalls:     []jobTestHTTPCallDTO{{Seq: 1, StepName: "post_slack", Method: "POST", URL: "https://hooks.slack.com/t", Status: 200, Mocked: len(req.MockHTTP) > 0}},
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
			case strings.Contains(req.Query, "jobFlowGraph"):
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"jobFlowGraph": e.graph}})
			case strings.Contains(req.Query, "jobRuns"):
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"jobRuns": e.runs}})
			case strings.Contains(req.Query, "jobs("):
				var items []jobDefDTO
				for _, wf := range e.jobs {
					items = append(items, *wf)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
					"jobs": jobListDTO{Items: items, TotalCount: len(items)},
				}})
			case strings.Contains(req.Query, "job("):
				name, _ := req.Variables["name"].(string)
				wf := e.jobs[name]
				if wf == nil {
					_ = json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]string{{"message": `Job "` + name + `" not found`}}})
					return
				}
				verNum := wf.LatestVersion
				if v, ok := req.Variables["version"].(float64); ok && v > 0 {
					verNum = int(v)
				}
				ver := e.versions[name][verNum]
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
					"job": jobDetailDTO{Job: *wf, Version: *ver},
				}})
			}
			return
		}
		w.WriteHeader(404)
	}
}

func TestJobEndToEndCLICommands(t *testing.T) {
	eng := newFakeJobEngine()
	eng.runs = []jobRunDTO{
		{ID: "run-1", JobName: "notify_slack", JobVersion: 1, Status: "completed", TriggerType: "step.success", TriggerThreadID: "th-1"},
	}
	eng.graph = jobFlowGraphDTO{
		Rulebook: "orders",
		Summary:  flowGraphSummaryDTO{Rulebooks: 1, Rules: 2, Jobs: 1, Inputs: 1, Steps: 2},
		Nodes: []flowGraphNodeDTO{
			{ID: "input:orders:checkout", Kind: "input", Label: "checkout", Rulebook: "orders"},
			{ID: "step:orders:order_paid", Kind: "step", Label: "order_paid", Rulebook: "orders"},
			{ID: "rule:orders:check_paid", Kind: "rule", Label: "orders.check_paid", Rulebook: "orders"},
			{ID: "job:notify_slack", Kind: "job", Label: "notify_slack", Status: "live", Version: 1},
			{ID: "step:orders:customer_notified", Kind: "step", Label: "customer_notified", Rulebook: "orders"},
			{ID: "rule:orders:check_notified", Kind: "rule", Label: "orders.check_notified", Rulebook: "orders"},
		},
		Edges: []flowGraphEdgeDTO{
			{From: "input:orders:checkout", To: "step:orders:order_paid", Kind: "maps_to_step"},
			{From: "step:orders:order_paid", To: "rule:orders:check_paid", Kind: "evaluates_rule", Label: "on"},
			{From: "rule:orders:check_paid", To: "job:notify_slack", Kind: "triggers_job", Label: "triggerStep"},
			{From: "job:notify_slack", To: "step:orders:customer_notified", Kind: "records_step", Label: "job/notify_slack"},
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

	wfDir := filepath.Join(tmp, "threadify", "jobs")
	require.NoError(t, os.MkdirAll(wfDir, 0755))
	wfPath := filepath.Join(wfDir, "notify_slack.job.ts")
	src1 := `import { job } from "@threadify/jobs";
export default job("notify_slack", {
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

	// 1. job test with --input
	testOut := run("", "job", "test", wfPath, "--input", `{"orderId":"ord_1"}`, "--mock-http", `{"https://hooks.slack.com/t":{"status":200}}`, "--json")
	require.Contains(t, testOut, `"post_slack"`)
	require.Contains(t, testOut, `"mocked": true`)

	// 2. job sync (single file draft) + publish
	syncOut := run("", "job", "sync", wfPath, "--json")
	require.Contains(t, syncOut, `"status": "draft"`)
	pubOut := run("", "job", "publish", "notify_slack", "--version", "1", "--json")
	require.Contains(t, pubOut, `"status": "live"`)

	// 3. Edit locally -> diff -> folder sync with --yes --publish
	src2 := strings.ReplaceAll(src1, `"post_slack"`, `"post_slack_v2"`)
	require.NoError(t, os.WriteFile(wfPath, []byte(src2), 0644))

	diffOut := run("", "job", "diff", wfPath)
	require.Contains(t, diffOut, `post_slack_v2`)

	folderOut := run("", "job", "sync", wfDir, "--yes", "--publish", "--json")
	require.Contains(t, folderOut, `"synced": 1`)

	// 4. Remote diff v1 vs v2
	remoteDiff := run("", "job", "diff", "notify_slack@v1", "notify_slack@v2")
	require.Contains(t, remoteDiff, `post_slack_v2`)

	// 5. Pull
	require.NoError(t, os.Remove(wfPath))
	pullOut := run("", "job", "pull", "notify_slack", "--dir", wfDir, "--json")
	require.Contains(t, pullOut, `"version": 2`)
	require.FileExists(t, wfPath)

	// 6. Runs
	runsOut := run("", "job", "runs", "notify_slack")
	require.Contains(t, runsOut, "run-1")
	require.Contains(t, runsOut, "completed")

	// 7. Graph (ASCII tree & JSON)
	graphText := run("", "job", "graph", "--rulebook", "orders")
	require.Contains(t, graphText, "Flow graph (orders)")
	require.Contains(t, graphText, "triggerStep")
	require.Contains(t, graphText, "notify_slack")
	require.Contains(t, graphText, "customer_notified")
	require.Contains(t, graphText, "orders.check_notified")
	require.Contains(t, graphText, "potential_cycle")

	graphJSON := run("", "job", "graph", "--rulebook", "orders", "--include-drafts", "--json")
	require.Contains(t, graphJSON, `"job:notify_slack"`)
}

func TestJobInitInboundEventsAndEventTestFlag(t *testing.T) {
	dir := t.TempDir()
	wfDir := filepath.Join(dir, "threadify", "jobs")
	var out, errOut bytes.Buffer

	err := Run(context.Background(), []string{
		"job", "init", "handle-dispute",
		"--on", "stripe.charge.disputed,code.push",
		"--provider", "fused",
		"--dir", wfDir,
	}, strings.NewReader(""), &out, &errOut)
	require.NoError(t, err, errOut.String())

	wfPath := filepath.Join(wfDir, "handle-dispute.job.ts")
	raw, err := os.ReadFile(wfPath)
	require.NoError(t, err)
	src := string(raw)
	require.Contains(t, src, `on: ["stripe.charge.disputed","code.push"]`)
	require.Contains(t, src, `ctx.findThread({ ref: "order_id", value: key })`)
	require.Contains(t, src, `ctx.fused("your-operation"`)
	require.Contains(t, out.String(), "--event stripe.charge.disputed")
	require.Contains(t, out.String(), `"service":"stripe"`)
	require.Contains(t, out.String(), `"event":"charge.disputed"`)
	require.Contains(t, out.String(), "--mock-fused")
	require.JSONEq(t, `{"service":"github","event":"pull_request.opened","deliveryId":"evt_1","payload":{"order_id":"ord_123"}}`, jobEventSampleInput("github.pull_request.opened"))
	require.JSONEq(t, `{"service":"internal","event":"rule.violated","deliveryId":"evt_1","payload":{"order_id":"ord_123"}}`, jobEventSampleInput("rule.violated"))
	require.JSONEq(t, `{"service":"internal","event":"code.push","deliveryId":"evt_1","payload":{"provider":"github","repo":"acme/payments","branch":"main"}}`, jobEventSampleInput("code.push:acme/payments:main"))
	require.JSONEq(t, `{"service":"internal","event":"docs.page_updated","deliveryId":"evt_1","payload":{"provider":"notion","spaceId":"eng","pageId":"rfc-12"}}`, jobEventSampleInput("docs.page_updated:notion:eng:rfc-12"))

	eventsDTS, err := os.ReadFile(filepath.Join(dir, ".threadify", "types", "job-events.d.ts"))
	require.NoError(t, err)
	require.Contains(t, string(eventsDTS), `interface JobEvents`)

	// Verify job test --event sends triggerType="event" and rule="<event>".
	var captured map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/jobs/test" {
			_ = json.NewDecoder(r.Body).Decode(&captured)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"job":              "handle-dispute",
				"declaredTriggers": []string{"stripe.charge.disputed", "code.push"},
				"durationMs":       4,
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	out.Reset()
	errOut.Reset()
	err = Run(context.Background(), []string{
		"job", "test", wfPath,
		"--event", "stripe.charge.disputed",
		"--input", `{"payload":{"order_id":"ord_9"}}`,
		"--api-url", srv.URL,
		"--key", "test-key",
	}, strings.NewReader(""), &out, &errOut)
	require.NoError(t, err, errOut.String())
	require.Equal(t, "event", captured["triggerType"])
	require.Equal(t, "stripe.charge.disputed", captured["rule"])
	require.Contains(t, out.String(), "Triggers: stripe.charge.disputed, code.push")
}

func TestJobDeleteCLI(t *testing.T) {
	var deletedPaths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodDelete {
			deletedPaths = append(deletedPaths, r.URL.Path)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "deleted"})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	var out, errOut bytes.Buffer
	err := Run(context.Background(), []string{
		"job", "delete", "handle-dispute", "--version", "2", "--yes",
		"--api-url", srv.URL, "--key", "test-key",
	}, strings.NewReader(""), &out, &errOut)
	require.NoError(t, err, errOut.String())
	require.Contains(t, out.String(), `Deleted "handle-dispute" v2.`)

	out.Reset()
	errOut.Reset()
	err = Run(context.Background(), []string{
		"job", "delete", "handle-dispute", "--yes", "--json",
		"--api-url", srv.URL, "--key", "test-key",
	}, strings.NewReader(""), &out, &errOut)
	require.NoError(t, err, errOut.String())
	require.Contains(t, out.String(), `"message": "deleted"`)
	require.Equal(t, []string{"/v1/jobs/handle-dispute/versions/2", "/v1/jobs/handle-dispute"}, deletedPaths)
}

func TestJobInitAgentJobAndValidation(t *testing.T) {
	dir := t.TempDir()
	wfDir := filepath.Join(dir, "threadify", "jobs")
	var out, errOut bytes.Buffer

	err := Run(context.Background(), []string{
		"job", "init", "weekly-audit",
		"--agent",
		"--skill", "process-audit",
		"--schedule", "0 9 * * 1",
		"--instructions", "Audit failed refunds and propose fixes.",
		"--on", "rule.violated:refunds",
		"--dir", wfDir,
		"--json",
	}, strings.NewReader(""), &out, &errOut)
	require.NoError(t, err, errOut.String())
	require.Contains(t, out.String(), `"mode": "agent"`)
	require.Contains(t, out.String(), `"skill": "process-audit"`)
	require.Contains(t, out.String(), `"schedule": "0 9 * * 1"`)

	wfPath := filepath.Join(wfDir, "weekly-audit.job.ts")
	raw, err := os.ReadFile(wfPath)
	require.NoError(t, err)
	src := string(raw)
	require.Contains(t, src, `schedule: "0 9 * * 1"`)
	require.Contains(t, src, `on: ["rule.violated:refunds"]`)
	require.Contains(t, src, `async run(ctx)`)
	require.Contains(t, src, `.skill("process-audit")`)
	require.Contains(t, src, `.run("Audit failed refunds and propose fixes.")`)

	compiled, err := compileJobFile(wfPath)
	require.NoError(t, err)
	require.Equal(t, "weekly-audit", compiled.Name)

	// Reject combining --provider with --agent or --skill, and reject init-only/team flags on wrong actions.
	err = Run(context.Background(), []string{
		"job", "init", "conflict-job", "--agent", "--provider", "fused", "--dir", wfDir,
	}, strings.NewReader(""), &out, &errOut)
	require.Error(t, err)
	require.Contains(t, err.Error(), "--provider")

	err = Run(context.Background(), []string{
		"job", "init", "conflict-skill", "--skill", "process-audit", "--provider", "nango", "--dir", wfDir,
	}, strings.NewReader(""), &out, &errOut)
	require.Error(t, err)
	require.Contains(t, err.Error(), "--provider")

	err = Run(context.Background(), []string{"job", "list", "--agent"}, strings.NewReader(""), &out, &errOut)
	require.Error(t, err)
	require.Contains(t, err.Error(), "threadify job init")

	err = Run(context.Background(), []string{"job", "pause", "weekly-audit", "--team", "ops"}, strings.NewReader(""), &out, &errOut)
	require.Error(t, err)
	require.Contains(t, err.Error(), "--team")

	// --skill without --agent still scaffolds an agent job.
	out.Reset()
	err = Run(context.Background(), []string{
		"job", "init", "implicit-agent", "--skill", "thread-analysis", "--dir", wfDir, "--json",
	}, strings.NewReader(""), &out, &errOut)
	require.NoError(t, err, errOut.String())
	require.Contains(t, out.String(), `"mode": "agent"`)
}

func TestJobRunPauseResumeListAndNoInstructionsCommand(t *testing.T) {
	var seenPaths []string
	var runBody map[string]any
	enabledTrue := true
	enabledFalse := false
	liveV1 := 1
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		seenPaths = append(seenPaths, r.Method+" "+r.URL.Path)
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/jobs/weekly-audit/run":
			_ = json.NewDecoder(r.Body).Decode(&runBody)
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"run": jobRunDTO{ID: "run-agent-1234", Kind: "agent", JobName: "weekly-audit", JobVersion: 1, Status: "queued"},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/jobs/weekly-audit/pause":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"job": jobDefDTO{ID: "j1", Name: "weekly-audit", Mode: "agent", Enabled: &enabledFalse},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/jobs/weekly-audit/resume":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"job": jobDefDTO{ID: "j1", Name: "weekly-audit", Mode: "agent", Enabled: &enabledTrue},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/graphql":
			var req struct{ Query string }
			_ = json.NewDecoder(r.Body).Decode(&req)
			require.Contains(t, req.Query, "mode")
			require.Contains(t, req.Query, "enabled")
			require.Contains(t, req.Query, "tags")
			require.Contains(t, req.Query, "scheduleCron")
			require.Contains(t, req.Query, "timezone")
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"jobs": jobListDTO{
					TotalCount: 2,
					Items: []jobDefDTO{
						{Name: "weekly-audit", Mode: "agent", Enabled: &enabledTrue, Tags: []string{"audit"}, ScheduleCron: "0 9 * * 1", Timezone: "America/New_York", LiveVersion: &liveV1},
						{Name: "check-knowledge-revisions", Mode: "agent", Enabled: &enabledFalse, Tags: []string{"system", "knowledge-check"}, ScheduleCron: "*/15 * * * *", Timezone: "UTC", LiveVersion: &liveV1},
					},
				},
			}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	run := func(args ...string) string {
		var out, errOut bytes.Buffer
		full := append(args, "--api-url", srv.URL, "--key", "test-key")
		require.NoError(t, Run(context.Background(), full, strings.NewReader(""), &out, &errOut), errOut.String())
		return out.String()
	}

	listOut := run("job", "list")
	require.Contains(t, listOut, "weekly-audit")
	require.Contains(t, listOut, "agent")
	require.Contains(t, listOut, "active")
	require.Contains(t, listOut, "paused")
	require.Contains(t, listOut, "0 9 * * 1 (America/New_York)")
	require.Contains(t, listOut, "system,knowledge-check")

	runOut := run("job", "run", "weekly-audit", "--input", `{"windowDays":7}`)
	require.Contains(t, runOut, "Queued run")
	require.Contains(t, runOut, "weekly-audit")
	require.Equal(t, map[string]any{"input": map[string]any{"windowDays": float64(7)}}, runBody)

	pauseOut := run("job", "pause", "weekly-audit")
	require.Contains(t, pauseOut, "Paused weekly-audit (agent, paused)")

	resumeOut := run("job", "resume", "weekly-audit")
	require.Contains(t, resumeOut, "Resumed weekly-audit (agent, active)")

	require.Contains(t, seenPaths, "POST /v1/jobs/weekly-audit/run")
	require.Contains(t, seenPaths, "POST /v1/jobs/weekly-audit/pause")
	require.Contains(t, seenPaths, "POST /v1/jobs/weekly-audit/resume")

	// Verify --json output for list/run/pause/resume and invalid --input handling.
	require.Contains(t, run("job", "list", "--json"), `"totalCount": 2`)
	require.Contains(t, run("job", "run", "weekly-audit", "--json"), `"id": "run-agent-1234"`)
	require.Contains(t, run("job", "pause", "weekly-audit", "--json"), `"enabled": false`)
	require.Contains(t, run("job", "resume", "weekly-audit", "--json"), `"enabled": true`)

	var out, errOut bytes.Buffer
	err := Run(context.Background(), []string{"job", "run", "weekly-audit", "--input", "not-json", "--api-url", srv.URL, "--key", "test-key"}, strings.NewReader(""), &out, &errOut)
	require.Error(t, err)

	// Removed instructions / instruction commands must be rejected.
	for _, bad := range [][]string{{"instructions", "list"}, {"help", "instructions"}, {"instruction", "list"}, {"help", "instruction"}} {
		err = Run(context.Background(), bad, strings.NewReader(""), &out, &errOut)
		require.Error(t, err)
	}
}

func TestJobTestMockDecisionsAndResolvedSources(t *testing.T) {
	tmp := t.TempDir()
	wd, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(tmp))
	t.Cleanup(func() { _ = os.Chdir(wd) })

	var receivedMockDecisions map[string]any
	eng := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/jobs/sdk":
			w.Header().Set("ETag", `"wf-decide-v1"`)
			_, _ = w.Write([]byte(embeddedJobsDTS))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/jobs/test":
			var body map[string]any
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			receivedMockDecisions, _ = body["mockDecisions"].(map[string]any)
			_ = json.NewEncoder(w).Encode(jobTestRespDTO{
				Job:           "triage-refund",
				DeclaredSteps: []string{"route_case"},
				Steps: []jobTestStepDTO{{
					Seq: 1, StepName: "route_case", IdempotencyKey: "wf:dry:1:route_case", Context: map[string]any{"escalate": true},
				}},
				DecisionCalls: []jobTestDecisionCallDTO{{
					StepName:     "route_case",
					Name:         "fraud_triage",
					QuestionKeys: []string{"suspicious", "route"},
					Model:        "threadify-decision",
					Mocked:       true,
					DurationMs:   3,
				}},
				ResolvedSources: []jobTestResolvedSourceDTO{{
					Kind:      "repo",
					Target:    "acme/payments",
					Load:      "diff",
					Simulated: true,
				}},
				DurationMs: 5,
			})
		}
	}))
	defer eng.Close()

	wfFile := filepath.Join(tmp, "triage.job.ts")
	require.NoError(t, os.WriteFile(wfFile, []byte(`import { job } from "@threadify/jobs";
export default job("triage-refund", {
  async run(ctx) {
    await ctx.step("route_case", async () => {
      const verdict = await ctx.decide({
        name: "fraud_triage",
        context: [ctx.repo("acme/payments", { load: "diff" })],
        questions: {
          suspicious: { kind: "yes_no", prompt: "Suspicious refund?" },
          route: { kind: "choice", prompt: "Route", choices: ["auto", "review"] },
        },
      });
      return { escalate: verdict.suspicious.yes };
    });
  },
});
`), 0644))

	mockFile := filepath.Join(tmp, "decisions.json")
	require.NoError(t, os.WriteFile(mockFile, []byte(`{"fraud_triage":{"suspicious":true,"route":"review"}}`), 0644))

	var out, errOut bytes.Buffer
	err = Run(context.Background(), []string{
		"job", "test", wfFile,
		"--mock-decisions", mockFile,
		"--api-url", eng.URL,
		"--key", "tk_test_key",
	}, strings.NewReader(""), &out, &errOut)
	require.NoError(t, err, errOut.String())
	require.NotNil(t, receivedMockDecisions["fraud_triage"])
	require.Contains(t, out.String(), "Decision calls")
	require.Contains(t, out.String(), "fraud_triage")
	require.Contains(t, out.String(), "suspicious,route")
	require.Contains(t, out.String(), "mocked")
	require.Contains(t, out.String(), "in route_case")
	require.Contains(t, out.String(), "Resolved sources")
	require.Contains(t, out.String(), "repo acme/payments")
	require.Contains(t, out.String(), "diff")
	require.Contains(t, out.String(), "simulated")
}
