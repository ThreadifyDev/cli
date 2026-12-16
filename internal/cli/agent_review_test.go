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
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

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
		name    string
		args    map[string]any
		wantErr string
	}{
		{
			name:    "empty path",
			args:    map[string]any{"summary": "x"},
			wantErr: "path is required",
		},
		{
			name:    "parent traversal",
			args:    map[string]any{"path": "../outside.txt", "summary": "x", "new_content": "hack"},
			wantErr: "must stay inside",
		},
		{
			name:    "rulebook redirects to propose_rulebook",
			args:    map[string]any{"path": "threadify/rulebooks/orders.rulebook.ts", "summary": "x", "new_content": "export default 1;"},
			wantErr: "propose_rulebook",
		},
		{
			name:    "mounted skills read-only",
			args:    map[string]any{"path": "@skills/harnest/SKILL.md", "summary": "x", "new_content": "hack"},
			wantErr: "read-only",
		},
		{
			name:    "mounted docs read-only",
			args:    map[string]any{"path": "@docs/spec/flow.md", "summary": "x", "new_content": "hack"},
			wantErr: "read-only",
		},
		{
			name:    "secret .env blocked",
			args:    map[string]any{"path": ".env", "summary": "x", "edits": []any{map[string]any{"old_text": "API_KEY=secret", "new_text": "API_KEY=x"}}},
			wantErr: "secret file policy",
		},
		{
			name:    "secret .key blocked",
			args:    map[string]any{"path": "certs/server.key", "summary": "x", "edits": []any{map[string]any{"old_text": "PRIVATE", "new_text": "X"}}},
			wantErr: "secret file policy",
		},
		{
			name:    ".git blocked",
			args:    map[string]any{"path": ".git/config", "summary": "x", "new_content": "[core]"},
			wantErr: "restricted directory",
		},
		{
			name:    "node_modules blocked",
			args:    map[string]any{"path": "node_modules/pkg/index.js", "summary": "x", "new_content": "x"},
			wantErr: "restricted directory",
		},
		{
			name:    "symlink escape blocked",
			args:    map[string]any{"path": "link.ts", "summary": "x", "edits": []any{map[string]any{"old_text": "secret", "new_text": "x"}}},
			wantErr: "escapes allowed root",
		},
		{
			name:    "binary file blocked",
			args:    map[string]any{"path": "bin/blob.dat", "summary": "x", "edits": []any{map[string]any{"old_text": "abc", "new_text": "xyz"}}},
			wantErr: "binary",
		},
		{
			name:    "existing file rejects whole-file new_content without edits",
			args:    map[string]any{"path": "src/app.ts", "summary": "x", "new_content": "replaced"},
			wantErr: "supply surgical edits hunks",
		},
		{
			name:    "non-existent file requires new_content",
			args:    map[string]any{"path": "src/new.ts", "summary": "x", "edits": []any{map[string]any{"old_text": "a", "new_text": "b"}}},
			wantErr: "does not exist",
		},
		{
			name:    "old_text not found",
			args:    map[string]any{"path": "src/app.ts", "summary": "x", "edits": []any{map[string]any{"old_text": "missing()", "new_text": "x()"}}},
			wantErr: "old_text not found",
		},
		{
			name:    "ambiguous multiple matches",
			args:    map[string]any{"path": "src/app.ts", "summary": "x", "edits": []any{map[string]any{"old_text": "return 1;", "new_text": "return 2;"}}},
			wantErr: "matches multiple locations",
		},
		{
			name: "overlapping hunks rejected",
			args: map[string]any{
				"path":    "src/app.ts",
				"summary": "x",
				"edits": []any{
					map[string]any{"old_text": "export function a() { return 1;", "new_text": "export function a() { return 2;"},
					map[string]any{"old_text": "return 1; }\nexport function b()", "new_text": "return 3; }\nexport function b()"},
				},
			},
			wantErr: "overlap",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := sb.execute(context.Background(), "propose_code_change", tc.args)
			require.Equal(t, false, res["ok"])
			require.Equal(t, false, res["written"])
			require.Contains(t, fmt.Sprint(res["error"]), tc.wantErr)
		})
	}

	// Ensure outside file was never touched.
	gotOutside, err := os.ReadFile(filepath.Join(outside, "outside.txt"))
	require.NoError(t, err)
	require.Equal(t, "secret\n", string(gotOutside))
}

func TestProposeCodeChangeAutoYesCRLFAndNewFile(t *testing.T) {
	repo := t.TempDir()
	crlfPath := filepath.Join(repo, "src", "orders.ts")
	require.NoError(t, os.MkdirAll(filepath.Dir(crlfPath), 0755))
	require.NoError(t, os.WriteFile(crlfPath, []byte("import { db } from './db';\r\n\r\nexport async function createOrder() {\r\n  return db.insert();\r\n}\r\n"), 0755))

	var out, errOut bytes.Buffer
	sb, err := newRepoSandbox(repo, defaultRulebooksDir, nil, bufio.NewReader(strings.NewReader("")), &out, &errOut, true, false)
	require.NoError(t, err)
	defer sb.close()

	// 1. Apply 2 surgical hunks preserving CRLF and executable mode.
	res := sb.execute(context.Background(), "propose_code_change", map[string]any{
		"path":    "src/orders.ts",
		"summary": "Wrap createOrder with Threadify step",
		"edits": []any{
			map[string]any{
				"description": "Import Threadify helper",
				"old_text":    "import { db } from './db';",
				"new_text":    "import { db } from './db';\nimport { threadify } from './threadify';",
			},
			map[string]any{
				"description": "Wrap insert in thread.step",
				"old_text":    "  return db.insert();",
				"new_text":    "  return threadify.step('Create order', () => db.insert());",
			},
		},
	})
	require.Equal(t, true, res["ok"], res)
	require.Equal(t, true, res["written"])
	require.Equal(t, 2, res["applied_hunks"])

	gotBytes, err := os.ReadFile(crlfPath)
	require.NoError(t, err)
	require.Equal(t,
		"import { db } from './db';\r\nimport { threadify } from './threadify';\r\n\r\nexport async function createOrder() {\r\n  return threadify.step('Create order', () => db.insert());\r\n}\r\n",
		string(gotBytes),
	)
	st, err := os.Stat(crlfPath)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0755), st.Mode().Perm())

	// 2. Create a brand-new Threadify helper file.
	newRes := sb.execute(context.Background(), "propose_code_change", map[string]any{
		"path":        "src/threadify.ts",
		"summary":     "Add shared Threadify SDK client",
		"new_content": "export const threadify = {};",
	})
	require.Equal(t, true, newRes["ok"], newRes)
	require.Equal(t, true, newRes["written"])
	gotHelper, err := os.ReadFile(filepath.Join(repo, "src", "threadify.ts"))
	require.NoError(t, err)
	require.Equal(t, "export const threadify = {};\n", string(gotHelper))
}

func extractReviewData(t *testing.T, htmlBody string) map[string]any {
	t.Helper()
	re := regexp.MustCompile(`<script id="review-data" type="application/json">(.*?)</script>`)
	m := re.FindStringSubmatch(htmlBody)
	require.Len(t, m, 2, "expected embedded review-data JSON")
	var data map[string]any
	require.NoError(t, json.Unmarshal([]byte(m[1]), &data))
	return data
}

func TestLocalReviewUISelectiveHunkApprovalSecurityAndConflict(t *testing.T) {
	repo := t.TempDir()
	// Include XSS-sensitive sequence in source code to verify safe JSON embedding.
	orig := "const tag = '</script><img src=x onerror=alert(1)>';\nfunction stepA() { return 1; }\nfunction stepB() { return 2; }\n"
	writeTestFile(t, repo, "src/checkout.ts", orig)

	// Block stdin on an unclosed pipe so the browser decision must unblock waitForDecision!
	pr, pw := io.Pipe()
	defer pw.Close()
	defer pr.Close()

	var out, errOut bytes.Buffer
	sb, err := newRepoSandbox(repo, defaultRulebooksDir, nil, bufio.NewReader(pr), &out, &errOut, false, false)
	require.NoError(t, err)
	defer sb.close()

	doneCh := make(chan map[string]any, 1)
	go func() {
		doneCh <- sb.execute(context.Background(), "propose_code_change", map[string]any{
			"path":    "src/checkout.ts",
			"summary": "Instrument stepA and stepB with Threadify",
			"edits": []any{
				map[string]any{
					"description": "Wrap stepA",
					"old_text":    "function stepA() { return 1; }",
					"new_text":    "function stepA() { return thread.step('A', () => 1); }",
				},
				map[string]any{
					"description": "Wrap stepB",
					"old_text":    "function stepB() { return 2; }",
					"new_text":    "function stepB() { return thread.step('B', () => 2); }",
				},
			},
		})
	}()

	// Wait until the review server has registered item 1.
	var (
		srv       *agentReviewServer
		reviewURL string
	)
	require.Eventually(t, func() bool {
		srv = sb.currentReviewServer()
		if srv == nil {
			return false
		}
		if srv.getItem("1") != nil {
			reviewURL = srv.BaseURL() + "1"
			return true
		}
		return false
	}, 3*time.Second, 15*time.Millisecond)

	// 1. Wrong URL token -> 404.
	badResp, err := http.Get("http://" + srv.hostAddr + "/review/wrong-token/1")
	require.NoError(t, err)
	require.Equal(t, http.StatusNotFound, badResp.StatusCode)
	_ = badResp.Body.Close()

	// 2. Host header DNS-rebinding attack -> 403.
	rebindReq, _ := http.NewRequest(http.MethodGet, reviewURL, nil)
	rebindReq.Host = "evil.example.com"
	rebindResp, err := http.DefaultClient.Do(rebindReq)
	require.NoError(t, err)
	require.Equal(t, http.StatusForbidden, rebindResp.StatusCode)
	_ = rebindResp.Body.Close()

	// 3. Valid GET -> 200 with security headers and safely escaped JSON payload.
	pageResp, err := http.Get(reviewURL)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, pageResp.StatusCode)
	require.Equal(t, "DENY", pageResp.Header.Get("X-Frame-Options"))
	require.Equal(t, "nosniff", pageResp.Header.Get("X-Content-Type-Options"))
	require.Equal(t, "no-store", pageResp.Header.Get("Cache-Control"))
	require.Contains(t, pageResp.Header.Get("Content-Security-Policy"), "default-src 'none'")
	htmlBytes, err := io.ReadAll(pageResp.Body)
	_ = pageResp.Body.Close()
	require.NoError(t, err)
	htmlStr := string(htmlBytes)
	require.NotContains(t, htmlStr, "</script><img") // must be escaped as \u003c/script\u003e

	data := extractReviewData(t, htmlStr)
	require.Equal(t, "src/checkout.ts", data["relPath"])
	require.Contains(t, fmt.Sprint(data["vscodeUrl"]), "vscode://file/")
	require.Contains(t, fmt.Sprint(data["cursorUrl"]), "cursor://file/")
	decideURL := "http://" + srv.hostAddr + fmt.Sprint(data["decideUrl"])
	csrf := fmt.Sprint(data["csrf"])

	// 4. POST with bad CSRF -> 403.
	badCSRF, err := http.Post(decideURL, "application/json", strings.NewReader(`{"action":"apply","hunkIds":["h2"],"csrf":"bad"}`))
	require.NoError(t, err)
	require.Equal(t, http.StatusForbidden, badCSRF.StatusCode)
	_ = badCSRF.Body.Close()

	// 5. POST with bad Origin -> 403.
	badOriginReq, _ := http.NewRequest(http.MethodPost, decideURL, strings.NewReader(fmt.Sprintf(`{"action":"apply","hunkIds":["h2"],"csrf":%q}`, csrf)))
	badOriginReq.Header.Set("Content-Type", "application/json")
	badOriginReq.Header.Set("Origin", "http://evil.example.com")
	badOriginResp, err := http.DefaultClient.Do(badOriginReq)
	require.NoError(t, err)
	require.Equal(t, http.StatusForbidden, badOriginResp.StatusCode)
	_ = badOriginResp.Body.Close()

	// 6. Selective per-hunk approval: approve ONLY h2 (skip h1)!
	applyBody := fmt.Sprintf(`{"action":"apply","hunkIds":["h2"],"csrf":%q}`, csrf)
	applyResp, err := http.Post(decideURL, "application/json", strings.NewReader(applyBody))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, applyResp.StatusCode)
	_ = applyResp.Body.Close()

	toolRes := <-doneCh
	require.Equal(t, true, toolRes["ok"], toolRes)
	require.Equal(t, true, toolRes["written"])
	require.Equal(t, 1, toolRes["applied_hunks"])
	require.Equal(t, 2, toolRes["total_hunks"])
	require.Equal(t, "review_ui", toolRes["via"])

	updated, err := os.ReadFile(filepath.Join(repo, "src", "checkout.ts"))
	require.NoError(t, err)
	require.Contains(t, string(updated), "function stepA() { return 1; }")                      // h1 skipped!
	require.Contains(t, string(updated), "function stepB() { return thread.step('B', () => 2); }") // h2 applied!

	// 7. Concurrent disk modification conflict -> HTTP 409 and file NOT overwritten.
	conflictDone := make(chan map[string]any, 1)
	go func() {
		conflictDone <- sb.execute(context.Background(), "propose_code_change", map[string]any{
			"path":    "src/checkout.ts",
			"summary": "Instrument stepA",
			"edits": []any{
				map[string]any{
					"old_text": "function stepA() { return 1; }",
					"new_text": "function stepA() { return thread.step('A', () => 1); }",
				},
			},
		})
	}()
	require.Eventually(t, func() bool { return srv.getItem("2") != nil }, 3*time.Second, 15*time.Millisecond)
	// Simulate concurrent manual edit in user's IDE while review page is open.
	writeTestFile(t, repo, "src/checkout.ts", string(updated)+"// user edited concurrently\n")

	decide2URL := "http://" + srv.hostAddr + "/api/review/" + srv.token + "/2/decide"
	conflictResp, err := http.Post(decide2URL, "application/json", strings.NewReader(fmt.Sprintf(`{"action":"apply","hunkIds":["h1"],"csrf":%q}`, csrf)))
	require.NoError(t, err)
	require.Equal(t, http.StatusConflict, conflictResp.StatusCode)
	_ = conflictResp.Body.Close()

	conflictRes := <-conflictDone
	require.Equal(t, false, conflictRes["ok"])
	require.Equal(t, false, conflictRes["written"])
	require.Contains(t, fmt.Sprint(conflictRes["error"]), "changed on disk")
	afterConflict, err := os.ReadFile(filepath.Join(repo, "src", "checkout.ts"))
	require.NoError(t, err)
	require.Contains(t, string(afterConflict), "// user edited concurrently")

	// 8. Dashboard endpoint lists both items with their final statuses.
	dashResp, err := http.Get(srv.BaseURL())
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, dashResp.StatusCode)
	dashBytes, err := io.ReadAll(dashResp.Body)
	_ = dashResp.Body.Close()
	require.NoError(t, err)
	dashData := extractReviewData(t, string(dashBytes))
	require.Equal(t, "dashboard", dashData["mode"])
	items, ok := dashData["items"].([]any)
	require.True(t, ok)
	require.Len(t, items, 2)
}

func TestProposeCodeChangeTerminalConfirmDeclineJSONAndChangesCommand(t *testing.T) {
	repo := t.TempDir()
	writeTestFile(t, repo, "src/pay.ts", "export function charge() { return true; }\n")

	// 1. --once --json without --yes never writes and records confirmation_required.
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/sessions":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "sess-code"})
		case r.Method == http.MethodDelete && r.URL.Path == "/proxy/api/harnest/sessions/sess-code":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/responses":
			w.Header().Set("Content-Type", "text/event-stream")
			ev := map[string]any{
				"type":   "response.completed",
				"status": "requires_action",
				"requiredAction": map[string]any{
					"type": "client_tool",
					"id":   "ct-code-1",
					"name": "propose_code_change",
					"arguments": map[string]any{
						"path":    "src/pay.ts",
						"summary": "Wrap charge in thread.step",
						"edits": []any{
							map[string]any{
								"old_text": "export function charge() { return true; }",
								"new_text": "export function charge() { return thread.step('charge', () => true); }",
							},
						},
					},
				},
			}
			b, _ := json.Marshal(ev)
			fmt.Fprintf(w, "data: %s\n\n", b)
		case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/client-tools/ct-code-1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":     "completed",
				"outputText": "Done.",
			})
		default:
			http.NotFound(w, r)
		}
	})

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

	// 2. Interactive REPL: apply with "y", then inspect with "/changes", then "/exit".
	out.Reset()
	errOut.Reset()
	replIn := "instrument pay\ny\n/changes\n/exit\n"
	err = Run(context.Background(), []string{"agent", "--dir", repo}, strings.NewReader(replIn), &out, &errOut)
	require.NoError(t, err)
	require.Contains(t, out.String(), "Proposed change: src/pay.ts:1")
	require.Contains(t, out.String(), "Review & approve in browser: http://127.0.0.1:")
	require.Contains(t, out.String(), "Apply changes to src/pay.ts? [y/N/o]:")
	require.Contains(t, errOut.String(), "Session changes:")
	require.Contains(t, errOut.String(), "src/pay.ts — applied (1 hunk)")
	got, err := os.ReadFile(filepath.Join(repo, "src", "pay.ts"))
	require.NoError(t, err)
	require.Contains(t, string(got), "thread.step('charge'")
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
				_ = json.NewEncoder(w).Encode(map[string]any{"id": "sess-review-sigint"})
			case r.Method == http.MethodDelete && r.URL.Path == "/proxy/api/harnest/sessions/sess-review-sigint":
				deleteCalled <- "sess-review-sigint"
				w.WriteHeader(http.StatusNoContent)
			case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/responses":
				w.Header().Set("Content-Type", "text/event-stream")
				ev := map[string]any{
					"type":   "response.completed",
					"status": "requires_action",
					"requiredAction": map[string]any{
						"type": "client_tool",
						"id":   "ct-cancel-1",
						"name": "propose_code_change",
						"arguments": map[string]any{
							"path":    "src/pay.ts",
							"summary": "Wrap charge",
							"edits": []any{
								map[string]any{
									"old_text": "export function charge() { return true; }",
									"new_text": "export function charge() { return thread.step('charge', () => true); }",
								},
							},
						},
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

		out := newNotifyBuffer("Apply changes to src/pay.ts? [y/N/o]:")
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
			require.Equal(t, "sess-review-sigint", id)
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
