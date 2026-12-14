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
  "include": ["./rules.d.ts", "./types/rulebook-jobs.d.ts", "./types/rulebook-profiles.d.ts", "../**/*.rulebook.ts"],
  "exclude": ["../node_modules"]
}
`

// Editors only look for tsconfig.json in a file's own folder and the folders
// above it, never in the sibling .threadify folder. The rule folder therefore
// gets its own small tsconfig.json pointing at the downloaded types.
func ruleDirEditorConfig(typesPath, jobTypesPath, profileTypesPath string) string {
	return fmt.Sprintf(`{
  "compilerOptions": {
    "target": "ES2020",
    "module": "ESNext",
    "moduleResolution": "Bundler",
    "strict": true,
    "noEmit": true
  },
  "include": [%q, %q, %q, "./**/*.rulebook.ts"]
}
`, typesPath, jobTypesPath, profileTypesPath)
}

type ruleSetupResult struct {
	TypesFile           string `json:"typesFile"`
	JobTypesFile        string `json:"jobTypesFile,omitempty"`
	JobCount            int    `json:"jobCount,omitempty"`
	ProfileTypesFile    string `json:"profileTypesFile,omitempty"`
	ProfileCount        int    `json:"profileCount,omitempty"`
	ETag                string `json:"etag"`
	TSConfigFile        string `json:"tsconfigFile"`
	TSConfigCreated     bool   `json:"tsconfigCreated"`
	RuleTSConfigFile    string `json:"ruleTsconfigFile,omitempty"`
	RuleTSConfigCreated bool   `json:"ruleTsconfigCreated,omitempty"`
	typesInstalled      bool
}

// Explicit setup refreshes types; automatic setup only fills in missing files.
func (c client) ruleSetup(ctx context.Context, projectDir string, jsonOut bool, out io.Writer) error {
	// Editor files are linked with relative paths, which needs an absolute base.
	if abs, err := filepath.Abs(projectDir); err == nil {
		projectDir = abs
	}
	ruleDir := ""
	if info, err := os.Stat(filepath.Join(projectDir, defaultRulebooksDir)); err == nil && info.IsDir() {
		ruleDir = filepath.Join(projectDir, defaultRulebooksDir)
	}
	result, err := installRuleEditorFiles(ctx, &c, projectDir, ruleDir, true)
	if err != nil {
		return err
	}
	if jsonOut {
		return encodeJSON(out, result)
	}
	files := []editorFile{{path: result.TypesFile}}
	if result.JobTypesFile != "" {
		files = append(files, editorFile{result.JobTypesFile, countOf(result.JobCount, "job")})
	}
	if result.ProfileTypesFile != "" && result.ProfileCount > 0 {
		files = append(files, editorFile{result.ProfileTypesFile, countOf(result.ProfileCount, "profile")})
	}
	if result.TSConfigCreated {
		files = append(files, editorFile{result.TSConfigFile, "created"})
	}
	if result.RuleTSConfigCreated {
		files = append(files, editorFile{result.RuleTSConfigFile, "created"})
	}
	printEditorSetup(out, "@threadify/rules", files)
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
		result, err = installRuleEditorFiles(setupCtx, c, projectDir, ruleDir, false)
		if err == nil && result.typesInstalled {
			logf(stderr, "Installed editor types at %s\n", result.TypesFile)
		}
		if err == nil && result.RuleTSConfigCreated {
			logf(stderr, "Created %s so editors resolve @threadify/rules\n", result.RuleTSConfigFile)
		}
	}
	if err != nil {
		logf(stderr, "Editor setup deferred: %v. Missing files will be retried on the next connected rule command.\n", err)
	}
}

// ruleDir is the folder holding the rulebooks ("" to skip its tsconfig.json).
func installRuleEditorFiles(ctx context.Context, c *client, projectDir, ruleDir string, refresh bool) (ruleSetupResult, error) {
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
	if wfTypesPath, wfCount, wfErr := syncRulebookJobsTypes(ctx, c, projectDir, refresh); wfErr == nil {
		result.JobTypesFile = wfTypesPath
		result.JobCount = wfCount
	}
	if profTypesPath, profCount, profErr := syncRulebookProfilesTypes(ctx, c, projectDir, refresh); profErr == nil {
		result.ProfileTypesFile = profTypesPath
		result.ProfileCount = profCount
	}
	result.TSConfigCreated, err = writeRuleEditorFile(result.TSConfigFile, []byte(ruleEditorConfig), false)
	if err != nil {
		return result, err
	}
	result.RuleTSConfigFile, result.RuleTSConfigCreated, err = installRuleDirConfig(projectDir, ruleDir, result.TypesFile, result.JobTypesFile, result.ProfileTypesFile)
	return result, err
}

// installRuleDirConfig adds tsconfig.json to the rule folder when it's safe:
// never at the project root, never over an existing file, and only in a folder
// that holds nothing but rulebooks, so the app's own TypeScript setup is untouched.
func installRuleDirConfig(projectDir, ruleDir, typesFile, jobTypesFile, profileTypesFile string) (string, bool, error) {
	if ruleDir == "" {
		return "", false, nil
	}
	project, err := filepath.Abs(projectDir)
	if err != nil {
		return "", false, err
	}
	dir, err := filepath.Abs(ruleDir)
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
		if entry.IsDir() || strings.HasSuffix(name, ".rulebook.ts") {
			continue
		}
		switch filepath.Ext(name) {
		case ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs":
			return "", false, nil // shared with app code: leave its TypeScript alone
		}
	}
	types, err := filepath.Rel(dir, typesFile)
	if err != nil {
		return "", false, err
	}
	if jobTypesFile == "" {
		jobTypesFile = filepath.Join(filepath.Dir(typesFile), "types", "rulebook-jobs.d.ts")
	}
	wfTypes, err := filepath.Rel(dir, jobTypesFile)
	if err != nil {
		return "", false, err
	}
	if profileTypesFile == "" {
		profileTypesFile = filepath.Join(filepath.Dir(typesFile), "types", "rulebook-profiles.d.ts")
	}
	profTypes, err := filepath.Rel(dir, profileTypesFile)
	if err != nil {
		return "", false, err
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", false, err
	}
	target := filepath.Join(dir, "tsconfig.json")
	created, err := writeRuleEditorFile(target, []byte(ruleDirEditorConfig(filepath.ToSlash(types), filepath.ToSlash(wfTypes), filepath.ToSlash(profTypes))), false)
	return target, created, err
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
