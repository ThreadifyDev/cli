package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func editArgs(oldText, newText string) []any {
	return []any{map[string]any{"old_text": oldText, "new_text": newText}}
}

func fileEntry(path string, edits []any, newContent string) map[string]any {
	m := map[string]any{"path": path}
	if edits != nil {
		m["edits"] = edits
	}
	if newContent != "" {
		m["new_content"] = newContent
	}
	return m
}

func codeArgs(summary string, files ...map[string]any) map[string]any {
	list := make([]any, len(files))
	for i, f := range files {
		list[i] = f
	}
	return map[string]any{"summary": summary, "files": list}
}

func payStepArgs(summary string) map[string]any {
	return codeArgs(summary, fileEntry("src/pay.ts",
		editArgs("export function charge() { return true; }", "export function charge() { return thread.step('charge', () => true); }"), ""))
}

// gitModes runs fn once with git (skipped when git is missing) and once with
// the direct-write fallback.
func gitModes(t *testing.T, fn func(t *testing.T)) {
	t.Run("git", func(t *testing.T) {
		if lookGit() == "" {
			t.Skip("git not installed")
		}
		fn(t)
	})
	t.Run("direct write fallback", func(t *testing.T) {
		orig := lookGit
		lookGit = func() string { return "" }
		t.Cleanup(func() { lookGit = orig })
		fn(t)
	})
}

func TestProposeCodeChangeGuardrailsAndValidation(t *testing.T) {
	repo := t.TempDir()
	outside := t.TempDir()
	writeTestFile(t, outside, "outside.txt", "secret\n")
	writeTestFile(t, repo, "src/app.ts", "export function a() { return 1; }\nexport function b() { return 1; }\n")
	writeTestFile(t, repo, ".env", "API_KEY=secret\n")
	writeTestFile(t, repo, "certs/server.key", "PRIVATE\n")
	writeTestFile(t, repo, "bin/blob.dat", "abc\x00def")
	require.NoError(t, os.Symlink(filepath.Join(outside, "outside.txt"), filepath.Join(repo, "link.ts")))

	sb, err := newRepoSandbox(repo, defaultRulebooksDir, nil, bufio.NewReader(strings.NewReader("")), &bytes.Buffer{}, &bytes.Buffer{}, true, false)
	require.NoError(t, err)
	defer sb.close()

	cases := []struct {
		name      string
		args      map[string]any
		wantError string
	}{
		{"files required", map[string]any{"summary": "x"}, "files is required"},
		{"missing path", codeArgs("test", fileEntry("", nil, "x")), "path is required"},
		{"parent traversal blocked", codeArgs("escape", fileEntry("../outside.txt", nil, "x")), "must be relative and stay inside the repository root"},
		{"mounted skills read-only", codeArgs("mount", fileEntry("@skills/foo/SKILL.md", nil, "x")), "read-only"},
		{"rulebook redirected to propose_rulebook", codeArgs("rb", fileEntry("threadify/rulebooks/orders.rulebook.ts", nil, "export default {}")), "use propose_rulebook"},
		{"secret env blocked", codeArgs("env", fileEntry(".env", editArgs("API_KEY=secret", "API_KEY=other"), "")), "sensitive/secret"},
		{"secret key blocked", codeArgs("key", fileEntry("certs/server.key", editArgs("PRIVATE", "PUBLIC"), "")), "sensitive/secret"},
		{"git dir blocked", codeArgs("git", fileEntry(".git/config", nil, "x")), "restricted directory"},
		{"symlink target blocked", codeArgs("sym", fileEntry("link.ts", editArgs("secret", "changed"), "")), "stay inside the repository root"},
		{"binary file blocked", codeArgs("bin", fileEntry("bin/blob.dat", editArgs("abc", "xyz"), "")), "binary"},
		{"existing file requires edits not whole overwrite", codeArgs("overwrite", fileEntry("src/app.ts", nil, "completely replaced\n")), "supply edits"},
		{"old_text not found", codeArgs("missing", fileEntry("src/app.ts", editArgs("nonexistent()", "step()"), "")), "old_text not found"},
		{"ambiguous old_text rejected", codeArgs("ambig", fileEntry("src/app.ts", editArgs("return 1;", "return 2;"), "")), "matches multiple locations"},
		{
			"later edit cannot match text an earlier edit replaced",
			codeArgs("overlap", fileEntry("src/app.ts", []any{
				map[string]any{"old_text": "export function a() { return 1; }", "new_text": "export function a() { return 2; }"},
				map[string]any{"old_text": "function a() { return 1; }\nexport function b()", "new_text": "x"},
			}, "")),
			"old_text not found",
		},
		{
			"duplicate file in batch rejected",
			codeArgs("dup",
				fileEntry("src/app.ts", editArgs("export function a() { return 1; }", "export function a() { return 2; }"), ""),
				fileEntry("src/app.ts", editArgs("export function b() { return 1; }", "export function b() { return 3; }"), "")),
			"duplicate file",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := sb.execute(context.Background(), "propose_code_change", tc.args)
			require.Equal(t, false, res["ok"])
			require.Equal(t, false, res["written"])
			require.Contains(t, res["error"], tc.wantError)
		})
	}
}

func TestProposeCodeChangePreservesCRLFModeAndCreatesNewFiles(t *testing.T) {
	gitModes(t, func(t *testing.T) {
		repo := t.TempDir()
		crlfFile := filepath.Join(repo, "scripts", "run.sh")
		require.NoError(t, os.MkdirAll(filepath.Dir(crlfFile), 0755))
		require.NoError(t, os.WriteFile(crlfFile, []byte("#!/bin/sh\r\necho start\r\necho end\r\n"), 0755))

		var out, errOut bytes.Buffer
		sb, err := newRepoSandbox(repo, defaultRulebooksDir, nil, bufio.NewReader(strings.NewReader("")), &out, &errOut, true, false)
		require.NoError(t, err)
		defer sb.close()

		res := sb.execute(context.Background(), "propose_code_change", codeArgs("Add Threadify step hook",
			fileEntry("scripts/run.sh", editArgs("echo start", "echo threadify_start\necho start"), ""),
			fileEntry("threadify-otel.toml", nil, "[bridge]\nservice = \"orders\"\n")))
		require.Equal(t, true, res["ok"], res["error"])
		require.Equal(t, true, res["written"])
		require.Equal(t, 2, res["applied_hunks"])

		got, err := os.ReadFile(crlfFile)
		require.NoError(t, err)
		require.Equal(t, "#!/bin/sh\r\necho threadify_start\r\necho start\r\necho end\r\n", string(got))
		st, err := os.Stat(crlfFile)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0755), st.Mode().Perm())

		created, err := os.ReadFile(filepath.Join(repo, "threadify-otel.toml"))
		require.NoError(t, err)
		require.Equal(t, "[bridge]\nservice = \"orders\"\n", string(created))
	})
}

func TestGeneratedPatchesAreValidWithRealGitApply(t *testing.T) {
	if lookGit() == "" {
		t.Skip("git not installed")
	}
	repo := t.TempDir()
	runGit := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "git %v failed: %s", args, string(out))
		return string(out)
	}
	runGit("init", "-q")
	writeTestFile(t, repo, "src/orders.ts", "export function createOrder() {\n  return 'ok';\n}\n\nexport function refundOrder() {\n  return 'refunded';\n}\n")
	writeTestFile(t, repo, "src/no_nl.txt", "line one\nline two") // intentionally no trailing newline
	writeTestFile(t, repo, "src/crlf.txt", "a\r\nb\r\n")

	var out, errOut bytes.Buffer
	// Answer "s" at the prompt: save the .patch without touching any target file.
	sb, err := newRepoSandbox(repo, defaultRulebooksDir, nil, bufio.NewReader(strings.NewReader("s\n")), &out, &errOut, false, false)
	require.NoError(t, err)
	defer sb.close()

	res := sb.execute(context.Background(), "propose_code_change", codeArgs("Instrument orders and add Threadify client helper",
		fileEntry("src/threadify.ts", nil, "export const threadifyClient = { ready: true };\n"),
		fileEntry("src/orders.ts", []any{
			map[string]any{"old_text": "export function createOrder() {\n  return 'ok';\n}", "new_text": "import { threadifyClient } from './threadify';\n\nexport function createOrder() {\n  void threadifyClient;\n  return 'ok';\n}"},
			map[string]any{"old_text": "return 'refunded';", "new_text": "return 'refunded_step';"},
		}, ""),
		fileEntry("src/no_nl.txt", editArgs("line two", "line two updated"), ""),
		fileEntry("src/crlf.txt", editArgs("b", "B"), "")))
	require.Equal(t, true, res["ok"], res["error"])
	require.Equal(t, false, res["written"])
	require.Equal(t, "saved_patch", res["reason"])
	savedPatch, _ := res["saved_patch"].(string)
	require.Equal(t, "threadify-patch-1.patch", savedPatch)

	_, err = os.Stat(filepath.Join(repo, "src", "threadify.ts"))
	require.True(t, os.IsNotExist(err), "targets must be untouched until applied")

	runGit("apply", "--check", savedPatch)
	runGit("apply", savedPatch)

	for path, want := range map[string]string{
		"src/threadify.ts": "export const threadifyClient = { ready: true };\n",
		"src/no_nl.txt":    "line one\nline two updated",
		"src/crlf.txt":     "a\r\nB\r\n",
	} {
		got, err := os.ReadFile(filepath.Join(repo, path))
		require.NoError(t, err)
		require.Equal(t, want, string(got), path)
	}
	orders, err := os.ReadFile(filepath.Join(repo, "src", "orders.ts"))
	require.NoError(t, err)
	require.Contains(t, string(orders), "import { threadifyClient } from './threadify';")
	require.Contains(t, string(orders), "return 'refunded_step';")
}

func TestMultiFileBatchAtomicApplyConflictAndUndo(t *testing.T) {
	gitModes(t, func(t *testing.T) {
		repo := t.TempDir()
		writeTestFile(t, repo, "src/a.ts", "export const a = 1;\n")
		writeTestFile(t, repo, "src/b.ts", "export const b = 2;\n")

		var out, errOut bytes.Buffer
		sb, err := newRepoSandbox(repo, defaultRulebooksDir, nil, bufio.NewReader(strings.NewReader("")), &out, &errOut, false, false)
		require.NoError(t, err)
		defer sb.close()
		ctx := context.Background()

		// 1. If any file changed since the proposal, nothing is written.
		set, err := sb.preparePatchSet(ctx, codeArgs("Batch edit a and b",
			fileEntry("src/a.ts", editArgs("a = 1;", "a = 10;"), ""),
			fileEntry("src/b.ts", editArgs("b = 2;", "b = 20;"), "")))
		require.NoError(t, err)
		writeTestFile(t, repo, "src/b.ts", "export const b = 999;\n")
		require.ErrorIs(t, sb.applyPatchSet(ctx, set), errFileChangedOnDisk)
		gotA, _ := os.ReadFile(filepath.Join(repo, "src/a.ts"))
		require.Equal(t, "export const a = 1;\n", string(gotA))

		// 2. A modified file plus a new file apply together, and /undo reverts both.
		writeTestFile(t, repo, "src/b.ts", "export const b = 2;\n")
		set2, err := sb.preparePatchSet(ctx, codeArgs("Add helper and update a",
			fileEntry("src/a.ts", editArgs("a = 1;", "a = 10;"), ""),
			fileEntry("src/new_helper.ts", nil, "export const helper = true;\n")))
		require.NoError(t, err)
		previewPath := sb.ensurePatchStore().register(set2)
		if set2.Patch != "" {
			require.FileExists(t, previewPath)
		} else {
			require.Empty(t, previewPath, "no preview file without git")
		}

		require.NoError(t, sb.applyPatchSet(ctx, set2))
		for _, f := range set2.Files {
			got, err := os.ReadFile(f.AbsPath)
			require.NoError(t, err)
			require.Equal(t, string(f.New), string(got), "applied bytes must equal the previewed bytes")
		}

		// /undo refuses to clobber a manual edit made after applying.
		writeTestFile(t, repo, "src/a.ts", "export const a = 42; // manual edit\n")
		_, err = sb.undoLastApplied()
		require.ErrorContains(t, err, "modified after applying")
		require.FileExists(t, filepath.Join(repo, "src/new_helper.ts"))

		writeTestFile(t, repo, "src/a.ts", "export const a = 10;\n")
		reverted, err := sb.undoLastApplied()
		require.NoError(t, err)
		require.ElementsMatch(t, []string{"src/a.ts", "src/new_helper.ts"}, reverted)
		gotA, _ = os.ReadFile(filepath.Join(repo, "src/a.ts"))
		require.Equal(t, "export const a = 1;\n", string(gotA))
		require.NoFileExists(t, filepath.Join(repo, "src/new_helper.ts"))

		// Closing the sandbox removes the temp preview directory.
		sb.close()
		if previewPath != "" {
			require.NoFileExists(t, previewPath)
		}
	})
}

func TestWithoutGitPromptsAndWritesDirectly(t *testing.T) {
	orig := lookGit
	lookGit = func() string { return "" }
	defer func() { lookGit = orig }()

	repo := t.TempDir()
	writeTestFile(t, repo, "src/pay.ts", "export function charge() { return true; }\n")
	var out, errOut bytes.Buffer
	sb, err := newRepoSandbox(repo, defaultRulebooksDir, nil, bufio.NewReader(strings.NewReader("y\n")), &out, &errOut, false, false)
	require.NoError(t, err)
	defer sb.close()

	res := sb.execute(context.Background(), "propose_code_change", payStepArgs("Wrap charge"))
	require.Equal(t, true, res["written"], res["error"])
	require.Contains(t, out.String(), "Apply patch to src/pay.ts? [y/N]:")
	require.NotContains(t, out.String(), "Patch file:")
	require.Contains(t, errOut.String(), "git was not found")
	require.Equal(t, "", sb.patchStore.combinedGitPatch())

	_, err = sb.saveSessionPatch("")
	require.ErrorContains(t, err, "require git")
}

func TestPatchOpenInEditorAndInteractiveREPLCommands(t *testing.T) {
	repo := t.TempDir()
	writeTestFile(t, repo, "src/pay.ts", "export function charge() { return true; }\n")

	var openedPaths []string
	origOpen := openPatchFile
	openPatchFile = func(_ context.Context, patchPath string) error {
		openedPaths = append(openedPaths, patchPath)
		return nil
	}
	defer func() { openPatchFile = origOpen }()

	setup(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/sessions":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "sess-patch-1"})
		case r.Method == http.MethodDelete && r.URL.Path == "/proxy/api/harnest/sessions/sess-patch-1":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/responses":
			w.Header().Set("Content-Type", "text/event-stream")
			ev := map[string]any{
				"type":   "response.completed",
				"status": "requires_action",
				"requiredAction": map[string]any{
					"type":      "client_tool",
					"id":        "ct-code-1",
					"name":      "propose_code_change",
					"arguments": payStepArgs("Wrap charge in a Threadify step"),
				},
			}
			b, _ := json.Marshal(ev)
			fmt.Fprintf(w, "data: %s\n\n", b)
		case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/client-tools/ct-code-1":
			// Preview .patch in $TMPDIR must already be removed right after approval (before REPL exit).
			for _, p := range openedPaths {
				require.NoFileExists(t, p)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":     "completed",
				"outputText": "Done.",
			})
		default:
			http.NotFound(w, r)
		}
	})

	// 1. --once --json must never write or prompt.
	var out, errOut bytes.Buffer
	err := Run(context.Background(), []string{"agent", "instrument", "--once", "--json", "--dir", repo}, strings.NewReader(""), &out, &errOut)
	require.NoError(t, err)
	var payload agentOnceJSON
	require.NoError(t, json.Unmarshal(out.Bytes(), &payload))
	require.Len(t, payload.Proposed, 1)
	require.Equal(t, "src/pay.ts", payload.Proposed[0].Path)
	require.Equal(t, "code", payload.Proposed[0].Kind)
	require.False(t, payload.Proposed[0].Written)
	require.Equal(t, "confirmation_required", payload.Proposed[0].Reason)

	// 2. Interactive REPL: press "o" (open patch in editor), then "y" (apply),
	// inspect with "/changes", export with "/patch save exported.patch",
	// revert with "/undo", then "/exit".
	out.Reset()
	errOut.Reset()
	replIn := "instrument pay\no\ny\n/changes\n/patch save exported.patch\n/undo\n/changes\n/exit\n"
	err = Run(context.Background(), []string{"agent", "--dir", repo}, strings.NewReader(replIn), &out, &errOut)
	require.NoError(t, err)
	require.Len(t, openedPaths, 1)
	require.Contains(t, out.String(), "Proposed change: src/pay.ts (1 hunk)")
	require.Contains(t, out.String(), "Patch file:")
	require.Contains(t, out.String(), "Apply patch to src/pay.ts? [y/N/o/s]:")
	require.Contains(t, errOut.String(), "Opened patch in editor")
	require.Contains(t, errOut.String(), "Session changes:")
	require.Contains(t, errOut.String(), "src/pay.ts — applied (1 hunk)")
	require.Contains(t, errOut.String(), "exported.patch")
	require.Contains(t, errOut.String(), "reverted")

	// Exported patch exists and is a valid git diff.
	exportedBytes, err := os.ReadFile(filepath.Join(repo, "exported.patch"))
	require.NoError(t, err)
	require.Contains(t, string(exportedBytes), "diff --git a/src/pay.ts b/src/pay.ts")

	// After /undo, src/pay.ts is cleanly restored to its original contents.
	got, err := os.ReadFile(filepath.Join(repo, "src", "pay.ts"))
	require.NoError(t, err)
	require.Equal(t, "export function charge() { return true; }\n", string(got))
}

type notifyBuffer struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	substr  string
	matched chan struct{}
	once    sync.Once
}

func newNotifyBuffer(substr string) *notifyBuffer {
	return &notifyBuffer{substr: substr, matched: make(chan struct{})}
}

func (n *notifyBuffer) Write(p []byte) (int, error) {
	n.mu.Lock()
	written, err := n.buf.Write(p)
	seen := n.substr != "" && strings.Contains(n.buf.String(), n.substr)
	n.mu.Unlock()
	if seen {
		n.once.Do(func() { close(n.matched) })
	}
	return written, err
}

func (n *notifyBuffer) String() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.buf.String()
}

func TestAgentInterruptCancelsPromptsAndDeletesSession(t *testing.T) {
	t.Run("Ctrl+C at idle REPL prompt exits immediately and deletes session", func(t *testing.T) {
		repo := t.TempDir()
		deleteCalled := make(chan string, 1)
		setup(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/sessions":
				_ = json.NewEncoder(w).Encode(map[string]any{"id": "sess-idle-sigint"})
			case r.Method == http.MethodDelete && r.URL.Path == "/proxy/api/harnest/sessions/sess-idle-sigint":
				deleteCalled <- "sess-idle-sigint"
				w.WriteHeader(http.StatusNoContent)
			default:
				http.NotFound(w, r)
			}
		})

		pr, pw := io.Pipe()
		defer pw.Close()
		defer pr.Close()

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		out := newNotifyBuffer("")
		errOut := newNotifyBuffer("> ")
		done := make(chan error, 1)
		go func() {
			done <- Run(ctx, []string{"agent", "--dir", repo}, pr, out, errOut)
		}()

		select {
		case <-errOut.matched:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for REPL prompt")
		}

		cancel()

		select {
		case err := <-done:
			require.ErrorIs(t, err, context.Canceled)
		case <-time.After(2 * time.Second):
			t.Fatal("REPL did not exit promptly after context cancel")
		}
		select {
		case id := <-deleteCalled:
			require.Equal(t, "sess-idle-sigint", id)
		case <-time.After(2 * time.Second):
			t.Fatal("expected session delete after REPL cancel")
		}
	})

	t.Run("Ctrl+C at propose_code_change prompt exits immediately without printing declined", func(t *testing.T) {
		repo := t.TempDir()
		writeTestFile(t, repo, "src/pay.ts", "export function charge() { return true; }\n")
		deleteCalled := make(chan string, 1)
		setup(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/sessions":
				_ = json.NewEncoder(w).Encode(map[string]any{"id": "sess-patch-sigint"})
			case r.Method == http.MethodDelete && r.URL.Path == "/proxy/api/harnest/sessions/sess-patch-sigint":
				deleteCalled <- "sess-patch-sigint"
				w.WriteHeader(http.StatusNoContent)
			case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/responses":
				w.Header().Set("Content-Type", "text/event-stream")
				ev := map[string]any{
					"type":   "response.completed",
					"status": "requires_action",
					"requiredAction": map[string]any{
						"type":      "client_tool",
						"id":        "ct-cancel-1",
						"name":      "propose_code_change",
						"arguments": payStepArgs("Wrap charge"),
					},
				}
				b, _ := json.Marshal(ev)
				fmt.Fprintf(w, "data: %s\n\n", b)
			default:
				http.NotFound(w, r)
			}
		})

		pr, pw := io.Pipe()
		defer pw.Close()
		defer pr.Close()

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		out := newNotifyBuffer("Apply patch to src/pay.ts? [y/N/o/s]:")
		errOut := newNotifyBuffer("")
		done := make(chan error, 1)
		go func() {
			done <- Run(ctx, []string{"agent", "instrument", "--once", "--dir", repo}, pr, out, errOut)
		}()

		select {
		case <-out.matched:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for propose_code_change confirm prompt")
		}

		cancel()

		select {
		case err := <-done:
			require.ErrorIs(t, err, context.Canceled)
		case <-time.After(2 * time.Second):
			t.Fatal("propose_code_change prompt did not exit promptly after context cancel")
		}
		select {
		case id := <-deleteCalled:
			require.Equal(t, "sess-patch-sigint", id)
		case <-time.After(2 * time.Second):
			t.Fatal("expected session delete after propose_code_change cancel")
		}
		require.NotContains(t, errOut.String(), "declined")
	})

	t.Run("Ctrl+C while --once waits for piped stdin exits immediately", func(t *testing.T) {
		repo := t.TempDir()
		setup(t, func(w http.ResponseWriter, r *http.Request) {
			http.NotFound(w, r)
		})
		pr, pw := io.Pipe()
		defer pw.Close()
		defer pr.Close()

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			done <- Run(ctx, []string{"agent", "--once", "--dir", repo}, pr, &bytes.Buffer{}, &bytes.Buffer{})
		}()

		time.Sleep(40 * time.Millisecond)
		cancel()

		select {
		case err := <-done:
			require.ErrorIs(t, err, context.Canceled)
		case <-time.After(2 * time.Second):
			t.Fatal("--once stdin read did not exit promptly after context cancel")
		}
	})
}

func TestAgentAutoApproveMode(t *testing.T) {
	t.Run("--auto requires a prompt", func(t *testing.T) {
		repo := t.TempDir()
		setup(t, func(w http.ResponseWriter, r *http.Request) {
			http.NotFound(w, r)
		})
		err := Run(context.Background(), []string{"agent", "--auto", "--dir", repo}, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{})
		require.ErrorContains(t, err, "--auto requires a clear prompt")
	})

	t.Run("--auto sends auto_approve state, blocks ask_question, and applies changes without prompting", func(t *testing.T) {
		repo := t.TempDir()
		writeTestFile(t, repo, "src/pay.ts", "export function charge() { return true; }\n")

		var createdState map[string]any
		var askOutput map[string]any
		var codeOutput map[string]any

		setup(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/sessions":
				var body struct {
					State map[string]any `json:"state"`
				}
				require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
				createdState = body.State
				_ = json.NewEncoder(w).Encode(map[string]any{"id": "sess-auto-1"})
			case r.Method == http.MethodDelete && r.URL.Path == "/proxy/api/harnest/sessions/sess-auto-1":
				w.WriteHeader(http.StatusNoContent)
			case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/responses":
				w.Header().Set("Content-Type", "text/event-stream")
				ev := map[string]any{
					"type":   "response.completed",
					"status": "requires_action",
					"requiredAction": map[string]any{
						"type":      "client_tool",
						"id":        "ct-auto-ask",
						"name":      "ask_question",
						"arguments": map[string]any{"question": "Proceed?"},
					},
				}
				b, _ := json.Marshal(ev)
				fmt.Fprintf(w, "data: %s\n\n", b)
			case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/client-tools/ct-auto-ask":
				var body struct {
					Output map[string]any `json:"output"`
				}
				require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
				askOutput = body.Output
				_ = json.NewEncoder(w).Encode(map[string]any{
					"status": "requires_action",
					"requiredAction": map[string]any{
						"type":      "client_tool",
						"id":        "ct-auto-code",
						"name":      "propose_code_change",
						"arguments": payStepArgs("Wrap charge automatically"),
					},
				})
			case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/client-tools/ct-auto-code":
				var body struct {
					Output map[string]any `json:"output"`
				}
				require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
				codeOutput = body.Output
				_ = json.NewEncoder(w).Encode(map[string]any{
					"status":     "completed",
					"outputText": "Applied automatically.",
				})
			default:
				http.NotFound(w, r)
			}
		})

		// Pass an empty stdin + --json (valid because --auto implies --once).
		var out, errOut bytes.Buffer
		err := Run(context.Background(), []string{"agent", "--auto", "--json", "--dir", repo, "Wrap charge in a Threadify step"}, strings.NewReader(""), &out, &errOut)
		require.NoError(t, err)

		require.Equal(t, true, createdState["auto_approve"])
		require.Equal(t, false, askOutput["ok"])
		require.Contains(t, askOutput["error"], "disabled in --auto mode")
		require.Equal(t, true, codeOutput["ok"])
		require.Equal(t, true, codeOutput["written"])

		got, err := os.ReadFile(filepath.Join(repo, "src", "pay.ts"))
		require.NoError(t, err)
		require.Contains(t, string(got), "thread.step('charge'")

		var payload agentOnceJSON
		require.NoError(t, json.Unmarshal(out.Bytes(), &payload))
		require.Equal(t, "Applied automatically.", payload.Output)
		require.Len(t, payload.Proposed, 1)
		require.True(t, payload.Proposed[0].Written)
	})
}

func TestAgentCtrlCInterruptsTurnAndAllowsFollowUp(t *testing.T) {
	t.Run("Ctrl+C during SSE stream cancels only the turn and keeps the same session", func(t *testing.T) {
		repo := t.TempDir()
		var (
			mu           sync.Mutex
			turnCount    int
			seenSessions []string
			firstStarted = make(chan struct{})
		)
		setup(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/sessions":
				_ = json.NewEncoder(w).Encode(map[string]any{"id": "sess-keep-1"})
			case r.Method == http.MethodDelete && r.URL.Path == "/proxy/api/harnest/sessions/sess-keep-1":
				w.WriteHeader(http.StatusNoContent)
			case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/responses":
				var body struct {
					SessionID string `json:"sessionId"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				mu.Lock()
				turnCount++
				cur := turnCount
				seenSessions = append(seenSessions, body.SessionID)
				mu.Unlock()

				w.Header().Set("Content-Type", "text/event-stream")
				flusher, _ := w.(http.Flusher)
				if cur == 1 {
					// Stream partial text then stall until client aborts the turn.
					fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"Working on wrong thing...\"}\n\n")
					if flusher != nil {
						flusher.Flush()
					}
					close(firstStarted)
					<-r.Context().Done()
					return
				}
				fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"status\":\"completed\",\"outputText\":\"Corrected!\"}\n\n")
			default:
				http.NotFound(w, r)
			}
		})

		pr, pw := io.Pipe()
		defer pw.Close()
		defer pr.Close()

		out := newNotifyBuffer("Corrected!")
		errOut := newNotifyBuffer("Interrupted")
		done := make(chan error, 1)
		go func() {
			done <- Run(context.Background(), []string{"agent", "--dir", repo}, pr, out, errOut)
		}()

		// Send turn 1, wait until SSE stream is active, then trigger single SIGINT via HandleInterrupt.
		_, _ = io.WriteString(pw, "do wrong thing\n")
		select {
		case <-firstStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("first turn did not start streaming")
		}
		require.True(t, HandleInterrupt(), "first Ctrl+C during active turn should be absorbed")
		require.False(t, HandleInterrupt(), "second Ctrl+C on same turn should NOT be absorbed")

		select {
		case <-errOut.matched:
		case <-time.After(2 * time.Second):
			t.Fatalf("expected Interrupted notice, stderr=%q", errOut.String())
		}

		// At the idle prompt, HandleInterrupt returns false (would exit process).
		require.False(t, HandleInterrupt())

		// Send correction on the same live session, then exit cleanly.
		_, _ = io.WriteString(pw, "actually do the right thing\n")
		select {
		case <-out.matched:
		case <-time.After(2 * time.Second):
			t.Fatalf("expected follow-up completion, stdout=%q stderr=%q", out.String(), errOut.String())
		}
		_, _ = io.WriteString(pw, "/exit\n")

		select {
		case err := <-done:
			require.NoError(t, err)
		case <-time.After(2 * time.Second):
			t.Fatal("REPL did not exit after /exit")
		}
		mu.Lock()
		defer mu.Unlock()
		require.Equal(t, []string{"sess-keep-1", "sess-keep-1"}, seenSessions)
	})

	t.Run("Ctrl+C during parked client tool rotates session and cleans temp patch", func(t *testing.T) {
		repo := t.TempDir()
		writeTestFile(t, repo, "src/pay.ts", "export function charge() { return true; }\n")

		var (
			mu          sync.Mutex
			sessionSeq  int
			deletedIDs  []string
			seenSessIDs []string
		)
		setup(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/sessions":
				mu.Lock()
				sessionSeq++
				id := fmt.Sprintf("sess-rot-%d", sessionSeq)
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{"id": id})
			case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/proxy/api/harnest/sessions/"):
				mu.Lock()
				deletedIDs = append(deletedIDs, strings.TrimPrefix(r.URL.Path, "/proxy/api/harnest/sessions/"))
				mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
			case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/responses":
				var body struct {
					SessionID string `json:"sessionId"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				mu.Lock()
				seenSessIDs = append(seenSessIDs, body.SessionID)
				isFirst := len(seenSessIDs) == 1
				mu.Unlock()

				w.Header().Set("Content-Type", "text/event-stream")
				if isFirst {
					ev := map[string]any{
						"type":   "response.completed",
						"status": "requires_action",
						"requiredAction": map[string]any{
							"type":      "client_tool",
							"id":        "ct-parked-int",
							"name":      "propose_code_change",
							"arguments": payStepArgs("Wrap charge"),
						},
					}
					b, _ := json.Marshal(ev)
					fmt.Fprintf(w, "data: %s\n\n", b)
					return
				}
				fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"status\":\"completed\",\"outputText\":\"Fresh turn ok!\"}\n\n")
			default:
				http.NotFound(w, r)
			}
		})

		pr, pw := io.Pipe()
		defer pw.Close()
		defer pr.Close()

		out := newNotifyBuffer("Apply patch to src/pay.ts? [y/N/o/s]:")
		errOut := newNotifyBuffer("started a fresh session")
		done := make(chan error, 1)
		go func() {
			done <- Run(context.Background(), []string{"agent", "--dir", repo}, pr, out, errOut)
		}()

		_, _ = io.WriteString(pw, "wrap charge\n")
		select {
		case <-out.matched:
		case <-time.After(2 * time.Second):
			t.Fatalf("did not reach apply prompt, out=%q", out.String())
		}

		require.True(t, HandleInterrupt())
		select {
		case <-errOut.matched:
		case <-time.After(2 * time.Second):
			t.Fatalf("expected session rotation note, stderr=%q", errOut.String())
		}

		_, _ = io.WriteString(pw, "never mind, explain only\n/exit\n")
		select {
		case err := <-done:
			require.NoError(t, err)
		case <-time.After(2 * time.Second):
			t.Fatal("REPL did not finish cleanly")
		}
		require.Contains(t, out.String(), "Fresh turn ok!")
		mu.Lock()
		defer mu.Unlock()
		require.Equal(t, []string{"sess-rot-1", "sess-rot-2"}, seenSessIDs)
		require.Equal(t, []string{"sess-rot-1", "sess-rot-2"}, deletedIDs)
	})
}
