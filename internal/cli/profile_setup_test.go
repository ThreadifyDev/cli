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

const testProfileTypes = `declare module "@threadify/profiles" { export function profile(slug: string, def: any): any; }`

func TestProfileCommandsInstallMissingEditorFilesAutomatically(t *testing.T) {
	enableVerbose(t)
	for _, command := range [][]string{
		{"init", "orders"},
		{"pull", "customers"},
		{"diff", "threadify/profiles/customers.profile.ts"},
		{"diff", "customers@1", "customers@2"},
		{"test", "threadify/profiles/customers.profile.ts"},
		{"sync", "threadify/profiles/customers.profile.ts"},
	} {
		t.Run(strings.Join(command, " "), func(t *testing.T) {
			t.Chdir(t.TempDir())
			t.Setenv("THREADIFY_API_URL", "")
			downloads := 0
			setup(t, func(w http.ResponseWriter, r *http.Request) {
				require.Equal(t, "test-private-key", r.Header.Get("X-API-Key"))
				if r.URL.Path == "/proxy/v1/profiles/sync" {
					fmt.Fprint(w, `{"profile":{"slug":"customers","latestVersion":1},"version":{"slug":"customers","version":1,"status":"draft"}}`)
					return
				}
				var req struct{ Query string }
				require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
				var data any
				switch {
				case strings.Contains(req.Query, "profilesSdk"):
					downloads++
					data = map[string]any{"profilesSdk": map[string]string{"types": testProfileTypes, "etag": "test-profile-etag"}}
				case strings.Contains(req.Query, "profileTest"):
					data = map[string]any{"profileTest": map[string]any{"slug": "customers", "name": "Customers", "range": "30d", "overviewValid": true}}
				default:
					data = map[string]any{"profileDefinition": map[string]any{
						"profile": map[string]any{"id": "customers-id", "slug": "customers", "name": "Customers", "latestVersion": 1},
						"version": map[string]any{"version": 1, "slug": "customers", "status": "live", "source": sampleCustomersProfileTS},
					}}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
			})
			require.NoError(t, os.MkdirAll(defaultProfilesDir, 0755))
			require.NoError(t, os.WriteFile(filepath.Join(defaultProfilesDir, "customers.profile.ts"), []byte(sampleCustomersProfileTS), 0644))

			var output, stderr bytes.Buffer
			args := append([]string{"profile"}, command...)
			args = append(args, "--json")
			err := Run(context.Background(), args, strings.NewReader(""), &output, &stderr)
			require.NoError(t, err)
			require.True(t, json.Valid(output.Bytes()), "setup must not mix status messages into JSON: %s", output.String())
			require.Equal(t, 1, downloads)

			types, err := os.ReadFile(".threadify/profiles.d.ts")
			require.NoError(t, err)
			require.Equal(t, testProfileTypes, string(types))
			etag, err := os.ReadFile(".threadify/profiles-sdk.etag")
			require.NoError(t, err)
			require.Equal(t, "test-profile-etag\n", string(etag))
			require.FileExists(t, ".threadify/profiles.tsconfig.json")
			require.Contains(t, stderr.String(), "Installed editor types")

			// The next command reuses existing types without redownloading.
			require.NoError(t, os.WriteFile(".threadify/profiles.d.ts", []byte("// local profile types"), 0644))
			_, err = invoke(t, "", "profile", "init", "second")
			require.NoError(t, err)
			require.Equal(t, 1, downloads)
			types, err = os.ReadFile(".threadify/profiles.d.ts")
			require.NoError(t, err)
			require.Equal(t, "// local profile types", string(types))
		})
	}
}

func TestProfileInitDefersEditorSetupAndRetriesWithoutBlockingScaffold(t *testing.T) {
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
				types := testProfileTypes
				if fail {
					types = ""
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"profilesSdk": map[string]string{"types": types}}})
			})
			var output, stderr bytes.Buffer
			err := Run(context.Background(), []string{"profile", "init", "offline", "--json"}, strings.NewReader(""), &output, &stderr)
			require.NoError(t, err)
			require.True(t, json.Valid(output.Bytes()))
			require.FileExists(t, "threadify/profiles/offline.profile.ts")
			require.NoFileExists(t, ".threadify/profiles.d.ts")
			require.Contains(t, stderr.String(), "Editor setup deferred")

			fail = false
			_, err = invoke(t, "", "profile", "init", "online")
			require.NoError(t, err)
			require.Equal(t, 2, downloads)
			require.FileExists(t, ".threadify/profiles.d.ts")
		})
	}
}

func TestProfileSetupNeverTouchesRulesOrAppTSConfig(t *testing.T) {
	root := t.TempDir()
	sdkDir := filepath.Join(root, ".threadify")
	require.NoError(t, os.MkdirAll(sdkDir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(sdkDir, "rules.d.ts"), []byte("// rules types"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(sdkDir, "tsconfig.json"), []byte(`{"rules":true}`), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(sdkDir, "profiles.d.ts"), []byte(testProfileTypes), 0644))

	// Profiles kept beside app code: don't create tsconfig.json there.
	src := filepath.Join(root, "src")
	require.NoError(t, os.MkdirAll(src, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(src, "index.ts"), []byte("export {}"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(src, "customers.profile.ts"), []byte(sampleCustomersProfileTS), 0644))
	result, err := installProfileEditorFiles(context.Background(), nil, root, src, false)
	require.NoError(t, err)
	require.False(t, result.ProfileTSConfigCreated)
	require.NoFileExists(t, filepath.Join(src, "tsconfig.json"))

	// Profiles kept beside rulebooks: don't create or overwrite tsconfig.json there either.
	rulesDir := filepath.Join(root, "threadify", "rulebooks")
	require.NoError(t, os.MkdirAll(rulesDir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(rulesDir, "payments.rulebook.ts"), []byte(samplePaymentsTS), 0644))
	result, err = installProfileEditorFiles(context.Background(), nil, root, rulesDir, false)
	require.NoError(t, err)
	require.False(t, result.ProfileTSConfigCreated)
	require.NoFileExists(t, filepath.Join(rulesDir, "tsconfig.json"))

	// Profiles at the project root: never create a root tsconfig.json.
	result, err = installProfileEditorFiles(context.Background(), nil, root, root, false)
	require.NoError(t, err)
	require.False(t, result.ProfileTSConfigCreated)
	require.NoFileExists(t, filepath.Join(root, "tsconfig.json"))

	// Dedicated profiles folder gets its own tsconfig.json pointing to ../../.threadify/profiles.d.ts.
	profilesDir := filepath.Join(root, defaultProfilesDir)
	result, err = installProfileEditorFiles(context.Background(), nil, root, profilesDir, false)
	require.NoError(t, err)
	require.True(t, result.ProfileTSConfigCreated)
	cfg, err := os.ReadFile(filepath.Join(profilesDir, "tsconfig.json"))
	require.NoError(t, err)
	require.Contains(t, string(cfg), `"../../.threadify/profiles.d.ts"`)
	require.Contains(t, string(cfg), `"./**/*.profile.ts"`)
	require.True(t, json.Valid(cfg))

	// Existing rules.d.ts and .threadify/tsconfig.json remain completely untouched.
	rulesTypes, err := os.ReadFile(filepath.Join(sdkDir, "rules.d.ts"))
	require.NoError(t, err)
	require.Equal(t, "// rules types", string(rulesTypes))
	rulesCfg, err := os.ReadFile(filepath.Join(sdkDir, "tsconfig.json"))
	require.NoError(t, err)
	require.Equal(t, `{"rules":true}`, string(rulesCfg))
}

func TestExplicitProfileSetupRefreshesTypesAndKeepsCustomConfig(t *testing.T) {
	root := t.TempDir()
	t.Setenv("THREADIFY_API_URL", "")
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"profilesSdk": map[string]string{"types": testProfileTypes, "etag": "new-etag"}}})
	})
	require.NoError(t, os.MkdirAll(filepath.Join(root, ".threadify"), 0755))
	require.NoError(t, os.MkdirAll(filepath.Join(root, defaultProfilesDir), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(root, ".threadify/profiles.d.ts"), []byte("// old"), 0644))
	customCfg := filepath.Join(root, ".threadify/profiles.tsconfig.json")
	require.NoError(t, os.WriteFile(customCfg, []byte("custom profile config"), 0644))

	out, err := invoke(t, "", "profile", "setup", "--dir", root, "--json")
	require.NoError(t, err)
	require.True(t, json.Valid([]byte(out)))
	types, err := os.ReadFile(filepath.Join(root, ".threadify/profiles.d.ts"))
	require.NoError(t, err)
	require.Equal(t, testProfileTypes, string(types))
	contents, err := os.ReadFile(customCfg)
	require.NoError(t, err)
	require.Equal(t, "custom profile config", string(contents))
	require.FileExists(t, filepath.Join(root, defaultProfilesDir, "tsconfig.json"))
}

func TestAutomaticProfileSetupHonorsCancellation(t *testing.T) {
	enableVerbose(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var stderr bytes.Buffer
	start := time.Now()
	autoProfileSetup(ctx, &client{base: "http://127.0.0.1:1", key: "test", timeout: time.Minute}, t.TempDir(), &stderr)
	require.Less(t, time.Since(start), time.Second)
	require.Contains(t, stderr.String(), "Editor setup deferred")
}

func TestInstallProfileDirConfigWithRelativeProjectDir(t *testing.T) {
	t.Chdir(t.TempDir())
	projectDir := "relproj"
	profileDir := filepath.Join(projectDir, defaultProfilesDir)
	typesFile := filepath.Join(projectDir, ".threadify", "profiles.d.ts")
	require.NoError(t, os.MkdirAll(filepath.Dir(typesFile), 0o755))
	require.NoError(t, os.WriteFile(typesFile, []byte(testProfileTypes), 0o644))

	target, created, err := installProfileDirConfig(projectDir, profileDir, typesFile)
	require.NoError(t, err)
	require.True(t, created)
	cfg, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Contains(t, string(cfg), `"../../.threadify/profiles.d.ts"`)
	require.True(t, json.Valid(cfg))
}
