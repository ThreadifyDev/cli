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

func runWebhookCommand(ctx context.Context, action string, args []string, in io.Reader, out, stderr io.Writer) error {
	if action == "" || action == "help" || action == "--help" || action == "-h" || action == "-help" {
		err := writeWrappedHelp(out, webhookHelp)
		return err
	}
	switch action {
	case "init", "pull", "diff", "test", "sync", "publish", "list":
	default:
		return fmt.Errorf("unknown webhook subcommand %q; run `threadify webhook help`", action)
	}

	f := flag.NewFlagSet("threadify webhook "+action, flag.ContinueOnError)
	f.SetOutput(stderr)
	cf := clientFlags{timeout: 60 * time.Second}
	addClientFlags(f, &cf)
	jsonOut := f.Bool("json", false, "output JSON")
	dir := f.String("dir", "", "target directory")
	version := f.Int("version", 0, "webhook handler version")
	against := f.Int("against", 0, "compare against specific version")
	publish := f.Bool("publish", false, "publish synced webhook handler straight to live")
	yes := f.Bool("yes", false, "confirm prompts without asking")
	yesShort := f.Bool("y", false, "same as --yes")
	force := f.Bool("force", false, "override local or remote conflicts")
	team := f.String("team", "", "team slug")
	eventFlag := f.String("event", "", "target <service>.<event> for webhook test")
	payloadFlag := f.String("payload", "{}", "JSON object or @filepath for webhook test")
	f.Usage = func() { fmt.Fprint(stderr, webhookHelp) }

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
	pos := f.Args()

	if action == "init" {
		if len(pos) > 1 {
			return fmt.Errorf("webhook init accepts at most one name, for example: threadify webhook init stripe-charges")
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
			return c.webhookSetup(ctx, targetDir, *team, *jsonOut, out)
		}
		targetDir := *dir
		if targetDir == "" {
			targetDir = defaultWebhooksDir
		}
		if err := webhookInit(pos[0], targetDir, *jsonOut, out); err != nil {
			return err
		}
		var connected *client
		if c, err := resolveClient(cf); err == nil {
			connected = &c
		}
		autoWebhookSetupWithTeam(ctx, connected, targetDir, *team, stderr)
		return nil
	}

	c, err := resolveClient(cf)
	if err != nil {
		return err
	}

	switch action {
	case "list":
		return c.webhookListCmd(ctx, *team, *jsonOut, out)
	case "pull":
		targetDir := *dir
		if targetDir == "" {
			targetDir = defaultWebhooksDir
		}
		name := ""
		if len(pos) > 0 {
			name = pos[0]
		}
		if len(pos) > 1 {
			return fmt.Errorf("webhook pull accepts at most one webhook name")
		}
		autoWebhookSetupWithTeam(ctx, &c, targetDir, *team, stderr)
		return c.webhookPullCmd(ctx, name, *version, targetDir, *force, *jsonOut, out)
	case "diff":
		return c.webhookDiffCmd(ctx, pos, *against, *jsonOut, out)
	case "test":
		if len(pos) != 1 {
			return fmt.Errorf("webhook test requires a .webhook.ts file path")
		}
		autoWebhookSetupWithTeam(ctx, &c, filepath.Dir(pos[0]), *team, stderr)
		return c.webhookTestCmd(ctx, pos[0], *eventFlag, *payloadFlag, *team, *jsonOut, out)
	case "sync":
		if len(pos) > 1 {
			return fmt.Errorf("webhook sync takes one .webhook.ts file or a folder of webhooks")
		}
		target := defaultWebhooksDir
		if len(pos) == 1 {
			target = pos[0]
		}
		confirmed := *yes || *yesShort
		if isDir(target) {
			autoWebhookSetupWithTeam(ctx, &c, target, *team, stderr)
			return c.webhookSyncFolderCmd(ctx, target, *publish, confirmed, *force, *jsonOut, *team, in, out)
		}
		autoWebhookSetupWithTeam(ctx, &c, filepath.Dir(target), *team, stderr)
		return c.webhookSyncFileCmd(ctx, target, *publish, *force, *jsonOut, *team, out)
	case "publish":
		if len(pos) != 1 {
			return fmt.Errorf("webhook publish requires a webhook name, for example: threadify webhook publish stripe-charges --version 1")
		}
		if *version <= 0 {
			return fmt.Errorf("webhook publish requires --version N (positive integer)")
		}
		return c.webhookPublishCmd(ctx, pos[0], *version, *jsonOut, out)
	default:
		return fmt.Errorf("unknown webhook subcommand %q", action)
	}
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
	var names []string
	if strings.TrimSpace(name) != "" {
		names = []string{strings.TrimSpace(name)}
	} else {
		items, err := c.fetchWebhookHandlers(ctx, "")
		if err != nil {
			return err
		}
		for _, it := range items {
			names = append(names, it.Name)
		}
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	var pulled []map[string]any
	for _, n := range names {
		_, ver, err := c.fetchWebhookVersion(ctx, n, version)
		if err != nil {
			return err
		}
		target := filepath.Join(dir, n+".webhook.ts")
		if !force {
			if existing, rErr := os.ReadFile(target); rErr == nil {
				localHash := localSourceHash(string(existing))
				if entry, ok := lock.Webhooks[n]; ok && entry.ContentHash != "" && localHash != entry.ContentHash && localHash != ver.ContentHash {
					return fmt.Errorf("%s has unsynced local changes; pass --force to overwrite", target)
				}
			}
		}
		if err := os.WriteFile(target, []byte(ver.Source), 0644); err != nil {
			return err
		}
		lock.Webhooks[n] = webhookLockEntry{
			Name:        n,
			File:        target,
			BaseVersion: ver.Version,
			ContentHash: ver.ContentHash,
			SyncedAt:    time.Now().UTC(),
		}
		pulled = append(pulled, map[string]any{"name": n, "version": ver.Version, "file": target})
	}
	_ = writeWebhookLock(webhookLockPath, lock)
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
		leftName, leftVer, err1 := splitNameAtVersion(pos[0])
		rightName, rightVer, err2 := splitNameAtVersion(pos[1])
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
	if len(pos) != 1 {
		return fmt.Errorf("webhook diff expects <file> [--against N] or <name@v1> <name@v2>")
	}
	comp, err := compileWebhookFile(pos[0])
	if err != nil {
		return err
	}
	if comp.Name == "" {
		return fmt.Errorf("could not extract webhook(...) name from %s", pos[0])
	}
	_, remoteVer, err := c.fetchWebhookVersion(ctx, comp.Name, against)
	if err != nil {
		var he *httpError
		if errors.As(err, &he) && he.Status == http.StatusNotFound {
			if jsonOut {
				return encodeJSON(out, map[string]any{"name": comp.Name, "new": true, "changed": true})
			}
			fmt.Fprintf(out, "%s is a new webhook handler (not yet on Engine).\n", comp.Name)
			return nil
		}
		return err
	}
	diffText := unifiedTextDiff(fmt.Sprintf("%s@v%d (remote)", comp.Name, remoteVer.Version), remoteVer.Source, pos[0]+" (local)", comp.Source)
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

func (c client) webhookTestCmd(ctx context.Context, filePath, eventPath, payloadArg, team string, jsonOut bool, out io.Writer) error {
	comp, err := compileWebhookFile(filePath)
	if err != nil {
		return err
	}
	rawPayload := strings.TrimSpace(payloadArg)
	if strings.HasPrefix(rawPayload, "@") {
		bytesFromFile, rErr := os.ReadFile(strings.TrimPrefix(rawPayload, "@"))
		if rErr != nil {
			return fmt.Errorf("read payload file: %w", rErr)
		}
		rawPayload = string(bytesFromFile)
	}
	if rawPayload == "" {
		rawPayload = "{}"
	}
	var payloadMap map[string]any
	if err := json.Unmarshal([]byte(rawPayload), &payloadMap); err != nil || payloadMap == nil {
		return fmt.Errorf("--payload must be a JSON object (or @path/to/payload.json)")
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
	var parsed struct {
		Handler struct {
			Name   string   `json:"name"`
			Events []string `json:"events"`
		} `json:"handler"`
		Event  string `json:"event"`
		Output struct {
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
		ThreadResolution *struct {
			Action   string `json:"action"`
			ThreadID string `json:"threadId"`
			Contract string `json:"contract"`
			Label    string `json:"label"`
			Rulebook string `json:"rulebook"`
			General  bool   `json:"general"`
		} `json:"threadResolution"`
	}
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		return err
	}
	fmt.Fprintf(out, "%s: %s would record step %s (%s, %dms, nothing was sent)\n",
		parsed.Handler.Name, parsed.Event, parsed.Output.Step, parsed.Output.Status, parsed.Output.DurationMs)
	if parsed.Output.Thread.Value != "" {
		match := fmt.Sprintf("%s=%s", parsed.Output.Thread.RefKey, parsed.Output.Thread.Value)
		if parsed.Output.Thread.Rulebook != "" {
			match += " (new threads use rulebook " + parsed.Output.Thread.Rulebook + ")"
		}
		fmt.Fprintf(out, "  Thread    %s\n", match)
	} else {
		fmt.Fprintln(out, "  Thread    a new thread for every event")
	}
	if res := parsed.ThreadResolution; res != nil {
		if res.Action == "join_existing" && res.ThreadID != "" {
			desc := "general thread"
			if res.Contract != "" {
				desc = "rulebook: " + res.Contract
			}
			if res.Label != "" {
				desc += ", label: " + res.Label
			}
			fmt.Fprintf(out, "  Lookup    joins existing thread %s (%s)\n", shortID(res.ThreadID), desc)
		} else if res.Action == "start_new" {
			if res.Rulebook != "" {
				fmt.Fprintf(out, "  Lookup    no match, starts a new thread under %s\n", res.Rulebook)
			} else {
				fmt.Fprintln(out, "  Lookup    no match, starts a new thread")
			}
		}
	}
	if len(parsed.Output.Context) > 0 {
		ctxMap := map[string]any{}
		for k, v := range parsed.Output.Context {
			ctxMap[k] = v
		}
		fmt.Fprintf(out, "  Context   %s\n", refsText(ctxMap))
	}
	if len(parsed.Output.Refs) > 0 {
		refMap := map[string]any{}
		for k, v := range parsed.Output.Refs {
			refMap[k] = v
		}
		fmt.Fprintf(out, "  Refs      %s\n", refsText(refMap))
	}
	return nil
}

func (c client) webhookSyncFileCmd(ctx context.Context, filePath string, publish, force, jsonOut bool, team string, out io.Writer) error {
	comp, err := compileWebhookFile(filePath)
	if err != nil {
		return err
	}
	lock, _ := readWebhookLock(webhookLockPath)
	if !force && comp.Name != "" {
		if entry, ok := lock.Webhooks[comp.Name]; ok && entry.BaseVersion > 0 {
			if remoteH, _, rErr := c.fetchWebhookVersion(ctx, comp.Name, 0); rErr == nil && remoteH.LatestVersion > entry.BaseVersion {
				return fmt.Errorf("remote webhook %q is at v%d (local base is v%d); run `threadify webhook pull %s` or pass --force",
					comp.Name, remoteH.LatestVersion, entry.BaseVersion, comp.Name)
			}
		}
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

	if jsonOut {
		_, err := out.Write(append(rawResp, '\n'))
		return err
	}
	if res.Created && res.Version.Status == "live" {
		fmt.Fprintf(out, "Published %s v%d (live)\n", res.Handler.Name, res.Version.Version)
	} else if res.Created {
		fmt.Fprintf(out, "Uploaded %s v%d as a %s\n", res.Handler.Name, res.Version.Version, res.Version.Status)
	} else {
		fmt.Fprintf(out, "%s is up to date (v%d, %s)\n", res.Handler.Name, res.Version.Version, res.Version.Status)
	}
	if len(res.Version.Events) > 0 {
		fmt.Fprintf(out, "  Events  %s\n", strings.Join(res.Version.Events, ", "))
	}
	return nil
}

func (c client) webhookSyncFolderCmd(ctx context.Context, folder string, publish, confirmed, force, jsonOut bool, team string, in io.Reader, out io.Writer) error {
	var files []string
	err := filepath.WalkDir(folder, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if d.Name() == "node_modules" || strings.HasPrefix(d.Name(), ".") {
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
		return err
	}
	sort.Strings(files)
	if len(files) == 0 {
		return fmt.Errorf("no .webhook.ts files found in %s", folder)
	}

	compiledList := make([]compiledWebhook, 0, len(files))
	seenNames := map[string]string{}
	for _, fp := range files {
		comp, cErr := compileWebhookFile(fp)
		if cErr != nil {
			return cErr
		}
		if prev, dup := seenNames[comp.Name]; dup && comp.Name != "" {
			return fmt.Errorf("duplicate webhook name %q in %s and %s", comp.Name, prev, fp)
		}
		if comp.Name != "" {
			seenNames[comp.Name] = fp
		}
		compiledList = append(compiledList, comp)
	}

	if !confirmed && !jsonOut {
		fmt.Fprintf(out, "Sync %s from %s", countOf(len(compiledList), "webhook handler"), relPath(folder))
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
			return nil
		}
	}

	var results []json.RawMessage
	for _, comp := range compiledList {
		if jsonOut {
			var buf strings.Builder
			if err := c.webhookSyncFileCmd(ctx, comp.File, publish, force, true, team, &buf); err != nil {
				return err
			}
			results = append(results, json.RawMessage(strings.TrimSpace(buf.String())))
		} else {
			if err := c.webhookSyncFileCmd(ctx, comp.File, publish, force, false, team, out); err != nil {
				return err
			}
		}
	}
	if jsonOut {
		return encodeJSON(out, map[string]any{"synced": results})
	}
	return nil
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
