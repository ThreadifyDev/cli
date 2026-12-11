package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const jobHelp = `Threadify hosted job commands

  threadify job init [name] [--provider nango|fused] [--dir threadify/jobs] [--team <slug>] [--json]
  threadify job pull [name] [--version N] [--dir threadify/jobs] [--force] [--json]
  threadify job diff [file | name@v1 name@v2] [--against N] [--json]
  threadify job test <file> [--input JSON] [--thread-id ID] [--rulebook NAME] [--rule NAME] [--step NAME] [--mock-http JSON] [--live-http] [--mock-fused <json-file-or-json>] [--live-fused] [--json]
  threadify job sync [file | folder] [--team <slug>] [--publish] [--yes] [--force] [--json]
  threadify job publish <name> --version N [--json]
  threadify job runs [name] [--thread-id ID] [--status STATUS] [--limit 50] [--json]
  threadify job graph [--contract <name>] [--include-drafts] [--json]

job sync creates a draft version by default; pass --publish or run
'threadify job publish <name> --version N' to promote a version to live.
job sync with a folder (default threadify/jobs) finds every .job.ts,
shows which jobs changed and the versions that would be created, then asks
once. --yes (or --y) skips the prompt.
job init <name> scaffolds a starter .job.ts and installs/refreshes local
@threadify/jobs editor types. --provider nango or --provider fused selects a
connector starter; omitting it keeps the HTTP starter. Fused types are refreshed
unless --provider nango is selected. Without a name, init only refreshes types.
`

// runJobCommand executes `threadify job <action> ...`.
func runJobCommand(ctx context.Context, action string, args []string, in io.Reader, out, stderr io.Writer) error {
	if action == "" || action == "help" || action == "--help" || action == "-h" || action == "-help" {
		err := writeWrappedHelp(out, jobHelp)
		return err
	}
	switch action {
	case "init", "setup", "pull", "diff", "test", "sync", "publish", "runs", "graph":
	default:
		return fmt.Errorf("unknown job subcommand %q; run `threadify job help`", action)
	}

	f := flag.NewFlagSet("threadify job "+action, flag.ContinueOnError)
	f.SetOutput(stderr)
	cf := clientFlags{timeout: 60 * time.Second}
	addClientFlags(f, &cf)
	jsonOut := f.Bool("json", false, "output JSON")
	dir := f.String("dir", "", "target directory")
	provider := f.String("provider", "", "job init connector: nango or fused (default: HTTP starter)")
	version := f.Int("version", 0, "job version")
	against := f.Int("against", 0, "compare against specific version")
	publish := f.Bool("publish", false, "publish synced job straight to live")
	yes := f.Bool("yes", false, "confirm prompts without asking")
	yesShort := f.Bool("y", false, "same as --yes")
	force := f.Bool("force", false, "override local or remote conflicts")
	team := f.String("team", "", "team slug for new jobs (admins; defaults to caller's team)")
	threadID := f.String("thread-id", "", "thread ID for test dry-run or runs filter")
	inputJSON := f.String("input", "{}", "JSON input object for ctx.input in job test")
	rulebookFlag := f.String("rulebook", "", "synthetic rulebook name for job test")
	ruleFlag := f.String("rule", "", "synthetic rule name for job test")
	stepName := f.String("step", "", "synthetic trigger step name for job test")
	contract := f.String("contract", "", "contract/rulebook filter for job graph")
	mockHTTP := f.String("mock-http", "{}", "mock HTTP responses JSON map")
	liveHTTP := f.Bool("live-http", false, "allow real outbound HTTP during dry-run test")
	mockFused := f.String("mock-fused", "", "mock Fused operation responses JSON file path or JSON map")
	liveFused := f.Bool("live-fused", false, "allow real outbound Fused calls during dry-run test")
	status := f.String("status", "", "filter runs by status (queued|running|completed|failed)")
	limit := f.Int("limit", 50, "maximum runs to return")
	includeDrafts := f.Bool("include-drafts", false, "include draft rulebooks and jobs in flow graph")
	f.Usage = func() { fmt.Fprint(stderr, jobHelp) }

	reordered, err := reorderRuleFlags(f, args)
	if err != nil {
		return err
	}
	if err := f.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if cf.timeout <= 0 {
		return fmt.Errorf("timeout must be positive")
	}
	teamSet, providerSet := false, false
	f.Visit(func(fl *flag.Flag) {
		if fl.Name == "team" {
			teamSet = true
		}
		if fl.Name == "provider" {
			providerSet = true
		}
	})
	if providerSet {
		if action != "init" {
			return fmt.Errorf("--provider is only supported by `threadify job init`")
		}
		if *provider != "nango" && *provider != "fused" {
			return fmt.Errorf("unsupported job provider %q; use --provider nango or --provider fused", *provider)
		}
	}
	if teamSet && action != "sync" && action != "init" && action != "setup" {
		return fmt.Errorf("--team is only supported by `threadify job sync` and `threadify job init`")
	}
	pos := f.Args()

	if action == "init" {
		if len(pos) > 1 {
			return fmt.Errorf("job init accepts at most one job name, for example: threadify job init notify-slack")
		}
		if len(pos) == 0 {
			targetDir := *dir
			if targetDir == "" {
				targetDir = "."
			}
			var c client
			if resolved, err := resolveClient(cf); err == nil {
				c = resolved
			}
			return c.jobSetup(ctx, targetDir, jobEditorOptions{team: *team, provider: *provider}, *jsonOut, out)
		}
		targetDir := *dir
		if targetDir == "" {
			targetDir = defaultJobsDir
		}
		if err := jobInit(pos[0], targetDir, *provider, *jsonOut, out); err != nil {
			return err
		}
		var connected *client
		if c, err := resolveClient(cf); err == nil {
			connected = &c
		}
		autoJobSetupWithOptions(ctx, connected, targetDir, jobEditorOptions{team: *team, provider: *provider}, stderr)
		return nil
	}

	if action == "setup" {
		targetDir := *dir
		if targetDir == "" {
			targetDir = "."
		}
		var c client
		if resolved, err := resolveClient(cf); err == nil {
			c = resolved
		}
		return c.jobSetup(ctx, targetDir, jobEditorOptions{team: *team}, *jsonOut, out)
	}

	c, err := resolveClient(cf)
	if err != nil {
		return err
	}

	switch action {
	case "pull":
		targetDir := *dir
		if targetDir == "" {
			targetDir = defaultJobsDir
		}
		name := ""
		if len(pos) > 0 {
			name = pos[0]
		}
		if len(pos) > 1 {
			return fmt.Errorf("job pull accepts at most one job name")
		}
		autoJobSetup(ctx, &c, targetDir, stderr)
		return c.jobPull(ctx, name, *version, targetDir, *force, *jsonOut, out)
	case "diff":
		if len(pos) == 1 {
			autoJobSetup(ctx, &c, filepath.Dir(pos[0]), stderr)
		} else if len(pos) == 2 {
			autoJobSetup(ctx, &c, ".", stderr)
		}
		return c.jobDiff(ctx, pos, *against, *jsonOut, out)
	case "test":
		if len(pos) != 1 {
			return fmt.Errorf("job test requires a .job.ts file path")
		}
		autoJobSetup(ctx, &c, filepath.Dir(pos[0]), stderr)
		return c.runJobTest(ctx, pos[0], jobTestOpts{
			ThreadID:  *threadID,
			InputJSON: *inputJSON,
			Rulebook:  *rulebookFlag,
			Rule:      *ruleFlag,
			StepName:  *stepName,
			MockHTTP:  *mockHTTP,
			LiveHTTP:  *liveHTTP,
			MockFused: *mockFused,
			LiveFused: *liveFused,
			JSONOut:   *jsonOut,
		}, out)
	case "sync":
		if len(pos) > 1 {
			return fmt.Errorf("job sync takes one .job.ts file or a folder of jobs")
		}
		target := defaultJobsDir
		if len(pos) == 1 {
			target = pos[0]
		}
		confirmed := *yes || *yesShort
		if isDir(target) {
			autoJobSetup(ctx, &c, target, stderr)
			return c.jobSyncFolder(ctx, target, *publish, confirmed, *force, *jsonOut, *team, in, out)
		}
		autoJobSetup(ctx, &c, filepath.Dir(target), stderr)
		return c.jobSync(ctx, target, *publish, *force, *jsonOut, *team, out)
	case "publish":
		if len(pos) != 1 {
			return fmt.Errorf("job publish requires a job name, for example: threadify job publish notify-slack --version 2")
		}
		if *version <= 0 {
			return fmt.Errorf("job publish requires --version N (positive integer)")
		}
		return c.jobPublishCmd(ctx, pos[0], *version, *jsonOut, out)
	case "runs":
		name := ""
		if len(pos) > 0 {
			name = pos[0]
		}
		if len(pos) > 1 {
			return fmt.Errorf("job runs accepts at most one job name")
		}
		return c.jobRunsCmd(ctx, name, *threadID, *status, *limit, *jsonOut, out)
	case "graph":
		if len(pos) > 0 {
			return fmt.Errorf("job graph does not take positional arguments; use --contract NAME")
		}
		return c.jobGraphCmd(ctx, *contract, *includeDrafts, *jsonOut, out)
	default:
		return fmt.Errorf("unknown job subcommand %q; run `threadify job help`", action)
	}
}

func (c client) jobPull(ctx context.Context, name string, version int, dir string, force, jsonOut bool, out io.Writer) error {
	lock, err := readJobLock(jobLockPath)
	if err != nil {
		return err
	}
	var names []string
	if name != "" {
		names = []string{name}
	} else {
		names, err = c.jobNames(ctx)
		if err != nil {
			return err
		}
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	type pulledItem struct {
		Name    string `json:"name"`
		Version int    `json:"version"`
		Status  string `json:"status"`
		File    string `json:"file"`
	}
	var pulled []pulledItem
	for _, n := range names {
		detail, err := c.fetchJobVersion(ctx, n, version, "")
		if err != nil {
			return err
		}
		resolvedName := detail.Job.Name
		if resolvedName == "" {
			resolvedName = n
		}
		source := detail.Version.Source
		if !strings.HasSuffix(source, "\n") {
			source += "\n"
		}
		target := filepath.Join(dir, resolvedName+".job.ts")
		if existingBytes, err := os.ReadFile(target); err == nil && !force {
			if prev, ok := lock.Jobs[resolvedName]; ok {
				if hashText(string(existingBytes)) != prev.ContentHash && string(existingBytes) != source {
					return fmt.Errorf("%s has local uncommitted edits; commit/stash or pass --force to overwrite", target)
				}
			}
		}
		if err := os.WriteFile(target, []byte(source), 0644); err != nil {
			return err
		}
		lock.Jobs[resolvedName] = jobLockEntry{
			Name:        resolvedName,
			File:        target,
			BaseVersion: detail.Version.Version,
			ContentHash: hashText(source),
			SyncedAt:    time.Now().UTC(),
		}
		pulled = append(pulled, pulledItem{
			Name:    resolvedName,
			Version: detail.Version.Version,
			Status:  detail.Version.Status,
			File:    target,
		})
	}
	if err := writeJobLock(jobLockPath, lock); err != nil {
		return err
	}
	if jsonOut {
		return encodeJSON(out, map[string]any{"pulled": pulled})
	}
	if len(pulled) == 0 {
		fmt.Fprintln(out, "No jobs found.")
		return nil
	}
	for _, p := range pulled {
		fmt.Fprintf(out, "Pulled %s v%d (%s) to %s\n", p.Name, p.Version, p.Status, relPath(p.File))
	}
	return nil
}

func (c client) jobDiff(ctx context.Context, pos []string, against int, jsonOut bool, out io.Writer) error {
	if len(pos) == 0 || len(pos) > 2 {
		return fmt.Errorf("usage: threadify job diff <file> [--against N]  OR  threadify job diff <name@v1> <name@v2>")
	}
	var leftLabel, rightLabel, leftSource, rightSource string
	var name string

	if len(pos) == 2 {
		n1, v1, err := parseVersionRef(pos[0])
		if err != nil {
			return err
		}
		n2, v2, err := parseVersionRef(pos[1])
		if err != nil {
			return err
		}
		if n1 != n2 {
			return fmt.Errorf("diff requires two versions of the same job (%q vs %q)", n1, n2)
		}
		name = n1
		d1, err := c.fetchJobVersion(ctx, n1, v1, "")
		if err != nil {
			return err
		}
		d2, err := c.fetchJobVersion(ctx, n2, v2, "")
		if err != nil {
			return err
		}
		leftLabel = fmt.Sprintf("%s@v%d", n1, d1.Version.Version)
		rightLabel = fmt.Sprintf("%s@v%d", n2, d2.Version.Version)
		leftSource = d1.Version.Source
		rightSource = d2.Version.Source
	} else {
		compiled, err := compileJobFile(pos[0])
		if err != nil {
			return err
		}
		if compiled.Name == "" {
			return fmt.Errorf("could not determine job name from %s", pos[0])
		}
		name = compiled.Name
		rightLabel = pos[0] + " (local)"
		rightSource = compiled.Source
		remote, err := c.fetchJobVersion(ctx, name, against, "")
		if err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "not found") {
				leftLabel = name + " (not yet on Engine)"
				leftSource = ""
			} else {
				return err
			}
		} else {
			leftLabel = fmt.Sprintf("%s@v%d (%s)", name, remote.Version.Version, remote.Version.Status)
			leftSource = remote.Version.Source
		}
	}

	diffText := unifiedDiff(leftLabel, rightLabel, leftSource, rightSource)
	if jsonOut {
		return encodeJSON(out, map[string]any{
			"job":     name,
			"from":    leftLabel,
			"to":      rightLabel,
			"changed": diffText != "",
			"diff":    diffText,
		})
	}
	if diffText == "" {
		fmt.Fprintf(out, "%s and %s are identical.\n", leftLabel, rightLabel)
		return nil
	}
	fmt.Fprintf(out, "Diff %s -> %s:\n\n%s", leftLabel, rightLabel, diffText)
	return nil
}

type jobTestOpts struct {
	ThreadID  string
	InputJSON string
	Rulebook  string
	Rule      string
	StepName  string
	MockHTTP  string
	LiveHTTP  bool
	MockFused string
	LiveFused bool
	JSONOut   bool
}

func (c client) runJobTest(ctx context.Context, filePath string, opts jobTestOpts, out io.Writer) error {
	compiled, err := compileJobFile(filePath)
	if err != nil {
		return err
	}
	var inputMap map[string]any
	if strings.TrimSpace(opts.InputJSON) != "" && strings.TrimSpace(opts.InputJSON) != "{}" {
		if err := json.Unmarshal([]byte(opts.InputJSON), &inputMap); err != nil {
			return fmt.Errorf("invalid --input JSON: %w", err)
		}
	}
	var mockMap map[string]any
	if strings.TrimSpace(opts.MockHTTP) != "" && strings.TrimSpace(opts.MockHTTP) != "{}" {
		if err := json.Unmarshal([]byte(opts.MockHTTP), &mockMap); err != nil {
			return fmt.Errorf("invalid --mock-http JSON: %w", err)
		}
	}
	var mockFusedMap map[string]any
	if rawMockFused := strings.TrimSpace(opts.MockFused); rawMockFused != "" && rawMockFused != "{}" {
		fusedBytes := []byte(rawMockFused)
		if strings.HasPrefix(rawMockFused, "@") {
			fBytes, rErr := os.ReadFile(strings.TrimPrefix(rawMockFused, "@"))
			if rErr != nil {
				return fmt.Errorf("read --mock-fused file: %w", rErr)
			}
			fusedBytes = fBytes
		} else if !strings.HasPrefix(rawMockFused, "{") {
			fBytes, rErr := os.ReadFile(rawMockFused)
			if rErr != nil {
				return fmt.Errorf("read --mock-fused file %q: %w", rawMockFused, rErr)
			}
			fusedBytes = fBytes
		}
		if err := json.Unmarshal(fusedBytes, &mockFusedMap); err != nil {
			return fmt.Errorf("invalid --mock-fused JSON: %w", err)
		}
	}
	req := map[string]any{
		"compiled":  compiled.Compiled,
		"source":    compiled.Source,
		"liveHttp":  opts.LiveHTTP,
		"liveFused": opts.LiveFused,
	}
	if opts.ThreadID != "" {
		req["threadId"] = opts.ThreadID
	}
	if opts.Rulebook != "" {
		req["rulebook"] = opts.Rulebook
	}
	if opts.Rule != "" {
		req["rule"] = opts.Rule
	}
	if opts.StepName != "" {
		req["stepName"] = opts.StepName
	}
	if len(inputMap) > 0 {
		req["input"] = inputMap
	}
	if len(mockMap) > 0 {
		req["mockHttp"] = mockMap
	}
	if len(mockFusedMap) > 0 {
		req["mockFused"] = mockFusedMap
	}

	resp, err := c.jobTest(ctx, req)
	if err != nil {
		return err
	}
	if opts.JSONOut {
		if err := encodeJSON(out, resp); err != nil {
			return err
		}
		if resp.Error != "" {
			return errors.New(resp.Error)
		}
		return nil
	}

	outcome := "passed"
	if resp.Error != "" {
		outcome = "failed"
	}
	fmt.Fprintf(out, "%s: dry run %s (%dms, nothing was sent)\n", resp.Job, outcome, resp.DurationMs)
	if len(resp.Steps) > 0 {
		fmt.Fprintln(out, "  Steps it would record")
		rows := [][]string{}
		for _, st := range resp.Steps {
			ctxMap := map[string]any{}
			for k, v := range st.Context {
				ctxMap[k] = v
			}
			rows = append(rows, []string{fmt.Sprintf("    %d", st.Seq), st.StepName, refsText(ctxMap)})
		}
		writeTable(out, nil, rows)
	}
	callMode := func(mocked, simulated bool) string {
		switch {
		case mocked:
			return "mocked"
		case simulated:
			return "simulated"
		}
		return "live"
	}
	if len(resp.HTTPCalls) > 0 {
		fmt.Fprintln(out, "  HTTP calls")
		rows := [][]string{}
		for _, call := range resp.HTTPCalls {
			rows = append(rows, []string{"    " + call.Method + " " + call.URL, fmt.Sprint(call.Status), callMode(call.Mocked, call.Simulated), "in " + call.StepName})
		}
		writeTable(out, nil, rows)
	}
	if len(resp.FusedCalls) > 0 {
		fmt.Fprintln(out, "  Fused calls")
		rows := [][]string{}
		for _, call := range resp.FusedCalls {
			rows = append(rows, []string{"    " + call.Operation, fmt.Sprint(call.Status), callMode(call.Mocked, call.Simulated), "in " + call.StepName})
		}
		writeTable(out, nil, rows)
	}
	if len(resp.ExtractedRefs) > 0 {
		refs := map[string]any{}
		for k, v := range resp.ExtractedRefs {
			refs[k] = v
		}
		fmt.Fprintf(out, "  Refs it would add  %s\n", refsText(refs))
	}
	if resp.Error != "" {
		return errors.New(resp.Error)
	}
	return nil
}

func (c client) jobSync(ctx context.Context, filePath string, publish, force, jsonOut bool, team string, out io.Writer) error {
	compiled, err := compileJobFile(filePath)
	if err != nil {
		return err
	}
	if compiled.Name == "" {
		return fmt.Errorf("could not determine job name from %s", filePath)
	}

	lock, err := readJobLock(jobLockPath)
	if err != nil {
		return err
	}
	var baseVer *int
	if !force {
		if entry, ok := lock.Jobs[compiled.Name]; ok && entry.BaseVersion > 0 {
			v := entry.BaseVersion
			baseVer = &v
		}
	}
	var gitCommitPtr *string
	if sha := detectGitCommit(filepath.Dir(filePath)); sha != "" {
		gitCommitPtr = &sha
	}

	body, err := json.Marshal(jobSyncRequest{
		Source:      compiled.Source,
		Compiled:    compiled.Compiled,
		BaseVersion: baseVer,
		Publish:     publish,
		Force:       force,
		Team:        strings.TrimSpace(team),
		Origin:      "cli",
		GitCommit:   gitCommitPtr,
	})
	if err != nil {
		return err
	}
	status, _, raw, err := c.requestRaw(ctx, "POST", "/v1/jobs/sync", "application/json", body)
	if err != nil {
		return err
	}
	if status == 409 {
		var conflict jobConflictDTO
		if json.Unmarshal(raw, &conflict) == nil && conflict.Message != "" {
			return errors.New(conflict.Message)
		}
		return &httpError{Status: status, Body: redact(string(raw), c.key)}
	}
	if status < 200 || status >= 300 {
		return &httpError{Status: status, Body: redact(string(raw), c.key)}
	}
	var resp jobSyncRespDTO
	if err := json.Unmarshal(raw, &resp); err != nil {
		return err
	}

	lock.Jobs[resp.Job.Name] = jobLockEntry{
		Name:        resp.Job.Name,
		File:        filePath,
		BaseVersion: resp.Version.Version,
		ContentHash: resp.Version.ContentHash,
		SyncedAt:    time.Now().UTC(),
	}
	if err := writeJobLock(jobLockPath, lock); err != nil {
		return err
	}

	if jsonOut {
		return encodeJSON(out, resp)
	}
	switch {
	case resp.Unchanged:
		fmt.Fprintf(out, "%s is up to date (v%d, %s)\n", resp.Job.Name, resp.Version.Version, resp.Version.Status)
	case resp.Version.Status == "live":
		fmt.Fprintf(out, "Published %s v%d (live)\n", resp.Job.Name, resp.Version.Version)
	default:
		fmt.Fprintf(out, "Uploaded %s v%d as a %s\n", resp.Job.Name, resp.Version.Version, resp.Version.Status)
		if !inFolderSync {
			nextStep(out, "make it live", fmt.Sprintf("threadify job publish %s --version %d", shellArg(resp.Job.Name), resp.Version.Version))
		}
	}
	return nil
}

func (c client) jobPublishCmd(ctx context.Context, name string, version int, jsonOut bool, out io.Writer) error {
	resp, err := c.jobPublish(ctx, name, version)
	if err != nil {
		return err
	}
	lock, lockErr := readJobLock(jobLockPath)
	if lockErr == nil {
		if entry, ok := lock.Jobs[resp.Job.Name]; ok && entry.BaseVersion < resp.Job.LatestVersion {
			entry.BaseVersion = resp.Job.LatestVersion
			lock.Jobs[resp.Job.Name] = entry
			_ = writeJobLock(jobLockPath, lock)
		}
	}
	if jsonOut {
		return encodeJSON(out, resp)
	}
	fmt.Fprintf(out, "Published %s v%d (%s)\n", resp.Job.Name, resp.Version.Version, resp.Version.Status)
	return nil
}

func (c client) jobRunsCmd(ctx context.Context, name, threadID, status string, limit int, jsonOut bool, out io.Writer) error {
	runs, err := c.fetchJobRuns(ctx, name, threadID, status, limit)
	if err != nil {
		return err
	}
	if jsonOut {
		return encodeJSON(out, map[string]any{"runs": runs})
	}
	if len(runs) == 0 {
		fmt.Fprintln(out, "No job runs found.")
		return nil
	}
	rows := make([][]string, 0, len(runs))
	for _, r := range runs {
		thread := shortID(r.TriggerThreadID)
		if r.TargetThreadID != nil && *r.TargetThreadID != "" && *r.TargetThreadID != r.TriggerThreadID {
			thread += " → " + shortID(*r.TargetThreadID)
		}
		status := r.Status
		if r.AttemptCount > 1 && r.Status != "completed" {
			status += fmt.Sprintf(" (try %d)", r.AttemptCount)
		}
		rows = append(rows, []string{shortID(r.ID), r.JobName, fmt.Sprintf("v%d", r.JobVersion), status, thread, fmt.Sprint(len(r.Steps)), whenText(r.CreatedAt)})
	}
	writeTable(out, []string{"RUN", "JOB", "VER", "STATUS", "THREAD", "STEPS", "WHEN"}, rows)
	for _, r := range runs {
		if r.Error != "" && r.Status != "completed" {
			fmt.Fprintf(out, "\n%s\n", wrapProse(fmt.Sprintf("%s last error: %s", shortID(r.ID), strings.TrimPrefix(r.Error, fmt.Sprintf("job %q failed: ", r.JobName))), helpWidth()))
		}
	}
	return nil
}

func (c client) jobGraphCmd(ctx context.Context, contract string, includeDrafts, jsonOut bool, out io.Writer) error {
	graph, err := c.fetchJobFlowGraph(ctx, contract, includeDrafts)
	if err != nil {
		return err
	}
	if jsonOut {
		return encodeJSON(out, graph)
	}
	return printJobFlowGraph(out, graph)
}

func printJobFlowGraph(out io.Writer, g jobFlowGraphDTO) error {
	nodeByID := make(map[string]flowGraphNodeDTO, len(g.Nodes))
	for _, n := range g.Nodes {
		nodeByID[n.ID] = n
	}
	edgesFrom := make(map[string][]flowGraphEdgeDTO)
	for _, e := range g.Edges {
		edgesFrom[e.From] = append(edgesFrom[e.From], e)
	}

	title := "Flow graph"
	if g.Contract != "" {
		title += " (" + g.Contract + ")"
	}
	if g.IncludeDrafts {
		title += " [including drafts]"
	}
	parts := []string{countOf(g.Summary.Rulebooks, "rulebook"), countOf(g.Summary.Rules, "rule"), countOf(g.Summary.Jobs, "job")}
	if g.Summary.Inputs > 0 {
		parts = append(parts, countOf(g.Summary.Inputs, "input"))
	}
	parts = append(parts, countOf(g.Summary.Steps, "step"))
	fmt.Fprintf(out, "%s: %s\n", title, strings.Join(parts, ", "))

	if len(g.Nodes) == 0 {
		fmt.Fprintln(out, "  (no live rulebooks or jobs found; pass --include-drafts to inspect drafts)")
	}

	// Render Inputs / Steps / Events -> Rules -> Jobs -> HTTP / Job Steps -> Downstream Rules
	var roots []flowGraphNodeDTO
	for _, n := range g.Nodes {
		if n.Kind == "input" || n.Kind == "step" || n.Kind == "event" {
			roots = append(roots, n)
		}
	}
	sort.Slice(roots, func(i, j int) bool { return roots[i].ID < roots[j].ID })

	printedJob := map[string]bool{}

	for _, root := range roots {
		outEdges := edgesFrom[root.ID]
		if len(outEdges) == 0 {
			continue
		}
		if root.Kind == "input" {
			fmt.Fprintf(out, "\n[input] %s", root.Label)
			if root.Contract != "" {
				fmt.Fprintf(out, " (%s)", root.Contract)
			}
			fmt.Fprintln(out)
			for _, e := range outEdges {
				if target, ok := nodeByID[e.To]; ok {
					fmt.Fprintf(out, "  └─ %s -> [%s] %s\n", e.Kind, target.Kind, target.Label)
				}
			}
			continue
		}

		// Step or Event root
		prefix := "[" + root.Kind + "]"
		if root.Contract != "" {
			fmt.Fprintf(out, "\n%s %s (%s)\n", prefix, root.Label, root.Contract)
		} else {
			fmt.Fprintf(out, "\n%s %s\n", prefix, root.Label)
		}
		for _, e := range outEdges {
			target, ok := nodeByID[e.To]
			if !ok {
				continue
			}
			switch target.Kind {
			case "rule":
				fmt.Fprintf(out, "  ├─ (%s) -> [rule] %s\n", e.Label, target.Label)
				for _, re := range edgesFrom[target.ID] {
					if wf, ok := nodeByID[re.To]; ok && wf.Kind == "job" {
						printedJob[wf.ID] = true
						printJobSubtree(out, "  │   ", re.Label, wf, edgesFrom, nodeByID)
					}
				}
			case "job":
				printedJob[target.ID] = true
				printJobSubtree(out, "  ", e.Label, target, edgesFrom, nodeByID)
			}
		}
	}

	for _, n := range g.Nodes {
		if n.Kind == "job" && !printedJob[n.ID] {
			printJobSubtree(out, "", "unlinked", n, edgesFrom, nodeByID)
		}
	}

	if len(g.Warnings) > 0 {
		fmt.Fprintln(out, "\nDiagnostics:")
		for _, w := range g.Warnings {
			fmt.Fprintf(out, "  [%s] %s: %s\n", w.Severity, w.Code, w.Message)
		}
	}
	return nil
}

func printJobSubtree(out io.Writer, indent, edgeLabel string, wf flowGraphNodeDTO, edgesFrom map[string][]flowGraphEdgeDTO, nodeByID map[string]flowGraphNodeDTO) {
	statusTag := ""
	if wf.Status != "" {
		statusTag = fmt.Sprintf(" v%d (%s)", wf.Version, wf.Status)
	}
	fmt.Fprintf(out, "%s└─ (%s) -> [job] %s%s\n", indent, fallbackStr(edgeLabel, "triggerJob"), wf.Label, statusTag)
	for _, we := range edgesFrom[wf.ID] {
		target, ok := nodeByID[we.To]
		if !ok {
			continue
		}
		if target.Kind == "step" {
			fmt.Fprintf(out, "%s    └─ [records step] %s\n", indent, target.Label)
			for _, se := range edgesFrom[target.ID] {
				if downstream, ok := nodeByID[se.To]; ok {
					fmt.Fprintf(out, "%s        └─ (%s) -> [%s] %s\n", indent, fallbackStr(se.Label, se.Kind), downstream.Kind, downstream.Label)
				}
			}
		}
	}
}

func fallbackStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
