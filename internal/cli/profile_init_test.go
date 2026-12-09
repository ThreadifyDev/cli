package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestProfileInitWorksOfflineAndProducesCompilableScaffold(t *testing.T) {
	enableVerbose(t)
	profileInitOffline(t)
	t.Chdir(t.TempDir())
	// Even a broken saved config must not block this local command.
	config := filepath.Join(t.TempDir(), "cli.yaml")
	require.NoError(t, os.WriteFile(config, []byte("invalid: ["), 0600))
	t.Setenv("THREADIFY_CLI_CONFIG", config)

	var out, stderr bytes.Buffer
	err := Run(context.Background(), []string{"profile", "init", "customers", "--json"}, strings.NewReader(""), &out, &stderr)
	require.NoError(t, err)
	var result struct {
		Slug    string `json:"slug"`
		File    string `json:"file"`
		Created bool   `json:"created"`
	}
	require.NoError(t, json.Unmarshal(out.Bytes(), &result), out.String())
	require.Equal(t, "customers", result.Slug)
	require.Equal(t, filepath.Join(defaultProfilesDir, "customers.profile.ts"), result.File)
	require.True(t, result.Created)
	require.Contains(t, stderr.String(), "Editor setup deferred")
	require.Contains(t, stderr.String(), "automatically")

	comp, err := compileProfileFile(result.File)
	require.NoError(t, err)
	require.Equal(t, "customers", comp.Slug)
	require.Equal(t, []string{"customer_id"}, comp.Refs)
	require.Contains(t, comp.Compiled, `require("@threadify/profiles")`)

	// Uncommenting the sample query-builder metric produces a compilable metric.
	uncommented := strings.ReplaceAll(comp.Source, "// const dailyVolume", "const dailyVolume")
	uncommented = strings.ReplaceAll(uncommented, "//   ", "  ")
	uncommented = strings.ReplaceAll(uncommented, "// daily_volume:", "daily_volume:")
	uncommented = strings.ReplaceAll(uncommented, "// },", "},")
	uncommented = strings.ReplaceAll(uncommented, "// { metric:", "{ metric:")
	compWithMetric, err := compileProfileSource(uncommented, result.File)
	require.NoError(t, err)
	require.Equal(t, []string{"daily_volume"}, compWithMetric.MetricKeys)

	_, err = os.Stat(profileLockPath)
	require.True(t, os.IsNotExist(err), "local scaffolding must not create a sync lockfile")
}

func TestProfileInitTextMentionsAutoInstallWhenOffline(t *testing.T) {
	enableVerbose(t)
	profileInitOffline(t)
	t.Chdir(t.TempDir())
	var out, stderr bytes.Buffer
	err := Run(context.Background(), []string{"profile", "init", "order-accounts"}, strings.NewReader(""), &out, &stderr)
	require.NoError(t, err)
	require.Contains(t, out.String(), "Created threadify/profiles/order-accounts.profile.ts\n")
	require.Contains(t, out.String(), "Next: edit its refs and metrics")
	require.Contains(t, stderr.String(), "Editor setup deferred")
}

func TestProfileInitPreservesExistingFileEvenWithForce(t *testing.T) {
	profileInitOffline(t)
	dir := t.TempDir()
	out, err := invoke(t, "", "profile", "init", "customer_accounts", "--dir", dir)
	require.NoError(t, err)
	require.Contains(t, out, "Created ")
	target := filepath.Join(dir, "customer_accounts.profile.ts")
	require.NoError(t, os.WriteFile(target, []byte("my unsaved work"), 0644))
	_, err = invoke(t, "", "profile", "init", "customer_accounts", "--dir", dir, "--force")
	require.ErrorContains(t, err, "already exists")
	source, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, "my unsaved work", string(source))
}

func TestProfileInitRejectsMissingSlugsAndPaths(t *testing.T) {
	profileInitOffline(t)
	dir := filepath.Join(t.TempDir(), "not-created")
	for _, slug := range []string{"", "../outside", "nested/slug", `nested\slug`, ".", "..", "with spaces", `bad"slug`} {
		_, err := invoke(t, "", "profile", "init", slug, "--dir", dir)
		require.Error(t, err, slug)
	}
	_, err := invoke(t, "", "profile", "init", "--dir", dir)
	require.ErrorContains(t, err, "requires a slug")
	_, err = invoke(t, "", "profile", "init", "one", "two", "--dir", dir)
	require.ErrorContains(t, err, "requires a slug")
	_, err = os.Stat(dir)
	require.True(t, os.IsNotExist(err))
}

func profileInitOffline(t *testing.T) {
	t.Helper()
	t.Setenv("THREADIFY_CLI_CONFIG", filepath.Join(t.TempDir(), "cli.yaml"))
	t.Setenv("THREADIFY_API_URL", "")
	t.Setenv("THREADIFY_ENGINE_URL", "")
	t.Setenv("THREADIFY_API_KEY", "")
}
