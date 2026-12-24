package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ThreadifyDev/cli/internal/sdkpb"
)

const help = `Threadify management CLI

  threadify config set api-url URL
  threadify login [--url URL] [--api-key KEY | --api-key-stdin | --no-browser]
  threadify whoami
  threadify logout
  threadify config set --api-url URL [--api-key-stdin]
  threadify config get api-url
  threadify config show                     Show config with the key redacted
  threadify skills install --agent claude|codex|copilot|cursor|all [--project] [--force]
  threadify agent [prompt] [--dir PATH] [--rulebooks-dir PATH] [--skill PATH] [--model ID] [--thinking] [--once] [--yes] [--read-only] [--max-turns N] [--json]
  threadify rule init <name> [--dir threadify/rulebooks] [--json]
  threadify rule setup [--dir .] [--json]
  threadify rule pull [name] [--version N] [--dir threadify/rulebooks] [--force] [--json]
  threadify rule diff [file | name@v1 name@v2] [--against N] [--json]
  threadify rule test <file> [--rulebook NAME] [--ref k=v] [--step NAME] [--tag TAG] [--status STATUS] [--since 7d] [--until ISO] [--against N] [--limit 100] [--min-threads N] [--strict] [--fail-on 'new-violations>0' ...] [--json]
  threadify rule sync [file | folder] [--team <slug>] [--publish] [--yes] [--force] [--fail-on deprecated-imports] [--json]
  threadify rule share <name> (--private | --teams a,b | --engine) [--yes] [--json]
  threadify rule deprecate <name> (--message "..." [--date YYYY-MM-DD] | --remove) [--json]
  threadify rule delete <name> [--version N] [--yes] [--json]
  threadify profile init <slug> [--dir threadify/profiles] [--json]
  threadify profile setup [--dir .] [--json]
  threadify profile pull [slug] [--version N] [--dir threadify/profiles] [--force] [--json]
  threadify profile diff [file | slug@v1 slug@v2] [--against N] [--json]
  threadify profile test <file> [--ref VALUE] [--range 7d|30d|90d] [--limit 5] [--show-sql] [--json]
  threadify profile sync [file | folder] [--team <slug>] [--publish] [--yes] [--force] [--json]
  threadify profile publish <slug> --version N [--json]
  threadify profile delete <slug> [--version N] [--yes] [--json]
  threadify job init [name] [--on EVENT[:TARGET],...] [--provider nango|fused] [--dir threadify/jobs] [--team <slug>] [--json]
  threadify job pull [name] [--version N] [--dir threadify/jobs] [--force] [--json]
  threadify job diff [file | name@v1 name@v2] [--against N] [--json]
  threadify job test <file> [--event NAME] [--input JSON] [--thread-id ID] [--rulebook NAME] [--rule NAME] [--step NAME] [--mock-http JSON] [--live-http] [--mock-fused <json-file-or-json>] [--live-fused] [--json]
  threadify job sync [file | folder] [--team <slug>] [--publish] [--yes] [--force] [--json]
  threadify job publish <name> --version N [--json]
  threadify job delete <name> [--version N] [--yes] [--json]
  threadify job runs [name] [--thread-id ID] [--status STATUS] [--limit 50] [--json]
  threadify job graph [--rulebook <name>] [--include-drafts] [--json]
  threadify teams list [--include-deleted] [--json]
  threadify instructions list [--team <slug>] [--json]
  threadify instructions get <slug-or-id> [--team <slug>] [--json]
  threadify instructions create --name NAME [--slug SLUG] [--description TEXT] [--skill SKILL] [--prompt TEXT | --prompt-file PATH] [--rulebook NAME ...] [--filters JSON] [--window-days N] [--ref-key KEY] [--trigger manual|schedule|event] [--cron EXPR] [--timezone TZ] [--event EVENT[:TARGET]] [--max-runtime-sec N] [--max-turns N] [--max-cost-usd USD] [--disabled] [--team <slug>] [--json]
  threadify instructions update <slug-or-id> [--name NAME] [--slug SLUG] [--description TEXT] [--skill SKILL] [--prompt TEXT | --prompt-file PATH] [--rulebook NAME ... | --clear-rulebooks] [--filters JSON] [--window-days N] [--ref-key KEY] [--trigger manual|schedule|event] [--cron EXPR] [--timezone TZ] [--event EVENT[:TARGET]] [--max-runtime-sec N] [--max-turns N] [--max-cost-usd USD] [--enabled true|false] [--team <slug>] [--json]
  threadify instructions run <slug-or-id> [--team <slug>] [--wait] [--json]
  threadify instructions runs [slug-or-id] [--team <slug>] [--status STATUS] [--limit 20] [--offset 0] [--show-output] [--json]
  threadify instructions pause <slug-or-id> [--team <slug>] [--json]
  threadify instructions resume <slug-or-id> [--team <slug>] [--json]
  threadify instructions delete <slug-or-id> [--team <slug>] [--yes] [--json]
  threadify api-keys list [--json]
  threadify api-keys create [name] [--name NAME] [--ttl TTL | --expires-in DAYS | --expires-at DATE] [--service-account ID_OR_NAME | --new-service-account] [--role ROLE] [--team <slug>] [--json]
  threadify api-keys revoke <id> [--yes] [--json]
  threadify api-keys roles [--json]
  threadify ai status [--json]
  threadify ai set [--enabled true|false] [--base-url URL] [--model ID] [--api-key-stdin] [--ca-file PATH] [--cert-file PATH --key-file PATH] [--json]
  threadify ai test [--base-url URL] [--model ID] [--ca-file PATH] [--cert-file PATH --key-file PATH] [--json]
  threadify ai reset [--json]
  threadify otel install [--version VERSION] [--bin-dir DIR]   Then use the threadify-otel binary directly
  threadify rulebooks list [--search TEXT] [--limit 50] [--offset 0]
  threadify rulebooks create --file rulebook.js
  threadify rulebooks get --id ID [--version N]
  threadify rulebooks update --id ID --file rulebook.js
  threadify rulebooks versions --id ID
  threadify rulebooks delete --id ID --yes
  threadify profiles create --type-id ID --ref-value CUST-001 --name "Jane Doe"
  threadify profiles list --type customers [--search TEXT] [--limit 50] [--offset 0]
  threadify profiles get --id ID
  threadify profiles get --type customers --ref-value CUST-001
  threadify profiles history --id ID [--limit 50] [--offset 0]
  threadify threads resolve --thread-key KEY [--label LABEL] [--rulebook NAME] [--role ROLE] [--refs JSON] [--tags JSON]
  threadify threads start [--label LABEL]   Deprecated unkeyed creation
  threadify threads get --id ID
  threadify threads list [--status STATUS] [--limit 50] [--offset 0]
  threadify threads find --ref-value VALUE [--ref-key KEY] [--limit 50] [--offset 0]
  threadify threads verify --id ID
  threadify threads close --id ID [--status completed|cancelled] [--reason TEXT]
  threadify threads attach-rulebook --id ID --rulebook NAME[:VERSION] [--reason TEXT]
  threadify threads delete (--id ID ... | [--rulebook NAME] [--version N] [--status STATUS] [--tag TAG ...] [--ref k=v ...] [--ref-key KEY] [--ref-value VALUE] [--before TS] [--after TS] [--completed-before TS] [--completed-after TS] [--team TEAM] | --all) [--include-running] [--dry-run] [--yes]
  threadify threads add-refs --id ID --refs JSON
  threadify graphql --file query.graphql [--variables JSON]

Engine-facing commands accept --api-url URL (--engine-url alias), --key and --timeout 30s.
Skill installation, rule init, profile init and job init are local and do not require an Engine URL or credential.
API key: --key > saved login/config > THREADIFY_API_KEY. Login uses browser approval.
Engine URL: --api-url > THREADIFY_API_URL / THREADIFY_ENGINE_URL > cli.yaml.
CLI config: THREADIFY_CLI_CONFIG or $XDG_CONFIG_HOME/threadify/cli.yaml
(default $HOME/.config/threadify/cli.yaml; separate from server config.yaml).
Use --file - to read stdin. Output is readable text; add --json for the full result as JSON
(graphql always prints JSON) and --verbose for editor setup details. Failures exit nonzero.
Use 'threadify rule sync' for TypeScript rulebooks and 'threadify profile sync' for TypeScript entity profiles.
Profiles can be created explicitly; repeated type/ref pairs update the name and retain their ID.
Profiles also appear automatically from matching refs on threads.
`

type cliRunFlags struct {
	cf           clientFlags
	noInput      bool
	noBrowser    bool
	file         string
	id           string
	name         string
	typeID       string
	typ          string
	search       string
	limit        int
	offset       int
	version      int
	refKey       string
	refValue     string
	status       string
	reason       string
	label        string
	threadKey    string
	rulebook     string
	role         string
	refs         string
	tags         string
	variables    string
	yes          bool
	loginAPIKey  string
	keyStdin     bool
	skillAgent   string
	projectSkill bool
	userSkill    bool
	force        bool
	jsonOut      bool
}

var cliAllowedFlags = map[string]string{
	"login ": "no-browser no-input api-key api-key-stdin", "logout ": "", "whoami ": "",
	"config set": "engine-url api-url api-key-stdin", "config show": "", "config get": "",
	"skills install": "agent project user force",
	"rulebooks list": "search limit offset", "rulebooks create": "file", "rulebooks update": "id file", "rulebooks get": "id version", "rulebooks versions": "id", "rulebooks delete": "id yes",
	"profiles create": "type-id ref-value name", "threads close": "id status reason", "threads attach-rulebook": "id rulebook reason",
	"profiles list": "type search limit offset", "profiles get": "id type ref-value", "profiles history": "id limit offset",
	"threads resolve": "thread-key label rulebook role refs tags", "threads start": "label rulebook role refs tags", "threads get": "id", "threads list": "status limit offset", "threads find": "ref-key ref-value limit offset", "threads verify": "id", "threads add-refs": "id refs", "graphql ": "file variables",
}

// Run executes client commands. Neither configuration loading nor --help starts
// the Engine or connects to PostgreSQL, NATS or Registry directly.
func Run(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) error {
	args, done, err := cliPrepareArgs(args, out)
	if err != nil || done {
		return err
	}
	group, rest := args[0], args[1:]
	if handled, err := cliDispatchDelegated(ctx, group, rest, in, out, stderr); handled {
		return err
	}
	action, rest, showedHelp, err := cliExtractAction(group, rest, out)
	if err != nil || showedHelp {
		return err
	}
	return cliRunStandardCommand(ctx, group, action, rest, in, out, stderr)
}

func cliRunStandardCommand(ctx context.Context, group, action string, rest []string, in io.Reader, out, stderr io.Writer) error {
	if group == "threads" && action == "delete" {
		return runThreadsDelete(ctx, rest, in, out, stderr)
	}
	configField := ""
	if group == "config" {
		action, configField, rest, in = cliNormalizeConfigArgs(action, rest, in)
	}
	fl, helpShown, err := cliParseRunFlags(group, action, rest, stderr)
	if err != nil || helpShown {
		return err
	}
	return cliExecuteParsed(ctx, group, action, configField, fl, in, out)
}

func cliPrepareArgs(args []string, out io.Writer) ([]string, bool, error) {
	args, err := clientArguments(args)
	if err != nil {
		return nil, false, err
	}
	args = stripGlobalFlags(args)
	if len(args) == 0 || args[0] == "help" {
		var topic []string
		if len(args) > 1 {
			topic = args[1:]
		}
		handled, rewritten, err := runHelp(topic, out)
		if handled {
			return nil, true, err
		}
		args = rewritten
	}
	return args, false, nil
}

func cliSubcommandAction(rest []string) (string, []string) {
	if len(rest) == 0 {
		return "help", nil
	}
	return rest[0], rest[1:]
}

var cliDelegatedRunners = map[string]func(context.Context, string, []string, io.Reader, io.Writer, io.Writer) error{
	"rule":         runRuleCommand,
	"profile":      runProfileCommand,
	"job":          runJobCommand,
	"instructions": runInstructionsCommand,
	"instruction":  runInstructionsCommand,
	"api-keys":     runAPIKeysCommand,
	"api-key":      runAPIKeysCommand,
	"ai":           runAICommand,
	"otel":         runOtelCommand,
}

func cliDispatchDelegated(ctx context.Context, group string, rest []string, in io.Reader, out, stderr io.Writer) (bool, error) {
	if group == "agent" {
		return true, runAgentCommand(ctx, rest, in, out, stderr)
	}
	if group == "teams" {
		return true, cliDispatchTeams(ctx, rest, out, stderr)
	}
	if fn, ok := cliDelegatedRunners[group]; ok {
		action, subRest := cliSubcommandAction(rest)
		return true, fn(ctx, action, subRest, in, out, stderr)
	}
	return false, nil
}

func cliDispatchTeams(ctx context.Context, rest []string, out, stderr io.Writer) error {
	if len(rest) == 0 {
		return runTeamsCommand(ctx, "help", nil, out, stderr)
	}
	if strings.HasPrefix(rest[0], "-") && rest[0] != "--help" && rest[0] != "-h" && rest[0] != "-help" {
		return runTeamsCommand(ctx, "list", rest, out, stderr)
	}
	return runTeamsCommand(ctx, rest[0], rest[1:], out, stderr)
}

func cliIsSingleActionGroup(group string) bool {
	switch group {
	case "graphql", "login", "logout", "whoami":
		return true
	default:
		return false
	}
}

func cliIsHelpArg(arg string) bool {
	return arg == "--help" || arg == "-h" || arg == "help"
}

func cliExtractAction(group string, rest []string, out io.Writer) (string, []string, bool, error) {
	if cliIsSingleActionGroup(group) {
		return "", rest, false, nil
	}
	if len(rest) == 0 || cliIsHelpArg(rest[0]) {
		_, err := io.WriteString(out, groupHelp(group))
		return "", nil, true, err
	}
	return rest[0], rest[1:], false, nil
}

func cliNormalizeConfigArgs(action string, rest []string, in io.Reader) (string, string, []string, io.Reader) {
	if action == "list" {
		return "show", "", rest, in
	}
	if action == "get" && len(rest) > 0 {
		return action, rest[0], rest[1:], in
	}
	if action == "set" && len(rest) >= 2 {
		switch rest[0] {
		case "api-key":
			return action, "", append([]string{"--api-key-stdin"}, rest[2:]...), strings.NewReader(rest[1])
		case "api-url", "engine-url":
			return action, "", append([]string{"--api-url", rest[1]}, rest[2:]...), in
		}
	}
	return action, "", rest, in
}

func cliBindRunFlags(f *flag.FlagSet, fl *cliRunFlags) {
	addClientFlags(f, &fl.cf)
	f.BoolVar(&fl.noInput, "no-input", false, "require an explicit or configured URL instead of prompting")
	f.BoolVar(&fl.noBrowser, "no-browser", false, "print the login URL without opening a browser")
	f.StringVar(&fl.file, "file", "", "input file or - for stdin")
	f.StringVar(&fl.id, "id", "", "resource ID")
	f.StringVar(&fl.name, "name", "", "entity display name")
	f.StringVar(&fl.typeID, "type-id", "", "entity profile type ID")
	f.StringVar(&fl.typ, "type", "", "profile type name")
	f.StringVar(&fl.search, "search", "", "search text")
	f.IntVar(&fl.limit, "limit", 50, "page size (1–100)")
	f.IntVar(&fl.offset, "offset", 0, "page offset")
	f.IntVar(&fl.version, "version", 0, "rulebook version")
	f.StringVar(&fl.refKey, "ref-key", "", "reference key")
	f.StringVar(&fl.refValue, "ref-value", "", "reference value")
	f.StringVar(&fl.status, "status", "", "thread status")
	f.StringVar(&fl.reason, "reason", "", "reason for closing a thread or attaching a rulebook")
	f.StringVar(&fl.label, "label", "", "thread label")
	f.StringVar(&fl.threadKey, "thread-key", "", "application key used to create or resume a thread")
	f.StringVar(&fl.rulebook, "rulebook", "", "rulebook name")
	f.StringVar(&fl.role, "role", "", "rulebook role")
	f.StringVar(&fl.refs, "refs", "{}", "reference object JSON")
	f.StringVar(&fl.tags, "tags", "[]", "tag array JSON")
	f.StringVar(&fl.variables, "variables", "{}", "GraphQL variables JSON")
	f.BoolVar(&fl.yes, "yes", false, "confirm deletion")
	f.StringVar(&fl.loginAPIKey, "api-key", "", "API key for non-interactive login (prefer --api-key-stdin or THREADIFY_API_KEY)")
	f.BoolVar(&fl.keyStdin, "api-key-stdin", false, "read API key from stdin")
	f.StringVar(&fl.skillAgent, "agent", "", "coding agent: claude, codex, copilot, cursor, or all")
	f.BoolVar(&fl.projectSkill, "project", false, "install into the current project instead of the user profile")
	f.BoolVar(&fl.userSkill, "user", false, "install into the user profile (the default)")
	f.BoolVar(&fl.force, "force", false, "replace an existing different skill")
	f.BoolVar(&fl.jsonOut, "json", false, "print the full result as JSON")
}

func cliParseRunFlags(group, action string, rest []string, stderr io.Writer) (cliRunFlags, bool, error) {
	f := flag.NewFlagSet("threadify "+group+" "+action, flag.ContinueOnError)
	f.SetOutput(stderr)
	var fl cliRunFlags
	cliBindRunFlags(f, &fl)
	command := group + " " + action
	flags, known := cliAllowedFlags[command]
	f.Usage = func() {
		if known {
			writeCommandUsage(stderr, group, action, f, flags)
		} else {
			fmt.Fprint(stderr, overview)
		}
	}
	if err := f.Parse(rest); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return fl, true, nil
		}
		return fl, false, err
	}
	if f.NArg() > 0 {
		return fl, false, fmt.Errorf("unexpected argument %q; use named flags", f.Arg(0))
	}
	if !known {
		return fl, false, fmt.Errorf("unknown command %q; run threadify help", command)
	}
	if err := cliValidateAllowedFlags(f, command, flags); err != nil {
		return fl, false, err
	}
	if err := cliValidateFlagBounds(fl); err != nil {
		return fl, false, err
	}
	return fl, false, nil
}

func cliValidateAllowedFlags(f *flag.FlagSet, command, allowed string) error {
	var flagErr error
	f.Visit(func(v *flag.Flag) {
		if !strings.Contains(" "+allowed+" engine-url api-url url key timeout json ", " "+v.Name+" ") {
			flagErr = fmt.Errorf("--%s is not supported by %s", v.Name, command)
		}
	})
	return flagErr
}

func cliValidateFlagBounds(fl cliRunFlags) error {
	if fl.cf.timeout <= 0 || fl.limit < 1 || fl.limit > 100 || fl.offset < 0 || fl.version < 0 {
		return fmt.Errorf("timeout must be positive; limit 1–100, offset and version nonnegative")
	}
	return nil
}

func cliExecuteParsed(ctx context.Context, group, action, configField string, fl cliRunFlags, in io.Reader, out io.Writer) error {
	if group == "skills" {
		return cliRunSkills(fl, out)
	}
	cfg, err := readConfig()
	if err != nil {
		return err
	}
	switch group {
	case "config":
		return cliRunConfig(action, configField, cfg, fl, in, out)
	case "logout":
		return logout(ctx, cfg, fl.cf.timeout, out)
	case "login":
		return cliRunLogin(ctx, cfg, fl, in, out)
	}
	return cliRunEngineCommand(ctx, group, action, cfg, fl, in, out)
}

func cliRunSkills(fl cliRunFlags, out io.Writer) error {
	if fl.projectSkill && fl.userSkill {
		return fmt.Errorf("choose only one of --project or --user")
	}
	if fl.skillAgent == "" {
		return fmt.Errorf("--agent is required")
	}
	result, err := installBundledSkill(fl.skillAgent, fl.projectSkill, fl.force)
	if err != nil {
		return err
	}
	if fl.jsonOut {
		return encodeJSON(out, result)
	}
	renderSkillInstall(out, result)
	return nil
}

func cliRunConfig(action, configField string, cfg configuration, fl cliRunFlags, in io.Reader, out io.Writer) error {
	if action == "get" {
		return cliRunConfigGet(configField, cfg, out)
	}
	if action == "set" {
		var err error
		cfg, err = cliApplyConfigSet(cfg, fl, in)
		if err != nil {
			return err
		}
	}
	if cfg.APIKey != "" {
		cfg.APIKey = "[redacted]"
	}
	if fl.jsonOut {
		return encodeJSON(out, cfg)
	}
	if action == "set" {
		fmt.Fprintln(out, "Saved.")
	}
	renderConfig(out, cfg)
	return nil
}

func cliRunConfigGet(configField string, cfg configuration, out io.Writer) error {
	switch configField {
	case "api-url", "engine-url":
		_, err := fmt.Fprintln(out, cfg.EngineURL)
		return err
	case "api-key":
		if cfg.APIKey != "" {
			fmt.Fprintln(out, "[redacted]")
		}
		return nil
	default:
		return fmt.Errorf("config get expects api-url or api-key")
	}
}

func cliApplyConfigSet(cfg configuration, fl cliRunFlags, in io.Reader) (configuration, error) {
	if fl.cf.endpoint == "" && !fl.keyStdin {
		return cfg, fmt.Errorf("specify --engine-url or --api-key-stdin")
	}
	if fl.cf.endpoint != "" {
		normalized, err := engineURL(fl.cf.endpoint)
		if err != nil {
			return cfg, err
		}
		if normalized != cfg.EngineURL {
			cfg.APIKey = ""
			cfg.CredentialID = ""
			cfg.ExpiresAt = time.Time{}
		}
		cfg.EngineURL = normalized
	}
	if fl.keyStdin {
		key, err := cliReadConfigKeyStdin(in)
		if err != nil {
			return cfg, err
		}
		cfg.APIKey = key
		cfg.CredentialID = ""
		cfg.ExpiresAt = time.Time{}
	}
	if err := saveConfig(cfg); err != nil {
		return cfg, err
	}
	return cfg, nil
}

func cliReadConfigKeyStdin(in io.Reader) (string, error) {
	data, err := io.ReadAll(io.LimitReader(in, 8193))
	if err != nil {
		return "", err
	}
	key := strings.TrimSpace(string(data))
	if len(data) > 8192 || key == "" || strings.ContainsAny(key, "\r\n") {
		return "", fmt.Errorf("expected one API key on stdin")
	}
	return key, nil
}

func cliRunLogin(ctx context.Context, cfg configuration, fl cliRunFlags, in io.Reader, out io.Writer) error {
	base, err := cliResolveLoginURL(cfg, fl, in, out)
	if err != nil {
		return err
	}
	apiKey, err := cliResolveLoginAPIKey(fl, in)
	if err != nil {
		return err
	}
	if apiKey != "" {
		return loginWithAPIKey(ctx, client{base: base, key: apiKey, timeout: fl.cf.timeout}, out)
	}
	return login(ctx, client{base: base, timeout: fl.cf.timeout}, fl.noBrowser, out)
}

func cliResolveLoginURL(cfg configuration, fl cliRunFlags, in io.Reader, out io.Writer) (string, error) {
	base := resolveEndpoint(cfg, fl.cf.endpoint)
	if base == "" && !fl.noInput && os.Getenv("CI") == "" {
		fmt.Fprint(out, "Engine API URL: ")
		line, err := bufio.NewReader(in).ReadString('\n')
		if err != nil && err != io.EOF {
			return "", err
		}
		base = strings.TrimSpace(line)
	}
	if base == "" {
		return "", fmt.Errorf("set an Engine URL with threadify config set api-url URL or threadify login --url URL")
	}
	return engineURL(base)
}

func cliResolveLoginAPIKey(fl cliRunFlags, in io.Reader) (string, error) {
	apiKey := strings.TrimSpace(fl.loginAPIKey)
	if apiKey == "" {
		apiKey = strings.TrimSpace(fl.cf.key)
	}
	if !fl.keyStdin {
		return apiKey, nil
	}
	if apiKey != "" {
		return "", fmt.Errorf("use either --api-key or --api-key-stdin, not both")
	}
	raw, err := io.ReadAll(io.LimitReader(in, 4096))
	if err != nil {
		return "", err
	}
	apiKey = strings.TrimSpace(string(raw))
	if apiKey == "" {
		return "", fmt.Errorf("API key on stdin is empty")
	}
	return apiKey, nil
}

func cliRequireFlag(value, name string) error {
	if value == "" {
		return fmt.Errorf("--%s is required", name)
	}
	return nil
}

func cliReadInputFile(file string, in io.Reader) ([]byte, error) {
	if err := cliRequireFlag(file, "file"); err != nil {
		return nil, err
	}
	var reader io.Reader = in
	if file != "-" {
		handle, err := os.Open(file)
		if err != nil {
			return nil, err
		}
		defer handle.Close()
		reader = handle
	}
	data, err := io.ReadAll(io.LimitReader(reader, 4<<20+1))
	if err != nil {
		return nil, err
	}
	if len(data) > 4<<20 {
		return nil, fmt.Errorf("input exceeds 4 MiB")
	}
	return data, nil
}

func cliRunEngineCommand(ctx context.Context, group, action string, cfg configuration, fl cliRunFlags, in io.Reader, out io.Writer) error {
	c, keySource, err := resolveClientFromConfig(cfg, fl.cf)
	if err != nil {
		return err
	}
	result, err := cliDispatchEngineGroup(ctx, c, keySource, group, action, fl, in)
	if err != nil {
		return err
	}
	return cliRenderEngineResult(out, group, action, fl.jsonOut, result)
}

func cliDispatchEngineGroup(ctx context.Context, c client, keySource, group, action string, fl cliRunFlags, in io.Reader) (json.RawMessage, error) {
	switch group {
	case "whoami":
		return cliExecWhoami(ctx, c, keySource)
	case "rulebooks":
		return cliExecRulebooks(ctx, c, action, fl, in)
	case "profiles":
		return cliExecProfiles(ctx, c, action, fl)
	case "threads":
		return cliExecThreads(ctx, c, action, fl)
	case "graphql":
		return cliExecGraphQL(ctx, c, fl, in)
	default:
		return nil, fmt.Errorf("unknown command %q; run threadify help", group+" "+action)
	}
}

func cliRenderEngineResult(out io.Writer, group, action string, jsonOut bool, result json.RawMessage) error {
	var err error
	if group == "graphql" || jsonOut {
		err = encodeJSON(out, result)
	} else {
		err = renderGeneric(out, group, action, result)
	}
	if err != nil {
		return err
	}
	if group == "threads" && action == "verify" {
		return cliCheckThreadVerified(result)
	}
	return nil
}

func cliCheckThreadVerified(result json.RawMessage) error {
	var check struct {
		Integrity struct {
			Verified bool `json:"verified"`
		} `json:"verifyThreadIntegrity"`
	}
	if err := json.Unmarshal(result, &check); err != nil {
		return err
	}
	if !check.Integrity.Verified {
		return fmt.Errorf("thread integrity verification failed")
	}
	return nil
}

func cliExecWhoami(ctx context.Context, c client, keySource string) (json.RawMessage, error) {
	result, err := c.request(ctx, "GET", "/auth/cli/whoami", "application/json", nil)
	if err != nil {
		return nil, err
	}
	var identity map[string]any
	if err = json.Unmarshal(result, &identity); err != nil {
		return nil, err
	}
	identity["local_credential_source"] = keySource
	identity["api_url"] = c.base
	return json.Marshal(identity)
}

func cliExecRulebooks(ctx context.Context, c client, action string, fl cliRunFlags, in io.Reader) (json.RawMessage, error) {
	// Reads are GraphQL, the same queries the dashboard uses; writes stay REST.
	switch action {
	case "list":
		return c.rulebooksRead(ctx, action, fl.id, fl.search, fl.limit, fl.offset, fl.version)
	case "get", "versions":
		if err := cliRequireFlag(fl.id, "id"); err != nil {
			return nil, err
		}
		return c.rulebooksRead(ctx, action, fl.id, fl.search, fl.limit, fl.offset, fl.version)
	case "create", "update":
		return cliExecRulebooksWrite(ctx, c, action, fl.id, fl.file, in)
	case "delete":
		return cliExecRulebooksDelete(ctx, c, fl.id, fl.yes)
	default:
		return nil, fmt.Errorf("unknown command %q; run threadify help", "rulebooks "+action)
	}
}

func cliExecRulebooksWrite(ctx context.Context, c client, action, id, file string, in io.Reader) (json.RawMessage, error) {
	path := "/v1/rulebooks"
	method := "POST"
	if action == "update" {
		if err := cliRequireFlag(id, "id"); err != nil {
			return nil, err
		}
		path += "/" + url.PathEscape(id)
		method = "PUT"
	}
	body, err := cliReadInputFile(file, in)
	if err != nil {
		return nil, err
	}
	return c.request(ctx, method, path, "application/yaml", body)
}

func cliExecRulebooksDelete(ctx context.Context, c client, id string, yes bool) (json.RawMessage, error) {
	if err := cliRequireFlag(id, "id"); err != nil {
		return nil, err
	}
	if !yes {
		return nil, fmt.Errorf("deletion requires --yes")
	}
	status, _, data, err := c.requestRaw(ctx, "DELETE", "/v1/rulebooks/"+url.PathEscape(id), "application/json", nil)
	if err != nil {
		return nil, err
	}
	if status == 409 {
		if msg, ok := formatRulebookHasImportersError(data); ok {
			return nil, errors.New(msg)
		}
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("Engine HTTP %d: %s", status, redact(string(data), c.key))
	}
	return data, nil
}

func cliExecProfiles(ctx context.Context, c client, action string, fl cliRunFlags) (json.RawMessage, error) {
	const fields = `id refKey name profileTypeId createdAt lastActiveAt`
	switch action {
	case "create":
		return cliExecProfileCreate(ctx, c, fl)
	case "get":
		return cliExecProfileGet(ctx, c, fl, fields)
	case "list":
		if err := cliRequireFlag(fl.typ, "type"); err != nil {
			return nil, err
		}
		return c.graphql(ctx, `query($type:String!,$search:String,$limit:Int,$offset:Int){entityProfilesByType(type:$type,search:$search,limit:$limit,offset:$offset){totalCount items{`+fields+`}}}`, map[string]any{"type": fl.typ, "search": fl.search, "limit": fl.limit, "offset": fl.offset})
	case "history":
		if err := cliRequireFlag(fl.id, "id"); err != nil {
			return nil, err
		}
		return c.graphql(ctx, `query($id:ID!,$limit:Int,$offset:Int){entityProfileHistory(profileID:$id,limit:$limit,offset:$offset){totalCount threads{id label status}}}`, map[string]any{"id": fl.id, "limit": fl.limit, "offset": fl.offset})
	default:
		return nil, fmt.Errorf("unknown command %q; run threadify help", "profiles "+action)
	}
}

func cliExecProfileCreate(ctx context.Context, c client, fl cliRunFlags) (json.RawMessage, error) {
	if err := cliRequireFlag(fl.typeID, "type-id"); err != nil {
		return nil, err
	}
	if err := cliRequireFlag(fl.refValue, "ref-value"); err != nil {
		return nil, err
	}
	if err := cliRequireFlag(fl.name, "name"); err != nil {
		return nil, err
	}
	body, _ := json.Marshal(map[string]string{"type_id": fl.typeID, "ref_value": fl.refValue, "name": fl.name})
	return c.request(ctx, "PUT", "/v1/entity-profiles", "application/json", body)
}

func cliExecProfileGet(ctx context.Context, c client, fl cliRunFlags, fields string) (json.RawMessage, error) {
	vars := map[string]any{}
	if fl.id != "" {
		if fl.typ != "" || fl.refValue != "" {
			return nil, fmt.Errorf("use --id or --type with --ref-value")
		}
		vars["id"] = fl.id
	} else {
		if err := cliRequireFlag(fl.typ, "type"); err != nil {
			return nil, err
		}
		if err := cliRequireFlag(fl.refValue, "ref-value"); err != nil {
			return nil, err
		}
		vars["type"] = fl.typ
		vars["ref"] = fl.refValue
	}
	return c.graphql(ctx, `query($id:String,$type:String,$ref:String){entityProfile(id:$id,type:$type,refKey:$ref){`+fields+`}}`, vars)
}

func cliExecThreads(ctx context.Context, c client, action string, fl cliRunFlags) (json.RawMessage, error) {
	switch action {
	case "close":
		return cliExecThreadClose(ctx, c, fl)
	case "attach-rulebook":
		return cliExecThreadAttachRulebook(ctx, c, fl)
	case "add-refs":
		return cliExecThreadAddRefs(ctx, c, fl)
	case "start", "resolve":
		return cliExecThreadStartOrResolve(ctx, c, action, fl)
	case "get", "verify":
		return cliExecThreadGetOrVerify(ctx, c, action, fl)
	case "list":
		return cliExecThreadList(ctx, c, fl)
	case "find":
		return cliExecThreadFind(ctx, c, fl)
	default:
		return nil, fmt.Errorf("unknown command %q; run threadify help", "threads "+action)
	}
}

func cliExecThreadClose(ctx context.Context, c client, fl cliRunFlags) (json.RawMessage, error) {
	if err := cliRequireFlag(fl.id, "id"); err != nil {
		return nil, err
	}
	closeStatus := strings.TrimSpace(fl.status)
	if closeStatus == "" {
		closeStatus = "cancelled"
	}
	if closeStatus != "completed" && closeStatus != "cancelled" {
		return nil, fmt.Errorf("--status must be completed or cancelled")
	}
	payload := map[string]any{"status": closeStatus}
	if fl.reason != "" {
		payload["reason"] = fl.reason
	}
	body, _ := json.Marshal(payload)
	result, err := c.request(ctx, "POST", "/v1/threads/"+url.PathEscape(fl.id)+"/end", "application/json", body)
	var httpErr *httpError
	if errors.As(err, &httpErr) && httpErr.Status == http.StatusForbidden {
		return c.rpc(ctx, "CloseThread", &sdkpb.CloseThreadRequest{
			ThreadId: fl.id,
			Status:   closeStatus,
			Reason:   fl.reason,
		})
	}
	return result, err
}

func cliExecThreadAttachRulebook(ctx context.Context, c client, fl cliRunFlags) (json.RawMessage, error) {
	if err := cliRequireFlag(fl.id, "id"); err != nil {
		return nil, err
	}
	if err := cliRequireFlag(fl.rulebook, "rulebook"); err != nil {
		return nil, err
	}
	payload := map[string]any{"rulebook": strings.TrimSpace(fl.rulebook)}
	if reason := strings.TrimSpace(fl.reason); reason != "" {
		payload["reason"] = reason
	}
	body, _ := json.Marshal(payload)
	return c.request(ctx, "POST", "/v1/threads/"+url.PathEscape(fl.id)+"/rulebooks", "application/json", body)
}

func cliParseRefsJSON(raw string) (map[string]string, error) {
	var references map[string]string
	if err := json.Unmarshal([]byte(raw), &references); err != nil || references == nil {
		return nil, fmt.Errorf("--refs must be a JSON object of string values")
	}
	return references, nil
}

func cliExecThreadAddRefs(ctx context.Context, c client, fl cliRunFlags) (json.RawMessage, error) {
	references, err := cliParseRefsJSON(fl.refs)
	if err != nil {
		return nil, err
	}
	if err := cliRequireFlag(fl.id, "id"); err != nil {
		return nil, err
	}
	if len(references) == 0 {
		return nil, fmt.Errorf("--refs must contain at least one reference")
	}
	return c.rpc(ctx, "AddRefs", &sdkpb.AddRefsRequest{
		ThreadId: fl.id,
		Refs:     references,
	})
}

func cliExecThreadStartOrResolve(ctx context.Context, c client, action string, fl cliRunFlags) (json.RawMessage, error) {
	references, err := cliParseRefsJSON(fl.refs)
	if err != nil {
		return nil, err
	}
	var tagList []string
	if err := json.Unmarshal([]byte(fl.tags), &tagList); err != nil || tagList == nil {
		return nil, fmt.Errorf("--tags must be a JSON array of strings")
	}
	req := &sdkpb.StartThreadRequest{
		Label:        fl.label,
		RulebookName: fl.rulebook,
		Role:         fl.role,
	}
	if len(references) > 0 {
		req.Refs = references
	}
	if len(tagList) > 0 {
		req.Tags = tagList
	}
	if action == "resolve" {
		if err := cliApplyThreadKey(req, fl.threadKey); err != nil {
			return nil, err
		}
	}
	return c.rpc(ctx, "StartThread", req)
}

func cliApplyThreadKey(req *sdkpb.StartThreadRequest, rawKey string) error {
	key := strings.TrimSpace(rawKey)
	if key == "" || len(key) > 1024 || !utf8.ValidString(key) {
		return fmt.Errorf("--thread-key must contain 1 to 1024 UTF-8 bytes")
	}
	req.ThreadKey = key
	return nil
}

func cliExecThreadGetOrVerify(ctx context.Context, c client, action string, fl cliRunFlags) (json.RawMessage, error) {
	if err := cliRequireFlag(fl.id, "id"); err != nil {
		return nil, err
	}
	if action == "get" {
		return c.graphql(ctx, `query($id:ID!){thread(id:$id){id label status rulebookName rulebookVersion rulebooks{rulebookName rulebookVersion isPrimary stage attachedAtStep attachedAtStepIndex reason} refs tags startedAt completedAt}}`, map[string]any{"id": fl.id})
	}
	return c.graphql(ctx, `query($id:String!){verifyThreadIntegrity(threadId:$id){verified totalEvents brokenAt error}}`, map[string]any{"id": fl.id})
}

func cliExecThreadList(ctx context.Context, c client, fl cliRunFlags) (json.RawMessage, error) {
	vars := map[string]any{"limit": fl.limit, "offset": fl.offset}
	if fl.status != "" {
		vars["status"] = fl.status
	}
	return c.graphql(ctx, `query($status:String,$limit:Int,$offset:Int){threads(status:$status,limit:$limit,offset:$offset){totalCount threads{id label status refs}}}`, vars)
}

func cliExecThreadFind(ctx context.Context, c client, fl cliRunFlags) (json.RawMessage, error) {
	if err := cliRequireFlag(fl.refValue, "ref-value"); err != nil {
		return nil, err
	}
	vars := map[string]any{"value": fl.refValue, "limit": fl.limit, "offset": fl.offset}
	if fl.refKey != "" {
		vars["key"] = fl.refKey
	}
	return c.graphql(ctx, `query($key:String,$value:String!,$limit:Int,$offset:Int){threadsByRef(refKey:$key,refValue:$value,limit:$limit,offset:$offset){totalCount threads{id label status refs}}}`, vars)
}

func cliExecGraphQL(ctx context.Context, c client, fl cliRunFlags, in io.Reader) (json.RawMessage, error) {
	data, err := cliReadInputFile(fl.file, in)
	if err != nil {
		return nil, err
	}
	var vars map[string]any
	if err = json.Unmarshal([]byte(fl.variables), &vars); err != nil || vars == nil {
		return nil, fmt.Errorf("--variables must be a JSON object")
	}
	return c.graphql(ctx, string(data), vars)
}

func groupHelp(group string) string {
	matched := cliMatchingHelpLines(group, "")
	if len(matched) == 0 {
		return overview
	}
	width := helpWidth()
	var b strings.Builder
	if summary, ok := groupSummaries[group]; ok {
		fmt.Fprintf(&b, "threadify %s: %s\n\n", group, summary)
	} else {
		fmt.Fprintf(&b, "Threadify %s commands\n\n", group)
	}
	for _, line := range matched {
		b.WriteString(wrapUsageLine(line, width))
		b.WriteByte('\n')
	}
	switch group {
	case "skills":
		b.WriteString("\nSkill installation is local and does not require an Engine URL or credential.\n")
	case "config", "login":
		b.WriteString("\n" + connectionNotes)
	default:
		b.WriteString("\nEngine-facing commands accept --api-url URL (--engine-url alias), --key and --timeout 30s.\n")
	}
	return renderHelpPage(b.String(), width)
}

func writeCommandUsage(w io.Writer, group, action string, f *flag.FlagSet, allowedFlags string) {
	matched := cliMatchingHelpLines(group, action)
	title := strings.TrimSpace(group + " " + action)
	fmt.Fprintf(w, "Usage: threadify %s\n", title)
	if len(matched) > 0 {
		fmt.Fprintln(w)
		width := helpWidth()
		for _, line := range matched {
			fmt.Fprintln(w, wrapUsageLine(line, width))
		}
	}
	flagNames := strings.Fields(allowedFlags)
	if group != "skills" && group != "config" {
		flagNames = append(flagNames, "api-url", "engine-url", "key", "timeout")
	}
	cliWriteFlagUsage(w, f, flagNames)
}

func cliMatchingHelpLines(group, action string) []string {
	prefix := "  threadify " + group
	if action != "" {
		prefix += " " + action
	}
	var matched []string
	for _, line := range strings.Split(help, "\n") {
		if strings.HasPrefix(line, prefix+" ") || line == prefix {
			matched = append(matched, line)
		}
	}
	return matched
}

func cliWriteFlagUsage(w io.Writer, f *flag.FlagSet, flagNames []string) {
	if len(flagNames) == 0 {
		return
	}
	fmt.Fprintln(w, "\nFlags:")
	seen := make(map[string]bool, len(flagNames))
	for _, name := range flagNames {
		if seen[name] {
			continue
		}
		seen[name] = true
		if fl := f.Lookup(name); fl != nil {
			fmt.Fprintf(w, "  --%-16s %s\n", fl.Name, fl.Usage)
		}
	}
}
