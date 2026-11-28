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

type rulebookContractDTO struct {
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
	ContractName string               `json:"contractName"`
	CreatedBy    string               `json:"createdBy"`
	Status       string               `json:"status"`
	Origin       string               `json:"origin"`
	GitCommit    *string              `json:"gitCommit,omitempty"`
	Imports      []rulebookImportSpec `json:"imports,omitempty"`
}

type rulebookImporterDTO struct {
	Name          string `json:"name"`
	Version       int    `json:"version"`
	Status        string `json:"status"`
	PinnedVersion *int   `json:"pinnedVersion,omitempty"`
}

type rulebookReachDTO struct {
	FollowingLatest []rulebookImporterDTO `json:"followingLatest"`
	Pinned          []rulebookImporterDTO `json:"pinned"`
}

type rulebookDetailDTO struct {
	Contract rulebookContractDTO `json:"contract"`
	Version  rulebookVersionDTO  `json:"version"`
	Reach    *rulebookReachDTO   `json:"reach,omitempty"`
}

type rulebookSyncRespDTO struct {
	Contract  rulebookContractDTO `json:"contract"`
	Version   rulebookVersionDTO  `json:"version"`
	Reach     *rulebookReachDTO   `json:"reach,omitempty"`
	Created   bool                `json:"created"`
	Unchanged bool                `json:"unchanged"`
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
	Rulebook            string               `json:"rulebook"`
	BaselineVersion     *int                 `json:"baselineVersion,omitempty"`
	OverridesUsed       []string             `json:"overridesUsed,omitempty"`
	ThreadsEvaluated    int                  `json:"threadsEvaluated"`
	WouldPass           int                  `json:"wouldPass"`
	WouldFail           int                  `json:"wouldFail"`
	BaselineViolations  int                  `json:"baselineViolations"`
	CandidateViolations int                  `json:"candidateViolations"`
	NewViolations       int                  `json:"newViolations"`
	ResolvedViolations  int                  `json:"resolvedViolations"`
	UnchangedViolations int                  `json:"unchangedViolations"`
	Examples            []backtestExampleDTO `json:"examples"`
}

const ruleHelp = `Threadify code rulebook commands

  threadify rule setup [--dir .] [--json]
  threadify rule pull [name] [--version N] [--dir threadify/rulebooks] [--force] [--json]
  threadify rule diff [file | name@v1 name@v2] [--against N] [--json]
  threadify rule test <file> [--contract NAME] [--ref key=value ...] [--step NAME]
                      [--tag TAG] [--status STATUS] [--since 7d] [--until ISO]
                      [--limit 100] [--against N] [--fail-on new-violations>0] [--json]
  threadify rule sync <file> [--publish] [--yes] [--force] [--json]
`

// runRuleCommand executes `threadify rule <action> ...`.
func runRuleCommand(ctx context.Context, action string, args []string, in io.Reader, out, stderr io.Writer) error {
	if action == "" || action == "help" || action == "--help" || action == "-h" {
		_, err := io.WriteString(out, ruleHelp)
		return err
	}

	// Reorder positional arguments after flags so both `rule sync file.ts --publish`
	// and `rule sync --publish file.ts` parse cleanly with Go's flag package.
	reordered := reorderRuleFlags(args)

	f := flag.NewFlagSet("threadify rule "+action, flag.ContinueOnError)
	f.SetOutput(stderr)
	endpoint := f.String("engine-url", "", "Engine base URL")
	f.StringVar(endpoint, "api-url", "", "Engine base URL")
	explicitKey := f.String("key", "", "API key override")
	timeout := f.Duration("timeout", 60*time.Second, "request timeout")
	jsonOut := f.Bool("json", false, "output JSON")
	dir := f.String("dir", "", "target directory")
	version := f.Int("version", 0, "rulebook version")
	against := f.Int("against", 0, "compare against specific version")
	publish := f.Bool("publish", false, "publish synced rulebook straight to live")
	yes := f.Bool("yes", false, "confirm prompts without asking")
	force := f.Bool("force", false, "override local or remote conflicts")
	contract := f.String("contract", "", "filter threads by rulebook/contract name")
	var refs stringSliceFlag
	f.Var(&refs, "ref", "filter threads by key=value ref (repeatable)")
	step := f.String("step", "", "filter threads containing this step")
	tag := f.String("tag", "", "filter threads with this tag")
	status := f.String("status", "", "filter threads by status (completed|failed|cancelled|active)")
	since := f.String("since", "", "filter threads created since relative duration (e.g. 7d, 24h) or RFC3339 timestamp")
	until := f.String("until", "", "filter threads created before RFC3339 timestamp")
	limit := f.Int("limit", 100, "maximum threads to evaluate (1-500)")
	failOn := f.String("fail-on", "", "exit nonzero when threshold is exceeded (e.g. new-violations>0)")
	f.Usage = func() { fmt.Fprint(stderr, ruleHelp) }

	if err := f.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *timeout <= 0 {
		return fmt.Errorf("timeout must be positive")
	}
	pos := f.Args()

	c, err := resolveRuleClient(*endpoint, *explicitKey, *timeout)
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
		return c.rulePull(ctx, name, *version, targetDir, *force, *jsonOut, out)
	case "diff":
		return c.ruleDiff(ctx, pos, *against, *jsonOut, out)
	case "test":
		if len(pos) != 1 {
			return fmt.Errorf("rule test requires a .rulebook.ts file path")
		}
		return c.ruleTest(ctx, pos[0], ruleTestOpts{
			Contract: *contract,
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
		if len(pos) != 1 {
			return fmt.Errorf("rule sync requires a .rulebook.ts file path")
		}
		return c.ruleSync(ctx, pos[0], *publish, *yes, *force, *jsonOut, in, out)
	default:
		return fmt.Errorf("unknown rule subcommand %q; run `threadify rule help`", action)
	}
}

func resolveRuleClient(endpoint, explicitKey string, timeout time.Duration) (client, error) {
	cfg, err := readConfig()
	if err != nil {
		return client{}, err
	}
	base := cfg.EngineURL
	if env := os.Getenv("THREADIFY_ENGINE_URL"); env != "" {
		base = env
	}
	if env := os.Getenv("THREADIFY_API_URL"); env != "" {
		base = env
	}
	if endpoint != "" {
		base = endpoint
	}
	if base == "" {
		return client{}, fmt.Errorf("set an Engine URL with `threadify config set api-url URL` or `threadify login --api-url URL`")
	}
	base, err = engineURL(base)
	if err != nil {
		return client{}, err
	}
	key := explicitKey
	if key == "" && base == cfg.EngineURL {
		key = cfg.APIKey
	}
	if key == "" {
		key = os.Getenv("THREADIFY_API_KEY")
	}
	if key == "" {
		return client{}, fmt.Errorf("set THREADIFY_API_KEY or run `threadify login`")
	}
	return client{base: base, key: key, timeout: timeout}, nil
}

// reorderRuleFlags moves flag tokens ahead of positional arguments so users can
// write `threadify rule sync refunds.rulebook.ts --publish` naturally.
func reorderRuleFlags(args []string) []string {
	boolFlags := map[string]bool{
		"--json": true, "--publish": true, "--yes": true, "--force": true,
		"--help": true, "-h": true,
	}
	var flagsPart, posPart []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			posPart = append(posPart, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			flagsPart = append(flagsPart, a)
			if !strings.Contains(a, "=") && !boolFlags[a] && i+1 < len(args) {
				flagsPart = append(flagsPart, args[i+1])
				i++
			}
		} else {
			posPart = append(posPart, a)
		}
	}
	return append(flagsPart, posPart...)
}

func (c client) ruleSetup(ctx context.Context, projectDir string, jsonOut bool, out io.Writer) error {
	status, hdr, body, err := c.requestRaw(ctx, "GET", "/v1/rules/sdk", "", nil)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("Engine HTTP %d: %s", status, redact(string(body), c.key))
	}
	sdkDir := filepath.Join(projectDir, ".threadify")
	if err := os.MkdirAll(sdkDir, 0755); err != nil {
		return err
	}
	typesPath := filepath.Join(sdkDir, "rules.d.ts")
	if err := os.WriteFile(typesPath, body, 0644); err != nil {
		return err
	}
	etag := hdr.Get("ETag")
	if etag != "" {
		_ = os.WriteFile(filepath.Join(sdkDir, "sdk.etag"), []byte(etag+"\n"), 0644)
	}
	tsconfigPath := filepath.Join(sdkDir, "tsconfig.json")
	tsconfigCreated := false
	if _, err := os.Stat(tsconfigPath); os.IsNotExist(err) {
		tsconfig := `{
  "compilerOptions": {
    "target": "ES2020",
    "module": "ESNext",
    "moduleResolution": "Bundler",
    "strict": true,
    "noEmit": true
  },
  "include": ["./rules.d.ts", "../threadify/rulebooks/**/*.ts"]
}
`
		if err := os.WriteFile(tsconfigPath, []byte(tsconfig), 0644); err != nil {
			return err
		}
		tsconfigCreated = true
	}

	if jsonOut {
		return encodeJSON(out, map[string]any{
			"typesFile":       typesPath,
			"etag":            etag,
			"tsconfigFile":    tsconfigPath,
			"tsconfigCreated": tsconfigCreated,
		})
	}
	fmt.Fprintf(out, "Installed @threadify/rules types at %s\n", typesPath)
	if tsconfigCreated {
		fmt.Fprintf(out, "Created %s for editor autocomplete.\n", tsconfigPath)
	}
	return nil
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
		raw, err := c.request(ctx, "GET", "/v1/rulebooks?limit=100", "application/json", nil)
		if err != nil {
			return err
		}
		var list struct {
			Contracts []rulebookContractDTO `json:"contracts"`
		}
		if err := json.Unmarshal(raw, &list); err != nil {
			return err
		}
		for _, item := range list.Contracts {
			names = append(names, item.Name)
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
		path := "/v1/rulebooks/" + url.PathEscape(n)
		if version > 0 {
			path += "?version=" + strconv.Itoa(version)
		}
		raw, err := c.request(ctx, "GET", path, "application/json", nil)
		if err != nil {
			return err
		}
		var detail rulebookDetailDTO
		if err := json.Unmarshal(raw, &detail); err != nil {
			return err
		}
		if detail.Version.SourceFormat != "code" && name == "" {
			continue
		}
		target := filepath.Join(dir, detail.Contract.Name+".rulebook.ts")
		if existingBytes, err := os.ReadFile(target); err == nil && !force {
			if prev, ok := lock.Rulebooks[detail.Contract.Name]; ok {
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
		lock.Rulebooks[detail.Contract.Name] = rulebookLockEntry{
			Name:        detail.Contract.Name,
			File:        target,
			BaseVersion: detail.Version.Version,
			ContentHash: hashText(source),
			SyncedAt:    time.Now().UTC(),
		}
		pulled = append(pulled, pulledItem{
			Name:    detail.Contract.Name,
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
		fmt.Fprintf(out, "Pulled %s v%d (%s) -> %s\n", p.Name, p.Version, p.Status, p.File)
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
		aLabel = fmt.Sprintf("%s@v%d (%s)", detA.Contract.Name, detA.Version.Version, detA.Version.Status)
		bLabel = fmt.Sprintf("%s@v%d (%s)", detB.Contract.Name, detB.Version.Version, detB.Version.Status)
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
			aLabel = fmt.Sprintf("%s@v%d (%s)", remote.Contract.Name, remote.Version.Version, remote.Version.Status)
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
	Contract string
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

	payload := map[string]any{
		"compiled":       compiled.Compiled,
		"source":         compiled.Source,
		"againstVersion": opts.Against,
		"selectors": map[string]any{
			"contract": opts.Contract,
			"refs":     parsedRefs,
			"step":     opts.Step,
			"tag":      opts.Tag,
			"status":   opts.Status,
			"since":    sinceTime,
			"until":    untilTime,
			"limit":    limit,
		},
	}
	if len(overrides) > 0 {
		payload["overrides"] = overrides
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	raw, err := c.request(ctx, "POST", "/v1/rulebooks/test", "application/json", body)
	if err != nil {
		return err
	}
	var resp backtestRespDTO
	if err := json.Unmarshal(raw, &resp); err != nil {
		return err
	}

	if opts.JSONOut {
		if err := encodeJSON(out, resp); err != nil {
			return err
		}
	} else {
		fmt.Fprintf(out, "Backtest %s: %d threads evaluated (%d would pass, %d would fail)\n",
			resp.Rulebook, resp.ThreadsEvaluated, resp.WouldPass, resp.WouldFail)
		if resp.BaselineVersion != nil {
			fmt.Fprintf(out, "Compared against v%d: %d new violations, %d resolved, %d unchanged\n",
				*resp.BaselineVersion, resp.NewViolations, resp.ResolvedViolations, resp.UnchangedViolations)
		} else {
			fmt.Fprintf(out, "Total violations: %d (no live baseline yet)\n", resp.CandidateViolations)
		}
		if len(resp.OverridesUsed) > 0 {
			fmt.Fprintf(out, "Local import overrides: %s\n", strings.Join(resp.OverridesUsed, ", "))
		}
		for _, ex := range resp.Examples {
			fmt.Fprintf(out, "  thread %s (%s): +%d new, -%d resolved, %d unchanged\n",
				ex.ThreadID, ex.Status, len(ex.Added), len(ex.Resolved), len(ex.Unchanged))
			for _, v := range ex.Added {
				fmt.Fprintf(out, "    + [%s] %s (%s on %s): %s\n", v.Severity, v.Rule, v.SourceRulebook, v.Step, v.Message)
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

func (c client) ruleSync(ctx context.Context, filePath string, publish, yes, force, jsonOut bool, in io.Reader, out io.Writer) error {
	compiled, err := compileRulebookFile(filePath)
	if err != nil {
		return err
	}
	if compiled.Name == "" {
		return fmt.Errorf("could not determine rulebook name from %s", filePath)
	}

	// When publishing, inspect reach first and prompt if other rulebooks import this one.
	if publish && !yes {
		status, _, rawReach, err := c.requestRaw(ctx, "GET", "/v1/rulebooks/"+url.PathEscape(compiled.Name)+"/reach", "application/json", nil)
		if err == nil && status == 200 {
			var reach rulebookReachDTO
			if json.Unmarshal(rawReach, &reach) == nil && (len(reach.FollowingLatest) > 0 || len(reach.Pinned) > 0) {
				fmt.Fprintf(out, "Publishing %q affects shared importers: %d follow latest, %d pinned.\n",
					compiled.Name, len(reach.FollowingLatest), len(reach.Pinned))
				for _, imp := range reach.FollowingLatest {
					fmt.Fprintf(out, "  - %s (v%d, follows latest)\n", imp.Name, imp.Version)
				}
				for _, imp := range reach.Pinned {
					if imp.PinnedVersion != nil {
						fmt.Fprintf(out, "  - %s (v%d, pinned to v%d)\n", imp.Name, imp.Version, *imp.PinnedVersion)
					}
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

	lock.Rulebooks[resp.Contract.Name] = rulebookLockEntry{
		Name:        resp.Contract.Name,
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
		return encodeJSON(out, summary)
	}
	switch {
	case resp.Unchanged:
		fmt.Fprintf(out, "%s v%d (%s) is already up to date.\n", resp.Contract.Name, resp.Version.Version, resp.Version.Status)
	case resp.Version.Status == "live":
		fmt.Fprintf(out, "Published %s v%d (live).\n", resp.Contract.Name, resp.Version.Version)
	default:
		fmt.Fprintf(out, "Synced %s v%d (%s). Run with --publish to make it live.\n", resp.Contract.Name, resp.Version.Version, resp.Version.Status)
	}
	return nil
}

func (c client) fetchRulebookVersion(ctx context.Context, name string, version int, status string) (rulebookDetailDTO, error) {
	path := "/v1/rulebooks/" + url.PathEscape(name)
	q := url.Values{}
	if version > 0 {
		q.Set("version", strconv.Itoa(version))
	}
	if status != "" {
		q.Set("status", status)
	}
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	raw, err := c.request(ctx, "GET", path, "application/json", nil)
	if err != nil {
		return rulebookDetailDTO{}, err
	}
	var detail rulebookDetailDTO
	if err := json.Unmarshal(raw, &detail); err != nil {
		return rulebookDetailDTO{}, err
	}
	return detail, nil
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

func evaluateFailOn(expr string, resp backtestRespDTO) (bool, string, error) {
	m := reFailOn.FindStringSubmatch(expr)
	if len(m) != 4 {
		return false, "", fmt.Errorf("invalid --fail-on %q (expected e.g. new-violations>0)", expr)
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
	default:
		return false, "", fmt.Errorf("unknown --fail-on metric %q (use new-violations, violations, or would-fail)", metric)
	}
	var tripped bool
	switch op {
	case ">":
		tripped = actual > threshold
	case ">=":
		tripped = actual >= threshold
	case "<":
		tripped = actual < threshold
	case "<=":
		tripped = actual <= threshold
	case "==":
		tripped = actual == threshold
	}
	if tripped {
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
