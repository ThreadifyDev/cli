package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const testRuleTypes = `declare module "@threadify/rules" { export function rulebook(name: string, rules: any[]): any; }`

func TestRuleCommandsInstallMissingEditorFilesAutomatically(t *testing.T) {
	enableVerbose(t)
	for _, command := range [][]string{
		{"init", "checkout"},
		{"pull", "payments"},
		{"diff", "threadify/rulebooks/payments.rulebook.ts"},
		{"diff", "payments@1", "payments@2"},
		{"test", "threadify/rulebooks/payments.rulebook.ts"},
		{"sync", "threadify/rulebooks/payments.rulebook.ts"},
	} {
		t.Run(strings.Join(command, " "), func(t *testing.T) {
			t.Chdir(t.TempDir())
			t.Setenv("THREADIFY_API_URL", "")
			downloads := 0
			setup(t, func(w http.ResponseWriter, r *http.Request) {
				require.Equal(t, "test-private-key", r.Header.Get("X-API-Key"))
				if r.URL.Path == "/proxy/v1/rulebooks/sync" {
					fmt.Fprint(w, `{"rulebook":{"name":"payments"},"version":{"version":1,"status":"draft"}}`)
					return
				}
				var req struct{ Query string }
				require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
				var data any
				switch {
				case strings.Contains(req.Query, "rulesSdk"):
					downloads++
					data = map[string]any{"rulesSdk": map[string]string{"types": testRuleTypes, "etag": "test-etag"}}
				case strings.Contains(req.Query, "rulebookTest"):
					data = map[string]any{"rulebookTest": map[string]any{"rulebook": "payments", "threadsEvaluated": 0}}
				default:
					data = map[string]any{"rulebook": map[string]any{
						"rulebook": map[string]any{"id": "payments-id", "name": "payments", "latestVersion": 1},
						"version":  map[string]any{"version": 1, "name": "payments", "sourceFormat": "code", "source": samplePaymentsTS},
					}}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
			})
			require.NoError(t, os.MkdirAll(defaultRulebooksDir, 0755))
			require.NoError(t, os.WriteFile(filepath.Join(defaultRulebooksDir, "payments.rulebook.ts"), []byte(samplePaymentsTS), 0644))
			var output, stderr bytes.Buffer
			args := append([]string{"rule"}, command...)
			args = append(args, "--json")
			err := Run(context.Background(), args, strings.NewReader(""), &output, &stderr)
			require.NoError(t, err)
			require.True(t, json.Valid(output.Bytes()), "setup must not mix status messages into JSON: %s", output.String())
			require.Equal(t, 1, downloads)
			types, err := os.ReadFile(".threadify/rules.d.ts")
			require.NoError(t, err)
			require.Equal(t, testRuleTypes, string(types))
			require.FileExists(t, ".threadify/tsconfig.json")
			require.Contains(t, stderr.String(), "Installed editor types")

			// The next command reuses the types, including local customizations.
			require.NoError(t, os.WriteFile(".threadify/rules.d.ts", []byte("// local types"), 0644))
			_, err = invoke(t, "", "rule", "init", "second")
			require.NoError(t, err)
			require.Equal(t, 1, downloads)
			types, err = os.ReadFile(".threadify/rules.d.ts")
			require.NoError(t, err)
			require.Equal(t, "// local types", string(types))
		})
	}
}

func TestRuleInitDefersEditorSetupAndRetriesWithoutBlockingScaffold(t *testing.T) {
	enableVerbose(t)
	for _, failedResponse := range []string{"unavailable", "empty"} {
		t.Run(failedResponse, func(t *testing.T) {
			t.Chdir(t.TempDir())
			t.Setenv("THREADIFY_API_URL", "")
			fail := true
			downloads := 0
			setup(t, func(w http.ResponseWriter, r *http.Request) {
				downloads++
				if fail && failedResponse == "unavailable" {
					http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
					return
				}
				types := testRuleTypes
				if fail {
					types = ""
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"rulesSdk": map[string]string{"types": types}}})
			})
			var output, stderr bytes.Buffer
			err := Run(context.Background(), []string{"rule", "init", "offline", "--json"}, strings.NewReader(""), &output, &stderr)
			require.NoError(t, err)
			require.True(t, json.Valid(output.Bytes()))
			require.FileExists(t, "threadify/rulebooks/offline.rulebook.ts")
			require.NoFileExists(t, ".threadify/rules.d.ts")
			require.Contains(t, stderr.String(), "Editor setup deferred")
			fail = false
			_, err = invoke(t, "", "rule", "init", "online")
			require.NoError(t, err)
			require.Equal(t, 2, downloads)
			require.FileExists(t, ".threadify/rules.d.ts")
		})
	}
}

func TestRuleSetupRepairsMissingConfigOfflineAndPreservesCustomConfig(t *testing.T) {
	root := t.TempDir()
	sdkDir := filepath.Join(root, ".threadify")
	require.NoError(t, os.MkdirAll(sdkDir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(sdkDir, "rules.d.ts"), []byte(testRuleTypes), 0644))
	result, err := installRuleEditorFiles(context.Background(), nil, root, "", false)
	require.NoError(t, err)
	require.True(t, result.TSConfigCreated)
	config, err := os.ReadFile(result.TSConfigFile)
	require.NoError(t, err)
	require.Contains(t, string(config), "../**/*.rulebook.ts", "custom rule directories must be included")
	custom := `{"compilerOptions":{"strict":false}}`
	require.NoError(t, os.WriteFile(result.TSConfigFile, []byte(custom), 0644))
	_, err = installRuleEditorFiles(context.Background(), nil, root, "", false)
	require.NoError(t, err)
	config, err = os.ReadFile(result.TSConfigFile)
	require.NoError(t, err)
	require.Equal(t, custom, string(config))
}

func TestExplicitRuleSetupRefreshesTypesAndKeepsCustomConfig(t *testing.T) {
	root := t.TempDir()
	t.Setenv("THREADIFY_API_URL", "")
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"rulesSdk": map[string]string{"types": testRuleTypes, "etag": "new"}}})
	})
	require.NoError(t, os.MkdirAll(filepath.Join(root, ".threadify"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(root, ".threadify/rules.d.ts"), []byte("// old"), 0644))
	config := filepath.Join(root, ".threadify/tsconfig.json")
	require.NoError(t, os.WriteFile(config, []byte("custom config"), 0644))
	out, err := invoke(t, "", "rule", "setup", "--dir", root, "--json")
	require.NoError(t, err)
	require.True(t, json.Valid([]byte(out)))
	types, err := os.ReadFile(filepath.Join(root, ".threadify/rules.d.ts"))
	require.NoError(t, err)
	require.Equal(t, testRuleTypes, string(types))
	contents, err := os.ReadFile(config)
	require.NoError(t, err)
	require.Equal(t, "custom config", string(contents))
}

func TestAutomaticRuleSetupFailureDoesNotBlockSync(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("THREADIFY_API_URL", "")
	uploaded := false
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/proxy/graphql" {
			http.Error(w, "SDK unavailable", http.StatusServiceUnavailable)
			return
		}
		uploaded = true
		fmt.Fprint(w, `{"rulebook":{"name":"payments"},"version":{"version":1,"status":"draft"}}`)
	})
	require.NoError(t, os.WriteFile("payments.rulebook.ts", []byte(samplePaymentsTS), 0644))
	_, err := invoke(t, "", "rule", "sync", "payments.rulebook.ts", "--json")
	require.NoError(t, err)
	require.True(t, uploaded)
}

func TestRuleEditorProjectDirFindsTheRuleProject(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	standard := filepath.Join(root, defaultRulebooksDir)
	project, err := ruleEditorProjectDir(standard)
	require.NoError(t, err)
	require.Equal(t, root, project)
	project, err = ruleEditorProjectDir("custom-rules")
	require.NoError(t, err)
	require.Equal(t, root, project)
	other := t.TempDir()
	project, err = ruleEditorProjectDir(other)
	require.NoError(t, err)
	require.Equal(t, other, project)
	for _, marker := range []string{".git", ".threadify"} {
		repo := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(repo, marker), 0755))
		project, err = ruleEditorProjectDir(filepath.Join(repo, "nested", "rules"))
		require.NoError(t, err)
		require.Equal(t, repo, project)
	}
}

func TestAutomaticRuleSetupHonorsCancellation(t *testing.T) {
	enableVerbose(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var stderr bytes.Buffer
	start := time.Now()
	autoRuleSetup(ctx, &client{base: "http://127.0.0.1:1", key: "test", timeout: time.Minute}, t.TempDir(), &stderr)
	require.Less(t, time.Since(start), time.Second)
	require.Contains(t, stderr.String(), "Editor setup deferred")
}

func TestRuleInitAddsTSConfigEditorsCanFind(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("THREADIFY_API_URL", "")
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"rulesSdk": map[string]string{"types": testRuleTypes, "etag": "e"}}})
	})
	_, err := invoke(t, "", "rule", "init", "checkout")
	require.NoError(t, err)
	config, err := os.ReadFile(filepath.Join(defaultRulebooksDir, "tsconfig.json"))
	require.NoError(t, err)
	require.Contains(t, string(config), `"../../.threadify/rules.d.ts"`)
	require.Contains(t, string(config), `"./**/*.rulebook.ts"`)
	require.True(t, json.Valid(config))

	// Never overwrite a tsconfig.json the user has edited.
	custom := `{"compilerOptions":{"strict":false}}`
	require.NoError(t, os.WriteFile(filepath.Join(defaultRulebooksDir, "tsconfig.json"), []byte(custom), 0644))
	_, err = invoke(t, "", "rule", "init", "refunds")
	require.NoError(t, err)
	config, err = os.ReadFile(filepath.Join(defaultRulebooksDir, "tsconfig.json"))
	require.NoError(t, err)
	require.Equal(t, custom, string(config))
}

func TestRuleDirConfigLeavesAppFoldersAndProjectRootAlone(t *testing.T) {
	root := t.TempDir()
	sdkDir := filepath.Join(root, ".threadify")
	require.NoError(t, os.MkdirAll(sdkDir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(sdkDir, "rules.d.ts"), []byte(testRuleTypes), 0644))

	// Rulebooks kept beside app code: don't change how that folder compiles.
	src := filepath.Join(root, "src")
	require.NoError(t, os.MkdirAll(src, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(src, "index.ts"), []byte("export {}"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(src, "payments.rulebook.ts"), []byte(samplePaymentsTS), 0644))
	result, err := installRuleEditorFiles(context.Background(), nil, root, src, false)
	require.NoError(t, err)
	require.False(t, result.RuleTSConfigCreated)
	require.NoFileExists(t, filepath.Join(src, "tsconfig.json"))

	// Rulebooks at the project root: never create a root tsconfig.json.
	result, err = installRuleEditorFiles(context.Background(), nil, root, root, false)
	require.NoError(t, err)
	require.False(t, result.RuleTSConfigCreated)
	require.NoFileExists(t, filepath.Join(root, "tsconfig.json"))

	// A custom rules folder gets a path to the types relative to itself.
	custom := filepath.Join(root, "ops", "rules")
	result, err = installRuleEditorFiles(context.Background(), nil, root, custom, false)
	require.NoError(t, err)
	require.True(t, result.RuleTSConfigCreated)
	config, err := os.ReadFile(filepath.Join(custom, "tsconfig.json"))
	require.NoError(t, err)
	require.Contains(t, string(config), `"../../.threadify/rules.d.ts"`)
}

func TestExplicitRuleSetupAddsTSConfigToDefaultRulebooks(t *testing.T) {
	root := t.TempDir()
	t.Setenv("THREADIFY_API_URL", "")
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"rulesSdk": map[string]string{"types": testRuleTypes, "etag": "new"}}})
	})
	require.NoError(t, os.MkdirAll(filepath.Join(root, defaultRulebooksDir), 0755))
	out, err := invoke(t, "", "rule", "setup", "--dir", root)
	require.NoError(t, err)
	require.Regexp(t, `rulebooks/tsconfig\.json\s+created`, out)
	require.FileExists(t, filepath.Join(root, defaultRulebooksDir, "tsconfig.json"))
}

func TestRuleSetupGeneratesJobTypesFromRemoteAndLocal(t *testing.T) {
	root := t.TempDir()
	t.Setenv("THREADIFY_API_URL", "")
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Query string }
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		if strings.Contains(req.Query, "rulesSdk") {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"rulesSdk": map[string]string{"types": testRuleTypes, "etag": "new"}}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
			"jobs": map[string]any{
				"items": []map[string]any{
					{"name": "page_finance", "description": "Page finance on dispute"},
				},
				"totalCount": 1,
			},
		}})
	})
	require.NoError(t, os.MkdirAll(filepath.Join(root, defaultJobsDir), 0755))
	require.NoError(t, os.WriteFile(
		filepath.Join(root, defaultJobsDir, "send-receipt.job.ts"),
		[]byte(`import { job } from "@threadify/jobs"; export default job("send_receipt", { description: "Email order receipt", run() {} });`),
		0644,
	))
	require.NoError(t, os.MkdirAll(filepath.Join(root, defaultRulebooksDir), 0755))

	out, err := invoke(t, "", "rule", "setup", "--dir", root)
	require.NoError(t, err)
	require.Contains(t, out, "rulebook-jobs.d.ts  2 jobs")

	dts, err := os.ReadFile(filepath.Join(root, ".threadify", "types", "rulebook-jobs.d.ts"))
	require.NoError(t, err)
	require.Contains(t, string(dts), `/** Page finance on dispute */`)
	require.Contains(t, string(dts), `"page_finance": Record<string, Json>;`)
	require.Contains(t, string(dts), `/** Email order receipt */`)
	require.Contains(t, string(dts), `"send_receipt": Record<string, Json>;`)

	tsconfig, err := os.ReadFile(filepath.Join(root, defaultRulebooksDir, "tsconfig.json"))
	require.NoError(t, err)
	require.Contains(t, string(tsconfig), `../../.threadify/types/rulebook-jobs.d.ts`)
}

func TestInstallRuleDirConfigWithRelativeProjectDir(t *testing.T) {
	t.Chdir(t.TempDir())
	projectDir := "relproj"
	ruleDir := filepath.Join(projectDir, defaultRulebooksDir)
	typesFile := filepath.Join(projectDir, ".threadify", "rules.d.ts")
	jobTypesFile := filepath.Join(projectDir, ".threadify", "types", "rulebook-jobs.d.ts")
	profileTypesFile := filepath.Join(projectDir, ".threadify", "types", "rulebook-profiles.d.ts")
	require.NoError(t, os.MkdirAll(filepath.Dir(typesFile), 0o755))
	require.NoError(t, os.WriteFile(typesFile, []byte(testRuleTypes), 0o644))

	target, created, err := installRuleDirConfig(projectDir, ruleDir, typesFile, jobTypesFile, profileTypesFile)
	require.NoError(t, err)
	require.True(t, created)
	cfg, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Contains(t, string(cfg), `"../../.threadify/rules.d.ts"`)
	require.Contains(t, string(cfg), `"../../.threadify/types/rulebook-jobs.d.ts"`)
	require.Contains(t, string(cfg), `"../../.threadify/types/rulebook-profiles.d.ts"`)
	require.True(t, json.Valid(cfg))
}
