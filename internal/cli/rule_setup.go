package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const ruleEditorConfig = `{
  "compilerOptions": {
    "target": "ES2020",
    "module": "ESNext",
    "moduleResolution": "Bundler",
    "strict": true,
    "noEmit": true
  },
  "include": ["./rules.d.ts", "../**/*.rulebook.ts"],
  "exclude": ["../node_modules"]
}
`

type ruleSetupResult struct {
	TypesFile       string `json:"typesFile"`
	ETag            string `json:"etag"`
	TSConfigFile    string `json:"tsconfigFile"`
	TSConfigCreated bool   `json:"tsconfigCreated"`
	typesInstalled  bool
}

// Explicit setup refreshes types; automatic setup only fills in missing files.
func (c client) ruleSetup(ctx context.Context, projectDir string, jsonOut bool, out io.Writer) error {
	result, err := installRuleEditorFiles(ctx, &c, projectDir, true)
	if err != nil {
		return err
	}
	if jsonOut {
		return encodeJSON(out, result)
	}
	fmt.Fprintf(out, "Installed @threadify/rules types at %s\n", result.TypesFile)
	if result.TSConfigCreated {
		fmt.Fprintf(out, "Created %s for editor autocomplete.\n", result.TSConfigFile)
	}
	return nil
}

// Editor assistance must not fail a scaffold, backtest or upload, or pollute
// stdout's command result. Bound the optional request, especially for offline init.
func autoRuleSetup(ctx context.Context, c *client, ruleDir string, stderr io.Writer) {
	projectDir, err := ruleEditorProjectDir(ruleDir)
	if err == nil {
		setupCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		var result ruleSetupResult
		result, err = installRuleEditorFiles(setupCtx, c, projectDir, false)
		if err == nil && result.typesInstalled {
			fmt.Fprintf(stderr, "Installed editor types at %s\n", result.TypesFile)
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "Editor setup deferred: %v. Missing files will be retried on the next connected rule command.\n", err)
	}
}

func installRuleEditorFiles(ctx context.Context, c *client, projectDir string, refresh bool) (ruleSetupResult, error) {
	sdkDir := filepath.Join(projectDir, ".threadify")
	result := ruleSetupResult{
		TypesFile:    filepath.Join(sdkDir, "rules.d.ts"),
		TSConfigFile: filepath.Join(sdkDir, "tsconfig.json"),
	}
	_, err := os.Stat(result.TypesFile)
	if err != nil && !os.IsNotExist(err) {
		return result, err
	}
	if refresh || os.IsNotExist(err) {
		if c == nil {
			return result, errors.New("sign in to download editor types")
		}
		types, etag, err := c.rulesSdk(ctx)
		if err != nil {
			return result, err
		}
		if strings.TrimSpace(types) == "" {
			return result, errors.New("the Engine returned empty rule types")
		}
		if err := os.MkdirAll(sdkDir, 0755); err != nil {
			return result, err
		}
		result.typesInstalled, err = writeRuleEditorFile(result.TypesFile, []byte(types), refresh)
		if err != nil {
			return result, err
		}
		if result.typesInstalled && etag != "" {
			if _, err := writeRuleEditorFile(filepath.Join(sdkDir, "sdk.etag"), []byte(etag+"\n"), true); err != nil {
				return result, err
			}
		}
		result.ETag = etag
	} else if etag, err := os.ReadFile(filepath.Join(sdkDir, "sdk.etag")); err == nil {
		result.ETag = strings.TrimSpace(string(etag))
	}
	result.TSConfigCreated, err = writeRuleEditorFile(result.TSConfigFile, []byte(ruleEditorConfig), false)
	return result, err
}

func writeRuleEditorFile(path string, data []byte, overwrite bool) (bool, error) {
	if overwrite {
		return true, os.WriteFile(path, data, 0644)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if os.IsExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		_ = os.Remove(path) // Retry an incomplete new download on the next command.
		return false, err
	}
	return true, nil
}

// Find the project around the rule file/output directory, including repos
// without Git and commands run from a nested directory or with an absolute path.
func ruleEditorProjectDir(ruleDir string) (string, error) {
	start, err := filepath.Abs(ruleDir)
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
		if filepath.Base(current) == "rulebooks" && filepath.Base(parent) == "threadify" {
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
