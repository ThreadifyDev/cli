package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const jobEditorConfig = `{
  "compilerOptions": {
    "target": "ES2020",
    "module": "ESNext",
    "moduleResolution": "Bundler",
    "strict": true,
    "noEmit": true
  },
  "include": ["./jobs.d.ts", "./types/**/*.d.ts", "../**/*.job.ts"],
  "exclude": ["../node_modules"]
}
`

const fallbackFusedOperationsDTS = `// Auto-generated placeholder for @threadify/jobs FusedOperations.
// Connect a Fused App in Settings -> Engine & AI -> Connector providers and run ` + "`threadify job init`" + ` to populate typed operations.

import "@threadify/jobs";

declare module "@threadify/jobs" {
  interface FusedOperations {}
}
`

const fallbackJobEventsDTS = `// Auto-generated placeholder for @threadify/jobs JobEvents.
// Connect Fused or Nango in Settings -> Engine & AI -> Connector providers and run ` + "`threadify job init`" + ` to populate typed inbound events.

import "@threadify/jobs";

declare module "@threadify/jobs" {
  interface JobEvents {}
}
`

type jobEventsGraphQLDTO struct {
	Connected bool     `json:"connected"`
	Sources   []string `json:"sources"`
	Events    []string `json:"events"`
	Types     string   `json:"types"`
}

func teamGraphQLVars(team string) map[string]any {
	if trimmed := strings.TrimSpace(team); trimmed != "" {
		return map[string]any{"team": trimmed}
	}
	return map[string]any{}
}

func (c client) fetchJobEvents(ctx context.Context, team string) (jobEventsGraphQLDTO, error) {
	const query = `query JobEvents($team: String) { jobEvents(team: $team) }`
	raw, err := c.graphql(ctx, query, teamGraphQLVars(team))
	if err != nil {
		return jobEventsGraphQLDTO{}, err
	}
	var out struct {
		JobEvents jobEventsGraphQLDTO `json:"jobEvents"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return jobEventsGraphQLDTO{}, err
	}
	return out.JobEvents, nil
}

type fusedOpenAPIGraphQLDTO struct {
	Connected          bool   `json:"connected"`
	AppName            string `json:"appName"`
	ActiveVersionID    string `json:"activeVersionId"`
	ActiveVersionLabel string `json:"activeVersionLabel"`
	Operations         []struct {
		Name string `json:"name"`
		Kind string `json:"kind"`
	} `json:"operations"`
	Types string `json:"types"`
}

func (c client) fetchFusedOpenAPI(ctx context.Context, team string) (fusedOpenAPIGraphQLDTO, error) {
	const query = `query FusedOpenAPI($team: String) { fusedOpenApi(team: $team) }`
	raw, err := c.graphql(ctx, query, teamGraphQLVars(team))
	if err != nil {
		return fusedOpenAPIGraphQLDTO{}, err
	}
	var out struct {
		FusedOpenAPI fusedOpenAPIGraphQLDTO `json:"fusedOpenApi"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return fusedOpenAPIGraphQLDTO{}, err
	}
	return out.FusedOpenAPI, nil
}

func jobDirEditorConfig(typesPath, fusedTypesGlob string) string {
	return fmt.Sprintf(`{
  "compilerOptions": {
    "target": "ES2020",
    "module": "ESNext",
    "moduleResolution": "Bundler",
    "strict": true,
    "noEmit": true
  },
  "include": [%q, %q, "./**/*.job.ts"]
}
`, typesPath, fusedTypesGlob)
}

type jobSetupResult struct {
	TypesFile           string `json:"typesFile"`
	FusedTypesFile      string `json:"fusedTypesFile,omitempty"`
	FusedConnected      bool   `json:"fusedConnected,omitempty"`
	FusedAppName        string `json:"fusedAppName,omitempty"`
	FusedOperationCount int    `json:"fusedOperationCount,omitempty"`
	EventTypesFile      string `json:"eventTypesFile,omitempty"`
	EventsConnected     bool   `json:"eventsConnected,omitempty"`
	EventCount          int    `json:"eventCount,omitempty"`
	ETag                string `json:"etag"`
	Source              string `json:"source"`
	TSConfigFile        string `json:"tsconfigFile"`
	TSConfigCreated     bool   `json:"tsconfigCreated"`
	JobTSConfigFile     string `json:"jobTsconfigFile,omitempty"`
	JobTSConfigCreated  bool   `json:"jobTsconfigCreated,omitempty"`
	typesInstalled      bool
}

type jobEditorOptions struct {
	team     string
	provider string
	refresh  bool
}

func jobSetupEditorFiles(result jobSetupResult) []editorFile {
	files := []editorFile{{path: result.TypesFile}}
	if result.FusedTypesFile != "" {
		note := "Fused not connected (stub)"
		if result.FusedConnected {
			note = countOf(result.FusedOperationCount, "Fused operation")
		}
		files = append(files, editorFile{result.FusedTypesFile, note})
	}
	if result.EventTypesFile != "" {
		note := "no connected event provider (stub)"
		if result.EventsConnected {
			note = countOf(result.EventCount, "provider event")
		}
		files = append(files, editorFile{result.EventTypesFile, note})
	}
	if result.TSConfigCreated {
		files = append(files, editorFile{result.TSConfigFile, "created"})
	}
	if result.JobTSConfigCreated {
		files = append(files, editorFile{result.JobTSConfigFile, "created"})
	}
	return files
}

func (c client) jobSetup(ctx context.Context, projectDir string, options jobEditorOptions, jsonOut bool, out io.Writer) error {
	wfDir := ""
	if info, err := os.Stat(filepath.Join(projectDir, defaultJobsDir)); err == nil && info.IsDir() {
		wfDir = filepath.Join(projectDir, defaultJobsDir)
	}
	var clientPtr *client
	if c.base != "" {
		clientPtr = &c
	}
	options.refresh = true
	result, err := installJobEditorFilesWithOptions(ctx, clientPtr, projectDir, wfDir, options)
	if err != nil {
		return err
	}
	if jsonOut {
		return encodeJSON(out, result)
	}
	printEditorSetup(out, "@threadify/jobs", jobSetupEditorFiles(result))
	return nil
}

func autoJobSetup(ctx context.Context, c *client, wfDir string, stderr io.Writer) {
	autoJobSetupWithOptions(ctx, c, wfDir, jobEditorOptions{}, stderr)
}

func autoJobSetupWithOptions(ctx context.Context, c *client, wfDir string, options jobEditorOptions, stderr io.Writer) {
	projectDir, err := jobEditorProjectDir(wfDir)
	if err == nil {
		setupCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		var result jobSetupResult
		options.refresh = c != nil && c.base != "" && c.key != ""
		result, err = installJobEditorFilesWithOptions(setupCtx, c, projectDir, wfDir, options)
		if err == nil && result.typesInstalled {
			logf(stderr, "Installed editor types at %s\n", result.TypesFile)
		}
		if err == nil && result.JobTSConfigCreated {
			logf(stderr, "Created %s so editors resolve @threadify/jobs\n", result.JobTSConfigFile)
		}
	}
	if err != nil {
		logf(stderr, "Editor setup deferred: %v\n", err)
	}
}

func installJobEditorFiles(ctx context.Context, c *client, projectDir, wfDir string, refresh bool) (jobSetupResult, error) {
	return installJobEditorFilesWithOptions(ctx, c, projectDir, wfDir, jobEditorOptions{refresh: refresh})
}

func installJobEditorFilesWithOptions(ctx context.Context, c *client, projectDir, wfDir string, options jobEditorOptions) (jobSetupResult, error) {
	sdkDir := filepath.Join(projectDir, ".threadify")
	typesDir := filepath.Join(sdkDir, "types")
	result := jobSetupResult{
		TypesFile:    filepath.Join(sdkDir, "jobs.d.ts"),
		TSConfigFile: filepath.Join(sdkDir, "jobs.tsconfig.json"),
	}
	if err := jobInstallCoreTypes(ctx, c, sdkDir, options.refresh, &result); err != nil {
		return result, err
	}
	if err := jobInstallFusedTypes(ctx, c, typesDir, options, &result); err != nil {
		return result, err
	}
	if err := jobInstallEventTypes(ctx, c, typesDir, options, &result); err != nil {
		return result, err
	}

	var err error
	result.TSConfigCreated, err = writeRuleEditorFile(result.TSConfigFile, []byte(jobEditorConfig), options.refresh)
	if err != nil {
		return result, err
	}
	_, _, _ = syncRulebookJobsTypes(ctx, c, projectDir, options.refresh)
	ensureProjectTSConfigIncludesTypes(projectDir)
	result.JobTSConfigFile, result.JobTSConfigCreated, err = installJobDirConfig(projectDir, wfDir, result.TypesFile)
	return result, err
}

func jobInstallCoreTypes(ctx context.Context, c *client, sdkDir string, refresh bool, result *jobSetupResult) error {
	_, err := os.Stat(result.TypesFile)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if refresh || os.IsNotExist(err) {
		types, etag, source := jobResolveCoreTypes(ctx, c)
		return jobWriteCoreTypes(sdkDir, types, etag, source, refresh, result)
	}
	result.Source = "existing"
	if etag, rErr := os.ReadFile(filepath.Join(sdkDir, "jobs-sdk.etag")); rErr == nil {
		result.ETag = strings.TrimSpace(string(etag))
	}
	return nil
}

func jobResolveCoreTypes(ctx context.Context, c *client) (types, etag, source string) {
	if c != nil && c.base != "" {
		if downloaded, dlEtag, dlErr := c.jobsSdk(ctx); dlErr == nil && strings.TrimSpace(downloaded) != "" {
			return downloaded, dlEtag, "engine"
		}
	}
	types = embeddedJobsDTS
	sum := sha256.Sum256([]byte(types))
	return types, `"` + hex.EncodeToString(sum[:8]) + `"`, "embedded"
}

func jobWriteCoreTypes(sdkDir, types, etag, source string, refresh bool, result *jobSetupResult) error {
	if err := os.MkdirAll(sdkDir, 0755); err != nil {
		return err
	}
	var err error
	result.typesInstalled, err = writeRuleEditorFile(result.TypesFile, []byte(types), refresh)
	if err != nil {
		return err
	}
	if result.typesInstalled && etag != "" {
		if _, err := writeRuleEditorFile(filepath.Join(sdkDir, "jobs-sdk.etag"), []byte(etag+"\n"), true); err != nil {
			return err
		}
	}
	result.ETag = etag
	result.Source = source
	return nil
}

func installOptionalTypesFile(targetPath string, refresh bool, resolve func() string) error {
	if err := os.MkdirAll(filepath.Dir(targetPath), 0755); err != nil {
		return err
	}
	if _, err := os.Stat(targetPath); !refresh && !os.IsNotExist(err) {
		return nil
	}
	_, err := writeRuleEditorFile(targetPath, []byte(resolve()), refresh)
	return err
}

func jobInstallFusedTypes(ctx context.Context, c *client, typesDir string, options jobEditorOptions, result *jobSetupResult) error {
	// Nango uses the shared SDK types; it has no Fused operation schema to fetch.
	if options.provider == "nango" {
		return nil
	}
	result.FusedTypesFile = filepath.Join(typesDir, "fused-operations.d.ts")
	return installOptionalTypesFile(result.FusedTypesFile, options.refresh, func() string {
		return jobResolveFusedTypes(ctx, c, options.team, result)
	})
}

func jobResolveFusedTypes(ctx context.Context, c *client, team string, result *jobSetupResult) string {
	if c != nil && c.base != "" && c.key != "" {
		if info, fErr := c.fetchFusedOpenAPI(ctx, team); fErr == nil && strings.TrimSpace(info.Types) != "" {
			result.FusedConnected = info.Connected
			result.FusedAppName = info.AppName
			result.FusedOperationCount = len(info.Operations)
			return info.Types
		}
	}
	return fallbackFusedOperationsDTS
}

func jobInstallEventTypes(ctx context.Context, c *client, typesDir string, options jobEditorOptions, result *jobSetupResult) error {
	result.EventTypesFile = filepath.Join(typesDir, "job-events.d.ts")
	return installOptionalTypesFile(result.EventTypesFile, options.refresh, func() string {
		return jobResolveEventTypes(ctx, c, options.team, result)
	})
}

func jobResolveEventTypes(ctx context.Context, c *client, team string, result *jobSetupResult) string {
	if c != nil && c.base != "" && c.key != "" {
		if info, err := c.fetchJobEvents(ctx, team); err == nil && strings.TrimSpace(info.Types) != "" {
			result.EventsConnected = info.Connected
			result.EventCount = len(info.Events)
			return info.Types
		}
	}
	return fallbackJobEventsDTS
}

// ensureProjectTSConfigIncludesTypes adds `.threadify/types` to an existing root `tsconfig.json`'s
// `include` array when `include` is explicitly present and does not yet mention `.threadify/types`.
func ensureProjectTSConfigIncludesTypes(projectDir string) {
	rootTSConfig := filepath.Join(projectDir, "tsconfig.json")
	raw, err := os.ReadFile(rootTSConfig)
	if err != nil {
		return
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil || doc == nil {
		return
	}
	incRaw, ok := doc["include"].([]any)
	if !ok {
		return
	}
	for _, entry := range incRaw {
		if s, ok := entry.(string); ok && strings.Contains(s, ".threadify/types") {
			return
		}
	}
	doc["include"] = append(incRaw, ".threadify/types/**/*.d.ts")
	updated, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(rootTSConfig, append(updated, '\n'), 0644)
}

// installJobDirConfig adds tsconfig.json to wfDir only when safe:
// never at project root, never over an existing file, and only in a folder
// containing no non-job .ts/.js files.
func installJobDirConfig(projectDir, wfDir, typesFile string) (string, bool, error) {
	dir, inside, err := resolveEditorSubdir(projectDir, wfDir)
	if err != nil || !inside {
		return "", false, err
	}
	hasOther, err := dirHasOtherScriptFiles(dir, ".job.ts")
	if err != nil || hasOther {
		return "", false, err
	}
	typesRel, typesDirRel, err := editorDirConfigPaths(dir, typesFile)
	if err != nil {
		return "", false, err
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", false, err
	}
	target := filepath.Join(dir, "tsconfig.json")
	created, err := writeRuleEditorFile(
		target,
		[]byte(jobDirEditorConfig(filepath.ToSlash(typesRel), filepath.ToSlash(typesDirRel)+"/**/*.d.ts")),
		false,
	)
	return target, created, err
}

func jobEditorProjectDir(wfDir string) (string, error) {
	return editorProjectDir(wfDir, "jobs")
}
