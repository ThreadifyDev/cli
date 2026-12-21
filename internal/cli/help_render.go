package cli

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// overview is the short page shown by `threadify` and `threadify help`.
// The complete command reference (the help constant) is `threadify help all`.
const overview = `Threadify CLI

Write rules for your processes, test them against real threads, and ship
them to your Threadify Engine.

Usage
  threadify <command> <subcommand> [flags]

Get started
  login         Sign in to an Engine (you approve it in your browser)
  whoami        Show who you're signed in as
  logout        Remove the saved login
  skills        Teach your coding agent to use Threadify

Build
  agent         Inspect a repo and draft rulebooks with the Threadify agent
  rule          Write, backtest and ship rulebooks
  job           Hosted jobs your rules can trigger
  profile       Define entity profiles
  webhook       Turn inbound webhooks into thread steps

Investigate
  threads       Find, inspect, verify and close threads
  profiles      Look up entity profile records
  instructions  Manage and run team instructions
  graphql       Run a GraphQL query against the Engine

Configure
  config        Engine URL and API key
  api-keys      Create, list and revoke API keys
  teams         List the teams you can use
  ai            Set up the Engine's AI model
  otel          Install the OpenTelemetry bridge (then use threadify-otel)
  rulebooks     Raw rulebook records (prefer rule for TypeScript rulebooks)

Learn more
  threadify help <command>                  Subcommands for one command
  threadify <command> <subcommand> --help   Flags for one subcommand
  threadify help all                        Every command and flag
  --json                                    JSON output for scripts
  https://docs.threadify.dev/cli
`

// groupSummaries gives each command group the one-line description used in
// the overview, so `threadify help <command>` opens with the same words.
var groupSummaries = map[string]string{
	"login":     "Sign in to an Engine (you approve it in your browser)",
	"whoami":    "Show who you're signed in as",
	"logout":    "Remove the saved login",
	"skills":    "Teach your coding agent to use Threadify",
	"agent":     "Inspect a repo and draft rulebooks with the Threadify agent",
	"threads":   "Find, inspect, verify and close threads",
	"profiles":  "Look up entity profile records",
	"graphql":   "Run a GraphQL query against the Engine",
	"config":    "Engine URL and API key",
	"rulebooks": "Raw rulebook records (prefer rule for TypeScript rulebooks)",
}

// connectionNotes explains how Engine-facing commands find their Engine and key.
const connectionNotes = `Engine-facing commands accept --api-url URL (--engine-url alias), --key and --timeout 30s.
API key: --key > saved login/config > THREADIFY_API_KEY. Login uses browser approval.
Engine URL: --api-url > THREADIFY_API_URL / THREADIFY_ENGINE_URL > cli.yaml.
CLI config: THREADIFY_CLI_CONFIG or $XDG_CONFIG_HOME/threadify/cli.yaml
(default $HOME/.config/threadify/cli.yaml; separate from server config.yaml).
`

// helpWidth is the column budget for wrapped help: $COLUMNS when it is a
// sensible terminal width, otherwise 100.
func helpWidth() int {
	if n, err := strconv.Atoi(strings.TrimSpace(os.Getenv("COLUMNS"))); err == nil && n >= 60 && n <= 240 {
		return n
	}
	return 100
}

// writeReference prints the full command reference with long usage lines
// wrapped under their command name.
func writeReference(w io.Writer) error {
	return writeWrappedHelp(w, help)
}

// renderHelpPage reflows a help page to width: hand-wrapped continuation
// lines rejoin their usage line before wrapping, and long prose lines wrap
// on word boundaries.
func renderHelpPage(page string, width int) string {
	var lines []string
	for _, line := range strings.Split(strings.TrimRight(page, "\n"), "\n") {
		trimmed := strings.TrimLeft(line, " ")
		isContinuation := len(line)-len(trimmed) >= 8 && trimmed != "" && strings.ContainsAny(trimmed[:1], "[(-<")
		if isContinuation && len(lines) > 0 && strings.HasPrefix(lines[len(lines)-1], "  threadify ") {
			lines[len(lines)-1] += " " + trimmed
			continue
		}
		lines = append(lines, line)
	}
	var b strings.Builder
	for _, line := range lines {
		switch {
		case strings.HasPrefix(line, "  threadify "):
			b.WriteString(wrapUsageLine(line, width))
		case len(line) > width:
			b.WriteString(wrapProse(line, width))
		default:
			b.WriteString(line)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// wrapProse word-wraps a plain line, keeping its leading indentation.
func wrapProse(line string, width int) string {
	trimmed := strings.TrimLeft(line, " ")
	pad := strings.Repeat(" ", len(line)-len(trimmed))
	var b strings.Builder
	cur := pad
	for _, word := range strings.Fields(trimmed) {
		if len(cur) > len(pad) && len(cur)+1+len(word) > width {
			b.WriteString(cur)
			b.WriteByte('\n')
			cur = pad + word
			continue
		}
		if len(cur) > len(pad) {
			cur += " "
		}
		cur += word
	}
	b.WriteString(cur)
	return b.String()
}

// wrapUsageLine wraps one "  threadify <group> <action> [flags...]" line at
// width, keeping bracketed and parenthesised groups together and indenting
// continuation lines under the first flag.
func wrapUsageLine(line string, width int) string {
	if len(line) <= width {
		return line
	}
	trimmed := strings.TrimLeft(line, " ")
	lead := len(line) - len(trimmed)
	toks := usageTokens(trimmed)
	head := helpUsageHeadCount(toks)
	indent := lead + len(strings.Join(toks[:head], " ")) + 1
	if indent > width/2 {
		indent = lead + 4
	}
	var b strings.Builder
	cur := strings.Repeat(" ", lead) + strings.Join(toks[:head], " ")
	for _, tok := range helpFlattenUsageTokens(toks[head:], indent, width) {
		if len(cur)+1+len(tok) > width && strings.TrimSpace(cur) != "" && len(cur) > indent {
			b.WriteString(cur)
			b.WriteByte('\n')
			cur = strings.Repeat(" ", indent) + tok
			continue
		}
		cur += " " + tok
	}
	b.WriteString(cur)
	return b.String()
}

func helpUsageHeadCount(toks []string) int {
	head := 0
	for head < len(toks) && head < 3 {
		if head >= 2 && strings.ContainsAny(toks[head][:1], "-[<(") {
			break
		}
		head++
	}
	return head
}

func helpFlattenUsageTokens(toks []string, indent, width int) []string {
	var flat []string
	for _, tok := range toks {
		if indent+len(tok) > width {
			// Too long for any line: break it inside its outer brackets.
			flat = append(flat, usageTokensDepth(tok, 1)...)
			continue
		}
		flat = append(flat, tok)
	}
	return flat
}

// writeWrappedHelp prints a group help page, wrapping its usage lines.
func writeWrappedHelp(w io.Writer, page string) error {
	_, err := io.WriteString(w, renderHelpPage(page, helpWidth()))
	return err
}

// usageTokens splits a usage line on spaces that sit outside [...] and (...).
func usageTokens(s string) []string {
	return usageTokensDepth(s, 0)
}

// usageTokensDepth splits on spaces nested no deeper than maxDepth, so a long
// "( ... | ... )" alternative can be broken inside its outer parentheses.
func usageTokensDepth(s string, maxDepth int) []string {
	var toks []string
	depth := 0
	start := -1
	for i, r := range s {
		switch r {
		case '[', '(':
			depth++
		case ']', ')':
			if depth > 0 {
				depth--
			}
		}
		if r == ' ' && depth <= maxDepth {
			if start >= 0 {
				toks = append(toks, s[start:i])
				start = -1
			}
			continue
		}
		if start < 0 {
			start = i
		}
	}
	if start >= 0 {
		toks = append(toks, s[start:])
	}
	return toks
}

func isHelpAction(action string) bool {
	switch action {
	case "", "help", "--help", "-h", "-help":
		return true
	default:
		return false
	}
}

// runHelp serves `threadify help [all | <command>]`.
func runHelp(args []string, out io.Writer) (handled bool, rewritten []string, err error) {
	if len(args) == 0 {
		_, err = io.WriteString(out, overview)
		return true, nil, err
	}
	switch args[0] {
	case "all":
		return true, nil, writeReference(out)
	case "agent":
		return true, nil, writeWrappedHelp(out, agentHelp)
	case "rule", "profile", "job", "webhook", "instructions", "instruction", "api-keys", "api-key", "ai", "otel", "teams":
		// These groups print their own help when called without a subcommand.
		return false, []string{args[0]}, nil
	}
	if _, ok := groupSummaries[args[0]]; ok || strings.Contains(help, "  threadify "+args[0]+" ") {
		_, err = io.WriteString(out, groupHelp(args[0]))
		return true, nil, err
	}
	return true, nil, fmt.Errorf("unknown command %q; run threadify help", args[0])
}
