package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestExtractFinalResponseTextAndParseOutputItems(t *testing.T) {
	t.Run("empty or non-array output falls back cleanly", func(t *testing.T) {
		require.Equal(t, "hello", extractFinalResponseText(nil, "  hello  "))
		require.Equal(t, "hello", extractFinalResponseText([]any{}, "hello"))
		require.Equal(t, "hello", extractFinalResponseText("not-an-array", "hello"))
	})

	t.Run("separates thinking, pre-tool planning, server tools, specialists, and final reply", func(t *testing.T) {
		output := []any{
			map[string]any{
				"type":     "thinking",
				"thinking": "Let me inspect existing rulebooks first.",
			},
			map[string]any{
				"type":  "message",
				"role":  "assistant",
				"agent": "threadify_agent",
				"content": []any{
					map[string]any{"type": "output_text", "text": "Checking existing rulebooks."},
				},
			},
			map[string]any{
				"type":   "tool_call",
				"callId": "tc-1",
				"name":   "list_rulebooks",
			},
			map[string]any{
				"type":   "tool_result",
				"callId": "tc-1",
				"name":   "list_rulebooks",
				"output": map[string]any{"ok": true},
			},
			// Local client tool must be skipped from ServerTools.
			map[string]any{
				"type":   "tool_result",
				"callId": "tc-local",
				"name":   "repo_list_files",
				"output": map[string]any{"ok": true},
			},
			// Specialist subagent thinking, tool result, and message must be excluded everywhere.
			map[string]any{
				"type":  "thinking",
				"agent": "rulebook_specialist",
				"text":  "Internal specialist reasoning",
			},
			map[string]any{
				"type":   "tool_result",
				"agent":  "rulebook_specialist",
				"callId": "tc-spec",
				"name":   "internal_specialist_lookup",
				"output": map[string]any{"ok": true},
			},
			// Failed root server tool.
			map[string]any{
				"type":   "tool_result",
				"callId": "tc-fail",
				"name":   "query_threads",
				"output": map[string]any{"ok": false, "status": "error"},
			},
			// Post-tool specialist assistant message must NOT leak into final response.
			map[string]any{
				"type":  "message",
				"role":  "assistant",
				"agent": "rulebook_specialist",
				"content": []any{
					map[string]any{"type": "output_text", "text": "Specialist draft notes"},
				},
			},
			// Post-tool root thinking block (content array shape).
			map[string]any{
				"type": "thinking",
				"content": []any{
					map[string]any{"type": "thinking", "text": "Ready to summarize findings."},
				},
			},
			// Final root assistant reply with a mixed content array (thinking part must be ignored).
			map[string]any{
				"type":  "message",
				"role":  "assistant",
				"agent": "threadify_agent",
				"content": []any{
					map[string]any{"type": "thinking", "text": "Should never appear in reply"},
					map[string]any{"type": "output_text", "text": "First paragraph."},
				},
			},
			map[string]any{
				"type": "message",
				"role": "assistant",
				"content": []any{
					map[string]any{"type": "output_text", "text": "Second paragraph."},
				},
			},
		}

		fallback := "Checking existing rulebooks. Specialist draft notes First paragraph. Second paragraph."
		require.Equal(t, "First paragraph.\n\nSecond paragraph.", extractFinalResponseText(output, fallback))

		batch := parseOutputItems(output, fallback, true)
		require.True(t, batch.HasBoundary)
		require.Equal(t, []string{
			"Let me inspect existing rulebooks first.",
			"Ready to summarize findings.",
		}, batch.Thinking)
		require.Equal(t, []string{"Checking existing rulebooks."}, batch.Plans)
		require.Equal(t, []parsedToolEvent{
			{Key: "tc-1", Name: "list_rulebooks", OK: true},
			{Key: "tc-fail", Name: "query_threads", OK: false},
		}, batch.ServerTools)
		require.Equal(t, "First paragraph.\n\nSecond paragraph.", batch.FinalText)
	})

	t.Run("tool boundary with no post-tool root message returns empty rather than fallback", func(t *testing.T) {
		output := []any{
			map[string]any{
				"type": "message",
				"role": "assistant",
				"content": []any{
					map[string]any{"type": "output_text", "text": "Running a tool now."},
				},
			},
			map[string]any{"type": "tool_call", "name": "list_rulebooks"},
			map[string]any{"type": "tool_result", "name": "list_rulebooks", "output": map[string]any{"ok": true}},
			map[string]any{
				"type":  "message",
				"role":  "assistant",
				"agent": "other_agent",
				"content": []any{
					map[string]any{"type": "output_text", "text": "Only specialist spoke."},
				},
			},
		}
		require.Equal(t, "", extractFinalResponseText(output, "Running a tool now."))
	})

	t.Run("requires_action step treats every root assistant message as planning narration", func(t *testing.T) {
		output := []any{
			map[string]any{"type": "tool_result", "callId": "s1", "name": "get_developer_reference", "output": map[string]any{"ok": true}},
			map[string]any{
				"type": "message",
				"role": "assistant",
				"content": []any{
					map[string]any{"type": "output_text", "text": "Now searching local repository."},
				},
			},
		}
		batch := parseOutputItems(output, "ignored fallback", false)
		require.Equal(t, []string{"Now searching local repository."}, batch.Plans)
		require.Equal(t, "", batch.FinalText)
		require.Equal(t, []parsedToolEvent{{Key: "s1", Name: "get_developer_reference", OK: true}}, batch.ServerTools)
	})
}

func TestAgentThinkingSSEHandlingAndJSONMode(t *testing.T) {
	repo := t.TempDir()

	setup(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/sessions":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "sess-think"})
		case r.Method == http.MethodDelete && r.URL.Path == "/proxy/api/harnest/sessions/sess-think":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/responses":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"type\":\"response.thinking.delta\",\"delta\":\"Line one of secret reasoning\\n\"}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"response.thinking.delta\",\"delta\":\"Line two of detailed reasoning\"}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"response.text.delta\",\"delta\":\"Here is the answer.\"}\n\n")
			ev := map[string]any{
				"type":       "response.completed",
				"status":     "completed",
				"outputText": "Here is the answer.",
				"output": []any{
					map[string]any{"type": "thinking", "thinking": "Line one of secret reasoning\nLine two of detailed reasoning"},
					map[string]any{
						"type": "message",
						"role": "assistant",
						"content": []any{
							map[string]any{"type": "output_text", "text": "Here is the answer."},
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

	t.Run("default hidden mode collapses thinking with hint and never leaks reasoning to stdout or stderr", func(t *testing.T) {
		var out, errOut bytes.Buffer
		err := Run(context.Background(), []string{"agent", "explain", "--once", "--dir", repo}, strings.NewReader(""), &out, &errOut)
		require.NoError(t, err)
		require.Equal(t, "Here is the answer.\n", out.String())
		require.NotContains(t, out.String(), "secret reasoning")
		require.NotContains(t, out.String(), "\x1b[")
		require.Contains(t, errOut.String(), "▸ Thought")
		require.Contains(t, errOut.String(), "--thinking to expand")
		require.NotContains(t, errOut.String(), "Line one of secret reasoning")
		require.NotContains(t, errOut.String(), "Line two of detailed reasoning")
		require.NotContains(t, errOut.String(), "\x1b[")
	})

	t.Run("--thinking renders full indented reasoning block on stderr without duplicating from output", func(t *testing.T) {
		var out, errOut bytes.Buffer
		err := Run(context.Background(), []string{"agent", "explain", "--once", "--thinking", "--dir", repo}, strings.NewReader(""), &out, &errOut)
		require.NoError(t, err)
		require.Equal(t, "Here is the answer.\n", out.String())
		require.NotContains(t, out.String(), "secret reasoning")
		require.Contains(t, errOut.String(), "│ Line one of secret reasoning")
		require.Contains(t, errOut.String(), "│ Line two of detailed reasoning")
		require.Equal(t, 1, strings.Count(errOut.String(), "Line one of secret reasoning"), "thinking must not be printed twice")
	})

	t.Run("--once --json emits clean JSON with thinking and zero stderr", func(t *testing.T) {
		var out, errOut bytes.Buffer
		err := Run(context.Background(), []string{"agent", "explain", "--once", "--json", "--dir", repo}, strings.NewReader(""), &out, &errOut)
		require.NoError(t, err)
		require.Equal(t, "", errOut.String())
		var payload agentOnceJSON
		require.NoError(t, json.Unmarshal(out.Bytes(), &payload))
		require.Equal(t, "Here is the answer.", payload.Output)
		require.Contains(t, payload.Thinking, "Line one of secret reasoning")
		require.Contains(t, payload.Thinking, "Line two of detailed reasoning")
	})
}

func TestAgentPlanningVsFinalMessageMultiStepAndDedup(t *testing.T) {
	repo := t.TempDir()
	writeTestFile(t, repo, "src/checkout.ts", "export function chargeCard() { return true; }\n")

	step1Output := []any{
		map[string]any{"type": "thinking", "thinking": "Step 1 thinking: list files"},
		map[string]any{
			"type": "message",
			"role": "assistant",
			"content": []any{
				map[string]any{"type": "output_text", "text": "Checking existing rulebooks first."},
			},
		},
		map[string]any{"type": "tool_call", "callId": "srv-1", "name": "list_rulebooks"},
		map[string]any{"type": "tool_result", "callId": "srv-1", "name": "list_rulebooks", "output": map[string]any{"ok": true}},
		map[string]any{"type": "tool_call", "callId": "cli-1", "name": "repo_list_files"},
	}

	step2Output := append(append([]any{}, step1Output...),
		map[string]any{"type": "tool_result", "callId": "cli-1", "name": "repo_list_files", "output": map[string]any{"ok": true}},
		map[string]any{"type": "thinking", "thinking": "Step 2 thinking: check docs and search"},
		map[string]any{
			"type": "message",
			"role": "assistant",
			"content": []any{
				map[string]any{"type": "output_text", "text": "Loading developer reference and searching checkout."},
			},
		},
		map[string]any{"type": "tool_result", "callId": "srv-2", "name": "get_developer_reference", "output": map[string]any{"ok": true}},
		map[string]any{"type": "tool_result", "callId": "srv-3", "name": "query_threads", "output": map[string]any{"ok": false}},
		map[string]any{"type": "tool_result", "agent": "specialist", "callId": "spec-1", "name": "specialist_tool", "output": map[string]any{"ok": true}},
		map[string]any{"type": "tool_call", "callId": "cli-2", "name": "repo_search"},
	)

	step3Output := append(append([]any{}, step2Output...),
		map[string]any{"type": "tool_result", "callId": "cli-2", "name": "repo_search", "output": map[string]any{"ok": true}},
		map[string]any{
			"type":  "message",
			"role":  "assistant",
			"agent": "specialist",
			"content": []any{
				map[string]any{"type": "output_text", "text": "Specialist private summary."},
			},
		},
		map[string]any{
			"type":  "message",
			"role":  "assistant",
			"agent": "threadify_agent",
			"content": []any{
				map[string]any{"type": "output_text", "text": "Final recommendation: track chargeCard in a checkout rulebook."},
			},
		},
	)

	setup(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/sessions":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "sess-chain"})
		case r.Method == http.MethodDelete && r.URL.Path == "/proxy/api/harnest/sessions/sess-chain":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/responses":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"type\":\"response.thinking.delta\",\"delta\":\"Step 1 thinking: list files\"}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"response.text.delta\",\"delta\":\"Checking existing rulebooks first.\"}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"response.tool_call\",\"id\":\"srv-1\",\"callId\":\"srv-1\",\"name\":\"list_rulebooks\"}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"response.tool_result\",\"callId\":\"srv-1\",\"name\":\"list_rulebooks\",\"output\":{\"ok\":true}}\n\n")
			ev := map[string]any{
				"type":   "response.completed",
				"status": "requires_action",
				"output": step1Output,
				"requiredAction": map[string]any{
					"type":      "client_tool",
					"id":        "act-1",
					"name":      "repo_list_files",
					"arguments": map[string]any{},
				},
			}
			b, _ := json.Marshal(ev)
			fmt.Fprintf(w, "data: %s\n\n", b)
		case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/client-tools/act-1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "requires_action",
				"output": step2Output,
				"requiredAction": map[string]any{
					"type":      "client_tool",
					"id":        "act-2",
					"name":      "repo_search",
					"arguments": map[string]any{"query": "chargeCard"},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/client-tools/act-2":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":     "completed",
				"output":     step3Output,
				"outputText": "Checking existing rulebooks first. Loading developer reference and searching checkout. Final recommendation: track chargeCard in a checkout rulebook.",
			})
		default:
			http.NotFound(w, r)
		}
	})

	var out, errOut bytes.Buffer
	err := Run(context.Background(), []string{"agent", "inspect checkout", "--once", "--dir", repo}, strings.NewReader(""), &out, &errOut)
	require.NoError(t, err)

	// Final reply ONLY on stdout — no thinking, no pre-tool planning, no specialist text.
	require.Equal(t, "Final recommendation: track chargeCard in a checkout rulebook.\n", out.String())
	require.NotContains(t, out.String(), "Checking existing rulebooks first.")
	require.NotContains(t, out.String(), "Loading developer reference")
	require.NotContains(t, out.String(), "Specialist private summary")

	// Stderr shows each step exactly once (deduplicated across cumulative continuations).
	stderrStr := errOut.String()
	require.Equal(t, 1, strings.Count(stderrStr, "◦ Checking existing rulebooks first."))
	require.Equal(t, 1, strings.Count(stderrStr, "◦ Loading developer reference and searching checkout."))
	require.Equal(t, 1, strings.Count(stderrStr, "✓ list_rulebooks"))
	require.Equal(t, 1, strings.Count(stderrStr, "✓ get_developer_reference"))
	require.Equal(t, 1, strings.Count(stderrStr, "✗ query_threads"))
	require.NotContains(t, stderrStr, "specialist_tool")
	require.NotContains(t, stderrStr, "Specialist private summary")
	require.Contains(t, stderrStr, "▸ list_files")
	require.Contains(t, stderrStr, "(1 file)")
	require.Contains(t, stderrStr, "▸ search")
	require.Contains(t, stderrStr, "\"chargeCard\" (1 match)")
	require.Contains(t, stderrStr, "▸ Thought (2 steps")
	require.NotContains(t, stderrStr, "Step 1 thinking")
	require.NotContains(t, stderrStr, "Step 2 thinking")
	require.Contains(t, stderrStr, "◆ Threadify")

	// Verify --json also contains clean final output (not concatenated pre-tool narration).
	out.Reset()
	errOut.Reset()
	err = Run(context.Background(), []string{"agent", "inspect checkout", "--once", "--json", "--dir", repo}, strings.NewReader(""), &out, &errOut)
	require.NoError(t, err)
	require.Equal(t, "", errOut.String())
	var jsonPayload agentOnceJSON
	require.NoError(t, json.Unmarshal(out.Bytes(), &jsonPayload))
	require.Equal(t, "Final recommendation: track chargeCard in a checkout rulebook.", jsonPayload.Output)
	require.Contains(t, jsonPayload.Thinking, "Step 1 thinking: list files")
	require.Contains(t, jsonPayload.Thinking, "Step 2 thinking: check docs and search")
}

func TestRenderTerminalMarkdownAndDiff(t *testing.T) {
	sample := strings.Join([]string{
		"# Top Heading",
		"## Sub Heading",
		"### Minor Heading",
		"",
		"Use **bold text**, *italic*, and `inline_code` with snake_case_name intact.",
		"- First item with `cmd`",
		"* Second item with **emphasis**",
		"1. Numbered step",
		"> A quoted note",
		"---",
		"```ts",
		"const a = **not_bold**;",
		"const b = `not_inline`;",
		"```",
	}, "\n")

	t.Run("color disabled returns raw Markdown and plain diff untouched", func(t *testing.T) {
		plain := ansiStyle{enabled: false}
		require.Equal(t, sample, renderTerminalMarkdown(sample, plain))
		require.NotContains(t, renderTerminalMarkdown(sample, plain), "\x1b[")

		diff := "--- a.ts (current)\n+++ a.ts (proposed)\n@@ -1,1 +1,1 @@\n-old\n+new\n"
		require.Equal(t, diff, formatUnifiedDiff(diff, plain))
		require.NotContains(t, formatUnifiedDiff(diff, plain), "\x1b[")

		preview := formatNewFilePreview("a.rulebook.ts", "export default 1;\n", plain)
		require.Equal(t, "+++ a.rulebook.ts (new file)\nexport default 1;\n", preview)
		require.NotContains(t, preview, "\x1b[")
	})

	t.Run("color enabled formats headings, bold, inline code, bullets, fenced code, and diffs", func(t *testing.T) {
		styled := ansiStyle{enabled: true}
		got := renderTerminalMarkdown(sample, styled)

		require.Contains(t, got, "\x1b[1;36mTop Heading\x1b[0m")
		require.Contains(t, got, "\x1b[1;36mSub Heading\x1b[0m")
		require.Contains(t, got, "\x1b[1mMinor Heading\x1b[0m")
		require.Contains(t, got, "\x1b[1mbold text\x1b[0m")
		require.Contains(t, got, "\x1b[3mitalic\x1b[0m")
		require.Contains(t, got, "\x1b[36minline_code\x1b[0m")
		require.Contains(t, got, "snake_case_name")
		require.Contains(t, got, "\x1b[36m• \x1b[0mFirst item")
		require.Contains(t, got, "\x1b[36m• \x1b[0mSecond item")
		require.Contains(t, got, "\x1b[36m1.\x1b[0m Numbered step")
		require.Contains(t, got, "\x1b[2m┌─ ts\x1b[0m")
		require.Contains(t, got, "\x1b[2m│ \x1b[0mconst a = **not_bold**;")
		require.Contains(t, got, "\x1b[2m│ \x1b[0mconst b = `not_inline`;")
		require.Contains(t, got, "\x1b[2m└───\x1b[0m")

		// Incremental streaming across arbitrary tiny chunks must match full render.
		var streamed bytes.Buffer
		mr := newMarkdownStreamRenderer(&streamed, styled)
		for i := 0; i < len(sample); i += 5 {
			end := i + 5
			if end > len(sample) {
				end = len(sample)
			}
			mr.Write(sample[i:end])
		}
		mr.Flush()
		require.Equal(t, got, streamed.String())

		diff := "--- a.ts (current)\n+++ a.ts (proposed)\n@@ -1,1 +1,1 @@\n-old\n+new\n ctx\n"
		coloredDiff := formatUnifiedDiff(diff, styled)
		require.Contains(t, coloredDiff, "\x1b[1m--- a.ts (current)\x1b[0m")
		require.Contains(t, coloredDiff, "\x1b[1m+++ a.ts (proposed)\x1b[0m")
		require.Contains(t, coloredDiff, "\x1b[36m@@ -1,1 +1,1 @@\x1b[0m")
		require.Contains(t, coloredDiff, "\x1b[31m-old\x1b[0m")
		require.Contains(t, coloredDiff, "\x1b[32m+new\x1b[0m")
		require.Contains(t, coloredDiff, " ctx\n")

		coloredPreview := formatNewFilePreview("a.rulebook.ts", "export default 1;\n", styled)
		require.Contains(t, coloredPreview, "\x1b[32m+++ a.rulebook.ts (new file)\x1b[0m")
		require.Contains(t, coloredPreview, "│")
	})
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *syncBuffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Len()
}

func TestCLISpinnerThreadSafetyAndNoOpWhenDisabled(t *testing.T) {
	t.Run("disabled spinner writes nothing", func(t *testing.T) {
		var buf syncBuffer
		sp := newCLISpinner(&buf, false, ansiStyle{enabled: false})
		sp.Start("Thinking...")
		sp.SetLabel("Still thinking...")
		time.Sleep(25 * time.Millisecond)
		sp.Stop()
		sp.Stop() // idempotent
		require.Equal(t, 0, buf.Len())
	})

	t.Run("enabled spinner handles concurrent updates and stops cleanly without races", func(t *testing.T) {
		var buf syncBuffer
		sp := newCLISpinner(&buf, true, ansiStyle{enabled: true})
		sp.interval = 10 * time.Millisecond

		sp.Start("Connecting...")
		var wg sync.WaitGroup
		for i := 0; i < 6; i++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for j := 0; j < 20; j++ {
					sp.SetLabel(fmt.Sprintf("Worker %d step %d\nwith newline", id, j))
					if j%7 == 0 {
						sp.Start(fmt.Sprintf("Restart %d-%d", id, j))
					}
					time.Sleep(time.Millisecond)
				}
			}(i)
		}
		wg.Wait()
		time.Sleep(35 * time.Millisecond)
		sp.Stop()
		sp.Stop() // idempotent

		snapshotLen := buf.Len()
		snapshot := buf.String()
		require.NotEmpty(t, snapshot)
		require.True(t, strings.HasSuffix(snapshot, "\r\x1b[2K"), "expected spinner stop to clear line, got %q", snapshot[max(0, len(snapshot)-20):])
		require.Contains(t, snapshot, "⠋")

		// Verify no stray frames are written after Stop() returns.
		time.Sleep(35 * time.Millisecond)
		require.Equal(t, snapshotLen, buf.Len(), "spinner must not write after Stop() returns")
	})
}

func TestAgentInteractiveThinkingAndHelpCommands(t *testing.T) {
	repo := t.TempDir()
	turnNum := 0
	var deleted []string
	sessNum := 0

	setup(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/sessions":
			sessNum++
			_ = json.NewEncoder(w).Encode(map[string]any{"id": fmt.Sprintf("sess-repl-%d", sessNum)})
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/proxy/api/harnest/sessions/"):
			deleted = append(deleted, strings.TrimPrefix(r.URL.Path, "/proxy/api/harnest/sessions/"))
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/responses":
			turnNum++
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: {\"type\":\"response.thinking.delta\",\"delta\":\"Turn %d line A\\nTurn %d line B\"}\n\n", turnNum, turnNum)
			ev := map[string]any{
				"type":       "response.completed",
				"status":     "completed",
				"outputText": fmt.Sprintf("Reply %d", turnNum),
				"output": []any{
					map[string]any{"type": "thinking", "thinking": fmt.Sprintf("Turn %d line A\nTurn %d line B", turnNum, turnNum)},
					map[string]any{"type": "thinking", "thinking": fmt.Sprintf("Turn %d second step", turnNum)},
					map[string]any{
						"type": "message",
						"role": "assistant",
						"content": []any{
							map[string]any{"type": "output_text", "text": fmt.Sprintf("Reply %d", turnNum)},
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

	input := strings.Join([]string{
		"/help",
		"/thoughts",
		"first question",
		"/thoughts",
		"/thinking",
		"second question",
		"/thinking",
		"/clear",
		"/thoughts",
		"/exit",
	}, "\n") + "\n"

	var out, errOut bytes.Buffer
	err := Run(context.Background(), []string{"agent", "--dir", repo, "--model", "test-model"}, strings.NewReader(input), &out, &errOut)
	require.NoError(t, err)
	require.Equal(t, []string{"sess-repl-1", "sess-repl-2"}, deleted)

	// Stdout has ONLY the two clean assistant replies.
	require.Equal(t, "Reply 1\nReply 2\n", out.String())

	stderrStr := errOut.String()
	// Startup banner card.
	require.Contains(t, stderrStr, "◆ Threadify Agent")
	require.Contains(t, stderrStr, "Model:")
	require.Contains(t, stderrStr, "test-model")
	require.Contains(t, stderrStr, "Thinking:")
	require.Contains(t, stderrStr, "hidden (/thoughts to expand, /thinking to stream)")
	require.Contains(t, stderrStr, "/thoughts")
	require.Contains(t, stderrStr, "/thinking")
	// /help output.
	require.Contains(t, stderrStr, "Interactive commands:")
	require.Contains(t, stderrStr, "Expand reasoning from the last turn")
	require.Contains(t, stderrStr, "Toggle live expanded reasoning")
	// /thoughts before first turn and after /clear reports no recorded reasoning.
	require.Equal(t, 2, strings.Count(stderrStr, "No reasoning recorded for the last turn."))
	// Turn 1 ran hidden (collapsed indicator before Reply 1), then /thoughts expanded both blocks!
	require.Contains(t, stderrStr, "▸ Thought (2 steps")
	require.Contains(t, stderrStr, "/thoughts to expand)")
	idxCollapsed := strings.Index(stderrStr, "▸ Thought (2 steps")
	idxExpanded1 := strings.Index(stderrStr, "💭 Thinking (1/2)")
	idxExpanded2 := strings.Index(stderrStr, "💭 Thinking (2/2)")
	require.Greater(t, idxCollapsed, 0)
	require.Greater(t, idxExpanded1, idxCollapsed, "Turn 1 thoughts must remain hidden until /thoughts is run")
	require.Greater(t, idxExpanded2, idxExpanded1)
	require.Contains(t, stderrStr, "│ Turn 1 line A")
	require.Contains(t, stderrStr, "│ Turn 1 line B")
	require.Contains(t, stderrStr, "│ Turn 1 second step")
	// Turn 2 ran in expanded mode directly.
	require.Contains(t, stderrStr, "│ Turn 2 line A")
	require.Contains(t, stderrStr, "│ Turn 2 line B")
	require.Contains(t, stderrStr, "│ Turn 2 second step")
	// Toggle feedback lines.
	require.Contains(t, stderrStr, "Thinking display: expanded")
	require.Contains(t, stderrStr, "Thinking display: hidden (use /thoughts to expand)")
	// Non-TTY output has zero ANSI escape sequences.
	require.NotContains(t, out.String(), "\x1b[")
	require.NotContains(t, stderrStr, "\x1b[")
}

func TestAgentColorEnvAndTerminalDetection(t *testing.T) {
	require.False(t, isTerminal(nil))
	require.False(t, isTerminal(&bytes.Buffer{}))

	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	require.True(t, colorEnvAllowed())

	t.Setenv("NO_COLOR", "1")
	require.False(t, colorEnvAllowed())

	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "dumb")
	require.False(t, colorEnvAllowed())
}

func TestAgentPostServerToolTextIsNotDuplicatedAsPlan(t *testing.T) {
	repo := t.TempDir()
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/sessions":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "sess-post-tool"})
		case r.Method == http.MethodDelete && r.URL.Path == "/proxy/api/harnest/sessions/sess-post-tool":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/proxy/api/harnest/responses":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"type\":\"response.text.delta\",\"delta\":\"Checking skills first.\"}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"response.tool_call\",\"id\":\"tc-1\",\"name\":\"load_skill\"}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"response.tool_result\",\"callId\":\"tc-1\",\"name\":\"load_skill\",\"output\":{\"ok\":true}}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"response.text.delta\",\"delta\":\"Final answer after tool.\"}\n\n")
			completed := map[string]any{
				"type":       "response.completed",
				"status":     "completed",
				"outputText": "Checking skills first.Final answer after tool.",
				"output": []any{
					map[string]any{"type": "message", "role": "assistant", "agent": "threadify_agent", "content": []any{map[string]any{"type": "output_text", "text": "Checking skills first."}}},
					map[string]any{"type": "tool_call", "id": "tc-1", "name": "load_skill"},
					map[string]any{"type": "tool_result", "callId": "tc-1", "name": "load_skill", "output": map[string]any{"ok": true}},
					map[string]any{"type": "message", "role": "assistant", "agent": "threadify_agent", "content": []any{map[string]any{"type": "output_text", "text": "Final answer after tool."}}},
				},
			}
			b, _ := json.Marshal(completed)
			fmt.Fprintf(w, "data: %s\n\n", b)
		default:
			http.NotFound(w, r)
		}
	})

	var out, errOut bytes.Buffer
	err := Run(context.Background(), []string{"agent", "--dir", repo, "--once", "How does OTel work?"}, strings.NewReader(""), &out, &errOut)
	require.NoError(t, err)
	require.Equal(t, "Final answer after tool.\n", out.String())
	require.Contains(t, errOut.String(), "◦ Checking skills first.")
	require.Contains(t, errOut.String(), "✓ load_skill")
	require.NotContains(t, errOut.String(), "Final answer after tool.")
}
