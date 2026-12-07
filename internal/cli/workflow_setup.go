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

const workflowEditorConfig = `{
  "compilerOptions": {
    "target": "ES2020",
    "module": "ESNext",
    "moduleResolution": "Bundler",
    "strict": true,
    "noEmit": true
  },
  "include": ["./workflows.d.ts", "./types/**/*.d.ts", "../**/*.workflow.ts"],
  "exclude": ["../node_modules"]
}
`

const fallbackFusedOperationsDTS = `// Auto-generated placeholder for @threadify/workflows FusedOperations.
// Connect a Fused App in /u/connectors/providers/fused and run ` + "`threadify workflow init`" + ` to populate typed operations.

import "@threadify/workflows";

declare module "@threadify/workflows" {
  interface FusedOperations {}
}
`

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
	vars := map[string]any{}
	if strings.TrimSpace(team) != "" {
		vars["team"] = strings.TrimSpace(team)
	}
	raw, err := c.graphql(ctx, query, vars)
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

func workflowDirEditorConfig(typesPath, fusedTypesGlob string) string {
	return fmt.Sprintf(`{
  "compilerOptions": {
    "target": "ES2020",
    "module": "ESNext",
    "moduleResolution": "Bundler",
    "strict": true,
    "noEmit": true
  },
  "include": [%q, %q, "./**/*.workflow.ts"]
}
`, typesPath, fusedTypesGlob)
}

type workflowSetupResult struct {
	TypesFile               string `json:"typesFile"`
	FusedTypesFile          string `json:"fusedTypesFile,omitempty"`
	FusedConnected          bool   `json:"fusedConnected,omitempty"`
	FusedAppName            string `json:"fusedAppName,omitempty"`
	FusedOperationCount     int    `json:"fusedOperationCount,omitempty"`
	ETag                    string `json:"etag"`
	Source                  string `json:"source"`
	TSConfigFile            string `json:"tsconfigFile"`
	TSConfigCreated         bool   `json:"tsconfigCreated"`
	WorkflowTSConfigFile    string `json:"workflowTsconfigFile,omitempty"`
	WorkflowTSConfigCreated bool   `json:"workflowTsconfigCreated,omitempty"`
	typesInstalled          bool
}

func (c client) workflowSetup(ctx context.Context, projectDir, team string, jsonOut bool, out io.Writer) error {
	wfDir := ""
	if info, err := os.Stat(filepath.Join(projectDir, defaultWorkflowsDir)); err == nil && info.IsDir() {
		wfDir = filepath.Join(projectDir, defaultWorkflowsDir)
	}
	var clientPtr *client
	if c.base != "" {
		clientPtr = &c
	}
	result, err := installWorkflowEditorFilesWithTeam(ctx, clientPtr, projectDir, wfDir, team, true)
	if err != nil {
		return err
	}
	if jsonOut {
		return encodeJSON(out, result)
	}
	fmt.Fprintf(out, "Installed @threadify/workflows types at %s (%s)\n", result.TypesFile, result.Source)
	if result.FusedTypesFile != "" {
		if result.FusedConnected {
			fmt.Fprintf(out, "Generated Fused operation types (%d ops) at %s\n", result.FusedOperationCount, result.FusedTypesFile)
		} else {
			fmt.Fprintf(out, "Installed Fused operation type stub at %s\n", result.FusedTypesFile)
		}
	}
	if result.TSConfigCreated {
		fmt.Fprintf(out, "Created %s for editor autocomplete.\n", result.TSConfigFile)
	}
	if result.WorkflowTSConfigCreated {
		fmt.Fprintf(out, "Created %s so editors resolve @threadify/workflows.\n", result.WorkflowTSConfigFile)
	}
	return nil
}

func autoWorkflowSetup(ctx context.Context, c *client, wfDir string, stderr io.Writer) {
	autoWorkflowSetupWithTeam(ctx, c, wfDir, "", stderr)
}

func autoWorkflowSetupWithTeam(ctx context.Context, c *client, wfDir, team string, stderr io.Writer) {
	projectDir, err := workflowEditorProjectDir(wfDir)
	if err == nil {
		setupCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		var result workflowSetupResult
		result, err = installWorkflowEditorFilesWithTeam(setupCtx, c, projectDir, wfDir, team, c != nil && c.base != "" && c.key != "")
		if err == nil && result.typesInstalled {
			fmt.Fprintf(stderr, "Installed editor types at %s\n", result.TypesFile)
		}
		if err == nil && result.WorkflowTSConfigCreated {
			fmt.Fprintf(stderr, "Created %s so editors resolve @threadify/workflows\n", result.WorkflowTSConfigFile)
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "Editor setup deferred: %v\n", err)
	}
}

func installWorkflowEditorFiles(ctx context.Context, c *client, projectDir, wfDir string, refresh bool) (workflowSetupResult, error) {
	return installWorkflowEditorFilesWithTeam(ctx, c, projectDir, wfDir, "", refresh)
}

func installWorkflowEditorFilesWithTeam(ctx context.Context, c *client, projectDir, wfDir, team string, refresh bool) (workflowSetupResult, error) {
	sdkDir := filepath.Join(projectDir, ".threadify")
	typesDir := filepath.Join(sdkDir, "types")
	result := workflowSetupResult{
		TypesFile:      filepath.Join(sdkDir, "workflows.d.ts"),
		FusedTypesFile: filepath.Join(typesDir, "fused-operations.d.ts"),
		TSConfigFile:   filepath.Join(sdkDir, "workflows.tsconfig.json"),
	}
	_, err := os.Stat(result.TypesFile)
	if err != nil && !os.IsNotExist(err) {
		return result, err
	}
	if refresh || os.IsNotExist(err) {
		types, etag := "", ""
		source := "embedded"
		if c != nil && c.base != "" {
			if downloaded, dlEtag, dlErr := c.workflowsSdk(ctx); dlErr == nil && strings.TrimSpace(downloaded) != "" {
				types = downloaded
				etag = dlEtag
				source = "engine"
			}
		}
		if strings.TrimSpace(types) == "" {
			types = embeddedWorkflowsDTS
			sum := sha256.Sum256([]byte(types))
			etag = `"` + hex.EncodeToString(sum[:8]) + `"`
			source = "embedded"
		}
		if err := os.MkdirAll(sdkDir, 0755); err != nil {
			return result, err
		}
		result.typesInstalled, err = writeRuleEditorFile(result.TypesFile, []byte(types), refresh)
		if err != nil {
			return result, err
		}
		if result.typesInstalled && etag != "" {
			if _, err := writeRuleEditorFile(filepath.Join(sdkDir, "workflows-sdk.etag"), []byte(etag+"\n"), true); err != nil {
				return result, err
			}
		}
		result.ETag = etag
		result.Source = source
	} else {
		result.Source = "existing"
		if etag, err := os.ReadFile(filepath.Join(sdkDir, "workflows-sdk.etag")); err == nil {
			result.ETag = strings.TrimSpace(string(etag))
		}
	}

	// Write `.threadify/types/fused-operations.d.ts` from Engine's connected Fused App when available.
	if err := os.MkdirAll(typesDir, 0755); err != nil {
		return result, err
	}
	_, fusedStatErr := os.Stat(result.FusedTypesFile)
	if refresh || os.IsNotExist(fusedStatErr) {
		fusedDTS := fallbackFusedOperationsDTS
		if c != nil && c.base != "" && c.key != "" {
			if info, fErr := c.fetchFusedOpenAPI(ctx, team); fErr == nil && strings.TrimSpace(info.Types) != "" {
				fusedDTS = info.Types
				result.FusedConnected = info.Connected
				result.FusedAppName = info.AppName
				result.FusedOperationCount = len(info.Operations)
			}
		}
		if _, err := writeRuleEditorFile(result.FusedTypesFile, []byte(fusedDTS), refresh); err != nil {
			return result, err
		}
	}

	result.TSConfigCreated, err = writeRuleEditorFile(result.TSConfigFile, []byte(workflowEditorConfig), refresh)
	if err != nil {
		return result, err
	}
	_, _, _ = syncRulebookWorkflowsTypes(ctx, c, projectDir, refresh)
	ensureProjectTSConfigIncludesTypes(projectDir)
	result.WorkflowTSConfigFile, result.WorkflowTSConfigCreated, err = installWorkflowDirConfig(projectDir, wfDir, result.TypesFile)
	return result, err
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

// installWorkflowDirConfig adds tsconfig.json to wfDir only when safe:
// never at project root, never over an existing file, and only in a folder
// containing no non-workflow .ts/.js files.
func installWorkflowDirConfig(projectDir, wfDir, typesFile string) (string, bool, error) {
	if wfDir == "" {
		return "", false, nil
	}
	project, err := filepath.Abs(projectDir)
	if err != nil {
		return "", false, err
	}
	dir, err := filepath.Abs(wfDir)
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
		if entry.IsDir() || strings.HasSuffix(name, ".workflow.ts") {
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
	types, err := filepath.Rel(dir, absTypesFile)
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
		[]byte(workflowDirEditorConfig(filepath.ToSlash(types), filepath.ToSlash(typesDirRel)+"/**/*.d.ts")),
		false,
	)
	return target, created, err
}

func workflowEditorProjectDir(wfDir string) (string, error) {
	start, err := filepath.Abs(wfDir)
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
		if filepath.Base(current) == "workflows" && filepath.Base(parent) == "threadify" {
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
