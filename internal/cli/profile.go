package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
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

profile sync creates a draft version by default; pass --publish or run
'threadify profile publish <slug> --version N' to promote a version to live.
profile sync with a folder (default threadify/profiles) finds every .profile.ts,
shows which profiles changed and the versions that would be created, then asks
once. --y (or --yes) skips the question.
profile init creates a local starter without requiring login and never overwrites a file.
Profile commands automatically install missing editor types when connected.
Use profile setup to refresh them explicitly.
`

// runProfileCommand executes `threadify profile <action> ...`.
func runProfileCommand(ctx context.Context, action string, args []string, in io.Reader, out, stderr io.Writer) error {
	if action == "" || action == "help" || action == "--help" || action == "-h" || action == "-help" {
		err := writeWrappedHelp(out, profileHelp)
		return err
	}
	switch action {
	case "init", "setup", "pull", "diff", "test", "sync", "publish":
	default:
		return fmt.Errorf("unknown profile subcommand %q; run `threadify profile help`", action)
	}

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
	if teamSet && action != "sync" {
		return fmt.Errorf("--team is only supported by `threadify profile sync`")
	}
	pos := f.Args()

	if action == "init" {
		if len(pos) != 1 {
			return fmt.Errorf("profile init requires a slug, for example: threadify profile init customers")
		}
		targetDir := *dir
		if targetDir == "" {
			targetDir = defaultProfilesDir
		}
		if err := profileInit(pos[0], targetDir, *jsonOut, out); err != nil {
			return err
		}
		// Scaffolding remains usable before login or with an unavailable Engine;
		// autoProfileSetup installs missing editor types automatically when connected.
		var connected *client
		if c, err := resolveClient(cf); err == nil {
			connected = &c
		}
		autoProfileSetup(ctx, connected, targetDir, stderr)
		return nil
	}

	c, err := resolveClient(cf)
	if err != nil {
		return err
	}

	switch action {
	case "setup":
		targetDir := *dir
		if targetDir == "" {
			targetDir = "."
		}
		return c.profileSetup(ctx, targetDir, *jsonOut, out)
	case "pull":
		targetDir := *dir
		if targetDir == "" {
			targetDir = defaultProfilesDir
		}
		slug := ""
		if len(pos) > 0 {
			slug = pos[0]
		}
		if len(pos) > 1 {
			return fmt.Errorf("profile pull accepts at most one profile slug")
		}
		autoProfileSetup(ctx, &c, targetDir, stderr)
		return c.profilePull(ctx, slug, *version, targetDir, *force, *jsonOut, out)
	case "diff":
		if len(pos) == 1 {
			autoProfileSetup(ctx, &c, filepath.Dir(pos[0]), stderr)
		} else if len(pos) == 2 {
			autoProfileSetup(ctx, &c, ".", stderr)
		}
		return c.profileDiff(ctx, pos, *against, *jsonOut, out)
	case "test":
		if len(pos) != 1 {
			return fmt.Errorf("profile test requires a .profile.ts file path")
		}
		rng, err := normalizeProfileRange(*rangeFlag)
		if err != nil {
			return err
		}
		autoProfileSetup(ctx, &c, filepath.Dir(pos[0]), stderr)
		return c.runProfileTest(ctx, pos[0], profileTestOpts{
			RefValue: *refValue,
			Range:    rng,
			Limit:    *limit,
			ShowSQL:  *showSQL,
			JSONOut:  *jsonOut,
		}, out)
	case "sync":
		if len(pos) > 1 {
			return fmt.Errorf("profile sync takes one .profile.ts file or a folder of profiles")
		}
		target := defaultProfilesDir
		if len(pos) == 1 {
			target = pos[0]
		}
		confirmed := *yes || *yesShort
		if isDir(target) {
			autoProfileSetup(ctx, &c, target, stderr)
			return c.profileSyncFolder(ctx, target, *publish, confirmed, *force, *jsonOut, *team, in, out)
		}
		autoProfileSetup(ctx, &c, filepath.Dir(target), stderr)
		return c.profileSync(ctx, target, *publish, *force, *jsonOut, *team, out)
	case "publish":
		if len(pos) != 1 {
			return fmt.Errorf("profile publish requires a profile slug, for example: threadify profile publish customers --version 2")
		}
		if *version <= 0 {
			return fmt.Errorf("profile publish requires --version N (positive integer)")
		}
		return c.profilePublish(ctx, pos[0], *version, *jsonOut, out)
	default:
		return fmt.Errorf("unknown profile subcommand %q; run `threadify profile help`", action)
	}
}

func (c client) profilePull(ctx context.Context, slug string, version int, dir string, force, jsonOut bool, out io.Writer) error {
	lock, err := readProfileLock(profileLockPath)
	if err != nil {
		return err
	}
	var slugs []string
	if slug != "" {
		slugs = []string{slug}
	} else {
		slugs, err = c.profileSlugs(ctx)
		if err != nil {
			return err
		}
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	type pulledItem struct {
		Slug    string `json:"slug"`
		Version int    `json:"version"`
		Status  string `json:"status"`
		File    string `json:"file"`
	}
	var pulled []pulledItem
	for _, s := range slugs {
		detail, err := c.profileDefinition(ctx, s, version, "")
		if err != nil {
			return err
		}
		resolvedSlug := detail.Profile.Slug
		if resolvedSlug == "" {
			resolvedSlug = s
		}
		source := detail.Version.Source
		if strings.TrimSpace(source) == "" {
			source = synthesizeLegacyProfileSource(detail.Profile, detail.Version)
		}
		if !strings.HasSuffix(source, "\n") {
			source += "\n"
		}
		target := filepath.Join(dir, resolvedSlug+".profile.ts")
		if existingBytes, err := os.ReadFile(target); err == nil && !force {
			if prev, ok := lock.Profiles[resolvedSlug]; ok {
				if hashText(string(existingBytes)) != prev.ContentHash && string(existingBytes) != source {
					return fmt.Errorf("%s has local uncommitted edits; commit/stash or pass --force to overwrite", target)
				}
			}
		}
		if err := os.WriteFile(target, []byte(source), 0644); err != nil {
			return err
		}
		lock.Profiles[resolvedSlug] = profileLockEntry{
			Slug:        resolvedSlug,
			File:        target,
			BaseVersion: detail.Version.Version,
			ContentHash: hashText(source),
			SyncedAt:    time.Now().UTC(),
		}
		pulled = append(pulled, pulledItem{
			Slug:    resolvedSlug,
			Version: detail.Version.Version,
			Status:  detail.Version.Status,
			File:    target,
		})
	}
	if err := writeProfileLock(profileLockPath, lock); err != nil {
		return err
	}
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

// synthesizeLegacyProfileSource produces a valid .profile.ts starter when the
// Engine returns a legacy UI-created profile without stored TypeScript source.
func synthesizeLegacyProfileSource(def profileDefinitionDTO, ver profileVersionDTO) string {
	refs := ver.Refs
	if len(refs) == 0 {
		refs = def.Refs
	}
	quotedRefs := make([]string, 0, len(refs))
	for _, r := range refs {
		quotedRefs = append(quotedRefs, fmt.Sprintf("%q", r))
	}
	name := def.Name
	if name == "" {
		name = titleFromSlug(def.Slug)
	}
	return fmt.Sprintf(`import { profile } from "@threadify/profiles";

export default profile(%q, {
  name: %q,
  description: %q,
  refs: [%s],
});
`, def.Slug, name, def.Description, strings.Join(quotedRefs, ", "))
}

func (c client) profileDiff(ctx context.Context, pos []string, against int, jsonOut bool, out io.Writer) error {
	if len(pos) == 0 || len(pos) > 2 {
		return fmt.Errorf("usage: threadify profile diff <file> [--against N]  OR  threadify profile diff <slug@v1> <slug@v2>")
	}

	var aLabel, bLabel, aSource, bSource string
	if len(pos) == 2 {
		slugA, verA, err := parseVersionRef(pos[0])
		if err != nil {
			return err
		}
		slugB, verB, err := parseVersionRef(pos[1])
		if err != nil {
			return err
		}
		detA, err := c.profileDefinition(ctx, slugA, verA, "")
		if err != nil {
			return err
		}
		detB, err := c.profileDefinition(ctx, slugB, verB, "")
		if err != nil {
			return err
		}
		aLabel = fmt.Sprintf("%s@v%d (%s)", detA.Profile.Slug, detA.Version.Version, detA.Version.Status)
		bLabel = fmt.Sprintf("%s@v%d (%s)", detB.Profile.Slug, detB.Version.Version, detB.Version.Status)
		aSource = detA.Version.Source
		bSource = detB.Version.Source
	} else {
		local, err := compileProfileFile(pos[0])
		if err != nil {
			return err
		}
		if local.Slug == "" {
			return fmt.Errorf("could not determine profile slug from %s", pos[0])
		}
		var remote profileDetailDTO
		if against > 0 {
			remote, err = c.profileDefinition(ctx, local.Slug, against, "")
		} else {
			remote, err = c.profileDefinition(ctx, local.Slug, 0, "live")
			if err != nil {
				// Fall back to latest draft if no live version exists yet.
				remote, err = c.profileDefinition(ctx, local.Slug, 0, "")
			}
		}
		if err != nil {
			aLabel = fmt.Sprintf("%s (not on Engine)", local.Slug)
			aSource = ""
		} else {
			aLabel = fmt.Sprintf("%s@v%d (%s)", remote.Profile.Slug, remote.Version.Version, remote.Version.Status)
			aSource = remote.Version.Source
		}
		bLabel = pos[0] + " (local)"
		bSource = local.Source
	}

	summary := summarizeProfileDiff(aSource, bSource)
	diffText := unifiedDiff(aLabel, bLabel, aSource, bSource)
	if jsonOut {
		return encodeJSON(out, map[string]any{
			"from":    aLabel,
			"to":      bLabel,
			"changed": diffText != "",
			"summary": summary,
			"diff":    diffText,
		})
	}
	if diffText == "" {
		fmt.Fprintf(out, "No changes between %s and %s.\n", aLabel, bLabel)
		return nil
	}
	if len(summary.RefsAdded) > 0 {
		fmt.Fprintf(out, "Refs added:       %s\n", strings.Join(summary.RefsAdded, ", "))
	}
	if len(summary.RefsRemoved) > 0 {
		fmt.Fprintf(out, "Refs removed:     %s\n", strings.Join(summary.RefsRemoved, ", "))
	}
	if len(summary.MetricsAdded) > 0 {
		fmt.Fprintf(out, "Metrics added:    %s\n", strings.Join(summary.MetricsAdded, ", "))
	}
	if len(summary.MetricsRemoved) > 0 {
		fmt.Fprintf(out, "Metrics removed:  %s\n", strings.Join(summary.MetricsRemoved, ", "))
	}
	if len(summary.MetricsChanged) > 0 {
		fmt.Fprintf(out, "Metrics changed:  %s\n", strings.Join(summary.MetricsChanged, ", "))
	}
	if summary.OverviewChange != "" {
		fmt.Fprintf(out, "Overview:         %s\n", summary.OverviewChange)
	}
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

func printProfileBacktest(out io.Writer, resp profileBacktestDTO, showSQL bool) {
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
	if len(resp.Warnings) > 0 {
		fmt.Fprintln(out, "Warnings:")
		for _, w := range resp.Warnings {
			fmt.Fprintf(out, "  - %s\n", w)
		}
	}
	if len(resp.Metrics) > 0 {
		fmt.Fprintln(out, "Metrics:")
		for _, m := range resp.Metrics {
			status := "EXPLAIN ok"
			if !m.ExplainOk {
				if m.ExplainError != "" {
					status = "EXPLAIN failed: " + m.ExplainError
				} else {
					status = "EXPLAIN failed"
				}
			}
			unit := ""
			if m.Unit != "" {
				unit = " [" + m.Unit + "]"
			}
			label := m.Label
			if label == "" {
				label = m.Key
			}
			fmt.Fprintf(out, "  - %s (%s%s): %s\n", m.Key, label, unit, status)
			if showSQL && strings.TrimSpace(m.SQL) != "" {
				for _, line := range strings.Split(strings.TrimSpace(m.SQL), "\n") {
					fmt.Fprintf(out, "      %s\n", line)
				}
			}
		}
	}
	if len(resp.Entities) > 0 {
		fmt.Fprintln(out, "Entities:")
		for _, e := range resp.Entities {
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
				if m.Error != "" {
					fmt.Fprintf(out, "    %s: error: %s\n", m.Key, m.Error)
					continue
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
		}
	}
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
	var baseVersion *int
	if entry, ok := lock.Profiles[compiled.Slug]; ok && entry.BaseVersion > 0 {
		v := entry.BaseVersion
		baseVersion = &v
	}

	var gitCommit *string
	if commit := detectGitCommit(filepath.Dir(filePath)); commit != "" {
		gitCommit = &commit
	}

	req := profileSyncRequest{
		Source:      compiled.Source,
		Compiled:    compiled.Compiled,
		BaseVersion: baseVersion,
		Publish:     publish,
		Force:       force,
		Team:        strings.TrimSpace(team),
		Origin:      "cli",
		GitCommit:   gitCommit,
	}

	resp, conflict, err := c.syncProfile(ctx, req)
	if err != nil {
		return err
	}
	if conflict != nil {
		diffText := unifiedDiff(
			fmt.Sprintf("%s@v%d (remote)", compiled.Slug, conflict.RemoteLatestVersion),
			filePath+" (local)",
			conflict.RemoteSource,
			compiled.Source,
		)
		if diffText != "" {
			fmt.Fprint(out, diffText)
		}
		if conflict.Message != "" {
			return errors.New(conflict.Message)
		}
		return fmt.Errorf("profile %q has a remote conflict at v%d", compiled.Slug, conflict.RemoteLatestVersion)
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
		if !inFolderSync {
			nextStep(out, "make it live", fmt.Sprintf("threadify profile publish %s --version %d", shellArg(slug), resp.Version.Version))
		}
	}
	return nil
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
