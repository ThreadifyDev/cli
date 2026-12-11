package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestJobInitProvidersOffline(t *testing.T) {
	for _, provider := range []string{"nango", "fused"} {
		t.Run(provider, func(t *testing.T) {
			root := t.TempDir()
			t.Chdir(root)
			t.Setenv("THREADIFY_CLI_CONFIG", filepath.Join(root, "cli.yaml"))
			t.Setenv("THREADIFY_API_URL", "")
			t.Setenv("THREADIFY_ENGINE_URL", "")
			t.Setenv("THREADIFY_API_KEY", "")
			out, err := invoke(t, "", "job", "init", "notify", "--provider="+provider, "--dir", "custom/jobs", "--json")
			require.NoError(t, err)
			var result map[string]any
			require.NoError(t, json.Unmarshal([]byte(out), &result))
			require.Equal(t, provider, result["provider"])
			file := filepath.Join("custom", "jobs", "notify.job.ts")
			compiled, err := compileJobFile(file)
			require.NoError(t, err)
			require.Equal(t, "notify", compiled.Name)
			require.Equal(t, []string{"call_" + provider}, compiled.DeclaredSteps)
			require.Contains(t, compiled.Source, "ctx."+provider+"(")
			require.NotContains(t, compiled.Source, "ctx.http(")
			types, err := os.ReadFile(filepath.Join(".threadify", "jobs.d.ts"))
			require.NoError(t, err)
			require.Contains(t, string(types), "nango<T = Json>")
			require.Contains(t, string(types), "interface JobNangoOptions")
			require.FileExists(t, filepath.Join("custom", "jobs", "tsconfig.json"))
			if provider == "nango" {
				require.NoFileExists(t, filepath.Join(".threadify", "types", "fused-operations.d.ts"))
			} else {
				require.FileExists(t, filepath.Join(".threadify", "types", "fused-operations.d.ts"))
			}

			_, err = invoke(t, "", "job", "init", "--provider", provider, "notify", "--dir", "custom/jobs")
			require.ErrorContains(t, err, "already exists")
			unchanged, err := os.ReadFile(file)
			require.NoError(t, err)
			require.Equal(t, compiled.Source, string(unchanged))
		})
	}
}

func TestJobInitNangoSkipsFusedDiscovery(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("THREADIFY_CLI_CONFIG", filepath.Join(root, "cli.yaml"))
	var fusedQueries atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/jobs/sdk" {
			_, _ = w.Write([]byte(embeddedJobsDTS))
			return
		}
		var request struct{ Query string }
		require.NoError(t, json.NewDecoder(r.Body).Decode(&request))
		if strings.Contains(request.Query, "fusedOpenApi") {
			fusedQueries.Add(1)
		}
		_, _ = w.Write([]byte(`{"data":{"jobs":{"items":[],"totalCount":0}}}`))
	}))
	t.Cleanup(server.Close)
	path := filepath.Join(".threadify", "types", "fused-operations.d.ts")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0755))
	existing := []byte("// Existing Fused types in a mixed-provider project\n")
	require.NoError(t, os.WriteFile(path, existing, 0644))
	for _, name := range []string{"notify", ""} {
		args := []string{"job", "init", "--provider", "nango", "--api-url", server.URL, "--key", "test-key", "--json"}
		if name != "" {
			args = append(args, name)
		}
		out, err := invoke(t, "", args...)
		require.NoError(t, err)
		if name == "" {
			require.NotContains(t, out, "fusedTypesFile")
		}
	}
	require.Zero(t, fusedQueries.Load())
	contents, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, existing, contents)
}

func TestJobProviderValidationBeforeWrites(t *testing.T) {
	for _, args := range [][]string{
		{"init", "notify", "--provider=unknown"},
		{"init", "--provider=http"},
		{"init", "--provider="},
		{"test", "notify.job.ts", "--provider=nango"},
		{"sync", "--provider=fused"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			root := t.TempDir()
			t.Chdir(root)
			_, err := invoke(t, "", append([]string{"job"}, args...)...)
			require.ErrorContains(t, err, "--provider")
			entries, err := os.ReadDir(root)
			require.NoError(t, err)
			require.Empty(t, entries)
		})
	}
}
