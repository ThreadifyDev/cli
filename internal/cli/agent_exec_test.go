package cli

import (
	"bufio"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRepoRunCommandApprovalAndExecution(t *testing.T) {
	repo := t.TempDir()
	subDir := filepath.Join(repo, "sub")
	require.NoError(t, os.MkdirAll(subDir, 0o755))

	t.Run("approved command runs in repo subdirectory and captures output", func(t *testing.T) {
		var out, errOut bytes.Buffer
		sb, err := newRepoSandbox(repo, defaultRulebooksDir, nil, bufio.NewReader(strings.NewReader("y\n")), &out, &errOut, false, false)
		require.NoError(t, err)

		res := sb.execute(context.Background(), "repo_run_command", map[string]any{
			"command": "echo hello-from-sub",
			"cwd":     "sub",
			"reason":  "verify tool output",
		})
		require.Equal(t, true, res["ok"])
		require.Equal(t, true, res["ran"])
		require.Equal(t, 0, res["exit_code"])
		require.Equal(t, "sub", res["cwd"])
		require.Contains(t, res["stdout"], "hello-from-sub")
		require.Contains(t, out.String(), "Proposed command: echo hello-from-sub")
	})

	t.Run("declined command does not execute", func(t *testing.T) {
		marker := filepath.Join(repo, "should-not-exist.txt")
		var out, errOut bytes.Buffer
		sb, err := newRepoSandbox(repo, defaultRulebooksDir, nil, bufio.NewReader(strings.NewReader("n\n")), &out, &errOut, false, false)
		require.NoError(t, err)

		res := sb.execute(context.Background(), "repo_run_command", map[string]any{
			"command": "touch should-not-exist.txt",
		})
		require.Equal(t, false, res["ok"])
		require.Equal(t, false, res["ran"])
		require.Equal(t, true, res["declined"])
		_, statErr := os.Stat(marker)
		require.True(t, os.IsNotExist(statErr))
	})

	t.Run("disabled in --auto mode even with --yes", func(t *testing.T) {
		var out, errOut bytes.Buffer
		sb, err := newRepoSandbox(repo, defaultRulebooksDir, nil, bufio.NewReader(strings.NewReader("y\n")), &out, &errOut, true, false)
		require.NoError(t, err)
		sb.autoApprove = true

		res := sb.execute(context.Background(), "repo_run_command", map[string]any{
			"command": "echo nope",
		})
		require.Equal(t, false, res["ok"])
		require.Equal(t, false, res["ran"])
		require.Contains(t, res["error"], "--auto")
	})

	t.Run("rejects cwd traversal outside repo", func(t *testing.T) {
		var out, errOut bytes.Buffer
		sb, err := newRepoSandbox(repo, defaultRulebooksDir, nil, bufio.NewReader(strings.NewReader("y\n")), &out, &errOut, false, false)
		require.NoError(t, err)

		res := sb.execute(context.Background(), "repo_run_command", map[string]any{
			"command": "pwd",
			"cwd":     "../",
		})
		require.Equal(t, false, res["ok"])
		require.Equal(t, false, res["ran"])
		require.Contains(t, res["error"], "repository root")
	})

	t.Run("captures non-zero exit code cleanly", func(t *testing.T) {
		var out, errOut bytes.Buffer
		sb, err := newRepoSandbox(repo, defaultRulebooksDir, nil, bufio.NewReader(strings.NewReader("yes\n")), &out, &errOut, false, false)
		require.NoError(t, err)

		res := sb.execute(context.Background(), "repo_run_command", map[string]any{
			"command": "echo err-msg >&2; exit 7",
		})
		require.Equal(t, false, res["ok"])
		require.Equal(t, true, res["ran"])
		require.Equal(t, 7, res["exit_code"])
		require.Contains(t, res["stderr"], "err-msg")
	})

	t.Run("rejects duplicated cwd path prefix before prompting user", func(t *testing.T) {
		var out, errOut bytes.Buffer
		sb, err := newRepoSandbox(repo, defaultRulebooksDir, nil, bufio.NewReader(strings.NewReader("y\n")), &out, &errOut, false, false)
		require.NoError(t, err)

		res := sb.execute(context.Background(), "repo_run_command", map[string]any{
			"command": "python -m py_compile sub/tool.py",
			"cwd":     "sub",
			"reason":  "compile check",
		})
		require.Equal(t, false, res["ok"])
		require.Equal(t, false, res["ran"])
		require.Equal(t, "sub", res["cwd"])
		require.Contains(t, res["error"], `while cwd is already "sub"`)
		require.NotContains(t, out.String(), "Run this command?", "must fail fast without prompting the user")
	})
}
