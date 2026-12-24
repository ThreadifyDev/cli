package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxClientToolContinuations        = 80
	clientToolContinuationWarnAt      = 6
	maxAgentPromptBytes               = 256 << 10 // 256 KiB for piped stdin --once prompts
	sessionCleanupTimeout             = 5 * time.Second
	sseStreamFlushThreshold           = 160
)

const agentHelp = `threadify agent: Inspect a repo and draft rulebooks with the Threadify agent

  threadify agent [prompt] [--dir PATH] [--rulebooks-dir PATH] [--skill PATH] [--doc PATH] [--model ID] [--thinking] [--once] [--yes] [--auto] [--read-only] [--max-turns N] [--json]

Starts an interactive session with the Engine's Threadify agent using read-only
local repository tools (including Mermaid, BPMN, and PDF inspection/grep).
Proposed .rulebook.ts files are compiled locally with esbuild, and scoped
Threadify instrumentation/code changes are generated as standard git-apply
compatible .patch files you can inspect, open in your editor, save, apply with
[y/N], or revert with /undo before anything is committed. Requires git for
.patch previews; without git, confirmed changes are written directly.
Ephemeral agent sessions are automatically deleted when the CLI exits.

Flags:
  --dir PATH             Repository root (default: git root or current directory)
  --rulebooks-dir PATH   Output directory for proposed rulebooks (default: threadify/rulebooks)
  --skill PATH           Mount a read-only skill dir or file at @skills/<name> (repeatable)
  --doc PATH             Mount a read-only doc dir or file (PDF/BPMN/Mermaid/MD) at @docs/<name> (repeatable)
  --model ID             Model override (fallback: THREADIFY_CLI_AGENT_MODEL, THREADIFY_AGENT_MODEL)
  --thinking             Show full agent reasoning blocks
  --once                 Run a single prompt (from arguments or piped stdin) and exit
  --yes, -y              Apply valid proposed rulebooks and code changes without prompting
  --auto                 Run one clear task non-interactively: implies --once --yes and disables ask_question
  --read-only            Disable file proposals, shell commands, and interactive questions (safe for hooks and CI)
  --max-turns N          Maximum agent reasoning/tool turns for this session (0 for default)
  --json                 Emit structured JSON output (only valid with --once or --auto)

Interactive commands:
  /thoughts              Expand reasoning from the last turn
  /thinking              Toggle live expanded reasoning (default: hidden)
  /changes, /patches     Show proposed, applied, saved, or reverted patches
  /undo                  Revert the last applied patch batch cleanly
  /patch save [PATH]     Export all session patches to a single .patch file
  /clear                 Reset the conversation with a fresh ephemeral session
  /help                  Show interactive commands
  /exit, /quit           End the session and delete ephemeral session state

Engine-facing commands accept --api-url URL (--engine-url alias), --key and --timeout 5m.
API key: --key > saved login/config > THREADIFY_API_KEY. Login uses browser approval.
Engine URL: --api-url > THREADIFY_API_URL / THREADIFY_ENGINE_URL > cli.yaml.
CLI config: THREADIFY_CLI_CONFIG or $XDG_CONFIG_HOME/threadify/cli.yaml
(default $HOME/.config/threadify/cli.yaml; separate from server config.yaml).
`

type harnestClientTool struct {
	ID        string         `json:"id"`
	CallID    string         `json:"callId,omitempty"`
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
}

type harnestRequiredAction struct {
	Type      string         `json:"type"`
	ID        string         `json:"id"`
	CallID    string         `json:"callId,omitempty"`
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
}

type harnestEvent struct {
	Type           string                 `json:"type"`
	Sequence       int                    `json:"sequence,omitempty"`
	ResponseID     string                 `json:"responseId,omitempty"`
	SessionID      string                 `json:"sessionId,omitempty"`
	Delta          string                 `json:"delta,omitempty"`
	ID             string                 `json:"id,omitempty"`
	CallID         string                 `json:"callId,omitempty"`
	Name           string                 `json:"name,omitempty"`
	Arguments      map[string]any         `json:"arguments,omitempty"`
	Output         any                    `json:"output,omitempty"`
	Result         any                    `json:"result,omitempty"`
	OutputText     string                 `json:"outputText,omitempty"`
	Status         string                 `json:"status,omitempty"`
	Error          string                 `json:"error,omitempty"`
	ClientTool     *harnestClientTool     `json:"clientTool,omitempty"`
	RequiredAction *harnestRequiredAction `json:"requiredAction,omitempty"`
}

type agentToolCallLog struct {
	Name string `json:"name"`
	OK   bool   `json:"ok"`
}

type agentTurnResult struct {
	Output         string
	Thinking       string
	ThinkingBlocks []string
	ToolCalls      []agentToolCallLog
	PendingTool    bool
	StreamedText   bool
}

var (
	turnInterruptMu      sync.Mutex
	turnInterruptHandler func() bool
)

// HandleInterrupt lets an active interactive agent turn absorb a single SIGINT
// to cancel just that turn and return to the prompt. It returns false when no
// turn is active (or a turn is already cancelling), letting the caller exit.
func HandleInterrupt() bool {
	turnInterruptMu.Lock()
	h := turnInterruptHandler
	turnInterruptMu.Unlock()
	return h != nil && h()
}

func registerTurnInterrupt(cancelTurn context.CancelFunc) func() {
	var interrupted atomic.Bool
	handler := func() bool {
		if !interrupted.CompareAndSwap(false, true) {
			return false
		}
		cancelTurn()
		return true
	}
	turnInterruptMu.Lock()
	prev := turnInterruptHandler
	turnInterruptHandler = handler
	turnInterruptMu.Unlock()
	return func() {
		turnInterruptMu.Lock()
		turnInterruptHandler = prev
		turnInterruptMu.Unlock()
	}
}

type agentOnceJSON struct {
	SessionID    string              `json:"sessionId"`
	Model        string              `json:"model,omitempty"`
	RepoRoot     string              `json:"repoRoot"`
	RulebooksDir string              `json:"rulebooksDir"`
	Skills       []string            `json:"skills,omitempty"`
	Docs         []string            `json:"docs,omitempty"`
	Output       string              `json:"output"`
	Thinking     string              `json:"thinking,omitempty"`
	ToolCalls    []agentToolCallLog  `json:"toolCalls,omitempty"`
	Proposed     []agentProposedFile `json:"proposedFiles,omitempty"`
}

func isLocalClientTool(name string) bool {
	switch name {
	case "repo_list_files", "repo_search", "repo_read_file", "read_pdf", "fetch_url", "ask_question", "test_rulebook_draft", "propose_rulebook", "propose_code_change":
		return true
	default:
		return false
	}
}

func resolveAgentModel(flagVal string) string {
	if m := strings.TrimSpace(flagVal); m != "" {
		return m
	}
	if m := strings.TrimSpace(os.Getenv("THREADIFY_CLI_AGENT_MODEL")); m != "" {
		return m
	}
	return strings.TrimSpace(os.Getenv("THREADIFY_AGENT_MODEL"))
}

type agentCommandOptions struct {
	cf           clientFlags
	model        string
	dir          string
	rulebooksDir string
	skills       stringSliceFlag
	docs         stringSliceFlag
	thinking     bool
	once         bool
	yes          bool
	auto         bool
	readOnly     bool
	maxTurns     int
	jsonOut      bool
	prompt       string
}

func isAgentHelpArgs(args []string) bool {
	if len(args) != 1 {
		return false
	}
	switch args[0] {
	case "help", "--help", "-h", "-help":
		return true
	default:
		return false
	}
}

func parseAgentFlags(args []string, stderr io.Writer) (agentCommandOptions, error) {
	opts := agentCommandOptions{
		cf: clientFlags{timeout: 5 * time.Minute},
	}
	f := flag.NewFlagSet("threadify agent", flag.ContinueOnError)
	f.SetOutput(stderr)
	addClientFlags(f, &opts.cf)
	f.StringVar(&opts.model, "model", "", "model override for CLI agent work")
	f.StringVar(&opts.dir, "dir", "", "repository root directory (default: git root or cwd)")
	f.StringVar(&opts.rulebooksDir, "rulebooks-dir", defaultRulebooksDir, "output directory for proposed rulebooks")
	f.Var(&opts.skills, "skill", "mount a read-only external skill directory or file at @skills/<name> (repeatable)")
	f.Var(&opts.docs, "doc", "mount a read-only external doc directory or file at @docs/<name> (repeatable)")
	f.BoolVar(&opts.thinking, "thinking", false, "show full agent reasoning blocks")
	f.BoolVar(&opts.once, "once", false, "run a single prompt and exit")
	var yes, yesShort bool
	f.BoolVar(&yes, "yes", false, "auto-confirm writing valid proposed rulebooks and code changes")
	f.BoolVar(&yesShort, "y", false, "same as --yes")
	f.BoolVar(&opts.auto, "auto", false, "run one clear task non-interactively, auto-approving valid changes without asking")
	f.BoolVar(&opts.readOnly, "read-only", false, "disable file proposals, shell commands, and interactive questions (safe for hooks and CI)")
	f.IntVar(&opts.maxTurns, "max-turns", 0, "maximum agent reasoning/tool turns for this session (0 for default)")
	f.BoolVar(&opts.jsonOut, "json", false, "emit structured JSON output (only valid with --once or --auto)")
	f.Usage = func() { _ = writeWrappedHelp(stderr, agentHelp) }

	reordered, err := reorderRuleFlags(f, args)
	if err != nil {
		return opts, err
	}
	if err := f.Parse(reordered); err != nil {
		return opts, err
	}
	opts.yes = yes || yesShort
	applyAutoMode(&opts)
	opts.prompt = strings.TrimSpace(strings.Join(f.Args(), " "))
	if err := validateAgentOptions(&opts); err != nil {
		return opts, err
	}
	opts.model = resolveAgentModel(opts.model)
	return opts, nil
}

func applyAutoMode(opts *agentCommandOptions) {
	if opts.auto {
		opts.once = true
		opts.yes = true
	}
}

func validateAgentOptions(opts *agentCommandOptions) error {
	if opts.cf.timeout <= 0 {
		return fmt.Errorf("timeout must be positive")
	}
	if err := validateAgentModeFlags(opts); err != nil {
		return err
	}
	if _, err := resolveMountedSkills(opts.skills); err != nil {
		return err
	}
	_, err := resolveMountedDocs(opts.docs)
	return err
}

func validateAgentModeFlags(opts *agentCommandOptions) error {
	if opts.readOnly && (opts.auto || opts.yes) {
		return fmt.Errorf("--read-only cannot be combined with --auto or --yes")
	}
	if opts.maxTurns < 0 {
		return fmt.Errorf("--max-turns must be non-negative")
	}
	if opts.jsonOut && !opts.once {
		return fmt.Errorf("--json is only supported with --once or --auto")
	}
	return nil
}

func resolveInitialPrompt(ctx context.Context, reader *bufio.Reader, opts agentCommandOptions) (string, error) {
	if !opts.once || opts.prompt != "" {
		return opts.prompt, nil
	}
	raw, err := readAllContext(ctx, reader, maxAgentPromptBytes+1)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return "", err
		}
		return "", fmt.Errorf("read prompt from stdin: %w", err)
	}
	if len(raw) > maxAgentPromptBytes {
		return "", fmt.Errorf("prompt on stdin exceeds %d KiB", maxAgentPromptBytes>>10)
	}
	prompt := strings.TrimSpace(string(raw))
	if prompt == "" {
		if opts.auto {
			return "", fmt.Errorf("--auto requires a clear prompt argument or piped stdin")
		}
		return "", fmt.Errorf("--once requires a prompt argument or piped stdin")
	}
	return prompt, nil
}

func setupAgentSandbox(opts agentCommandOptions, c *client, reader *bufio.Reader, out, stderr io.Writer, ui *agentUI) (*repoSandbox, error) {
	sandbox, err := newRepoSandbox(opts.dir, opts.rulebooksDir, c, reader, out, stderr, opts.yes, opts.jsonOut, opts.skills...)
	if err != nil {
		return nil, err
	}
	if err := sandbox.mountDocs(opts.docs); err != nil {
		sandbox.close()
		return nil, err
	}
	sandbox.ui = ui
	sandbox.autoApprove = opts.auto
	sandbox.readOnly = opts.readOnly
	return sandbox, nil
}

type replCommandAction int

const (
	replActionNotCommand replCommandAction = iota
	replActionContinue
	replActionExit
)

type agentREPL struct {
	hc           *harnestClient
	sandbox      *repoSandbox
	ui           *agentUI
	out          io.Writer
	stderr       io.Writer
	model        string
	jsonOut      bool
	sessionID    string
	lastThoughts []string
	history      []string
}

func (r *agentREPL) recordHistory(input string) {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" || trimmed == "/exit" || trimmed == "/quit" {
		return
	}
	if len(r.history) > 0 && r.history[len(r.history)-1] == trimmed {
		return
	}
	r.history = append(r.history, trimmed)
}

func (r *agentREPL) readPromptLine(ctx context.Context) (string, error) {
	lr := r.sandbox.activeLineReader()
	if lr.hasTTY() {
		r.ui.StopSpinner()
		if !r.jsonOut && r.stderr != nil {
			fmt.Fprintln(r.stderr)
		}
		return lr.ReadPrompt(ctx, r.ui.PromptPrefix(), r.ui.PromptWidth(), r.history)
	}
	r.ui.PrintPrompt()
	return lr.ReadLine(ctx)
}

func (r *agentREPL) cleanupSession(ctx context.Context, id string) {
	if id == "" {
		return
	}
	r.ui.StopSpinner()
	if !r.jsonOut && r.stderr != nil && ctx.Err() != nil {
		fmt.Fprintln(r.stderr)
	}
	delErr := r.hc.deleteSession(id)
	if r.jsonOut || r.stderr == nil {
		return
	}
	if delErr != nil {
		r.ui.PrintWarning(fmt.Sprintf("Warning: failed to delete agent session: %v", delErr))
		return
	}
	r.ui.PrintStatusNote("Session cleared.")
}

func (r *agentREPL) runOnce(ctx context.Context, prompt string) error {
	turn, err := r.hc.runTurn(ctx, r.sessionID, prompt, r.sandbox, r.ui)
	if err != nil {
		return err
	}
	if !r.jsonOut {
		return nil
	}
	payload := agentOnceJSON{
		SessionID:    r.sessionID,
		Model:        r.model,
		RepoRoot:     r.sandbox.repoRoot,
		RulebooksDir: r.sandbox.rulebooksRel,
		Skills:       r.sandbox.skillSlugs(),
		Docs:         r.sandbox.docSlugs(),
		Output:       turn.Output,
		Thinking:     turn.Thinking,
		ToolCalls:    turn.ToolCalls,
		Proposed:     r.sandbox.proposed,
	}
	return encodeJSON(r.out, payload)
}

func (r *agentREPL) runInteractive(ctx context.Context, initialPrompt string) error {
	r.ui.PrintBanner(r.sandbox.repoRoot, r.sandbox.rulebooksRel, r.model, r.sandbox.skillSlugs(), r.sandbox.docSlugs())

	if initialPrompt != "" {
		r.recordHistory(initialPrompt)
		if err := r.executeTurn(ctx, initialPrompt); err != nil {
			return err
		}
	}

	for {
		done, err := r.stepInteractive(ctx)
		if err != nil {
			return err
		}
		if done {
			return nil
		}
	}
}

func (r *agentREPL) executeTurn(ctx context.Context, prompt string) error {
	turnCtx, cancelTurn := context.WithCancel(ctx)
	defer cancelTurn()
	unregister := registerTurnInterrupt(cancelTurn)
	defer unregister()

	turn, err := r.hc.runTurn(turnCtx, r.sessionID, prompt, r.sandbox, r.ui)
	if err != nil {
		if errors.Is(err, context.Canceled) && ctx.Err() == nil {
			return r.recoverInterruptedTurn(ctx, turn)
		}
		var expired *expiredClientToolError
		if errors.As(err, &expired) {
			return r.recoverExpiredClientTool(ctx, prompt, expired)
		}
		return err
	}
	r.lastThoughts = turn.ThinkingBlocks
	return nil
}

func (r *agentREPL) recoverExpiredClientTool(ctx context.Context, prompt string, expired *expiredClientToolError) error {
	r.ui.StopSpinner()
	if r.jsonOut {
		return expired
	}
	r.ui.PrintWarning(expired.headline())
	if r.confirmAskAgain(ctx) {
		return r.executeTurn(ctx, prompt)
	}
	r.ui.PrintStatusNote("Type your next message when you're ready.")
	return nil
}

func (r *agentREPL) confirmAskAgain(ctx context.Context) bool {
	if r.out == nil || r.sandbox == nil {
		return false
	}
	r.ui.PrintConfirmPrompt(r.out, "Ask", "again", false)
	raw, err := r.sandbox.readQuestionAnswer(ctx)
	if err != nil {
		return false
	}
	ans := strings.ToLower(strings.TrimSpace(raw))
	return ans == "y" || ans == "yes"
}

func (r *agentREPL) recoverInterruptedTurn(ctx context.Context, turn *agentTurnResult) error {
	r.ui.StopSpinner()
	if turn != nil && turn.StreamedText && r.out != nil {
		fmt.Fprintln(r.out)
	}
	if !r.jsonOut && r.stderr != nil {
		fmt.Fprintln(r.stderr)
	}
	if turn != nil && turn.PendingTool {
		if err := r.rotateInterruptedSession(ctx); err != nil {
			return err
		}
		r.ui.PrintStatusNote("Interrupted — started a fresh session; type your next message (Ctrl+C at prompt to exit).")
		return nil
	}
	r.ui.PrintStatusNote("Interrupted — type a correction or follow-up (Ctrl+C at prompt to exit).")
	return nil
}

func (r *agentREPL) rotateInterruptedSession(ctx context.Context) error {
	if r.sessionID != "" {
		_ = r.hc.deleteSession(r.sessionID)
		r.sessionID = ""
	}
	newID, err := r.hc.createSession(ctx)
	if err != nil {
		return err
	}
	r.sessionID = newID
	return nil
}

func (r *agentREPL) stepInteractive(ctx context.Context) (bool, error) {
	if err := ctx.Err(); err != nil {
		return true, err
	}
	line, readErr := r.readPromptLine(ctx)
	if readErr != nil && readErr != io.EOF {
		return true, readErr
	}
	input := strings.TrimSpace(line)
	if input == "" {
		return r.handleEmptyInput(readErr == io.EOF), nil
	}
	r.recordHistory(input)
	action, err := r.handleREPLCommand(ctx, input)
	if err != nil {
		return true, err
	}
	if action != replActionNotCommand {
		return action == replActionExit || readErr == io.EOF, nil
	}
	if err := r.executeTurn(ctx, input); err != nil {
		return true, err
	}
	return readErr == io.EOF, nil
}

func (r *agentREPL) handleEmptyInput(eof bool) bool {
	if !eof {
		return false
	}
	if r.stderr != nil {
		fmt.Fprintln(r.stderr)
	}
	return true
}

func (r *agentREPL) handleREPLCommand(ctx context.Context, input string) (replCommandAction, error) {
	switch input {
	case "/exit", "/quit":
		return replActionExit, nil
	case "/help":
		r.ui.PrintHelp()
		return replActionContinue, nil
	case "/thoughts", "/thinking show":
		r.ui.PrintExpandedThoughts(r.lastThoughts)
		return replActionContinue, nil
	case "/thinking":
		r.ui.showThinking = !r.ui.showThinking
		r.ui.PrintThinkingModeChanged()
		return replActionContinue, nil
	case "/clear":
		if err := r.resetSession(ctx); err != nil {
			return replActionExit, err
		}
		return replActionContinue, nil
	default:
		if r.handlePatchREPLCommand(input) {
			return replActionContinue, nil
		}
		return replActionNotCommand, nil
	}
}

func (r *agentREPL) handlePatchREPLCommand(input string) bool {
	switch input {
	case "/changes", "/patches":
		hasPatches := r.sandbox.patchStore != nil && r.sandbox.patchStore.combinedGitPatch() != ""
		r.ui.PrintSessionChanges(r.sandbox.proposed, len(r.sandbox.undoStack), hasPatches)
		return true
	case "/undo":
		r.handleUndoCommand()
		return true
	default:
		return r.tryHandlePatchSaveCommand(input)
	}
}

func (r *agentREPL) handleUndoCommand() {
	reverted, err := r.sandbox.undoLastApplied()
	if err != nil {
		r.ui.PrintWarning(err.Error())
		return
	}
	r.ui.PrintLocalToolSuccess("reverted", strings.Join(reverted, ", "))
}

func (r *agentREPL) tryHandlePatchSaveCommand(input string) bool {
	var rest string
	switch {
	case input == "/patch save" || input == "/changes save":
		rest = ""
	case strings.HasPrefix(input, "/patch save "):
		rest = strings.TrimSpace(strings.TrimPrefix(input, "/patch save "))
	case strings.HasPrefix(input, "/changes save "):
		rest = strings.TrimSpace(strings.TrimPrefix(input, "/changes save "))
	default:
		return false
	}
	savedRel, err := r.sandbox.saveSessionPatch(rest)
	if err != nil {
		r.ui.PrintWarning(err.Error())
		return true
	}
	r.ui.PrintLocalToolSuccess("saved patch", fmt.Sprintf("%s (apply with: git apply %s)", savedRel, savedRel))
	return true
}

func (r *agentREPL) resetSession(ctx context.Context) error {
	oldID := r.sessionID
	r.sessionID = ""
	r.lastThoughts = nil
	r.sandbox.clearUserURLs()
	r.cleanupSession(ctx, oldID)
	r.ui.StartSpinner("Starting fresh session...")
	newID, err := r.hc.createSession(ctx)
	r.ui.StopSpinner()
	if err != nil {
		return err
	}
	r.sessionID = newID
	r.ui.PrintStatusNote("Started a fresh ephemeral session.")
	return nil
}

func attachInteractiveTTY(sandbox *repoSandbox, opts agentCommandOptions, ui *agentUI, in io.Reader, stderr io.Writer) {
	if opts.once || opts.jsonOut || !ui.stderrTTY {
		return
	}
	if tty := newTTYLineEditor(in, stderr); tty != nil {
		sandbox.activeLineReader().attachTTY(tty)
	}
}

func runAgentSession(ctx context.Context, opts agentCommandOptions, initialPrompt string, in io.Reader, reader *bufio.Reader, out, stderr io.Writer) error {
	c, err := resolveClient(opts.cf)
	if err != nil {
		return err
	}

	ui := newAgentUI(out, stderr, opts.jsonOut, opts.thinking)
	ui.onceMode = opts.once
	defer ui.StopSpinner()

	sandbox, err := setupAgentSandbox(opts, &c, reader, out, stderr, ui)
	if err != nil {
		return err
	}
	defer sandbox.close()
	attachInteractiveTTY(sandbox, opts, ui, in, stderr)

	hc := newHarnestClient(c, opts.model)
	hc.autoApprove = opts.auto
	hc.readOnly = opts.readOnly
	hc.maxTurns = opts.maxTurns
	defer hc.close()

	ui.StartSpinner("Connecting to Threadify agent...")
	sessionID, err := hc.createSession(ctx)
	ui.StopSpinner()
	if err != nil {
		return err
	}

	repl := &agentREPL{
		hc:        hc,
		sandbox:   sandbox,
		ui:        ui,
		out:       out,
		stderr:    stderr,
		model:     opts.model,
		jsonOut:   opts.jsonOut,
		sessionID: sessionID,
	}
	defer func() {
		repl.cleanupSession(ctx, repl.sessionID)
	}()

	if opts.once {
		return repl.runOnce(ctx, initialPrompt)
	}
	return repl.runInteractive(ctx, initialPrompt)
}

func runAgentCommand(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) error {
	if isAgentHelpArgs(args) {
		return writeWrappedHelp(out, agentHelp)
	}

	opts, err := parseAgentFlags(args, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	reader := bufio.NewReader(in)
	initialPrompt, err := resolveInitialPrompt(ctx, reader, opts)
	if err != nil {
		return err
	}
	return runAgentSession(ctx, opts, initialPrompt, in, reader, out, stderr)
}

// readAllContext reads up to limit bytes from r while returning immediately if
// ctx is canceled (for example on Ctrl+C while --once waits for stdin).
func readAllContext(ctx context.Context, r io.Reader, limit int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	type result struct {
		data []byte
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		data, err := io.ReadAll(io.LimitReader(r, limit))
		ch <- result{data: data, err: err}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-ch:
		return res.data, res.err
	}
}

// --- Harnest HTTP & SSE Client ---

type harnestClient struct {
	c           client
	model       string
	autoApprove bool
	readOnly    bool
	maxTurns    int
	transport   *http.Transport
	jsonHTTP    *http.Client
	streamHTTP  *http.Client
	cleanupHTTP *http.Client
}

func rejectRedirects(_ *http.Request, _ []*http.Request) error {
	return http.ErrUseLastResponse
}

func newHarnestClient(c client, model string) *harnestClient {
	var tr *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		tr = base.Clone()
	} else {
		tr = &http.Transport{}
	}
	dialTimeout := 30 * time.Second
	if c.timeout > 0 && c.timeout < dialTimeout {
		dialTimeout = c.timeout
	}
	tr.DialContext = (&net.Dialer{
		Timeout:   dialTimeout,
		KeepAlive: 30 * time.Second,
	}).DialContext
	tr.TLSHandshakeTimeout = 15 * time.Second
	tr.ResponseHeaderTimeout = c.timeout

	return &harnestClient{
		c:         c,
		model:     model,
		transport: tr,
		jsonHTTP: &http.Client{
			Timeout:       c.timeout,
			Transport:     tr,
			CheckRedirect: rejectRedirects,
		},
		// SSE streaming uses dial + response-header timeouts (and ctx cancellation),
		// never a total client timeout that would cut off long-running streams.
		streamHTTP: &http.Client{
			Timeout:       0,
			Transport:     tr,
			CheckRedirect: rejectRedirects,
		},
		cleanupHTTP: &http.Client{
			Timeout:       sessionCleanupTimeout,
			Transport:     tr,
			CheckRedirect: rejectRedirects,
		},
	}
}

func (hc *harnestClient) close() {
	if hc.transport != nil {
		hc.transport.CloseIdleConnections()
	}
}

func (hc *harnestClient) newRequest(ctx context.Context, method, subPath, accept string, body []byte) (*http.Request, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, hc.c.base+"/api/harnest"+subPath, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-API-Key", hc.c.key)
	req.Header.Set("User-Agent", "threadify")
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if hc.model != "" {
		req.Header.Set("X-Threadify-Agent-Model", hc.model)
	}
	return req, nil
}

type expiredClientToolError struct {
	toolName string
	detail   string
}

func (e *expiredClientToolError) headline() string {
	if e.toolName == "ask_question" {
		return "That question expired before your answer was sent."
	}
	return "That prompt expired before your response was sent."
}

func (e *expiredClientToolError) Error() string {
	return e.headline() + " Ask again to continue."
}

func isClientToolExpiredDetail(detail string) bool {
	lower := strings.ToLower(detail)
	return strings.Contains(lower, "client tool") || strings.Contains(lower, "expired")
}

func (hc *harnestClient) formatClientToolHTTPError(toolName string, status int, body []byte) error {
	detail := extractAgentErrorDetail(body, hc.c.key)
	if status == http.StatusNotFound || (status == http.StatusConflict && isClientToolExpiredDetail(detail)) {
		return &expiredClientToolError{toolName: toolName, detail: detail}
	}
	return hc.formatHTTPError(status, body)
}

func (hc *harnestClient) formatHTTPError(status int, body []byte) error {
	detail := extractAgentErrorDetail(body, hc.c.key)
	if status >= 300 && status < 400 {
		return fmt.Errorf("Engine returned HTTP %d redirect; redirects are not allowed", status)
	}
	if status == http.StatusNotFound && isClientToolExpiredDetail(detail) {
		return &expiredClientToolError{detail: detail}
	}
	switch status {
	case http.StatusUnauthorized:
		return formatAgentDetailError("authentication failed (HTTP 401)", detail, "run `threadify login` or check THREADIFY_API_KEY")
	case http.StatusForbidden:
		return formatAgentDetailError("permission denied (HTTP 403)", detail, "ensure your API key has agent access")
	case http.StatusNotFound, http.StatusBadGateway, http.StatusServiceUnavailable:
		return formatAgentDetailError(fmt.Sprintf("Threadify agent is unavailable (HTTP %d)", status), detail, "ensure the Engine was started with --with-agent and ai.enabled is true (`threadify ai status`)")
	default:
		return &httpError{Status: status, Body: redact(string(body), hc.c.key)}
	}
}

func formatAgentDetailError(prefix, detail, hint string) error {
	if detail != "" {
		return fmt.Errorf("%s: %s — %s", prefix, detail, hint)
	}
	return fmt.Errorf("%s — %s", prefix, hint)
}

func extractAgentErrorDetail(body []byte, key string) string {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return ""
	}
	var env struct {
		Detail  string `json:"detail"`
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(trimmed, &env) == nil {
		for _, candidate := range []string{env.Detail, env.Message, env.Error} {
			if s := strings.TrimSpace(candidate); s != "" {
				return redact(s, key)
			}
		}
	}
	return redact(string(trimmed), key)
}

func (hc *harnestClient) sessionState() map[string]any {
	state := map[string]any{
		"title":     "CLI session",
		"source":    "threadify-cli",
		"ephemeral": true,
	}
	if hc.readOnly {
		state["read_only"] = true
	} else if hc.autoApprove {
		state["auto_approve"] = true
	}
	if hc.maxTurns > 0 {
		state["max_turns"] = hc.maxTurns
	}
	return state
}

func (hc *harnestClient) createSession(ctx context.Context) (string, error) {
	payload := map[string]any{"state": hc.sessionState()}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	req, err := hc.newRequest(ctx, http.MethodPost, "/sessions", "application/json", body)
	if err != nil {
		return "", err
	}
	resp, err := hc.jsonHTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("Engine agent session request failed: %w", errors.New(redact(err.Error(), hc.c.key)))
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxResponse {
		return "", fmt.Errorf("Engine response exceeds 16 MiB")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", hc.formatHTTPError(resp.StatusCode, data)
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(data, &created); err != nil {
		return "", fmt.Errorf("Engine returned invalid agent session JSON")
	}
	if strings.TrimSpace(created.ID) == "" {
		return "", fmt.Errorf("Engine returned an agent session without an ID")
	}
	return created.ID, nil
}

// deleteSession deletes the ephemeral session using a fresh background context
// with a 5-second timeout so cleanup still completes after SIGINT/SIGTERM.
func (hc *harnestClient) deleteSession(sessionID string) error {
	cleanupCtx, cancel := context.WithTimeout(context.Background(), sessionCleanupTimeout)
	defer cancel()

	req, err := hc.newRequest(cleanupCtx, http.MethodDelete, "/sessions/"+url.PathEscape(sessionID), "application/json", nil)
	if err != nil {
		return err
	}
	resp, err := hc.cleanupHTTP.Do(req)
	if err != nil {
		return errors.New(redact(err.Error(), hc.c.key))
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode == http.StatusNotFound || (resp.StatusCode >= 200 && resp.StatusCode < 300) {
		return nil
	}
	return hc.formatHTTPError(resp.StatusCode, data)
}

func (hc *harnestClient) submitClientTool(ctx context.Context, toolName, pendingID string, output any) (harnestEvent, error) {
	body, err := json.Marshal(map[string]any{"output": output})
	if err != nil {
		return harnestEvent{}, err
	}
	req, err := hc.newRequest(ctx, http.MethodPost, "/client-tools/"+url.PathEscape(pendingID), "application/json", body)
	if err != nil {
		return harnestEvent{}, err
	}
	resp, err := hc.jsonHTTP.Do(req)
	if err != nil {
		return harnestEvent{}, fmt.Errorf("Engine client-tool request failed: %w", errors.New(redact(err.Error(), hc.c.key)))
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return harnestEvent{}, err
	}
	if len(data) > maxResponse {
		return harnestEvent{}, fmt.Errorf("Engine response exceeds 16 MiB")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return harnestEvent{}, hc.formatClientToolHTTPError(toolName, resp.StatusCode, data)
	}
	var ev harnestEvent
	if err := json.Unmarshal(data, &ev); err != nil {
		return harnestEvent{}, fmt.Errorf("Engine returned invalid client-tool continuation JSON")
	}
	return ev, nil
}

type runningServerTool struct {
	key  string
	name string
}

type agentTurnState struct {
	hc        *harnestClient
	sandbox   *repoSandbox
	ui        *agentUI
	turnStart time.Time

	pendingText   strings.Builder
	streamedRaw   strings.Builder
	streamedToOut bool
	hadToolCall   bool
	finalOutput   string
	mdStream      *markdownStreamRenderer

	thinkingStream     *thinkingStreamState
	thinkingElapsed    time.Duration
	collapsedHintShown bool
	allThinking        []string
	seenThinking       map[string]bool
	seenPlans          map[string]bool
	seenServerRes      map[string]bool
	sseResByName       map[string]int
	runningServer      []runningServerTool

	toolCalls []agentToolCallLog
	pending   *harnestClientTool
	completed bool
}

func newAgentTurnState(hc *harnestClient, sandbox *repoSandbox, ui *agentUI, turnStart time.Time) *agentTurnState {
	return &agentTurnState{
		hc:             hc,
		sandbox:        sandbox,
		ui:             ui,
		turnStart:      turnStart,
		thinkingStream: newThinkingStream(ui),
		seenThinking:   map[string]bool{},
		seenPlans:      map[string]bool{},
		seenServerRes:  map[string]bool{},
		sseResByName:   map[string]int{},
	}
}

func (hc *harnestClient) startTurnRequest(ctx context.Context, sessionID, prompt string) (*http.Response, error) {
	payload := map[string]any{
		"input":     prompt,
		"sessionId": sessionID,
		"stream":    true,
		"metadata": map[string]any{
			"source": "threadify-cli",
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := hc.newRequest(ctx, http.MethodPost, "/responses", "text/event-stream", body)
	if err != nil {
		return nil, err
	}
	resp, err := hc.streamHTTP.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("Engine agent request failed: %w", errors.New(redact(err.Error(), hc.c.key)))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
		_ = resp.Body.Close()
		return nil, hc.formatHTTPError(resp.StatusCode, data)
	}
	return resp, nil
}

func (hc *harnestClient) runTurn(ctx context.Context, sessionID, prompt string, sandbox *repoSandbox, ui *agentUI) (*agentTurnResult, error) {
	if ui == nil {
		ui = newAgentUI(nil, nil, false, false)
	}
	if sandbox != nil {
		sandbox.recordUserURLs(prompt)
	}
	turnStart := time.Now()
	defer ui.StopSpinner()

	// Immediate visual feedback right after Enter, before waiting on network I/O.
	ui.StartSpinner("Thinking...")

	resp, err := hc.startTurnRequest(ctx, sessionID, prompt)
	if err != nil {
		return nil, err
	}

	state := newAgentTurnState(hc, sandbox, ui, turnStart)
	if err := state.consumeInitialResponse(ctx, resp); err != nil {
		return state.result(), err
	}
	if err := state.runClientToolContinuations(ctx); err != nil {
		return state.result(), err
	}
	return state.result(), nil
}

func (s *agentTurnState) result() *agentTurnResult {
	return &agentTurnResult{
		Output:         s.finalOutput,
		Thinking:       strings.Join(s.allThinking, "\n\n"),
		ThinkingBlocks: s.allThinking,
		ToolCalls:      s.toolCalls,
		PendingTool:    s.pending != nil,
		StreamedText:   s.streamedToOut,
	}
}

func (s *agentTurnState) recordThinking(text string, alreadyRendered bool) {
	norm := strings.TrimSpace(text)
	if norm == "" || s.seenThinking[norm] {
		return
	}
	s.seenThinking[norm] = true
	s.allThinking = append(s.allThinking, norm)
	if !alreadyRendered && s.ui.showThinking {
		s.ui.PrintThinkingBlock(norm)
	}
}

func (s *agentTurnState) finishSSEThinking() {
	if text, elapsed := s.thinkingStream.Finish(); text != "" {
		s.thinkingElapsed += elapsed
		s.recordThinking(text, s.ui.showThinking)
	}
}

func (s *agentTurnState) emitCollapsedThinkingHint() {
	if s.ui.showThinking || s.collapsedHintShown || len(s.allThinking) == 0 {
		return
	}
	s.collapsedHintShown = true
	s.ui.PrintCollapsedThinking(len(s.allThinking), s.thinkingElapsed)
}

func (s *agentTurnState) flushPendingTextAsPlan() {
	if s.pendingText.Len() == 0 {
		return
	}
	plan := strings.TrimSpace(s.pendingText.String())
	s.pendingText.Reset()
	if plan == "" || s.seenPlans[plan] {
		return
	}
	s.seenPlans[plan] = true
	s.ui.PrintPlan(plan)
}

func (s *agentTurnState) removeRunningServerTool(key, name string) {
	idx := s.findRunningServerTool(key, name)
	if idx >= 0 {
		s.runningServer = append(s.runningServer[:idx], s.runningServer[idx+1:]...)
	}
}

func (s *agentTurnState) findRunningServerTool(key, name string) int {
	if key != "" {
		for i, rt := range s.runningServer {
			if rt.key == key {
				return i
			}
		}
	}
	if name != "" {
		for i, rt := range s.runningServer {
			if rt.name == name {
				return i
			}
		}
	}
	return -1
}

func (s *agentTurnState) flushRunningServerTools() {
	for _, rt := range s.runningServer {
		s.ui.PrintServerToolStart(rt.name)
		s.toolCalls = append(s.toolCalls, agentToolCallLog{Name: rt.name, OK: true})
	}
	s.runningServer = s.runningServer[:0]
}

func (s *agentTurnState) writeDirectChunk(chunk string) {
	if chunk == "" {
		return
	}
	s.streamedRaw.WriteString(chunk)
	if s.ui.jsonOut || s.ui.out == nil {
		return
	}
	if s.mdStream != nil {
		s.mdStream.Write(chunk)
	} else {
		_, _ = io.WriteString(s.ui.out, chunk)
	}
}

func (s *agentTurnState) beginDirectStream() {
	if s.streamedToOut {
		return
	}
	s.finishSSEThinking()
	s.emitCollapsedThinkingHint()
	s.streamedToOut = true
	if !s.ui.jsonOut && s.ui.out != nil {
		s.ui.PrintAssistantHeader(time.Since(s.turnStart))
		if s.ui.outStyle.enabled {
			s.mdStream = newMarkdownStreamRenderer(s.ui.out, s.ui.outStyle)
		}
	}
	if s.pendingText.Len() > 0 {
		chunk := s.pendingText.String()
		s.pendingText.Reset()
		s.writeDirectChunk(chunk)
	}
}

func (s *agentTurnState) finishMarkdownStream(requireNonEmpty bool) {
	if s.mdStream != nil {
		s.mdStream.Flush()
		s.mdStream = nil
	}
	if s.ui.jsonOut || s.ui.out == nil {
		return
	}
	raw := s.streamedRaw.String()
	if requireNonEmpty && len(raw) == 0 {
		return
	}
	if !strings.HasSuffix(raw, "\n") {
		_, _ = io.WriteString(s.ui.out, "\n")
	}
}

func (s *agentTurnState) processOutputBatch(output any, fallback string, isCompleted bool) parsedOutputBatch {
	batch := parseOutputItems(output, fallback, isCompleted)
	if batch.HasBoundary {
		s.hadToolCall = true
	}
	seenByNameInOutput := map[string]int{}
	for _, item := range batch.Events {
		s.applyParsedOutputEvent(item, seenByNameInOutput)
	}
	return batch
}

func (s *agentTurnState) applyParsedOutputEvent(item parsedOutputEvent, seenByNameInOutput map[string]int) {
	switch item.Kind {
	case parsedEventThinking:
		s.recordThinking(item.Text, false)
	case parsedEventPlan:
		if !s.seenPlans[item.Text] {
			s.seenPlans[item.Text] = true
			s.ui.PrintPlan(item.Text)
		}
	case parsedEventServerTool:
		s.recordParsedServerTool(item.Tool, seenByNameInOutput)
	}
}

func (s *agentTurnState) recordParsedServerTool(ev parsedToolEvent, seenByNameInOutput map[string]int) {
	if strings.HasPrefix(ev.Key, "idx:") {
		seenByNameInOutput[ev.Name]++
		if seenByNameInOutput[ev.Name] <= s.sseResByName[ev.Name] {
			return
		}
	}
	if s.seenServerRes[ev.Key] {
		return
	}
	s.seenServerRes[ev.Key] = true
	s.removeRunningServerTool(ev.Key, ev.Name)
	s.toolCalls = append(s.toolCalls, agentToolCallLog{Name: ev.Name, OK: ev.OK})
	s.ui.PrintServerToolResult(ev.Name, ev.OK)
}

func (s *agentTurnState) resolveFinalText(batch parsedOutputBatch) string {
	if batch.FinalText != "" {
		return batch.FinalText
	}
	if s.streamedToOut && !s.hadToolCall {
		return strings.TrimSpace(s.streamedRaw.String())
	}
	if s.pendingText.Len() > 0 {
		return strings.TrimSpace(s.pendingText.String())
	}
	return ""
}

func (s *agentTurnState) emitFinalResponse(batch parsedOutputBatch) {
	text := s.resolveFinalText(batch)
	if s.streamedToOut && !s.hadToolCall {
		s.finalizeDirectStream(text)
		return
	}
	s.pendingText.Reset()
	s.finalOutput = text
	s.emitCollapsedThinkingHint()
	if text != "" {
		s.ui.PrintAssistantHeader(time.Since(s.turnStart))
		s.ui.PrintAssistantMessage(text)
	}
}

func (s *agentTurnState) finalizeDirectStream(text string) {
	s.appendUnstreamedSuffix(text)
	s.finishMarkdownStream(true)
	if text != "" {
		s.finalOutput = text
	} else {
		s.finalOutput = strings.TrimSpace(s.streamedRaw.String())
	}
}

func (s *agentTurnState) appendUnstreamedSuffix(text string) {
	cur := s.streamedRaw.String()
	switch {
	case text == "" || strings.TrimSpace(cur) == text:
		// Already streamed in full.
	case strings.HasPrefix(text, cur):
		s.writeDirectChunk(text[len(cur):])
	case strings.HasPrefix(text, strings.TrimSpace(cur)):
		trimmedCur := strings.TrimSpace(cur)
		s.writeDirectChunk(text[len(trimmedCur):])
	default:
		if cur != "" && !strings.HasSuffix(cur, "\n") {
			s.writeDirectChunk("\n")
		}
		s.writeDirectChunk(text)
	}
}

func (s *agentTurnState) handleEvent(ev harnestEvent) error {
	switch ev.Type {
	case "error":
		return s.handleErrorEvent(ev)
	case "response.thinking.delta":
		s.thinkingStream.OnDelta(ev.Delta)
	case "response.text.delta":
		s.handleTextDeltaEvent(ev)
	case "response.tool_call":
		s.handleToolCallEvent(ev)
	case "response.tool_result":
		s.handleToolResultEvent(ev)
	case "client_tool.requested":
		s.handleClientToolRequestedEvent(ev)
	case "response.completed":
		return s.handleCompletedEvent(ev)
	}
	return nil
}

func (s *agentTurnState) handleErrorEvent(ev harnestEvent) error {
	s.finishSSEThinking()
	s.ui.StopSpinner()
	msg := strings.TrimSpace(ev.Error)
	if msg == "" {
		msg = "agent returned an error"
	}
	return fmt.Errorf("agent error: %s", redact(msg, s.hc.c.key))
}

func (s *agentTurnState) handleTextDeltaEvent(ev harnestEvent) {
	if ev.Delta == "" {
		return
	}
	s.finishSSEThinking()
	if s.streamedToOut {
		s.writeDirectChunk(ev.Delta)
		return
	}
	s.pendingText.WriteString(ev.Delta)
	if !s.hadToolCall && (s.pendingText.Len() >= sseStreamFlushThreshold || strings.Contains(s.pendingText.String(), "\n\n")) {
		s.beginDirectStream()
	}
}

func (s *agentTurnState) handleToolCallEvent(ev harnestEvent) {
	s.finishSSEThinking()
	if s.streamedToOut {
		s.finishMarkdownStream(false)
		s.streamedToOut = false
		s.streamedRaw.Reset()
	}
	s.hadToolCall = true
	s.flushPendingTextAsPlan()
	if ev.Name != "" && !isLocalClientTool(ev.Name) {
		key := firstNonEmpty(ev.CallID, ev.ID)
		s.runningServer = append(s.runningServer, runningServerTool{key: key, name: ev.Name})
		s.ui.StartSpinner("Running " + ev.Name + "...")
	}
}

func (s *agentTurnState) handleToolResultEvent(ev harnestEvent) {
	s.finishSSEThinking()
	s.hadToolCall = true
	if ev.Name == "" || isLocalClientTool(ev.Name) {
		return
	}
	key := firstNonEmpty(ev.CallID, ev.ID)
	payload := ev.Output
	if payload == nil {
		payload = ev.Result
	}
	ok := isToolResultOK(nil, payload)
	s.removeRunningServerTool(key, ev.Name)
	if !s.markServerToolResultSeen(key, ev.Name) {
		return
	}
	s.toolCalls = append(s.toolCalls, agentToolCallLog{Name: ev.Name, OK: ok})
	s.ui.PrintServerToolResult(ev.Name, ok)
	s.ui.StartSpinner("Thinking...")
}

func (s *agentTurnState) markServerToolResultSeen(key, name string) bool {
	if key == "" {
		s.sseResByName[name]++
		return true
	}
	if s.seenServerRes[key] {
		return false
	}
	s.seenServerRes[key] = true
	return true
}

func (s *agentTurnState) handleClientToolRequestedEvent(ev harnestEvent) {
	s.finishSSEThinking()
	s.hadToolCall = true
	s.flushPendingTextAsPlan()
	if ev.ClientTool != nil {
		ct := *ev.ClientTool
		if ct.Arguments == nil {
			ct.Arguments = map[string]any{}
		}
		s.pending = &ct
	}
}

func requiredActionToClientTool(action *harnestRequiredAction) (*harnestClientTool, error) {
	if action == nil || action.Type != "client_tool" || action.ID == "" || action.Name == "" {
		return nil, fmt.Errorf("agent requested an unsupported or incomplete client action")
	}
	args := action.Arguments
	if args == nil {
		args = map[string]any{}
	}
	return &harnestClientTool{
		ID:        action.ID,
		CallID:    action.CallID,
		Name:      action.Name,
		Arguments: args,
	}, nil
}

func (s *agentTurnState) incompleteResponseError(ev harnestEvent) error {
	msg := strings.TrimSpace(ev.Error)
	if msg != "" {
		return fmt.Errorf("agent failed: %s", redact(msg, s.hc.c.key))
	}
	return fmt.Errorf("agent did not complete the response (status: %s)", ev.Status)
}

func (s *agentTurnState) handleCompletedEvent(ev harnestEvent) error {
	s.completed = true
	s.finishSSEThinking()
	switch ev.Status {
	case "requires_action":
		next, err := requiredActionToClientTool(ev.RequiredAction)
		if err != nil {
			return err
		}
		s.hadToolCall = true
		s.flushPendingTextAsPlan()
		s.processOutputBatch(ev.Output, "", false)
		s.flushRunningServerTools()
		s.ui.StopSpinner()
		s.pending = next
		return nil
	case "completed":
		s.pending = nil
		batch := s.processOutputBatch(ev.Output, ev.OutputText, true)
		s.flushRunningServerTools()
		s.ui.StopSpinner()
		s.emitFinalResponse(batch)
		return nil
	default:
		s.ui.StopSpinner()
		return s.incompleteResponseError(ev)
	}
}

func (s *agentTurnState) consumeInitialResponse(ctx context.Context, resp *http.Response) error {
	contentType := strings.ToLower(resp.Header.Get("Content-Type"))
	var streamErr error
	if strings.HasPrefix(contentType, "application/json") {
		streamErr = s.consumeJSONResponse(resp.Body)
	} else {
		streamErr = s.consumeSSEResponse(resp.Body)
	}
	if streamErr != nil {
		s.ui.StopSpinner()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return streamErr
	}
	if !s.completed {
		s.ui.StopSpinner()
		return fmt.Errorf("agent stream ended before the response completed")
	}
	return nil
}

func (s *agentTurnState) consumeJSONResponse(body io.ReadCloser) error {
	data, err := io.ReadAll(io.LimitReader(body, maxResponse+1))
	_ = body.Close()
	if err != nil {
		return err
	}
	if len(data) > maxResponse {
		return fmt.Errorf("Engine response exceeds 16 MiB")
	}
	var ev harnestEvent
	if err := json.Unmarshal(data, &ev); err != nil {
		return fmt.Errorf("Engine returned invalid agent response JSON")
	}
	if ev.Type == "" {
		ev.Type = "response.completed"
	}
	return s.handleEvent(ev)
}

func (s *agentTurnState) consumeSSEResponse(body io.ReadCloser) error {
	defer func() { _ = body.Close() }()
	return readSSEFrames(body, func(frameData string) error {
		var ev harnestEvent
		if err := json.Unmarshal([]byte(frameData), &ev); err != nil {
			return fmt.Errorf("invalid SSE event JSON: %w", err)
		}
		return s.handleEvent(ev)
	})
}

func (s *agentTurnState) runClientToolContinuations(ctx context.Context) error {
	handled := map[string]bool{}
	for count := 0; s.pending != nil; count++ {
		if err := s.validateNextContinuation(ctx, count, handled); err != nil {
			return err
		}
		handled[s.pending.ID] = true
		if err := s.runSingleContinuation(ctx, s.pending, count); err != nil {
			return err
		}
	}
	return nil
}

func (s *agentTurnState) validateNextContinuation(ctx context.Context, count int, handled map[string]bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if count >= maxClientToolContinuations {
		return fmt.Errorf("agent exceeded maximum client tool continuations (%d)", maxClientToolContinuations)
	}
	if handled[s.pending.ID] {
		return fmt.Errorf("agent repeated client tool request ID %q", s.pending.ID)
	}
	return nil
}

func (s *agentTurnState) runSingleContinuation(ctx context.Context, tool *harnestClientTool, count int) error {
	s.ui.StopSpinner()
	toolOut := s.sandbox.execute(ctx, tool.Name, tool.Arguments)
	if remaining := maxClientToolContinuations - (count + 1); remaining > 0 && remaining <= clientToolContinuationWarnAt && toolOut != nil {
		toolOut["budget_warning"] = fmt.Sprintf(
			"Client tool budget low (%d calls remaining in this turn). Stop exploring and submit your pending proposals (propose_rulebook / propose_code_change) or concise final summary now.",
			remaining,
		)
	}
	okVal, _ := toolOut["ok"].(bool)
	s.toolCalls = append(s.toolCalls, agentToolCallLog{Name: tool.Name, OK: okVal})

	if err := ctx.Err(); err != nil {
		return err
	}

	waitLabel := "Thinking..."
	if tool.Name == "ask_question" {
		waitLabel = "Continuing with your answer..."
	}
	s.ui.StartSpinner(waitLabel)

	res, err := s.hc.submitClientTool(ctx, tool.Name, tool.ID, toolOut)
	s.ui.StopSpinner()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	return s.applyContinuationResult(res)
}

func (s *agentTurnState) applyContinuationResult(res harnestEvent) error {
	switch res.Status {
	case "requires_action":
		next, err := requiredActionToClientTool(res.RequiredAction)
		if err != nil {
			return err
		}
		s.processOutputBatch(res.Output, "", false)
		s.pending = next
		return nil
	case "completed":
		s.pending = nil
		batch := s.processOutputBatch(res.Output, res.OutputText, true)
		s.emitFinalResponse(batch)
		return nil
	default:
		return s.incompleteResponseError(res)
	}
}

type sseFrameReader struct {
	dataLines  []string
	frameBytes int
	onFrame    func(data string) error
}

func (r *sseFrameReader) flush() error {
	if len(r.dataLines) == 0 {
		return nil
	}
	payload := strings.Join(r.dataLines, "\n")
	r.dataLines = r.dataLines[:0]
	r.frameBytes = 0
	if strings.TrimSpace(payload) == "" {
		return nil
	}
	return r.onFrame(payload)
}

func (r *sseFrameReader) processSSELine(line string) error {
	trimmed := strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
	switch {
	case trimmed == "":
		return r.flush()
	case strings.HasPrefix(trimmed, ":"):
		// SSE comment line; ignore.
		return nil
	case strings.HasPrefix(trimmed, "data:"):
		val := strings.TrimLeft(trimmed[5:], " ")
		r.frameBytes += len(val) + 1
		if r.frameBytes > maxResponse {
			return fmt.Errorf("SSE frame exceeds 16 MiB")
		}
		r.dataLines = append(r.dataLines, val)
		return nil
	default:
		return nil
	}
}

// readSSEFrames parses Server-Sent Events split on \r\n\r\n or \n\n, supporting
// multi-line data: fields and trailing EOF frames while ignoring comments and
// event:/id:/retry: metadata lines.
func readSSEFrames(r io.Reader, onFrame func(data string) error) error {
	br := bufio.NewReader(r)
	reader := sseFrameReader{onFrame: onFrame}

	for {
		line, err := br.ReadString('\n')
		if err != nil && err != io.EOF {
			return err
		}
		if line != "" {
			if lineErr := reader.processSSELine(line); lineErr != nil {
				return lineErr
			}
		}
		if err == io.EOF {
			return reader.flush()
		}
	}
}
