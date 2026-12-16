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

const profileEditorConfig = `{
  "compilerOptions": {
    "target": "ES2020",
    "module": "ESNext",
    "moduleResolution": "Bundler",
    "strict": true,
    "noEmit": true
  },
  "include": ["./profiles.d.ts", "../**/*.profile.ts"],
  "exclude": ["../node_modules"]
}
`

// Editors only look for tsconfig.json in a file's own folder and the folders
// above it, never in the sibling .threadify folder. The profile folder therefore
// gets its own isolated tsconfig.json pointing strictly at profiles.d.ts and
// .profile.ts files, leaving app TypeScript and @threadify/rules untouched.
func profileDirEditorConfig(typesPath string) string {
	return fmt.Sprintf(`{
  "compilerOptions": {
    "target": "ES2020",
    "module": "ESNext",
    "moduleResolution": "Bundler",
    "strict": true,
    "noEmit": true
  },
  "include": [%q, "./**/*.profile.ts"]
}
`, typesPath)
}

type profileSetupResult struct {
	TypesFile              string `json:"typesFile"`
	ETag                   string `json:"etag"`
	TSConfigFile           string `json:"tsconfigFile"`
	TSConfigCreated        bool   `json:"tsconfigCreated"`
	ProfileTSConfigFile    string `json:"profileTsconfigFile,omitempty"`
	ProfileTSConfigCreated bool   `json:"profileTsconfigCreated,omitempty"`
	typesInstalled         bool
}

// Explicit setup refreshes types; automatic setup only fills in missing files.
func (c client) profileSetup(ctx context.Context, projectDir string, jsonOut bool, out io.Writer) error {
	// Editor files are linked with relative paths, which needs an absolute base.
	absDir, err := filepath.Abs(projectDir)
	if err != nil {
		return err
	}
	projectDir = absDir
	profileDir := ""
	if info, err := os.Stat(filepath.Join(projectDir, defaultProfilesDir)); err == nil && info.IsDir() {
		profileDir = filepath.Join(projectDir, defaultProfilesDir)
	}
	result, err := installProfileEditorFiles(ctx, &c, projectDir, profileDir, true)
	if err != nil {
		return err
	}
	if jsonOut {
		return encodeJSON(out, result)
	}
	files := []editorFile{{path: result.TypesFile}}
	if result.TSConfigCreated {
		files = append(files, editorFile{result.TSConfigFile, "created"})
	}
	if result.ProfileTSConfigCreated {
		files = append(files, editorFile{result.ProfileTSConfigFile, "created"})
	}
	printEditorSetup(out, "@threadify/profiles", files)
	return nil
}

// autoProfileSetup installs missing editor files silently/non-fatally so
// scaffolding, backtesting, or syncing never fails if offline or unconfigured.
func autoProfileSetup(ctx context.Context, c *client, profileDir string, stderr io.Writer) {
	projectDir, err := profileEditorProjectDir(profileDir)
	if err == nil {
		setupCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		var result profileSetupResult
		result, err = installProfileEditorFiles(setupCtx, c, projectDir, profileDir, false)
		if err == nil && result.typesInstalled {
			logf(stderr, "Installed editor types at %s\n", result.TypesFile)
		}
		if err == nil && result.ProfileTSConfigCreated {
			logf(stderr, "Created %s so editors resolve @threadify/profiles\n", result.ProfileTSConfigFile)
		}
	}
	if err != nil {
		logf(stderr, "Editor setup deferred: %v. Missing files will install automatically on the next connected profile command.\n", err)
	}
}

// refreshRulebookProfileTypes refreshes .threadify/types/rulebook-profiles.d.ts
// after profile sync or publish so rulebook editors immediately see updated
// remote and local scalar profile metrics.
func refreshRulebookProfileTypes(ctx context.Context, c *client, startDir string) {
	projectDir, err := profileEditorProjectDir(startDir)
	if err != nil {
		return
	}
	setupCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, _, _ = syncRulebookProfilesTypes(setupCtx, c, projectDir, true)
}

func profileDownloadTypesFile(ctx context.Context, c *client, sdkDir, typesFile string, refresh bool) (etag string, installed bool, err error) {
	if c == nil {
		return "", false, errors.New("sign in to download editor types")
	}
	types, etag, err := c.profilesSdk(ctx)
	if err != nil {
		return "", false, err
	}
	if strings.TrimSpace(types) == "" {
		return "", false, errors.New("the Engine returned empty profile types")
	}
	if err := os.MkdirAll(sdkDir, 0755); err != nil {
		return "", false, err
	}
	installed, err = writeRuleEditorFile(typesFile, []byte(types), refresh)
	if err != nil {
		return "", installed, err
	}
	if installed && etag != "" {
		if _, err := writeRuleEditorFile(filepath.Join(sdkDir, "profiles-sdk.etag"), []byte(etag+"\n"), true); err != nil {
			return "", installed, err
		}
	}
	return etag, installed, nil
}

// profileDir is the folder holding the profiles ("" to skip its tsconfig.json).
func installProfileEditorFiles(ctx context.Context, c *client, projectDir, profileDir string, refresh bool) (profileSetupResult, error) {
	sdkDir := filepath.Join(projectDir, ".threadify")
	result := profileSetupResult{
		TypesFile:    filepath.Join(sdkDir, "profiles.d.ts"),
		TSConfigFile: filepath.Join(sdkDir, "profiles.tsconfig.json"),
	}
	_, err := os.Stat(result.TypesFile)
	if err != nil && !os.IsNotExist(err) {
		return result, err
	}
	if refresh || os.IsNotExist(err) {
		etag, installed, err := profileDownloadTypesFile(ctx, c, sdkDir, result.TypesFile, refresh)
		result.typesInstalled = installed
		if err != nil {
			return result, err
		}
		result.ETag = etag
	} else if etag, err := os.ReadFile(filepath.Join(sdkDir, "profiles-sdk.etag")); err == nil {
		result.ETag = strings.TrimSpace(string(etag))
	}
	result.TSConfigCreated, err = writeRuleEditorFile(result.TSConfigFile, []byte(profileEditorConfig), false)
	if err != nil {
		return result, err
	}
	result.ProfileTSConfigFile, result.ProfileTSConfigCreated, err = installProfileDirConfig(projectDir, profileDir, result.TypesFile)
	_, _, _ = syncRulebookProfilesTypes(ctx, c, projectDir, refresh)
	return result, err
}

// installProfileDirConfig adds tsconfig.json to the profile folder only when
// safe: never at the project root, never over an existing file, and only in a
// folder containing no non-profile .ts/.js code so app and rulebook configs
// stay completely untouched.
func installProfileDirConfig(projectDir, profileDir, typesFile string) (string, bool, error) {
	dir, ok, err := resolveEditorSubdir(projectDir, profileDir)
	if err != nil || !ok {
		return "", false, err
	}
	hasOther, err := dirHasOtherScriptFiles(dir, ".profile.ts")
	if err != nil || hasOther {
		return "", false, err
	}
	types, _, err := editorDirConfigPaths(dir, typesFile)
	if err != nil {
		return "", false, err
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", false, err
	}
	target := filepath.Join(dir, "tsconfig.json")
	created, err := writeRuleEditorFile(target, []byte(profileDirEditorConfig(filepath.ToSlash(types))), false)
	return target, created, err
}

// profileEditorProjectDir locates the project root around the profile file or
// output directory, including repos without Git and nested directories.
func profileEditorProjectDir(profileDir string) (string, error) {
	return editorProjectDir(profileDir, "profiles")
}
