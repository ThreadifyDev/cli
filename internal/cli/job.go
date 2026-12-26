package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const jobHelp = `Threadify hosted job commands

  threadify job init [name] [--agent] [--skill SKILL] [--schedule CRON] [--instructions TEXT] [--on EVENT,...] [--provider nango|fused] [--dir threadify/jobs] [--team <slug>] [--json]
  threadify job list [--search TEXT] [--team <slug>] [--limit 50] [--offset 0] [--json]
  threadify job pull [name] [--version N] [--dir threadify/jobs] [--force] [--json]
  threadify job diff [file | name@v1 name@v2] [--against N] [--json]
  threadify job test <file> [--event NAME] [--input JSON] [--thread-id ID] [--rulebook NAME] [--rule NAME] [--step NAME] [--mock-http JSON] [--live-http] [--mock-fused <json-file-or-json>] [--live-fused] [--json]
  threadify job sync [file | folder] [--team <slug>] [--publish] [--yes] [--force] [--json]
  threadify job publish <name> --version N [--json]
  threadify job run <name> [--input JSON] [--json]
  threadify job pause <name> [--json]
  threadify job resume <name> [--json]
  threadify job delete <name> [--version N] [--yes] [--json]
  threadify job runs [name] [--thread-id ID] [--status STATUS] [--limit 50] [--json]
  threadify job graph [--rulebook <name>] [--include-drafts] [--json]

job sync creates a draft version by default; pass --publish or run
'threadify job publish <name> --version N' to promote a version to live.
job sync with a folder (default threadify/jobs) finds every .job.ts,
shows which jobs changed and the versions that would be created, then asks
once. --yes (or --y) skips the prompt.
job init <name> scaffolds a starter .job.ts (Code or Agent) and refreshes local
@threadify/jobs editor types (including connected Fused operations and inbound
event schemas). Pass --agent (with optional --skill, --schedule, --instructions,
or --on) to scaffold an AI Agent job; pass --on stripe.charge.disputed to
scaffold an event-triggered job; pass --provider nango or --provider fused to
include a connector call. Without a name, init only refreshes types.
`

type jobCmdFlags struct {
	cf            clientFlags
	jsonOut       bool
	dir           string
	onEvents      string
	provider      string
	agent         bool
	skill         string
	schedule      string
	instructions  string
	search        string
	event         string
	version       int
	against       int
	publish       bool
	yes           bool
	yesShort      bool
	force         bool
	team          string
	threadID      string
	inputJSON     string
	rulebook      string
	rule          string
	stepName      string
	mockHTTP      string
	liveHTTP      bool
	mockFused     string
	liveFused     bool
	status        string
	limit         int
	offset        int
	includeDrafts bool
	seen          map[string]bool
}

// runJobCommand executes `threadify job <action> ...`.
func runJobCommand(ctx context.Context, action string, args []string, in io.Reader, out, stderr io.Writer) error {
	if isHelpAction(action) {
		return writeWrappedHelp(out, jobHelp)
	}
	if !jobIsKnownAction(action) {
		return fmt.Errorf("unknown job subcommand %q; run `threadify job help`", action)
	}
	fl, pos, helpShown, err := jobParseFlags(action, args, stderr)
	if err != nil {
		return err
	}
	if helpShown {
		return nil
	}
	if action == "init" {
		return jobRunInitAction(ctx, fl, pos, out, stderr)
	}
	if action == "setup" {
		return jobRunSetupAction(ctx, fl, out)
	}
	c, err := resolveClient(fl.cf)
	if err != nil {
		return err
	}
	return c.jobDispatchConnected(ctx, action, fl, pos, in, out, stderr)
}

type jobActionHandler func(client, context.Context, jobCmdFlags, []string, io.Reader, io.Writer, io.Writer) error

var jobConnectedHandlers = map[string]jobActionHandler{
	"list":    func(c client, ctx context.Context, fl jobCmdFlags, pos []string, _ io.Reader, out, _ io.Writer) error { return c.jobRunListAction(ctx, fl, pos, out) },
	"pull":    func(c client, ctx context.Context, fl jobCmdFlags, pos []string, _ io.Reader, out, stderr io.Writer) error { return c.jobRunPullAction(ctx, fl, pos, out, stderr) },
	"diff":    func(c client, ctx context.Context, fl jobCmdFlags, pos []string, _ io.Reader, out, stderr io.Writer) error { return c.jobRunDiffAction(ctx, fl, pos, out, stderr) },
	"test":    func(c client, ctx context.Context, fl jobCmdFlags, pos []string, _ io.Reader, out, stderr io.Writer) error { return c.jobRunTestAction(ctx, fl, pos, out, stderr) },
	"sync":    func(c client, ctx context.Context, fl jobCmdFlags, pos []string, in io.Reader, out, stderr io.Writer) error { return c.jobRunSyncAction(ctx, fl, pos, in, out, stderr) },
	"publish": func(c client, ctx context.Context, fl jobCmdFlags, pos []string, _ io.Reader, out, _ io.Writer) error { return c.jobRunPublishAction(ctx, fl, pos, out) },
	"run":     func(c client, ctx context.Context, fl jobCmdFlags, pos []string, _ io.Reader, out, _ io.Writer) error { return c.jobRunNowAction(ctx, fl, pos, out) },
	"pause":   func(c client, ctx context.Context, fl jobCmdFlags, pos []string, _ io.Reader, out, _ io.Writer) error { return c.jobRunPauseAction(ctx, fl, pos, out) },
	"resume":  func(c client, ctx context.Context, fl jobCmdFlags, pos []string, _ io.Reader, out, _ io.Writer) error { return c.jobRunResumeAction(ctx, fl, pos, out) },
	"delete":  func(c client, ctx context.Context, fl jobCmdFlags, pos []string, in io.Reader, out, _ io.Writer) error { return c.jobRunDeleteAction(ctx, fl, pos, in, out) },
	"runs":    func(c client, ctx context.Context, fl jobCmdFlags, pos []string, _ io.Reader, out, _ io.Writer) error { return c.jobRunRunsAction(ctx, fl, pos, out) },
	"graph":   func(c client, ctx context.Context, fl jobCmdFlags, pos []string, _ io.Reader, out, _ io.Writer) error { return c.jobRunGraphAction(ctx, fl, pos, out) },
}

func jobIsKnownAction(action string) bool {
	if action == "init" || action == "setup" {
		return true
	}
	_, ok := jobConnectedHandlers[action]
	return ok
}

func jobRegisterFlags(f *flag.FlagSet, fl *jobCmdFlags) {
	addClientFlags(f, &fl.cf)
	f.BoolVar(&fl.jsonOut, "json", false, "output JSON")
	f.StringVar(&fl.dir, "dir", "", "target directory")
	f.StringVar(&fl.onEvents, "on", "", "comma-separated inbound event keys for job init (e.g. stripe.charge.disputed,code.push)")
	f.StringVar(&fl.provider, "provider", "", "job init connector: nango or fused (default: HTTP starter)")
	f.BoolVar(&fl.agent, "agent", false, "scaffold an AI Agent job in job init")
	f.StringVar(&fl.skill, "skill", "", "embedded skill to preload in an Agent job (job init)")
	f.StringVar(&fl.schedule, "schedule", "", "5-field cron schedule for job init (e.g. \"0 9 * * 1\")")
	f.StringVar(&fl.instructions, "instructions", "", "agent prompt instructions for job init")
	f.StringVar(&fl.search, "search", "", "search filter for job list")
	f.StringVar(&fl.event, "event", "", "inbound event name to simulate in job test (sets triggerType=event)")
	f.IntVar(&fl.version, "version", 0, "job version")
	f.IntVar(&fl.against, "against", 0, "compare against specific version")
	f.BoolVar(&fl.publish, "publish", false, "publish synced job straight to live")
	f.BoolVar(&fl.yes, "yes", false, "confirm prompts without asking")
	f.BoolVar(&fl.yesShort, "y", false, "same as --yes")
	f.BoolVar(&fl.force, "force", false, "override local or remote conflicts")
	f.StringVar(&fl.team, "team", "", "team slug for job list, sync, or init")
	f.StringVar(&fl.threadID, "thread-id", "", "thread ID for test dry-run or runs filter")
	f.StringVar(&fl.inputJSON, "input", "{}", "JSON input object for job test or job run")
	f.StringVar(&fl.rulebook, "rulebook", "", "rulebook name: synthetic rulebook for job test, filter for job graph")
	f.StringVar(&fl.rule, "rule", "", "synthetic rule name for job test")
	f.StringVar(&fl.stepName, "step", "", "synthetic trigger step name for job test")
	f.StringVar(&fl.mockHTTP, "mock-http", "{}", "mock HTTP responses JSON map")
	f.BoolVar(&fl.liveHTTP, "live-http", false, "allow real outbound HTTP during dry-run test")
	f.StringVar(&fl.mockFused, "mock-fused", "", "mock Fused operation responses JSON file path or JSON map")
	f.BoolVar(&fl.liveFused, "live-fused", false, "allow real outbound Fused calls during dry-run test")
	f.StringVar(&fl.status, "status", "", "filter runs by status (queued|running|completed|failed)")
	f.IntVar(&fl.limit, "limit", 50, "maximum items to return")
	f.IntVar(&fl.offset, "offset", 0, "pagination offset for job list")
	f.BoolVar(&fl.includeDrafts, "include-drafts", false, "include draft rulebooks and jobs in flow graph")
}

func jobParseFlags(action string, args []string, stderr io.Writer) (jobCmdFlags, []string, bool, error) {
	f := flag.NewFlagSet("threadify job "+action, flag.ContinueOnError)
	f.SetOutput(stderr)
	fl := jobCmdFlags{cf: clientFlags{timeout: 60 * time.Second}}
	jobRegisterFlags(f, &fl)
	f.Usage = func() { fmt.Fprint(stderr, jobHelp) }

	reordered, err := reorderRuleFlags(f, args)
	if err != nil {
		return fl, nil, false, err
	}
	if err := f.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return fl, nil, true, nil
		}
		return fl, nil, false, err
	}
	if fl.cf.timeout <= 0 {
		return fl, nil, false, fmt.Errorf("timeout must be positive")
	}
	fl.seen = collectVisitedFlags(f)
	if err := jobValidateFlags(action, fl); err != nil {
		return fl, nil, false, err
	}
	return fl, f.Args(), false, nil
}

func jobValidateFlags(action string, fl jobCmdFlags) error {
	if err := jobValidateInitOnlyFlags(action, fl); err != nil {
		return err
	}
	if fl.seen["event"] && action != "test" {
		return fmt.Errorf("--event is only supported by `threadify job test`")
	}
	if err := jobValidateProviderFlag(action, fl); err != nil {
		return err
	}
	if fl.seen["team"] && !jobSupportsTeamFlag(action) {
		return fmt.Errorf("--team is only supported by `threadify job list`, `threadify job sync`, and `threadify job init`")
	}
	return nil
}

func jobSupportsTeamFlag(action string) bool {
	return action == "sync" || action == "init" || action == "setup" || action == "list"
}

func jobValidateInitOnlyFlags(action string, fl jobCmdFlags) error {
	for _, name := range []string{"on", "agent", "skill", "schedule", "instructions"} {
		if fl.seen[name] && action != "init" {
			return fmt.Errorf("--%s is only supported by `threadify job init`", name)
		}
	}
	if fl.seen["provider"] && (fl.agent || fl.seen["skill"] || fl.seen["instructions"]) {
		return fmt.Errorf("--provider cannot be combined with Agent job flags (--agent, --skill, --instructions)")
	}
	return nil
}

func jobValidateProviderFlag(action string, fl jobCmdFlags) error {
	if !fl.seen["provider"] {
		return nil
	}
	if action != "init" {
		return fmt.Errorf("--provider is only supported by `threadify job init`")
	}
	if fl.provider != "nango" && fl.provider != "fused" {
		return fmt.Errorf("unsupported job provider %q; use --provider nango or --provider fused", fl.provider)
	}
	return nil
}

func jobRunInitAction(ctx context.Context, fl jobCmdFlags, pos []string, out, stderr io.Writer) error {
	if len(pos) > 1 {
		return fmt.Errorf("job init accepts at most one job name, for example: threadify job init notify-slack")
	}
	if len(pos) == 0 {
		return jobRunSetupAction(ctx, fl, out)
	}
	targetDir := defaultDir(fl.dir, defaultJobsDir)
	opts := jobInitOptions{
		provider:     fl.provider,
		onEvents:     parseCSVFlag(fl.onEvents),
		agent:        fl.agent,
		skill:        fl.skill,
		schedule:     fl.schedule,
		instructions: fl.instructions,
	}
	if err := jobInit(pos[0], targetDir, opts, fl.jsonOut, out); err != nil {
		return err
	}
	var connected *client
	if c, err := resolveClient(fl.cf); err == nil {
		connected = &c
	}
	autoJobSetupWithOptions(ctx, connected, targetDir, jobEditorOptions{team: fl.team, provider: fl.provider}, stderr)
	return nil
}

func jobRunSetupAction(ctx context.Context, fl jobCmdFlags, out io.Writer) error {
	targetDir := defaultDir(fl.dir, ".")
	var c client
	if resolved, err := resolveClient(fl.cf); err == nil {
		c = resolved
	}
	return c.jobSetup(ctx, targetDir, jobEditorOptions{team: fl.team, provider: fl.provider}, fl.jsonOut, out)
}

func (c client) jobDispatchConnected(ctx context.Context, action string, fl jobCmdFlags, pos []string, in io.Reader, out, stderr io.Writer) error {
	handler, ok := jobConnectedHandlers[action]
	if !ok {
		return fmt.Errorf("unknown job subcommand %q; run `threadify job help`", action)
	}
	return handler(c, ctx, fl, pos, in, out, stderr)
}

func (c client) jobRunListAction(ctx context.Context, fl jobCmdFlags, pos []string, out io.Writer) error {
	if len(pos) > 0 {
		return fmt.Errorf("job list does not take positional arguments; use --search TEXT")
	}
	res, err := c.fetchJobsList(ctx, fl.search, fl.team, fl.limit, fl.offset)
	if err != nil {
		return err
	}
	if fl.jsonOut {
		return encodeJSON(out, res)
	}
	if len(res.Items) == 0 {
		fmt.Fprintln(out, "No jobs found.")
		return nil
	}
	rows := make([][]string, 0, len(res.Items))
	for _, it := range res.Items {
		rows = append(rows, jobListRow(it))
	}
	writeTable(out, []string{"NAME", "MODE", "STATUS", "LIVE", "SCHEDULE", "TAGS"}, rows)
	return nil
}

func jobDisplayMode(it jobDefDTO) string {
	if it.Kind == "app" {
		return "app"
	}
	if strings.TrimSpace(it.Mode) != "" {
		return strings.TrimSpace(it.Mode)
	}
	return "code"
}

func jobDisplayEnabled(enabled *bool) string {
	if enabled != nil && !*enabled {
		return "paused"
	}
	return "active"
}

func jobDisplaySchedule(cron, tz string) string {
	cron = strings.TrimSpace(cron)
	if cron == "" {
		return "-"
	}
	tz = strings.TrimSpace(tz)
	if tz == "" || tz == "UTC" {
		return cron
	}
	return cron + " (" + tz + ")"
}

func jobListRow(it jobDefDTO) []string {
	live := "-"
	if it.LiveVersion != nil && *it.LiveVersion > 0 {
		live = fmt.Sprintf("v%d", *it.LiveVersion)
	} else if it.LatestVersion > 0 {
		live = fmt.Sprintf("draft v%d", it.LatestVersion)
	}
	tags := "-"
	if len(it.Tags) > 0 {
		tags = strings.Join(it.Tags, ",")
	}
	return []string{it.Name, jobDisplayMode(it), jobDisplayEnabled(it.Enabled), live, jobDisplaySchedule(it.ScheduleCron, it.Timezone), tags}
}

func (c client) jobRunNowAction(ctx context.Context, fl jobCmdFlags, pos []string, out io.Writer) error {
	if len(pos) != 1 {
		return fmt.Errorf("usage: threadify job run <name> [--input JSON] [--json]")
	}
	inputMap, err := jobParseOptionalJSONMap(fl.inputJSON, "--input")
	if err != nil {
		return err
	}
	run, err := c.jobRunNow(ctx, pos[0], inputMap)
	if err != nil {
		return err
	}
	if fl.jsonOut {
		return encodeJSON(out, map[string]any{"run": run})
	}
	name := fallbackStr(run.JobName, pos[0])
	fmt.Fprintf(out, "Queued run %s for %s (v%d, %s)\n", shortID(run.ID), name, run.JobVersion, fallbackStr(run.Status, "queued"))
	nextStep(out, "check run status", "threadify job runs "+shellArg(name))
	return nil
}

func (c client) jobRunPauseAction(ctx context.Context, fl jobCmdFlags, pos []string, out io.Writer) error {
	if len(pos) != 1 {
		return fmt.Errorf("usage: threadify job pause <name> [--json]")
	}
	updated, err := c.jobPause(ctx, pos[0])
	if err != nil {
		return err
	}
	if fl.jsonOut {
		return encodeJSON(out, map[string]any{"job": updated})
	}
	fmt.Fprintf(out, "Paused %s (%s, paused)\n", fallbackStr(updated.Name, pos[0]), jobDisplayMode(updated))
	return nil
}

func (c client) jobRunResumeAction(ctx context.Context, fl jobCmdFlags, pos []string, out io.Writer) error {
	if len(pos) != 1 {
		return fmt.Errorf("usage: threadify job resume <name> [--json]")
	}
	updated, err := c.jobResume(ctx, pos[0])
	if err != nil {
		return err
	}
	if fl.jsonOut {
		return encodeJSON(out, map[string]any{"job": updated})
	}
	fmt.Fprintf(out, "Resumed %s (%s, active)\n", fallbackStr(updated.Name, pos[0]), jobDisplayMode(updated))
	return nil
}

func (c client) jobRunPullAction(ctx context.Context, fl jobCmdFlags, pos []string, out, stderr io.Writer) error {
	targetDir := defaultDir(fl.dir, defaultJobsDir)
	name := ""
	if len(pos) > 0 {
		name = pos[0]
	}
	if len(pos) > 1 {
		return fmt.Errorf("job pull accepts at most one job name")
	}
	autoJobSetup(ctx, &c, targetDir, stderr)
	return c.jobPull(ctx, name, fl.version, targetDir, fl.force, fl.jsonOut, out)
}

func (c client) jobRunDiffAction(ctx context.Context, fl jobCmdFlags, pos []string, out, stderr io.Writer) error {
	if len(pos) == 1 {
		autoJobSetup(ctx, &c, filepath.Dir(pos[0]), stderr)
	} else if len(pos) == 2 {
		autoJobSetup(ctx, &c, ".", stderr)
	}
	return c.jobDiff(ctx, pos, fl.against, fl.jsonOut, out)
}

func (c client) jobRunTestAction(ctx context.Context, fl jobCmdFlags, pos []string, out, stderr io.Writer) error {
	if len(pos) != 1 {
		return fmt.Errorf("job test requires a .job.ts file path")
	}
	autoJobSetup(ctx, &c, filepath.Dir(pos[0]), stderr)
	return c.runJobTest(ctx, pos[0], jobTestOpts{
		ThreadID:  fl.threadID,
		InputJSON: fl.inputJSON,
		Rulebook:  fl.rulebook,
		Rule:      fl.rule,
		Event:     fl.event,
		StepName:  fl.stepName,
		MockHTTP:  fl.mockHTTP,
		LiveHTTP:  fl.liveHTTP,
		MockFused: fl.mockFused,
		LiveFused: fl.liveFused,
		JSONOut:   fl.jsonOut,
	}, out)
}

func (c client) jobRunSyncAction(ctx context.Context, fl jobCmdFlags, pos []string, in io.Reader, out, stderr io.Writer) error {
	if len(pos) > 1 {
		return fmt.Errorf("job sync takes one .job.ts file or a folder of jobs")
	}
	target := defaultJobsDir
	if len(pos) == 1 {
		target = pos[0]
	}
	confirmed := fl.yes || fl.yesShort
	if isDir(target) {
		autoJobSetup(ctx, &c, target, stderr)
		return c.jobSyncFolder(ctx, target, fl.publish, confirmed, fl.force, fl.jsonOut, fl.team, in, out)
	}
	autoJobSetup(ctx, &c, filepath.Dir(target), stderr)
	return c.jobSync(ctx, target, fl.publish, fl.force, fl.jsonOut, fl.team, out)
}

func (c client) jobRunPublishAction(ctx context.Context, fl jobCmdFlags, pos []string, out io.Writer) error {
	if len(pos) != 1 {
		return fmt.Errorf("job publish requires a job name, for example: threadify job publish notify-slack --version 2")
	}
	if fl.version <= 0 {
		return fmt.Errorf("job publish requires --version N (positive integer)")
	}
	return c.jobPublishCmd(ctx, pos[0], fl.version, fl.jsonOut, out)
}

func (c client) jobRunDeleteAction(ctx context.Context, fl jobCmdFlags, pos []string, in io.Reader, out io.Writer) error {
	if len(pos) != 1 || fl.version < 0 {
		return fmt.Errorf("usage: threadify job delete <name> [--version N] [--yes] [--json]")
	}
	return c.deleteVersionedResource(ctx, "job", "/v1/jobs", pos[0], fl.version, fl.yes || fl.yesShort, fl.jsonOut, in, out)
}

func (c client) jobRunRunsAction(ctx context.Context, fl jobCmdFlags, pos []string, out io.Writer) error {
	name := ""
	if len(pos) > 0 {
		name = pos[0]
	}
	if len(pos) > 1 {
		return fmt.Errorf("job runs accepts at most one job name")
	}
	return c.jobRunsCmd(ctx, name, fl.threadID, fl.status, fl.limit, fl.jsonOut, out)
}

func (c client) jobRunGraphAction(ctx context.Context, fl jobCmdFlags, pos []string, out io.Writer) error {
	if len(pos) > 0 {
		return fmt.Errorf("job graph does not take positional arguments; use --rulebook NAME")
	}
	return c.jobGraphCmd(ctx, fl.rulebook, fl.includeDrafts, fl.jsonOut, out)
}

type jobPulledItem struct {
	Name    string `json:"name"`
	Version int    `json:"version"`
	Status  string `json:"status"`
	File    string `json:"file"`
}

func (c client) jobPull(ctx context.Context, name string, version int, dir string, force, jsonOut bool, out io.Writer) error {
	lock, err := readJobLock(jobLockPath)
	if err != nil {
		return err
	}
	names, err := c.jobPullNames(ctx, name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	var pulled []jobPulledItem
	for _, n := range names {
		item, err := c.jobPullOne(ctx, n, version, dir, force, &lock)
		if err != nil {
			return err
		}
		pulled = append(pulled, item)
	}
	if err := writeJobLock(jobLockPath, lock); err != nil {
		return err
	}
	return jobWritePullOutput(pulled, jsonOut, out)
}

func (c client) jobPullNames(ctx context.Context, name string) ([]string, error) {
	if name != "" {
		return []string{name}, nil
	}
	return c.jobNames(ctx)
}

func (c client) jobPullOne(ctx context.Context, name string, version int, dir string, force bool, lock *jobLockFile) (jobPulledItem, error) {
	detail, err := c.fetchJobVersion(ctx, name, version, "")
	if err != nil {
		return jobPulledItem{}, err
	}
	resolvedName := fallbackStr(detail.Job.Name, name)
	source := detail.Version.Source
	if !strings.HasSuffix(source, "\n") {
		source += "\n"
	}
	target := filepath.Join(dir, resolvedName+".job.ts")
	if err := jobCheckLocalEditConflict(target, resolvedName, source, force, *lock); err != nil {
		return jobPulledItem{}, err
	}
	if err := os.WriteFile(target, []byte(source), 0644); err != nil {
		return jobPulledItem{}, err
	}
	lock.Jobs[resolvedName] = jobLockEntry{
		Name:        resolvedName,
		File:        target,
		BaseVersion: detail.Version.Version,
		ContentHash: hashText(source),
		SyncedAt:    time.Now().UTC(),
	}
	return jobPulledItem{
		Name:    resolvedName,
		Version: detail.Version.Version,
		Status:  detail.Version.Status,
		File:    target,
	}, nil
}

func jobCheckLocalEditConflict(target, resolvedName, source string, force bool, lock jobLockFile) error {
	if force {
		return nil
	}
	existingBytes, err := os.ReadFile(target)
	if err != nil {
		return nil
	}
	prev, ok := lock.Jobs[resolvedName]
	if !ok {
		return nil
	}
	if hashText(string(existingBytes)) != prev.ContentHash && string(existingBytes) != source {
		return fmt.Errorf("%s has local uncommitted edits; commit/stash or pass --force to overwrite", target)
	}
	return nil
}

func jobWritePullOutput(pulled []jobPulledItem, jsonOut bool, out io.Writer) error {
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

type jobDiffSpec struct {
	name        string
	leftLabel   string
	rightLabel  string
	leftSource  string
	rightSource string
}

func (c client) jobDiff(ctx context.Context, pos []string, against int, jsonOut bool, out io.Writer) error {
	if len(pos) == 0 || len(pos) > 2 {
		return fmt.Errorf("usage: threadify job diff <file> [--against N]  OR  threadify job diff <name@v1> <name@v2>")
	}
	var spec jobDiffSpec
	var err error
	if len(pos) == 2 {
		spec, err = c.jobDiffRemoteVersions(ctx, pos[0], pos[1])
	} else {
		spec, err = c.jobDiffLocalAgainstRemote(ctx, pos[0], against)
	}
	if err != nil {
		return err
	}
	return jobWriteDiffOutput(spec, jsonOut, out)
}

func (c client) jobDiffRemoteVersions(ctx context.Context, leftRef, rightRef string) (jobDiffSpec, error) {
	n1, v1, err := parseVersionRef(leftRef)
	if err != nil {
		return jobDiffSpec{}, err
	}
	n2, v2, err := parseVersionRef(rightRef)
	if err != nil {
		return jobDiffSpec{}, err
	}
	if n1 != n2 {
		return jobDiffSpec{}, fmt.Errorf("diff requires two versions of the same job (%q vs %q)", n1, n2)
	}
	d1, err := c.fetchJobVersion(ctx, n1, v1, "")
	if err != nil {
		return jobDiffSpec{}, err
	}
	d2, err := c.fetchJobVersion(ctx, n2, v2, "")
	if err != nil {
		return jobDiffSpec{}, err
	}
	return jobDiffSpec{
		name:        n1,
		leftLabel:   fmt.Sprintf("%s@v%d", n1, d1.Version.Version),
		rightLabel:  fmt.Sprintf("%s@v%d", n2, d2.Version.Version),
		leftSource:  d1.Version.Source,
		rightSource: d2.Version.Source,
	}, nil
}

func (c client) jobDiffLocalAgainstRemote(ctx context.Context, filePath string, against int) (jobDiffSpec, error) {
	compiled, err := compileJobFile(filePath)
	if err != nil {
		return jobDiffSpec{}, err
	}
	if compiled.Name == "" {
		return jobDiffSpec{}, fmt.Errorf("could not determine job name from %s", filePath)
	}
	spec := jobDiffSpec{
		name:        compiled.Name,
		rightLabel:  filePath + " (local)",
		rightSource: compiled.Source,
	}
	remote, err := c.fetchJobVersion(ctx, compiled.Name, against, "")
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "not found") {
			spec.leftLabel = compiled.Name + " (not yet on Engine)"
			return spec, nil
		}
		return jobDiffSpec{}, err
	}
	spec.leftLabel = fmt.Sprintf("%s@v%d (%s)", compiled.Name, remote.Version.Version, remote.Version.Status)
	spec.leftSource = remote.Version.Source
	return spec, nil
}

func jobWriteDiffOutput(spec jobDiffSpec, jsonOut bool, out io.Writer) error {
	diffText := unifiedDiff(spec.leftLabel, spec.rightLabel, spec.leftSource, spec.rightSource)
	if jsonOut {
		return encodeJSON(out, map[string]any{
			"job":     spec.name,
			"from":    spec.leftLabel,
			"to":      spec.rightLabel,
			"changed": diffText != "",
			"diff":    diffText,
		})
	}
	if diffText == "" {
		fmt.Fprintf(out, "%s and %s are identical.\n", spec.leftLabel, spec.rightLabel)
		return nil
	}
	fmt.Fprintf(out, "Diff %s -> %s:\n\n%s", spec.leftLabel, spec.rightLabel, diffText)
	return nil
}

type jobTestOpts struct {
	ThreadID  string
	InputJSON string
	Rulebook  string
	Rule      string
	Event     string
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
	inputMap, err := jobParseOptionalJSONMap(opts.InputJSON, "--input")
	if err != nil {
		return err
	}
	mockMap, err := jobParseOptionalJSONMap(opts.MockHTTP, "--mock-http")
	if err != nil {
		return err
	}
	mockFusedMap, err := jobParseMockFused(opts.MockFused)
	if err != nil {
		return err
	}
	req := jobBuildTestRequest(compiled, opts, inputMap, mockMap, mockFusedMap)
	resp, err := c.jobTest(ctx, req)
	if err != nil {
		return err
	}
	if opts.JSONOut {
		return jobWriteTestJSON(resp, out)
	}
	return jobWriteTestSummary(resp, out)
}

func jobParseOptionalJSONMap(raw, flagName string) (map[string]any, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" {
		return nil, nil
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return nil, fmt.Errorf("invalid %s JSON: %w", flagName, err)
	}
	return parsed, nil
}

func jobParseMockFused(raw string) (map[string]any, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" {
		return nil, nil
	}
	fusedBytes, err := jobReadMockFusedBytes(trimmed)
	if err != nil {
		return nil, err
	}
	var parsed map[string]any
	if err := json.Unmarshal(fusedBytes, &parsed); err != nil {
		return nil, fmt.Errorf("invalid --mock-fused JSON: %w", err)
	}
	return parsed, nil
}

func jobReadMockFusedBytes(rawMockFused string) ([]byte, error) {
	if strings.HasPrefix(rawMockFused, "@") {
		fBytes, err := os.ReadFile(strings.TrimPrefix(rawMockFused, "@"))
		if err != nil {
			return nil, fmt.Errorf("read --mock-fused file: %w", err)
		}
		return fBytes, nil
	}
	if !strings.HasPrefix(rawMockFused, "{") {
		fBytes, err := os.ReadFile(rawMockFused)
		if err != nil {
			return nil, fmt.Errorf("read --mock-fused file %q: %w", rawMockFused, err)
		}
		return fBytes, nil
	}
	return []byte(rawMockFused), nil
}

func jobBuildTestRequest(compiled compiledJob, opts jobTestOpts, inputMap, mockMap, mockFusedMap map[string]any) map[string]any {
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
	if strings.TrimSpace(opts.Event) != "" {
		req["triggerType"] = "event"
		req["rule"] = strings.TrimSpace(opts.Event)
	} else if opts.Rule != "" {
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
	return req
}

func jobWriteTestJSON(resp jobTestRespDTO, out io.Writer) error {
	if err := encodeJSON(out, resp); err != nil {
		return err
	}
	if resp.Error != "" {
		return errors.New(resp.Error)
	}
	return nil
}

func jobWriteTestSummary(resp jobTestRespDTO, out io.Writer) error {
	outcome := "passed"
	if resp.Error != "" {
		outcome = "failed"
	}
	fmt.Fprintf(out, "%s: dry run %s (%dms, nothing was sent)\n", resp.Job, outcome, resp.DurationMs)
	if len(resp.DeclaredTriggers) > 0 {
		fmt.Fprintf(out, "  Triggers: %s\n", strings.Join(resp.DeclaredTriggers, ", "))
	}
	jobPrintTestSteps(resp, out)
	jobPrintTestHTTPCalls(resp, out)
	jobPrintTestFusedCalls(resp, out)
	jobPrintTestExtractedRefs(resp, out)
	if resp.Error != "" {
		return errors.New(resp.Error)
	}
	return nil
}

func jobTestCallMode(mocked, simulated bool) string {
	switch {
	case mocked:
		return "mocked"
	case simulated:
		return "simulated"
	}
	return "live"
}

func jobPrintTestSteps(resp jobTestRespDTO, out io.Writer) {
	if len(resp.Steps) == 0 {
		return
	}
	fmt.Fprintln(out, "  Steps it would record")
	rows := make([][]string, 0, len(resp.Steps))
	for _, st := range resp.Steps {
		ctxMap := make(map[string]any, len(st.Context))
		for k, v := range st.Context {
			ctxMap[k] = v
		}
		rows = append(rows, []string{fmt.Sprintf("    %d", st.Seq), st.StepName, refsText(ctxMap)})
	}
	writeTable(out, nil, rows)
}

func jobPrintTestHTTPCalls(resp jobTestRespDTO, out io.Writer) {
	if len(resp.HTTPCalls) == 0 {
		return
	}
	fmt.Fprintln(out, "  HTTP calls")
	rows := make([][]string, 0, len(resp.HTTPCalls))
	for _, call := range resp.HTTPCalls {
		rows = append(rows, []string{"    " + call.Method + " " + call.URL, fmt.Sprint(call.Status), jobTestCallMode(call.Mocked, call.Simulated), "in " + call.StepName})
	}
	writeTable(out, nil, rows)
}

func jobPrintTestFusedCalls(resp jobTestRespDTO, out io.Writer) {
	if len(resp.FusedCalls) == 0 {
		return
	}
	fmt.Fprintln(out, "  Fused calls")
	rows := make([][]string, 0, len(resp.FusedCalls))
	for _, call := range resp.FusedCalls {
		rows = append(rows, []string{"    " + call.Operation, fmt.Sprint(call.Status), jobTestCallMode(call.Mocked, call.Simulated), "in " + call.StepName})
	}
	writeTable(out, nil, rows)
}

func jobPrintTestExtractedRefs(resp jobTestRespDTO, out io.Writer) {
	if len(resp.ExtractedRefs) == 0 {
		return
	}
	refs := make(map[string]any, len(resp.ExtractedRefs))
	for k, v := range resp.ExtractedRefs {
		refs[k] = v
	}
	fmt.Fprintf(out, "  Refs it would add  %s\n", refsText(refs))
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
	var gitCommitPtr *string
	if sha := detectGitCommit(filepath.Dir(filePath)); sha != "" {
		gitCommitPtr = &sha
	}
	body, err := json.Marshal(jobSyncRequest{
		Source:      compiled.Source,
		Compiled:    compiled.Compiled,
		BaseVersion: jobSyncBaseVersion(lock, compiled.Name, force),
		Publish:     publish,
		Force:       force,
		Team:        strings.TrimSpace(team),
		Origin:      "cli",
		GitCommit:   gitCommitPtr,
	})
	if err != nil {
		return err
	}
	resp, err := c.jobSendSyncRequest(ctx, body)
	if err != nil {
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
	return c.jobWriteSyncOutput(resp, jsonOut, out)
}

func jobSyncBaseVersion(lock jobLockFile, name string, force bool) *int {
	if force {
		return nil
	}
	if entry, ok := lock.Jobs[name]; ok && entry.BaseVersion > 0 {
		v := entry.BaseVersion
		return &v
	}
	return nil
}

func (c client) jobSendSyncRequest(ctx context.Context, body []byte) (jobSyncRespDTO, error) {
	status, _, raw, err := c.requestRaw(ctx, "POST", "/v1/jobs/sync", "application/json", body)
	if err != nil {
		return jobSyncRespDTO{}, err
	}
	if status == 409 {
		var conflict jobConflictDTO
		if json.Unmarshal(raw, &conflict) == nil && conflict.Message != "" {
			return jobSyncRespDTO{}, errors.New(conflict.Message)
		}
		return jobSyncRespDTO{}, &httpError{Status: status, Body: redact(string(raw), c.key)}
	}
	if status < 200 || status >= 300 {
		return jobSyncRespDTO{}, &httpError{Status: status, Body: redact(string(raw), c.key)}
	}
	var resp jobSyncRespDTO
	if err := json.Unmarshal(raw, &resp); err != nil {
		return jobSyncRespDTO{}, err
	}
	return resp, nil
}

func jobDashboardURL(base, name string) string {
	origin := displayEngineURL(base)
	if origin == "" || strings.TrimSpace(name) == "" {
		return ""
	}
	return fmt.Sprintf("%s/u/jobs?tab=jobs&q=%s", origin, url.QueryEscape(strings.TrimSpace(name)))
}

func (c client) jobWriteSyncOutput(resp jobSyncRespDTO, jsonOut bool, out io.Writer) error {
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
	}
	if viewURL := jobDashboardURL(c.base, resp.Job.Name); viewURL != "" {
		fmt.Fprintf(out, "  Dashboard  %s\n", viewURL)
	}
	if !resp.Unchanged && resp.Version.Status != "live" && !inFolderSync {
		nextStep(out, "make it live", fmt.Sprintf("threadify job publish %s --version %d", shellArg(resp.Job.Name), resp.Version.Version))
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
		rows = append(rows, jobRunRow(r))
	}
	writeTable(out, []string{"RUN", "JOB", "VER", "STATUS", "THREAD", "STEPS", "WHEN"}, rows)
	jobPrintRunErrors(runs, out)
	return nil
}

func jobRunRow(r jobRunDTO) []string {
	thread := shortID(r.TriggerThreadID)
	if r.TargetThreadID != nil && *r.TargetThreadID != "" && *r.TargetThreadID != r.TriggerThreadID {
		thread += " → " + shortID(*r.TargetThreadID)
	}
	status := r.Status
	if r.AttemptCount > 1 && r.Status != "completed" {
		status += fmt.Sprintf(" (try %d)", r.AttemptCount)
	}
	return []string{shortID(r.ID), r.JobName, fmt.Sprintf("v%d", r.JobVersion), status, thread, fmt.Sprint(len(r.Steps)), whenText(r.CreatedAt)}
}

func jobPrintRunErrors(runs []jobRunDTO, out io.Writer) {
	for _, r := range runs {
		if r.Error != "" && r.Status != "completed" {
			fmt.Fprintf(out, "\n%s\n", wrapProse(fmt.Sprintf("%s last error: %s", shortID(r.ID), strings.TrimPrefix(r.Error, fmt.Sprintf("job %q failed: ", r.JobName))), helpWidth()))
		}
	}
}

func (c client) jobGraphCmd(ctx context.Context, rulebook string, includeDrafts, jsonOut bool, out io.Writer) error {
	graph, err := c.fetchJobFlowGraph(ctx, rulebook, includeDrafts)
	if err != nil {
		return err
	}
	if jsonOut {
		return encodeJSON(out, graph)
	}
	return printJobFlowGraph(out, graph)
}

func printJobFlowGraph(out io.Writer, g jobFlowGraphDTO) error {
	nodeByID, edgesFrom := jobIndexFlowGraph(g)
	jobPrintFlowGraphHeader(out, g)

	// Render Inputs / Steps / Events -> Rules -> Jobs -> HTTP / Job Steps -> Downstream Rules
	roots := jobCollectFlowRoots(g.Nodes)
	printedJob := map[string]bool{}
	for _, root := range roots {
		outEdges := edgesFrom[root.ID]
		if len(outEdges) == 0 {
			continue
		}
		if root.Kind == "input" {
			jobPrintInputFlowRoot(out, root, outEdges, nodeByID)
			continue
		}
		jobPrintStepOrEventFlowRoot(out, root, outEdges, edgesFrom, nodeByID, printedJob)
	}
	for _, n := range g.Nodes {
		if n.Kind == "job" && !printedJob[n.ID] {
			printJobSubtree(out, "", "unlinked", n, edgesFrom, nodeByID)
		}
	}
	jobPrintFlowDiagnostics(out, g.Warnings)
	return nil
}

func jobIndexFlowGraph(g jobFlowGraphDTO) (map[string]flowGraphNodeDTO, map[string][]flowGraphEdgeDTO) {
	nodeByID := make(map[string]flowGraphNodeDTO, len(g.Nodes))
	for _, n := range g.Nodes {
		nodeByID[n.ID] = n
	}
	edgesFrom := make(map[string][]flowGraphEdgeDTO)
	for _, e := range g.Edges {
		edgesFrom[e.From] = append(edgesFrom[e.From], e)
	}
	return nodeByID, edgesFrom
}

func jobPrintFlowGraphHeader(out io.Writer, g jobFlowGraphDTO) {
	title := "Flow graph"
	if g.Rulebook != "" {
		title += " (" + g.Rulebook + ")"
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
}

func jobCollectFlowRoots(nodes []flowGraphNodeDTO) []flowGraphNodeDTO {
	var roots []flowGraphNodeDTO
	for _, n := range nodes {
		if n.Kind == "input" || n.Kind == "step" || n.Kind == "event" {
			roots = append(roots, n)
		}
	}
	sort.Slice(roots, func(i, j int) bool { return roots[i].ID < roots[j].ID })
	return roots
}

func jobPrintInputFlowRoot(out io.Writer, root flowGraphNodeDTO, outEdges []flowGraphEdgeDTO, nodeByID map[string]flowGraphNodeDTO) {
	fmt.Fprintf(out, "\n[input] %s", root.Label)
	if root.Rulebook != "" {
		fmt.Fprintf(out, " (%s)", root.Rulebook)
	}
	fmt.Fprintln(out)
	for _, e := range outEdges {
		if target, ok := nodeByID[e.To]; ok {
			fmt.Fprintf(out, "  └─ %s -> [%s] %s\n", e.Kind, target.Kind, target.Label)
		}
	}
}

func jobPrintStepOrEventFlowRoot(out io.Writer, root flowGraphNodeDTO, outEdges []flowGraphEdgeDTO, edgesFrom map[string][]flowGraphEdgeDTO, nodeByID map[string]flowGraphNodeDTO, printedJob map[string]bool) {
	prefix := "[" + root.Kind + "]"
	if root.Rulebook != "" {
		fmt.Fprintf(out, "\n%s %s (%s)\n", prefix, root.Label, root.Rulebook)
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
			jobPrintRuleFlowJobs(out, target, edgesFrom, nodeByID, printedJob)
		case "job":
			printedJob[target.ID] = true
			printJobSubtree(out, "  ", e.Label, target, edgesFrom, nodeByID)
		}
	}
}

func jobPrintRuleFlowJobs(out io.Writer, rule flowGraphNodeDTO, edgesFrom map[string][]flowGraphEdgeDTO, nodeByID map[string]flowGraphNodeDTO, printedJob map[string]bool) {
	for _, re := range edgesFrom[rule.ID] {
		if wf, ok := nodeByID[re.To]; ok && wf.Kind == "job" {
			printedJob[wf.ID] = true
			printJobSubtree(out, "  │   ", re.Label, wf, edgesFrom, nodeByID)
		}
	}
}

func jobPrintFlowDiagnostics(out io.Writer, warnings []flowGraphWarningDTO) {
	if len(warnings) == 0 {
		return
	}
	fmt.Fprintln(out, "\nDiagnostics:")
	for _, w := range warnings {
		fmt.Fprintf(out, "  [%s] %s: %s\n", w.Severity, w.Code, w.Message)
	}
}

func printJobSubtree(out io.Writer, indent, edgeLabel string, wf flowGraphNodeDTO, edgesFrom map[string][]flowGraphEdgeDTO, nodeByID map[string]flowGraphNodeDTO) {
	statusTag := ""
	if wf.Status != "" {
		statusTag = fmt.Sprintf(" v%d (%s)", wf.Version, wf.Status)
	}
	fmt.Fprintf(out, "%s└─ (%s) -> [job] %s%s\n", indent, fallbackStr(edgeLabel, "triggerStep"), wf.Label, statusTag)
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
