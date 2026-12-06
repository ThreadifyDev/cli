package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
  "include": ["./workflows.d.ts", "../**/*.workflow.ts"],
  "exclude": ["../node_modules"]
}
`

func workflowDirEditorConfig(typesPath string) string {
	return fmt.Sprintf(`{
  "compilerOptions": {
    "target": "ES2020",
    "module": "ESNext",
    "moduleResolution": "Bundler",
    "strict": true,
    "noEmit": true
  },
  "include": [%q, "./**/*.workflow.ts"]
}
`, typesPath)
}

type workflowSetupResult struct {
	TypesFile               string `json:"typesFile"`
	ETag                    string `json:"etag"`
	Source                  string `json:"source"`
	TSConfigFile            string `json:"tsconfigFile"`
	TSConfigCreated         bool   `json:"tsconfigCreated"`
	WorkflowTSConfigFile    string `json:"workflowTsconfigFile,omitempty"`
	WorkflowTSConfigCreated bool   `json:"workflowTsconfigCreated,omitempty"`
	typesInstalled          bool
}

func (c client) workflowSetup(ctx context.Context, projectDir string, jsonOut bool, out io.Writer) error {
	wfDir := ""
	if info, err := os.Stat(filepath.Join(projectDir, defaultWorkflowsDir)); err == nil && info.IsDir() {
		wfDir = filepath.Join(projectDir, defaultWorkflowsDir)
	}
	var clientPtr *client
	if c.base != "" {
		clientPtr = &c
	}
	result, err := installWorkflowEditorFiles(ctx, clientPtr, projectDir, wfDir, true)
	if err != nil {
		return err
	}
	if jsonOut {
		return encodeJSON(out, result)
	}
	fmt.Fprintf(out, "Installed @threadify/workflows types at %s (%s)\n", result.TypesFile, result.Source)
	if result.TSConfigCreated {
		fmt.Fprintf(out, "Created %s for editor autocomplete.\n", result.TSConfigFile)
	}
	if result.WorkflowTSConfigCreated {
		fmt.Fprintf(out, "Created %s so editors resolve @threadify/workflows.\n", result.WorkflowTSConfigFile)
	}
	return nil
}

func autoWorkflowSetup(ctx context.Context, c *client, wfDir string, stderr io.Writer) {
	projectDir, err := workflowEditorProjectDir(wfDir)
	if err == nil {
		setupCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		var result workflowSetupResult
		result, err = installWorkflowEditorFiles(setupCtx, c, projectDir, wfDir, false)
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
	sdkDir := filepath.Join(projectDir, ".threadify")
	result := workflowSetupResult{
		TypesFile:    filepath.Join(sdkDir, "workflows.d.ts"),
		TSConfigFile: filepath.Join(sdkDir, "workflows.tsconfig.json"),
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
	result.TSConfigCreated, err = writeRuleEditorFile(result.TSConfigFile, []byte(workflowEditorConfig), false)
	if err != nil {
		return result, err
	}
	result.WorkflowTSConfigFile, result.WorkflowTSConfigCreated, err = installWorkflowDirConfig(projectDir, wfDir, result.TypesFile)
	return result, err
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
	types, err := filepath.Rel(dir, typesFile)
	if err != nil {
		return "", false, err
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", false, err
	}
	target := filepath.Join(dir, "tsconfig.json")
	created, err := writeRuleEditorFile(target, []byte(workflowDirEditorConfig(filepath.ToSlash(types))), false)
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
