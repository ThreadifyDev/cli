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
	if !strings.Contains(out.String(), "Threadify skills commands") || strings.Contains(out.String(), "ingestion-rules") {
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
	if strings.Contains(topHelp, "profile-types") {
		t.Fatalf("top-level help must not mention removed profile-types command, got:\n%s", topHelp)
	}
	for _, want := range []string{"threadify profile init", "threadify profile sync", "threadify profiles create", "threadify profiles list", "threadify workflow init", "threadify workflow sync", "threadify workflow graph"} {
		if !strings.Contains(topHelp, want) {
			t.Fatalf("expected %q in top-level help, got:\n%s", want, topHelp)
		}
	}
}
