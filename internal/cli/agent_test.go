package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func writeTestFile(t *testing.T, root, rel, content string) string {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(full), 0755))
	require.NoError(t, os.WriteFile(full, []byte(content), 0644))
	return full
}

func TestAgentHelpAndFlagValidation(t *testing.T) {
	var out, errOut bytes.Buffer

	require.NoError(t, Run(context.Background(), []string{"help", "agent"}, strings.NewReader(""), &out, &errOut))
	require.Contains(t, out.String(), "threadify agent")
	require.Contains(t, out.String(), "--rulebooks-dir")
	require.Contains(t, out.String(), "--skill")
	require.Contains(t, out.String(), "--model")
	require.Contains(t, out.String(), "--thinking")
	require.Contains(t, out.String(), "/thinking")
	require.Contains(t, out.String(), "/help")
	require.Contains(t, out.String(), "/exit")

	out.Reset()
	errOut.Reset()
	require.NoError(t, Run(context.Background(), []string{"help", "all"}, strings.NewReader(""), &out, &errOut))
	require.Contains(t, out.String(), "[--skill PATH]")

	out.Reset()
	errOut.Reset()
	require.NoError(t, Run(context.Background(), []string{"agent", "--help"}, strings.NewReader(""), &out, &errOut))
	require.Contains(t, out.String(), "threadify agent")

	out.Reset()
	errOut.Reset()
	require.NoError(t, Run(context.Background(), []string{"help"}, strings.NewReader(""), &out, &errOut))
	require.Contains(t, out.String(), "agent ")
	for _, line := range strings.Split(out.String(), "\n") {
		require.LessOrEqual(t, len(line), 80, "overview line too wide: %q", line)
	}

	out.Reset()
	errOut.Reset()
	err := Run(context.Background(), []string{"agent", "--json"}, strings.NewReader(""), &out, &errOut)
	require.ErrorContains(t, err, "--json is only supported with --once")

	out.Reset()
	errOut.Reset()
	err = Run(context.Background(), []string{"agent", "--once"}, strings.NewReader("   \n"), &out, &errOut)
	require.ErrorContains(t, err, "--once requires a prompt")
}

func TestAgentModelHeaderPrecedenceAndFlagsOrder(t *testing.T) {
	repo := t.TempDir()
	writeTestFile(t, repo, "src/app.ts", "export const ok = true;\n")

	var mu sync.Mutex
	var seenModels []string
	var deletedIDs []string

	setup(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "test-private-key", r.Header.Get("X-API-Key"))
		require.Equal(t, "threadify", r.Header.Get("User-Agent"))
		mu.Lock()
		seenModels = append(seenModels, r.Header.Get("X-Threadify-Agent-Model"))
		mu.Unlock()

		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/sessions":
			var body map[string]any
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			state, _ := body["state"].(map[string]any)
			require.Equal(t, true, state["ephemeral"])
			require.Equal(t, "threadify-cli", state["source"])
			require.Equal(t, "CLI session", state["title"])
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "sess-model"})
		case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/responses":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"type\":\"response.text.delta\",\"delta\":\"ok\"}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"status\":\"completed\",\"outputText\":\"ok\"}\n\n")
		case r.Method == http.MethodDelete && r.URL.Path == "/proxy/api/harnest/sessions/sess-model":
			mu.Lock()
			deletedIDs = append(deletedIDs, "sess-model")
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})

	cases := []struct {
		name     string
		envAgent string
		envCLI   string
		args     []string
		want     string
	}{
		{
			name: "no override sends empty header",
			args: []string{"agent", "check repo", "--once", "--dir", repo},
			want: "",
		},
		{
			name:     "fallback to THREADIFY_AGENT_MODEL",
			envAgent: "base-model",
			args:     []string{"agent", "check repo", "--once", "--dir", repo},
			want:     "base-model",
		},
		{
			name:     "THREADIFY_CLI_AGENT_MODEL overrides THREADIFY_AGENT_MODEL",
			envAgent: "base-model",
			envCLI:   "cli-model",
			args:     []string{"agent", "--once", "--dir", repo, "check repo"},
			want:     "cli-model",
		},
		{
			name:     "--model flag after prompt overrides both env vars",
			envAgent: "base-model",
			envCLI:   "cli-model",
			args:     []string{"agent", "check repo", "--model", "flag-model", "--once", "--dir", repo},
			want:     "flag-model",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("THREADIFY_AGENT_MODEL", tc.envAgent)
			t.Setenv("THREADIFY_CLI_AGENT_MODEL", tc.envCLI)
			mu.Lock()
			seenModels = nil
			deletedIDs = nil
			mu.Unlock()

			var out, errOut bytes.Buffer
			err := Run(context.Background(), tc.args, strings.NewReader(""), &out, &errOut)
			require.NoError(t, err)
			require.Equal(t, "ok\n", out.String())

			mu.Lock()
			defer mu.Unlock()
			require.GreaterOrEqual(t, len(seenModels), 3)
			for _, m := range seenModels {
				require.Equal(t, tc.want, m)
			}
			require.Equal(t, []string{"sess-model"}, deletedIDs)
		})
	}
}

func TestAgentRedirectRejectionAndHTTPErrors(t *testing.T) {
	repo := t.TempDir()
	redirectHits := 0
	dest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectHits++
	}))
	defer dest.Close()

	mode := "redirect"
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		switch mode {
		case "redirect":
			http.Redirect(w, r, dest.URL, http.StatusTemporaryRedirect)
		case "401":
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":"invalid key test-private-key"}`)
		case "403":
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"error":"forbidden for test-private-key"}`)
		case "503":
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"error":"Threadify AI is disabled"}`)
		}
	})

	for _, tc := range []struct {
		mode     string
		contains string
	}{
		{"redirect", "redirect"},
		{"401", "threadify login"},
		{"403", "permission denied"},
		{"503", "--with-agent"},
	} {
		mode = tc.mode
		var out, errOut bytes.Buffer
		err := Run(context.Background(), []string{"agent", "hi", "--once", "--dir", repo}, strings.NewReader(""), &out, &errOut)
		require.Error(t, err)
		require.Contains(t, err.Error(), tc.contains)
		require.NotContains(t, err.Error(), "test-private-key")
	}
	require.Zero(t, redirectHits)
}

func TestAgentEndToEndMultiStepToolsCompileRetryAndConfirm(t *testing.T) {
	repo := t.TempDir()
	writeTestFile(t, repo, ".gitignore", "*.log\n!keep.log\nignored_dir/\n")
	writeTestFile(t, repo, "src/refunds.ts", strings.Join([]string{
		"export function issueRefund(amount: number, paid: number, reason: string) {",
		"  if (amount > paid) {",
		"    throw new Error('refund exceeds payment');",
		"  }",
		"  return { amount, reason };",
		"}",
	}, "\n")+"\n")
	writeTestFile(t, repo, "src/keep.log", "kept log line\n")
	writeTestFile(t, repo, "src/debug.log", "ignored log line\n")
	writeTestFile(t, repo, "ignored_dir/skip.ts", "export const x = 1;\n")
	writeTestFile(t, repo, ".env", "API_SECRET=supersecret\n")
	writeTestFile(t, repo, ".env.example", "API_SECRET=changeme\n")
	writeTestFile(t, repo, "secrets.json", `{"token":"nope"}`)
	writeTestFile(t, repo, "private.key", "PRIVATE KEY DATA")
	writeTestFile(t, repo, ".git/config", "[core]\n")
	writeTestFile(t, repo, "bin/data.bin", "abc\x00def")

	var mu sync.Mutex
	var toolOutputs = map[string]map[string]any{}
	var deletedSession string
	var graphqlTestCalled bool

	setup(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "test-private-key", r.Header.Get("X-API-Key"))

		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/sessions":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "sess-e2e"})

		case r.Method == http.MethodDelete && r.URL.Path == "/proxy/api/harnest/sessions/sess-e2e":
			mu.Lock()
			deletedSession = "sess-e2e"
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)

		case r.Method == http.MethodPost && r.URL.Path == "/proxy/graphql":
			var gql struct {
				Query     string         `json:"query"`
				Variables map[string]any `json:"variables"`
			}
			require.NoError(t, json.NewDecoder(r.Body).Decode(&gql))
			if strings.Contains(gql.Query, "rulebookTest") {
				mu.Lock()
				graphqlTestCalled = true
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"rulebookTest": map[string]any{
							"rulebook":            "refunds",
							"threadsEvaluated":    12,
							"wouldPass":           10,
							"wouldFail":           2,
							"baselineViolations":  0,
							"candidateViolations": 2,
							"newViolations":       2,
							"resolvedViolations":  0,
							"unchangedViolations": 0,
							"examples":            []any{},
						},
					},
				})
				return
			}
			// rulesSdk / other optional setup queries fail softly.
			w.WriteHeader(http.StatusNotFound)

		case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/responses":
			require.Equal(t, "text/event-stream", r.Header.Get("Accept"))
			var reqBody map[string]any
			require.NoError(t, json.NewDecoder(r.Body).Decode(&reqBody))
			require.Equal(t, "sess-e2e", reqBody["sessionId"])
			require.Equal(t, true, reqBody["stream"])
			meta, _ := reqBody["metadata"].(map[string]any)
			require.Equal(t, "threadify-cli", meta["source"])

			w.Header().Set("Content-Type", "text/event-stream")
			// Exercise CRLF, LF, comments, event lines, multi-line data:, deltas, server tool_call, and client_tool.
			fmt.Fprint(w, ": heartbeat\r\n\r\n")
			fmt.Fprint(w, "event: message\r\ndata: {\"type\":\"response.text.delta\",\r\ndata: \"delta\":\"Inspecting \"}\r\n\r\n")
			fmt.Fprint(w, "data: {\"type\":\"response.text.delta\",\"delta\":\"repository...\"}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"response.tool_call\",\"name\":\"rulebooks\"}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"client_tool.requested\",\"clientTool\":{\"id\":\"ct-1\",\"name\":\"repo_list_files\",\"arguments\":{\"limit\":50}}}\n\n")
			// Trailing EOF frame without trailing blank line!
			fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"status\":\"requires_action\",\"requiredAction\":{\"type\":\"client_tool\",\"id\":\"ct-1\",\"name\":\"repo_list_files\",\"arguments\":{\"limit\":50}}}")

		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/proxy/api/harnest/client-tools/"):
			id := strings.TrimPrefix(r.URL.Path, "/proxy/api/harnest/client-tools/")
			var payload struct {
				Output map[string]any `json:"output"`
			}
			require.NoError(t, json.NewDecoder(r.Body).Decode(&payload))
			mu.Lock()
			toolOutputs[id] = payload.Output
			mu.Unlock()

			nextAction := func(nextID, name string, args map[string]any) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"status": "requires_action",
					"requiredAction": map[string]any{
						"type":      "client_tool",
						"id":        nextID,
						"name":      name,
						"arguments": args,
					},
				})
			}

			switch id {
			case "ct-1": // after repo_list_files -> repo_search
				nextAction("ct-2", "repo_search", map[string]any{"query": "issueRefund"})
			case "ct-2": // after repo_search -> repo_read_file
				nextAction("ct-3", "repo_read_file", map[string]any{"path": "src/refunds.ts", "start_line": 1, "end_line": 10})
			case "ct-3": // after repo_read_file -> ask_question (single-choice)
				nextAction("ct-4", "ask_question", map[string]any{
					"question": "How should refunds exceeding payment be handled?",
					"options":  []string{"Block with critical violation", "Warn only"},
					"multiple": false,
				})
			case "ct-4": // after ask_question -> test_rulebook_draft
				nextAction("ct-5", "test_rulebook_draft", map[string]any{
					"name":   "refunds",
					"source": sampleRefundsTS,
					"since":  "7d",
					"limit":  50,
				})
			case "ct-5": // after test_rulebook_draft -> propose_rulebook with INVALID TypeScript
				nextAction("ct-6", "propose_rulebook", map[string]any{
					"name":    "refunds",
					"summary": "Broken draft",
					"source":  `import { rulebook } from "@threadify/rules"; export default rulebook("refunds", [`,
				})
			case "ct-6": // after compile error -> retry propose_rulebook with VALID TypeScript
				nextAction("ct-7", "propose_rulebook", map[string]any{
					"name":    "refunds",
					"summary": "Enforce refund amount <= paid amount",
					"source":  sampleRefundsTS,
				})
			case "ct-7": // after confirmed write -> complete turn
				_ = json.NewEncoder(w).Encode(map[string]any{
					"status":     "completed",
					"outputText": "Drafted and saved threadify/rulebooks/refunds.rulebook.ts.",
				})
			default:
				t.Errorf("unexpected client tool ID %q", id)
				http.NotFound(w, r)
			}

		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})

	// Shared stdin supplies answer "1" for ask_question and "y" for the valid propose_rulebook.
	// Note that the invalid propose_rulebook (ct-6) must NOT consume stdin!
	var out, errOut bytes.Buffer
	err := Run(
		context.Background(),
		[]string{"agent", "Draft a refunds rulebook", "--once", "--dir", repo},
		strings.NewReader("1\ny\n"),
		&out,
		&errOut,
	)
	require.NoError(t, err)

	// Verify pre-tool planning narration went to stderr (not stdout), final reply went to stdout,
	// and stderr captured structured tool activity without ANSI codes.
	require.NotContains(t, out.String(), "Inspecting repository...")
	require.Contains(t, out.String(), "Drafted and saved threadify/rulebooks/refunds.rulebook.ts.")
	require.Contains(t, errOut.String(), "◦ Inspecting repository...")
	require.Contains(t, errOut.String(), "▸ rulebooks")
	require.Contains(t, errOut.String(), "src/refunds.ts:1-6")
	require.Contains(t, errOut.String(), "◆ Threadify")
	require.Contains(t, errOut.String(), "Session cleared.")
	require.NotContains(t, out.String(), "\x1b[")
	require.NotContains(t, errOut.String(), "\x1b[")

	// Verify repo_list_files filtered secrets, gitignore, .git, and binary files.
	listOut := toolOutputs["ct-1"]
	require.Equal(t, true, listOut["ok"])
	rawFiles, _ := listOut["files"].([]any)
	var files []string
	for _, f := range rawFiles {
		files = append(files, f.(string))
	}
	require.Contains(t, files, "src/refunds.ts")
	require.Contains(t, files, "src/keep.log")
	require.Contains(t, files, ".env.example")
	require.NotContains(t, files, ".env")
	require.NotContains(t, files, "secrets.json")
	require.NotContains(t, files, "private.key")
	require.NotContains(t, files, ".git/config")
	require.NotContains(t, files, "src/debug.log")
	require.NotContains(t, files, "ignored_dir/skip.ts")
	require.NotContains(t, files, "bin/data.bin")

	// Verify repo_search found issueRefund.
	searchOut := toolOutputs["ct-2"]
	require.Equal(t, true, searchOut["ok"])
	matches, _ := searchOut["matches"].([]any)
	require.Len(t, matches, 1)
	firstMatch := matches[0].(map[string]any)
	require.Equal(t, "src/refunds.ts", firstMatch["path"])
	require.Equal(t, float64(1), firstMatch["line"])

	// Verify repo_read_file returned lines.
	readOut := toolOutputs["ct-3"]
	require.Equal(t, true, readOut["ok"])
	require.Equal(t, float64(6), readOut["total_lines"])
	require.Contains(t, readOut["content"], "issueRefund")

	// Verify ask_question resolved numbered choice "1" -> option text.
	askOut := toolOutputs["ct-4"]
	require.Equal(t, true, askOut["ok"])
	require.Equal(t, "Block with critical violation", askOut["answer"])

	// Verify test_rulebook_draft compiled and backtested via GraphQL.
	require.True(t, graphqlTestCalled)
	testOut := toolOutputs["ct-5"]
	require.Equal(t, true, testOut["ok"])
	require.Equal(t, true, testOut["compiled"])
	require.Equal(t, "refunds", testOut["rulebook"])
	require.Equal(t, float64(12), testOut["threads_tested"])
	require.Equal(t, float64(2), testOut["new_violations"])
	require.Equal(t, float64(2), testOut["total_violations"])

	// Verify invalid propose_rulebook failed compile without writing or prompting.
	badPropose := toolOutputs["ct-6"]
	require.Equal(t, false, badPropose["ok"])
	require.Equal(t, false, badPropose["compiled"])
	require.Equal(t, false, badPropose["written"])
	require.NotEmpty(t, badPropose["error"])

	// Verify valid propose_rulebook compiled and wrote after confirmation.
	goodPropose := toolOutputs["ct-7"]
	require.Equal(t, true, goodPropose["ok"])
	require.Equal(t, true, goodPropose["compiled"])
	require.Equal(t, true, goodPropose["written"])
	require.Equal(t, "threadify/rulebooks/refunds.rulebook.ts", goodPropose["path"])
	require.Equal(t, "refunds", goodPropose["rulebook"])

	writtenBytes, err := os.ReadFile(filepath.Join(repo, "threadify/rulebooks/refunds.rulebook.ts"))
	require.NoError(t, err)
	require.Equal(t, sampleRefundsTS, string(writtenBytes))

	require.Equal(t, "sess-e2e", deletedSession)
}

func TestAgentProposeDeclineExistingDiffAndJSONMode(t *testing.T) {
	repo := t.TempDir()
	existingPath := writeTestFile(t, repo, "threadify/rulebooks/refunds.rulebook.ts", samplePaymentsTS)

	var lastPropose map[string]any
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/sessions":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "sess-decline"})
		case r.Method == http.MethodDelete && r.URL.Path == "/proxy/api/harnest/sessions/sess-decline":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/responses":
			w.Header().Set("Content-Type", "text/event-stream")
			ev := map[string]any{
				"type":   "response.completed",
				"status": "requires_action",
				"requiredAction": map[string]any{
					"type": "client_tool",
					"id":   "prop-1",
					"name": "propose_rulebook",
					"arguments": map[string]any{
						"name":    "refunds",
						"summary": "Update refunds rulebook",
						"source":  sampleRefundsTS,
					},
				},
			}
			b, _ := json.Marshal(ev)
			fmt.Fprintf(w, "data: %s\n\n", b)
		case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/client-tools/prop-1":
			var body struct {
				Output map[string]any `json:"output"`
			}
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			lastPropose = body.Output
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "completed", "outputText": "Okay, skipped."})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	// 1. User declines ("n"): diff is displayed, existing file remains untouched.
	var out, errOut bytes.Buffer
	err := Run(context.Background(), []string{"agent", "update refunds", "--once", "--dir", repo}, strings.NewReader("n\n"), &out, &errOut)
	require.NoError(t, err)
	require.Contains(t, out.String(), "--- a/threadify/rulebooks/refunds.rulebook.ts")
	require.Contains(t, out.String(), "+++ b/threadify/rulebooks/refunds.rulebook.ts")
	require.Contains(t, out.String(), "Write threadify/rulebooks/refunds.rulebook.ts? [y/N/o/s]:")
	require.Equal(t, false, lastPropose["written"])
	require.Equal(t, "user_declined", lastPropose["reason"])

	afterDecline, err := os.ReadFile(existingPath)
	require.NoError(t, err)
	require.Equal(t, samplePaymentsTS, string(afterDecline), "declined write must leave file untouched")

	// 2. --once --json without --yes declines cleanly with confirmation_required and valid JSON output.
	out.Reset()
	errOut.Reset()
	err = Run(context.Background(), []string{"agent", "--once", "--json", "--dir", repo}, strings.NewReader("update refunds via stdin\n"), &out, &errOut)
	require.NoError(t, err)
	require.Equal(t, "", errOut.String(), "--json mode must not emit chatter to stderr")
	require.Equal(t, false, lastPropose["written"])
	require.Equal(t, "confirmation_required", lastPropose["reason"])
	var jsonResp agentOnceJSON
	require.NoError(t, json.Unmarshal(out.Bytes(), &jsonResp))
	require.Equal(t, "sess-decline", jsonResp.SessionID)
	require.Equal(t, "Okay, skipped.", jsonResp.Output)
	require.Len(t, jsonResp.Proposed, 1)
	require.False(t, jsonResp.Proposed[0].Written)
	require.Equal(t, "confirmation_required", jsonResp.Proposed[0].Reason)

	// 3. --once --json --yes writes valid proposed rulebook without prompting.
	out.Reset()
	errOut.Reset()
	err = Run(context.Background(), []string{"agent", "update refunds", "--once", "--json", "-y", "--dir", repo}, strings.NewReader(""), &out, &errOut)
	require.NoError(t, err)
	require.Equal(t, true, lastPropose["written"])
	afterYes, err := os.ReadFile(existingPath)
	require.NoError(t, err)
	require.Equal(t, sampleRefundsTS, string(afterYes))
}

func TestAgentSandboxSecurityInvariants(t *testing.T) {
	parent := t.TempDir()
	outsideFile := writeTestFile(t, parent, "outside.txt", "top secret outside repo\n")
	repo := filepath.Join(parent, "repo")
	require.NoError(t, os.MkdirAll(repo, 0755))

	// Populate repo with allowed and disallowed files.
	writeTestFile(t, repo, "src/ok.ts", "export const hello = 'world';\n")
	writeTestFile(t, repo, ".gitignore", "!.env\n!secrets.json\n*.ignored\n")
	writeTestFile(t, repo, "a.ignored", "ignored content\n")
	writeTestFile(t, repo, "sub/.gitignore", "*.nested\n!keep.nested\n")
	writeTestFile(t, repo, "sub/drop.nested", "drop\n")
	writeTestFile(t, repo, "sub/keep.nested", "keep\n")
	writeTestFile(t, repo, ".env", "SECRET=1\n")
	writeTestFile(t, repo, ".env.local", "SECRET=2\n")
	writeTestFile(t, repo, ".env.example", "SECRET=example\n")
	writeTestFile(t, repo, ".env.sample", "SECRET=sample\n")
	writeTestFile(t, repo, ".env.template", "SECRET=template\n")
	writeTestFile(t, repo, "secrets.json", `{"k":"v"}`)
	writeTestFile(t, repo, "secrets.example.json", `{"k":"example"}`)
	writeTestFile(t, repo, "credentials.yaml", "pass: 123\n")
	writeTestFile(t, repo, "service-account-credentials.json", "{}\n")
	writeTestFile(t, repo, "private.key", "KEY\n")
	writeTestFile(t, repo, "cert.pem", "PEM\n")
	writeTestFile(t, repo, "id_rsa", "SSH\n")
	writeTestFile(t, repo, "id_ed25519", "SSH\n")
	writeTestFile(t, repo, ".npmrc", "//registry/:_authToken=x\n")
	writeTestFile(t, repo, "cli.yaml", "api_key: secret\n")
	writeTestFile(t, repo, ".git/config", "[core]\n")
	writeTestFile(t, repo, "node_modules/pkg/index.js", "module.exports = 1;\n")
	writeTestFile(t, repo, "bin/app.bin", "hello\x00world")
	// File > 1 MiB.
	writeTestFile(t, repo, "large.txt", strings.Repeat("a", maxRepoFileSize+10))

	// Symlinks: outside escape, secret alias, dangling symlink, rulebook dir escape.
	require.NoError(t, os.Symlink(outsideFile, filepath.Join(repo, "escape_link.txt")))
	require.NoError(t, os.Symlink(filepath.Join(repo, ".env"), filepath.Join(repo, "innocent_alias.txt")))
	require.NoError(t, os.Symlink(filepath.Join(parent, "does_not_exist.txt"), filepath.Join(repo, "dangling_link.txt")))
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "threadify", "rulebooks"), 0755))
	require.NoError(t, os.Symlink(parent, filepath.Join(repo, "threadify", "rulebooks", "escape_dir")))
	require.NoError(t, os.Symlink(filepath.Join(parent, "dangling_out.rulebook.ts"), filepath.Join(repo, "threadify", "rulebooks", "dangling_rb.rulebook.ts")))

	var out, errOut bytes.Buffer
	sb, err := newRepoSandbox(repo, defaultRulebooksDir, nil, nil, &out, &errOut, true, false)
	require.NoError(t, err)

	// --rulebooks-dir outside repo must fail on sandbox creation.
	_, err = newRepoSandbox(repo, "../outside", nil, nil, &out, &errOut, true, false)
	require.Error(t, err)

	// Blocked reads.
	blockedReads := []string{
		"../outside.txt",
		outsideFile,
		"escape_link.txt",
		"innocent_alias.txt",
		"dangling_link.txt",
		".env",
		".env.local",
		"secrets.json",
		"credentials.yaml",
		"service-account-credentials.json",
		"private.key",
		"cert.pem",
		"id_rsa",
		"id_ed25519",
		".npmrc",
		"cli.yaml",
		".git/config",
		"node_modules/pkg/index.js",
		"a.ignored",
		"sub/drop.nested",
		"bin/app.bin",
		"large.txt",
	}
	for _, p := range blockedReads {
		res := sb.execute(context.Background(), "repo_read_file", map[string]any{"path": p})
		require.Equal(t, false, res["ok"], "expected repo_read_file(%q) to be blocked, got %v", p, res)
	}

	// Allowed reads (including .env.example/.sample/.template, secrets.example.json, and negated nested gitignore).
	for _, p := range []string{"src/ok.ts", ".env.example", ".env.sample", ".env.template", "secrets.example.json", "sub/keep.nested"} {
		res := sb.execute(context.Background(), "repo_read_file", map[string]any{"path": p})
		require.Equal(t, true, res["ok"], "expected repo_read_file(%q) to succeed, got %v", p, res)
	}

	// repo_search must never return matches from blocked/secret/binary/outside files and must reject >500 char queries.
	res := sb.execute(context.Background(), "repo_search", map[string]any{"query": "SECRET"})
	require.Equal(t, true, res["ok"])
	rawJSON, _ := json.Marshal(res)
	require.NotContains(t, string(rawJSON), `".env"`)
	require.NotContains(t, string(rawJSON), "supersecret")
	require.NotContains(t, string(rawJSON), "outside.txt")
	require.Contains(t, string(rawJSON), ".env.example")

	tooLong := sb.execute(context.Background(), "repo_search", map[string]any{"query": strings.Repeat("a", 501)})
	require.Equal(t, false, tooLong["ok"])

	// Regex search works.
	reRes := sb.execute(context.Background(), "repo_search", map[string]any{"query": `hello\s*=\s*'world'`, "regex": true})
	require.Equal(t, true, reRes["ok"])
	reJSON, _ := json.Marshal(reRes)
	require.Contains(t, string(reJSON), "src/ok.ts")

	// repo_read_file enforces 250-line window cap.
	var manyLines strings.Builder
	for i := 1; i <= 300; i++ {
		fmt.Fprintf(&manyLines, "line %d\n", i)
	}
	writeTestFile(t, repo, "src/many.txt", manyLines.String())
	readCap := sb.execute(context.Background(), "repo_read_file", map[string]any{"path": "src/many.txt", "start_line": 1, "end_line": 300})
	require.Equal(t, true, readCap["ok"])
	require.Equal(t, 250, readCap["end_line"])
	require.Equal(t, 300, readCap["total_lines"])
	require.Equal(t, true, readCap["truncated"])

	// propose_rulebook rejects escaping rulebooksDir, invalid names, non-.rulebook.ts, and symlink escape!
	badProposals := []map[string]any{
		{"name": "../evil", "source": sampleRefundsTS},
		{"name": "bad name", "source": sampleRefundsTS},
		{"name": "refunds", "path": "../outside.rulebook.ts", "source": sampleRefundsTS},
		{"name": "refunds", "path": "src/refunds.rulebook.ts", "source": sampleRefundsTS},
		{"name": "refunds", "path": filepath.Join(parent, "evil.rulebook.ts"), "source": sampleRefundsTS},
		{"name": "refunds", "path": "threadify/rulebooks/app.ts", "source": sampleRefundsTS},
		{"name": "refunds", "path": "threadify/rulebooks/escape_dir/evil.rulebook.ts", "source": sampleRefundsTS},
		{"name": "dangling_rb", "source": sampleRefundsTS},
	}
	for i, args := range badProposals {
		propRes := sb.execute(context.Background(), "propose_rulebook", args)
		require.Equal(t, false, propRes["ok"], "proposal #%d should be rejected: %v", i, propRes)
		require.Equal(t, false, propRes["written"], "proposal #%d must not write", i)
	}

	// Unknown tool name returns exact error shape.
	unk := sb.execute(context.Background(), "delete_everything", map[string]any{})
	require.Equal(t, false, unk["ok"])
	require.Equal(t, "unknown CLI tool", unk["error"])
}

func TestAgentAskQuestionMultipleAndFreeText(t *testing.T) {
	repo := t.TempDir()
	var out, errOut bytes.Buffer
	sb, err := newRepoSandbox(repo, defaultRulebooksDir, nil, nil, &out, &errOut, false, false)
	require.NoError(t, err)

	// Multiple choice resolving numbers + free-text.
	sb.reader = bufio.NewReader(strings.NewReader("1, 3, Custom rule\n"))
	res := sb.execute(context.Background(), "ask_question", map[string]any{
		"question": "Which checks should we include?",
		"options":  []any{"Amount cap", "Approval required", "Reason present"},
		"multiple": true,
	})
	require.Equal(t, true, res["ok"])
	require.Equal(t, []string{"Amount cap", "Reason present", "Custom rule"}, res["answer"])

	// Free-text single answer.
	sb.reader = bufio.NewReader(strings.NewReader("Only flag amounts over $500\n"))
	res = sb.execute(context.Background(), "ask_question", map[string]any{
		"question": "Any threshold?",
	})
	require.Equal(t, true, res["ok"])
	require.Equal(t, "Only flag amounts over $500", res["answer"])
}

func TestAgentToolLimitsAndDraftBacktestFallback(t *testing.T) {
	repo := t.TempDir()
	for i := 1; i <= 5; i++ {
		writeTestFile(t, repo, fmt.Sprintf("src/f%d.ts", i), fmt.Sprintf("export const longLine = %q;\n", strings.Repeat("x", 400)))
	}
	writeTestFile(t, repo, "src/bigbytes.txt", strings.Repeat("abcdefghij", 4000)+"\n") // 40 KiB single line

	var out, errOut bytes.Buffer
	// Engine returns 500 on /graphql so test_rulebook_draft should fall back cleanly to backtest_skipped.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable test-private-key", http.StatusInternalServerError)
	}))
	defer srv.Close()
	c := client{base: srv.URL, key: "test-private-key", timeout: 5 * time.Second}

	sb, err := newRepoSandbox(repo, defaultRulebooksDir, &c, nil, &out, &errOut, false, false)
	require.NoError(t, err)

	// repo_list_files pattern + limit truncation.
	listRes := sb.execute(context.Background(), "repo_list_files", map[string]any{"pattern": "*.ts", "limit": 2})
	require.Equal(t, true, listRes["ok"])
	require.Equal(t, true, listRes["truncated"])
	require.Len(t, listRes["files"], 2)

	// repo_search line truncation to <= 300 chars and max_results clamping.
	searchRes := sb.execute(context.Background(), "repo_search", map[string]any{"query": "longLine", "max_results": 2})
	require.Equal(t, true, searchRes["ok"])
	require.Equal(t, true, searchRes["truncated"])
	rawMatches, _ := json.Marshal(searchRes["matches"])
	var parsedMatches []struct {
		Path string `json:"path"`
		Line int    `json:"line"`
		Text string `json:"text"`
	}
	require.NoError(t, json.Unmarshal(rawMatches, &parsedMatches))
	require.Len(t, parsedMatches, 2)
	require.LessOrEqual(t, len([]rune(parsedMatches[0].Text)), maxSearchLineChars)

	// repo_read_file 32 KiB byte cap.
	readRes := sb.execute(context.Background(), "repo_read_file", map[string]any{"path": "src/bigbytes.txt"})
	require.Equal(t, true, readRes["ok"])
	require.Equal(t, true, readRes["truncated"])
	require.LessOrEqual(t, len(readRes["content"].(string)), maxReadBytes)

	// test_rulebook_draft with invalid TS fails compile without calling Engine.
	badDraft := sb.execute(context.Background(), "test_rulebook_draft", map[string]any{
		"name":   "broken",
		"source": `export default rulebook("broken", [`,
	})
	require.Equal(t, false, badDraft["ok"])
	require.Equal(t, false, badDraft["compiled"])

	// test_rulebook_draft with valid TS + failing Engine returns compiled:true, backtest_skipped:true, and redacts API key.
	goodDraft := sb.execute(context.Background(), "test_rulebook_draft", map[string]any{
		"name":   "refunds",
		"source": sampleRefundsTS,
	})
	require.Equal(t, true, goodDraft["ok"])
	require.Equal(t, true, goodDraft["compiled"])
	require.Equal(t, true, goodDraft["backtest_skipped"])
	require.NotContains(t, goodDraft["reason"], "test-private-key")
	// Verify no rulebook file was written to disk by test_rulebook_draft.
	_, statErr := os.Stat(filepath.Join(repo, "threadify/rulebooks/refunds.rulebook.ts"))
	require.True(t, os.IsNotExist(statErr))
}

func TestDraftBacktestSelectsThreads(t *testing.T) {
	cases := []struct {
		name string
		args map[string]any
		want map[string]any
	}{
		{"own rulebook by default", nil, map[string]any{"rulebook": "refunds"}},
		{"step alone spans rulebooks", map[string]any{"step": "issue_refund"}, map[string]any{"step": "issue_refund"}},
		{"every rulebook", map[string]any{"rulebook": "*"}, map[string]any{"rulebook": "*"}},
		{"combined filters", map[string]any{"rulebook": "orders", "refs": []any{"order_id=123"}, "tag": "eu"}, map[string]any{
			"rulebook": "orders", "tag": "eu", "refs": []any{map[string]any{"key": "order_id", "value": "123"}},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, result := runDraftBacktest(t, tc.args, 3)
			require.NotEmpty(t, got["since"])
			require.Equal(t, float64(defaultDraftTestLim), got["limit"])
			delete(got, "since")
			delete(got, "limit")
			require.Equal(t, tc.want, got)
			require.Equal(t, 3, result["threads_tested"])
			require.NotContains(t, result, "note")
			require.NotEmpty(t, result["selectors"])
		})
	}

	t.Run("no matching threads is not a pass", func(t *testing.T) {
		_, result := runDraftBacktest(t, map[string]any{"step": "unknown"}, 0)
		require.Equal(t, 0, result["threads_tested"])
		require.Contains(t, result["note"], "not a pass")
	})

	t.Run("invalid reference is rejected before the Engine is called", func(t *testing.T) {
		got, result := runDraftBacktest(t, map[string]any{"refs": []any{"order_id"}}, 3)
		require.Nil(t, got)
		require.Equal(t, false, result["ok"])
		require.Equal(t, true, result["compiled"])
		require.Contains(t, result["error"], "key=value")
	})
}

// runDraftBacktest runs test_rulebook_draft and returns the selectors the Engine received.
func runDraftBacktest(t *testing.T, args map[string]any, threads int) (map[string]any, map[string]any) {
	t.Helper()
	var selectors map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Variables struct {
				Input struct {
					Selectors map[string]any `json:"selectors"`
				} `json:"input"`
			} `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		selectors = body.Variables.Input.Selectors
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
			"rulebookTest": map[string]any{"rulebook": "refunds", "threadsEvaluated": threads, "wouldPass": threads},
		}})
	}))
	defer srv.Close()

	var out, errOut bytes.Buffer
	c := client{base: srv.URL, key: "test-key", timeout: 5 * time.Second}
	sb, err := newRepoSandbox(t.TempDir(), defaultRulebooksDir, &c, nil, &out, &errOut, false, false)
	require.NoError(t, err)

	input := map[string]any{"name": "refunds", "source": sampleRefundsTS}
	for key, value := range args {
		input[key] = value
	}
	result := sb.execute(context.Background(), "test_rulebook_draft", input)
	return selectors, result
}

func TestAgentContinuationLimitAndEOFExit(t *testing.T) {
	repo := t.TempDir()
	writeTestFile(t, repo, "src/a.ts", "export const a = 1;\n")

	t.Run("exceeding 40 client tool continuations fails cleanly and deletes session", func(t *testing.T) {
		var mu sync.Mutex
		var deleted bool
		seq := 0

		setup(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/sessions":
				_ = json.NewEncoder(w).Encode(map[string]any{"id": "sess-loop"})
			case r.Method == http.MethodDelete && r.URL.Path == "/proxy/api/harnest/sessions/sess-loop":
				mu.Lock()
				deleted = true
				mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
			case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/responses":
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"status\":\"requires_action\",\"requiredAction\":{\"type\":\"client_tool\",\"id\":\"step-0\",\"name\":\"repo_list_files\",\"arguments\":{}}}\n\n")
			case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/proxy/api/harnest/client-tools/"):
				mu.Lock()
				seq++
				nextID := fmt.Sprintf("step-%d", seq)
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{
					"status": "requires_action",
					"requiredAction": map[string]any{
						"type":      "client_tool",
						"id":        nextID,
						"name":      "repo_list_files",
						"arguments": map[string]any{},
					},
				})
			}
		})

		var out, errOut bytes.Buffer
		err := Run(context.Background(), []string{"agent", "loop", "--once", "--dir", repo}, strings.NewReader(""), &out, &errOut)
		require.ErrorContains(t, err, "exceeded maximum client tool continuations")
		mu.Lock()
		require.True(t, deleted)
		mu.Unlock()
	})

	t.Run("initial prompt followed by interactive turn and EOF deletes session", func(t *testing.T) {
		var mu sync.Mutex
		var inputs []string
		var deleted bool

		setup(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/sessions":
				_ = json.NewEncoder(w).Encode(map[string]any{"id": "sess-eof"})
			case r.Method == http.MethodDelete && r.URL.Path == "/proxy/api/harnest/sessions/sess-eof":
				mu.Lock()
				deleted = true
				mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
			case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/responses":
				var body struct {
					Input string `json:"input"`
				}
				require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
				mu.Lock()
				inputs = append(inputs, body.Input)
				mu.Unlock()
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"status\":\"completed\",\"outputText\":\"echo:%s\"}\n\n", body.Input)
			}
		})

		var out, errOut bytes.Buffer
		err := Run(context.Background(), []string{"agent", "initial", "--dir", repo}, strings.NewReader("followup"), &out, &errOut)
		require.NoError(t, err)
		require.Equal(t, []string{"initial", "followup"}, inputs)
		require.Contains(t, out.String(), "echo:initial\necho:followup\n")
		mu.Lock()
		require.True(t, deleted)
		mu.Unlock()
	})
}

func TestAgentGuaranteedSessionCleanupOnAllExitPaths(t *testing.T) {
	repo := t.TempDir()

	t.Run("interactive /clear and /exit delete all sessions", func(t *testing.T) {
		var mu sync.Mutex
		nextSeq := 0
		var deleted []string
		var turnSessions []string

		setup(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/sessions":
				mu.Lock()
				nextSeq++
				id := fmt.Sprintf("sess-%d", nextSeq)
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{"id": id})
			case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/responses":
				var body struct {
					SessionID string `json:"sessionId"`
				}
				require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
				mu.Lock()
				turnSessions = append(turnSessions, body.SessionID)
				mu.Unlock()
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"status\":\"completed\",\"outputText\":\"hi\"}\n\n")
			case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/proxy/api/harnest/sessions/"):
				id := strings.TrimPrefix(r.URL.Path, "/proxy/api/harnest/sessions/")
				mu.Lock()
				deleted = append(deleted, id)
				mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
			default:
				http.NotFound(w, r)
			}
		})

		var out, errOut bytes.Buffer
		err := Run(context.Background(), []string{"agent", "--dir", repo}, strings.NewReader("first\n/clear\nsecond\n/exit\n"), &out, &errOut)
		require.NoError(t, err)
		require.Contains(t, errOut.String(), "Repo snippets are sent only to your configured Engine AI")
		require.Equal(t, []string{"sess-1", "sess-2"}, turnSessions)
		require.Equal(t, []string{"sess-1", "sess-2"}, deleted)
	})

	t.Run("turn error and duplicate client tool ID still delete session", func(t *testing.T) {
		var mu sync.Mutex
		var deleted []string
		mode := "http500"

		setup(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/sessions":
				_ = json.NewEncoder(w).Encode(map[string]any{"id": "sess-" + mode})
			case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/proxy/api/harnest/sessions/"):
				id := strings.TrimPrefix(r.URL.Path, "/proxy/api/harnest/sessions/")
				mu.Lock()
				deleted = append(deleted, id)
				mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
			case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/responses":
				if mode == "http500" {
					http.Error(w, "boom", http.StatusInternalServerError)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"status\":\"requires_action\",\"requiredAction\":{\"type\":\"client_tool\",\"id\":\"dup-1\",\"name\":\"repo_list_files\",\"arguments\":{}}}\n\n")
			case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/client-tools/dup-1":
				// Repeat the exact same pending ID!
				_ = json.NewEncoder(w).Encode(map[string]any{
					"status": "requires_action",
					"requiredAction": map[string]any{
						"type":      "client_tool",
						"id":        "dup-1",
						"name":      "repo_list_files",
						"arguments": map[string]any{},
					},
				})
			}
		})

		var out, errOut bytes.Buffer
		err := Run(context.Background(), []string{"agent", "hello", "--once", "--dir", repo}, strings.NewReader(""), &out, &errOut)
		require.Error(t, err)

		mode = "dup"
		err = Run(context.Background(), []string{"agent", "hello", "--once", "--dir", repo}, strings.NewReader(""), &out, &errOut)
		require.ErrorContains(t, err, "repeated client tool request ID")

		mu.Lock()
		defer mu.Unlock()
		require.Equal(t, []string{"sess-http500", "sess-dup"}, deleted)
	})

	t.Run("cancelled context (SIGINT simulation) still deletes session via fresh background context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		streamStarted := make(chan struct{})
		deleteCalled := make(chan string, 1)

		setup(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/sessions":
				_ = json.NewEncoder(w).Encode(map[string]any{"id": "sess-sigint"})
			case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/responses":
				w.Header().Set("Content-Type", "text/event-stream")
				flusher, _ := w.(http.Flusher)
				fmt.Fprint(w, "data: {\"type\":\"response.text.delta\",\"delta\":\"working...\"}\n\n")
				if flusher != nil {
					flusher.Flush()
				}
				close(streamStarted)
				// Block until client disconnects after SIGINT cancellation.
				<-r.Context().Done()
			case r.Method == http.MethodDelete && r.URL.Path == "/proxy/api/harnest/sessions/sess-sigint":
				deleteCalled <- "sess-sigint"
				w.WriteHeader(http.StatusNoContent)
			default:
				http.NotFound(w, r)
			}
		})

		done := make(chan error, 1)
		var out, errOut bytes.Buffer
		go func() {
			done <- Run(ctx, []string{"agent", "long task", "--once", "--dir", repo}, strings.NewReader(""), &out, &errOut)
		}()

		select {
		case <-streamStarted:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for SSE stream to start")
		}

		// Simulate SIGINT cancelling ctx mid-stream.
		cancel()

		select {
		case err := <-done:
			require.ErrorIs(t, err, context.Canceled)
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for Run to exit after cancellation")
		}

		select {
		case id := <-deleteCalled:
			require.Equal(t, "sess-sigint", id)
		case <-time.After(5 * time.Second):
			t.Fatal("expected DELETE /api/harnest/sessions/sess-sigint to run after context cancellation")
		}
	})
}

type notifyWriter struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	written chan struct{}
	once    sync.Once
}

func (n *notifyWriter) Write(p []byte) (int, error) {
	n.mu.Lock()
	written, err := n.buf.Write(p)
	n.mu.Unlock()
	if written > 0 {
		n.once.Do(func() { close(n.written) })
	}
	return written, err
}

func (n *notifyWriter) String() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.buf.String()
}

func TestAgentIncrementalStreamingAndGitRootDetection(t *testing.T) {
	t.Run("SSE text deltas flush incrementally before stream completes", func(t *testing.T) {
		repo := t.TempDir()
		releaseStream := make(chan struct{})
		out := &notifyWriter{written: make(chan struct{})}

		setup(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/sessions":
				_ = json.NewEncoder(w).Encode(map[string]any{"id": "sess-stream"})
			case r.Method == http.MethodDelete && r.URL.Path == "/proxy/api/harnest/sessions/sess-stream":
				w.WriteHeader(http.StatusNoContent)
			case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/responses":
				w.Header().Set("Content-Type", "text/event-stream")
				flusher, _ := w.(http.Flusher)
				fmt.Fprint(w, "data: {\"type\":\"response.text.delta\",\"delta\":\"chunk-1\\n\\n\"}\n\n")
				if flusher != nil {
					flusher.Flush()
				}
				<-releaseStream
				fmt.Fprint(w, "data: {\"type\":\"response.text.delta\",\"delta\":\"chunk-2\"}\n\n")
				fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"status\":\"completed\",\"outputText\":\"chunk-1\\n\\nchunk-2\"}\n\n")
				if flusher != nil {
					flusher.Flush()
				}
			}
		})

		done := make(chan error, 1)
		var errOut bytes.Buffer
		go func() {
			done <- Run(context.Background(), []string{"agent", "stream test", "--once", "--dir", repo}, strings.NewReader(""), out, &errOut)
		}()

		select {
		case <-out.written:
			require.Equal(t, "chunk-1\n\n", out.String())
		case <-time.After(5 * time.Second):
			close(releaseStream)
			t.Fatal("expected first delta to be written before SSE stream closed")
		}
		close(releaseStream)
		require.NoError(t, <-done)
		require.Equal(t, "chunk-1\n\nchunk-2\n", out.String())
	})

	t.Run("default --dir detects git top-level root from nested subdirectory", func(t *testing.T) {
		if _, err := exec.LookPath("git"); err != nil {
			t.Skip("git not available")
		}
		gitRepo := t.TempDir()
		cmd := exec.Command("git", "init", "-q")
		cmd.Dir = gitRepo
		require.NoError(t, cmd.Run())
		sub := filepath.Join(gitRepo, "services", "billing")
		require.NoError(t, os.MkdirAll(sub, 0755))

		origDir, err := os.Getwd()
		require.NoError(t, err)
		require.NoError(t, os.Chdir(sub))
		t.Cleanup(func() { _ = os.Chdir(origDir) })

		sb, err := newRepoSandbox("", defaultRulebooksDir, nil, nil, nil, nil, false, false)
		require.NoError(t, err)
		expectedRoot, err := filepath.EvalSymlinks(gitRepo)
		require.NoError(t, err)
		require.Equal(t, filepath.Clean(expectedRoot), sb.repoRoot)
	})
}

func TestAgentRepoLocalSkillAccessRules(t *testing.T) {
	parent := t.TempDir()
	outsideFile := writeTestFile(t, parent, "outside_secret.txt", "OUTSIDE_TOKEN=nope\n")
	repo := filepath.Join(parent, "repo")
	require.NoError(t, os.MkdirAll(repo, 0755))

	// Ignore framework directories and top-level agent docs in .gitignore.
	writeTestFile(t, repo, ".gitignore", strings.Join([]string{
		".agent/",
		".agents/",
		".claude/",
		".cursor/",
		".github/",
		"AGENTS.md",
		"CLAUDE.md",
	}, "\n")+"\n")

	// Normal repo source file.
	writeTestFile(t, repo, "src/app.ts", "export const app = 'ok';\n")

	// Allowed repo-local skill/doc files (even though ignored by .gitignore).
	writeTestFile(t, repo, "AGENTS.md", "# Repo AGENTS guide\nREPO_SKILL_TOKEN_AGENTS\n")
	writeTestFile(t, repo, "CLAUDE.md", "# Repo CLAUDE guide\nREPO_SKILL_TOKEN_CLAUDE\n")
	writeTestFile(t, repo, ".agent/workflows/deploy.md", "workflow REPO_SKILL_TOKEN_AGENT\n")
	writeTestFile(t, repo, ".agents/skills/harnest/SKILL.md", "# Harnest Skill\nREPO_SKILL_TOKEN_HARNEST\n")
	writeTestFile(t, repo, ".claude/skills/billing/SKILL.md", "# Billing Skill\nREPO_SKILL_TOKEN_BILLING\n")
	writeTestFile(t, repo, ".cursor/skills/lint/SKILL.md", "# Lint Skill\nREPO_SKILL_TOKEN_CURSOR_SKILL\n")
	writeTestFile(t, repo, ".cursor/rules/style.mdc", "# Style Rules\nREPO_SKILL_TOKEN_CURSOR_RULE\n")
	writeTestFile(t, repo, ".github/skills/deploy/SKILL.md", "# Deploy Skill\nREPO_SKILL_TOKEN_GITHUB\n")

	// Non-skill ignored files inside ignored framework parent dirs must remain ignored.
	writeTestFile(t, repo, ".agents/local-cache.txt", "REPO_SKILL_TOKEN_LOCAL_CACHE\n")
	writeTestFile(t, repo, ".claude/settings.local.json", `{"note":"REPO_SKILL_TOKEN_SETTINGS"}`)
	writeTestFile(t, repo, ".cursor/mcp.json", `{"note":"REPO_SKILL_TOKEN_MCP"}`)

	// Excluded bundled threadify-cli skills (always blocked in every location).
	writeTestFile(t, repo, "skills/threadify-cli/SKILL.md", "TCLI_POLLUTION_TOP\n")
	writeTestFile(t, repo, ".agents/skills/threadify-cli/SKILL.md", "TCLI_POLLUTION_AGENTS\n")
	writeTestFile(t, repo, ".claude/skills/threadify-cli/references/rulebooks.md", "TCLI_POLLUTION_CLAUDE\n")
	writeTestFile(t, repo, ".cursor/skills/threadify-cli/SKILL.md", "TCLI_POLLUTION_CURSOR\n")
	writeTestFile(t, repo, ".github/skills/threadify-cli/SKILL.md", "TCLI_POLLUTION_GITHUB\n")
	writeTestFile(t, repo, ".copilot/skills/threadify-cli/SKILL.md", "TCLI_POLLUTION_COPILOT\n")
	require.NoError(t, os.Symlink(
		filepath.Join(repo, ".agents/skills/threadify-cli/SKILL.md"),
		filepath.Join(repo, "docs_tcli_alias.md"),
	))

	// Security invariants still enforced inside .agents/skills/harnest/.
	writeTestFile(t, repo, ".agents/skills/harnest/.env", "REPO_SKILL_TOKEN_ENV_SECRET=1\n")
	writeTestFile(t, repo, ".agents/skills/harnest/secret.key", "REPO_SKILL_TOKEN_KEY_SECRET\n")
	writeTestFile(t, repo, ".agents/skills/harnest/node_modules/pkg/index.js", "REPO_SKILL_TOKEN_NODEMOD\n")
	writeTestFile(t, repo, ".agents/skills/harnest/data.bin", "REPO_SKILL_TOKEN\x00BIN")
	writeTestFile(t, repo, ".agents/skills/harnest/huge.md", strings.Repeat("a", maxRepoFileSize+32))
	require.NoError(t, os.Symlink(outsideFile, filepath.Join(repo, ".agents/skills/harnest/escape.md")))

	var out, errOut bytes.Buffer
	sb, err := newRepoSandbox(repo, defaultRulebooksDir, nil, nil, &out, &errOut, true, false)
	require.NoError(t, err)

	// 1. repo_list_files includes allowed skill/doc files and excludes threadify-cli, secrets, binaries, escapes, and non-skill ignored files.
	listRes := sb.execute(context.Background(), "repo_list_files", map[string]any{"limit": 100})
	require.Equal(t, true, listRes["ok"])
	files := listRes["files"].([]string)

	for _, want := range []string{
		"src/app.ts",
		"AGENTS.md",
		"CLAUDE.md",
		".agent/workflows/deploy.md",
		".agents/skills/harnest/SKILL.md",
		".claude/skills/billing/SKILL.md",
		".cursor/skills/lint/SKILL.md",
		".cursor/rules/style.mdc",
		".github/skills/deploy/SKILL.md",
	} {
		require.Contains(t, files, want, "expected %q to be listed despite .gitignore", want)
	}
	for _, unwanted := range []string{
		"skills/threadify-cli/SKILL.md",
		".agents/skills/threadify-cli/SKILL.md",
		".claude/skills/threadify-cli/references/rulebooks.md",
		".cursor/skills/threadify-cli/SKILL.md",
		".github/skills/threadify-cli/SKILL.md",
		".copilot/skills/threadify-cli/SKILL.md",
		"docs_tcli_alias.md",
		".agents/local-cache.txt",
		".claude/settings.local.json",
		".cursor/mcp.json",
		".agents/skills/harnest/.env",
		".agents/skills/harnest/secret.key",
		".agents/skills/harnest/node_modules/pkg/index.js",
		".agents/skills/harnest/data.bin",
		".agents/skills/harnest/huge.md",
		".agents/skills/harnest/escape.md",
	} {
		require.NotContains(t, files, unwanted, "expected %q to be excluded", unwanted)
	}

	// Scoped list on gitignored .agents/skills succeeds and skips threadify-cli/secrets.
	scopedList := sb.execute(context.Background(), "repo_list_files", map[string]any{"path": ".agents/skills"})
	require.Equal(t, true, scopedList["ok"])
	require.Equal(t, []string{".agents/skills/harnest/SKILL.md"}, scopedList["files"])

	// Scoped list directly on skills/threadify-cli is blocked.
	blockedList := sb.execute(context.Background(), "repo_list_files", map[string]any{"path": ".agents/skills/threadify-cli"})
	require.Equal(t, false, blockedList["ok"])

	// 2. repo_search finds allowed skill/doc tokens and never leaks threadify-cli, secrets, or non-skill ignored files.
	searchRes := sb.execute(context.Background(), "repo_search", map[string]any{"query": "REPO_SKILL_TOKEN_"})
	require.Equal(t, true, searchRes["ok"])
	searchJSON, _ := json.Marshal(searchRes)
	for _, want := range []string{
		"REPO_SKILL_TOKEN_AGENTS",
		"REPO_SKILL_TOKEN_CLAUDE",
		"REPO_SKILL_TOKEN_AGENT",
		"REPO_SKILL_TOKEN_HARNEST",
		"REPO_SKILL_TOKEN_BILLING",
		"REPO_SKILL_TOKEN_CURSOR_SKILL",
		"REPO_SKILL_TOKEN_CURSOR_RULE",
		"REPO_SKILL_TOKEN_GITHUB",
	} {
		require.Contains(t, string(searchJSON), want)
	}
	for _, forbidden := range []string{
		"REPO_SKILL_TOKEN_LOCAL_CACHE",
		"REPO_SKILL_TOKEN_SETTINGS",
		"REPO_SKILL_TOKEN_MCP",
		"REPO_SKILL_TOKEN_ENV_SECRET",
		"REPO_SKILL_TOKEN_KEY_SECRET",
		"REPO_SKILL_TOKEN_NODEMOD",
		"OUTSIDE_TOKEN",
	} {
		require.NotContains(t, string(searchJSON), forbidden)
	}

	tcliSearch := sb.execute(context.Background(), "repo_search", map[string]any{"query": "TCLI_POLLUTION"})
	require.Equal(t, true, tcliSearch["ok"])
	tcliJSON, _ := json.Marshal(tcliSearch)
	require.NotContains(t, string(tcliJSON), "TCLI_POLLUTION")

	blockedSearch := sb.execute(context.Background(), "repo_search", map[string]any{"path": ".claude/skills/threadify-cli", "query": "TCLI"})
	require.Equal(t, false, blockedSearch["ok"])

	// 3. repo_read_file allows gitignored skill/doc files and blocks threadify-cli, secrets, escapes, and non-skill ignored files.
	for _, allowed := range []string{
		"AGENTS.md",
		"CLAUDE.md",
		".agents/skills/harnest/SKILL.md",
		".claude/skills/billing/SKILL.md",
		".cursor/rules/style.mdc",
		".github/skills/deploy/SKILL.md",
		".agent/workflows/deploy.md",
	} {
		res := sb.execute(context.Background(), "repo_read_file", map[string]any{"path": allowed})
		require.Equal(t, true, res["ok"], "expected repo_read_file(%q) to succeed, got %v", allowed, res)
	}

	for _, blocked := range []string{
		"skills/threadify-cli/SKILL.md",
		".agents/skills/threadify-cli/SKILL.md",
		".claude/skills/threadify-cli/references/rulebooks.md",
		".cursor/skills/threadify-cli/SKILL.md",
		".github/skills/threadify-cli/SKILL.md",
		".copilot/skills/threadify-cli/SKILL.md",
		"docs_tcli_alias.md",
		".agents/skills/harnest/.env",
		".agents/skills/harnest/secret.key",
		".agents/skills/harnest/node_modules/pkg/index.js",
		".agents/skills/harnest/data.bin",
		".agents/skills/harnest/huge.md",
		".agents/skills/harnest/escape.md",
		".agents/local-cache.txt",
		".claude/settings.local.json",
	} {
		res := sb.execute(context.Background(), "repo_read_file", map[string]any{"path": blocked})
		require.Equal(t, false, res["ok"], "expected repo_read_file(%q) to be blocked, got %v", blocked, res)
	}

	// 4. Repo-local skill directories are strictly read-only even if --rulebooks-dir is repo root.
	sbRootRB, err := newRepoSandbox(repo, ".", nil, nil, &out, &errOut, true, false)
	require.NoError(t, err)
	propSkillDir := sbRootRB.execute(context.Background(), "propose_rulebook", map[string]any{
		"name":   "refunds",
		"path":   ".agents/skills/harnest/refunds.rulebook.ts",
		"source": sampleRefundsTS,
	})
	require.Equal(t, false, propSkillDir["ok"])
	require.Equal(t, false, propSkillDir["written"])

	// --rulebooks-dir itself cannot point into a skill directory.
	_, err = newRepoSandbox(repo, ".agents/skills/harnest", nil, nil, &out, &errOut, true, false)
	require.Error(t, err)
}

func TestAgentMountedSkillsFlagAndSecurity(t *testing.T) {
	base := t.TempDir()
	fakeHome := filepath.Join(base, "home")
	require.NoError(t, os.MkdirAll(fakeHome, 0755))
	t.Setenv("HOME", fakeHome)

	outsideSecret := writeTestFile(t, base, "outside_host.txt", "HOST_SECRET_DATA\n")

	repo := filepath.Join(base, "repo")
	writeTestFile(t, repo, "src/orders.ts", "export const order = 'REPO_MATCH_TOKEN';\n")

	// External skill directory #1: ~/ext-a/harnest
	skillDir1 := filepath.Join(fakeHome, "ext-a", "harnest")
	writeTestFile(t, skillDir1, "SKILL.md", "# Harnest Dir Skill\nMOUNT_SEARCH_TOKEN_ONE\nLine 3\n")
	writeTestFile(t, skillDir1, "references/api.md", "Harnest API reference MOUNT_SEARCH_TOKEN_REF\n")
	writeTestFile(t, skillDir1, ".env", "MOUNT_SEARCH_TOKEN_ENV_SECRET=1\n")
	writeTestFile(t, skillDir1, "secret.key", "MOUNT_SEARCH_TOKEN_KEY_SECRET\n")
	writeTestFile(t, skillDir1, "node_modules/pkg/index.js", "MOUNT_SEARCH_TOKEN_NODEMOD\n")
	writeTestFile(t, skillDir1, "skills/threadify-cli/SKILL.md", "MOUNT_SEARCH_TOKEN_TCLI\n")
	writeTestFile(t, skillDir1, "bin.dat", "MOUNT_SEARCH_TOKEN\x00BIN")
	writeTestFile(t, skillDir1, "huge.txt", strings.Repeat("x", maxRepoFileSize+10))
	require.NoError(t, os.Symlink(outsideSecret, filepath.Join(skillDir1, "escape.md")))
	require.NoError(t, os.Symlink(filepath.Join(skillDir1, ".env"), filepath.Join(skillDir1, "env_alias.md")))
	require.NoError(t, os.Symlink(filepath.Join(base, "missing_target.md"), filepath.Join(skillDir1, "dangling.md")))

	// External skill directory #2 with duplicate basename: base/ext-b/harnest -> deduplicates to harnest-2
	skillDir2 := filepath.Join(base, "ext-b", "harnest")
	writeTestFile(t, skillDir2, "SKILL.md", "# Second Harnest Skill\nMOUNT_SEARCH_TOKEN_TWO\n")

	// Single skill file #1: base/single-dir/fused/SKILL.md -> slug "fused" -> @skills/fused/SKILL.md
	skillFile1 := writeTestFile(t, base, "single-dir/fused/SKILL.md", "# Fused Single File\nMOUNT_SEARCH_TOKEN_FUSED\n")

	// Single skill file #2: base/notes/payments-guide.md -> slug "payments-guide" -> @skills/payments-guide/payments-guide.md
	skillFile2 := writeTestFile(t, base, "notes/payments-guide.md", "# Payments Guide\nMOUNT_SEARCH_TOKEN_PAYMENTS\n")

	// Mount validation rejections: /, $HOME, ~, non-existent, dangling symlink, secret files.
	danglingMount := filepath.Join(base, "dangling_skill")
	require.NoError(t, os.Symlink(filepath.Join(base, "no_such_target"), danglingMount))
	standaloneSecret := writeTestFile(t, base, "standalone.key", "PRIVATE\n")
	standaloneEnv := writeTestFile(t, base, ".env", "SECRET=1\n")

	var out, errOut bytes.Buffer
	for _, badSkill := range []string{
		"",
		"/",
		fakeHome,
		"~",
		"~/",
		filepath.Join(base, "does-not-exist"),
		danglingMount,
		standaloneSecret,
		standaloneEnv,
	} {
		_, err := newRepoSandbox(repo, defaultRulebooksDir, nil, nil, &out, &errOut, true, false, badSkill)
		require.Error(t, err, "expected --skill %q to be rejected", badSkill)

		err = Run(context.Background(), []string{"agent", "hi", "--once", "--dir", repo, "--skill", badSkill}, strings.NewReader(""), &out, &errOut)
		require.Error(t, err, "expected CLI Run with --skill %q to be rejected", badSkill)
	}

	// Mount using ~/ expansion for skillDir1, plus duplicate dir, plus two single files.
	sb, err := newRepoSandbox(repo, defaultRulebooksDir, nil, nil, &out, &errOut, true, false,
		"~/ext-a/harnest",
		skillDir2,
		skillFile1,
		skillFile2,
	)
	require.NoError(t, err)
	require.Equal(t, []string{"harnest", "harnest-2", "fused", "payments-guide"}, sb.skillSlugs())

	// 1. Unscoped repo_list_files lists repo files AND appends mounted @skills/<slug>/... files.
	listAll := sb.execute(context.Background(), "repo_list_files", map[string]any{"limit": 100})
	require.Equal(t, true, listAll["ok"])
	allFiles := listAll["files"].([]string)
	require.Contains(t, allFiles, "src/orders.ts")
	require.Contains(t, allFiles, "@skills/harnest/SKILL.md")
	require.Contains(t, allFiles, "@skills/harnest/references/api.md")
	require.Contains(t, allFiles, "@skills/harnest-2/SKILL.md")
	require.Contains(t, allFiles, "@skills/fused/SKILL.md")
	require.Contains(t, allFiles, "@skills/payments-guide/payments-guide.md")

	// Secrets, binaries, >1MiB, skipped dirs, threadify-cli, and symlinks outside skill dir are excluded.
	for _, excluded := range []string{
		"@skills/harnest/.env",
		"@skills/harnest/secret.key",
		"@skills/harnest/node_modules/pkg/index.js",
		"@skills/harnest/skills/threadify-cli/SKILL.md",
		"@skills/harnest/bin.dat",
		"@skills/harnest/huge.txt",
		"@skills/harnest/escape.md",
		"@skills/harnest/env_alias.md",
		"@skills/harnest/dangling.md",
	} {
		require.NotContains(t, allFiles, excluded)
	}

	// Scoped repo_list_files to "@skills", "@skills/harnest", "@skills/harnest/references", and single-file "@skills/fused".
	listSkills := sb.execute(context.Background(), "repo_list_files", map[string]any{"path": "@skills"})
	require.Equal(t, true, listSkills["ok"])
	require.Equal(t, []string{
		"@skills/fused/SKILL.md",
		"@skills/harnest-2/SKILL.md",
		"@skills/harnest/SKILL.md",
		"@skills/harnest/references/api.md",
		"@skills/payments-guide/payments-guide.md",
	}, listSkills["files"])

	listOne := sb.execute(context.Background(), "repo_list_files", map[string]any{"path": "@skills/harnest"})
	require.Equal(t, true, listOne["ok"])
	require.Equal(t, []string{
		"@skills/harnest/SKILL.md",
		"@skills/harnest/references/api.md",
	}, listOne["files"])

	listSub := sb.execute(context.Background(), "repo_list_files", map[string]any{"path": "@skills/harnest/references"})
	require.Equal(t, true, listSub["ok"])
	require.Equal(t, []string{"@skills/harnest/references/api.md"}, listSub["files"])

	listSingle := sb.execute(context.Background(), "repo_list_files", map[string]any{"path": "@skills/fused"})
	require.Equal(t, true, listSingle["ok"])
	require.Equal(t, []string{"@skills/fused/SKILL.md"}, listSingle["files"])

	// Unknown mounted skill errors cleanly.
	listMissing := sb.execute(context.Background(), "repo_list_files", map[string]any{"path": "@skills/unknown"})
	require.Equal(t, false, listMissing["ok"])

	// 2. Unscoped and scoped repo_search.
	searchAll := sb.execute(context.Background(), "repo_search", map[string]any{"query": "MOUNT_SEARCH_TOKEN_"})
	require.Equal(t, true, searchAll["ok"])
	searchAllJSON, _ := json.Marshal(searchAll)
	require.Contains(t, string(searchAllJSON), "@skills/harnest/SKILL.md")
	require.Contains(t, string(searchAllJSON), "@skills/harnest/references/api.md")
	require.Contains(t, string(searchAllJSON), "@skills/harnest-2/SKILL.md")
	require.Contains(t, string(searchAllJSON), "@skills/fused/SKILL.md")
	require.Contains(t, string(searchAllJSON), "@skills/payments-guide/payments-guide.md")
	require.NotContains(t, string(searchAllJSON), "ENV_SECRET")
	require.NotContains(t, string(searchAllJSON), "KEY_SECRET")
	require.NotContains(t, string(searchAllJSON), "NODEMOD")
	require.NotContains(t, string(searchAllJSON), "TCLI")
	require.NotContains(t, string(searchAllJSON), "HOST_SECRET_DATA")

	searchScopedAll := sb.execute(context.Background(), "repo_search", map[string]any{"path": "@skills", "query": "MOUNT_SEARCH_TOKEN_FUSED"})
	require.Equal(t, true, searchScopedAll["ok"])
	searchScopedJSON, _ := json.Marshal(searchScopedAll)
	require.Contains(t, string(searchScopedJSON), "@skills/fused/SKILL.md")

	searchScopedOne := sb.execute(context.Background(), "repo_search", map[string]any{"path": "@skills/harnest-2", "query": "MOUNT_SEARCH_TOKEN_"})
	require.Equal(t, true, searchScopedOne["ok"])
	searchOneJSON, _ := json.Marshal(searchScopedOne)
	require.Contains(t, string(searchOneJSON), "MOUNT_SEARCH_TOKEN_TWO")
	require.NotContains(t, string(searchOneJSON), "MOUNT_SEARCH_TOKEN_ONE")

	// 3. repo_read_file on mounted dir and single-file skills + stderr activity log check.
	errOut.Reset()
	readDirFile := sb.execute(context.Background(), "repo_read_file", map[string]any{
		"path":       "@skills/harnest/SKILL.md",
		"start_line": 1,
		"end_line":   2,
	})
	require.Equal(t, true, readDirFile["ok"])
	require.Equal(t, "@skills/harnest/SKILL.md", readDirFile["path"])
	require.Equal(t, 1, readDirFile["start_line"])
	require.Equal(t, 2, readDirFile["end_line"])
	require.Equal(t, 3, readDirFile["total_lines"])
	require.Equal(t, true, readDirFile["truncated"])
	require.Contains(t, readDirFile["content"], "MOUNT_SEARCH_TOKEN_ONE")
	require.Contains(t, errOut.String(), "  ▸ read        @skills/harnest/SKILL.md:1-2")

	readSingle := sb.execute(context.Background(), "repo_read_file", map[string]any{"path": "@skills/fused/SKILL.md"})
	require.Equal(t, true, readSingle["ok"])
	require.Equal(t, "@skills/fused/SKILL.md", readSingle["path"])
	require.Contains(t, readSingle["content"], "MOUNT_SEARCH_TOKEN_FUSED")

	readSingleGuide := sb.execute(context.Background(), "repo_read_file", map[string]any{"path": "@skills/payments-guide/payments-guide.md"})
	require.Equal(t, true, readSingleGuide["ok"])
	require.Contains(t, readSingleGuide["content"], "MOUNT_SEARCH_TOKEN_PAYMENTS")

	// Blocked reads on mounted skills: traversal, symlink escape, secret files, binary, oversize, threadify-cli, directory paths.
	for _, blocked := range []string{
		"@skills",
		"@skills/harnest",
		"@skills/fused",
		"@skills/harnest/../../etc/passwd",
		"@skills/harnest/escape.md",
		"@skills/harnest/env_alias.md",
		"@skills/harnest/dangling.md",
		"@skills/harnest/.env",
		"@skills/harnest/secret.key",
		"@skills/harnest/node_modules/pkg/index.js",
		"@skills/harnest/skills/threadify-cli/SKILL.md",
		"@skills/harnest/bin.dat",
		"@skills/harnest/huge.txt",
		"@skills/fused/other.md",
		"@skills/unknown/SKILL.md",
	} {
		res := sb.execute(context.Background(), "repo_read_file", map[string]any{"path": blocked})
		require.Equal(t, false, res["ok"], "expected repo_read_file(%q) to be blocked, got %v", blocked, res)
	}

	// 4. propose_rulebook MUST reject @skills/... paths (even when --rulebooks-dir is repo root).
	for _, rbDir := range []string{defaultRulebooksDir, "."} {
		sbWrite, err := newRepoSandbox(repo, rbDir, nil, nil, &out, &errOut, true, false, skillDir1)
		require.NoError(t, err)
		propRes := sbWrite.execute(context.Background(), "propose_rulebook", map[string]any{
			"name":   "foo",
			"path":   "@skills/harnest/foo.rulebook.ts",
			"source": sampleRefundsTS,
		})
		require.Equal(t, false, propRes["ok"])
		require.Equal(t, false, propRes["written"])
	}
}

func TestAgentMountedSkillsEndToEndAndBanner(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	writeTestFile(t, repo, "src/app.ts", "export const ok = true;\n")

	harnestDir := filepath.Join(base, "harnest")
	writeTestFile(t, harnestDir, "SKILL.md", "# Harnest Skill\nAlways trace agent turns.\n")
	fusedFile := writeTestFile(t, base, "fused/SKILL.md", "# Fused Skill\nUse typed connectors.\n")

	var mu sync.Mutex
	var readOut map[string]any

	setup(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/sessions":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "sess-skills"})
		case r.Method == http.MethodDelete && r.URL.Path == "/proxy/api/harnest/sessions/sess-skills":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/responses":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"status\":\"requires_action\",\"requiredAction\":{\"type\":\"client_tool\",\"id\":\"sk-1\",\"name\":\"repo_read_file\",\"arguments\":{\"path\":\"@skills/fused/SKILL.md\"}}}\n\n")
		case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/client-tools/sk-1":
			var body struct {
				Output map[string]any `json:"output"`
			}
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			mu.Lock()
			readOut = body.Output
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":     "completed",
				"outputText": "Read mounted skills.",
			})
		default:
			http.NotFound(w, r)
		}
	})

	// Interactive run with repeatable --skill flags placed both before and after initial prompt.
	var out, errOut bytes.Buffer
	err := Run(
		context.Background(),
		[]string{"agent", "--skill", harnestDir, "check skills", "--dir", repo, "--skill", fusedFile},
		strings.NewReader("/exit\n"),
		&out,
		&errOut,
	)
	require.NoError(t, err)
	require.Equal(t, "Read mounted skills.\n", out.String())

	// Banner shows mounted skill names cleanly.
	stderrStr := errOut.String()
	require.Contains(t, stderrStr, "Skills:")
	require.Contains(t, stderrStr, "harnest, fused")
	require.Contains(t, stderrStr, "▸ read        @skills/fused/SKILL.md:1-2")

	mu.Lock()
	require.Equal(t, true, readOut["ok"])
	require.Contains(t, readOut["content"], "Use typed connectors.")
	mu.Unlock()

	// Verify banner omits Skills: when no --skill flag is provided.
	var bannerOut bytes.Buffer
	ui := newAgentUI(&bytes.Buffer{}, &bannerOut, false, false)
	ui.PrintBanner(repo, defaultRulebooksDir, "", nil)
	require.NotContains(t, bannerOut.String(), "Skills:")
}

func TestMatchesFilePatternBraceExpansion(t *testing.T) {
	require.True(t, matchesFilePattern("**/*.{ts,js,py,go}", "sample-customer-agent/tools/claim_lookup.py"))
	require.True(t, matchesFilePattern("**/*.{ts,js,py,go}", "node.js"))
	require.True(t, matchesFilePattern("**/*.{ts,js,py,go}", "threadify/rulebooks/payment.rulebook.ts"))
	require.True(t, matchesFilePattern("**/*.{ts,js,py,go}", "cmd/main.go"))
	require.False(t, matchesFilePattern("**/*.{ts,js,py,go}", "threadify-otel.toml"))
	require.True(t, matchesFilePattern("*.{toml,yaml}", "sample-customer-agent/config.yaml"))
	require.True(t, matchesFilePattern("{src,lib}/**/*.{ts,py}", "lib/helper/run.py"))
	require.False(t, matchesFilePattern("{src,lib}/**/*.{ts,py}", "docs/readme.md"))
	// Unclosed or comma-less braces behave literally without panicking.
	require.False(t, matchesFilePattern("**/*.{ts", "a.ts"))
	require.True(t, matchesFilePattern("file.{a}.txt", "file.{a}.txt"))
}

func TestToolSearchLiteralRegexHint(t *testing.T) {
	repo := t.TempDir()
	writeTestFile(t, repo, "app.py", "from threadify import Threadify\n")
	sb, err := newRepoSandbox(repo, defaultRulebooksDir, nil, nil, &bytes.Buffer{}, &bytes.Buffer{}, false, false)
	require.NoError(t, err)

	// Literal search with regex alternation gets a clear hint when 0 matches are found.
	res := sb.toolSearch(map[string]any{"query": "threadify|Threadify"})
	require.Equal(t, true, res["ok"])
	require.Empty(t, res["matches"])
	require.Contains(t, res["hint"], "regex=true")

	// With regex=true it matches and omits the hint.
	resRegex := sb.toolSearch(map[string]any{"query": "threadify|Threadify", "regex": true})
	require.Equal(t, true, resRegex["ok"])
	require.Len(t, resRegex["matches"], 1)
	require.NotContains(t, resRegex, "hint")
}

func TestDraftTestWarnsWhenRuleWaitsOnFailedOnly(t *testing.T) {
	t.Run("after status failed warns even with zero threads", func(t *testing.T) {
		src := `import { rulebook, buildRule } from "@threadify/rules";
export default rulebook("orders", [
  buildRule("Follow up after failed shipment", {
    after: { step: "ship_order", status: "failed", wait: "5m" },
    check({ thread, violate }) {
      if (!thread.succeeded("notify_customer")) violate("Customer not notified");
    },
  }),
]);`
		_, res := runDraftBacktest(t, map[string]any{"name": "orders", "source": src}, 0)
		require.Equal(t, true, res["ok"])
		warnings, _ := res["warnings"].([]string)
		require.Len(t, warnings, 1)
		require.Contains(t, warnings[0], `status "failed" only`)
		require.Contains(t, warnings[0], `"error"`)
	})

	t.Run("on rule checking step.status === failed only warns, while checking error or job status does not", func(t *testing.T) {
		failedOnlySrc := `import { rulebook, buildRule } from "@threadify/rules";
export default rulebook("orders", [
  buildRule("Alert on failed ship", {
    on: "ship_order",
    check({ step, violate }) {
      if (step?.status === "failed") violate("Ship failed");
    },
  }),
]);`
		_, res := runDraftBacktest(t, map[string]any{"name": "orders", "source": failedOnlySrc}, 0)
		warnings, _ := res["warnings"].([]string)
		require.Len(t, warnings, 1)
		require.Contains(t, warnings[0], `"error"`)

		bothStatusesSrc := `import { rulebook, buildRule } from "@threadify/rules";
export default rulebook("orders", [
  buildRule("Alert on ship failure or error", {
    on: "ship_order",
    check({ step, violate }) {
      if (step?.status === "failed" || step?.status === "error") violate("Ship failed");
    },
  }),
  buildRule("Escalate job failure", {
    on: "$job.failed",
    check({ job, violate }) {
      if (job?.status === "failed") violate("Job failed");
    },
  }),
]);`
		_, cleanRes := runDraftBacktest(t, map[string]any{"name": "orders", "source": bothStatusesSrc}, 0)
		require.NotContains(t, cleanRes, "warnings")
	})
}

func TestAgentExpiredQuestionErrorAndRetry(t *testing.T) {
	repo := t.TempDir()

	t.Run("--once returns clear expired question error instead of blaming Engine setup", func(t *testing.T) {
		setup(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/sessions":
				_ = json.NewEncoder(w).Encode(map[string]any{"id": "sess-exp-once"})
			case r.Method == http.MethodDelete && r.URL.Path == "/proxy/api/harnest/sessions/sess-exp-once":
				w.WriteHeader(http.StatusNoContent)
			case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/responses":
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"status\":\"requires_action\",\"requiredAction\":{\"type\":\"client_tool\",\"id\":\"q-late\",\"name\":\"ask_question\",\"arguments\":{\"question\":\"Which service?\"}}}\n\n")
			case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/client-tools/q-late":
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"detail": "Client tool request not found"})
			}
		})

		var out, errOut bytes.Buffer
		err := Run(context.Background(), []string{"agent", "help", "--once", "--dir", repo}, strings.NewReader("checkout\n"), &out, &errOut)
		require.Error(t, err)
		require.Contains(t, err.Error(), "That question expired")
		require.Contains(t, err.Error(), "Ask again")
		require.NotContains(t, err.Error(), "--with-agent")
	})

	t.Run("interactive mode prints expired message and offers to ask again", func(t *testing.T) {
		var mu sync.Mutex
		turnNum := 0
		setup(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/sessions":
				_ = json.NewEncoder(w).Encode(map[string]any{"id": "sess-exp-repl"})
			case r.Method == http.MethodDelete && r.URL.Path == "/proxy/api/harnest/sessions/sess-exp-repl":
				w.WriteHeader(http.StatusNoContent)
			case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/responses":
				mu.Lock()
				turnNum++
				n := turnNum
				mu.Unlock()
				w.Header().Set("Content-Type", "text/event-stream")
				if n == 1 {
					fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"status\":\"requires_action\",\"requiredAction\":{\"type\":\"client_tool\",\"id\":\"q-1\",\"name\":\"ask_question\",\"arguments\":{\"question\":\"Which service?\"}}}\n\n")
				} else {
					fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"status\":\"completed\",\"outputText\":\"Retried successfully.\"}\n\n")
				}
			case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/client-tools/q-1":
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"detail": "Client tool request not found"})
			}
		})

		var out, errOut bytes.Buffer
		// 1st line: late answer to ask_question, 2nd line: "y" to "Ask again? [y/N]:", then EOF exits REPL cleanly.
		err := Run(context.Background(), []string{"agent", "help", "--dir", repo}, strings.NewReader("checkout\ny\n"), &out, &errOut)
		require.NoError(t, err)
		require.Contains(t, errOut.String(), "That question expired")
		require.Contains(t, out.String(), "Ask again? [y/N]:")
		require.Contains(t, out.String(), "Retried successfully.")
		require.NotContains(t, errOut.String(), "--with-agent")
	})
}

func TestAgentReadOnlyFlagsAndSandboxDefense(t *testing.T) {
	_, err := invoke(t, "", "agent", "--once", "--read-only", "--auto", "audit")
	require.ErrorContains(t, err, "--read-only cannot be combined with --auto or --yes")

	_, err = invoke(t, "", "agent", "--once", "--read-only", "--yes", "audit")
	require.ErrorContains(t, err, "--read-only cannot be combined with --auto or --yes")

	_, err = invoke(t, "", "agent", "--once", "--max-turns", "-1", "audit")
	require.ErrorContains(t, err, "--max-turns must be non-negative")

	repo := t.TempDir()
	writeTestFile(t, repo, "src/app.ts", "export const ok = true;\n")

	var gotState map[string]any
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/sessions":
			var body map[string]any
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			gotState, _ = body["state"].(map[string]any)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "sess-ro"})
		case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/responses":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"status\":\"completed\",\"outputText\":\"done\"}\n\n")
		case r.Method == http.MethodDelete && r.URL.Path == "/proxy/api/harnest/sessions/sess-ro":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	})

	_, err = invoke(t, "", "agent", "--once", "--read-only", "--max-turns", "4", "--dir", repo, "audit repo")
	require.NoError(t, err)
	require.Equal(t, true, gotState["read_only"])
	require.Equal(t, float64(4), gotState["max_turns"])
	require.Nil(t, gotState["auto_approve"])

	sandbox, err := newRepoSandbox(repo, defaultRulebooksDir, nil, bufio.NewReader(strings.NewReader("")), io.Discard, io.Discard, false, true)
	require.NoError(t, err)
	defer sandbox.close()
	sandbox.readOnly = true
	for _, blocked := range []string{"ask_question", "propose_rulebook", "propose_code_change", "repo_run_command"} {
		res := sandbox.execute(context.Background(), blocked, map[string]any{})
		require.Equal(t, false, res["ok"])
		require.Contains(t, res["error"], "disabled in --read-only mode")
	}
}




