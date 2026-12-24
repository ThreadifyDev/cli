package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const profileHelp = `Threadify code entity profile commands

  threadify profile init <slug> [--dir threadify/profiles] [--json]
  threadify profile setup [--dir .] [--json]
  threadify profile pull [slug] [--version N] [--dir threadify/profiles] [--force] [--json]
  threadify profile diff [file | slug@v1 slug@v2] [--against N] [--json]
  threadify profile test <file> [--ref VALUE] [--range 7d|30d|90d] [--limit 5] [--show-sql] [--json]
  threadify profile sync [file | folder] [--team <slug>] [--publish] [--y] [--force] [--json]
  threadify profile publish <slug> --version N [--json]
  threadify profile delete <slug> [--version N] [--yes] [--json]

profile sync creates a draft version by default; pass --publish or run
'threadify profile publish <slug> --version N' to promote a version to live.
profile sync with a folder (default threadify/profiles) finds every .profile.ts,
shows which profiles changed and the versions that would be created, then asks
once. --y (or --yes) skips the question.
profile init creates a local starter without requiring login and never overwrites a file.
Profile commands automatically install missing editor types when connected.
Use profile setup to refresh them explicitly.
`

type profileCommandFlags struct {
	cf        clientFlags
	jsonOut   bool
	dir       string
	version   int
	against   int
	publish   bool
	yes       bool
	force     bool
	team      string
	refValue  string
	rangeFlag string
	limit     int
	showSQL   bool
	pos       []string
}

func profileValidAction(action string) bool {
	switch action {
	case "init", "setup", "pull", "diff", "test", "sync", "publish", "delete":
		return true
	default:
		return false
	}
}

func profileFlagVisited(f *flag.FlagSet, name string) bool {
	visited := false
	f.Visit(func(fl *flag.Flag) {
		if fl.Name == name {
			visited = true
		}
	})
	return visited
}

func profileParseFlags(action string, args []string, stderr io.Writer) (profileCommandFlags, bool, error) {
	f := flag.NewFlagSet("threadify profile "+action, flag.ContinueOnError)
	f.SetOutput(stderr)
	cf := clientFlags{timeout: 60 * time.Second}
	addClientFlags(f, &cf)
	jsonOut := f.Bool("json", false, "output JSON")
	dir := f.String("dir", "", "target directory")
	version := f.Int("version", 0, "profile version")
	against := f.Int("against", 0, "compare against specific version")
	publish := f.Bool("publish", false, "publish synced profile straight to live")
	yes := f.Bool("yes", false, "confirm prompts without asking")
	yesShort := f.Bool("y", false, "same as --yes")
	force := f.Bool("force", false, "override local or remote conflicts")
	team := f.String("team", "", "team slug for new profiles (admins; defaults to caller's team)")
	refValue := f.String("ref", "", "entity ref value to backtest")
	rangeFlag := f.String("range", "30d", "time window for backtest (7d|30d|90d)")
	limit := f.Int("limit", 5, "maximum entities to evaluate in backtest")
	showSQL := f.Bool("show-sql", false, "include compiled SQL in backtest output")
	f.Usage = func() { fmt.Fprint(stderr, profileHelp) }

	reordered, err := reorderRuleFlags(f, args)
	if err != nil {
		return profileCommandFlags{}, false, err
	}
	if err := f.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return profileCommandFlags{}, true, nil
		}
		return profileCommandFlags{}, false, err
	}
	if cf.timeout <= 0 {
		return profileCommandFlags{}, false, fmt.Errorf("timeout must be positive")
	}
	if profileFlagVisited(f, "team") && action != "sync" {
		return profileCommandFlags{}, false, fmt.Errorf("--team is only supported by `threadify profile sync`")
	}
	return profileCommandFlags{
		cf:        cf,
		jsonOut:   *jsonOut,
		dir:       *dir,
		version:   *version,
		against:   *against,
		publish:   *publish,
		yes:       *yes || *yesShort,
		force:     *force,
		team:      *team,
		refValue:  *refValue,
		rangeFlag: *rangeFlag,
		limit:     *limit,
		showSQL:   *showSQL,
		pos:       f.Args(),
	}, false, nil
}

func profileRunInit(ctx context.Context, opts profileCommandFlags, out, stderr io.Writer) error {
	if len(opts.pos) != 1 {
		return fmt.Errorf("profile init requires a slug, for example: threadify profile init customers")
	}
	targetDir := defaultDir(opts.dir, defaultProfilesDir)
	if err := profileInit(opts.pos[0], targetDir, opts.jsonOut, out); err != nil {
		return err
	}
	// Scaffolding remains usable before login or with an unavailable Engine;
	// autoProfileSetup installs missing editor types automatically when connected.
	var connected *client
	if c, err := resolveClient(opts.cf); err == nil {
		connected = &c
	}
	autoProfileSetup(ctx, connected, targetDir, stderr)
	return nil
}

func (c client) profileDispatchAction(ctx context.Context, action string, opts profileCommandFlags, in io.Reader, out, stderr io.Writer) error {
	switch action {
	case "setup":
		return c.profileSetup(ctx, defaultDir(opts.dir, "."), opts.jsonOut, out)
	case "pull":
		return c.profileRunPull(ctx, opts, out, stderr)
	case "diff":
		return c.profileRunDiff(ctx, opts, out, stderr)
	case "test":
		return c.profileRunTestAction(ctx, opts, out, stderr)
	case "sync":
		return c.profileRunSyncAction(ctx, opts, in, out, stderr)
	case "publish":
		return c.profileRunPublishAction(ctx, opts, out)
	case "delete":
		return c.profileRunDeleteAction(ctx, opts, in, out)
	default:
		return fmt.Errorf("unknown profile subcommand %q; run `threadify profile help`", action)
	}
}

func (c client) profileRunPull(ctx context.Context, opts profileCommandFlags, out, stderr io.Writer) error {
	targetDir := defaultDir(opts.dir, defaultProfilesDir)
	slug := ""
	if len(opts.pos) > 0 {
		slug = opts.pos[0]
	}
	if len(opts.pos) > 1 {
		return fmt.Errorf("profile pull accepts at most one profile slug")
	}
	autoProfileSetup(ctx, &c, targetDir, stderr)
	return c.profilePull(ctx, slug, opts.version, targetDir, opts.force, opts.jsonOut, out)
}

func (c client) profileRunDiff(ctx context.Context, opts profileCommandFlags, out, stderr io.Writer) error {
	if len(opts.pos) == 1 {
		autoProfileSetup(ctx, &c, filepath.Dir(opts.pos[0]), stderr)
	} else if len(opts.pos) == 2 {
		autoProfileSetup(ctx, &c, ".", stderr)
	}
	return c.profileDiff(ctx, opts.pos, opts.against, opts.jsonOut, out)
}

func (c client) profileRunTestAction(ctx context.Context, opts profileCommandFlags, out, stderr io.Writer) error {
	if len(opts.pos) != 1 {
		return fmt.Errorf("profile test requires a .profile.ts file path")
	}
	rng, err := normalizeProfileRange(opts.rangeFlag)
	if err != nil {
		return err
	}
	autoProfileSetup(ctx, &c, filepath.Dir(opts.pos[0]), stderr)
	return c.runProfileTest(ctx, opts.pos[0], profileTestOpts{
		RefValue: opts.refValue,
		Range:    rng,
		Limit:    opts.limit,
		ShowSQL:  opts.showSQL,
		JSONOut:  opts.jsonOut,
	}, out)
}

func (c client) profileRunSyncAction(ctx context.Context, opts profileCommandFlags, in io.Reader, out, stderr io.Writer) error {
	if len(opts.pos) > 1 {
		return fmt.Errorf("profile sync takes one .profile.ts file or a folder of profiles")
	}
	target := defaultProfilesDir
	if len(opts.pos) == 1 {
		target = opts.pos[0]
	}
	if isDir(target) {
		autoProfileSetup(ctx, &c, target, stderr)
		if err := c.profileSyncFolder(ctx, target, opts.publish, opts.yes, opts.force, opts.jsonOut, opts.team, in, out); err != nil {
			return err
		}
		refreshRulebookProfileTypes(ctx, &c, target)
		return nil
	}
	autoProfileSetup(ctx, &c, filepath.Dir(target), stderr)
	if err := c.profileSync(ctx, target, opts.publish, opts.force, opts.jsonOut, opts.team, out); err != nil {
		return err
	}
	refreshRulebookProfileTypes(ctx, &c, filepath.Dir(target))
	return nil
}

func (c client) profileRunPublishAction(ctx context.Context, opts profileCommandFlags, out io.Writer) error {
	if len(opts.pos) != 1 {
		return fmt.Errorf("profile publish requires a profile slug, for example: threadify profile publish customers --version 2")
	}
	if opts.version <= 0 {
		return fmt.Errorf("profile publish requires --version N (positive integer)")
	}
	if err := c.profilePublish(ctx, opts.pos[0], opts.version, opts.jsonOut, out); err != nil {
		return err
	}
	refreshRulebookProfileTypes(ctx, &c, ".")
	return nil
}

func (c client) profileRunDeleteAction(ctx context.Context, opts profileCommandFlags, in io.Reader, out io.Writer) error {
	if len(opts.pos) != 1 || opts.version < 0 {
		return fmt.Errorf("usage: threadify profile delete <slug> [--version N] [--yes] [--json]")
	}
	return c.deleteVersionedResource(ctx, "profile", "/v1/profiles", opts.pos[0], opts.version, opts.yes, opts.jsonOut, in, out)
}

// runProfileCommand executes `threadify profile <action> ...`.
func runProfileCommand(ctx context.Context, action string, args []string, in io.Reader, out, stderr io.Writer) error {
	if isHelpAction(action) {
		return writeWrappedHelp(out, profileHelp)
	}
	if !profileValidAction(action) {
		return fmt.Errorf("unknown profile subcommand %q; run `threadify profile help`", action)
	}
	opts, shownHelp, err := profileParseFlags(action, args, stderr)
	if err != nil {
		return err
	}
	if shownHelp {
		return nil
	}
	if action == "init" {
		return profileRunInit(ctx, opts, out, stderr)
	}
	c, err := resolveClient(opts.cf)
	if err != nil {
		return err
	}
	return c.profileDispatchAction(ctx, action, opts, in, out, stderr)
}

type profilePulledItem struct {
	Slug    string `json:"slug"`
	Version int    `json:"version"`
	Status  string `json:"status"`
	File    string `json:"file"`
}

func (c client) profileResolveSlugs(ctx context.Context, slug string) ([]string, error) {
	if slug != "" {
		return []string{slug}, nil
	}
	return c.profileSlugs(ctx)
}

func profileCheckLocalPullConflict(target, source string, force bool, lock profileLockFile, slug string) error {
	if force {
		return nil
	}
	existingBytes, err := os.ReadFile(target)
	if err != nil {
		return nil
	}
	prev, ok := lock.Profiles[slug]
	if ok && hashText(string(existingBytes)) != prev.ContentHash && string(existingBytes) != source {
		return fmt.Errorf("%s has local uncommitted edits; commit/stash or pass --force to overwrite", target)
	}
	return nil
}

func (c client) profilePullOne(ctx context.Context, s string, version int, dir string, force bool, lock *profileLockFile) (profilePulledItem, error) {
	detail, err := c.profileDefinition(ctx, s, version, "")
	if err != nil {
		return profilePulledItem{}, err
	}
	resolvedSlug := detail.Profile.Slug
	if resolvedSlug == "" {
		resolvedSlug = s
	}
	target, err := safePullTarget(dir, resolvedSlug, ".profile.ts")
	if err != nil {
		return profilePulledItem{}, err
	}
	source := detail.Version.Source
	if detail.Version.Version <= 0 || strings.TrimSpace(source) == "" {
		return profilePulledItem{}, fmt.Errorf("profile %q has no synced code version yet; create one with `threadify profile init %s` and sync it", resolvedSlug, resolvedSlug)
	}
	if !strings.HasSuffix(source, "\n") {
		source += "\n"
	}
	if err := profileCheckLocalPullConflict(target, source, force, *lock, resolvedSlug); err != nil {
		return profilePulledItem{}, err
	}
	if err := os.WriteFile(target, []byte(source), 0644); err != nil {
		return profilePulledItem{}, err
	}
	lock.Profiles[resolvedSlug] = profileLockEntry{
		Slug:        resolvedSlug,
		File:        target,
		BaseVersion: detail.Version.Version,
		ContentHash: hashText(source),
		SyncedAt:    time.Now().UTC(),
	}
	return profilePulledItem{
		Slug:    resolvedSlug,
		Version: detail.Version.Version,
		Status:  detail.Version.Status,
		File:    target,
	}, nil
}

func profilePrintPulled(out io.Writer, pulled []profilePulledItem, jsonOut bool) error {
	if jsonOut {
		return encodeJSON(out, map[string]any{"pulled": pulled})
	}
	if len(pulled) == 0 {
		fmt.Fprintln(out, "No entity profiles found.")
		return nil
	}
	for _, p := range pulled {
		fmt.Fprintf(out, "Pulled %s v%d (%s) to %s\n", p.Slug, p.Version, p.Status, relPath(p.File))
	}
	return nil
}

func (c client) profilePull(ctx context.Context, slug string, version int, dir string, force, jsonOut bool, out io.Writer) error {
	lock, err := readProfileLock(profileLockPath)
	if err != nil {
		return err
	}
	slugs, err := c.profileResolveSlugs(ctx, slug)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	var pulled []profilePulledItem
	for _, s := range slugs {
		item, err := c.profilePullOne(ctx, s, version, dir, force, &lock)
		if err != nil {
			if len(pulled) > 0 {
				_ = writeProfileLock(profileLockPath, lock)
			}
			return err
		}
		pulled = append(pulled, item)
	}
	if err := writeProfileLock(profileLockPath, lock); err != nil {
		return err
	}
	return profilePrintPulled(out, pulled, jsonOut)
}

func (c client) profileLoadVersionDiffPair(ctx context.Context, refA, refB string) (diffPair, error) {
	slugA, verA, err := parseVersionRef(refA)
	if err != nil {
		return diffPair{}, err
	}
	slugB, verB, err := parseVersionRef(refB)
	if err != nil {
		return diffPair{}, err
	}
	detA, err := c.profileDefinition(ctx, slugA, verA, "")
	if err != nil {
		return diffPair{}, err
	}
	detB, err := c.profileDefinition(ctx, slugB, verB, "")
	if err != nil {
		return diffPair{}, err
	}
	return diffPair{
		aLabel:  fmt.Sprintf("%s@v%d (%s)", detA.Profile.Slug, detA.Version.Version, detA.Version.Status),
		bLabel:  fmt.Sprintf("%s@v%d (%s)", detB.Profile.Slug, detB.Version.Version, detB.Version.Status),
		aSource: detA.Version.Source,
		bSource: detB.Version.Source,
	}, nil
}

func (c client) profileLoadLocalDiffPair(ctx context.Context, filePath string, against int) (diffPair, error) {
	local, err := compileProfileFile(filePath)
	if err != nil {
		return diffPair{}, err
	}
	if local.Slug == "" {
		return diffPair{}, fmt.Errorf("could not determine profile slug from %s", filePath)
	}
	remote, err := diffBase(ctx, local.Slug, against, c.profileDefinition)
	if err != nil {
		return diffPair{}, err
	}
	pair := diffPair{
		aLabel:  fmt.Sprintf("%s (not on Engine)", local.Slug),
		bLabel:  filePath + " (local)",
		bSource: local.Source,
	}
	if remote != nil {
		pair.aLabel = fmt.Sprintf("%s@v%d (%s)", remote.Profile.Slug, remote.Version.Version, remote.Version.Status)
		pair.aSource = remote.Version.Source
	}
	return pair, nil
}

func profilePrintDiffSummary(out io.Writer, summary profileDiffSummary) {
	rows := []struct {
		prefix string
		items  []string
	}{
		{"Refs added:       ", summary.RefsAdded},
		{"Refs removed:     ", summary.RefsRemoved},
		{"Metrics added:    ", summary.MetricsAdded},
		{"Metrics removed:  ", summary.MetricsRemoved},
		{"Metrics changed:  ", summary.MetricsChanged},
	}
	for _, row := range rows {
		if len(row.items) > 0 {
			fmt.Fprintf(out, "%s%s\n", row.prefix, strings.Join(row.items, ", "))
		}
	}
	if summary.OverviewChange != "" {
		fmt.Fprintf(out, "Overview:         %s\n", summary.OverviewChange)
	}
}

func (c client) profileDiff(ctx context.Context, pos []string, against int, jsonOut bool, out io.Writer) error {
	if len(pos) == 0 || len(pos) > 2 {
		return fmt.Errorf("usage: threadify profile diff <file> [--against N]  OR  threadify profile diff <slug@v1> <slug@v2>")
	}

	var pair diffPair
	var err error
	if len(pos) == 2 {
		pair, err = c.profileLoadVersionDiffPair(ctx, pos[0], pos[1])
	} else {
		pair, err = c.profileLoadLocalDiffPair(ctx, pos[0], against)
	}
	if err != nil {
		return err
	}

	summary := summarizeProfileDiff(pair.aSource, pair.bSource)
	diffText := unifiedDiff(pair.aLabel, pair.bLabel, pair.aSource, pair.bSource)
	if jsonOut {
		return encodeJSON(out, map[string]any{
			"from":    pair.aLabel,
			"to":      pair.bLabel,
			"changed": diffText != "",
			"summary": summary,
			"diff":    diffText,
		})
	}
	if diffText == "" {
		fmt.Fprintf(out, "No changes between %s and %s.\n", pair.aLabel, pair.bLabel)
		return nil
	}
	profilePrintDiffSummary(out, summary)
	fmt.Fprint(out, diffText)
	return nil
}

type profileTestOpts struct {
	RefValue string
	Range    string
	Limit    int
	ShowSQL  bool
	JSONOut  bool
}

func normalizeProfileRange(raw string) (string, error) {
	rng := strings.TrimSpace(raw)
	if rng == "" {
		return "30d", nil
	}
	switch rng {
	case "7d", "30d", "90d":
		return rng, nil
	default:
		return "", fmt.Errorf("invalid --range %q (use 7d, 30d, or 90d)", rng)
	}
}

func (c client) runProfileTest(ctx context.Context, filePath string, opts profileTestOpts, out io.Writer) error {
	rng, err := normalizeProfileRange(opts.Range)
	if err != nil {
		return err
	}
	compiled, err := compileProfileFile(filePath)
	if err != nil {
		return err
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = 5
	}
	if limit > 100 {
		limit = 100
	}

	input := map[string]any{
		"compiled":   compiled.Compiled,
		"source":     compiled.Source,
		"range":      rng,
		"limit":      limit,
		"includeSql": opts.ShowSQL,
	}
	if ref := strings.TrimSpace(opts.RefValue); ref != "" {
		input["refValue"] = ref
	}

	resp, err := c.profileTest(ctx, input)
	if err != nil {
		return err
	}
	if opts.JSONOut {
		return encodeJSON(out, resp)
	}
	printProfileBacktest(out, resp, opts.ShowSQL)
	return nil
}

func profilePrintBacktestHeader(out io.Writer, resp profileBacktestDTO) {
	title := resp.Slug
	if resp.Name != "" && resp.Name != resp.Slug {
		title = fmt.Sprintf("%s (%s)", resp.Slug, resp.Name)
	}
	rng := resp.Range
	if rng == "" {
		rng = "30d"
	}
	fmt.Fprintf(out, "%s: %s matched in the last %s (%d existing, %d would be created)\n",
		title, countOf(resp.EntitiesMatched, "entity"), rng, resp.ExistingProfiles, resp.WouldCreateProfiles)
	details := [][]string{}
	if len(resp.Refs) > 0 {
		details = append(details, []string{"  Refs", strings.Join(resp.Refs, ", ")})
	}
	if resp.LiveVersion != nil {
		details = append(details, []string{"  Compared with", fmt.Sprintf("live v%d", *resp.LiveVersion)})
	} else {
		details = append(details, []string{"  Compared with", "nothing yet (no live version)"})
	}
	overview := "valid"
	if !resp.OverviewValid {
		overview = "invalid"
	}
	details = append(details, []string{"  Overview", overview})
	writeTable(out, nil, details)
}

func profilePrintBacktestWarnings(out io.Writer, warnings []string) {
	if len(warnings) == 0 {
		return
	}
	fmt.Fprintln(out, "Warnings:")
	for _, w := range warnings {
		fmt.Fprintf(out, "  - %s\n", w)
	}
}

func profileExplainStatus(m profileBacktestMetricDTO) string {
	if m.ExplainOk {
		return "EXPLAIN ok"
	}
	if m.ExplainError != "" {
		return "EXPLAIN failed: " + m.ExplainError
	}
	return "EXPLAIN failed"
}

func profilePrintBacktestMetrics(out io.Writer, metrics []profileBacktestMetricDTO, showSQL bool) {
	if len(metrics) == 0 {
		return
	}
	fmt.Fprintln(out, "Metrics:")
	for _, m := range metrics {
		unit := ""
		if m.Unit != "" {
			unit = " [" + m.Unit + "]"
		}
		label := m.Label
		if label == "" {
			label = m.Key
		}
		fmt.Fprintf(out, "  - %s (%s%s): %s\n", m.Key, label, unit, profileExplainStatus(m))
		if showSQL && strings.TrimSpace(m.SQL) != "" {
			for _, line := range strings.Split(strings.TrimSpace(m.SQL), "\n") {
				fmt.Fprintf(out, "      %s\n", line)
			}
		}
	}
}

func profilePrintBacktestEntityMetric(out io.Writer, m profileBacktestEntityMetricDTO) {
	if m.Error != "" {
		fmt.Fprintf(out, "    %s: error: %s\n", m.Key, m.Error)
		return
	}
	val := formatBacktestValue(m.Value)
	liveVal := formatBacktestValue(m.LiveValue)
	switch {
	case m.Changed && liveVal != "":
		fmt.Fprintf(out, "    %s: %s (live: %s, changed)\n", m.Key, val, liveVal)
	case m.Changed:
		fmt.Fprintf(out, "    %s: %s (changed)\n", m.Key, val)
	case liveVal != "":
		fmt.Fprintf(out, "    %s: %s (unchanged)\n", m.Key, val)
	default:
		fmt.Fprintf(out, "    %s: %s\n", m.Key, val)
	}
}

func profilePrintBacktestEntities(out io.Writer, entities []profileBacktestEntityDTO) {
	if len(entities) == 0 {
		return
	}
	fmt.Fprintln(out, "Entities:")
	for _, e := range entities {
		state := "would create"
		if e.ExistsInLive {
			state = "existing"
		}
		header := fmt.Sprintf("  %s (%s)", e.RefValue, state)
		if e.Name != "" {
			header = fmt.Sprintf("  %s — %s (%s)", e.RefValue, e.Name, state)
		}
		fmt.Fprintln(out, header)
		for _, m := range e.Metrics {
			profilePrintBacktestEntityMetric(out, m)
		}
	}
}

func printProfileBacktest(out io.Writer, resp profileBacktestDTO, showSQL bool) {
	profilePrintBacktestHeader(out, resp)
	profilePrintBacktestWarnings(out, resp.Warnings)
	profilePrintBacktestMetrics(out, resp.Metrics, showSQL)
	profilePrintBacktestEntities(out, resp.Entities)
}

func formatBacktestValue(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var s string
	if json.Unmarshal(trimmed, &s) == nil {
		return s
	}
	var compact bytes.Buffer
	if json.Compact(&compact, trimmed) == nil {
		return compact.String()
	}
	return string(trimmed)
}

func profileBuildSyncRequest(compiled compiledProfile, filePath string, lock profileLockFile, publish, force bool, team string) profileSyncRequest {
	var baseVersion *int
	if entry, ok := lock.Profiles[compiled.Slug]; ok && entry.BaseVersion > 0 {
		v := entry.BaseVersion
		baseVersion = &v
	}
	var gitCommit *string
	if commit := detectGitCommit(filepath.Dir(filePath)); commit != "" {
		gitCommit = &commit
	}
	return profileSyncRequest{
		Source:      compiled.Source,
		Compiled:    compiled.Compiled,
		BaseVersion: baseVersion,
		Publish:     publish,
		Force:       force,
		Team:        strings.TrimSpace(team),
		Origin:      "cli",
		GitCommit:   gitCommit,
	}
}

func profileSyncConflictError(out io.Writer, slug, filePath, localSource string, conflict *profileConflictDTO) error {
	diffText := unifiedDiff(
		fmt.Sprintf("%s@v%d (remote)", slug, conflict.RemoteLatestVersion),
		filePath+" (local)",
		conflict.RemoteSource,
		localSource,
	)
	if diffText != "" {
		fmt.Fprint(out, diffText)
	}
	if conflict.Message != "" {
		return errors.New(conflict.Message)
	}
	return fmt.Errorf("profile %q has a remote conflict at v%d", slug, conflict.RemoteLatestVersion)
}

func profileDashboardURL(base, slug string, version int) string {
	origin := displayEngineURL(base)
	if origin == "" || strings.TrimSpace(slug) == "" {
		return ""
	}
	u := fmt.Sprintf("%s/u/profiles/%s", origin, url.PathEscape(strings.TrimSpace(slug)))
	if version > 0 {
		u += fmt.Sprintf("?version=%d", version)
	}
	return u
}

func (c client) profilePrintSyncResult(out io.Writer, slug string, resp profileSyncRespDTO, jsonOut bool) error {
	if jsonOut {
		summary := resp
		summary.Version.Source = ""
		summary.Version.Compiled = ""
		return encodeJSON(out, summary)
	}
	switch {
	case resp.Unchanged:
		fmt.Fprintf(out, "%s is up to date (v%d, %s)\n", slug, resp.Version.Version, resp.Version.Status)
	case resp.Version.Status == "live":
		fmt.Fprintf(out, "Published %s v%d (live)\n", slug, resp.Version.Version)
	default:
		fmt.Fprintf(out, "Uploaded %s v%d as a %s\n", slug, resp.Version.Version, resp.Version.Status)
	}
	if viewURL := profileDashboardURL(c.base, slug, resp.Version.Version); viewURL != "" {
		fmt.Fprintf(out, "  Dashboard  %s\n", viewURL)
	}
	if !resp.Unchanged && resp.Version.Status != "live" && !inFolderSync {
		nextStep(out, "make it live", fmt.Sprintf("threadify profile publish %s --version %d", shellArg(slug), resp.Version.Version))
	}
	return nil
}

func (c client) profileSync(ctx context.Context, filePath string, publish, force, jsonOut bool, team string, out io.Writer) error {
	compiled, err := compileProfileFile(filePath)
	if err != nil {
		return err
	}
	if compiled.Slug == "" {
		return fmt.Errorf("could not determine profile slug from %s", filePath)
	}
	lock, err := readProfileLock(profileLockPath)
	if err != nil {
		return err
	}
	req := profileBuildSyncRequest(compiled, filePath, lock, publish, force, team)
	resp, conflict, err := c.syncProfile(ctx, req)
	if err != nil {
		return err
	}
	if conflict != nil {
		return profileSyncConflictError(out, compiled.Slug, filePath, compiled.Source, conflict)
	}
	slug := resp.Profile.Slug
	if slug == "" {
		slug = compiled.Slug
	}
	lock.Profiles[slug] = profileLockEntry{
		Slug:        slug,
		File:        filePath,
		BaseVersion: resp.Version.Version,
		ContentHash: hashText(compiled.Source),
		SyncedAt:    time.Now().UTC(),
	}
	if err := writeProfileLock(profileLockPath, lock); err != nil {
		return err
	}
	return c.profilePrintSyncResult(out, slug, resp, jsonOut)
}

func (c client) profilePublish(ctx context.Context, slug string, version int, jsonOut bool, out io.Writer) error {
	resp, err := c.transitionProfileVersionStatus(ctx, slug, version, "live")
	if err != nil {
		return err
	}
	if jsonOut {
		summary := resp
		summary.Version.Source = ""
		summary.Version.Compiled = ""
		return encodeJSON(out, summary)
	}
	resolvedSlug := resp.Profile.Slug
	if resolvedSlug == "" {
		resolvedSlug = slug
	}
	ver := resp.Version.Version
	if ver == 0 {
		ver = version
	}
	status := resp.Version.Status
	if status == "" {
		status = "live"
	}
	fmt.Fprintf(out, "Published %s v%d (%s)\n", resolvedSlug, ver, status)
	return nil
}
