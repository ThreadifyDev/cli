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
  threadify agent [prompt] [--dir PATH] [--rulebooks-dir PATH] [--skill PATH] [--model ID] [--thinking] [--once] [--yes] [--json]
  threadify rule init <name> [--dir threadify/rulebooks] [--json]
  threadify rule setup [--dir .] [--json]
  threadify rule pull [name] [--version N] [--dir threadify/rulebooks] [--force] [--json]
  threadify rule diff [file | name@v1 name@v2] [--against N] [--json]
  threadify rule test <file> [--rulebook NAME] [--ref k=v] [--step NAME] [--tag TAG] [--status STATUS] [--since 7d] [--until ISO] [--against N] [--limit 100] [--fail-on new-violations>0 | deprecated-imports] [--json]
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
  threadify job init [name] [--provider nango|fused] [--dir threadify/jobs] [--team <slug>] [--json]
  threadify job pull [name] [--version N] [--dir threadify/jobs] [--force] [--json]
  threadify job diff [file | name@v1 name@v2] [--against N] [--json]
  threadify job test <file> [--input JSON] [--thread-id ID] [--rulebook NAME] [--rule NAME] [--step NAME] [--mock-http JSON] [--live-http] [--mock-fused <json-file-or-json>] [--live-fused] [--json]
  threadify job sync [file | folder] [--team <slug>] [--publish] [--yes] [--force] [--json]
  threadify job publish <name> --version N [--json]
  threadify job runs [name] [--thread-id ID] [--status STATUS] [--limit 50] [--json]
  threadify job graph [--rulebook <name>] [--include-drafts] [--json]
  threadify webhook init [name] [--dir threadify/webhooks] [--team <slug>] [--json]
  threadify webhook pull [name] [--version N] [--dir threadify/webhooks] [--force] [--json]
  threadify webhook diff [file | name@v1 name@v2] [--against N] [--json]
  threadify webhook test <file> [--event <service.event>] [--payload <json-or-@file>] [--json]
  threadify webhook sync [file | folder] [--team <slug>] [--publish] [--yes] [--force] [--json]
  threadify webhook publish <name> --version N [--json]
  threadify webhook list [--team <slug>] [--json]
  threadify teams list [--include-deleted] [--json]
  threadify ai status [--json]
  threadify ai set [--enabled true|false] [--base-url URL] [--model ID] [--api-key-stdin] [--ca-file PATH] [--cert-file PATH --key-file PATH] [--json]
  threadify ai test [--base-url URL] [--model ID] [--ca-file PATH] [--cert-file PATH --key-file PATH] [--json]
  threadify ai reset [--json]
  threadify otel install [--version VERSION] [--bin-dir DIR]
  threadify otel init [--file threadify-otel.yaml] [--force]
  threadify otel validate [--config threadify-otel.yaml] [--json]
  threadify otel start [--config threadify-otel.yaml] [--grpc-addr :4317] [--http-addr :4318] [--admin-addr 127.0.0.1:4319]
  threadify otel operations [--admin-url http://127.0.0.1:4319] [--json]
  threadify otel status [--admin-url http://127.0.0.1:4319] [--json]
  threadify rulebooks list [--search TEXT] [--limit 50] [--offset 0]
  threadify rulebooks create --file rulebook.js
  threadify rulebooks get --id ID [--version N]
  threadify rulebooks update --id ID --file rulebook.js
  threadify rulebooks versions --id ID
  threadify rulebooks delete --id ID --yes
  threadify profiles create --type-id ID --ref-value CUST-001 --name "Jane Doe"
  threadify profiles list --type Customers [--search TEXT] [--limit 50] [--offset 0]
  threadify profiles get --id ID
  threadify profiles get --type Customers --ref-value CUST-001
  threadify profiles history --id ID [--limit 50] [--offset 0]
  threadify threads resolve --thread-key KEY [--label LABEL] [--rulebook NAME] [--role ROLE] [--refs JSON] [--tags JSON]
  threadify threads start [--label LABEL]   Deprecated unkeyed creation
  threadify threads get --id ID
  threadify threads list [--status STATUS] [--limit 50] [--offset 0]
  threadify threads find --ref-value VALUE [--ref-key KEY] [--limit 50] [--offset 0]
  threadify threads verify --id ID
  threadify threads close --id ID [--status completed|cancelled] [--reason TEXT]
  threadify threads delete (--id ID ... | [--rulebook NAME] [--version N] [--status STATUS] [--tag TAG ...] [--ref k=v ...] [--ref-key KEY] [--ref-value VALUE] [--before TS] [--after TS] [--completed-before TS] [--completed-after TS] [--team TEAM] | --all) [--include-running] [--dry-run] [--yes]
  threadify threads add-refs --id ID --refs JSON
  threadify graphql --file query.graphql [--variables JSON]

Engine-facing commands accept --api-url URL (--engine-url alias), --key and --timeout 30s.
Skill installation, rule init, profile init, job init and webhook init are local and do not require an Engine URL or credential.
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

// Run executes client commands. Neither configuration loading nor --help starts
// the Engine or connects to PostgreSQL, NATS or Registry directly.
func Run(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) error {
	var normalizeErr error
	args, normalizeErr = clientArguments(args)
	if normalizeErr != nil {
		return normalizeErr
	}
	args = stripGlobalFlags(args)
	if len(args) == 0 || args[0] == "help" {
		var topic []string
		if len(args) > 1 {
			topic = args[1:]
		}
		handled, rewritten, err := runHelp(topic, out)
		if handled {
			return err
		}
		args = rewritten
	}
	group := args[0]
	action := ""
	rest := args[1:]
	if group == "agent" {
		return runAgentCommand(ctx, rest, in, out, stderr)
	}
	if group == "rule" {
		if len(rest) == 0 {
			return runRuleCommand(ctx, "help", nil, in, out, stderr)
		}
		return runRuleCommand(ctx, rest[0], rest[1:], in, out, stderr)
	}
	if group == "profile" {
		if len(rest) == 0 {
			return runProfileCommand(ctx, "help", nil, in, out, stderr)
		}
		return runProfileCommand(ctx, rest[0], rest[1:], in, out, stderr)
	}
	if group == "job" {
		if len(rest) == 0 {
			return runJobCommand(ctx, "help", nil, in, out, stderr)
		}
		return runJobCommand(ctx, rest[0], rest[1:], in, out, stderr)
	}
	if group == "webhook" {
		if len(rest) == 0 {
			return runWebhookCommand(ctx, "help", nil, in, out, stderr)
		}
		return runWebhookCommand(ctx, rest[0], rest[1:], in, out, stderr)
	}
	if group == "ai" {
		if len(rest) == 0 {
			return runAICommand(ctx, "help", nil, in, out, stderr)
		}
		return runAICommand(ctx, rest[0], rest[1:], in, out, stderr)
	}
	if group == "otel" {
		if len(rest) == 0 {
			return runOtelCommand(ctx, "help", nil, in, out, stderr)
		}
		return runOtelCommand(ctx, rest[0], rest[1:], in, out, stderr)
	}
	if group == "teams" {
		if len(rest) == 0 {
			return runTeamsCommand(ctx, "help", nil, out, stderr)
		}
		if strings.HasPrefix(rest[0], "-") && rest[0] != "--help" && rest[0] != "-h" && rest[0] != "-help" {
			return runTeamsCommand(ctx, "list", rest, out, stderr)
		}
		return runTeamsCommand(ctx, rest[0], rest[1:], out, stderr)
	}
	if group != "graphql" && group != "login" && group != "logout" && group != "whoami" {
		if len(rest) == 0 || rest[0] == "--help" || rest[0] == "-h" || rest[0] == "help" {
			_, err := io.WriteString(out, groupHelp(group))
			return err
		}
		action = rest[0]
		rest = rest[1:]
	}
	if group == "threads" && action == "delete" {
		return runThreadsDelete(ctx, rest, in, out, stderr)
	}
	if group == "config" && action == "list" {
		action = "show"
	}
	configField := ""
	if group == "config" && action == "get" && len(rest) > 0 {
		configField = rest[0]
		rest = rest[1:]
	}
	if group == "config" && action == "set" && len(rest) >= 2 && rest[0] == "api-key" {
		in = strings.NewReader(rest[1])
		rest = append([]string{"--api-key-stdin"}, rest[2:]...)
	}
	if group == "config" && action == "set" && len(rest) >= 2 && (rest[0] == "api-url" || rest[0] == "engine-url") {
		rest = append([]string{"--api-url", rest[1]}, rest[2:]...)
	}
	f := flag.NewFlagSet("threadify "+group+" "+action, flag.ContinueOnError)
	f.SetOutput(stderr)
	var cf clientFlags
	addClientFlags(f, &cf)
	noInput := f.Bool("no-input", false, "require an explicit or configured URL instead of prompting")
	noBrowser := f.Bool("no-browser", false, "print the login URL without opening a browser")
	file := f.String("file", "", "input file or - for stdin")
	id := f.String("id", "", "resource ID")
	name := f.String("name", "", "entity display name")
	typeID := f.String("type-id", "", "entity profile type ID")
	typ := f.String("type", "", "profile type name")
	search := f.String("search", "", "search text")
	limit := f.Int("limit", 50, "page size (1–100)")
	offset := f.Int("offset", 0, "page offset")
	version := f.Int("version", 0, "rulebook version")
	refKey := f.String("ref-key", "", "reference key")
	refValue := f.String("ref-value", "", "reference value")
	status := f.String("status", "", "thread status")
	reason := f.String("reason", "", "reason for closing the thread")
	label := f.String("label", "", "thread label")
	threadKey := f.String("thread-key", "", "application key used to create or resume a thread")
	rulebook := f.String("rulebook", "", "rulebook name")
	role := f.String("role", "", "rulebook role")
	refs := f.String("refs", "{}", "reference object JSON")
	tags := f.String("tags", "[]", "tag array JSON")
	variables := f.String("variables", "{}", "GraphQL variables JSON")
	yes := f.Bool("yes", false, "confirm deletion")
	loginAPIKey := f.String("api-key", "", "API key for non-interactive login (prefer --api-key-stdin or THREADIFY_API_KEY)")
	keyStdin := f.Bool("api-key-stdin", false, "read API key from stdin")
	skillAgent := f.String("agent", "", "coding agent: claude, codex, copilot, cursor, or all")
	projectSkill := f.Bool("project", false, "install into the current project instead of the user profile")
	userSkill := f.Bool("user", false, "install into the user profile (the default)")
	force := f.Bool("force", false, "replace an existing different skill")
	jsonOut := f.Bool("json", false, "print the full result as JSON")
	allowed := map[string]string{
		"login ": "no-browser no-input api-key api-key-stdin", "logout ": "", "whoami ": "",
		"config set": "engine-url api-url api-key-stdin", "config show": "", "config get": "",
		"skills install": "agent project user force",
		"rulebooks list": "search limit offset", "rulebooks create": "file", "rulebooks update": "id file", "rulebooks get": "id version", "rulebooks versions": "id", "rulebooks delete": "id yes",
		"profiles create": "type-id ref-value name", "threads close": "id status reason",
		"profiles list": "type search limit offset", "profiles get": "id type ref-value", "profiles history": "id limit offset",
		"threads resolve": "thread-key label rulebook role refs tags", "threads start": "label rulebook role refs tags", "threads get": "id", "threads list": "status limit offset", "threads find": "ref-key ref-value limit offset", "threads verify": "id", "threads add-refs": "id refs", "graphql ": "file variables",
	}
	command := group + " " + action
	flags, known := allowed[command]
	f.Usage = func() {
		if known {
			writeCommandUsage(stderr, group, action, f, flags)
		} else {
			fmt.Fprint(stderr, overview)
		}
	}
	if err := f.Parse(rest); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q; use named flags", f.Arg(0))
	}
	if !known {
		return fmt.Errorf("unknown command %q; run threadify help", command)
	}
	var flagErr error
	f.Visit(func(v *flag.Flag) {
		if !strings.Contains(" "+flags+" engine-url api-url url key timeout json ", " "+v.Name+" ") {
			flagErr = fmt.Errorf("--%s is not supported by %s", v.Name, command)
		}
	})
	if flagErr != nil {
		return flagErr
	}
	if cf.timeout <= 0 || *limit < 1 || *limit > 100 || *offset < 0 || *version < 0 {
		return fmt.Errorf("timeout must be positive; limit 1–100, offset and version nonnegative")
	}
	printJSON := func(data any) error { enc := json.NewEncoder(out); enc.SetIndent("", "  "); return enc.Encode(data) }
	if group == "skills" {
		if *projectSkill && *userSkill {
			return fmt.Errorf("choose only one of --project or --user")
		}
		if *skillAgent == "" {
			return fmt.Errorf("--agent is required")
		}
		result, err := installBundledSkill(*skillAgent, *projectSkill, *force)
		if err != nil {
			return err
		}
		if *jsonOut {
			return printJSON(result)
		}
		renderSkillInstall(out, result)
		return nil
	}
	cfg, err := readConfig()
	if err != nil {
		return err
	}
	if group == "config" {
		if action == "get" {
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
		if action == "set" {
			if cf.endpoint == "" && !*keyStdin {
				return fmt.Errorf("specify --engine-url or --api-key-stdin")
			}
			if cf.endpoint != "" {
				normalized, e := engineURL(cf.endpoint)
				if e != nil {
					return e
				}
				if normalized != cfg.EngineURL {
					cfg.APIKey = ""
					cfg.CredentialID = ""
					cfg.ExpiresAt = time.Time{}
				}
				cfg.EngineURL = normalized
			}
			if *keyStdin {
				data, e := io.ReadAll(io.LimitReader(in, 8193))
				if e != nil {
					return e
				}
				key := strings.TrimSpace(string(data))
				if len(data) > 8192 || key == "" || strings.ContainsAny(key, "\r\n") {
					return fmt.Errorf("expected one API key on stdin")
				}
				cfg.APIKey = key
				cfg.CredentialID = ""
				cfg.ExpiresAt = time.Time{}
			}
			if err := saveConfig(cfg); err != nil {
				return err
			}
		}
		if cfg.APIKey != "" {
			cfg.APIKey = "[redacted]"
		}
		if *jsonOut {
			return printJSON(cfg)
		}
		if action == "set" {
			fmt.Fprintln(out, "Saved.")
		}
		renderConfig(out, cfg)
		return nil
	}
	if group == "logout" {
		return logout(ctx, cfg, cf.timeout, out)
	}
	if group == "login" {
		base := resolveEndpoint(cfg, cf.endpoint)
		if base == "" && !*noInput && os.Getenv("CI") == "" {
			fmt.Fprint(out, "Engine API URL: ")
			line, e := bufio.NewReader(in).ReadString('\n')
			if e != nil && e != io.EOF {
				return e
			}
			base = strings.TrimSpace(line)
		}
		if base == "" {
			return fmt.Errorf("set an Engine URL with threadify config set api-url URL or threadify login --url URL")
		}
		base, err = engineURL(base)
		if err != nil {
			return err
		}
		apiKey := strings.TrimSpace(*loginAPIKey)
		if apiKey == "" {
			apiKey = strings.TrimSpace(cf.key)
		}
		if *keyStdin {
			if apiKey != "" {
				return fmt.Errorf("use either --api-key or --api-key-stdin, not both")
			}
			raw, e := io.ReadAll(io.LimitReader(in, 4096))
			if e != nil {
				return e
			}
			apiKey = strings.TrimSpace(string(raw))
			if apiKey == "" {
				return fmt.Errorf("API key on stdin is empty")
			}
		}
		if apiKey != "" {
			return loginWithAPIKey(ctx, client{base: base, key: apiKey, timeout: cf.timeout}, out)
		}
		return login(ctx, client{base: base, timeout: cf.timeout}, *noBrowser, out)
	}
	c, keySource, err := resolveClientFromConfig(cfg, cf)
	if err != nil {
		return err
	}
	base := c.base
	require := func(value, name string) error {
		if value == "" {
			return fmt.Errorf("--%s is required", name)
		}
		return nil
	}
	readFile := func() ([]byte, error) {
		if err := require(*file, "file"); err != nil {
			return nil, err
		}
		var reader io.Reader = in
		if *file != "-" {
			handle, e := os.Open(*file)
			if e != nil {
				return nil, e
			}
			defer handle.Close()
			reader = handle
		}
		data, e := io.ReadAll(io.LimitReader(reader, 4<<20+1))
		if e != nil {
			return nil, e
		}
		if len(data) > 4<<20 {
			return nil, fmt.Errorf("input exceeds 4 MiB")
		}
		return data, nil
	}
	var result json.RawMessage
	switch group {
	case "whoami":
		result, err = c.request(ctx, "GET", "/auth/cli/whoami", "application/json", nil)
		if err == nil {
			var identity map[string]any
			if err = json.Unmarshal(result, &identity); err == nil {
				identity["local_credential_source"] = keySource
				identity["api_url"] = base
				result, err = json.Marshal(identity)
			}
		}
	case "rulebooks":
		// Reads are GraphQL, the same queries the dashboard uses; writes stay REST.
		if action == "list" || action == "get" || action == "versions" {
			if action != "list" {
				if err := require(*id, "id"); err != nil {
					return err
				}
			}
			result, err = c.rulebooksRead(ctx, action, *id, *search, *limit, *offset, *version)
			break
		}
		path := "/v1/rulebooks"
		method := "GET"
		var body []byte
		switch action {
		case "update", "delete":
			if err := require(*id, "id"); err != nil {
				return err
			}
			path += "/" + url.PathEscape(*id)
		}
		switch action {
		case "create", "update":
			body, err = readFile()
			if err != nil {
				return err
			}
			method = "POST"
			if action == "update" {
				method = "PUT"
			}
			result, err = c.request(ctx, method, path, "application/yaml", body)
		case "delete":
			if !*yes {
				return fmt.Errorf("deletion requires --yes")
			}
			status, _, data, reqErr := c.requestRaw(ctx, "DELETE", path, "application/json", nil)
			if reqErr != nil {
				return reqErr
			}
			if status == 409 {
				if msg, ok := formatRulebookHasImportersError(data); ok {
					return errors.New(msg)
				}
			}
			if status < 200 || status >= 300 {
				return fmt.Errorf("Engine HTTP %d: %s", status, redact(string(data), c.key))
			}
			result = data
		}
	case "profiles":
		if action == "create" {
			if e := require(*typeID, "type-id"); e != nil {
				return e
			}
			if e := require(*refValue, "ref-value"); e != nil {
				return e
			}
			if e := require(*name, "name"); e != nil {
				return e
			}
			body, _ := json.Marshal(map[string]string{"type_id": *typeID, "ref_value": *refValue, "name": *name})
			result, err = c.request(ctx, "PUT", "/v1/entity-profiles", "application/json", body)
			break
		}
		fields := `id refKey name profileTypeId createdAt lastActiveAt`
		switch action {
		case "get":
			vars := map[string]any{}
			if *id != "" {
				if *typ != "" || *refValue != "" {
					return fmt.Errorf("use --id or --type with --ref-value")
				}
				vars["id"] = *id
			} else {
				if e := require(*typ, "type"); e != nil {
					return e
				}
				if e := require(*refValue, "ref-value"); e != nil {
					return e
				}
				vars["type"] = *typ
				vars["ref"] = *refValue
			}
			result, err = c.graphql(ctx, `query($id:String,$type:String,$ref:String){entityProfile(id:$id,type:$type,refKey:$ref){`+fields+`}}`, vars)
		case "list":
			if e := require(*typ, "type"); e != nil {
				return e
			}
			result, err = c.graphql(ctx, `query($type:String!,$search:String,$limit:Int,$offset:Int){entityProfilesByType(type:$type,search:$search,limit:$limit,offset:$offset){totalCount items{`+fields+`}}}`, map[string]any{"type": *typ, "search": *search, "limit": *limit, "offset": *offset})
		case "history":
			if e := require(*id, "id"); e != nil {
				return e
			}
			result, err = c.graphql(ctx, `query($id:ID!,$limit:Int,$offset:Int){entityProfileHistory(profileID:$id,limit:$limit,offset:$offset){totalCount threads{id label status}}}`, map[string]any{"id": *id, "limit": *limit, "offset": *offset})
		}
	case "threads":
		switch action {
		case "close":
			if e := require(*id, "id"); e != nil {
				return e
			}
			closeStatus := strings.TrimSpace(*status)
			if closeStatus == "" {
				closeStatus = "cancelled"
			}
			if closeStatus != "completed" && closeStatus != "cancelled" {
				return fmt.Errorf("--status must be completed or cancelled")
			}
			payload := map[string]any{"status": closeStatus}
			if *reason != "" {
				payload["reason"] = *reason
			}
			body, _ := json.Marshal(payload)
			result, err = c.request(ctx, "POST", "/v1/threads/"+url.PathEscape(*id)+"/end", "application/json", body)
			var httpErr *httpError
			if errors.As(err, &httpErr) && httpErr.Status == http.StatusForbidden {
				wsOp := map[string]any{"action": "threadEnd", "threadId": *id, "status": closeStatus}
				if *reason != "" {
					wsOp["reason"] = *reason
				}
				result, err = c.websocket(ctx, wsOp)
			}
		case "start", "resolve", "add-refs":
			var references map[string]string
			var tagList []string
			if e := json.Unmarshal([]byte(*refs), &references); e != nil || references == nil {
				return fmt.Errorf("--refs must be a JSON object of string values")
			}
			if action == "add-refs" {
				if e := require(*id, "id"); e != nil {
					return e
				}
				if len(references) == 0 {
					return fmt.Errorf("--refs must contain at least one reference")
				}
				result, err = c.websocket(ctx, map[string]any{"action": "addRefs", "threadId": *id, "refs": references})
			} else {
				if e := json.Unmarshal([]byte(*tags), &tagList); e != nil || tagList == nil {
					return fmt.Errorf("--tags must be a JSON array of strings")
				}
				operation := map[string]any{"action": "startThread", "label": *label, "rulebookName": *rulebook, "role": *role, "refs": references, "tags": tagList}
				if action == "resolve" {
					key := strings.TrimSpace(*threadKey)
					if key == "" || len(key) > 1024 || !utf8.ValidString(key) {
						return fmt.Errorf("--thread-key must contain 1 to 1024 UTF-8 bytes")
					}
					operation = map[string]any{"action": "thread", "threadKey": key}
					for field, value := range map[string]string{"label": *label, "rulebookName": *rulebook, "role": *role} {
						if value != "" {
							operation[field] = value
						}
					}
					if len(references) > 0 {
						operation["refs"] = references
					}
					if len(tagList) > 0 {
						operation["tags"] = tagList
					}
				}
				result, err = c.websocket(ctx, operation)
			}
		case "get", "verify":
			if e := require(*id, "id"); e != nil {
				return e
			}
			if action == "get" {
				result, err = c.graphql(ctx, `query($id:ID!){thread(id:$id){id label status refs tags startedAt completedAt}}`, map[string]any{"id": *id})
			} else {
				result, err = c.graphql(ctx, `query($id:String!){verifyThreadIntegrity(threadId:$id){verified totalEvents brokenAt error}}`, map[string]any{"id": *id})
			}
		case "list":
			vars := map[string]any{"limit": *limit, "offset": *offset}
			if *status != "" {
				vars["status"] = *status
			}
			result, err = c.graphql(ctx, `query($status:String,$limit:Int,$offset:Int){threads(status:$status,limit:$limit,offset:$offset){totalCount threads{id label status refs}}}`, vars)
		case "find":
			if e := require(*refValue, "ref-value"); e != nil {
				return e
			}
			vars := map[string]any{"value": *refValue, "limit": *limit, "offset": *offset}
			if *refKey != "" {
				vars["key"] = *refKey
			}
			result, err = c.graphql(ctx, `query($key:String,$value:String!,$limit:Int,$offset:Int){threadsByRef(refKey:$key,refValue:$value,limit:$limit,offset:$offset){totalCount threads{id label status refs}}}`, vars)
		}
	case "graphql":
		data, e := readFile()
		if e != nil {
			return e
		}
		var vars map[string]any
		if e = json.Unmarshal([]byte(*variables), &vars); e != nil || vars == nil {
			return fmt.Errorf("--variables must be a JSON object")
		}
		result, err = c.graphql(ctx, string(data), vars)
	}
	if err != nil {
		return err
	}
	if group == "graphql" || *jsonOut {
		err = printJSON(result)
	} else {
		err = renderGeneric(out, group, action, result)
	}
	if err != nil {
		return err
	}
	if group == "threads" && action == "verify" {
		var check struct {
			Integrity struct {
				Verified bool `json:"verified"`
			} `json:"verifyThreadIntegrity"`
		}
		if e := json.Unmarshal(result, &check); e != nil {
			return e
		}
		if !check.Integrity.Verified {
			return fmt.Errorf("thread integrity verification failed")
		}
	}
	return nil
}

func groupHelp(group string) string {
	prefix := "  threadify " + group
	width := helpWidth()
	var lines []string
	for _, line := range strings.Split(help, "\n") {
		if strings.HasPrefix(line, prefix+" ") || line == prefix {
			lines = append(lines, wrapUsageLine(line, width))
		}
	}
	if len(lines) == 0 {
		return overview
	}
	var b strings.Builder
	if summary, ok := groupSummaries[group]; ok {
		fmt.Fprintf(&b, "threadify %s: %s\n\n", group, summary)
	} else {
		fmt.Fprintf(&b, "Threadify %s commands\n\n", group)
	}
	for _, line := range lines {
		b.WriteString(line)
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
	if len(flagNames) > 0 {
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
}
