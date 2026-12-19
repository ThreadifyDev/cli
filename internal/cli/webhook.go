package cli

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
)

const webhookHelp = `Threadify hosted webhook commands (@threadify/webhooks)

  threadify webhook init [name] [--dir threadify/webhooks] [--team <slug>] [--json]
  threadify webhook pull [name] [--version N] [--dir threadify/webhooks] [--force] [--json]
  threadify webhook diff [file | name@v1 name@v2] [--against N] [--json]
  threadify webhook test <file> [--event <service.event>] [--payload <json-or-@file>] [--json]
  threadify webhook sync [file | folder] [--team <slug>] [--publish] [--yes] [--force] [--json]
  threadify webhook publish <name> --version N [--json]
  threadify webhook list [--team <slug>] [--json]

webhook init <name> scaffolds a starter .webhook.ts routing one or more provider
"<service>.<event>" paths through a single handle(event) action function and installs
@threadify/webhooks + connected provider event types; run 'threadify webhook init'
with no name to refresh types in-place.
webhook sync creates a draft version by default; pass --publish or run
'threadify webhook publish <name> --version N' to promote a version to live.
`

type webhookHandlerDTO struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Description   string   `json:"description"`
	TeamSlug      string   `json:"teamSlug,omitempty"`
	Enabled       bool     `json:"enabled"`
	LatestVersion int      `json:"latestVersion"`
	LiveVersion   *int     `json:"liveVersion,omitempty"`
	Events        []string `json:"events"`
	DeclaredSteps []string `json:"declaredSteps"`
}

type webhookVersionDTO struct {
	ID            string   `json:"id"`
	HandlerID     string   `json:"handlerId"`
	HandlerName   string   `json:"handlerName,omitempty"`
	Version       int      `json:"version"`
	Status        string   `json:"status"`
	Events        []string `json:"events"`
	DeclaredSteps []string `json:"declaredSteps"`
	Source        string   `json:"source"`
	ContentHash   string   `json:"contentHash"`
}

type webhookCmdFlags struct {
	cf          clientFlags
	jsonOut     bool
	dir         string
	version     int
	against     int
	publish     bool
	yes         bool
	yesShort    bool
	force       bool
	team        string
	eventFlag   string
	payloadFlag string
}

func runWebhookCommand(ctx context.Context, action string, args []string, in io.Reader, out, stderr io.Writer) error {
	if isHelpAction(action) {
		return writeWrappedHelp(out, webhookHelp)
	}
	if !webhookIsKnownAction(action) {
		return fmt.Errorf("unknown webhook subcommand %q; run `threadify webhook help`", action)
	}
	fl, pos, helpShown, err := webhookParseFlags(action, args, stderr)
	if err != nil {
		return err
	}
	if helpShown {
		return nil
	}
	if action == "init" {
		return webhookRunInitAction(ctx, fl, pos, out, stderr)
	}
	c, err := resolveClient(fl.cf)
	if err != nil {
		return err
	}
	return c.webhookDispatchConnected(ctx, action, fl, pos, in, out, stderr)
}

func webhookIsKnownAction(action string) bool {
	switch action {
	case "init", "pull", "diff", "test", "sync", "publish", "list":
		return true
	default:
		return false
	}
}

func webhookParseFlags(action string, args []string, stderr io.Writer) (webhookCmdFlags, []string, bool, error) {
	f := flag.NewFlagSet("threadify webhook "+action, flag.ContinueOnError)
	f.SetOutput(stderr)
	fl := webhookCmdFlags{cf: clientFlags{timeout: 60 * time.Second}}
	addClientFlags(f, &fl.cf)
	f.BoolVar(&fl.jsonOut, "json", false, "output JSON")
	f.StringVar(&fl.dir, "dir", "", "target directory")
	f.IntVar(&fl.version, "version", 0, "webhook handler version")
	f.IntVar(&fl.against, "against", 0, "compare against specific version")
	f.BoolVar(&fl.publish, "publish", false, "publish synced webhook handler straight to live")
	f.BoolVar(&fl.yes, "yes", false, "confirm prompts without asking")
	f.BoolVar(&fl.yesShort, "y", false, "same as --yes")
	f.BoolVar(&fl.force, "force", false, "override local or remote conflicts")
	f.StringVar(&fl.team, "team", "", "team slug")
	f.StringVar(&fl.eventFlag, "event", "", "target <service>.<event> for webhook test")
	f.StringVar(&fl.payloadFlag, "payload", "{}", "JSON object or @filepath for webhook test")
	f.Usage = func() { fmt.Fprint(stderr, webhookHelp) }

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
	return fl, f.Args(), false, nil
}

func webhookRunInitAction(ctx context.Context, fl webhookCmdFlags, pos []string, out, stderr io.Writer) error {
	if len(pos) > 1 {
		return fmt.Errorf("webhook init accepts at most one name, for example: threadify webhook init stripe-charges")
	}
	if len(pos) == 0 {
		return webhookRunSetupAction(ctx, fl, out)
	}
	targetDir := defaultDir(fl.dir, defaultWebhooksDir)
	if err := webhookInit(pos[0], targetDir, fl.jsonOut, out); err != nil {
		return err
	}
	var connected *client
	if c, err := resolveClient(fl.cf); err == nil {
		connected = &c
	}
	autoWebhookSetupWithTeam(ctx, connected, targetDir, fl.team, stderr)
	return nil
}

func webhookRunSetupAction(ctx context.Context, fl webhookCmdFlags, out io.Writer) error {
	targetDir := defaultDir(fl.dir, ".")
	var c client
	if resolved, err := resolveClient(fl.cf); err == nil {
		c = resolved
	}
	return c.webhookSetup(ctx, targetDir, fl.team, fl.jsonOut, out)
}

func (c client) webhookDispatchConnected(ctx context.Context, action string, fl webhookCmdFlags, pos []string, in io.Reader, out, stderr io.Writer) error {
	switch action {
	case "list":
		return c.webhookListCmd(ctx, fl.team, fl.jsonOut, out)
	case "pull":
		return c.webhookRunPullAction(ctx, fl, pos, out, stderr)
	case "diff":
		return c.webhookDiffCmd(ctx, pos, fl.against, fl.jsonOut, out)
	case "test":
		return c.webhookRunTestAction(ctx, fl, pos, out, stderr)
	case "sync":
		return c.webhookRunSyncAction(ctx, fl, pos, in, out, stderr)
	case "publish":
		return c.webhookRunPublishAction(ctx, fl, pos, out)
	default:
		return fmt.Errorf("unknown webhook subcommand %q; run `threadify webhook help`", action)
	}
}

func (c client) webhookRunPullAction(ctx context.Context, fl webhookCmdFlags, pos []string, out, stderr io.Writer) error {
	targetDir := defaultDir(fl.dir, defaultWebhooksDir)
	name := ""
	if len(pos) > 0 {
		name = pos[0]
	}
	if len(pos) > 1 {
		return fmt.Errorf("webhook pull accepts at most one webhook name")
	}
	autoWebhookSetupWithTeam(ctx, &c, targetDir, fl.team, stderr)
	return c.webhookPullCmd(ctx, name, fl.version, targetDir, fl.force, fl.jsonOut, out)
}

func (c client) webhookRunTestAction(ctx context.Context, fl webhookCmdFlags, pos []string, out, stderr io.Writer) error {
	if len(pos) != 1 {
		return fmt.Errorf("webhook test requires a .webhook.ts file path")
	}
	autoWebhookSetupWithTeam(ctx, &c, filepath.Dir(pos[0]), fl.team, stderr)
	return c.webhookTestCmd(ctx, pos[0], fl.eventFlag, fl.payloadFlag, fl.team, fl.jsonOut, out)
}

func (c client) webhookRunSyncAction(ctx context.Context, fl webhookCmdFlags, pos []string, in io.Reader, out, stderr io.Writer) error {
	if len(pos) > 1 {
		return fmt.Errorf("webhook sync takes one .webhook.ts file or a folder of webhooks")
	}
	target := defaultWebhooksDir
	if len(pos) == 1 {
		target = pos[0]
	}
	confirmed := fl.yes || fl.yesShort
	if isDir(target) {
		autoWebhookSetupWithTeam(ctx, &c, target, fl.team, stderr)
		return c.webhookSyncFolderCmd(ctx, target, fl.publish, confirmed, fl.force, fl.jsonOut, fl.team, in, out)
	}
	autoWebhookSetupWithTeam(ctx, &c, filepath.Dir(target), fl.team, stderr)
	return c.webhookSyncFileCmd(ctx, target, fl.publish, fl.force, fl.jsonOut, fl.team, out)
}

func (c client) webhookRunPublishAction(ctx context.Context, fl webhookCmdFlags, pos []string, out io.Writer) error {
	if len(pos) != 1 {
		return fmt.Errorf("webhook publish requires a webhook name, for example: threadify webhook publish stripe-charges --version 1")
	}
	if fl.version <= 0 {
		return fmt.Errorf("webhook publish requires --version N (positive integer)")
	}
	return c.webhookPublishCmd(ctx, pos[0], fl.version, fl.jsonOut, out)
}

func (c client) fetchWebhookHandlers(ctx context.Context, team string) ([]webhookHandlerDTO, error) {
	q := ""
	if strings.TrimSpace(team) != "" {
		q = "?team=" + url.QueryEscape(strings.TrimSpace(team))
	}
	raw, err := c.request(ctx, http.MethodGet, "/v1/webhooks"+q, "", nil)
	if err != nil {
		return nil, err
	}
	var res struct {
		Items []webhookHandlerDTO `json:"items"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, err
	}
	return res.Items, nil
}

func (c client) fetchWebhookVersion(ctx context.Context, name string, version int) (webhookHandlerDTO, webhookVersionDTO, error) {
	q := ""
	if version > 0 {
		q = "?version=" + strconv.Itoa(version)
	}
	raw, err := c.request(ctx, http.MethodGet, "/v1/webhooks/"+url.PathEscape(name)+q, "", nil)
	if err != nil {
		return webhookHandlerDTO{}, webhookVersionDTO{}, err
	}
	var res struct {
		Handler webhookHandlerDTO `json:"handler"`
		Version webhookVersionDTO `json:"version"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return webhookHandlerDTO{}, webhookVersionDTO{}, err
	}
	return res.Handler, res.Version, nil
}

func (c client) webhookListCmd(ctx context.Context, team string, jsonOut bool, out io.Writer) error {
	items, err := c.fetchWebhookHandlers(ctx, team)
	if err != nil {
		return err
	}
	if jsonOut {
		return encodeJSON(out, map[string]any{"items": items, "totalCount": len(items)})
	}
	if len(items) == 0 {
		fmt.Fprintln(out, "No webhook handlers synced yet. Run `threadify webhook init <name>` to create one.")
		return nil
	}
	tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSTATUS\tVERSION\tEVENTS\tSTEPS")
	for _, h := range items {
		state := "draft"
		verStr := fmt.Sprintf("v%d", h.LatestVersion)
		if h.LiveVersion != nil && *h.LiveVersion > 0 {
			if h.Enabled {
				state = "live"
			} else {
				state = "paused"
			}
			verStr = fmt.Sprintf("v%d (latest v%d)", *h.LiveVersion, h.LatestVersion)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
			h.Name,
			state,
			verStr,
			strings.Join(h.Events, ", "),
			strings.Join(h.DeclaredSteps, ", "),
		)
	}
	return tw.Flush()
}

func (c client) webhookPullCmd(ctx context.Context, name string, version int, dir string, force, jsonOut bool, out io.Writer) error {
	lock, err := readWebhookLock(webhookLockPath)
	if err != nil {
		return err
	}
	names, err := c.webhookPullNames(ctx, name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	var pulled []map[string]any
	for _, n := range names {
		item, err := c.webhookPullOne(ctx, n, version, dir, force, &lock)
		if err != nil {
			return err
		}
		pulled = append(pulled, item)
	}
	_ = writeWebhookLock(webhookLockPath, lock)
	return webhookWritePullOutput(pulled, jsonOut, out)
}

func (c client) webhookPullNames(ctx context.Context, name string) ([]string, error) {
	if trimmed := strings.TrimSpace(name); trimmed != "" {
		return []string{trimmed}, nil
	}
	items, err := c.fetchWebhookHandlers(ctx, "")
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(items))
	for _, it := range items {
		names = append(names, it.Name)
	}
	return names, nil
}

func (c client) webhookPullOne(ctx context.Context, name string, version int, dir string, force bool, lock *webhookLockFile) (map[string]any, error) {
	_, ver, err := c.fetchWebhookVersion(ctx, name, version)
	if err != nil {
		return nil, err
	}
	target := filepath.Join(dir, name+".webhook.ts")
	if err := webhookCheckLocalEditConflict(target, name, ver.ContentHash, force, *lock); err != nil {
		return nil, err
	}
	if err := os.WriteFile(target, []byte(ver.Source), 0644); err != nil {
		return nil, err
	}
	lock.Webhooks[name] = webhookLockEntry{
		Name:        name,
		File:        target,
		BaseVersion: ver.Version,
		ContentHash: ver.ContentHash,
		SyncedAt:    time.Now().UTC(),
	}
	return map[string]any{"name": name, "version": ver.Version, "file": target}, nil
}

func webhookCheckLocalEditConflict(target, name, remoteHash string, force bool, lock webhookLockFile) error {
	if force {
		return nil
	}
	existing, rErr := os.ReadFile(target)
	if rErr != nil {
		return nil
	}
	localHash := localSourceHash(string(existing))
	if entry, ok := lock.Webhooks[name]; ok && entry.ContentHash != "" && localHash != entry.ContentHash && localHash != remoteHash {
		return fmt.Errorf("%s has unsynced local changes; pass --force to overwrite", target)
	}
	return nil
}

func webhookWritePullOutput(pulled []map[string]any, jsonOut bool, out io.Writer) error {
	if jsonOut {
		return encodeJSON(out, map[string]any{"pulled": pulled})
	}
	for _, p := range pulled {
		fmt.Fprintf(out, "Pulled %v v%v to %s\n", p["name"], p["version"], relPath(fmt.Sprint(p["file"])))
	}
	return nil
}

func localSourceHash(src string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(src)))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func (c client) webhookDiffCmd(ctx context.Context, pos []string, against int, jsonOut bool, out io.Writer) error {
	if len(pos) == 2 {
		return c.webhookDiffRemoteVersions(ctx, pos[0], pos[1], jsonOut, out)
	}
	if len(pos) != 1 {
		return fmt.Errorf("webhook diff expects <file> [--against N] or <name@v1> <name@v2>")
	}
	return c.webhookDiffLocalAgainstRemote(ctx, pos[0], against, jsonOut, out)
}

func (c client) webhookDiffRemoteVersions(ctx context.Context, leftSpec, rightSpec string, jsonOut bool, out io.Writer) error {
	leftName, leftVer, err1 := splitNameAtVersion(leftSpec)
	rightName, rightVer, err2 := splitNameAtVersion(rightSpec)
	if err1 != nil || err2 != nil {
		return fmt.Errorf("two-argument webhook diff expects name@v1 name@v2")
	}
	_, lv, err := c.fetchWebhookVersion(ctx, leftName, leftVer)
	if err != nil {
		return err
	}
	_, rv, err := c.fetchWebhookVersion(ctx, rightName, rightVer)
	if err != nil {
		return err
	}
	diffText := unifiedTextDiff(fmt.Sprintf("%s@v%d", leftName, lv.Version), lv.Source, fmt.Sprintf("%s@v%d", rightName, rv.Version), rv.Source)
	if jsonOut {
		return encodeJSON(out, map[string]any{"changed": lv.Source != rv.Source, "diff": diffText})
	}
	if diffText == "" {
		fmt.Fprintln(out, "No differences.")
		return nil
	}
	fmt.Fprint(out, diffText)
	return nil
}

func (c client) webhookDiffLocalAgainstRemote(ctx context.Context, filePath string, against int, jsonOut bool, out io.Writer) error {
	comp, err := compileWebhookFile(filePath)
	if err != nil {
		return err
	}
	if comp.Name == "" {
		return fmt.Errorf("could not extract webhook(...) name from %s", filePath)
	}
	_, remoteVer, err := c.fetchWebhookVersion(ctx, comp.Name, against)
	if err != nil {
		return webhookHandleDiffFetchError(comp.Name, err, jsonOut, out)
	}
	diffText := unifiedTextDiff(fmt.Sprintf("%s@v%d (remote)", comp.Name, remoteVer.Version), remoteVer.Source, filePath+" (local)", comp.Source)
	if jsonOut {
		return encodeJSON(out, map[string]any{
			"name":          comp.Name,
			"remoteVersion": remoteVer.Version,
			"changed":       strings.TrimSpace(remoteVer.Source) != strings.TrimSpace(comp.Source),
			"diff":          diffText,
		})
	}
	if diffText == "" {
		fmt.Fprintf(out, "%s matches remote v%d.\n", comp.Name, remoteVer.Version)
		return nil
	}
	fmt.Fprint(out, diffText)
	return nil
}

func webhookHandleDiffFetchError(name string, err error, jsonOut bool, out io.Writer) error {
	var he *httpError
	if errors.As(err, &he) && he.Status == http.StatusNotFound {
		if jsonOut {
			return encodeJSON(out, map[string]any{"name": name, "new": true, "changed": true})
		}
		fmt.Fprintf(out, "%s is a new webhook handler (not yet on Engine).\n", name)
		return nil
	}
	return err
}

func splitNameAtVersion(spec string) (string, int, error) {
	at := strings.LastIndexByte(spec, '@')
	if at <= 0 {
		return "", 0, fmt.Errorf("missing @vN in %q", spec)
	}
	name := spec[:at]
	vStr := strings.TrimPrefix(strings.ToLower(spec[at+1:]), "v")
	ver, err := strconv.Atoi(vStr)
	if err != nil || ver <= 0 {
		return "", 0, fmt.Errorf("invalid version in %q", spec)
	}
	return name, ver, nil
}

func unifiedTextDiff(leftLabel, left, rightLabel, right string) string {
	if strings.TrimSpace(left) == strings.TrimSpace(right) {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "--- %s\n+++ %s\n", leftLabel, rightLabel)
	for _, line := range strings.Split(strings.TrimRight(left, "\n"), "\n") {
		b.WriteString("- " + line + "\n")
	}
	for _, line := range strings.Split(strings.TrimRight(right, "\n"), "\n") {
		b.WriteString("+ " + line + "\n")
	}
	return b.String()
}

type webhookTestThreadResolutionDTO struct {
	Action   string `json:"action"`
	ThreadID string `json:"threadId"`
	Label    string `json:"label"`
	Rulebook string `json:"rulebook"`
	General  bool   `json:"general"`
}

type webhookTestRespDTO struct {
	Handler struct {
		Name   string   `json:"name"`
		Events []string `json:"events"`
	} `json:"handler"`
	Event  string `json:"event"`
	Output struct {
		Skip   string `json:"skip"`
		Step   string `json:"step"`
		Status string `json:"status"`
		Thread struct {
			RefKey   string `json:"refKey"`
			Value    string `json:"value"`
			Rulebook string `json:"rulebook"`
		} `json:"thread"`
		Context    map[string]string `json:"context"`
		Refs       map[string]string `json:"refs"`
		DurationMs int64             `json:"durationMs"`
	} `json:"output"`
	ThreadResolution *webhookTestThreadResolutionDTO `json:"threadResolution"`
}

func (c client) webhookTestCmd(ctx context.Context, filePath, eventPath, payloadArg, team string, jsonOut bool, out io.Writer) error {
	comp, err := compileWebhookFile(filePath)
	if err != nil {
		return err
	}
	payloadMap, err := webhookParseTestPayload(payloadArg)
	if err != nil {
		return err
	}
	reqPayload := map[string]any{
		"compiled": comp.Compiled,
		"event":    strings.TrimSpace(eventPath),
		"payload":  payloadMap,
	}
	if strings.TrimSpace(team) != "" {
		reqPayload["team"] = strings.TrimSpace(team)
	}
	reqBody, _ := json.Marshal(reqPayload)
	rawResp, err := c.request(ctx, http.MethodPost, "/v1/webhooks/test", "application/json", reqBody)
	if err != nil {
		return err
	}
	if jsonOut {
		_, err := out.Write(append(rawResp, '\n'))
		return err
	}
	var parsed webhookTestRespDTO
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		return err
	}
	webhookPrintTestSummary(parsed, out)
	return nil
}

func webhookParseTestPayload(payloadArg string) (map[string]any, error) {
	rawPayload := strings.TrimSpace(payloadArg)
	if strings.HasPrefix(rawPayload, "@") {
		bytesFromFile, rErr := os.ReadFile(strings.TrimPrefix(rawPayload, "@"))
		if rErr != nil {
			return nil, fmt.Errorf("read payload file: %w", rErr)
		}
		rawPayload = string(bytesFromFile)
	}
	if rawPayload == "" {
		rawPayload = "{}"
	}
	var payloadMap map[string]any
	if err := json.Unmarshal([]byte(rawPayload), &payloadMap); err != nil || payloadMap == nil {
		return nil, fmt.Errorf("--payload must be a JSON object (or @path/to/payload.json)")
	}
	return payloadMap, nil
}

func webhookPrintTestSummary(parsed webhookTestRespDTO, out io.Writer) {
	if parsed.Output.Skip != "" {
		fmt.Fprintf(out, "%s: %s would be skipped (%dms, nothing was sent)\n",
			parsed.Handler.Name, parsed.Event, parsed.Output.DurationMs)
		fmt.Fprintf(out, "  Reason    %s\n", parsed.Output.Skip)
		return
	}
	fmt.Fprintf(out, "%s: %s would record step %s (%s, %dms, nothing was sent)\n",
		parsed.Handler.Name, parsed.Event, parsed.Output.Step, parsed.Output.Status, parsed.Output.DurationMs)
	webhookPrintTestThread(parsed, out)
	webhookPrintTestResolution(parsed.ThreadResolution, out)
	webhookPrintTestMap("Context", parsed.Output.Context, out)
	webhookPrintTestMap("Refs", parsed.Output.Refs, out)
	webhookPrintRulebookWarning(parsed, out)
}

// webhookPrintRulebookWarning points out that an event arriving first would start
// its thread with no rulebook, even when today's lookup joins an existing thread.
func webhookPrintRulebookWarning(parsed webhookTestRespDTO, out io.Writer) {
	thread := parsed.Output.Thread
	if thread.Value == "" || thread.Rulebook != "" {
		return
	}
	fmt.Fprintln(out, "  Warning   if this event arrives first, it starts a thread with no rulebook, so no rules check it")
	if thread.RefKey == "threadify.thread_key" {
		fmt.Fprintf(out, "            code that later opens %s with a rulebook would be refused\n", thread.Value)
	}
	fmt.Fprintln(out, "            set thread.rulebook in the handler if this process has one")
}

func webhookPrintTestThread(parsed webhookTestRespDTO, out io.Writer) {
	if parsed.Output.Thread.Value == "" {
		fmt.Fprintln(out, "  Thread    a new thread for every event")
		return
	}
	match := fmt.Sprintf("%s=%s", parsed.Output.Thread.RefKey, parsed.Output.Thread.Value)
	if parsed.Output.Thread.Rulebook != "" {
		match += " (new threads use rulebook " + parsed.Output.Thread.Rulebook + ")"
	}
	fmt.Fprintf(out, "  Thread    %s\n", match)
}

func webhookPrintTestResolution(res *webhookTestThreadResolutionDTO, out io.Writer) {
	if res == nil {
		return
	}
	if res.Action == "join_existing" && res.ThreadID != "" {
		fmt.Fprintf(out, "  Lookup    joins existing thread %s (%s)\n", shortID(res.ThreadID), webhookFormatThreadDesc(res.Rulebook, res.Label))
		return
	}
	if res.Action == "start_new" {
		if res.Rulebook != "" {
			fmt.Fprintf(out, "  Lookup    no match, starts a new thread under %s\n", res.Rulebook)
		} else {
			fmt.Fprintln(out, "  Lookup    no match, starts a new thread with no rulebook")
		}
	}
}

func webhookFormatThreadDesc(rulebook, label string) string {
	desc := "no rulebook"
	if rulebook != "" {
		desc = "rulebook: " + rulebook
	}
	if label != "" {
		desc += ", label: " + label
	}
	return desc
}

func webhookPrintTestMap(label string, values map[string]string, out io.Writer) {
	if len(values) == 0 {
		return
	}
	mapped := make(map[string]any, len(values))
	for k, v := range values {
		mapped[k] = v
	}
	fmt.Fprintf(out, "  %-9s %s\n", label, refsText(mapped))
}

func (c client) webhookSyncFileCmd(ctx context.Context, filePath string, publish, force, jsonOut bool, team string, out io.Writer) error {
	comp, err := compileWebhookFile(filePath)
	if err != nil {
		return err
	}
	lock, _ := readWebhookLock(webhookLockPath)
	if err := c.webhookCheckRemoteConflict(ctx, comp.Name, force, lock); err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]any{
		"team":     strings.TrimSpace(team),
		"source":   comp.Source,
		"compiled": comp.Compiled,
		"publish":  publish,
		"origin":   "cli",
	})
	rawResp, err := c.request(ctx, http.MethodPost, "/v1/webhooks/sync", "application/json", body)
	if err != nil {
		return err
	}
	var res struct {
		Handler webhookHandlerDTO `json:"handler"`
		Version webhookVersionDTO `json:"version"`
		Created bool              `json:"created"`
	}
	if err := json.Unmarshal(rawResp, &res); err != nil {
		return err
	}
	lock.Webhooks[res.Handler.Name] = webhookLockEntry{
		Name:        res.Handler.Name,
		File:        filePath,
		BaseVersion: res.Version.Version,
		ContentHash: res.Version.ContentHash,
		SyncedAt:    time.Now().UTC(),
	}
	_ = writeWebhookLock(webhookLockPath, lock)
	return webhookWriteSyncOutput(rawResp, res.Handler, res.Version, res.Created, jsonOut, out)
}

func (c client) webhookCheckRemoteConflict(ctx context.Context, name string, force bool, lock webhookLockFile) error {
	if force || name == "" {
		return nil
	}
	entry, ok := lock.Webhooks[name]
	if !ok || entry.BaseVersion <= 0 {
		return nil
	}
	if remoteH, _, rErr := c.fetchWebhookVersion(ctx, name, 0); rErr == nil && remoteH.LatestVersion > entry.BaseVersion {
		return fmt.Errorf("remote webhook %q is at v%d (local base is v%d); run `threadify webhook pull %s` or pass --force",
			name, remoteH.LatestVersion, entry.BaseVersion, name)
	}
	return nil
}

func webhookWriteSyncOutput(rawResp []byte, handler webhookHandlerDTO, version webhookVersionDTO, created, jsonOut bool, out io.Writer) error {
	if jsonOut {
		_, err := out.Write(append(rawResp, '\n'))
		return err
	}
	if created && version.Status == "live" {
		fmt.Fprintf(out, "Published %s v%d (live)\n", handler.Name, version.Version)
	} else if created {
		fmt.Fprintf(out, "Uploaded %s v%d as a %s\n", handler.Name, version.Version, version.Status)
	} else {
		fmt.Fprintf(out, "%s is up to date (v%d, %s)\n", handler.Name, version.Version, version.Status)
	}
	if len(version.Events) > 0 {
		fmt.Fprintf(out, "  Events  %s\n", strings.Join(version.Events, ", "))
	}
	return nil
}

func (c client) webhookSyncFolderCmd(ctx context.Context, folder string, publish, confirmed, force, jsonOut bool, team string, in io.Reader, out io.Writer) error {
	files, err := webhookFindFiles(folder)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("no .webhook.ts files found in %s", folder)
	}
	compiledList, err := webhookCompileFolderFiles(files)
	if err != nil {
		return err
	}
	if !webhookConfirmFolderSync(folder, len(compiledList), publish, confirmed, jsonOut, in, out) {
		return nil
	}
	results, err := c.webhookExecuteFolderSync(ctx, compiledList, publish, force, jsonOut, team, out)
	if err != nil {
		return err
	}
	if jsonOut {
		return encodeJSON(out, map[string]any{"synced": results})
	}
	return nil
}

func webhookFindFiles(folder string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(folder, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if path != folder && (d.Name() == "node_modules" || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(d.Name(), ".webhook.ts") {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	return files, nil
}

func webhookCompileFolderFiles(files []string) ([]compiledWebhook, error) {
	compiledList := make([]compiledWebhook, 0, len(files))
	seenNames := map[string]string{}
	for _, fp := range files {
		comp, cErr := compileWebhookFile(fp)
		if cErr != nil {
			return nil, cErr
		}
		if prev, dup := seenNames[comp.Name]; dup && comp.Name != "" {
			return nil, fmt.Errorf("duplicate webhook name %q in %s and %s", comp.Name, prev, fp)
		}
		if comp.Name != "" {
			seenNames[comp.Name] = fp
		}
		compiledList = append(compiledList, comp)
	}
	return compiledList, nil
}

func webhookConfirmFolderSync(folder string, count int, publish, confirmed, jsonOut bool, in io.Reader, out io.Writer) bool {
	if confirmed || jsonOut {
		return true
	}
	fmt.Fprintf(out, "Sync %s from %s", countOf(count, "webhook handler"), relPath(folder))
	if publish {
		fmt.Fprint(out, " and publish live")
	}
	fmt.Fprint(out, "? [y/N] ")
	reader := bufio.NewReader(in)
	line, _ := reader.ReadString('\n')
	if !strings.HasSuffix(line, "\n") {
		fmt.Fprintln(out)
	}
	ans := strings.ToLower(strings.TrimSpace(line))
	if ans != "y" && ans != "yes" {
		fmt.Fprintln(out, "Cancelled; nothing was uploaded.")
		return false
	}
	return true
}

func (c client) webhookExecuteFolderSync(ctx context.Context, compiledList []compiledWebhook, publish, force, jsonOut bool, team string, out io.Writer) ([]json.RawMessage, error) {
	var results []json.RawMessage
	for _, comp := range compiledList {
		if jsonOut {
			var buf strings.Builder
			if err := c.webhookSyncFileCmd(ctx, comp.File, publish, force, true, team, &buf); err != nil {
				return nil, err
			}
			results = append(results, json.RawMessage(strings.TrimSpace(buf.String())))
		} else {
			if err := c.webhookSyncFileCmd(ctx, comp.File, publish, force, false, team, out); err != nil {
				return nil, err
			}
		}
	}
	return results, nil
}

func (c client) webhookPublishCmd(ctx context.Context, name string, version int, jsonOut bool, out io.Writer) error {
	body, _ := json.Marshal(map[string]any{"status": "live"})
	path := fmt.Sprintf("/v1/webhooks/%s/versions/%d/status", url.PathEscape(strings.TrimSpace(name)), version)
	rawResp, err := c.request(ctx, http.MethodPost, path, "application/json", body)
	if err != nil {
		return err
	}
	if jsonOut {
		_, err := out.Write(append(rawResp, '\n'))
		return err
	}
	fmt.Fprintf(out, "Published %s v%d (live)\n", name, version)
	return nil
}
