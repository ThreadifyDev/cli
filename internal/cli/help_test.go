package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestSubcommandHelpShowsScopedUsage(t *testing.T) {
	var out, errOut bytes.Buffer
	if err := Run(context.Background(), []string{"skills", "--help"}, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatalf("skills --help failed: %v", err)
	}
	if !strings.Contains(out.String(), "threadify skills install") || strings.Contains(out.String(), "ingestion-rules") {
		t.Fatalf("expected scoped skills help, got:\n%s", out.String())
	}

	out.Reset()
	errOut.Reset()
	if err := Run(context.Background(), []string{"skills", "install", "--help"}, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatalf("skills install --help failed: %v", err)
	}
	got := errOut.String()
	for _, want := range []string{"Usage: threadify skills install", "--agent", "--project", "--force"} {
		if !strings.Contains(got, want) {
			t.Fatalf("expected %q in skills install --help, got:\n%s", want, got)
		}
	}
	if strings.Contains(got, "--api-url") || strings.Contains(got, "ingestion-rules") {
		t.Fatalf("skills install --help should not list unrelated flags/commands, got:\n%s", got)
	}

	out.Reset()
	errOut.Reset()
	if err := Run(context.Background(), []string{"help"}, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatalf("help failed: %v", err)
	}
	topHelp := out.String()
	for _, want := range []string{"Usage", "rule ", "job ", "profile ", "profiles ", "threads ", "threadify help all"} {
		if !strings.Contains(topHelp, want) {
			t.Fatalf("expected %q in top-level overview, got:\n%s", want, topHelp)
		}
	}
	for _, line := range strings.Split(topHelp, "\n") {
		if len(line) > 80 {
			t.Fatalf("top-level overview should fit 80 columns, got %d: %q", len(line), line)
		}
	}

	out.Reset()
	errOut.Reset()
	t.Setenv("COLUMNS", "100")
	if err := Run(context.Background(), []string{"help", "all"}, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatalf("help all failed: %v", err)
	}
	allHelp := out.String()
	if strings.Contains(allHelp, "profile-types") {
		t.Fatalf("help all must not mention removed profile-types command, got:\n%s", allHelp)
	}
	for _, want := range []string{
		"threadify agent", "--doc PATH", "--auto",
		"threadify rule summary", "--mock-decisions", "--redecide",
		"threadify profile init", "threadify profile sync", "threadify profiles create", "threadify profiles list",
		"threadify job init", "threadify job setup", "threadify job sync", "threadify job graph",
		"THREADIFY_API_KEY",
	} {
		if !strings.Contains(allHelp, want) {
			t.Fatalf("expected %q in help all, got:\n%s", want, allHelp)
		}
	}
	for _, line := range strings.Split(allHelp, "\n") {
		if len(line) > 100 {
			t.Fatalf("help all should wrap to COLUMNS=100, got %d: %q", len(line), line)
		}
	}

	out.Reset()
	if err := Run(context.Background(), []string{"help", "threads"}, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatalf("help threads failed: %v", err)
	}
	if got := out.String(); !strings.Contains(got, "threadify threads delete") || strings.Contains(got, "threadify job init") {
		t.Fatalf("help threads should list only threads commands, got:\n%s", got)
	}

	out.Reset()
	if err := Run(context.Background(), []string{"help", "job"}, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatalf("help job failed: %v", err)
	}
	if got := out.String(); !strings.Contains(got, "threadify job setup") || !strings.Contains(got, "threadify job test") || !strings.Contains(got, "--input JSON") {
		t.Fatalf("help job should show job commands, got:\n%s", got)
	}

	if err := Run(context.Background(), []string{"help", "nope"}, strings.NewReader(""), &out, &errOut); err == nil {
		t.Fatalf("help for an unknown command should fail")
	}
}

func TestWrapUsageLineKeepsGroupsTogether(t *testing.T) {
	line := "  threadify rule test <file> [--rulebook NAME] [--fail-on new-violations>0 | deprecated-imports] [--json]"
	got := wrapUsageLine(line, 80)
	for _, l := range strings.Split(got, "\n") {
		if len(l) > 80 && !strings.Contains(l, "[--fail-on") {
			t.Fatalf("line exceeds width: %q", l)
		}
	}
	if !strings.Contains(got, "[--fail-on new-violations>0 | deprecated-imports]") {
		t.Fatalf("bracketed group was split:\n%s", got)
	}
	if strings.Join(strings.Fields(got), " ") != strings.Join(strings.Fields(line), " ") {
		t.Fatalf("wrapping changed the content:\n%s", got)
	}
}
