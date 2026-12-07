package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	defaultWebhooksDir = "threadify/webhooks"
	webhookLockPath    = ".threadify/webhooks.lock.json"
)

const webhookEditorConfig = `{
  "compilerOptions": {
    "target": "ES2020",
    "module": "ESNext",
    "moduleResolution": "Bundler",
    "strict": true,
    "noEmit": true
  },
  "include": ["./webhooks.d.ts", "./types/**/*.d.ts", "../**/*.webhook.ts"],
  "exclude": ["../node_modules"]
}
`

const fallbackWebhookEventsDTS = `// Auto-generated placeholder for @threadify/webhooks WebhookEvents.
// Connect a webhook provider (e.g. Fused, Nango) in /u/connectors and run ` + "`threadify webhook init`" + ` to populate typed events.

import "@threadify/webhooks";

declare module "@threadify/webhooks" {
  interface WebhookEvents {}
}
`

func webhookDirEditorConfig(typesPath, fusedTypesGlob string) string {
	return fmt.Sprintf(`{
  "compilerOptions": {
    "target": "ES2020",
    "module": "ESNext",
    "moduleResolution": "Bundler",
    "strict": true,
    "noEmit": true
  },
  "include": [%q, %q, "./**/*.webhook.ts"]
}
`, typesPath, fusedTypesGlob)
}

type webhookLockEntry struct {
	Name        string    `json:"name"`
	File        string    `json:"file"`
	BaseVersion int       `json:"baseVersion"`
	ContentHash string    `json:"contentHash"`
	SyncedAt    time.Time `json:"syncedAt"`
}

type webhookLockFile struct {
	Version  int                         `json:"version"`
	Webhooks map[string]webhookLockEntry `json:"webhooks"`
}

func readWebhookLock(path string) (webhookLockFile, error) {
	lock := webhookLockFile{Version: 1, Webhooks: map[string]webhookLockEntry{}}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return lock, nil
	}
	if err != nil {
		return lock, err
	}
	if err := json.Unmarshal(data, &lock); err != nil {
		return lock, err
	}
	if lock.Webhooks == nil {
		lock.Webhooks = map[string]webhookLockEntry{}
	}
	return lock, nil
}

func writeWebhookLock(path string, lock webhookLockFile) error {
	if lock.Version == 0 {
		lock.Version = 1
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(lock, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0644)
}

func webhookInit(name, dir string, jsonOut bool, out io.Writer) error {
	if !scaffoldName.MatchString(name) {
		return fmt.Errorf("use a webhook name starting with a letter or number and containing only letters, numbers, underscores or hyphens")
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	target := filepath.Join(dir, name+".webhook.ts")
	file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if os.IsExist(err) {
		return fmt.Errorf("%s already exists; choose another name or edit the existing file", target)
	}
	if err != nil {
		return err
	}

	source := fmt.Sprintf(`import { webhook } from "@threadify/webhooks";

// Route one or more provider "<service>.<event>" webhook paths through a single action function.
// Connected providers filter server-side to these exact events; every delivered event contributes a step onto a thread.
export default webhook(%q, {
  description: "%s inbound webhook handler",
  on: ["stripe.charge.disputed", "stripe.charge.succeeded"],
  handle(event) {
    const obj = event.body?.data?.object ?? {};
    const disputed = event.event === "charge.disputed";
    const orderId = String(obj.metadata?.order_id ?? obj.id ?? "");

    return {
      thread: orderId ? { ref: "order_id", value: orderId } : undefined,
      step: disputed ? "charge_disputed" : "charge_succeeded",
      status: disputed ? "failed" : "success",
      context: {
        chargeId: obj.id,
        amount: obj.amount,
        currency: obj.currency,
      },
    };
  },
});
`, name, titleFromSlug(name))

	_, writeErr := io.WriteString(file, source)
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	if jsonOut {
		return encodeJSON(out, map[string]any{"name": name, "file": target, "created": true})
	}
	fmt.Fprintf(out, "Created %s (local only).\n", target)
	fmt.Fprintf(out, "Dry-run with: threadify webhook test %q --event stripe.charge.disputed --payload '{\"data\":{\"object\":{\"id\":\"ch_1\",\"amount\":4200,\"metadata\":{\"order_id\":\"ord_1\"}}}}'\n", target)
	fmt.Fprintf(out, "Deploy live with: threadify webhook sync %q --publish\n", target)
	return nil
}

type webhookEventTypesDTO struct {
	Connected bool     `json:"connected"`
	Sources   []string `json:"sources"`
	Events    []string `json:"events"`
	Types     string   `json:"types"`
}

func (c client) webhooksSdk(ctx context.Context) (string, string, error) {
	status, hdr, data, err := c.requestRaw(ctx, http.MethodGet, "/webhooks/sdk", "", nil)
	if err != nil {
		return "", "", err
	}
	if status < 200 || status >= 300 {
		return "", "", &httpError{Status: status, Body: string(data)}
	}
	return string(data), strings.TrimSpace(hdr.Get("ETag")), nil
}

func (c client) fetchWebhookEventTypes(ctx context.Context, team string) (webhookEventTypesDTO, error) {
	q := ""
	if strings.TrimSpace(team) != "" {
		q = "?team=" + url.QueryEscape(strings.TrimSpace(team))
	}
	raw, err := c.request(ctx, http.MethodGet, "/v1/webhooks/types"+q, "", nil)
	if err != nil {
		return webhookEventTypesDTO{}, err
	}
	var out webhookEventTypesDTO
	if err := json.Unmarshal(raw, &out); err != nil {
		return webhookEventTypesDTO{}, err
	}
	return out, nil
}

type webhookSetupResult struct {
	TypesFile              string   `json:"typesFile"`
	EventTypesFile         string   `json:"eventTypesFile,omitempty"`
	ProvidersConnected     bool     `json:"providersConnected,omitempty"`
	Sources                []string `json:"sources,omitempty"`
	EventCount             int      `json:"eventCount,omitempty"`
	ETag                   string   `json:"etag"`
	Source                 string   `json:"source"`
	TSConfigFile           string   `json:"tsconfigFile"`
	TSConfigCreated        bool     `json:"tsconfigCreated"`
	WebhookTSConfigFile    string   `json:"webhookTsconfigFile,omitempty"`
	WebhookTSConfigCreated bool     `json:"webhookTsconfigCreated,omitempty"`
	typesInstalled         bool
}

func (c client) webhookSetup(ctx context.Context, projectDir, team string, jsonOut bool, out io.Writer) error {
	whDir := ""
	if info, err := os.Stat(filepath.Join(projectDir, defaultWebhooksDir)); err == nil && info.IsDir() {
		whDir = filepath.Join(projectDir, defaultWebhooksDir)
	}
	var clientPtr *client
	if c.base != "" {
		clientPtr = &c
	}
	result, err := installWebhookEditorFilesWithTeam(ctx, clientPtr, projectDir, whDir, team, true)
	if err != nil {
		return err
	}
	if jsonOut {
		return encodeJSON(out, result)
	}
	fmt.Fprintf(out, "Installed @threadify/webhooks types at %s (%s)\n", result.TypesFile, result.Source)
	if result.EventTypesFile != "" {
		if result.ProvidersConnected {
			fmt.Fprintf(out, "Generated webhook event types (%d events) at %s\n", result.EventCount, result.EventTypesFile)
		} else {
			fmt.Fprintf(out, "Installed webhook event type stub at %s\n", result.EventTypesFile)
		}
	}
	if result.TSConfigCreated {
		fmt.Fprintf(out, "Created %s for editor autocomplete.\n", result.TSConfigFile)
	}
	if result.WebhookTSConfigCreated {
		fmt.Fprintf(out, "Created %s so editors resolve @threadify/webhooks.\n", result.WebhookTSConfigFile)
	}
	return nil
}

func autoWebhookSetupWithTeam(ctx context.Context, c *client, whDir, team string, stderr io.Writer) {
	projectDir, err := webhookEditorProjectDir(whDir)
	if err == nil {
		setupCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		var result webhookSetupResult
		result, err = installWebhookEditorFilesWithTeam(setupCtx, c, projectDir, whDir, team, c != nil && c.base != "" && c.key != "")
		if err == nil && result.typesInstalled {
			fmt.Fprintf(stderr, "Installed editor types at %s\n", result.TypesFile)
		}
		if err == nil && result.WebhookTSConfigCreated {
			fmt.Fprintf(stderr, "Created %s so editors resolve @threadify/webhooks\n", result.WebhookTSConfigFile)
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "Editor setup deferred: %v\n", err)
	}
}

func installWebhookEditorFilesWithTeam(ctx context.Context, c *client, projectDir, whDir, team string, refresh bool) (webhookSetupResult, error) {
	sdkDir := filepath.Join(projectDir, ".threadify")
	typesDir := filepath.Join(sdkDir, "types")
	result := webhookSetupResult{
		TypesFile:      filepath.Join(sdkDir, "webhooks.d.ts"),
		EventTypesFile: filepath.Join(typesDir, "webhook-events.d.ts"),
		TSConfigFile:   filepath.Join(sdkDir, "webhooks.tsconfig.json"),
	}
	_, err := os.Stat(result.TypesFile)
	if err != nil && !os.IsNotExist(err) {
		return result, err
	}
	if refresh || os.IsNotExist(err) {
		types, etag := "", ""
		source := "embedded"
		if c != nil && c.base != "" {
			if downloaded, dlEtag, dlErr := c.webhooksSdk(ctx); dlErr == nil && strings.TrimSpace(downloaded) != "" {
				types = downloaded
				etag = dlEtag
				source = "engine"
			}
		}
		if strings.TrimSpace(types) == "" {
			types = embeddedWebhooksDTS
			sum := sha256.Sum256([]byte(types))
			etag = `"` + hex.EncodeToString(sum[:8]) + `"`
			source = "embedded"
		}
		if err := os.MkdirAll(sdkDir, 0755); err != nil {
			return result, err
		}
		existingTypes, readErr := os.ReadFile(result.TypesFile)
		if readErr != nil || string(existingTypes) != types {
			result.typesInstalled, err = writeRuleEditorFile(result.TypesFile, []byte(types), true)
			if err != nil {
				return result, err
			}
		}
		if result.typesInstalled && etag != "" {
			if _, err := writeRuleEditorFile(filepath.Join(sdkDir, "webhooks-sdk.etag"), []byte(etag+"\n"), true); err != nil {
				return result, err
			}
		}
		result.ETag = etag
		result.Source = source
	} else {
		result.Source = "existing"
		if etag, err := os.ReadFile(filepath.Join(sdkDir, "webhooks-sdk.etag")); err == nil {
			result.ETag = strings.TrimSpace(string(etag))
		}
	}

	if err := os.MkdirAll(typesDir, 0755); err != nil {
		return result, err
	}
	_, eventStatErr := os.Stat(result.EventTypesFile)
	if refresh || os.IsNotExist(eventStatErr) {
		eventDTS := fallbackWebhookEventsDTS
		if c != nil && c.base != "" && c.key != "" {
			if info, fErr := c.fetchWebhookEventTypes(ctx, team); fErr == nil && strings.TrimSpace(info.Types) != "" {
				eventDTS = info.Types
				result.ProvidersConnected = info.Connected
				result.Sources = info.Sources
				result.EventCount = len(info.Events)
			}
		}
		if _, err := writeRuleEditorFile(result.EventTypesFile, []byte(eventDTS), refresh); err != nil {
			return result, err
		}
	}

	result.TSConfigCreated, err = writeRuleEditorFile(result.TSConfigFile, []byte(webhookEditorConfig), refresh)
	if err != nil {
		return result, err
	}
	ensureProjectTSConfigIncludesTypes(projectDir)
	result.WebhookTSConfigFile, result.WebhookTSConfigCreated, err = installWebhookDirConfig(projectDir, whDir, result.TypesFile)
	return result, err
}

func installWebhookDirConfig(projectDir, whDir, typesFile string) (string, bool, error) {
	if whDir == "" {
		return "", false, nil
	}
	project, err := filepath.Abs(projectDir)
	if err != nil {
		return "", false, err
	}
	dir, err := filepath.Abs(whDir)
	if err != nil {
		return "", false, err
	}
	rel, err := filepath.Rel(project, dir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		return "", false, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || strings.HasSuffix(name, ".webhook.ts") {
			continue
		}
		switch filepath.Ext(name) {
		case ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs":
			return "", false, nil
		}
	}
	absTypesFile, err := filepath.Abs(typesFile)
	if err != nil {
		return "", false, err
	}
	typesRel, err := filepath.Rel(dir, absTypesFile)
	if err != nil {
		return "", false, err
	}
	typesDirRel, err := filepath.Rel(dir, filepath.Join(filepath.Dir(absTypesFile), "types"))
	if err != nil {
		return "", false, err
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", false, err
	}
	target := filepath.Join(dir, "tsconfig.json")
	created, err := writeRuleEditorFile(
		target,
		[]byte(webhookDirEditorConfig(filepath.ToSlash(typesRel), filepath.ToSlash(typesDirRel)+"/**/*.d.ts")),
		false,
	)
	return target, created, err
}

func webhookEditorProjectDir(whDir string) (string, error) {
	start, err := filepath.Abs(whDir)
	if err != nil {
		return "", err
	}
	for current := start; ; current = filepath.Dir(current) {
		for _, marker := range []string{".threadify", ".git"} {
			if _, err := os.Stat(filepath.Join(current, marker)); err == nil {
				return current, nil
			}
		}
		parent := filepath.Dir(current)
		if filepath.Base(current) == "webhooks" && filepath.Base(parent) == "threadify" {
			return filepath.Dir(parent), nil
		}
		if parent == current {
			break
		}
	}
	if cwd, err := os.Getwd(); err == nil {
		if rel, err := filepath.Rel(cwd, start); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return cwd, nil
		}
	}
	return start, nil
}
