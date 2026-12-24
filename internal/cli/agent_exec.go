package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	maxRunCommandLen         = 2000
	defaultRunCommandTimeout = 60
	minRunCommandTimeout     = 5
	maxRunCommandTimeout     = 300
	maxRunCommandOutputBytes = maxReadBytes
)

type cappedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.limit <= 0 {
		c.truncated = true
		return len(p), nil
	}
	remaining := c.limit - c.buf.Len()
	if remaining <= 0 {
		c.truncated = true
		return len(p), nil
	}
	if len(p) > remaining {
		_, _ = c.buf.Write(p[:remaining])
		c.truncated = true
		return len(p), nil
	}
	_, _ = c.buf.Write(p)
	return len(p), nil
}

func validateRunCommand(raw string) (string, error) {
	cmd := strings.TrimSpace(raw)
	if cmd == "" {
		return "", errors.New("command is required")
	}
	if len(cmd) > maxRunCommandLen {
		return "", fmt.Errorf("command exceeds maximum length (%d chars)", maxRunCommandLen)
	}
	if strings.ContainsRune(cmd, '\x00') {
		return "", errors.New("command must not contain NUL bytes")
	}
	return cmd, nil
}

func checkDuplicatedCwdPrefix(command, absDir, relDir string) error {
	if relDir == "" || relDir == "." {
		return nil
	}
	if info, err := os.Stat(filepath.Join(absDir, filepath.FromSlash(relDir))); err == nil && info.IsDir() {
		return nil
	}
	prefix := relDir + "/"
	dotPrefix := "./" + prefix
	for _, tok := range strings.Fields(command) {
		clean := strings.Trim(tok, `"'()`)
		if eq := strings.IndexByte(clean, '='); eq >= 0 && strings.HasPrefix(clean, "-") {
			clean = strings.Trim(clean[eq+1:], `"'`)
		}
		if strings.HasPrefix(clean, prefix) || strings.HasPrefix(clean, dotPrefix) {
			return fmt.Errorf("command references %q while cwd is already %q; use paths relative to %q or set cwd to \".\"", prefix, relDir, relDir)
		}
	}
	return nil
}

func (s *repoSandbox) resolveRunCommandCwd(raw string) (absDir, relDir string, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "." {
		return s.repoRoot, ".", nil
	}
	if isMountedReadOnlyPath(trimmed) {
		return "", "", fmt.Errorf("cwd %q cannot point to a mounted read-only path", raw)
	}
	if hasParentSegment(trimmed) {
		return "", "", fmt.Errorf("cwd %q must stay inside the repository root", raw)
	}
	absPath, relSlash, err := resolvePathWithinRoot(s.repoRoot, trimmed, s.repoRoot)
	if err != nil {
		return "", "", fmt.Errorf("cwd %q must stay inside the repository root: %w", raw, err)
	}
	if hasSkippedDirSegment(relSlash) {
		return "", "", fmt.Errorf("cwd %q cannot point inside a restricted directory", raw)
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return "", "", fmt.Errorf("cwd %q: %w", raw, err)
	}
	if !info.IsDir() {
		return "", "", fmt.Errorf("cwd %q is not a directory", raw)
	}
	if relSlash == "" {
		relSlash = "."
	}
	return absPath, relSlash, nil
}

func (s *repoSandbox) confirmRunCommand(ctx context.Context, command, relDir, reason string) (bool, error) {
	w := s.out
	if s.jsonOut {
		w = s.stderr
	}
	if w != nil {
		_, _ = fmt.Fprintf(w, "\nProposed command: %s\nDirectory:        %s\n", command, relDir)
		if reason != "" {
			_, _ = fmt.Fprintf(w, "Reason:           %s\n", reason)
		}
		_, _ = fmt.Fprint(w, "Run this command? [y/N]: ")
	}
	ans, err := s.readQuestionAnswer(ctx)
	if err != nil {
		return false, err
	}
	lower := strings.ToLower(strings.TrimSpace(ans))
	return lower == "y" || lower == "yes", nil
}

func buildShellCommand(ctx context.Context, command string) *exec.Cmd {
	if runtime.GOOS == "windows" {
		return exec.CommandContext(ctx, "cmd", "/C", command)
	}
	return exec.CommandContext(ctx, "sh", "-c", command)
}

func commandExitCode(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}

func (s *repoSandbox) redactKeyValue() string {
	if s.client == nil {
		return ""
	}
	return s.client.key
}

func executeRepoCommand(ctx context.Context, command, absDir, relDir string, timeout time.Duration, secretKey string) (map[string]any, bool) {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := buildShellCommand(runCtx, command)
	cmd.Dir = absDir
	stdoutBuf := &cappedBuffer{limit: maxRunCommandOutputBytes}
	stderrBuf := &cappedBuffer{limit: maxRunCommandOutputBytes}
	cmd.Stdout = stdoutBuf
	cmd.Stderr = stderrBuf

	err := cmd.Run()
	timedOut := errors.Is(runCtx.Err(), context.DeadlineExceeded)
	exitCode := commandExitCode(err)
	ok := err == nil && !timedOut

	res := map[string]any{
		"ok":        ok,
		"ran":       true,
		"cwd":       relDir,
		"exit_code": exitCode,
		"timed_out": timedOut,
		"stdout":    redact(stdoutBuf.buf.String(), secretKey),
		"stderr":    redact(stderrBuf.buf.String(), secretKey),
		"truncated": stdoutBuf.truncated || stderrBuf.truncated,
	}
	if timedOut {
		res["error"] = fmt.Sprintf("command timed out after %s", timeout)
	} else if err != nil && exitCode < 0 {
		res["error"] = redact(err.Error(), secretKey)
	}
	return res, ok
}

func (s *repoSandbox) checkRunCommandMode(ui *agentUI) map[string]any {
	if s.readOnly {
		ui.PrintLocalTool("run", "disabled in --read-only mode", false)
		return map[string]any{
			"ok":    false,
			"ran":   false,
			"error": "repo_run_command is disabled in --read-only mode",
		}
	}
	if s.autoApprove {
		ui.PrintLocalTool("run", "disabled in --auto mode", false)
		return map[string]any{
			"ok":    false,
			"ran":   false,
			"error": "repo_run_command is disabled in --auto mode; report the command for the user to run instead",
		}
	}
	if s.jsonOut {
		ui.PrintLocalTool("run", "requires interactive approval", false)
		return map[string]any{
			"ok":    false,
			"ran":   false,
			"error": "repo_run_command requires interactive confirmation and is unavailable in --json mode",
		}
	}
	return nil
}

func (s *repoSandbox) toolRunCommand(ctx context.Context, args map[string]any) map[string]any {
	ui := s.activeUI()
	if blocked := s.checkRunCommandMode(ui); blocked != nil {
		return blocked
	}
	command, err := validateRunCommand(argString(args, "command"))
	if err != nil {
		ui.PrintLocalTool("run", err.Error(), false)
		return map[string]any{"ok": false, "ran": false, "error": err.Error()}
	}
	absDir, relDir, err := s.resolveRunCommandCwd(argString(args, "cwd"))
	if err != nil {
		ui.PrintLocalTool("run", truncateRunes(err.Error(), 60), false)
		return map[string]any{"ok": false, "ran": false, "error": err.Error()}
	}
	if err := checkDuplicatedCwdPrefix(command, absDir, relDir); err != nil {
		ui.PrintLocalTool("run", truncateRunes(err.Error(), 60), false)
		return map[string]any{"ok": false, "ran": false, "cwd": relDir, "error": err.Error()}
	}
	reason := strings.TrimSpace(argString(args, "reason"))
	timeoutSecs := argIntClamped(args, "timeout_seconds", defaultRunCommandTimeout, minRunCommandTimeout, maxRunCommandTimeout)

	approved, err := s.confirmRunCommand(ctx, command, relDir, reason)
	if err != nil {
		ui.PrintLocalTool("run", truncateRunes(err.Error(), 60), false)
		return map[string]any{"ok": false, "ran": false, "error": err.Error()}
	}
	if !approved {
		ui.PrintLocalTool("run", fmt.Sprintf("%q (declined)", truncateRunes(command, 44)), false)
		return map[string]any{"ok": false, "ran": false, "declined": true, "error": "user declined to run command"}
	}

	ui.StartSpinner("Running " + truncateRunes(command, 40) + "...")
	res, ok := executeRepoCommand(ctx, command, absDir, relDir, time.Duration(timeoutSecs)*time.Second, s.redactKeyValue())
	ui.StopSpinner()

	detail := fmt.Sprintf("%q (exit %d)", truncateRunes(command, 44), res["exit_code"])
	if relDir != "." {
		detail = fmt.Sprintf("%q in %s (exit %d)", truncateRunes(command, 36), filepath.ToSlash(relDir), res["exit_code"])
	}
	ui.PrintLocalTool("run", detail, ok)
	return res
}
