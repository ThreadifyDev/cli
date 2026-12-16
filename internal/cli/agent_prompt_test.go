package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"golang.org/x/term"
)

func newTestTTYEditor(input string, cols int) (*ttyLineEditor, *bytes.Buffer, *int, *int) {
	var out bytes.Buffer
	rawCalls := 0
	restoreCalls := 0
	ed := newTTYLineEditorWithHooks(
		0,
		strings.NewReader(input),
		&out,
		func(int) (*term.State, error) {
			rawCalls++
			return &term.State{}, nil
		},
		func(int, *term.State) error {
			restoreCalls++
			return nil
		},
		func(int) (int, int, error) {
			return cols, 24, nil
		},
	)
	return ed, &out, &rawCalls, &restoreCalls
}

func TestTTYPromptUpDownHistoryAndDraftPreservation(t *testing.T) {
	history := []string{"first prompt", "second prompt", "third prompt"}
	// Type draft "dr", press Up twice ("second prompt"), press Up again ("first prompt"),
	// press Up at top (clamped), press Down three times (back to draft "dr"), append "aft", Enter.
	seq := "dr" +
		"\x1b[A\x1b[A\x1b[A\x1b[A" +
		"\x1b[B\x1b[B\x1b[B" +
		"aft\r"
	ed, _, rawCalls, restoreCalls := newTestTTYEditor(seq, 80)
	defer ed.Close()

	got, err := ed.ReadPrompt(context.Background(), "› ", 2, history)
	if err != nil {
		t.Fatalf("ReadPrompt returned error: %v", err)
	}
	if got != "draft" {
		t.Fatalf("got %q, want %q", got, "draft")
	}
	if *rawCalls != 1 || *restoreCalls != 1 {
		t.Fatalf("raw=%d restore=%d, want 1/1", *rawCalls, *restoreCalls)
	}
}

func TestTTYPromptRecallAndEditDoesNotMutateHistory(t *testing.T) {
	history := []string{"check rulebooks", "fix profile"}
	// Press Up (SS3 sequence ESC O A -> "fix profile"), Ctrl+W deletes "profile", type "rules", Enter.
	ed, _, _, _ := newTestTTYEditor("\x1bOA\x17rules\r", 80)
	defer ed.Close()

	got, err := ed.ReadPrompt(context.Background(), "› ", 2, history)
	if err != nil {
		t.Fatalf("ReadPrompt returned error: %v", err)
	}
	if got != "fix rules" {
		t.Fatalf("got %q, want %q", got, "fix rules")
	}
	if history[1] != "fix profile" {
		t.Fatalf("history mutated to %q", history[1])
	}
}

func TestTTYPromptCtrlPNAndInlineEditing(t *testing.T) {
	history := []string{"hello world"}
	// Ctrl+P recalls "hello world", Ctrl+A moves to start, Right x5, Delete removes space,
	// insert "-", Ctrl+E moves to end, "!", Enter.
	seq := "\x10\x01\x1b[C\x1b[C\x1b[C\x1b[C\x1b[C\x1b[3~-\x05!\r"
	ed, _, _, _ := newTestTTYEditor(seq, 80)
	defer ed.Close()

	got, err := ed.ReadPrompt(context.Background(), "› ", 2, history)
	if err != nil {
		t.Fatalf("ReadPrompt returned error: %v", err)
	}
	if got != "hello-world!" {
		t.Fatalf("got %q, want %q", got, "hello-world!")
	}
}

func TestTTYPromptWordNavKillAndUTF8(t *testing.T) {
	// Type "café 🚀 test", backspace x4 ("test"), delete word ("🚀 "), insert "bar",
	// word left (Option+Left: ESC b), Ctrl+U kills prefix "café ", Enter.
	seq := "café 🚀 test\x7f\x7f\x7f\x7f\x17bar\x1bb\x15\r"
	ed, _, _, _ := newTestTTYEditor(seq, 80)
	defer ed.Close()

	got, err := ed.ReadPrompt(context.Background(), "› ", 2, nil)
	if err != nil {
		t.Fatalf("ReadPrompt returned error: %v", err)
	}
	if got != "bar" {
		t.Fatalf("got %q, want %q", got, "bar")
	}
}

func TestTTYPromptCtrlCClearsDraftAndExitsOnEmpty(t *testing.T) {
	// Type "oops", Ctrl+C clears line, then Ctrl+C on empty line exits with io.EOF.
	ed, out, rawCalls, restoreCalls := newTestTTYEditor("oops\x03\x03", 80)
	defer ed.Close()

	got, err := ed.ReadPrompt(context.Background(), "› ", 2, nil)
	if !errors.Is(err, io.EOF) {
		t.Fatalf("got err=%v, want io.EOF", err)
	}
	if got != "" {
		t.Fatalf("got %q, want empty", got)
	}
	if !strings.Contains(out.String(), "^C\r\n") {
		t.Fatalf("expected ^C marker in output, got %q", out.String())
	}
	if *rawCalls != 1 || *restoreCalls != 1 {
		t.Fatalf("raw=%d restore=%d, want 1/1", *rawCalls, *restoreCalls)
	}
}

func TestTTYPromptCtrlDForwardDeletesAndEOFsOnEmpty(t *testing.T) {
	// "ab", Home, Ctrl+D deletes 'a' -> "b", Enter.
	ed, _, _, _ := newTestTTYEditor("ab\x01\x04\r\x04", 80)
	defer ed.Close()

	got, err := ed.ReadPrompt(context.Background(), "› ", 2, nil)
	if err != nil {
		t.Fatalf("first ReadPrompt: %v", err)
	}
	if got != "b" {
		t.Fatalf("got %q, want %q", got, "b")
	}

	got2, err := ed.ReadPrompt(context.Background(), "› ", 2, nil)
	if !errors.Is(err, io.EOF) || got2 != "" {
		t.Fatalf("second ReadPrompt: got (%q, %v), want (\"\", io.EOF)", got2, err)
	}
}

func TestTTYPromptIgnoresUnknownCSIAndHandlesCRLF(t *testing.T) {
	// PageUp (ESC [ 5 ~), "ok", CRLF, then second prompt "next\r".
	ed, _, _, _ := newTestTTYEditor("\x1b[5~ok\r\nnext\r", 80)
	defer ed.Close()

	first, err := ed.ReadPrompt(context.Background(), "› ", 2, nil)
	if err != nil || first != "ok" {
		t.Fatalf("first = (%q, %v), want (\"ok\", nil)", first, err)
	}
	second, err := ed.ReadPrompt(context.Background(), "› ", 2, []string{first})
	if err != nil || second != "next" {
		t.Fatalf("second = (%q, %v), want (\"next\", nil)", second, err)
	}
}

func TestTTYPromptWrappedCursorMovesToEndOnEnter(t *testing.T) {
	// cols=10, promptWidth=2, 18 chars -> total 20 cols -> 2 rows (endRow=1).
	// Home moves cursor to row 0; Enter should move down 1 row (\x1b[1B) before \r\n.
	ed, out, _, _ := newTestTTYEditor("123456789012345678\x01\r", 10)
	defer ed.Close()

	got, err := ed.ReadPrompt(context.Background(), "› ", 2, nil)
	if err != nil || got != "123456789012345678" {
		t.Fatalf("got (%q, %v)", got, err)
	}
	if !strings.HasSuffix(out.String(), "\x1b[1B\r\n") {
		t.Fatalf("expected cursor to move down to end row before newline, got %q", out.String())
	}
}

func TestTTYPromptSharesPumpWithCookedReadLine(t *testing.T) {
	// First prompt in raw mode ("fix bug\r"), then approval answer via ReadLine ("y\n"),
	// then second prompt recalling history via Up arrow ("\x1b[A\r").
	ed, _, rawCalls, restoreCalls := newTestTTYEditor("fix bug\ry\n\x1b[A\r", 80)
	defer ed.Close()

	first, err := ed.ReadPrompt(context.Background(), "› ", 2, nil)
	if err != nil || first != "fix bug" {
		t.Fatalf("first = (%q, %v), want (\"fix bug\", nil)", first, err)
	}
	approval, err := ed.ReadLine(context.Background())
	if err != nil || approval != "y\n" {
		t.Fatalf("approval = (%q, %v), want (\"y\\n\", nil)", approval, err)
	}
	second, err := ed.ReadPrompt(context.Background(), "› ", 2, []string{first})
	if err != nil || second != "fix bug" {
		t.Fatalf("second = (%q, %v), want (\"fix bug\", nil)", second, err)
	}
	if *rawCalls != 2 || *restoreCalls != 2 {
		t.Fatalf("raw=%d restore=%d, want 2/2 (ReadLine must not enter raw mode)", *rawCalls, *restoreCalls)
	}
}

func TestTTYPromptContextCancelRestoresTerminal(t *testing.T) {
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()

	var out bytes.Buffer
	rawEntered := make(chan struct{})
	restored := false
	ed := newTTYLineEditorWithHooks(
		0,
		pr,
		&out,
		func(int) (*term.State, error) {
			close(rawEntered)
			return &term.State{}, nil
		},
		func(int, *term.State) error { restored = true; return nil },
		func(int) (int, int, error) { return 80, 24, nil },
	)
	defer ed.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Pre-canceled context returns immediately before entering raw mode.
	if _, err := ed.ReadPrompt(ctx, "› ", 2, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled got %v, want context.Canceled", err)
	}

	ctx2, cancel2 := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := ed.ReadPrompt(ctx2, "› ", 2, nil)
		done <- err
	}()
	<-rawEntered
	cancel2()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled mid-read got %v, want context.Canceled", err)
	}
	if !restored {
		t.Fatalf("expected terminal state to be restored on cancellation")
	}
}

func TestAgentREPLRecordHistoryDeduplicatesAndSkipsExit(t *testing.T) {
	r := &agentREPL{}
	r.recordHistory("   ")
	r.recordHistory("first")
	r.recordHistory("first")
	r.recordHistory("second")
	r.recordHistory("/exit")
	r.recordHistory("/quit")
	r.recordHistory("first")

	want := []string{"first", "second", "first"}
	if len(r.history) != len(want) {
		t.Fatalf("history = %v, want %v", r.history, want)
	}
	for i := range want {
		if r.history[i] != want[i] {
			t.Fatalf("history[%d] = %q, want %q", i, r.history[i], want[i])
		}
	}
}
