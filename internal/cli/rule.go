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

type rulebookTranslationDTO struct {
	Requirement    string   `json:"requirement"`
	Implementation string   `json:"implementation"`
	Rules          []string `json:"rules,omitempty"`
}

type rulebookExceptionDTO struct {
	Scope      string `json:"scope"`
	Reason     string `json:"reason"`
	ApprovedBy string `json:"approvedBy,omitempty"`
	ApprovedAt string `json:"approvedAt,omitempty"`
}

type rulebookProcessSummaryDTO struct {
	Summary      string                   `json:"summary"`
	SourceLabel  string                   `json:"sourceLabel,omitempty"`
	Translations []rulebookTranslationDTO `json:"translations,omitempty"`
	Assumptions  []string                 `json:"assumptions,omitempty"`
	Exceptions   []rulebookExceptionDTO   `json:"exceptions,omitempty"`
	UpdatedAt    string                   `json:"updatedAt,omitempty"`
	UpdatedBy    string                   `json:"updatedBy,omitempty"`
}

type rulebookRulebookDTO struct {
	ID             string                     `json:"id"`
	Name           string                     `json:"name"`
	LatestVersion  int                        `json:"latestVersion"`
	LiveVersion    *int                       `json:"liveVersion,omitempty"`
	ProcessSummary *rulebookProcessSummaryDTO `json:"processSummary,omitempty"`
}

type rulebookVersionDTO struct {
	ID             string                     `json:"id"`
	Version        int                        `json:"version"`
	Source         string                     `json:"source,omitempty"`
	SourceFormat   string                     `json:"sourceFormat"`
	Content        string                     `json:"content,omitempty"`
	ContentHash    string                     `json:"contentHash"`
	RulebookName   string                     `json:"rulebookName"`
	CreatedBy      string                     `json:"createdBy"`
	Status         string                     `json:"status"`
	Origin         string                     `json:"origin"`
	GitCommit      *string                    `json:"gitCommit,omitempty"`
	Imports        []rulebookImportSpec       `json:"imports,omitempty"`
	ProcessSummary *rulebookProcessSummaryDTO `json:"processSummary,omitempty"`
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

type backtestSideSummaryDTO struct {
	Matched             int      `json:"matched"`
	Evaluated           int      `json:"evaluated"`
	Incomplete          int      `json:"incomplete"`
	Errored             int      `json:"errored"`
	Truncated           bool     `json:"truncated"`
	UnsupportedTriggers []string `json:"unsupportedTriggers,omitempty"`
	MissingEvidence     []string `json:"missingEvidence,omitempty"`
}

type backtestRespDTO struct {
	Rulebook            string                       `json:"rulebook"`
	ResolvedRulebook    string                       `json:"resolvedRulebook,omitempty"`
	BaselineVersion     *int                         `json:"baselineVersion,omitempty"`
	OverridesUsed       []string                     `json:"overridesUsed,omitempty"`
	ThreadsMatched      int                          `json:"threadsMatched"`
	ThreadsEvaluated    int                          `json:"threadsEvaluated"`
	Truncated           bool                         `json:"truncated"`
	WouldPass           int                          `json:"wouldPass"`
	WouldFail           int                          `json:"wouldFail"`
	BaselineViolations  int                          `json:"baselineViolations"`
	CandidateViolations int                          `json:"candidateViolations"`
	NewViolations       int                          `json:"newViolations"`
	ResolvedViolations  int                          `json:"resolvedViolations"`
	UnchangedViolations int                          `json:"unchangedViolations"`
	Candidate           backtestSideSummaryDTO       `json:"candidate"`
	Baseline            *backtestSideSummaryDTO      `json:"baseline,omitempty"`
	Examples            []backtestExampleDTO         `json:"examples"`
	DeprecatedImports   []deprecatedImportWarningDTO `json:"deprecatedImports,omitempty"`
	Warnings            []string                     `json:"warnings,omitempty"`
}

const ruleHelp = `Threadify rulebook commands

  threadify rule init <name> [--dir threadify/rulebooks] [--json]
  threadify rule setup [--dir .] [--json]
  threadify rule pull [name] [--version N] [--dir threadify/rulebooks] [--force] [--json]
  threadify rule diff [file | name@v1 name@v2] [--against N] [--json]
  threadify rule test <file> [--rulebook NAME] [--ref key=value ...] [--step NAME]
                      [--tag TAG] [--status STATUS] [--since 7d] [--until ISO]
                      [--limit 100] [--against N] [--min-threads N] [--strict]
                      [--mock-decisions <json-file-or-json>] [--redecide]
                      [--fail-on 'new-violations>0' | deprecated-imports] [--json]
  threadify rule sync [file | folder] [--team <slug>] [--publish] [--y] [--force]
                      [--fail-on deprecated-imports] [--json]
  threadify rule share <name> (--private | --teams a,b | --engine) [--yes] [--json]
  threadify rule summary <name> [--summary "..." [--source "..."] | --file <path> | --stdin | --remove] [--json]
  threadify rule deprecate <name> (--message "..." [--date YYYY-MM-DD] | --remove) [--json]
  threadify rule delete <name> [--version N] [--yes] [--json]

rule sync with a folder (default threadify/rulebooks) finds every .rulebook.ts,
shows which rulebooks changed and the versions that would be created, then asks
once. --y (or --yes) skips the question.
rule init creates an empty local scaffold without login and never overwrites a file.
Rule commands automatically install missing editor types when connected.
Use rule setup to refresh them explicitly. Add at least one rule or import before syncing.
`

type ruleCommandFlags struct {
	cf             clientFlags
	jsonOut        bool
	dir            string
	version        int
	against        int
	publish        bool
	yes            bool
	force          bool
	team           string
	privateSharing bool
	teamsFlagSet   bool
	teamsSharing   string
	engineSharing  bool
	depMessage     string
	depDate        string
	depRemove      bool
	summaryText    string
	summarySource  string
	summaryFile    string
	summaryStdin   bool
	rulebook       string
	refs           []string
	step           string
	tag            string
	status         string
	since          string
	until          string
	limit          int
	limitSet       bool
	minThreads     int
	strict         bool
	mockDecisions  string
	redecide       bool
	failOn         []string
	pos            []string
}

func ruleValidAction(action string) bool {
	switch action {
	case "init", "setup", "pull", "diff", "test", "sync", "share", "summary", "deprecate", "delete":
		return true
	default:
		return false
	}
}

func ruleVisitedFlags(f *flag.FlagSet) (teamSet, teamsSet, limitSet bool) {
	f.Visit(func(fl *flag.Flag) {
		switch fl.Name {
		case "team":
			teamSet = true
		case "teams":
			teamsSet = true
		case "limit":
			limitSet = true
		}
	})
	return teamSet, teamsSet, limitSet
}

func ruleParseFlags(action string, args []string, stderr io.Writer) (ruleCommandFlags, bool, error) {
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
	depRemove := f.Bool("remove", false, "remove deprecation notice or process summary")
	summaryText := f.String("summary", "", "plain-English process summary text")
	summarySource := f.String("source", "", "short source label for process summary (e.g. 'Payout runbook')")
	summaryFile := f.String("file", "", "path to JSON file containing a structured process summary (use '-' for stdin)")
	summaryStdin := f.Bool("stdin", false, "read structured process summary JSON from stdin")
	rulebook := f.String("rulebook", "", "filter threads by rulebook name")
	var refs stringSliceFlag
	f.Var(&refs, "ref", "filter threads by key=value ref (repeatable)")
	step := f.String("step", "", "filter threads containing this step")
	tag := f.String("tag", "", "filter threads with this tag")
	status := f.String("status", "", "filter threads by status (completed|failed|cancelled|active)")
	since := f.String("since", "", "filter threads created since relative duration (e.g. 7d, 24h) or RFC3339 timestamp")
	until := f.String("until", "", "filter threads created before RFC3339 timestamp")
	limit := f.Int("limit", 100, "maximum threads to evaluate (1-500)")
	minThreads := f.Int("min-threads", 0, "require at least N evaluated threads")
	strict := f.Bool("strict", false, "strict CI mode: fail on empty selection, incomplete evidence, or replay errors")
	mockDecisions := f.String("mock-decisions", "", "mock ctx.decide responses JSON file path or JSON map")
	redecide := f.Bool("redecide", false, "invoke the live decision model (capped per backtest) for unrecorded decisions")
	var failOns stringSliceFlag
	f.Var(&failOns, "fail-on", "exit nonzero when threshold is exceeded (repeatable, e.g. 'new-violations>0', 'deprecated-imports')")
	f.Usage = func() { fmt.Fprint(stderr, ruleHelp) }

	// Reorder positional arguments after flags so both `rule sync file.ts --publish`
	// and `rule sync --publish file.ts` parse cleanly with Go's flag package.
	reordered, err := reorderRuleFlags(f, args)
	if err != nil {
		return ruleCommandFlags{}, false, err
	}
	if err := f.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return ruleCommandFlags{}, true, nil
		}
		return ruleCommandFlags{}, false, err
	}
	if cf.timeout <= 0 {
		return ruleCommandFlags{}, false, fmt.Errorf("timeout must be positive")
	}
	teamSet, teamsFlagSet, limitSet := ruleVisitedFlags(f)
	if teamSet && action != "sync" {
		return ruleCommandFlags{}, false, fmt.Errorf("--team is only supported by `threadify rule sync`")
	}
	return ruleCommandFlags{
		cf:             cf,
		jsonOut:        *jsonOut,
		dir:            *dir,
		version:        *version,
		against:        *against,
		publish:        *publish,
		yes:            *yes || *yesShort,
		force:          *force,
		team:           *team,
		privateSharing: *privateSharing,
		teamsFlagSet:   teamsFlagSet,
		teamsSharing:   *teamsSharing,
		engineSharing:  *engineSharing,
		depMessage:     *depMessage,
		depDate:        *depDate,
		depRemove:      *depRemove,
		summaryText:    *summaryText,
		summarySource:  *summarySource,
		summaryFile:    *summaryFile,
		summaryStdin:   *summaryStdin,
		rulebook:       *rulebook,
		refs:           refs,
		step:           *step,
		tag:            *tag,
		status:         *status,
		since:          *since,
		until:          *until,
		limit:          *limit,
		limitSet:       limitSet,
		minThreads:     *minThreads,
		strict:         *strict,
		mockDecisions:  *mockDecisions,
		redecide:       *redecide,
		failOn:         failOns,
		pos:            f.Args(),
	}, false, nil
}

func ruleRunInit(ctx context.Context, opts ruleCommandFlags, out, stderr io.Writer) error {
	if len(opts.pos) != 1 {
		return fmt.Errorf("rule init requires a name, for example: threadify rule init checkout")
	}
	targetDir := defaultDir(opts.dir, defaultRulebooksDir)
	if err := ruleInit(opts.pos[0], targetDir, opts.jsonOut, out); err != nil {
		return err
	}
	// Scaffolding remains usable before login or with an unavailable Engine.
	var connected *client
	if c, err := resolveClient(opts.cf); err == nil {
		connected = &c
	}
	autoRuleSetup(ctx, connected, targetDir, stderr)
	return nil
}

func (c client) ruleRunPullAction(ctx context.Context, opts ruleCommandFlags, out, stderr io.Writer) error {
	targetDir := defaultDir(opts.dir, defaultRulebooksDir)
	name := ""
	if len(opts.pos) > 0 {
		name = opts.pos[0]
	}
	if len(opts.pos) > 1 {
		return fmt.Errorf("rule pull accepts at most one rulebook name")
	}
	autoRuleSetup(ctx, &c, targetDir, stderr)
	return c.rulePull(ctx, name, opts.version, targetDir, opts.force, opts.jsonOut, out)
}

func (c client) ruleRunDiffAction(ctx context.Context, opts ruleCommandFlags, out, stderr io.Writer) error {
	if len(opts.pos) == 1 {
		autoRuleSetup(ctx, &c, filepath.Dir(opts.pos[0]), stderr)
	} else if len(opts.pos) == 2 {
		autoRuleSetup(ctx, &c, ".", stderr)
	}
	return c.ruleDiff(ctx, opts.pos, opts.against, opts.jsonOut, out)
}

func (c client) ruleRunTestAction(ctx context.Context, opts ruleCommandFlags, out, stderr io.Writer) error {
	if len(opts.pos) != 1 {
		return fmt.Errorf("rule test requires a .rulebook.ts file path")
	}
	autoRuleSetup(ctx, &c, filepath.Dir(opts.pos[0]), stderr)
	warnUnknownTriggeredJobs(ctx, &c, opts.pos[0], opts.jsonOut, stderr)
	return c.ruleTest(ctx, opts.pos[0], ruleTestOpts{
		Rulebook:      opts.rulebook,
		Refs:          opts.refs,
		Step:          opts.step,
		Tag:           opts.tag,
		Status:        opts.status,
		Since:         opts.since,
		Until:         opts.until,
		Limit:         opts.limit,
		LimitSet:      opts.limitSet,
		Against:       opts.against,
		MinThreads:    opts.minThreads,
		Strict:        opts.strict,
		MockDecisions: opts.mockDecisions,
		Redecide:      opts.redecide,
		FailOn:        opts.failOn,
		JSONOut:       opts.jsonOut,
	}, out)
}

func (c client) ruleRunSyncAction(ctx context.Context, opts ruleCommandFlags, in io.Reader, out, stderr io.Writer) error {
	if len(opts.pos) > 1 {
		return fmt.Errorf("rule sync takes one .rulebook.ts file or a folder of rulebooks")
	}
	target := defaultRulebooksDir
	if len(opts.pos) == 1 {
		target = opts.pos[0]
	}
	if isDir(target) {
		autoRuleSetup(ctx, &c, target, stderr)
		return c.ruleSyncFolder(ctx, target, opts.publish, opts.yes, opts.force, opts.jsonOut, opts.team, opts.failOn, in, out)
	}
	autoRuleSetup(ctx, &c, filepath.Dir(target), stderr)
	warnUnknownTriggeredJobs(ctx, &c, target, opts.jsonOut, stderr)
	return c.ruleSync(ctx, target, opts.publish, opts.yes, opts.force, opts.jsonOut, opts.team, opts.failOn, in, out)
}

func (c client) ruleRunShareAction(ctx context.Context, opts ruleCommandFlags, in io.Reader, out io.Writer) error {
	if len(opts.pos) != 1 {
		return fmt.Errorf("usage: threadify rule share <name> (--private | --teams a,b | --engine) [--yes] [--json]")
	}
	return c.ruleShare(ctx, opts.pos[0], opts.privateSharing, opts.teamsFlagSet, opts.teamsSharing, opts.engineSharing, opts.yes, opts.jsonOut, in, out)
}

func (c client) ruleRunDeprecateAction(ctx context.Context, opts ruleCommandFlags, out io.Writer) error {
	if len(opts.pos) != 1 {
		return fmt.Errorf("usage: threadify rule deprecate <name> (--message \"...\" [--date YYYY-MM-DD] | --remove) [--json]")
	}
	return c.ruleDeprecate(ctx, opts.pos[0], opts.depMessage, opts.depDate, opts.depRemove, opts.jsonOut, out)
}

func (c client) ruleRunDeleteAction(ctx context.Context, opts ruleCommandFlags, in io.Reader, out io.Writer) error {
	if len(opts.pos) != 1 {
		return fmt.Errorf("usage: threadify rule delete <name> [--version N] [--yes] [--json]")
	}
	return c.ruleDelete(ctx, opts.pos[0], opts.version, opts.yes, opts.jsonOut, in, out)
}

func (c client) ruleDispatchAction(ctx context.Context, action string, opts ruleCommandFlags, in io.Reader, out, stderr io.Writer) error {
	switch action {
	case "setup":
		return c.ruleSetup(ctx, defaultDir(opts.dir, "."), opts.jsonOut, out)
	case "pull":
		return c.ruleRunPullAction(ctx, opts, out, stderr)
	case "diff":
		return c.ruleRunDiffAction(ctx, opts, out, stderr)
	case "test":
		return c.ruleRunTestAction(ctx, opts, out, stderr)
	case "sync":
		return c.ruleRunSyncAction(ctx, opts, in, out, stderr)
	case "share":
		return c.ruleRunShareAction(ctx, opts, in, out)
	case "summary":
		return c.ruleRunSummaryAction(ctx, opts, in, out)
	case "deprecate":
		return c.ruleRunDeprecateAction(ctx, opts, out)
	case "delete":
		return c.ruleRunDeleteAction(ctx, opts, in, out)
	default:
		return fmt.Errorf("unknown rule subcommand %q; run `threadify rule help`", action)
	}
}

// runRuleCommand executes `threadify rule <action> ...`.
func runRuleCommand(ctx context.Context, action string, args []string, in io.Reader, out, stderr io.Writer) error {
	if isHelpAction(action) {
		return writeWrappedHelp(out, ruleHelp)
	}
	if !ruleValidAction(action) {
		return fmt.Errorf("unknown rule subcommand %q; run `threadify rule help`", action)
	}
	opts, shownHelp, err := ruleParseFlags(action, args, stderr)
	if err != nil {
		return err
	}
	if shownHelp {
		return nil
	}
	if action == "init" {
		return ruleRunInit(ctx, opts, out, stderr)
	}
	c, err := resolveClient(opts.cf)
	if err != nil {
		return err
	}
	return c.ruleDispatchAction(ctx, action, opts, in, out, stderr)
}

func ruleIsBoolFlag(fl *flag.Flag) bool {
	bf, ok := fl.Value.(interface{ IsBoolFlag() bool })
	return ok && bf.IsBoolFlag()
}

func ruleFlagTakesValue(f *flag.FlagSet, token string) bool {
	if len(token) < 2 || token[0] != '-' {
		return false
	}
	raw := strings.TrimPrefix(token[1:], "-")
	if raw == "" || strings.ContainsAny(raw[:1], "-=") {
		return false
	}
	name, _, hasEq := strings.Cut(raw, "=")
	if hasEq || name == "h" || name == "help" {
		return false
	}
	fl := f.Lookup(name)
	return fl != nil && !ruleIsBoolFlag(fl)
}

// reorderRuleFlags moves flag tokens ahead of positional arguments so users can
// write `threadify rule sync refunds.rulebook.ts --publish` naturally.
func reorderRuleFlags(f *flag.FlagSet, args []string) ([]string, error) {
	var flagsPart, posPart []string
	hasDashDash := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			hasDashDash = true
			posPart = append(posPart, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "-") || len(a) <= 1 {
			posPart = append(posPart, a)
			continue
		}
		flagsPart = append(flagsPart, a)
		if !ruleFlagTakesValue(f, a) {
			continue
		}
		if i+1 >= len(args) {
			return nil, fmt.Errorf("flag needs an argument: %s", a)
		}
		flagsPart = append(flagsPart, args[i+1])
		i++
	}
	if len(posPart) > 0 || hasDashDash {
		flagsPart = append(flagsPart, "--")
		flagsPart = append(flagsPart, posPart...)
	}
	return flagsPart, nil
}

type rulePulledItem struct {
	Name    string `json:"name"`
	Version int    `json:"version"`
	Status  string `json:"status"`
	File    string `json:"file"`
}

func (c client) ruleResolvePullNames(ctx context.Context, name string) ([]string, error) {
	if name != "" {
		return []string{name}, nil
	}
	return c.rulebookNames(ctx)
}

func ruleCheckLocalPullConflict(target, remoteSource string, force bool, lock rulebookLockFile, name string) error {
	if force {
		return nil
	}
	existingBytes, err := os.ReadFile(target)
	if err != nil {
		return nil
	}
	prev, ok := lock.Rulebooks[name]
	if ok && hashText(string(existingBytes)) != prev.ContentHash && string(existingBytes) != remoteSource {
		return fmt.Errorf("%s has local uncommitted edits; commit/stash or pass --force to overwrite", target)
	}
	return nil
}

func (c client) rulePullOne(ctx context.Context, n string, version int, dir string, force bool, lock *rulebookLockFile) (rulePulledItem, error) {
	detail, err := c.fetchRulebookVersion(ctx, n, version, "")
	if err != nil {
		return rulePulledItem{}, err
	}
	target, err := safePullTarget(dir, detail.Rulebook.Name, ".rulebook.ts")
	if err != nil {
		return rulePulledItem{}, err
	}
	source := detail.Version.Source
	if !strings.HasSuffix(source, "\n") {
		source += "\n"
	}
	if err := ruleCheckLocalPullConflict(target, source, force, *lock, detail.Rulebook.Name); err != nil {
		return rulePulledItem{}, err
	}
	if err := os.WriteFile(target, []byte(source), 0644); err != nil {
		return rulePulledItem{}, err
	}
	lock.Rulebooks[detail.Rulebook.Name] = rulebookLockEntry{
		Name:        detail.Rulebook.Name,
		File:        target,
		BaseVersion: detail.Version.Version,
		ContentHash: hashText(source),
		SyncedAt:    time.Now().UTC(),
	}
	return rulePulledItem{
		Name:    detail.Rulebook.Name,
		Version: detail.Version.Version,
		Status:  detail.Version.Status,
		File:    target,
	}, nil
}

func rulePrintPulled(out io.Writer, pulled []rulePulledItem, jsonOut bool) error {
	if jsonOut {
		return encodeJSON(out, map[string]any{"pulled": pulled})
	}
	if len(pulled) == 0 {
		fmt.Fprintln(out, "No rulebooks found.")
		return nil
	}
	for _, p := range pulled {
		fmt.Fprintf(out, "Pulled %s v%d (%s) to %s\n", p.Name, p.Version, p.Status, relPath(p.File))
	}
	return nil
}

func (c client) rulePull(ctx context.Context, name string, version int, dir string, force, jsonOut bool, out io.Writer) error {
	lock, err := readRulebookLock(rulebookLockPath)
	if err != nil {
		return err
	}
	names, err := c.ruleResolvePullNames(ctx, name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	var pulled []rulePulledItem
	for _, n := range names {
		item, err := c.rulePullOne(ctx, n, version, dir, force, &lock)
		if err != nil {
			if len(pulled) > 0 {
				_ = writeRulebookLock(rulebookLockPath, lock)
			}
			return err
		}
		pulled = append(pulled, item)
	}
	if err := writeRulebookLock(rulebookLockPath, lock); err != nil {
		return err
	}
	return rulePrintPulled(out, pulled, jsonOut)
}

func (c client) ruleLoadVersionDiffPair(ctx context.Context, refA, refB string) (diffPair, error) {
	nameA, verA, err := parseVersionRef(refA)
	if err != nil {
		return diffPair{}, err
	}
	nameB, verB, err := parseVersionRef(refB)
	if err != nil {
		return diffPair{}, err
	}
	detA, err := c.fetchRulebookVersion(ctx, nameA, verA, "")
	if err != nil {
		return diffPair{}, err
	}
	detB, err := c.fetchRulebookVersion(ctx, nameB, verB, "")
	if err != nil {
		return diffPair{}, err
	}
	return diffPair{
		aLabel:  fmt.Sprintf("%s@v%d (%s)", detA.Rulebook.Name, detA.Version.Version, detA.Version.Status),
		bLabel:  fmt.Sprintf("%s@v%d (%s)", detB.Rulebook.Name, detB.Version.Version, detB.Version.Status),
		aSource: detA.Version.Source,
		bSource: detB.Version.Source,
	}, nil
}

func (c client) ruleLoadLocalDiffPair(ctx context.Context, filePath string, against int) (diffPair, error) {
	local, err := compileRulebookFile(filePath)
	if err != nil {
		return diffPair{}, err
	}
	if local.Name == "" {
		return diffPair{}, fmt.Errorf("could not determine rulebook name from %s", filePath)
	}
	remote, err := diffBase(ctx, local.Name, against, c.fetchRulebookVersion)
	if err != nil {
		return diffPair{}, err
	}
	pair := diffPair{
		aLabel:  fmt.Sprintf("%s (not on Engine)", local.Name),
		bLabel:  filePath + " (local)",
		bSource: local.Source,
	}
	if remote != nil {
		pair.aLabel = fmt.Sprintf("%s@v%d (%s)", remote.Rulebook.Name, remote.Version.Version, remote.Version.Status)
		pair.aSource = remote.Version.Source
	}
	return pair, nil
}

func rulePrintDiffSummary(out io.Writer, summary ruleDiffSummary) {
	rows := []struct {
		prefix string
		items  []string
	}{
		{"Rules added:     ", summary.RulesAdded},
		{"Rules removed:   ", summary.RulesRemoved},
		{"Imports added:   ", summary.ImportsAdded},
		{"Imports removed: ", summary.ImportsRemoved},
		{"Imports changed: ", summary.ImportsChanged},
	}
	for _, row := range rows {
		if len(row.items) > 0 {
			fmt.Fprintf(out, "%s%s\n", row.prefix, strings.Join(row.items, ", "))
		}
	}
}

func (c client) ruleDiff(ctx context.Context, pos []string, against int, jsonOut bool, out io.Writer) error {
	if len(pos) == 0 || len(pos) > 2 {
		return fmt.Errorf("usage: threadify rule diff <file> [--against N]  OR  threadify rule diff <name@v1> <name@v2>")
	}

	var pair diffPair
	var err error
	if len(pos) == 2 {
		pair, err = c.ruleLoadVersionDiffPair(ctx, pos[0], pos[1])
	} else {
		pair, err = c.ruleLoadLocalDiffPair(ctx, pos[0], against)
	}
	if err != nil {
		return err
	}

	summary := summarizeRuleDiff(pair.aSource, pair.bSource)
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
	rulePrintDiffSummary(out, summary)
	fmt.Fprint(out, diffText)
	return nil
}

type ruleTestOpts struct {
	Rulebook      string
	Refs          []string
	Step          string
	Tag           string
	Status        string
	Since         string
	Until         string
	Limit         int
	LimitSet      bool
	Against       int
	MinThreads    int
	Strict        bool
	MockDecisions string
	Redecide      bool
	FailOn        []string
	JSONOut       bool
}

type ruleRefFilter struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

func ruleParseTestRefs(refs []string) ([]ruleRefFilter, error) {
	var parsed []ruleRefFilter
	for _, r := range refs {
		k, v, ok := strings.Cut(r, "=")
		if !ok || strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" {
			return nil, fmt.Errorf("invalid --ref %q (expected key=value)", r)
		}
		parsed = append(parsed, ruleRefFilter{Key: strings.TrimSpace(k), Value: strings.TrimSpace(v)})
	}
	return parsed, nil
}

func ruleClampTestLimit(limit int) int {
	if limit <= 0 {
		return 100
	}
	if limit > 500 {
		return 500
	}
	return limit
}

func ruleBuildTestSelectors(opts ruleTestOpts) (map[string]any, error) {
	parsedRefs, err := ruleParseTestRefs(opts.Refs)
	if err != nil {
		return nil, err
	}
	selectors := map[string]any{
		"rulebook": opts.Rulebook,
		"refs":     parsedRefs,
		"step":     opts.Step,
		"tag":      opts.Tag,
		"status":   opts.Status,
		"limit":    ruleClampTestLimit(opts.Limit),
	}
	if opts.Since != "" {
		t, err := parseSinceFlag(opts.Since, time.Now().UTC())
		if err != nil {
			return nil, err
		}
		selectors["since"] = t.Format(time.RFC3339)
	}
	if opts.Until != "" {
		t, err := time.Parse(time.RFC3339, opts.Until)
		if err != nil {
			return nil, fmt.Errorf("invalid --until %q (expected RFC3339 timestamp)", opts.Until)
		}
		selectors["until"] = t.Format(time.RFC3339)
	}
	return selectors, nil
}

func ruleFormatOverridesList(overrides map[string]map[string]string) []map[string]any {
	names := make([]string, 0, len(overrides))
	for name := range overrides {
		names = append(names, name)
	}
	sort.Strings(names)
	list := make([]map[string]any, 0, len(names))
	for _, name := range names {
		list = append(list, map[string]any{"name": name, "compiled": overrides[name]["compiled"]})
	}
	return list
}

func rulePrintSideCompleteness(out io.Writer, label string, s backtestSideSummaryDTO) {
	if s.Incomplete == 0 && s.Errored == 0 && !s.Truncated && len(s.UnsupportedTriggers) == 0 {
		return
	}
	var parts []string
	if s.Truncated {
		parts = append(parts, fmt.Sprintf("truncated (%d/%d evaluated)", s.Evaluated, s.Matched))
	}
	if s.Incomplete > 0 {
		msg := fmt.Sprintf("%d incomplete", s.Incomplete)
		if len(s.MissingEvidence) > 0 {
			msg += " (" + strings.Join(s.MissingEvidence, ", ") + ")"
		}
		parts = append(parts, msg)
	}
	if s.Errored > 0 {
		parts = append(parts, fmt.Sprintf("%d errored", s.Errored))
	}
	if len(s.UnsupportedTriggers) > 0 {
		parts = append(parts, "unsupported triggers: "+strings.Join(s.UnsupportedTriggers, ", "))
	}
	fmt.Fprintf(out, "  %s completeness: %s\n", label, strings.Join(parts, "; "))
}

func rulePrintBacktestBaseline(out io.Writer, resp backtestRespDTO) {
	if resp.BaselineVersion == nil {
		fmt.Fprintf(out, "  No live version to compare with: %s in total\n", countOf(resp.CandidateViolations, "violation"))
		return
	}
	if resp.NewViolations == 0 && resp.ResolvedViolations == 0 {
		fmt.Fprintf(out, "  Same as v%d: no new or resolved violations (%d unchanged)\n",
			*resp.BaselineVersion, resp.UnchangedViolations)
		return
	}
	fmt.Fprintf(out, "  Against v%d: %d new, %d resolved, %d unchanged violations\n",
		*resp.BaselineVersion, resp.NewViolations, resp.ResolvedViolations, resp.UnchangedViolations)
}

func rulePrintBacktestSummary(out io.Writer, resp backtestRespDTO) {
	matched := max(resp.ThreadsMatched, resp.ThreadsEvaluated)
	if resp.ThreadsEvaluated == 0 && matched == 0 {
		fmt.Fprintf(out, "%s: no threads matched, nothing to backtest\n", resp.Rulebook)
	} else {
		fmt.Fprintf(out, "%s: %d of %s would pass, %d would fail\n",
			resp.Rulebook, resp.WouldPass, countOf(resp.ThreadsEvaluated, "thread"), resp.WouldFail)
		if resp.Truncated {
			fmt.Fprintf(out, "  Selection: %d of %d matching threads evaluated (truncated; pass --limit to adjust)\n",
				resp.ThreadsEvaluated, matched)
		} else if resp.ResolvedRulebook != "" {
			fmt.Fprintf(out, "  Selection: rulebook=%s (%d matched, %d evaluated)\n",
				resp.ResolvedRulebook, matched, resp.ThreadsEvaluated)
		}
	}
	rulePrintBacktestBaseline(out, resp)
	rulePrintSideCompleteness(out, "Candidate", resp.Candidate)
	if resp.Baseline != nil {
		rulePrintSideCompleteness(out, "Baseline", *resp.Baseline)
	}
	if len(resp.OverridesUsed) > 0 {
		fmt.Fprintf(out, "  Using local imports: %s\n", strings.Join(resp.OverridesUsed, ", "))
	}
	for _, w := range resp.Warnings {
		fmt.Fprintf(out, "Warning: %s\n", w)
	}
}

func rulePrintBacktestExamples(out io.Writer, examples []backtestExampleDTO) {
	changed := 0
	for _, ex := range examples {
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

func validateTestOptsUpfront(opts ruleTestOpts) error {
	if opts.Against < 0 {
		return fmt.Errorf("--against must be a positive version integer")
	}
	if opts.MinThreads < 0 {
		return fmt.Errorf("--min-threads cannot be negative")
	}
	if opts.LimitSet && (opts.Limit < 1 || opts.Limit > 500) {
		return fmt.Errorf("--limit must be between 1 and 500")
	}
	for _, expr := range opts.FailOn {
		if _, _, err := evaluateFailOn(expr, backtestRespDTO{}); err != nil {
			return err
		}
	}
	return nil
}

func appendStrictSideFailures(dst []string, sideName string, s backtestSideSummaryDTO) []string {
	if s.Errored > 0 {
		dst = append(dst, fmt.Sprintf("strict CI failed: %d %s thread(s) had replay errors", s.Errored, sideName))
	}
	if s.Incomplete > 0 {
		dst = append(dst, fmt.Sprintf("strict CI failed: %d %s thread(s) had incomplete evidence (%s)", s.Incomplete, sideName, strings.Join(s.MissingEvidence, ", ")))
	}
	if len(s.UnsupportedTriggers) > 0 {
		dst = append(dst, fmt.Sprintf("strict CI failed: unsupported %s triggers (%s)", sideName, strings.Join(s.UnsupportedTriggers, ", ")))
	}
	return dst
}

func appendMinThreadsFailure(dst []string, minThreads int, resp backtestRespDTO) []string {
	if minThreads <= 0 || resp.ThreadsEvaluated >= minThreads {
		return dst
	}
	if max(resp.ThreadsMatched, resp.ThreadsEvaluated) == 0 {
		return append(dst, fmt.Sprintf("backtest failed: no matching threads found (required at least %d)", minThreads))
	}
	return append(dst, fmt.Sprintf("backtest failed: evaluated %d thread(s), fewer than required minimum %d", resp.ThreadsEvaluated, minThreads))
}

func ruleCheckTestConditions(opts ruleTestOpts, resp backtestRespDTO) error {
	minThreads := opts.MinThreads
	if opts.Strict && minThreads < 1 {
		minThreads = 1
	}
	failures := appendMinThreadsFailure(nil, minThreads, resp)
	if opts.Strict {
		failures = appendStrictSideFailures(failures, "candidate", resp.Candidate)
		if resp.Baseline != nil {
			failures = appendStrictSideFailures(failures, "baseline", *resp.Baseline)
		}
	}
	for _, expr := range opts.FailOn {
		tripped, msg, err := evaluateFailOn(expr, resp)
		if err != nil {
			return err
		}
		if tripped {
			failures = append(failures, msg)
		}
	}
	if len(failures) > 0 {
		return errors.New(strings.Join(failures, "\n"))
	}
	return nil
}

func ruleBuildBacktestInput(compiled compiledRulebook, opts ruleTestOpts, overrides map[string]map[string]string) (map[string]any, error) {
	selectors, err := ruleBuildTestSelectors(opts)
	if err != nil {
		return nil, err
	}
	mockDecisions, err := parseJSONFileOrMap(opts.MockDecisions, "--mock-decisions")
	if err != nil {
		return nil, err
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
		input["overrides"] = ruleFormatOverridesList(overrides)
	}
	if len(mockDecisions) > 0 {
		input["mockDecisions"] = mockDecisions
	}
	if opts.Redecide {
		input["redecide"] = true
	}
	return input, nil
}

func (c client) ruleTest(ctx context.Context, filePath string, opts ruleTestOpts, out io.Writer) error {
	if err := validateTestOptsUpfront(opts); err != nil {
		return err
	}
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

	input, err := ruleBuildBacktestInput(compiled, opts, overrides)
	if err != nil {
		return err
	}

	resp, err := c.rulebookTest(ctx, input)
	if err != nil {
		return err
	}
	resp.Warnings = mergeUniqueWarnings(resp.Warnings, compiled.Warnings)

	if opts.JSONOut {
		if err := encodeJSON(out, resp); err != nil {
			return err
		}
	} else {
		rulePrintBacktestSummary(out, resp)
		rulePrintBacktestExamples(out, resp.Examples)
	}
	return ruleCheckTestConditions(opts, resp)
}

func rulePrintReachWarning(out io.Writer, name string, reach rulebookReachDTO) {
	if reach.HiddenImporters > 0 {
		fmt.Fprintf(out, "Publishing %q affects shared importers: %d follow latest, %d pinned, %d hidden in other team(s).\n",
			name, len(reach.FollowingLatest), len(reach.Pinned), reach.HiddenImporters)
	} else {
		fmt.Fprintf(out, "Publishing %q affects shared importers: %d follow latest, %d pinned.\n",
			name, len(reach.FollowingLatest), len(reach.Pinned))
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
}

func ruleReachHasImporters(reach rulebookReachDTO) bool {
	return len(reach.FollowingLatest) > 0 || len(reach.Pinned) > 0 || reach.HiddenImporters > 0
}

func (c client) ruleConfirmPublishReach(ctx context.Context, name string, publish, yes, jsonOut bool, in io.Reader, out io.Writer) error {
	if !publish || yes {
		return nil
	}
	// A rulebook that isn't on the Engine yet has no importers.
	reach, err := c.rulebookReach(ctx, name)
	if err != nil || !ruleReachHasImporters(reach) {
		return nil
	}
	if jsonOut {
		return fmt.Errorf("publishing %q affects shared importers; pass --yes to confirm when using --json", name)
	}
	rulePrintReachWarning(out, name, reach)
	fmt.Fprint(out, "Publish to live? [y/N]: ")
	line, _ := bufio.NewReader(in).ReadString('\n')
	ans := strings.ToLower(strings.TrimSpace(line))
	if ans != "y" && ans != "yes" {
		return fmt.Errorf("publish cancelled")
	}
	return nil
}

func ruleBuildSyncPayload(compiled compiledRulebook, filePath string, lock rulebookLockFile, publish, force bool, team string) ([]byte, error) {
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
	if gitCommit != nil {
		if source := ruleGitSource(filePath, *gitCommit); source != nil {
			payload["provenance"] = map[string]any{"code": []map[string]string{source}}
		}
	}
	if trimmedTeam := strings.TrimSpace(team); trimmedTeam != "" {
		payload["team"] = trimmedTeam
	}
	return json.Marshal(payload)
}

func (c client) ruleHandleSyncConflict(data []byte, compiled compiledRulebook, filePath string, out io.Writer) error {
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

func (c client) ruleDecodeSyncResponse(status int, data []byte, compiled compiledRulebook, filePath string, out io.Writer) (rulebookSyncRespDTO, error) {
	if status == 409 {
		return rulebookSyncRespDTO{}, c.ruleHandleSyncConflict(data, compiled, filePath, out)
	}
	if status < 200 || status >= 300 {
		return rulebookSyncRespDTO{}, fmt.Errorf("Engine HTTP %d: %s", status, redact(string(data), c.key))
	}
	var resp rulebookSyncRespDTO
	if err := json.Unmarshal(data, &resp); err != nil {
		return rulebookSyncRespDTO{}, fmt.Errorf("decode sync response: %w", err)
	}
	return resp, nil
}

func (c client) ruleSendSyncRequest(ctx context.Context, compiled compiledRulebook, filePath string, lock rulebookLockFile, publish, force bool, team string, out io.Writer) (rulebookSyncRespDTO, error) {
	body, err := ruleBuildSyncPayload(compiled, filePath, lock, publish, force, team)
	if err != nil {
		return rulebookSyncRespDTO{}, err
	}
	status, _, data, err := c.requestRaw(ctx, "POST", "/v1/rulebooks/sync", "application/json", body)
	if err != nil {
		return rulebookSyncRespDTO{}, err
	}
	return c.ruleDecodeSyncResponse(status, data, compiled, filePath, out)
}

func rulePrintSyncStatusLine(out io.Writer, onTarget string, resp rulebookSyncRespDTO) {
	switch {
	case resp.Unchanged:
		fmt.Fprintf(out, "%s is up to date%s (v%d, %s)\n", resp.Rulebook.Name, onTarget, resp.Version.Version, resp.Version.Status)
	case resp.Version.Status == "live":
		fmt.Fprintf(out, "Published %s v%d (live)%s\n", resp.Rulebook.Name, resp.Version.Version, onTarget)
	default:
		fmt.Fprintf(out, "Uploaded %s v%d as a %s%s\n", resp.Rulebook.Name, resp.Version.Version, resp.Version.Status, strings.Replace(onTarget, " on ", " to ", 1))
	}
}

func (c client) rulePrintSyncText(out io.Writer, filePath string, resp rulebookSyncRespDTO) {
	target := displayEngineURL(c.base)
	// Folder sync names the Engine once in its preview, so per-file lines don't repeat it.
	onTarget := ""
	if target != "" && !inFolderSync {
		onTarget = " on " + target
	}
	rulePrintSyncStatusLine(out, onTarget, resp)
	if viewURL := rulebookDashboardURL(c.base, resp.Rulebook.Name, resp.Version.Version); viewURL != "" {
		fmt.Fprintf(out, "  Dashboard  %s\n", viewURL)
	}
	if resp.Version.ProcessSummary != nil && !inFolderSync {
		fmt.Fprintf(out, "  Summary    saved\n")
	}
	if !resp.Unchanged && resp.Version.Status != "live" && !inFolderSync {
		nextStep(out, "make it live", "threadify rule sync "+shellArg(relPath(filePath))+" --publish")
	}
	for _, w := range resp.Warnings {
		fmt.Fprintf(out, "Warning: %s\n", w)
	}
}

func (c client) rulePrintSyncResult(out io.Writer, filePath string, resp rulebookSyncRespDTO, jsonOut bool) error {
	if jsonOut {
		// Omit raw TypeScript source and compiled JS bundle from CLI JSON output
		// so sync responses remain concise for scripts and coding agents.
		summary := resp
		summary.Version.Source = ""
		summary.Version.Content = ""
		return encodeJSON(out, summary)
	}
	c.rulePrintSyncText(out, filePath, resp)
	return nil
}

func validateSyncFailOnExprs(failOn []string) error {
	for _, expr := range failOn {
		if _, _, err := evaluateSyncFailOn(expr, rulebookSyncRespDTO{}); err != nil {
			return err
		}
	}
	return nil
}

func ruleCheckSyncFailOn(failOn []string, resp rulebookSyncRespDTO) error {
	var failures []string
	for _, expr := range failOn {
		tripped, msg, err := evaluateSyncFailOn(expr, resp)
		if err != nil {
			return err
		}
		if tripped {
			failures = append(failures, msg)
		}
	}
	if len(failures) > 0 {
		return errors.New(strings.Join(failures, "\n"))
	}
	return nil
}

func (c client) ruleSync(ctx context.Context, filePath string, publish, yes, force, jsonOut bool, team string, failOn []string, in io.Reader, out io.Writer) error {
	if err := validateSyncFailOnExprs(failOn); err != nil {
		return err
	}
	compiled, err := compileRulebookFile(filePath)
	if err != nil {
		return err
	}
	if compiled.Name == "" {
		return fmt.Errorf("could not determine rulebook name from %s", filePath)
	}
	// When publishing, inspect reach first and prompt if other rulebooks import this one.
	if err := c.ruleConfirmPublishReach(ctx, compiled.Name, publish, yes, jsonOut, in, out); err != nil {
		return err
	}
	lock, err := readRulebookLock(rulebookLockPath)
	if err != nil {
		return err
	}
	resp, err := c.ruleSendSyncRequest(ctx, compiled, filePath, lock, publish, force, team, out)
	if err != nil {
		return err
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
	if err := c.rulePrintSyncResult(out, filePath, resp, jsonOut); err != nil {
		return err
	}
	return ruleCheckSyncFailOn(failOn, resp)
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

func ruleImporterTeamLabel(imp rulebookImporterDTO) string {
	if imp.Team != nil {
		if imp.Team.Name != "" {
			return imp.Team.Name
		}
		if imp.Team.Slug != "" {
			return imp.Team.Slug
		}
	}
	for _, candidate := range []string{imp.TeamName, imp.TeamSlug, imp.TeamID} {
		if candidate != "" {
			return candidate
		}
	}
	return ""
}

func formatImporterLine(imp rulebookImporterDTO) string {
	teamLabel := ruleImporterTeamLabel(imp)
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

func ruleWriteRawJSON(out io.Writer, data []byte) error {
	var raw any
	if json.Unmarshal(data, &raw) == nil {
		return encodeJSON(out, raw)
	}
	_, err := out.Write(data)
	return err
}

func ruleParseShareMode(privateMode, teamsMode bool, teamsCSV string, engineMode bool) (string, []string, error) {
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
		return "", nil, fmt.Errorf("specify exactly one of --private, --teams a,b, or --engine")
	}
	return sharing, teamList, nil
}

func ruleConfirmShareImpact(name string, impact []rulebookImporterDTO, yes, jsonOut bool, in io.Reader, out io.Writer) error {
	if len(impact) == 0 || yes {
		return nil
	}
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
	return nil
}

func (c client) rulePutSharing(ctx context.Context, name, sharing string, teamList []string) ([]byte, error) {
	payload := map[string]any{"sharing": sharing}
	if sharing == "teams" {
		payload["teams"] = teamList
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	status, _, data, err := c.requestRaw(ctx, "PUT", "/v1/rulebooks/"+url.PathEscape(name)+"/sharing", "application/json", body)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("Engine HTTP %d: %s", status, redact(string(data), c.key))
	}
	return data, nil
}

func rulePrintSharedTeams(out io.Writer, name string, sharedTeams []string) {
	if len(sharedTeams) == 0 {
		fmt.Fprintf(out, "%s is not shared with any other team (your own team always has it)\n", name)
		return
	}
	teams := make([]string, 0, len(sharedTeams))
	for _, t := range sharedTeams {
		if len(t) == 36 {
			t = shortID(t)
		}
		teams = append(teams, t)
	}
	fmt.Fprintf(out, "Shared %s with %s: %s\n", name, countOf(len(teams), "team"), strings.Join(teams, ", "))
}

func rulePrintShareResult(out io.Writer, name string, data []byte) {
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
		rulePrintSharedTeams(out, name, resp.SharedTeams)
	default:
		fmt.Fprintf(out, "%s is now private to your team\n", name)
	}
	if len(resp.AffectedImporters) > 0 {
		fmt.Fprintf(out, "Affected importers (%d):\n", len(resp.AffectedImporters))
		for _, imp := range resp.AffectedImporters {
			fmt.Fprintf(out, "  - %s\n", formatImporterLine(imp))
		}
	}
}

func (c client) ruleShare(ctx context.Context, name string, privateMode, teamsMode bool, teamsCSV string, engineMode, yes, jsonOut bool, in io.Reader, out io.Writer) error {
	sharing, teamList, err := ruleParseShareMode(privateMode, teamsMode, teamsCSV, engineMode)
	if err != nil {
		return err
	}
	// Check which active importers would lose access before mutating sharing.
	impact, err := c.rulebookSharingImpact(ctx, name, sharing, teamList)
	if err != nil {
		return err
	}
	if err := ruleConfirmShareImpact(name, impact, yes, jsonOut, in, out); err != nil {
		return err
	}
	data, err := c.rulePutSharing(ctx, name, sharing, teamList)
	if err != nil {
		return err
	}
	if jsonOut {
		return ruleWriteRawJSON(out, data)
	}
	rulePrintShareResult(out, name, data)
	return nil
}

func (c client) ruleRemoveDeprecation(ctx context.Context, endpoint, name, message, date string, jsonOut bool, out io.Writer) error {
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
		return ruleWriteRawJSON(out, data)
	}
	fmt.Fprintf(out, "Removed deprecation notice from %q.\n", name)
	return nil
}

func (c client) ruleSetDeprecation(ctx context.Context, endpoint, name, message, date string, jsonOut bool, out io.Writer) error {
	msg := strings.TrimSpace(message)
	if msg == "" {
		return fmt.Errorf("--message is required (or pass --remove to clear deprecation)")
	}
	payload := map[string]any{"message": msg}
	d := strings.TrimSpace(date)
	if d != "" {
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
		return ruleWriteRawJSON(out, data)
	}
	if d != "" {
		fmt.Fprintf(out, "Deprecated %q (%s): %s\n", name, d, msg)
	} else {
		fmt.Fprintf(out, "Deprecated %q: %s\n", name, msg)
	}
	return nil
}

func (c client) ruleDeprecate(ctx context.Context, name, message, date string, remove, jsonOut bool, out io.Writer) error {
	endpoint := "/v1/rulebooks/" + url.PathEscape(name) + "/deprecation"
	if remove {
		return c.ruleRemoveDeprecation(ctx, endpoint, name, message, date, jsonOut, out)
	}
	return c.ruleSetDeprecation(ctx, endpoint, name, message, date, jsonOut, out)
}

func confirmResourceDelete(kind, name string, version int, yes, jsonOut bool, in io.Reader, out io.Writer) error {
	if yes {
		return nil
	}
	if jsonOut {
		return errors.New("add --yes to confirm deletion when using --json")
	}
	targetDesc := fmt.Sprintf("%s %q", kind, name)
	if version > 0 {
		targetDesc = fmt.Sprintf("%s %q v%d", kind, name, version)
	}
	fmt.Fprintf(out, "Delete %s? [y/N]: ", targetDesc)
	line, _ := bufio.NewReader(in).ReadString('\n')
	ans := strings.ToLower(strings.TrimSpace(line))
	if ans != "y" && ans != "yes" {
		return errors.New("delete cancelled")
	}
	return nil
}

func (c client) deleteVersionedResource(
	ctx context.Context,
	kind, basePath, name string,
	version int,
	yes, jsonOut bool,
	in io.Reader,
	out io.Writer,
) error {
	if err := confirmResourceDelete(kind, name, version, yes, jsonOut, in, out); err != nil {
		return err
	}
	path := basePath + "/" + url.PathEscape(name)
	if version > 0 {
		path += fmt.Sprintf("/versions/%d", version)
	}
	status, _, data, err := c.requestRaw(ctx, "DELETE", path, "application/json", nil)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("Engine HTTP %d: %s", status, redact(string(data), c.key))
	}
	return rulePrintDeleteResult(out, name, version, jsonOut, data)
}

func ruleConfirmDelete(name string, version int, yes, jsonOut bool, in io.Reader, out io.Writer) error {
	return confirmResourceDelete("rulebook", name, version, yes, jsonOut, in, out)
}

func (c client) ruleCheckDeleteStatus(status int, data []byte) error {
	if status == 409 {
		if msg, ok := formatRulebookHasImportersError(data); ok {
			return errors.New(msg)
		}
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("Engine HTTP %d: %s", status, redact(string(data), c.key))
	}
	return nil
}

func rulePrintDeleteResult(out io.Writer, name string, version int, jsonOut bool, data []byte) error {
	if jsonOut {
		return ruleWriteRawJSON(out, data)
	}
	if version > 0 {
		fmt.Fprintf(out, "Deleted %q v%d.\n", name, version)
	} else {
		fmt.Fprintf(out, "Deleted %q.\n", name)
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
	if err := ruleConfirmDelete(name, version, yes, jsonOut, in, out); err != nil {
		return err
	}
	path := "/v1/rulebooks/" + url.PathEscape(rulebookID)
	if version > 0 {
		path += fmt.Sprintf("/versions/%d", version)
	}
	status, _, data, err := c.requestRaw(ctx, "DELETE", path, "application/json", nil)
	if err != nil {
		return err
	}
	if err := c.ruleCheckDeleteStatus(status, data); err != nil {
		return err
	}
	return rulePrintDeleteResult(out, name, version, jsonOut, data)
}

func findLocalRulebookPath(searchDirs []string, name string) string {
	for _, dir := range searchDirs {
		candidate := filepath.Join(dir, name+".rulebook.ts")
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return ""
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
		if (imp.Version != nil && *imp.Version > 0) || visited[imp.Name] {
			continue
		}
		visited[imp.Name] = true
		foundPath := findLocalRulebookPath(searchDirs, imp.Name)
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

func backtestFailOnMetricValue(metric string, resp backtestRespDTO) (int, bool) {
	switch metric {
	case "new-violations":
		return resp.NewViolations, true
	case "violations":
		return resp.CandidateViolations, true
	case "would-fail":
		return resp.WouldFail, true
	case "deprecated-imports":
		return len(resp.DeprecatedImports), true
	case "incomplete":
		return resp.Candidate.Incomplete, true
	case "errored":
		return resp.Candidate.Errored, true
	default:
		return 0, false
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
	actual, ok := backtestFailOnMetricValue(m[1], resp)
	if !ok {
		return false, "", fmt.Errorf("unknown --fail-on metric %q (use new-violations, violations, would-fail, incomplete, errored, or deprecated-imports)", m[1])
	}
	threshold, _ := strconv.Atoi(m[3])
	if compareThreshold(actual, m[2], threshold) {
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
