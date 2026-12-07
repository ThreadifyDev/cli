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
	"text/tabwriter"
	"time"
)

const workflowHelp = `Threadify hosted workflow commands

  threadify workflow init [name] [--dir threadify/workflows] [--team <slug>] [--json]
  threadify workflow pull [name] [--version N] [--dir threadify/workflows] [--force] [--json]
  threadify workflow diff [file | name@v1 name@v2] [--against N] [--json]
  threadify workflow test <file> [--input JSON] [--thread-id ID] [--mock-http JSON] [--live-http] [--mock-fused <json-file-or-json>] [--live-fused] [--json]
  threadify workflow sync [file | folder] [--team <slug>] [--publish] [--yes] [--force] [--json]
  threadify workflow publish <name> --version N [--json]
  threadify workflow runs [name] [--thread-id ID] [--status STATUS] [--limit 50] [--json]
  threadify workflow graph [--contract <name>] [--include-drafts] [--json]

workflow sync creates a draft version by default; pass --publish or run
'threadify workflow publish <name> --version N' to promote a version to live.
workflow sync with a folder (default threadify/workflows) finds every .workflow.ts,
shows which workflows changed and the versions that would be created, then asks
once. --yes (or --y) skips the prompt.
workflow init <name> scaffolds a starter .workflow.ts and installs/refreshes local
@threadify/workflows + connected Fused App editor types; run 'threadify workflow init'
without a name to refresh types in-place.
`

// runWorkflowCommand executes `threadify workflow <action> ...`.
func runWorkflowCommand(ctx context.Context, action string, args []string, in io.Reader, out, stderr io.Writer) error {
	if action == "" || action == "help" || action == "--help" || action == "-h" || action == "-help" {
		_, err := io.WriteString(out, workflowHelp)
		return err
	}
	switch action {
	case "init", "setup", "pull", "diff", "test", "sync", "publish", "runs", "graph":
	default:
		return fmt.Errorf("unknown workflow subcommand %q; run `threadify workflow help`", action)
	}

	f := flag.NewFlagSet("threadify workflow "+action, flag.ContinueOnError)
	f.SetOutput(stderr)
	cf := clientFlags{timeout: 60 * time.Second}
	addClientFlags(f, &cf)
	jsonOut := f.Bool("json", false, "output JSON")
	dir := f.String("dir", "", "target directory")
	version := f.Int("version", 0, "workflow version")
	against := f.Int("against", 0, "compare against specific version")
	publish := f.Bool("publish", false, "publish synced workflow straight to live")
	yes := f.Bool("yes", false, "confirm prompts without asking")
	yesShort := f.Bool("y", false, "same as --yes")
	force := f.Bool("force", false, "override local or remote conflicts")
	team := f.String("team", "", "team slug for new workflows (admins; defaults to caller's team)")
	threadID := f.String("thread-id", "", "thread ID for test dry-run or runs filter")
	inputJSON := f.String("input", "{}", "JSON input object for ctx.input in workflow test")
	rulebookFlag := f.String("rulebook", "", "synthetic rulebook name for workflow test")
	ruleFlag := f.String("rule", "", "synthetic rule name for workflow test")
	stepName := f.String("step", "", "synthetic trigger step name for workflow test")
	contract := f.String("contract", "", "contract/rulebook filter for workflow graph")
	mockHTTP := f.String("mock-http", "{}", "mock HTTP responses JSON map")
	liveHTTP := f.Bool("live-http", false, "allow real outbound HTTP during dry-run test")
	mockFused := f.String("mock-fused", "", "mock Fused operation responses JSON file path or JSON map")
	liveFused := f.Bool("live-fused", false, "allow real outbound Fused calls during dry-run test")
	status := f.String("status", "", "filter runs by status (queued|running|completed|failed)")
	limit := f.Int("limit", 50, "maximum runs to return")
	includeDrafts := f.Bool("include-drafts", false, "include draft rulebooks and workflows in flow graph")
	f.Usage = func() { fmt.Fprint(stderr, workflowHelp) }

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
	teamSet := false
	f.Visit(func(fl *flag.Flag) {
		if fl.Name == "team" {
			teamSet = true
		}
	})
	if teamSet && action != "sync" && action != "init" && action != "setup" {
		return fmt.Errorf("--team is only supported by `threadify workflow sync` and `threadify workflow init`")
	}
	pos := f.Args()

	if action == "init" {
		if len(pos) > 1 {
			return fmt.Errorf("workflow init accepts at most one workflow name, for example: threadify workflow init notify-slack")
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
			return c.workflowSetup(ctx, targetDir, *team, *jsonOut, out)
		}
		targetDir := *dir
		if targetDir == "" {
			targetDir = defaultWorkflowsDir
		}
		if err := workflowInit(pos[0], targetDir, *jsonOut, out); err != nil {
			return err
		}
		var connected *client
		if c, err := resolveClient(cf); err == nil {
			connected = &c
		}
		autoWorkflowSetupWithTeam(ctx, connected, targetDir, *team, stderr)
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
		return c.workflowSetup(ctx, targetDir, *team, *jsonOut, out)
	}

	c, err := resolveClient(cf)
	if err != nil {
		return err
	}

	switch action {
	case "pull":
		targetDir := *dir
		if targetDir == "" {
			targetDir = defaultWorkflowsDir
		}
		name := ""
		if len(pos) > 0 {
			name = pos[0]
		}
		if len(pos) > 1 {
			return fmt.Errorf("workflow pull accepts at most one workflow name")
		}
		autoWorkflowSetup(ctx, &c, targetDir, stderr)
		return c.workflowPull(ctx, name, *version, targetDir, *force, *jsonOut, out)
	case "diff":
		if len(pos) == 1 {
			autoWorkflowSetup(ctx, &c, filepath.Dir(pos[0]), stderr)
		} else if len(pos) == 2 {
			autoWorkflowSetup(ctx, &c, ".", stderr)
		}
		return c.workflowDiff(ctx, pos, *against, *jsonOut, out)
	case "test":
		if len(pos) != 1 {
			return fmt.Errorf("workflow test requires a .workflow.ts file path")
		}
		autoWorkflowSetup(ctx, &c, filepath.Dir(pos[0]), stderr)
		return c.runWorkflowTest(ctx, pos[0], workflowTestOpts{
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
			return fmt.Errorf("workflow sync takes one .workflow.ts file or a folder of workflows")
		}
		target := defaultWorkflowsDir
		if len(pos) == 1 {
			target = pos[0]
		}
		confirmed := *yes || *yesShort
		if isDir(target) {
			autoWorkflowSetup(ctx, &c, target, stderr)
			return c.workflowSyncFolder(ctx, target, *publish, confirmed, *force, *jsonOut, *team, in, out)
		}
		autoWorkflowSetup(ctx, &c, filepath.Dir(target), stderr)
		return c.workflowSync(ctx, target, *publish, *force, *jsonOut, *team, out)
	case "publish":
		if len(pos) != 1 {
			return fmt.Errorf("workflow publish requires a workflow name, for example: threadify workflow publish notify-slack --version 2")
		}
		if *version <= 0 {
			return fmt.Errorf("workflow publish requires --version N (positive integer)")
		}
		return c.workflowPublishCmd(ctx, pos[0], *version, *jsonOut, out)
	case "runs":
		name := ""
		if len(pos) > 0 {
			name = pos[0]
		}
		if len(pos) > 1 {
			return fmt.Errorf("workflow runs accepts at most one workflow name")
		}
		return c.workflowRunsCmd(ctx, name, *threadID, *status, *limit, *jsonOut, out)
	case "graph":
		if len(pos) > 0 {
			return fmt.Errorf("workflow graph does not take positional arguments; use --contract NAME")
		}
		return c.workflowGraphCmd(ctx, *contract, *includeDrafts, *jsonOut, out)
	default:
		return fmt.Errorf("unknown workflow subcommand %q; run `threadify workflow help`", action)
	}
}

func (c client) workflowPull(ctx context.Context, name string, version int, dir string, force, jsonOut bool, out io.Writer) error {
	lock, err := readWorkflowLock(workflowLockPath)
	if err != nil {
		return err
	}
	var names []string
	if name != "" {
		names = []string{name}
	} else {
		names, err = c.workflowNames(ctx)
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
		detail, err := c.fetchWorkflowVersion(ctx, n, version, "")
		if err != nil {
			return err
		}
		resolvedName := detail.Workflow.Name
		if resolvedName == "" {
			resolvedName = n
		}
		source := detail.Version.Source
		if !strings.HasSuffix(source, "\n") {
			source += "\n"
		}
		target := filepath.Join(dir, resolvedName+".workflow.ts")
		if existingBytes, err := os.ReadFile(target); err == nil && !force {
			if prev, ok := lock.Workflows[resolvedName]; ok {
				if hashText(string(existingBytes)) != prev.ContentHash && string(existingBytes) != source {
					return fmt.Errorf("%s has local uncommitted edits; commit/stash or pass --force to overwrite", target)
				}
			}
		}
		if err := os.WriteFile(target, []byte(source), 0644); err != nil {
			return err
		}
		lock.Workflows[resolvedName] = workflowLockEntry{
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
	if err := writeWorkflowLock(workflowLockPath, lock); err != nil {
		return err
	}
	if jsonOut {
		return encodeJSON(out, map[string]any{"pulled": pulled})
	}
	if len(pulled) == 0 {
		fmt.Fprintln(out, "No workflows found.")
		return nil
	}
	for _, p := range pulled {
		fmt.Fprintf(out, "Pulled %s v%d (%s) -> %s\n", p.Name, p.Version, p.Status, p.File)
	}
	return nil
}

func (c client) workflowDiff(ctx context.Context, pos []string, against int, jsonOut bool, out io.Writer) error {
	if len(pos) == 0 || len(pos) > 2 {
		return fmt.Errorf("usage: threadify workflow diff <file> [--against N]  OR  threadify workflow diff <name@v1> <name@v2>")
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
			return fmt.Errorf("diff requires two versions of the same workflow (%q vs %q)", n1, n2)
		}
		name = n1
		d1, err := c.fetchWorkflowVersion(ctx, n1, v1, "")
		if err != nil {
			return err
		}
		d2, err := c.fetchWorkflowVersion(ctx, n2, v2, "")
		if err != nil {
			return err
		}
		leftLabel = fmt.Sprintf("%s@v%d", n1, d1.Version.Version)
		rightLabel = fmt.Sprintf("%s@v%d", n2, d2.Version.Version)
		leftSource = d1.Version.Source
		rightSource = d2.Version.Source
	} else {
		compiled, err := compileWorkflowFile(pos[0])
		if err != nil {
			return err
		}
		if compiled.Name == "" {
			return fmt.Errorf("could not determine workflow name from %s", pos[0])
		}
		name = compiled.Name
		rightLabel = pos[0] + " (local)"
		rightSource = compiled.Source
		remote, err := c.fetchWorkflowVersion(ctx, name, against, "")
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
			"workflow": name,
			"from":     leftLabel,
			"to":       rightLabel,
			"changed":  diffText != "",
			"diff":     diffText,
		})
	}
	if diffText == "" {
		fmt.Fprintf(out, "%s and %s are identical.\n", leftLabel, rightLabel)
		return nil
	}
	fmt.Fprintf(out, "Diff %s -> %s:\n\n%s", leftLabel, rightLabel, diffText)
	return nil
}

type workflowTestOpts struct {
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

func (c client) runWorkflowTest(ctx context.Context, filePath string, opts workflowTestOpts, out io.Writer) error {
	compiled, err := compileWorkflowFile(filePath)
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

	resp, err := c.workflowTest(ctx, req)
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

	fmt.Fprintf(out, "Workflow %q dry-run (%dms)\n", resp.Workflow, resp.DurationMs)
	if len(resp.Steps) > 0 {
		fmt.Fprintf(out, "  Planned steps (%d):\n", len(resp.Steps))
		for _, st := range resp.Steps {
			ctxBytes, _ := json.Marshal(st.Context)
			fmt.Fprintf(out, "    %d. %s (key: %s) context=%s\n", st.Seq, st.StepName, st.IdempotencyKey, string(ctxBytes))
		}
	}
	if len(resp.HTTPCalls) > 0 {
		fmt.Fprintf(out, "  Outbound HTTP calls (%d):\n", len(resp.HTTPCalls))
		for _, call := range resp.HTTPCalls {
			mode := "live"
			if call.Mocked {
				mode = "mocked"
			} else if call.Simulated {
				mode = "simulated"
			}
			fmt.Fprintf(out, "    - [%s] %s %s -> %d (%s)\n", call.StepName, call.Method, call.URL, call.Status, mode)
		}
	}
	if len(resp.FusedCalls) > 0 {
		fmt.Fprintf(out, "  Outbound Fused calls (%d):\n", len(resp.FusedCalls))
		for _, call := range resp.FusedCalls {
			mode := "live"
			if call.Mocked {
				mode = "mocked"
			} else if call.Simulated {
				mode = "simulated"
			}
			kind := call.Kind
			if kind == "" {
				kind = "physical"
			}
			fmt.Fprintf(out, "    - [%s] %s (%s) -> %d (%s) key=%s\n", call.StepName, call.Operation, kind, call.Status, mode, call.IdempotencyKey)
		}
	}
	if len(resp.ExtractedRefs) > 0 {
		refBytes, _ := json.Marshal(resp.ExtractedRefs)
		fmt.Fprintf(out, "  Extracted refs: %s\n", string(refBytes))
	}
	if resp.Error != "" {
		fmt.Fprintf(out, "  Error: %s\n", resp.Error)
		return errors.New(resp.Error)
	}
	return nil
}

func (c client) workflowSync(ctx context.Context, filePath string, publish, force, jsonOut bool, team string, out io.Writer) error {
	compiled, err := compileWorkflowFile(filePath)
	if err != nil {
		return err
	}
	if compiled.Name == "" {
		return fmt.Errorf("could not determine workflow name from %s", filePath)
	}

	lock, err := readWorkflowLock(workflowLockPath)
	if err != nil {
		return err
	}
	var baseVer *int
	if !force {
		if entry, ok := lock.Workflows[compiled.Name]; ok && entry.BaseVersion > 0 {
			v := entry.BaseVersion
			baseVer = &v
		}
	}
	var gitCommitPtr *string
	if sha := detectGitCommit(filepath.Dir(filePath)); sha != "" {
		gitCommitPtr = &sha
	}

	body, err := json.Marshal(workflowSyncRequest{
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
	status, _, raw, err := c.requestRaw(ctx, "POST", "/v1/workflows/sync", "application/json", body)
	if err != nil {
		return err
	}
	if status == 409 {
		var conflict workflowConflictDTO
		if json.Unmarshal(raw, &conflict) == nil && conflict.Message != "" {
			return errors.New(conflict.Message)
		}
		return &httpError{Status: status, Body: redact(string(raw), c.key)}
	}
	if status < 200 || status >= 300 {
		return &httpError{Status: status, Body: redact(string(raw), c.key)}
	}
	var resp workflowSyncRespDTO
	if err := json.Unmarshal(raw, &resp); err != nil {
		return err
	}

	lock.Workflows[resp.Workflow.Name] = workflowLockEntry{
		Name:        resp.Workflow.Name,
		File:        filePath,
		BaseVersion: resp.Version.Version,
		ContentHash: resp.Version.ContentHash,
		SyncedAt:    time.Now().UTC(),
	}
	if err := writeWorkflowLock(workflowLockPath, lock); err != nil {
		return err
	}

	if jsonOut {
		return encodeJSON(out, resp)
	}
	verb := "Updated"
	if resp.Created {
		verb = "Created"
	} else if resp.Unchanged {
		verb = "Unchanged"
	}
	fmt.Fprintf(out, "%s workflow %q v%d (%s)\n", verb, resp.Workflow.Name, resp.Version.Version, resp.Version.Status)
	return nil
}

func (c client) workflowPublishCmd(ctx context.Context, name string, version int, jsonOut bool, out io.Writer) error {
	resp, err := c.workflowPublish(ctx, name, version)
	if err != nil {
		return err
	}
	lock, lockErr := readWorkflowLock(workflowLockPath)
	if lockErr == nil {
		if entry, ok := lock.Workflows[resp.Workflow.Name]; ok && entry.BaseVersion < resp.Workflow.LatestVersion {
			entry.BaseVersion = resp.Workflow.LatestVersion
			lock.Workflows[resp.Workflow.Name] = entry
			_ = writeWorkflowLock(workflowLockPath, lock)
		}
	}
	if jsonOut {
		return encodeJSON(out, resp)
	}
	fmt.Fprintf(out, "Published workflow %q v%d (status: %s)\n", resp.Workflow.Name, resp.Version.Version, resp.Version.Status)
	return nil
}

func (c client) workflowRunsCmd(ctx context.Context, name, threadID, status string, limit int, jsonOut bool, out io.Writer) error {
	runs, err := c.fetchWorkflowRuns(ctx, name, threadID, status, limit)
	if err != nil {
		return err
	}
	if jsonOut {
		return encodeJSON(out, map[string]any{"runs": runs})
	}
	if len(runs) == 0 {
		fmt.Fprintln(out, "No workflow runs found.")
		return nil
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "RUN ID\tWORKFLOW\tVER\tSTATUS\tTRIGGER\tTHREAD\tTARGET\tSTEPS")
	for _, r := range runs {
		target := "-"
		if r.TargetThreadID != nil && *r.TargetThreadID != "" {
			target = *r.TargetThreadID
		}
		fmt.Fprintf(tw, "%s\t%s\tv%d\t%s\t%s\t%s\t%s\t%d\n",
			r.ID, r.WorkflowName, r.WorkflowVersion, r.Status, r.TriggerType, r.TriggerThreadID, target, len(r.Steps))
	}
	return tw.Flush()
}

func (c client) workflowGraphCmd(ctx context.Context, contract string, includeDrafts, jsonOut bool, out io.Writer) error {
	graph, err := c.fetchWorkflowFlowGraph(ctx, contract, includeDrafts)
	if err != nil {
		return err
	}
	if jsonOut {
		return encodeJSON(out, graph)
	}
	return printWorkflowFlowGraph(out, graph)
}

func printWorkflowFlowGraph(out io.Writer, g workflowFlowGraphDTO) error {
	nodeByID := make(map[string]flowGraphNodeDTO, len(g.Nodes))
	for _, n := range g.Nodes {
		nodeByID[n.ID] = n
	}
	edgesFrom := make(map[string][]flowGraphEdgeDTO)
	for _, e := range g.Edges {
		edgesFrom[e.From] = append(edgesFrom[e.From], e)
	}

	title := "System Flow Graph"
	if g.Contract != "" {
		title += " (" + g.Contract + ")"
	}
	if g.IncludeDrafts {
		title += " [including drafts]"
	}
	fmt.Fprintf(out, "%s — %d rulebooks, %d rules, %d workflows, %d inputs, %d steps\n",
		title, g.Summary.Rulebooks, g.Summary.Rules, g.Summary.Workflows, g.Summary.Inputs, g.Summary.Steps)

	if len(g.Nodes) == 0 {
		fmt.Fprintln(out, "  (no live rulebooks or workflows found; pass --include-drafts to inspect drafts)")
	}

	// Render Inputs / Steps / Events -> Rules -> Workflows -> HTTP / Workflow Steps -> Downstream Rules
	var roots []flowGraphNodeDTO
	for _, n := range g.Nodes {
		if n.Kind == "input" || n.Kind == "step" || n.Kind == "event" {
			roots = append(roots, n)
		}
	}
	sort.Slice(roots, func(i, j int) bool { return roots[i].ID < roots[j].ID })

	printedWorkflow := map[string]bool{}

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
					if wf, ok := nodeByID[re.To]; ok && wf.Kind == "workflow" {
						printedWorkflow[wf.ID] = true
						printWorkflowSubtree(out, "  │   ", re.Label, wf, edgesFrom, nodeByID)
					}
				}
			case "workflow":
				printedWorkflow[target.ID] = true
				printWorkflowSubtree(out, "  ", e.Label, target, edgesFrom, nodeByID)
			}
		}
	}

	for _, n := range g.Nodes {
		if n.Kind == "workflow" && !printedWorkflow[n.ID] {
			printWorkflowSubtree(out, "", "unlinked", n, edgesFrom, nodeByID)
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

func printWorkflowSubtree(out io.Writer, indent, edgeLabel string, wf flowGraphNodeDTO, edgesFrom map[string][]flowGraphEdgeDTO, nodeByID map[string]flowGraphNodeDTO) {
	statusTag := ""
	if wf.Status != "" {
		statusTag = fmt.Sprintf(" v%d (%s)", wf.Version, wf.Status)
	}
	fmt.Fprintf(out, "%s└─ (%s) -> [workflow] %s%s\n", indent, fallbackStr(edgeLabel, "triggerWorkflow"), wf.Label, statusTag)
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
