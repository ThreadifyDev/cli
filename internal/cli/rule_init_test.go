package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRuleInitWorksWithoutConfigAndProducesEditableScaffold(t *testing.T) {
	ruleInitOffline(t)
	t.Chdir(t.TempDir())
	// Even a broken saved config must not block this local command.
	config := filepath.Join(t.TempDir(), "cli.yaml")
	require.NoError(t, os.WriteFile(config, []byte("invalid: ["), 0600))
	t.Setenv("THREADIFY_CLI_CONFIG", config)
	out, err := invoke(t, "", "rule", "init", "checkout", "--json")
	require.NoError(t, err)
	var result struct {
		Name    string `json:"name"`
		File    string `json:"file"`
		Created bool   `json:"created"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &result))
	require.Equal(t, "checkout", result.Name)
	require.Equal(t, filepath.Join(defaultRulebooksDir, "checkout.rulebook.ts"), result.File)
	require.True(t, result.Created)
	comp, err := compileRulebookFile(result.File)
	require.NoError(t, err)
	require.Equal(t, "checkout", comp.Name)
	require.Empty(t, comp.Rules)
	// Copying the sample into the rules array produces a compilable first rule.
	exampleStart := strings.Index(comp.Source, "// buildRule(")
	require.Greater(t, exampleStart, 0)
	example := strings.ReplaceAll(comp.Source[exampleStart:], "// ", "")
	withExample := strings.Replace(comp.Source, "]);", example+"]);", 1)
	compiledExample, err := compileRulebookSource(withExample, result.File)
	require.NoError(t, err)
	require.Equal(t, []string{"Require a reference"}, compiledExample.Rules)
	_, err = os.Stat(rulebookLockPath)
	require.True(t, os.IsNotExist(err), "local scaffolding must not create a sync lockfile")
}

func TestRuleInitPreservesExistingFileEvenWithForce(t *testing.T) {
	ruleInitOffline(t)
	dir := t.TempDir()
	out, err := invoke(t, "", "rule", "init", "refund_review", "--dir", dir)
	require.NoError(t, err)
	require.Contains(t, out, "local only")
	target := filepath.Join(dir, "refund_review.rulebook.ts")
	require.NoError(t, os.WriteFile(target, []byte("my unsaved work"), 0644))
	_, err = invoke(t, "", "rule", "init", "refund_review", "--dir", dir, "--force")
	require.ErrorContains(t, err, "already exists")
	source, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, "my unsaved work", string(source))
}

func TestRuleInitRejectsMissingNamesAndPaths(t *testing.T) {
	ruleInitOffline(t)
	dir := filepath.Join(t.TempDir(), "not-created")
	for _, name := range []string{"", "../outside", "nested/name", `nested\name`, ".", "..", "with spaces", `bad"name`} {
		_, err := invoke(t, "", "rule", "init", name, "--dir", dir)
		require.Error(t, err, name)
	}
	_, err := invoke(t, "", "rule", "init", "--dir", dir)
	require.ErrorContains(t, err, "requires a name")
	_, err = invoke(t, "", "rule", "init", "one", "two", "--dir", dir)
	require.ErrorContains(t, err, "requires a name")
	_, err = os.Stat(dir)
	require.True(t, os.IsNotExist(err))
}

func ruleInitOffline(t *testing.T) {
	t.Helper()
	t.Setenv("THREADIFY_CLI_CONFIG", filepath.Join(t.TempDir(), "cli.yaml"))
	t.Setenv("THREADIFY_API_URL", "")
	t.Setenv("THREADIFY_ENGINE_URL", "")
	t.Setenv("THREADIFY_API_KEY", "")
}
