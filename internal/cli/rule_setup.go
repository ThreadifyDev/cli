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

func ruleSetupEditorFiles(result ruleSetupResult) []editorFile {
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
	return files
}

// Explicit setup refreshes types; automatic setup only fills in missing files.
func (c client) ruleSetup(ctx context.Context, projectDir string, jsonOut bool, out io.Writer) error {
	// Editor files are linked with relative paths, which needs an absolute base.
	absDir, err := filepath.Abs(projectDir)
	if err != nil {
		return err
	}
	projectDir = absDir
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
	printEditorSetup(out, "@threadify/rules", ruleSetupEditorFiles(result))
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

func ruleDownloadTypesFile(ctx context.Context, c *client, sdkDir, typesFile string, refresh bool) (etag string, installed bool, err error) {
	if c == nil {
		return "", false, errors.New("sign in to download editor types")
	}
	types, etag, err := c.rulesSdk(ctx)
	if err != nil {
		return "", false, err
	}
	if strings.TrimSpace(types) == "" {
		return "", false, errors.New("the Engine returned empty rule types")
	}
	if err := os.MkdirAll(sdkDir, 0755); err != nil {
		return "", false, err
	}
	installed, err = writeRuleEditorFile(typesFile, []byte(types), refresh)
	if err != nil {
		return "", installed, err
	}
	if installed && etag != "" {
		if _, err := writeRuleEditorFile(filepath.Join(sdkDir, "sdk.etag"), []byte(etag+"\n"), true); err != nil {
			return "", installed, err
		}
	}
	return etag, installed, nil
}

func ruleSyncCompanionTypes(ctx context.Context, c *client, projectDir string, refresh bool, result *ruleSetupResult) {
	if wfTypesPath, wfCount, wfErr := syncRulebookJobsTypes(ctx, c, projectDir, refresh); wfErr == nil {
		result.JobTypesFile = wfTypesPath
		result.JobCount = wfCount
	}
	if profTypesPath, profCount, profErr := syncRulebookProfilesTypes(ctx, c, projectDir, refresh); profErr == nil {
		result.ProfileTypesFile = profTypesPath
		result.ProfileCount = profCount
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
		etag, installed, err := ruleDownloadTypesFile(ctx, c, sdkDir, result.TypesFile, refresh)
		result.typesInstalled = installed
		if err != nil {
			return result, err
		}
		result.ETag = etag
	} else if etag, err := os.ReadFile(filepath.Join(sdkDir, "sdk.etag")); err == nil {
		result.ETag = strings.TrimSpace(string(etag))
	}
	ruleSyncCompanionTypes(ctx, c, projectDir, refresh, &result)
	result.TSConfigCreated, err = writeRuleEditorFile(result.TSConfigFile, []byte(ruleEditorConfig), false)
	if err != nil {
		return result, err
	}
	result.RuleTSConfigFile, result.RuleTSConfigCreated, err = installRuleDirConfig(projectDir, ruleDir, result.TypesFile, result.JobTypesFile, result.ProfileTypesFile)
	return result, err
}

func ruleDirConfigPaths(dir, typesFile, jobTypesFile, profileTypesFile string) (types, wfTypes, profTypes string, err error) {
	types, err = editorRelPath(dir, typesFile)
	if err != nil {
		return "", "", "", err
	}
	if jobTypesFile == "" {
		jobTypesFile = filepath.Join(filepath.Dir(typesFile), "types", "rulebook-jobs.d.ts")
	}
	wfTypes, err = editorRelPath(dir, jobTypesFile)
	if err != nil {
		return "", "", "", err
	}
	if profileTypesFile == "" {
		profileTypesFile = filepath.Join(filepath.Dir(typesFile), "types", "rulebook-profiles.d.ts")
	}
	profTypes, err = editorRelPath(dir, profileTypesFile)
	if err != nil {
		return "", "", "", err
	}
	return types, wfTypes, profTypes, nil
}

// installRuleDirConfig adds tsconfig.json to the rule folder when it's safe:
// never at the project root, never over an existing file, and only in a folder
// that holds nothing but rulebooks, so the app's own TypeScript setup is untouched.
func installRuleDirConfig(projectDir, ruleDir, typesFile, jobTypesFile, profileTypesFile string) (string, bool, error) {
	dir, ok, err := resolveEditorSubdir(projectDir, ruleDir)
	if err != nil || !ok {
		return "", false, err
	}
	hasOther, err := dirHasOtherScriptFiles(dir, ".rulebook.ts")
	if err != nil || hasOther {
		return "", false, err
	}
	types, wfTypes, profTypes, err := ruleDirConfigPaths(dir, typesFile, jobTypesFile, profileTypesFile)
	if err != nil {
		return "", false, err
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", false, err
	}
	target := filepath.Join(dir, "tsconfig.json")
	created, err := writeRuleEditorFile(target, []byte(ruleDirEditorConfig(types, wfTypes, profTypes)), false)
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
	return editorProjectDir(ruleDir, "rulebooks")
}
