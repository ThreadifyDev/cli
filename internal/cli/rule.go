package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(v string) error {
	*s = append(*s, v)
	return nil
}

type rulebookRulebookDTO struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	LatestVersion int    `json:"latestVersion"`
	LiveVersion   *int   `json:"liveVersion,omitempty"`
}

type rulebookVersionDTO struct {
	ID           string               `json:"id"`
	Version      int                  `json:"version"`
	Source       string               `json:"source,omitempty"`
	SourceFormat string               `json:"sourceFormat"`
	Content      string               `json:"content,omitempty"`
	ContentHash  string               `json:"contentHash"`
	RulebookName string               `json:"rulebookName"`
	CreatedBy    string               `json:"createdBy"`
	Status       string               `json:"status"`
	Origin       string               `json:"origin"`
	GitCommit    *string              `json:"gitCommit,omitempty"`
	Imports      []rulebookImportSpec `json:"imports,omitempty"`
}

type rulebookTeamRefDTO struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Slug      string `json:"slug"`
	IsDefault bool   `json:"isDefault"`
	Deleted   bool   `json:"deleted"`
}

type rulebookDeprecationDTO struct {
	Message      string  `json:"message"`
	Date         *string `json:"date,omitempty"`
	DeprecatedAt string  `json:"deprecatedAt"`
	DeprecatedBy *string `json:"deprecatedBy,omitempty"`
}

type deprecatedImportWarningDTO struct {
	Name        string                  `json:"name"`
	Version     *int                    `json:"version,omitempty"`
	Deprecation *rulebookDeprecationDTO `json:"deprecation,omitempty"`
}

type rulebookImporterDTO struct {
	Name          string              `json:"name"`
	Version       int                 `json:"version"`
	Status        string              `json:"status"`
	PinnedVersion *int                `json:"pinnedVersion,omitempty"`
	Team          *rulebookTeamRefDTO `json:"team,omitempty"`
	TeamID        string              `json:"teamId,omitempty"`
	TeamName      string              `json:"teamName,omitempty"`
	TeamSlug      string              `json:"teamSlug,omitempty"`
}

type rulebookReachDTO struct {
	FollowingLatest []rulebookImporterDTO `json:"followingLatest"`
	Pinned          []rulebookImporterDTO `json:"pinned"`
	HiddenImporters int                   `json:"hiddenImporters"`
}

type rulebookDetailDTO struct {
	Rulebook rulebookRulebookDTO `json:"rulebook"`
	Version  rulebookVersionDTO  `json:"version"`
	Reach    *rulebookReachDTO   `json:"reach,omitempty"`
}

type rulebookSyncRespDTO struct {
	Rulebook          rulebookRulebookDTO          `json:"rulebook"`
	Version           rulebookVersionDTO           `json:"version"`
	Reach             *rulebookReachDTO            `json:"reach,omitempty"`
	DeprecatedImports []deprecatedImportWarningDTO `json:"deprecatedImports,omitempty"`
	Warnings          []string                     `json:"warnings,omitempty"`
	Created           bool                         `json:"created"`
	Unchanged         bool                         `json:"unchanged"`
}

type rulebookConflictDTO struct {
	Message             string  `json:"message"`
	ExpectedBaseVersion int     `json:"expectedBaseVersion"`
	RemoteLatestVersion int     `json:"remoteLatestVersion"`
	RemoteLiveVersion   *int    `json:"remoteLiveVersion,omitempty"`
	RemoteSource        string  `json:"remoteSource"`
	RemoteContentHash   string  `json:"remoteContentHash"`
	RemoteStatus        string  `json:"remoteStatus"`
	RemoteOrigin        string  `json:"remoteOrigin"`
	RemoteCreatedBy     string  `json:"remoteCreatedBy"`
	RemoteGitCommit     *string `json:"remoteGitCommit,omitempty"`
}

type backtestViolationDTO struct {
	Step           string `json:"step"`
	Rule           string `json:"rule"`
	SourceRulebook string `json:"sourceRulebook"`
	SourceVersion  int    `json:"sourceVersion,omitempty"`
	Severity       string `json:"severity"`
	Outcome        string `json:"outcome"`
	Message        string `json:"message"`
}

type backtestExampleDTO struct {
	ThreadID  string                 `json:"threadId"`
	Status    string                 `json:"status"`
	Refs      map[string]string      `json:"refs,omitempty"`
	Tags      []string               `json:"tags,omitempty"`
	Added     []backtestViolationDTO `json:"added,omitempty"`
	Resolved  []backtestViolationDTO `json:"resolved,omitempty"`
	Unchanged []backtestViolationDTO `json:"unchanged,omitempty"`
	WouldPass bool                   `json:"wouldPass"`
}

type backtestRespDTO struct {
	Rulebook            string                       `json:"rulebook"`
	BaselineVersion     *int                         `json:"baselineVersion,omitempty"`
	OverridesUsed       []string                     `json:"overridesUsed,omitempty"`
	ThreadsEvaluated    int                          `json:"threadsEvaluated"`
	WouldPass           int                          `json:"wouldPass"`
	WouldFail           int                          `json:"wouldFail"`
	BaselineViolations  int                          `json:"baselineViolations"`
	CandidateViolations int                          `json:"candidateViolations"`
	NewViolations       int                          `json:"newViolations"`
	ResolvedViolations  int                          `json:"resolvedViolations"`
	UnchangedViolations int                          `json:"unchangedViolations"`
	Examples            []backtestExampleDTO         `json:"examples"`
	DeprecatedImports   []deprecatedImportWarningDTO `json:"deprecatedImports,omitempty"`
	Warnings            []string                     `json:"warnings,omitempty"`
}

const ruleHelp = `Threadify code rulebook commands

  threadify rule init <name> [--dir threadify/rulebooks] [--json]
  threadify rule setup [--dir .] [--json]
  threadify rule pull [name] [--version N] [--dir threadify/rulebooks] [--force] [--json]
  threadify rule diff [file | name@v1 name@v2] [--against N] [--json]
  threadify rule test <file> [--rulebook NAME] [--ref key=value ...] [--step NAME]
                      [--tag TAG] [--status STATUS] [--since 7d] [--until ISO]
                      [--limit 100] [--against N] [--fail-on new-violations>0 | deprecated-imports] [--json]
  threadify rule sync [file | folder] [--team <slug>] [--publish] [--y] [--force]
                      [--fail-on deprecated-imports] [--json]
  threadify rule share <name> (--private | --teams a,b | --engine) [--yes] [--json]
  threadify rule deprecate <name> (--message "..." [--date YYYY-MM-DD] | --remove) [--json]
  threadify rule delete <name> [--version N] [--yes] [--json]

rule sync with a folder (default threadify/rulebooks) finds every .rulebook.ts,
shows which rulebooks changed and the versions that would be created, then asks
once. --y (or --yes) skips the question.
rule init creates an empty local scaffold without login and never overwrites a file.
Rule commands automatically install missing editor types when connected.
Use rule setup to refresh them explicitly. Add at least one rule or import before syncing.
`

// runRuleCommand executes `threadify rule <action> ...`.
func runRuleCommand(ctx context.Context, action string, args []string, in io.Reader, out, stderr io.Writer) error {
	if action == "" || action == "help" || action == "--help" || action == "-h" || action == "-help" {
		err := writeWrappedHelp(out, ruleHelp)
		return err
	}
	switch action {
	case "init", "setup", "pull", "diff", "test", "sync", "share", "deprecate", "delete":
	default:
		return fmt.Errorf("unknown rule subcommand %q; run `threadify rule help`", action)
	}

	f := flag.NewFlagSet("threadify rule "+action, flag.ContinueOnError)
	f.SetOutput(stderr)
	cf := clientFlags{timeout: 60 * time.Second}
	addClientFlags(f, &cf)
	jsonOut := f.Bool("json", false, "output JSON")
	dir := f.String("dir", "", "target directory")
	version := f.Int("version", 0, "rulebook version")
	against := f.Int("against", 0, "compare against specific version")
	publish := f.Bool("publish", false, "publish synced rulebook straight to live")
	yes := f.Bool("yes", false, "confirm prompts without asking")
	yesShort := f.Bool("y", false, "same as --yes")
	force := f.Bool("force", false, "override local or remote conflicts")
	team := f.String("team", "", "team slug for new rulebooks (admins; defaults to caller's team)")
	privateSharing := f.Bool("private", false, "set rulebook sharing to private (owning team only)")
	teamsSharing := f.String("teams", "", "comma-separated team slugs or IDs to share with")
	engineSharing := f.Bool("engine", false, "share rulebook with every team in the company (admins only)")
	depMessage := f.String("message", "", "deprecation notice message")
	depDate := f.String("date", "", "optional deprecation target date (YYYY-MM-DD)")
	depRemove := f.Bool("remove", false, "remove deprecation notice")
	rulebook := f.String("rulebook", "", "filter threads by rulebook name")
	var refs stringSliceFlag
	f.Var(&refs, "ref", "filter threads by key=value ref (repeatable)")
	step := f.String("step", "", "filter threads containing this step")
	tag := f.String("tag", "", "filter threads with this tag")
	status := f.String("status", "", "filter threads by status (completed|failed|cancelled|active)")
	since := f.String("since", "", "filter threads created since relative duration (e.g. 7d, 24h) or RFC3339 timestamp")
	until := f.String("until", "", "filter threads created before RFC3339 timestamp")
	limit := f.Int("limit", 100, "maximum threads to evaluate (1-500)")
	failOn := f.String("fail-on", "", "exit nonzero when threshold is exceeded (e.g. new-violations>0, deprecated-imports)")
	f.Usage = func() { fmt.Fprint(stderr, ruleHelp) }

	// Reorder positional arguments after flags so both `rule sync file.ts --publish`
	// and `rule sync --publish file.ts` parse cleanly with Go's flag package.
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
	teamsFlagSet := false
	f.Visit(func(fl *flag.Flag) {
		switch fl.Name {
		case "team":
			teamSet = true
		case "teams":
			teamsFlagSet = true
		}
	})
	if teamSet && action != "sync" {
		return fmt.Errorf("--team is only supported by `threadify rule sync`")
	}
	pos := f.Args()

	if action == "init" {
		if len(pos) != 1 {
			return fmt.Errorf("rule init requires a name, for example: threadify rule init checkout")
		}
		targetDir := *dir
		if targetDir == "" {
			targetDir = defaultRulebooksDir
		}
		if err := ruleInit(pos[0], targetDir, *jsonOut, out); err != nil {
			return err
		}
		// Scaffolding remains usable before login or with an unavailable Engine.
		var connected *client
		if c, err := resolveClient(cf); err == nil {
			connected = &c
		}
		autoRuleSetup(ctx, connected, targetDir, stderr)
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
		return c.ruleSetup(ctx, targetDir, *jsonOut, out)
	case "pull":
		targetDir := *dir
		if targetDir == "" {
			targetDir = defaultRulebooksDir
		}
		name := ""
		if len(pos) > 0 {
			name = pos[0]
		}
		if len(pos) > 1 {
			return fmt.Errorf("rule pull accepts at most one rulebook name")
		}
		autoRuleSetup(ctx, &c, targetDir, stderr)
		return c.rulePull(ctx, name, *version, targetDir, *force, *jsonOut, out)
	case "diff":
		if len(pos) == 1 {
			autoRuleSetup(ctx, &c, filepath.Dir(pos[0]), stderr)
		} else if len(pos) == 2 {
			autoRuleSetup(ctx, &c, ".", stderr)
		}
		return c.ruleDiff(ctx, pos, *against, *jsonOut, out)
	case "test":
		if len(pos) != 1 {
			return fmt.Errorf("rule test requires a .rulebook.ts file path")
		}
		autoRuleSetup(ctx, &c, filepath.Dir(pos[0]), stderr)
		warnUnknownTriggeredJobs(ctx, &c, pos[0], *jsonOut, stderr)
		return c.ruleTest(ctx, pos[0], ruleTestOpts{
			Rulebook: *rulebook,
			Refs:     refs,
			Step:     *step,
			Tag:      *tag,
			Status:   *status,
			Since:    *since,
			Until:    *until,
			Limit:    *limit,
			Against:  *against,
			FailOn:   *failOn,
			JSONOut:  *jsonOut,
		}, out)
	case "sync":
		if len(pos) > 1 {
			return fmt.Errorf("rule sync takes one .rulebook.ts file or a folder of rulebooks")
		}
		target := defaultRulebooksDir
		if len(pos) == 1 {
			target = pos[0]
		}
		confirmed := *yes || *yesShort
		if isDir(target) {
			autoRuleSetup(ctx, &c, target, stderr)
			return c.ruleSyncFolder(ctx, target, *publish, confirmed, *force, *jsonOut, *team, *failOn, in, out)
		}
		autoRuleSetup(ctx, &c, filepath.Dir(target), stderr)
		warnUnknownTriggeredJobs(ctx, &c, target, *jsonOut, stderr)
		return c.ruleSync(ctx, target, *publish, confirmed, *force, *jsonOut, *team, *failOn, in, out)
	case "share":
		if len(pos) != 1 {
			return fmt.Errorf("usage: threadify rule share <name> (--private | --teams a,b | --engine) [--yes] [--json]")
		}
		return c.ruleShare(ctx, pos[0], *privateSharing, teamsFlagSet, *teamsSharing, *engineSharing, *yes || *yesShort, *jsonOut, in, out)
	case "deprecate":
		if len(pos) != 1 {
			return fmt.Errorf("usage: threadify rule deprecate <name> (--message \"...\" [--date YYYY-MM-DD] | --remove) [--json]")
		}
		return c.ruleDeprecate(ctx, pos[0], *depMessage, *depDate, *depRemove, *jsonOut, out)
	case "delete":
		if len(pos) != 1 {
			return fmt.Errorf("usage: threadify rule delete <name> [--version N] [--yes] [--json]")
		}
		return c.ruleDelete(ctx, pos[0], *version, *yes || *yesShort, *jsonOut, in, out)
	default:
		return fmt.Errorf("unknown rule subcommand %q; run `threadify rule help`", action)
	}
}

// reorderRuleFlags moves flag tokens ahead of positional arguments so users can
// write `threadify rule sync refunds.rulebook.ts --publish` naturally.
func reorderRuleFlags(f *flag.FlagSet, args []string) ([]string, error) {
	isBoolFlag := func(fl *flag.Flag) bool {
		bf, ok := fl.Value.(interface{ IsBoolFlag() bool })
		return ok && bf.IsBoolFlag()
	}
	var flagsPart, posPart []string
	hasDashDash := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			hasDashDash = true
			posPart = append(posPart, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			flagsPart = append(flagsPart, a)
			raw := a[1:]
			if strings.HasPrefix(raw, "-") {
				raw = raw[1:]
			}
			if raw == "" || raw[0] == '-' || raw[0] == '=' {
				continue
			}
			name, _, hasEq := strings.Cut(raw, "=")
			if hasEq || name == "h" || name == "help" {
				continue
			}
			fl := f.Lookup(name)
			if fl == nil || isBoolFlag(fl) {
				continue
			}
			if i+1 >= len(args) {
				return nil, fmt.Errorf("flag needs an argument: %s", a)
			}
			flagsPart = append(flagsPart, args[i+1])
			i++
		} else {
			posPart = append(posPart, a)
		}
	}
	if len(posPart) > 0 || hasDashDash {
		flagsPart = append(flagsPart, "--")
		flagsPart = append(flagsPart, posPart...)
	}
	return flagsPart, nil
}

func (c client) rulePull(ctx context.Context, name string, version int, dir string, force, jsonOut bool, out io.Writer) error {
	lock, err := readRulebookLock(rulebookLockPath)
	if err != nil {
		return err
	}
	var names []string
	if name != "" {
		names = []string{name}
	} else {
		names, err = c.rulebookNames(ctx)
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
		detail, err := c.fetchRulebookVersion(ctx, n, version, "")
		if err != nil {
			return err
		}
		if detail.Version.SourceFormat != "code" && name == "" {
			continue
		}
		target := filepath.Join(dir, detail.Rulebook.Name+".rulebook.ts")
		if existingBytes, err := os.ReadFile(target); err == nil && !force {
			if prev, ok := lock.Rulebooks[detail.Rulebook.Name]; ok {
				if hashText(string(existingBytes)) != prev.ContentHash && string(existingBytes) != detail.Version.Source {
					return fmt.Errorf("%s has local uncommitted edits; commit/stash or pass --force to overwrite", target)
				}
			}
		}
		source := detail.Version.Source
		if !strings.HasSuffix(source, "\n") {
			source += "\n"
		}
		if err := os.WriteFile(target, []byte(source), 0644); err != nil {
			return err
		}
		lock.Rulebooks[detail.Rulebook.Name] = rulebookLockEntry{
			Name:        detail.Rulebook.Name,
			File:        target,
			BaseVersion: detail.Version.Version,
			ContentHash: hashText(source),
			SyncedAt:    time.Now().UTC(),
		}
		pulled = append(pulled, pulledItem{
			Name:    detail.Rulebook.Name,
			Version: detail.Version.Version,
			Status:  detail.Version.Status,
			File:    target,
		})
	}
	if err := writeRulebookLock(rulebookLockPath, lock); err != nil {
		return err
	}
	if jsonOut {
		return encodeJSON(out, map[string]any{"pulled": pulled})
	}
	if len(pulled) == 0 {
		fmt.Fprintln(out, "No code rulebooks found.")
		return nil
	}
	for _, p := range pulled {
		fmt.Fprintf(out, "Pulled %s v%d (%s) to %s\n", p.Name, p.Version, p.Status, relPath(p.File))
	}
	return nil
}

func (c client) ruleDiff(ctx context.Context, pos []string, against int, jsonOut bool, out io.Writer) error {
	if len(pos) == 0 || len(pos) > 2 {
		return fmt.Errorf("usage: threadify rule diff <file> [--against N]  OR  threadify rule diff <name@v1> <name@v2>")
	}

	var aLabel, bLabel, aSource, bSource string
	if len(pos) == 2 {
		nameA, verA, err := parseVersionRef(pos[0])
		if err != nil {
			return err
		}
		nameB, verB, err := parseVersionRef(pos[1])
		if err != nil {
			return err
		}
		detA, err := c.fetchRulebookVersion(ctx, nameA, verA, "")
		if err != nil {
			return err
		}
		detB, err := c.fetchRulebookVersion(ctx, nameB, verB, "")
		if err != nil {
			return err
		}
		aLabel = fmt.Sprintf("%s@v%d (%s)", detA.Rulebook.Name, detA.Version.Version, detA.Version.Status)
		bLabel = fmt.Sprintf("%s@v%d (%s)", detB.Rulebook.Name, detB.Version.Version, detB.Version.Status)
		aSource = detA.Version.Source
		bSource = detB.Version.Source
	} else {
		local, err := compileRulebookFile(pos[0])
		if err != nil {
			return err
		}
		if local.Name == "" {
			return fmt.Errorf("could not determine rulebook name from %s", pos[0])
		}
		var remote rulebookDetailDTO
		if against > 0 {
			remote, err = c.fetchRulebookVersion(ctx, local.Name, against, "")
		} else {
			remote, err = c.fetchRulebookVersion(ctx, local.Name, 0, "live")
			if err != nil {
				// Fall back to latest draft if no live version exists yet.
				remote, err = c.fetchRulebookVersion(ctx, local.Name, 0, "")
			}
		}
		if err != nil {
			// New local rulebook not yet on Engine.
			aLabel = fmt.Sprintf("%s (not on Engine)", local.Name)
			aSource = ""
		} else {
			aLabel = fmt.Sprintf("%s@v%d (%s)", remote.Rulebook.Name, remote.Version.Version, remote.Version.Status)
			aSource = remote.Version.Source
		}
		bLabel = pos[0] + " (local)"
		bSource = local.Source
	}

	summary := summarizeRuleDiff(aSource, bSource)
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
	if len(summary.RulesAdded) > 0 {
		fmt.Fprintf(out, "Rules added:     %s\n", strings.Join(summary.RulesAdded, ", "))
	}
	if len(summary.RulesRemoved) > 0 {
		fmt.Fprintf(out, "Rules removed:   %s\n", strings.Join(summary.RulesRemoved, ", "))
	}
	if len(summary.ImportsAdded) > 0 {
		fmt.Fprintf(out, "Imports added:   %s\n", strings.Join(summary.ImportsAdded, ", "))
	}
	if len(summary.ImportsRemoved) > 0 {
		fmt.Fprintf(out, "Imports removed: %s\n", strings.Join(summary.ImportsRemoved, ", "))
	}
	if len(summary.ImportsChanged) > 0 {
		fmt.Fprintf(out, "Imports changed: %s\n", strings.Join(summary.ImportsChanged, ", "))
	}
	fmt.Fprint(out, diffText)
	return nil
}

type ruleTestOpts struct {
	Rulebook string
	Refs     []string
	Step     string
	Tag      string
	Status   string
	Since    string
	Until    string
	Limit    int
	Against  int
	FailOn   string
	JSONOut  bool
}

func (c client) ruleTest(ctx context.Context, filePath string, opts ruleTestOpts, out io.Writer) error {
	compiled, err := compileRulebookFile(filePath)
	if err != nil {
		return err
	}

	// Discover local overrides for imported rulebooks so edits to shared
	// rulebooks can be tested across importers before syncing anything.
	overrides, err := discoverLocalOverrides(filePath, compiled.Imports)
	if err != nil {
		return err
	}

	type refFilter struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	}
	var parsedRefs []refFilter
	for _, r := range opts.Refs {
		k, v, ok := strings.Cut(r, "=")
		if !ok || strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" {
			return fmt.Errorf("invalid --ref %q (expected key=value)", r)
		}
		parsedRefs = append(parsedRefs, refFilter{Key: strings.TrimSpace(k), Value: strings.TrimSpace(v)})
	}

	var sinceTime, untilTime *time.Time
	if opts.Since != "" {
		t, err := parseSinceFlag(opts.Since, time.Now().UTC())
		if err != nil {
			return err
		}
		sinceTime = &t
	}
	if opts.Until != "" {
		t, err := time.Parse(time.RFC3339, opts.Until)
		if err != nil {
			return fmt.Errorf("invalid --until %q (expected RFC3339 timestamp)", opts.Until)
		}
		untilTime = &t
	}

	limit := opts.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}

	selectors := map[string]any{
		"rulebook": opts.Rulebook,
		"refs":     parsedRefs,
		"step":     opts.Step,
		"tag":      opts.Tag,
		"status":   opts.Status,
		"limit":    limit,
	}
	if sinceTime != nil {
		selectors["since"] = sinceTime.Format(time.RFC3339)
	}
	if untilTime != nil {
		selectors["until"] = untilTime.Format(time.RFC3339)
	}
	input := map[string]any{
		"compiled":  compiled.Compiled,
		"source":    compiled.Source,
		"selectors": selectors,
	}
	if opts.Against > 0 {
		input["againstVersion"] = opts.Against
	}
	if len(overrides) > 0 {
		names := make([]string, 0, len(overrides))
		for name := range overrides {
			names = append(names, name)
		}
		sort.Strings(names)
		list := make([]map[string]any, 0, len(names))
		for _, name := range names {
			list = append(list, map[string]any{"name": name, "compiled": overrides[name]["compiled"]})
		}
		input["overrides"] = list
	}

	resp, err := c.rulebookTest(ctx, input)
	if err != nil {
		return err
	}

	if opts.JSONOut {
		if err := encodeJSON(out, resp); err != nil {
			return err
		}
	} else {
		if resp.ThreadsEvaluated == 0 {
			fmt.Fprintf(out, "%s: no threads matched, nothing to backtest\n", resp.Rulebook)
		} else {
			fmt.Fprintf(out, "%s: %d of %s would pass, %d would fail\n",
				resp.Rulebook, resp.WouldPass, countOf(resp.ThreadsEvaluated, "thread"), resp.WouldFail)
		}
		if resp.BaselineVersion != nil {
			if resp.NewViolations == 0 && resp.ResolvedViolations == 0 {
				fmt.Fprintf(out, "  Same as v%d: no new or resolved violations (%d unchanged)\n",
					*resp.BaselineVersion, resp.UnchangedViolations)
			} else {
				fmt.Fprintf(out, "  Against v%d: %d new, %d resolved, %d unchanged violations\n",
					*resp.BaselineVersion, resp.NewViolations, resp.ResolvedViolations, resp.UnchangedViolations)
			}
		} else {
			fmt.Fprintf(out, "  No live version to compare with: %s in total\n", countOf(resp.CandidateViolations, "violation"))
		}
		if len(resp.OverridesUsed) > 0 {
			fmt.Fprintf(out, "  Using local imports: %s\n", strings.Join(resp.OverridesUsed, ", "))
		}
		for _, w := range resp.Warnings {
			fmt.Fprintf(out, "Warning: %s\n", w)
		}
		changed := 0
		for _, ex := range resp.Examples {
			if len(ex.Added) == 0 && len(ex.Resolved) == 0 {
				continue
			}
			if changed == 0 {
				fmt.Fprintln(out, "\nThreads that change")
			}
			changed++
			fmt.Fprintf(out, "  %s  %s  +%d new  -%d resolved\n", shortID(ex.ThreadID), ex.Status, len(ex.Added), len(ex.Resolved))
			for _, v := range ex.Added {
				sev := ""
				if v.Severity != "" {
					sev = "[" + v.Severity + "] "
				}
				fmt.Fprintf(out, "    + %s%s on %s: %s\n", sev, v.Rule, v.Step, v.Message)
			}
		}
	}

	if opts.FailOn != "" {
		tripped, msg, err := evaluateFailOn(opts.FailOn, resp)
		if err != nil {
			return err
		}
		if tripped {
			return errors.New(msg)
		}
	}
	return nil
}

func (c client) ruleSync(ctx context.Context, filePath string, publish, yes, force, jsonOut bool, team, failOn string, in io.Reader, out io.Writer) error {
	compiled, err := compileRulebookFile(filePath)
	if err != nil {
		return err
	}
	if compiled.Name == "" {
		return fmt.Errorf("could not determine rulebook name from %s", filePath)
	}

	// When publishing, inspect reach first and prompt if other rulebooks import this one.
	if publish && !yes {
		// A rulebook that isn't on the Engine yet has no importers.
		if reach, err := c.rulebookReach(ctx, compiled.Name); err == nil {
			if len(reach.FollowingLatest) > 0 || len(reach.Pinned) > 0 || reach.HiddenImporters > 0 {
				if reach.HiddenImporters > 0 {
					fmt.Fprintf(out, "Publishing %q affects shared importers: %d follow latest, %d pinned, %d hidden in other team(s).\n",
						compiled.Name, len(reach.FollowingLatest), len(reach.Pinned), reach.HiddenImporters)
				} else {
					fmt.Fprintf(out, "Publishing %q affects shared importers: %d follow latest, %d pinned.\n",
						compiled.Name, len(reach.FollowingLatest), len(reach.Pinned))
				}
				for _, imp := range reach.FollowingLatest {
					fmt.Fprintf(out, "  - %s (v%d, follows latest)\n", imp.Name, imp.Version)
				}
				for _, imp := range reach.Pinned {
					if imp.PinnedVersion != nil {
						fmt.Fprintf(out, "  - %s (v%d, pinned to v%d)\n", imp.Name, imp.Version, *imp.PinnedVersion)
					}
				}
				if reach.HiddenImporters > 0 {
					fmt.Fprintf(out, "  - %d importer(s) in other team(s) (hidden)\n", reach.HiddenImporters)
				}
				fmt.Fprint(out, "Publish to live? [y/N]: ")
				line, _ := bufio.NewReader(in).ReadString('\n')
				ans := strings.ToLower(strings.TrimSpace(line))
				if ans != "y" && ans != "yes" {
					return fmt.Errorf("publish cancelled")
				}
			}
		}
	}

	lock, err := readRulebookLock(rulebookLockPath)
	if err != nil {
		return err
	}
	var baseVersion *int
	if entry, ok := lock.Rulebooks[compiled.Name]; ok && entry.BaseVersion > 0 {
		v := entry.BaseVersion
		baseVersion = &v
	}

	var gitCommit *string
	if commit := detectGitCommit(filepath.Dir(filePath)); commit != "" {
		gitCommit = &commit
	}

	payload := map[string]any{
		"source":      compiled.Source,
		"compiled":    compiled.Compiled,
		"baseVersion": baseVersion,
		"force":       force,
		"publish":     publish,
		"origin":      "cli",
		"gitCommit":   gitCommit,
	}
	if trimmedTeam := strings.TrimSpace(team); trimmedTeam != "" {
		payload["team"] = trimmedTeam
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	status, _, data, err := c.requestRaw(ctx, "POST", "/v1/rulebooks/sync", "application/json", body)
	if err != nil {
		return err
	}
	if status == 409 {
		var conflict rulebookConflictDTO
		if json.Unmarshal(data, &conflict) == nil && conflict.RemoteLatestVersion > 0 {
			diffText := unifiedDiff(
				fmt.Sprintf("%s@v%d (remote)", compiled.Name, conflict.RemoteLatestVersion),
				filePath+" (local)",
				conflict.RemoteSource,
				compiled.Source,
			)
			if diffText != "" {
				fmt.Fprint(out, diffText)
			}
			return errors.New(conflict.Message)
		}
		return fmt.Errorf("Engine HTTP 409: %s", redact(string(data), c.key))
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("Engine HTTP %d: %s", status, redact(string(data), c.key))
	}

	var resp rulebookSyncRespDTO
	if err := json.Unmarshal(data, &resp); err != nil {
		return fmt.Errorf("decode sync response: %w", err)
	}

	lock.Rulebooks[resp.Rulebook.Name] = rulebookLockEntry{
		Name:        resp.Rulebook.Name,
		File:        filePath,
		BaseVersion: resp.Version.Version,
		ContentHash: hashText(compiled.Source),
		SyncedAt:    time.Now().UTC(),
	}
	if err := writeRulebookLock(rulebookLockPath, lock); err != nil {
		return err
	}

	if jsonOut {
		// Omit raw TypeScript source and compiled JS bundle from CLI JSON output
		// so sync responses remain concise for scripts and coding agents.
		summary := resp
		summary.Version.Source = ""
		summary.Version.Content = ""
		if err := encodeJSON(out, summary); err != nil {
			return err
		}
	} else {
		target := displayEngineURL(c.base)
		// Folder sync names the Engine once in its preview, so per-file lines don't repeat it.
		onTarget := ""
		if target != "" && !inFolderSync {
			onTarget = " on " + target
		}
		switch {
		case resp.Unchanged:
			fmt.Fprintf(out, "%s is up to date%s (v%d, %s)\n", resp.Rulebook.Name, onTarget, resp.Version.Version, resp.Version.Status)
		case resp.Version.Status == "live":
			fmt.Fprintf(out, "Published %s v%d (live)%s\n", resp.Rulebook.Name, resp.Version.Version, onTarget)
		default:
			fmt.Fprintf(out, "Uploaded %s v%d as a %s%s\n", resp.Rulebook.Name, resp.Version.Version, resp.Version.Status, strings.Replace(onTarget, " on ", " to ", 1))
		}
		if viewURL := rulebookDashboardURL(c.base, resp.Rulebook.Name, resp.Version.Version); viewURL != "" {
			fmt.Fprintf(out, "  Dashboard  %s\n", viewURL)
		}
		if !resp.Unchanged && resp.Version.Status != "live" && !inFolderSync {
			nextStep(out, "make it live", "threadify rule sync "+shellArg(relPath(filePath))+" --publish")
		}
		for _, w := range resp.Warnings {
			fmt.Fprintf(out, "Warning: %s\n", w)
		}
	}
	if failOn != "" {
		tripped, msg, err := evaluateSyncFailOn(failOn, resp)
		if err != nil {
			return err
		}
		if tripped {
			return errors.New(msg)
		}
	}
	return nil
}

func displayEngineURL(base string) string {
	origin := strings.TrimRight(strings.TrimSpace(base), "/")
	origin = strings.TrimSuffix(origin, "/proxy")
	origin = strings.TrimSuffix(origin, "/v1")
	return origin
}

func rulebookDashboardURL(base, name string, version int) string {
	origin := displayEngineURL(base)
	if origin == "" || strings.TrimSpace(name) == "" {
		return ""
	}
	u := fmt.Sprintf("%s/u/rulebooks/by-name/%s", origin, url.PathEscape(strings.TrimSpace(name)))
	if version > 0 {
		u += fmt.Sprintf("?version=%d", version)
	}
	return u
}

func formatImporterLine(imp rulebookImporterDTO) string {
	teamLabel := ""
	if imp.Team != nil && imp.Team.Name != "" {
		teamLabel = imp.Team.Name
	} else if imp.Team != nil && imp.Team.Slug != "" {
		teamLabel = imp.Team.Slug
	} else if imp.TeamName != "" {
		teamLabel = imp.TeamName
	} else if imp.TeamSlug != "" {
		teamLabel = imp.TeamSlug
	} else if imp.TeamID != "" {
		teamLabel = imp.TeamID
	}
	pin := "follows live"
	if imp.PinnedVersion != nil {
		pin = fmt.Sprintf("pinned to v%d", *imp.PinnedVersion)
	}
	status := imp.Status
	if status == "" {
		status = "live"
	}
	if teamLabel != "" {
		return fmt.Sprintf("%s (%s, v%d %s, %s)", imp.Name, teamLabel, imp.Version, status, pin)
	}
	return fmt.Sprintf("%s (v%d %s, %s)", imp.Name, imp.Version, status, pin)
}

func formatRulebookHasImportersError(data []byte) (string, bool) {
	var parsed struct {
		Error     string                `json:"error"`
		Message   string                `json:"message"`
		Importers []rulebookImporterDTO `json:"importers"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil || parsed.Error != "rulebook_has_importers" {
		return "", false
	}
	var b strings.Builder
	msg := parsed.Message
	if msg == "" {
		msg = "Cannot delete rulebook while it has active importers."
	}
	b.WriteString(msg)
	b.WriteString(" Remove these imports first:\n")
	for _, imp := range parsed.Importers {
		b.WriteString("  - ")
		b.WriteString(formatImporterLine(imp))
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n"), true
}

func (c client) ruleShare(ctx context.Context, name string, privateMode, teamsMode bool, teamsCSV string, engineMode, yes, jsonOut bool, in io.Reader, out io.Writer) error {
	modes := 0
	var sharing string
	var teamList []string
	if privateMode {
		modes++
		sharing = "private"
	}
	if teamsMode {
		modes++
		sharing = "teams"
		for _, part := range strings.Split(teamsCSV, ",") {
			if t := strings.TrimSpace(part); t != "" {
				teamList = append(teamList, t)
			}
		}
	}
	if engineMode {
		modes++
		sharing = "engine"
	}
	if modes != 1 {
		return fmt.Errorf("specify exactly one of --private, --teams a,b, or --engine")
	}

	// Check which active importers would lose access before mutating sharing.
	impact, err := c.rulebookSharingImpact(ctx, name, sharing, teamList)
	if err != nil {
		return err
	}
	if len(impact) > 0 && !yes {
		if jsonOut {
			return fmt.Errorf("%d active importer(s) would lose access; pass --yes to confirm when using --json", len(impact))
		}
		fmt.Fprintf(out, "Changing sharing for %q will block %d active importer(s):\n", name, len(impact))
		fmt.Fprintln(out, "Threads already running will finish. New threads under these rulebooks will be refused, and their teams can't publish until they remove the import.")
		for _, imp := range impact {
			fmt.Fprintf(out, "  - %s\n", formatImporterLine(imp))
		}
		fmt.Fprint(out, "Continue and block new threads? [y/N]: ")
		line, _ := bufio.NewReader(in).ReadString('\n')
		ans := strings.ToLower(strings.TrimSpace(line))
		if ans != "y" && ans != "yes" {
			return errors.New("sharing change cancelled")
		}
	}

	payload := map[string]any{"sharing": sharing}
	if sharing == "teams" {
		payload["teams"] = teamList
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	status, _, data, err := c.requestRaw(ctx, "PUT", "/v1/rulebooks/"+url.PathEscape(name)+"/sharing", "application/json", body)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("Engine HTTP %d: %s", status, redact(string(data), c.key))
	}
	if jsonOut {
		var raw any
		if json.Unmarshal(data, &raw) == nil {
			return encodeJSON(out, raw)
		}
		_, err = out.Write(data)
		return err
	}

	var resp struct {
		Sharing           string                `json:"sharing"`
		SharedTeams       []string              `json:"sharedTeams"`
		AffectedImporters []rulebookImporterDTO `json:"affectedImporters"`
	}
	_ = json.Unmarshal(data, &resp)
	switch resp.Sharing {
	case "engine":
		fmt.Fprintf(out, "Shared %q with every team in the engine.\n", name)
	case "teams":
		if len(resp.SharedTeams) == 0 {
			fmt.Fprintf(out, "%s is not shared with any other team (your own team always has it)\n", name)
		} else {
			teams := make([]string, 0, len(resp.SharedTeams))
			for _, t := range resp.SharedTeams {
				if len(t) == 36 {
					t = shortID(t)
				}
				teams = append(teams, t)
			}
			fmt.Fprintf(out, "Shared %s with %s: %s\n", name, countOf(len(teams), "team"), strings.Join(teams, ", "))
		}
	default:
		fmt.Fprintf(out, "%s is now private to your team\n", name)
	}
	if len(resp.AffectedImporters) > 0 {
		fmt.Fprintf(out, "Affected importers (%d):\n", len(resp.AffectedImporters))
		for _, imp := range resp.AffectedImporters {
			fmt.Fprintf(out, "  - %s\n", formatImporterLine(imp))
		}
	}
	return nil
}

func (c client) ruleDeprecate(ctx context.Context, name, message, date string, remove, jsonOut bool, out io.Writer) error {
	endpoint := "/v1/rulebooks/" + url.PathEscape(name) + "/deprecation"
	if remove {
		if strings.TrimSpace(message) != "" || strings.TrimSpace(date) != "" {
			return fmt.Errorf("--remove cannot be combined with --message or --date")
		}
		status, _, data, err := c.requestRaw(ctx, "DELETE", endpoint, "application/json", nil)
		if err != nil {
			return err
		}
		if status < 200 || status >= 300 {
			return fmt.Errorf("Engine HTTP %d: %s", status, redact(string(data), c.key))
		}
		if jsonOut {
			var raw any
			if json.Unmarshal(data, &raw) == nil {
				return encodeJSON(out, raw)
			}
			_, err = out.Write(data)
			return err
		}
		fmt.Fprintf(out, "Removed deprecation notice from %q.\n", name)
		return nil
	}

	msg := strings.TrimSpace(message)
	if msg == "" {
		return fmt.Errorf("--message is required (or pass --remove to clear deprecation)")
	}
	payload := map[string]any{"message": msg}
	if d := strings.TrimSpace(date); d != "" {
		payload["date"] = d
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	status, _, data, err := c.requestRaw(ctx, "PUT", endpoint, "application/json", body)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("Engine HTTP %d: %s", status, redact(string(data), c.key))
	}
	if jsonOut {
		var raw any
		if json.Unmarshal(data, &raw) == nil {
			return encodeJSON(out, raw)
		}
		_, err = out.Write(data)
		return err
	}
	if d := strings.TrimSpace(date); d != "" {
		fmt.Fprintf(out, "Deprecated %q (%s): %s\n", name, d, msg)
	} else {
		fmt.Fprintf(out, "Deprecated %q: %s\n", name, msg)
	}
	return nil
}

func (c client) ruleDelete(ctx context.Context, name string, version int, yes, jsonOut bool, in io.Reader, out io.Writer) error {
	rulebookID, err := c.rulebookIDByName(ctx, name)
	if err != nil {
		return err
	}
	if rulebookID == "" {
		return fmt.Errorf("rulebook %q not found", name)
	}
	if !yes {
		if jsonOut {
			return errors.New("add --yes to confirm deletion when using --json")
		}
		targetDesc := fmt.Sprintf("rulebook %q", name)
		if version > 0 {
			targetDesc = fmt.Sprintf("rulebook %q v%d", name, version)
		}
		fmt.Fprintf(out, "Delete %s? [y/N]: ", targetDesc)
		line, _ := bufio.NewReader(in).ReadString('\n')
		ans := strings.ToLower(strings.TrimSpace(line))
		if ans != "y" && ans != "yes" {
			return errors.New("delete cancelled")
		}
	}

	path := "/v1/rulebooks/" + url.PathEscape(rulebookID)
	if version > 0 {
		path += fmt.Sprintf("/versions/%d", version)
	}
	status, _, data, err := c.requestRaw(ctx, "DELETE", path, "application/json", nil)
	if err != nil {
		return err
	}
	if status == 409 {
		if msg, ok := formatRulebookHasImportersError(data); ok {
			return errors.New(msg)
		}
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("Engine HTTP %d: %s", status, redact(string(data), c.key))
	}
	if jsonOut {
		var raw any
		if json.Unmarshal(data, &raw) == nil {
			return encodeJSON(out, raw)
		}
		_, err = out.Write(data)
		return err
	}
	if version > 0 {
		fmt.Fprintf(out, "Deleted %q v%d.\n", name, version)
	} else {
		fmt.Fprintf(out, "Deleted %q.\n", name)
	}
	return nil
}

func discoverLocalOverrides(rootFile string, directImports []rulebookImportSpec) (map[string]map[string]string, error) {
	if len(directImports) == 0 {
		return nil, nil
	}
	searchDirs := []string{filepath.Dir(rootFile)}
	if defaultRulebooksDir != filepath.Dir(rootFile) {
		searchDirs = append(searchDirs, defaultRulebooksDir)
	}
	overrides := map[string]map[string]string{}
	queue := append([]rulebookImportSpec(nil), directImports...)
	visited := map[string]bool{}

	for len(queue) > 0 {
		imp := queue[0]
		queue = queue[1:]
		if visited[imp.Name] {
			continue
		}
		visited[imp.Name] = true
		var foundPath string
		for _, dir := range searchDirs {
			candidate := filepath.Join(dir, imp.Name+".rulebook.ts")
			if _, err := os.Stat(candidate); err == nil {
				foundPath = candidate
				break
			}
		}
		if foundPath == "" {
			continue
		}
		comp, err := compileRulebookFile(foundPath)
		if err != nil {
			return nil, fmt.Errorf("compile local imported rulebook %q: %w", imp.Name, err)
		}
		overrides[imp.Name] = map[string]string{"compiled": comp.Compiled}
		queue = append(queue, comp.Imports...)
	}
	if len(overrides) == 0 {
		return nil, nil
	}
	return overrides, nil
}

func parseVersionRef(raw string) (string, int, error) {
	name, verStr, ok := strings.Cut(raw, "@")
	if !ok || strings.TrimSpace(name) == "" {
		return "", 0, fmt.Errorf("invalid version reference %q (expected name@version, e.g. refunds@3)", raw)
	}
	verStr = strings.TrimPrefix(strings.TrimSpace(verStr), "v")
	ver, err := strconv.Atoi(verStr)
	if err != nil || ver <= 0 {
		return "", 0, fmt.Errorf("invalid version in %q (must be a positive integer)", raw)
	}
	return strings.TrimSpace(name), ver, nil
}

func parseSinceFlag(raw string, now time.Time) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t, nil
	}
	if strings.HasSuffix(raw, "d") {
		days, err := strconv.Atoi(strings.TrimSuffix(raw, "d"))
		if err == nil && days > 0 {
			return now.Add(-time.Duration(days) * 24 * time.Hour), nil
		}
	}
	if strings.HasSuffix(raw, "w") {
		weeks, err := strconv.Atoi(strings.TrimSuffix(raw, "w"))
		if err == nil && weeks > 0 {
			return now.Add(-time.Duration(weeks) * 7 * 24 * time.Hour), nil
		}
	}
	if d, err := time.ParseDuration(raw); err == nil && d > 0 {
		return now.Add(-d), nil
	}
	return time.Time{}, fmt.Errorf("invalid --since %q (expected e.g. 7d, 24h, or RFC3339 timestamp)", raw)
}

var reFailOn = regexp.MustCompile(`^\s*([a-z-]+)\s*(>=|<=|>|<|==)\s*([0-9]+)\s*$`)

func evaluateSyncFailOn(expr string, resp rulebookSyncRespDTO) (bool, string, error) {
	trimmed := strings.TrimSpace(expr)
	if trimmed == "deprecated-imports" {
		if n := len(resp.DeprecatedImports); n > 0 {
			return true, fmt.Sprintf("sync failed --fail-on deprecated-imports (%d deprecated import(s))", n), nil
		}
		return false, "", nil
	}
	m := reFailOn.FindStringSubmatch(trimmed)
	if len(m) != 4 || m[1] != "deprecated-imports" {
		return false, "", fmt.Errorf("invalid --fail-on %q for rule sync (use deprecated-imports)", expr)
	}
	threshold, _ := strconv.Atoi(m[3])
	actual := len(resp.DeprecatedImports)
	if compareThreshold(actual, m[2], threshold) {
		return true, fmt.Sprintf("sync failed threshold %s (actual: %d)", expr, actual), nil
	}
	return false, "", nil
}

func compareThreshold(actual int, op string, threshold int) bool {
	switch op {
	case ">":
		return actual > threshold
	case ">=":
		return actual >= threshold
	case "<":
		return actual < threshold
	case "<=":
		return actual <= threshold
	case "==":
		return actual == threshold
	default:
		return false
	}
}

func evaluateFailOn(expr string, resp backtestRespDTO) (bool, string, error) {
	trimmed := strings.TrimSpace(expr)
	if trimmed == "deprecated-imports" {
		if n := len(resp.DeprecatedImports); n > 0 {
			return true, fmt.Sprintf("backtest failed --fail-on deprecated-imports (%d deprecated import(s))", n), nil
		}
		return false, "", nil
	}
	m := reFailOn.FindStringSubmatch(trimmed)
	if len(m) != 4 {
		return false, "", fmt.Errorf("invalid --fail-on %q (expected e.g. new-violations>0 or deprecated-imports)", expr)
	}
	metric, op := m[1], m[2]
	threshold, _ := strconv.Atoi(m[3])
	var actual int
	switch metric {
	case "new-violations":
		actual = resp.NewViolations
	case "violations":
		actual = resp.CandidateViolations
	case "would-fail":
		actual = resp.WouldFail
	case "deprecated-imports":
		actual = len(resp.DeprecatedImports)
	default:
		return false, "", fmt.Errorf("unknown --fail-on metric %q (use new-violations, violations, would-fail, or deprecated-imports)", metric)
	}
	if compareThreshold(actual, op, threshold) {
		return true, fmt.Sprintf("backtest failed threshold %s (actual: %d)", expr, actual), nil
	}
	return false, "", nil
}

func detectGitCommit(dir string) string {
	cmd := exec.Command("git", "rev-parse", "HEAD")
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func encodeJSON(out io.Writer, data any) error {
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(data)
}
