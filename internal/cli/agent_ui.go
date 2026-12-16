package cli

import (
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	defaultSpinnerInterval = 80 * time.Millisecond
	maxSpinnerLabelRunes   = 72
)

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// isTerminal reports whether w is an interactive terminal character device.
func isTerminal(w io.Writer) bool {
	if w == nil {
		return false
	}
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}

func colorEnvAllowed() bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("TERM")), "dumb") {
		return false
	}
	return true
}

// ansiStyle applies SGR escape sequences when enabled, or returns text verbatim.
type ansiStyle struct {
	enabled bool
}

func (a ansiStyle) wrap(code, s string) string {
	if !a.enabled || s == "" {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

func (a ansiStyle) bold(s string) string       { return a.wrap("1", s) }
func (a ansiStyle) dim(s string) string        { return a.wrap("2", s) }
func (a ansiStyle) italic(s string) string     { return a.wrap("3", s) }
func (a ansiStyle) red(s string) string        { return a.wrap("31", s) }
func (a ansiStyle) green(s string) string      { return a.wrap("32", s) }
func (a ansiStyle) yellow(s string) string     { return a.wrap("33", s) }
func (a ansiStyle) cyan(s string) string       { return a.wrap("36", s) }
func (a ansiStyle) gray(s string) string       { return a.wrap("90", s) }
func (a ansiStyle) boldCyan(s string) string   { return a.wrap("1;36", s) }
func (a ansiStyle) boldYellow(s string) string { return a.wrap("1;33", s) }
func (a ansiStyle) boldGreen(s string) string  { return a.wrap("1;32", s) }
func (a ansiStyle) boldRed(s string) string    { return a.wrap("1;31", s) }
func (a ansiStyle) dimItalic(s string) string  { return a.wrap("2;3", s) }

func formatElapsed(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d < time.Minute {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	mins := int(d / time.Minute)
	secs := int((d % time.Minute) / time.Second)
	return fmt.Sprintf("%dm%02ds", mins, secs)
}

func cleanSpinnerLabel(label string) string {
	fields := strings.Fields(label)
	if len(fields) == 0 {
		return "Working..."
	}
	return truncateRunes(strings.Join(fields, " "), maxSpinnerLabelRunes)
}

// cliSpinner renders an animated single-line braille spinner with live elapsed
// duration. It is a complete no-op when disabled (non-TTY or --json).
//
// Locking order is strictly opMu -> mu; the background goroutine only acquires
// mu so Stop() waiting on doneCh can never deadlock.
type cliSpinner struct {
	opMu     sync.Mutex
	mu       sync.Mutex
	w        io.Writer
	enabled  bool
	style    ansiStyle
	interval time.Duration

	running   bool
	label     string
	startTime time.Time
	stopCh    chan struct{}
	doneCh    chan struct{}
}

func newCLISpinner(w io.Writer, enabled bool, style ansiStyle) *cliSpinner {
	return &cliSpinner{
		w:        w,
		enabled:  enabled && w != nil,
		style:    style,
		interval: defaultSpinnerInterval,
	}
}

func (s *cliSpinner) Start(label string) {
	if s == nil || !s.enabled {
		return
	}
	clean := cleanSpinnerLabel(label)
	s.opMu.Lock()
	defer s.opMu.Unlock()

	if s.running {
		s.mu.Lock()
		s.label = clean
		s.mu.Unlock()
		return
	}

	s.mu.Lock()
	s.label = clean
	s.startTime = time.Now()
	s.renderLocked(0)
	s.mu.Unlock()

	stopCh := make(chan struct{})
	doneCh := make(chan struct{})
	s.stopCh = stopCh
	s.doneCh = doneCh
	s.running = true

	interval := s.interval
	if interval <= 0 {
		interval = defaultSpinnerInterval
	}

	go s.runLoop(stopCh, doneCh, interval)
}

func (s *cliSpinner) clearLineLocked() {
	if s.w != nil {
		_, _ = io.WriteString(s.w, "\r\x1b[2K")
	}
}

func (s *cliSpinner) runLoop(stopCh, doneCh chan struct{}, interval time.Duration) {
	defer close(doneCh)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	frameIdx := 1
	for {
		select {
		case <-stopCh:
			s.mu.Lock()
			s.clearLineLocked()
			s.mu.Unlock()
			return
		case <-ticker.C:
			if !s.tickFrame(stopCh, frameIdx) {
				return
			}
			frameIdx = (frameIdx + 1) % len(spinnerFrames)
		}
	}
}

func (s *cliSpinner) tickFrame(stopCh <-chan struct{}, frameIdx int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-stopCh:
		s.clearLineLocked()
		return false
	default:
	}
	s.renderLocked(frameIdx)
	return true
}

func (s *cliSpinner) SetLabel(label string) {
	if s == nil || !s.enabled {
		return
	}
	clean := cleanSpinnerLabel(label)
	s.mu.Lock()
	s.label = clean
	s.mu.Unlock()
}

func (s *cliSpinner) Stop() {
	if s == nil || !s.enabled {
		return
	}
	s.opMu.Lock()
	defer s.opMu.Unlock()

	if !s.running {
		return
	}
	close(s.stopCh)
	<-s.doneCh
	s.running = false
	s.stopCh = nil
	s.doneCh = nil
}

func (s *cliSpinner) renderLocked(frameIdx int) {
	if s.w == nil {
		return
	}
	frame := spinnerFrames[frameIdx%len(spinnerFrames)]
	elapsed := formatElapsed(time.Since(s.startTime))
	line := fmt.Sprintf("\r\x1b[2K%s %s %s", s.style.cyan(frame), s.label, s.style.dim("("+elapsed+")"))
	_, _ = io.WriteString(s.w, line)
}

// agentUI coordinates all terminal presentation for `threadify agent`:
// startup banner, live spinner, distinct channels for thinking, pre-tool
// planning, tool activity, final assistant messages, and interactive prompts.
type agentUI struct {
	out          io.Writer
	stderr       io.Writer
	outTTY       bool
	stderrTTY    bool
	outStyle     ansiStyle
	errStyle     ansiStyle
	jsonOut      bool
	onceMode     bool
	showThinking bool
	spinner      *cliSpinner
}

func newAgentUI(out, stderr io.Writer, jsonOut, showThinking bool) *agentUI {
	outTTY := isTerminal(out)
	stderrTTY := isTerminal(stderr)
	envColor := !jsonOut && colorEnvAllowed()
	outStyle := ansiStyle{enabled: outTTY && envColor}
	errStyle := ansiStyle{enabled: stderrTTY && envColor}
	return &agentUI{
		out:          out,
		stderr:       stderr,
		outTTY:       outTTY,
		stderrTTY:    stderrTTY,
		outStyle:     outStyle,
		errStyle:     errStyle,
		jsonOut:      jsonOut,
		showThinking: showThinking,
		spinner:      newCLISpinner(stderr, stderrTTY && !jsonOut, errStyle),
	}
}

func (u *agentUI) StartSpinner(label string) {
	if u == nil || u.jsonOut {
		return
	}
	u.spinner.Start(label)
}

func (u *agentUI) UpdateSpinner(label string) {
	if u == nil || u.jsonOut {
		return
	}
	u.spinner.SetLabel(label)
}

func (u *agentUI) StopSpinner() {
	if u == nil {
		return
	}
	u.spinner.Stop()
}

func (u *agentUI) PrintBanner(repoRoot, rulebooksRel, model string, skills []string, extraDocs ...[]string) {
	if u == nil || u.jsonOut || u.stderr == nil {
		return
	}
	var docs []string
	if len(extraDocs) > 0 {
		docs = extraDocs[0]
	}
	u.StopSpinner()
	rbLabel := rulebooksRel
	if rbLabel == "" {
		rbLabel = "."
	}
	thinkingMode := "hidden (/thoughts to expand, /thinking to stream)"
	if u.showThinking {
		thinkingMode = "expanded (/thinking to hide)"
	}

	bar := u.errStyle.gray("│")
	fmt.Fprintf(u.stderr, "%s %s %s\n",
		u.errStyle.gray("╭─"),
		u.errStyle.boldCyan("◆ Threadify Agent"),
		u.errStyle.gray(strings.Repeat("─", 40)),
	)
	fmt.Fprintf(u.stderr, "%s %s %s\n", bar, u.errStyle.dim("Repo:     "), repoRoot)
	fmt.Fprintf(u.stderr, "%s %s %s\n", bar, u.errStyle.dim("Rulebooks:"), rbLabel)
	if len(skills) > 0 {
		fmt.Fprintf(u.stderr, "%s %s %s\n", bar, u.errStyle.dim("Skills:   "), strings.Join(skills, ", "))
	}
	if len(docs) > 0 {
		fmt.Fprintf(u.stderr, "%s %s %s\n", bar, u.errStyle.dim("Docs:     "), strings.Join(docs, ", "))
	}
	if model != "" {
		fmt.Fprintf(u.stderr, "%s %s %s\n", bar, u.errStyle.dim("Model:    "), model)
	}
	fmt.Fprintf(u.stderr, "%s %s %s\n", bar, u.errStyle.dim("Thinking: "), thinkingMode)
	fmt.Fprintf(u.stderr, "%s\n", u.errStyle.gray("╰"+strings.Repeat("─", 60)))
	fmt.Fprintf(u.stderr, "  %s\n", u.errStyle.dim("Repo snippets are sent only to your configured Engine AI; session data is cleared on exit."))
	fmt.Fprintf(u.stderr, "  %s\n", u.errStyle.dim("Commands: /thoughts  /thinking  /changes  /clear  /help  /exit"))
}

func (u *agentUI) PrintPrompt() {
	if u == nil || u.jsonOut || u.stderr == nil {
		return
	}
	u.StopSpinner()
	if u.stderrTTY {
		fmt.Fprintf(u.stderr, "\n%s ", u.errStyle.boldCyan("›"))
		return
	}
	fmt.Fprint(u.stderr, "\n> ")
}

func (u *agentUI) PrintHelp() {
	if u == nil || u.jsonOut || u.stderr == nil {
		return
	}
	u.StopSpinner()
	mode := "hidden"
	if u.showThinking {
		mode = "expanded"
	}
	fmt.Fprintf(u.stderr, "\n%s\n", u.errStyle.bold("Interactive commands:"))
	fmt.Fprintf(u.stderr, "  %s  %s\n", u.errStyle.cyan("/thoughts   "), u.errStyle.dim("Expand reasoning from the last turn"))
	fmt.Fprintf(u.stderr, "  %s  %s\n", u.errStyle.cyan("/thinking   "), u.errStyle.dim("Toggle live expanded reasoning (currently: "+mode+")"))
	fmt.Fprintf(u.stderr, "  %s  %s\n", u.errStyle.cyan("/changes    "), u.errStyle.dim("Show proposed/applied changes and review UI link"))
	fmt.Fprintf(u.stderr, "  %s  %s\n", u.errStyle.cyan("/clear      "), u.errStyle.dim("Reset the conversation with a fresh ephemeral session"))
	fmt.Fprintf(u.stderr, "  %s  %s\n", u.errStyle.cyan("/help       "), u.errStyle.dim("Show these interactive commands"))
	fmt.Fprintf(u.stderr, "  %s  %s\n", u.errStyle.cyan("/exit, /quit"), u.errStyle.dim("End the session and delete ephemeral session state"))
}

func (u *agentUI) PrintThinkingModeChanged() {
	if u == nil || u.jsonOut || u.stderr == nil {
		return
	}
	u.StopSpinner()
	if u.showThinking {
		fmt.Fprintf(u.stderr, "  %s %s\n", u.errStyle.dim("Thinking display:"), u.errStyle.cyan("expanded"))
	} else {
		fmt.Fprintf(u.stderr, "  %s %s\n", u.errStyle.dim("Thinking display:"), u.errStyle.dim("hidden (use /thoughts to expand)"))
	}
}

func (u *agentUI) PrintStatusNote(msg string) {
	if u == nil || u.jsonOut || u.stderr == nil || msg == "" {
		return
	}
	u.StopSpinner()
	fmt.Fprintln(u.stderr, u.errStyle.dim(msg))
}

func (u *agentUI) PrintWarning(msg string) {
	if u == nil || u.jsonOut || u.stderr == nil || msg == "" {
		return
	}
	u.StopSpinner()
	fmt.Fprintln(u.stderr, u.errStyle.yellow(msg))
}

// PrintThinkingBlock writes a complete indented reasoning block to stderr.
func (u *agentUI) PrintThinkingBlock(text string) {
	u.printLabeledThinkingBlock("💭 Thinking", text)
}

func (u *agentUI) printLabeledThinkingBlock(label, text string) {
	if u == nil || u.jsonOut || u.stderr == nil {
		return
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return
	}
	u.StopSpinner()
	fmt.Fprintf(u.stderr, "  %s\n", u.errStyle.dim(label))
	for _, line := range strings.Split(strings.ReplaceAll(trimmed, "\r\n", "\n"), "\n") {
		fmt.Fprintf(u.stderr, "  %s %s\n", u.errStyle.gray("│"), u.errStyle.dimItalic(line))
	}
}

// PrintCollapsedThinking writes a single subtle collapsed reasoning indicator
// to stderr without revealing reasoning text until the user expands it.
func (u *agentUI) PrintCollapsedThinking(blocks int, elapsed time.Duration) {
	if u == nil || u.jsonOut || u.stderr == nil || blocks <= 0 {
		return
	}
	u.StopSpinner()
	hint := "/thoughts to expand"
	if u.onceMode {
		hint = "--thinking to expand"
	}
	var parts []string
	if blocks > 1 {
		parts = append(parts, fmt.Sprintf("%d steps", blocks))
	}
	if elapsed >= 100*time.Millisecond {
		parts = append(parts, formatElapsed(elapsed))
	}
	detail := hint
	if len(parts) > 0 {
		detail = strings.Join(parts, ", ") + " — " + hint
	}
	fmt.Fprintf(u.stderr, "  %s %s\n", u.errStyle.gray("▸"), u.errStyle.dim(fmt.Sprintf("Thought (%s)", detail)))
}

// PrintExpandedThoughts renders all buffered reasoning blocks from a previous
// turn when the user runs /thoughts.
func (u *agentUI) PrintExpandedThoughts(blocks []string) {
	if u == nil || u.jsonOut || u.stderr == nil {
		return
	}
	u.StopSpinner()
	var nonEmpty []string
	for _, b := range blocks {
		if trimmed := strings.TrimSpace(b); trimmed != "" {
			nonEmpty = append(nonEmpty, trimmed)
		}
	}
	if len(nonEmpty) == 0 {
		fmt.Fprintf(u.stderr, "  %s\n", u.errStyle.dim("No reasoning recorded for the last turn."))
		return
	}
	if len(nonEmpty) == 1 {
		u.PrintThinkingBlock(nonEmpty[0])
		return
	}
	for i, b := range nonEmpty {
		u.printLabeledThinkingBlock(fmt.Sprintf("💭 Thinking (%d/%d)", i+1, len(nonEmpty)), b)
	}
}

// PrintPlan renders pre-tool planning narration on stderr so it stays visually
// separated from the agent's final response on stdout.
func (u *agentUI) PrintPlan(text string) {
	if u == nil || u.jsonOut || u.stderr == nil {
		return
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return
	}
	u.StopSpinner()
	lines := strings.Split(strings.ReplaceAll(trimmed, "\r\n", "\n"), "\n")
	printedFirst := false
	for _, raw := range lines {
		line := strings.TrimRight(raw, " \t")
		if !printedFirst {
			if strings.TrimSpace(line) == "" {
				continue
			}
			fmt.Fprintf(u.stderr, "  %s %s\n", u.errStyle.gray("◦"), u.errStyle.dim(line))
			printedFirst = true
			continue
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		fmt.Fprintf(u.stderr, "    %s\n", u.errStyle.dim(line))
	}
}

// PrintLocalTool prints a single structured local tool activity line on stderr.
func (u *agentUI) PrintLocalTool(verb, detail string, ok bool) {
	if u == nil || u.jsonOut || u.stderr == nil {
		return
	}
	u.StopSpinner()
	icon := u.errStyle.cyan("▸")
	if !ok {
		icon = u.errStyle.red("✗")
	}
	padded := fmt.Sprintf("%-11s", verb)
	if detail == "" {
		fmt.Fprintf(u.stderr, "  %s %s\n", icon, u.errStyle.dim(verb))
		return
	}
	fmt.Fprintf(u.stderr, "  %s %s %s\n", icon, u.errStyle.dim(padded), detail)
}

// PrintLocalToolSuccess prints a checkmark local tool milestone (e.g. wrote file).
func (u *agentUI) PrintLocalToolSuccess(verb, detail string) {
	if u == nil || u.jsonOut || u.stderr == nil {
		return
	}
	u.StopSpinner()
	padded := fmt.Sprintf("%-11s", verb)
	fmt.Fprintf(u.stderr, "  %s %s %s\n", u.errStyle.green("✓"), u.errStyle.dim(padded), detail)
}

// PrintLocalToolMuted prints a muted local tool note (e.g. user declined write).
func (u *agentUI) PrintLocalToolMuted(verb, detail string) {
	if u == nil || u.jsonOut || u.stderr == nil {
		return
	}
	u.StopSpinner()
	padded := fmt.Sprintf("%-11s", verb)
	fmt.Fprintf(u.stderr, "  %s %s %s\n", u.errStyle.gray("◦"), u.errStyle.dim(padded), u.errStyle.dim(detail))
}

// PrintServerToolStart prints a started server tool call line on stderr.
func (u *agentUI) PrintServerToolStart(name string) {
	if u == nil || u.jsonOut || u.stderr == nil || name == "" {
		return
	}
	u.StopSpinner()
	fmt.Fprintf(u.stderr, "  %s %s\n", u.errStyle.cyan("▸"), u.errStyle.dim(name))
}

// PrintServerToolResult prints a completed or failed server tool call line on stderr.
func (u *agentUI) PrintServerToolResult(name string, ok bool) {
	if u == nil || u.jsonOut || u.stderr == nil || name == "" {
		return
	}
	u.StopSpinner()
	if ok {
		fmt.Fprintf(u.stderr, "  %s %s\n", u.errStyle.green("✓"), u.errStyle.dim(name))
		return
	}
	fmt.Fprintf(u.stderr, "  %s %s\n", u.errStyle.red("✗"), u.errStyle.red(name))
}

// PrintAssistantHeader prints the visual boundary header on stderr right before
// the final assistant response is written to stdout.
func (u *agentUI) PrintAssistantHeader(elapsed time.Duration) {
	if u == nil || u.jsonOut || u.stderr == nil {
		return
	}
	u.StopSpinner()
	if elapsed >= 100*time.Millisecond {
		fmt.Fprintf(u.stderr, "\n%s %s\n", u.errStyle.boldCyan("◆ Threadify"), u.errStyle.dim("("+formatElapsed(elapsed)+")"))
		return
	}
	fmt.Fprintf(u.stderr, "\n%s\n", u.errStyle.boldCyan("◆ Threadify"))
}

// PrintAssistantMessage renders and writes the final assistant message to stdout.
// When stdout is not a color TTY, the clean Markdown text is emitted verbatim.
func (u *agentUI) PrintAssistantMessage(text string) {
	if u == nil || u.jsonOut || u.out == nil || text == "" {
		return
	}
	rendered := renderTerminalMarkdown(text, u.outStyle)
	_, _ = io.WriteString(u.out, rendered)
	if !strings.HasSuffix(rendered, "\n") {
		_, _ = io.WriteString(u.out, "\n")
	}
}

// PrintQuestionPrompt renders the ask_question prompt cleanly to promptWriter.
func (u *agentUI) PrintQuestionPrompt(w io.Writer, question string, options []string, multiple bool) {
	if w == nil {
		return
	}
	u.StopSpinner()
	style := u.styleForWriter(w)

	fmt.Fprintf(w, "\n%s %s\n", style.boldYellow("? Question:"), style.bold(question))
	for i, opt := range options {
		fmt.Fprintf(w, "  %s %s\n", style.cyan(fmt.Sprintf("%d.", i+1)), opt)
	}
	promptPrefix := ""
	if style.enabled {
		promptPrefix = style.boldCyan("›") + " "
	}
	switch {
	case len(options) > 0 && multiple:
		fmt.Fprintf(w, "%sYour answer (comma-separated numbers or text): ", promptPrefix)
	case len(options) > 0:
		fmt.Fprintf(w, "%sYour answer (number or text): ", promptPrefix)
	default:
		fmt.Fprintf(w, "%sYour answer: ", promptPrefix)
	}
}

// PrintProposedRulebook renders a proposed rulebook header, summary, rules, and
// color-coded diff or bordered new-file preview to w.
func (u *agentUI) PrintProposedRulebook(w io.Writer, rbName, relFromRepo, summary string, rules []string, fileExists bool, existingText, normalized string) {
	if w == nil {
		return
	}
	u.StopSpinner()
	style := u.styleForWriter(w)

	if style.enabled {
		fmt.Fprintf(w, "\n%s %s %s\n",
			style.boldCyan("Proposed rulebook:"),
			style.bold(rbName),
			style.dim("("+relFromRepo+")"),
		)
	} else {
		fmt.Fprintf(w, "\nProposed rulebook: %s (%s)\n", rbName, relFromRepo)
	}
	if summary != "" {
		fmt.Fprintf(w, "%s %s\n", style.dim("Summary:"), summary)
	}
	if len(rules) > 0 {
		fmt.Fprintf(w, "%s %s\n", style.dim(fmt.Sprintf("Rules (%d):", len(rules))), strings.Join(rules, ", "))
	}
	if fileExists {
		diffText := unifiedDiff(relFromRepo+" (current)", relFromRepo+" (proposed)", existingText, normalized)
		if diffText == "" {
			fmt.Fprintln(w, style.dim("(No changes from existing file.)"))
		} else {
			fmt.Fprint(w, formatUnifiedDiff(diffText, style))
		}
		return
	}
	fmt.Fprint(w, formatNewFilePreview(relFromRepo, normalized, style))
}

// PrintWriteConfirmPrompt renders the write confirmation prompt for propose_rulebook.
func (u *agentUI) PrintWriteConfirmPrompt(w io.Writer, relFromRepo string) {
	if w == nil {
		return
	}
	u.StopSpinner()
	style := u.styleForWriter(w)
	if style.enabled {
		fmt.Fprintf(w, "%s %s%s ", style.boldYellow("Write"), style.bold(relFromRepo), style.boldYellow("? [y/N/o]:"))
		return
	}
	fmt.Fprintf(w, "Write %s? [y/N]: ", relFromRepo)
}

func osc8Link(uri, label string, enabled bool) string {
	if !enabled || uri == "" {
		return label
	}
	return "\x1b]8;;" + uri + "\x1b\\" + label + "\x1b]8;;\x1b\\"
}

// PrintProposedCodeChange renders a proposed Threadify code/config edit with
// clickable file location, summary, hunk headers, and colorized unified diff.
func (u *agentUI) PrintProposedCodeChange(w io.Writer, relFromRepo, absPath string, firstLine int, summary string, fileExists bool, hunks []codeEditHunk, fullDiff string) {
	if w == nil {
		return
	}
	u.StopSpinner()
	style := u.styleForWriter(w)

	loc := fmt.Sprintf("%s:%d", relFromRepo, firstLine)
	if !fileExists {
		loc = relFromRepo + " (new file)"
	}
	linkedLoc := loc
	if fileExists && absPath != "" {
		linkedLoc = osc8Link(fileURI(absPath), loc, style.enabled)
	}
	if style.enabled {
		fmt.Fprintf(w, "\n%s %s %s\n",
			style.boldCyan("Proposed change:"),
			style.bold(linkedLoc),
			style.dim("("+countOf(len(hunks), "hunk")+")"),
		)
	} else {
		fmt.Fprintf(w, "\nProposed change: %s (%s)\n", loc, countOf(len(hunks), "hunk"))
	}
	if summary != "" {
		fmt.Fprintf(w, "%s %s\n", style.dim("Summary:"), summary)
	}
	if fileExists {
		if fullDiff != "" {
			fmt.Fprint(w, formatUnifiedDiff(fullDiff, style))
		}
		return
	}
	if len(hunks) > 0 {
		fmt.Fprint(w, formatNewFilePreview(relFromRepo, hunks[0].NewText, style))
	}
}

// PrintReviewLink prints the clickable localhost review UI link for a staged change.
func (u *agentUI) PrintReviewLink(w io.Writer, reviewURL string) {
	if w == nil || reviewURL == "" {
		return
	}
	u.StopSpinner()
	style := u.styleForWriter(w)
	linked := osc8Link(reviewURL, reviewURL, style.enabled)
	if style.enabled {
		fmt.Fprintf(w, "%s %s\n", style.dim("Review & approve in browser:"), style.cyan(linked))
		return
	}
	fmt.Fprintf(w, "Review & approve in browser: %s\n", reviewURL)
}

// PrintApplyConfirmPrompt renders the confirmation prompt for propose_code_change.
func (u *agentUI) PrintApplyConfirmPrompt(w io.Writer, relFromRepo string, hasReviewUI bool) {
	if w == nil {
		return
	}
	u.StopSpinner()
	style := u.styleForWriter(w)
	suffix := "? [y/N]:"
	if hasReviewUI {
		suffix = "? [y/N/o]:"
	}
	if style.enabled {
		fmt.Fprintf(w, "%s %s%s ", style.boldYellow("Apply changes to"), style.bold(relFromRepo), style.boldYellow(suffix))
		return
	}
	fmt.Fprintf(w, "Apply changes to %s%s ", relFromRepo, suffix)
}

// PrintSessionChanges prints a summary of proposed/applied/declined changes for /changes.
func (u *agentUI) PrintSessionChanges(items []agentProposedFile, dashboardURL string) {
	if u == nil || u.jsonOut || u.stderr == nil {
		return
	}
	u.StopSpinner()
	if len(items) == 0 {
		fmt.Fprintf(u.stderr, "  %s\n", u.errStyle.dim("No changes have been proposed in this session yet."))
		return
	}
	fmt.Fprintf(u.stderr, "\n%s\n", u.errStyle.bold("Session changes:"))
	for _, it := range items {
		status := u.errStyle.green("applied")
		icon := u.errStyle.green("✓")
		if !it.Written {
			label := it.Reason
			if label == "" {
				label = "declined"
			}
			status = u.errStyle.dim(label)
			icon = u.errStyle.gray("◦")
		}
		extra := ""
		if it.Hunks > 0 {
			extra = " (" + countOf(it.Hunks, "hunk") + ")"
		}
		fmt.Fprintf(u.stderr, "  %s %s — %s%s\n", icon, it.Path, status, u.errStyle.dim(extra))
	}
	if dashboardURL != "" {
		linked := osc8Link(dashboardURL, dashboardURL, u.errStyle.enabled)
		fmt.Fprintf(u.stderr, "  %s %s\n", u.errStyle.dim("Review UI:"), u.errStyle.cyan(linked))
	}
}

func (u *agentUI) styleForWriter(w io.Writer) ansiStyle {
	if u == nil {
		return ansiStyle{}
	}
	if w == u.stderr {
		return u.errStyle
	}
	return u.outStyle
}

// --- Thinking Stream Helper ---

type thinkingStreamState struct {
	ui            *agentUI
	active        bool
	startedAt     time.Time
	headerPrinted bool
	lineBuf       strings.Builder
	fullBuf       strings.Builder
}

func newThinkingStream(ui *agentUI) *thinkingStreamState {
	return &thinkingStreamState{ui: ui}
}

func (ts *thinkingStreamState) OnDelta(delta string) {
	if delta == "" {
		return
	}
	if !ts.active {
		ts.active = true
		ts.startedAt = time.Now()
	}
	ts.fullBuf.WriteString(delta)

	if ts.ui == nil || ts.ui.jsonOut || ts.ui.stderr == nil {
		return
	}
	if ts.ui.showThinking {
		ts.ui.StopSpinner()
		if !ts.headerPrinted {
			fmt.Fprintf(ts.ui.stderr, "  %s\n", ts.ui.errStyle.dim("💭 Thinking"))
			ts.headerPrinted = true
		}
		normalized := strings.ReplaceAll(delta, "\r\n", "\n")
		ts.lineBuf.WriteString(normalized)
		content := ts.lineBuf.String()
		for {
			nl := strings.IndexByte(content, '\n')
			if nl < 0 {
				break
			}
			line := content[:nl]
			fmt.Fprintf(ts.ui.stderr, "  %s %s\n", ts.ui.errStyle.gray("│"), ts.ui.errStyle.dimItalic(line))
			content = content[nl+1:]
		}
		ts.lineBuf.Reset()
		ts.lineBuf.WriteString(content)
		return
	}

	// Hidden mode: keep the live spinner active without revealing reasoning text.
	ts.ui.StartSpinner("Thinking...")
}

// Finish completes the current SSE thinking phase, returning the accumulated
// thinking text (trimmed) and duration so callers can buffer and deduplicate it.
func (ts *thinkingStreamState) Finish() (string, time.Duration) {
	if !ts.active {
		return "", 0
	}
	text := strings.TrimSpace(ts.fullBuf.String())
	elapsed := time.Since(ts.startedAt)

	if ts.ui != nil && !ts.ui.jsonOut && ts.ui.stderr != nil && ts.ui.showThinking {
		if rem := ts.lineBuf.String(); rem != "" {
			fmt.Fprintf(ts.ui.stderr, "  %s %s\n", ts.ui.errStyle.gray("│"), ts.ui.errStyle.dimItalic(rem))
		}
	}

	ts.active = false
	ts.headerPrinted = false
	ts.lineBuf.Reset()
	ts.fullBuf.Reset()
	return text, elapsed
}

// --- Diff & New-File Formatting ---

// formatUnifiedDiff colorizes unified diff lines when style is enabled, or
// returns diffText verbatim when disabled.
func formatUnifiedDiff(diffText string, style ansiStyle) string {
	if !style.enabled || diffText == "" {
		return diffText
	}
	var out strings.Builder
	lines := strings.Split(diffText, "\n")
	for i, line := range lines {
		if i == len(lines)-1 && line == "" {
			break
		}
		switch {
		case strings.HasPrefix(line, "--- "), strings.HasPrefix(line, "+++ "):
			out.WriteString(style.bold(line))
		case strings.HasPrefix(line, "@@"):
			out.WriteString(style.cyan(line))
		case strings.HasPrefix(line, "+"):
			out.WriteString(style.green(line))
		case strings.HasPrefix(line, "-"):
			out.WriteString(style.red(line))
		default:
			out.WriteString(line)
		}
		out.WriteByte('\n')
	}
	return out.String()
}

func formatNewFilePreview(relPath, content string, style ansiStyle) string {
	if !style.enabled {
		return fmt.Sprintf("+++ %s (new file)\n%s", relPath, content)
	}
	var out strings.Builder
	fmt.Fprintf(&out, "%s %s\n", style.gray("┌─"), style.green("+++ "+relPath+" (new file)"))
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	for _, line := range lines {
		fmt.Fprintf(&out, "%s %s\n", style.gray("│"), line)
	}
	fmt.Fprintf(&out, "%s\n", style.gray("└───"))
	return out.String()
}

// --- Pure-Stdlib Terminal Markdown Renderer ---

var orderedListPattern = regexp.MustCompile(`^(\s*)(\d+\.)\s+(.*)$`)

// renderTerminalMarkdown formats assistant Markdown with ANSI styles when
// style.enabled is true, or returns text untouched when color is disabled.
func renderTerminalMarkdown(text string, style ansiStyle) string {
	if !style.enabled || text == "" {
		return text
	}
	var buf strings.Builder
	r := newMarkdownStreamRenderer(&buf, style)
	r.Write(text)
	r.Flush()
	return buf.String()
}

// markdownStreamRenderer formats Markdown incrementally line by line so long
// direct SSE replies stream smoothly on TTYs without splitting inline spans.
type markdownStreamRenderer struct {
	w           io.Writer
	style       ansiStyle
	lineBuf     strings.Builder
	inCodeBlock bool
	fenceChar   byte
	fenceLen    int
}

func newMarkdownStreamRenderer(w io.Writer, style ansiStyle) *markdownStreamRenderer {
	return &markdownStreamRenderer{w: w, style: style}
}

func (m *markdownStreamRenderer) Write(chunk string) {
	if chunk == "" || m.w == nil {
		return
	}
	if !m.style.enabled {
		_, _ = io.WriteString(m.w, chunk)
		return
	}
	normalized := strings.ReplaceAll(chunk, "\r\n", "\n")
	m.lineBuf.WriteString(normalized)
	content := m.lineBuf.String()
	for {
		nl := strings.IndexByte(content, '\n')
		if nl < 0 {
			break
		}
		line := content[:nl]
		_, _ = io.WriteString(m.w, m.renderLine(line)+"\n")
		content = content[nl+1:]
	}
	m.lineBuf.Reset()
	m.lineBuf.WriteString(content)
}

func (m *markdownStreamRenderer) Flush() {
	if m.w == nil || !m.style.enabled {
		return
	}
	if rem := m.lineBuf.String(); rem != "" {
		_, _ = io.WriteString(m.w, m.renderLine(rem))
		m.lineBuf.Reset()
	}
	if m.inCodeBlock {
		_, _ = io.WriteString(m.w, "\n  "+m.style.dim("└───"))
		m.inCodeBlock = false
	}
}

func (m *markdownStreamRenderer) renderLine(line string) string {
	trimmed := strings.TrimSpace(line)

	// Check for fenced code block delimiters (``` or ~~~).
	if rendered, handled := m.handleCodeFence(trimmed); handled {
		return rendered
	}

	if m.inCodeBlock {
		return "  " + m.style.dim("│ ") + line
	}

	// Horizontal rules (---, ***, ___).
	if isHorizontalRule(trimmed) {
		return m.style.dim(strings.Repeat("─", 40))
	}

	// Headings (# .. ######).
	if rendered, ok := m.renderHeading(line); ok {
		return rendered
	}

	// Blockquotes (> ...).
	if rendered, ok := m.renderBlockquote(trimmed); ok {
		return rendered
	}

	// List items (unordered or ordered).
	if rendered, ok := m.renderListItem(line); ok {
		return rendered
	}

	return renderInlineMarkdown(line, m.style)
}

func (m *markdownStreamRenderer) handleCodeFence(trimmed string) (string, bool) {
	fenceChar, fenceLen, rest, ok := parseCodeFence(trimmed)
	if !ok {
		return "", false
	}
	if !m.inCodeBlock {
		m.inCodeBlock = true
		m.fenceChar = fenceChar
		m.fenceLen = fenceLen
		if lang := strings.TrimSpace(rest); lang != "" {
			return "  " + m.style.dim("┌─ "+lang), true
		}
		return "  " + m.style.dim("┌───"), true
	}
	if fenceChar == m.fenceChar && fenceLen >= m.fenceLen && strings.TrimSpace(rest) == "" {
		m.inCodeBlock = false
		m.fenceChar = 0
		m.fenceLen = 0
		return "  " + m.style.dim("└───"), true
	}
	return "", false
}

func (m *markdownStreamRenderer) renderHeading(line string) (string, bool) {
	level, heading, ok := parseMarkdownHeading(line)
	if !ok {
		return "", false
	}
	styled := renderInlineMarkdown(heading, m.style)
	if level <= 2 {
		return m.style.boldCyan(styled), true
	}
	return m.style.bold(styled), true
}

func (m *markdownStreamRenderer) renderBlockquote(trimmed string) (string, bool) {
	if !strings.HasPrefix(trimmed, "> ") && trimmed != ">" {
		return "", false
	}
	body := strings.TrimPrefix(trimmed, ">")
	body = strings.TrimPrefix(body, " ")
	return "  " + m.style.gray("│ ") + m.style.dim(renderInlineMarkdown(body, m.style)), true
}

func (m *markdownStreamRenderer) renderListItem(line string) (string, bool) {
	leadSpaces := len(line) - len(strings.TrimLeft(line, " "))
	rest := line[leadSpaces:]
	if strings.HasPrefix(rest, "- ") || strings.HasPrefix(rest, "* ") {
		indent := line[:leadSpaces]
		return indent + m.style.cyan("• ") + renderInlineMarkdown(rest[2:], m.style), true
	}
	if match := orderedListPattern.FindStringSubmatch(line); match != nil {
		return match[1] + m.style.cyan(match[2]) + " " + renderInlineMarkdown(match[3], m.style), true
	}
	return "", false
}

func parseCodeFence(trimmed string) (char byte, count int, rest string, ok bool) {
	if len(trimmed) < 3 {
		return 0, 0, "", false
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0, "", false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0, "", false
	}
	return ch, n, trimmed[n:], true
}

func isHorizontalRule(trimmed string) bool {
	if len(trimmed) < 3 {
		return false
	}
	ch := trimmed[0]
	if ch != '-' && ch != '*' && ch != '_' {
		return false
	}
	count := 0
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] == ch {
			count++
		} else if trimmed[i] != ' ' {
			return false
		}
	}
	return count >= 3
}

func parseMarkdownHeading(line string) (level int, text string, ok bool) {
	trimmed := strings.TrimLeft(line, " ")
	n := 0
	for n < len(trimmed) && n < 6 && trimmed[n] == '#' {
		n++
	}
	if n == 0 || n >= len(trimmed) || trimmed[n] != ' ' {
		return 0, "", false
	}
	return n, strings.TrimSpace(trimmed[n+1:]), true
}

// renderInlineMarkdown handles inline `code`, **bold**, and *italic* spans
// without mangling underscores in identifiers (e.g. snake_case_name).
func renderInlineMarkdown(line string, style ansiStyle) string {
	if !style.enabled || line == "" {
		return line
	}
	var out strings.Builder
	for i := 0; i < len(line); {
		if rendered, advance := renderInlineSpan(line[i:], style); advance > 0 {
			out.WriteString(rendered)
			i += advance
			continue
		}
		out.WriteByte(line[i])
		i++
	}
	return out.String()
}

func renderInlineSpan(s string, style ansiStyle) (string, int) {
	switch s[0] {
	case '`':
		return renderInlineCodeSpan(s, style)
	case '*':
		if strings.HasPrefix(s, "**") {
			return renderInlineBoldSpan(s, style)
		}
		return renderInlineItalicSpan(s, style)
	}
	return "", 0
}

func renderInlineCodeSpan(s string, style ansiStyle) (string, int) {
	if end := strings.IndexByte(s[1:], '`'); end > 0 {
		return style.cyan(s[1 : 1+end]), end + 2
	}
	return "", 0
}

func renderInlineBoldSpan(s string, style ansiStyle) (string, int) {
	if end := strings.Index(s[2:], "**"); end > 0 {
		return style.bold(s[2 : 2+end]), end + 4
	}
	return "**", 2
}

func renderInlineItalicSpan(s string, style ansiStyle) (string, int) {
	if len(s) < 2 || s[1] == ' ' || s[1] == '*' {
		return "", 0
	}
	if end := strings.IndexByte(s[1:], '*'); end > 0 && s[end] != ' ' {
		return style.italic(s[1 : 1+end]), end + 2
	}
	return "", 0
}

// --- Harnest Output Parsing ---

type parsedToolEvent struct {
	Key  string
	Name string
	OK   bool
}

type parsedOutputEventKind int

const (
	parsedEventThinking parsedOutputEventKind = iota + 1
	parsedEventPlan
	parsedEventServerTool
)

type parsedOutputEvent struct {
	Kind parsedOutputEventKind
	Text string
	Tool parsedToolEvent
}

type parsedOutputBatch struct {
	Events      []parsedOutputEvent
	Thinking    []string
	Plans       []string
	ServerTools []parsedToolEvent
	FinalText   string
	HasBoundary bool
}

func isRootAgent(agent string) bool {
	return agent == "" || agent == "threadify_agent"
}

func outputItemObjects(output any) []map[string]any {
	raw, ok := output.([]any)
	if !ok || len(raw) == 0 {
		return nil
	}
	items := make([]map[string]any, 0, len(raw))
	for _, entry := range raw {
		if m, ok := entry.(map[string]any); ok && m != nil {
			items = append(items, m)
		}
	}
	return items
}

func extractMessageOutputText(item map[string]any) string {
	content, ok := item["content"]
	if !ok || content == nil {
		return ""
	}
	if s, ok := content.(string); ok {
		return s
	}
	parts, ok := content.([]any)
	if !ok {
		return ""
	}
	var b strings.Builder
	for _, rawPart := range parts {
		part, ok := rawPart.(map[string]any)
		if !ok || part == nil {
			continue
		}
		if str(part, "type") != "output_text" {
			continue
		}
		if txt, ok := part["text"].(string); ok {
			b.WriteString(txt)
		}
	}
	return b.String()
}

func firstTrimmedStringField(m map[string]any, keys ...string) string {
	for _, key := range keys {
		if s, ok := m[key].(string); ok {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func extractThinkingPartsText(parts []any) string {
	var pieces []string
	for _, rawPart := range parts {
		if s, ok := rawPart.(string); ok {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				pieces = append(pieces, trimmed)
			}
			continue
		}
		part, ok := rawPart.(map[string]any)
		if !ok || part == nil {
			continue
		}
		if txt := firstTrimmedStringField(part, "thinking", "text"); txt != "" {
			pieces = append(pieces, txt)
		}
	}
	return strings.Join(pieces, "\n")
}

func extractThinkingValueText(v any) string {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	if parts, ok := v.([]any); ok {
		return extractThinkingPartsText(parts)
	}
	return ""
}

func extractThinkingItemText(item map[string]any) string {
	if txt := firstTrimmedStringField(item, "thinking", "text"); txt != "" {
		return txt
	}
	for _, key := range []string{"content", "summary"} {
		v, ok := item[key]
		if !ok || v == nil {
			continue
		}
		if txt := extractThinkingValueText(v); txt != "" {
			return txt
		}
	}
	return ""
}

func isFailureStatus(status string) bool {
	return status == "error" || status == "failed" || status == "needs_retry"
}

func hasBoolFlag(m map[string]any, key string, expected bool) bool {
	b, ok := m[key].(bool)
	return ok && b == expected
}

func hasFailureStatus(m map[string]any) bool {
	s, ok := m["status"].(string)
	return ok && isFailureStatus(s)
}

func isToolItemFailed(item map[string]any) bool {
	if item == nil {
		return false
	}
	return hasBoolFlag(item, "isError", true) || hasBoolFlag(item, "is_error", true) || hasFailureStatus(item)
}

func isToolResultOK(item map[string]any, payload any) bool {
	if isToolItemFailed(item) {
		return false
	}
	data, ok := payload.(map[string]any)
	if !ok || data == nil {
		return true
	}
	return !hasBoolFlag(data, "ok", false) && !hasFailureStatus(data)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func lastToolBoundary(items []map[string]any) int {
	boundary := -1
	for i, item := range items {
		t := str(item, "type")
		if t == "tool_call" || t == "tool_result" {
			boundary = i
		}
	}
	return boundary
}

func isRootAssistantMessage(item map[string]any) bool {
	return str(item, "type") == "message" && str(item, "role") == "assistant" && isRootAgent(str(item, "agent"))
}

// extractFinalResponseText mirrors web/app/components/agent/response-text.ts:
// slices output after the last tool_call/tool_result boundary, keeps only root
// assistant messages (agent == "" || agent == "threadify_agent"), joins
// output_text parts, and falls back to fallback only when output is empty or
// contains no tool boundary.
func extractFinalResponseText(output any, fallback string) string {
	items := outputItemObjects(output)
	if len(items) == 0 {
		return strings.TrimSpace(fallback)
	}
	boundary := lastToolBoundary(items)
	matched := 0
	var messages []string
	for _, item := range items[boundary+1:] {
		if !isRootAssistantMessage(item) {
			continue
		}
		matched++
		if text := extractMessageOutputText(item); text != "" {
			messages = append(messages, text)
		}
	}
	if matched == 0 {
		if boundary >= 0 {
			return ""
		}
		return strings.TrimSpace(fallback)
	}
	return strings.TrimSpace(strings.Join(messages, "\n\n"))
}

// parseOutputItems extracts structured thinking blocks, pre-tool planning
// narration, root server tool results, and the final root assistant reply from
// a Harnest output array. When isCompleted is false (status == requires_action),
// every root assistant message in output is treated as planning narration.
func parseOutputItems(output any, fallback string, isCompleted bool) parsedOutputBatch {
	items := outputItemObjects(output)
	if len(items) == 0 {
		batch := parsedOutputBatch{}
		if isCompleted {
			batch.FinalText = strings.TrimSpace(fallback)
		}
		return batch
	}

	boundary := lastToolBoundary(items)
	batch := parsedOutputBatch{HasBoundary: boundary >= 0}
	for i, item := range items {
		appendParsedOutputItem(&batch, item, i, boundary, isCompleted)
	}

	if isCompleted {
		batch.FinalText = extractFinalResponseText(output, fallback)
	}
	return batch
}

func appendParsedOutputItem(batch *parsedOutputBatch, item map[string]any, idx, boundary int, isCompleted bool) {
	if !isRootAgent(str(item, "agent")) {
		return
	}
	switch str(item, "type") {
	case "thinking":
		if txt := extractThinkingItemText(item); txt != "" {
			batch.Thinking = append(batch.Thinking, txt)
			batch.Events = append(batch.Events, parsedOutputEvent{Kind: parsedEventThinking, Text: txt})
		}
	case "message":
		appendParsedPlanMessage(batch, item, idx, boundary, isCompleted)
	case "tool_result":
		if ev, ok := parseServerToolResult(item, idx); ok {
			batch.ServerTools = append(batch.ServerTools, ev)
			batch.Events = append(batch.Events, parsedOutputEvent{Kind: parsedEventServerTool, Tool: ev})
		}
	}
}

func appendParsedPlanMessage(batch *parsedOutputBatch, item map[string]any, idx, boundary int, isCompleted bool) {
	if str(item, "role") != "assistant" {
		return
	}
	// Messages before the tool boundary (or in any requires_action step)
	// are pre-tool planning narration rather than the final answer.
	if isCompleted && idx >= boundary {
		return
	}
	if txt := strings.TrimSpace(extractMessageOutputText(item)); txt != "" {
		batch.Plans = append(batch.Plans, txt)
		batch.Events = append(batch.Events, parsedOutputEvent{Kind: parsedEventPlan, Text: txt})
	}
}

func parseServerToolResult(item map[string]any, idx int) (parsedToolEvent, bool) {
	name := str(item, "name")
	if name == "" || isLocalClientTool(name) {
		return parsedToolEvent{}, false
	}
	key := firstNonEmpty(str(item, "callId"), str(item, "call_id"), str(item, "id"))
	if key == "" {
		key = fmt.Sprintf("idx:%d:%s", idx, name)
	}
	payload := item["output"]
	if payload == nil {
		payload = item["result"]
	}
	return parsedToolEvent{
		Key:  key,
		Name: name,
		OK:   isToolResultOK(item, payload),
	}, true
}
