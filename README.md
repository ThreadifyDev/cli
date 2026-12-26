# Threadify CLI

A standalone client for managing a running Threadify Engine. This repository has
its own Go module, tests, CI and release archives. It does not link or start the
Engine, PostgreSQL or NATS.

- [Install](#install)
- [Connect and sign in](#connect-and-sign-in)
- [AI Agent (`threadify agent`)](#ai-agent-threadify-agent)
- [Code rulebooks](#code-rulebooks)
- [Coding-agent skill](#coding-agent-skill)
- [Automation and configuration](#automation-and-configuration)
- [Commands](#commands)
- [Build and test](#build-and-test)
- [CI and releases](#ci-and-releases)

## Install

### Installer script

`install.sh` downloads the latest (or a pinned) release, verifies it against the
published `checksums.txt`, and installs the `threadify` binary atomically:

```sh
curl -fsSL https://raw.githubusercontent.com/ThreadifyDev/cli/main/install.sh | sh
```

Or download the script first to review it:

```sh
curl -fsSL https://raw.githubusercontent.com/ThreadifyDev/cli/main/install.sh -o install.sh
sh install.sh
```

| Flag | Description |
| --- | --- |
| `--version VERSION` | Install a specific stable release (e.g. `v0.1.0`); default: latest |
| `--bin-dir DIR` | Binary directory; default: `$HOME/.local/bin` |
| `--help` | Show usage |

The installer supports Apple Silicon macOS, x86-64 Linux and x86-64 Windows
(Git Bash). It does not edit shell profiles or start services. If `$HOME/.local/bin`
is not already on your `PATH`, add it so you can run `threadify` from any directory.

### Build from source

```sh
make build
```

This compiles the CLI and also creates a `threadify-cli` alias symlink.

### Manual release download

Download a release archive for Apple Silicon macOS, x86-64 Linux or x86-64
Windows, verify it against `checksums.txt`, extract it and put `threadify`
(`threadify.exe` on Windows) on your PATH. Archives include this guide
and a portable coding-agent skill.

## Connect and sign in

Point the CLI at your Engine and sign in:

```sh
threadify config set api-url https://threadify.example.com
threadify login
threadify whoami
```

Or select the Engine during login:

```sh
threadify login --api-url https://threadify.example.com
# On a remote terminal, print the approval URL without opening a browser:
threadify login --api-url https://threadify.example.com --no-browser
```

With no configured URL, `login` prompts for it. Use `--no-input` or `CI=true`
to require an explicit/configured URL. The browser opens the Engine's configured
Threadify dashboard. Sign in with your Threadify account or an existing API key,
then click **Approve CLI login**. Approval is explicit even if already signed in.
The CLI generates its credential locally; neither the browser nor the Engine
receives that credential in plaintext. Enrollment expires after five minutes;
the resulting credential expires after 30 days. User status and source-key
revocation are checked on requests, and user role/status changes revoke existing
CLI logins. Service-account approval retains the service identity and permissions.

The Engine needs `server.browser_origin` (or `THREADIFY_BROWSER_ORIGIN`) set to
the exact address people open the dashboard at.

```sh
threadify logout                # Revoke the saved managed CLI login
threadify config get api-url
threadify config show           # Key redacted
```

Logout targets the saved login at its saved Engine, regardless of ambient
URL/key overrides. It retains local state on a failed revocation so you can
retry. Manually configured API keys are not revoked by logout. Ambient
`THREADIFY_API_KEY` credentials remain available after logout.

## AI Agent (`threadify agent`)

Starts an interactive REPL—or runs a single-shot prompt with `--once`—against
the Engine's AI assistant using read-only local repository tools (including
Mermaid, BPMN, and PDF inspection/search, plus read-only local HTTP `GET` via
`fetch_url` for exact `http://`/`https://` URLs you include in your own
messages). Proposed `.rulebook.ts` files are
compiled locally via embedded `esbuild` before writing, and scoped Threadify
instrumentation or code changes are produced as standard `git apply`-compatible
`.patch` files you can preview, open in your editor (`o`), save (`s`), apply
(`y`), decline (`n`), or revert with `/undo` (without `git`, confirmed changes
are written directly). Ephemeral agent sessions are deleted automatically when
the CLI exits.

```sh
# Interactive REPL
threadify agent
threadify agent "Draft a rulebook for checkout.ts" --doc ./docs/checkout.bpmn --skill ./skills/compliance

# Single-shot & non-interactive
threadify agent --once "Audit payment steps against threadify/rulebooks/payments.rulebook.ts"
cat prompt.txt | threadify agent --once --json
threadify agent --auto "Add threadify.step_name spans to orders.ts"
```

| Flag | Default / Env | Behavior |
| --- | --- | --- |
| `--dir PATH` | Git root or current directory | Repository root exposed to read-only local tools. |
| `--rulebooks-dir PATH` | `threadify/rulebooks` | Output directory for proposed `.rulebook.ts` files. |
| `--skill PATH` | — | Mounts a read-only external skill directory or file at `@skills/<name>` (repeatable). |
| `--doc PATH` | — | Mounts a read-only doc directory or file (PDF, BPMN, Mermaid, Markdown) at `@docs/<name>` (repeatable). |
| `--model ID` | `THREADIFY_CLI_AGENT_MODEL` → `THREADIFY_AGENT_MODEL` | Overrides the model for CLI agent turns (otherwise uses the Engine's `ai.gateway.cli_model` / `model`). |
| `--thinking` | `false` | Expands full agent reasoning blocks live instead of collapsing them. |
| `--once` | `false` | Runs a single prompt (from positional arguments or piped stdin) and exits. |
| `--yes`, `-y` | `false` | Applies valid proposed rulebooks and code changes without prompting. |
| `--auto` | `false` | Runs one clear task non-interactively: implies `--once --yes` and disables `ask_question`. |
| `--read-only` | `false` | Disables local file-edit, patch, and write tools (for CI checks, git hooks, or read-only audits). |
| `--max-turns N` | — | Caps the maximum reasoning/tool turns for the CLI agent session. |
| `--json` | `false` | Emits structured JSON output (only valid with `--once` or `--auto`). |

Interactive slash commands: `/thoughts`, `/thinking`, `/changes` (`/patches`),
`/undo`, `/patch save [PATH]`, `/clear`, `/help`, `/exit` (`/quit`). Requires an
Engine running with `--with-agent`; uses a `5m`
default `--timeout`.

## Code rulebooks

Manage TypeScript rulebooks directly from your repo without Node.js (TypeScript
compilation is embedded in the CLI via `esbuild`):

```sh
threadify rule init refunds                           # Create an empty local threadify/rulebooks/refunds.rulebook.ts
threadify rule setup                                  # Refresh editor types (optional)
threadify rule pull [name] [--version N]              # Pull rulebook(s) into threadify/rulebooks/ and update lockfile
threadify rule diff threadify/rulebooks/refunds.rulebook.ts [--against N]
threadify rule diff refunds@1 refunds@2               # Compare two remote versions
threadify rule test threadify/rulebooks/refunds.rulebook.ts --since 7d --ref tier=enterprise --mock-decisions mocks.json --fail-on 'new-violations>0' --fail-on deprecated-imports --strict
threadify rule sync threadify/rulebooks/refunds.rulebook.ts          # Uploads a Draft version by default
threadify rule sync threadify/rulebooks/refunds.rulebook.ts --publish # Promotes straight to Live (prompts on shared reach)
threadify rule sync [threadify/rulebooks] [--y] [--fail-on deprecated-imports]
threadify rule summary refunds [--summary "..." | --file summary.json | --stdin | --remove] # View or update lightweight process summary
threadify rule share refunds --teams billing,support [--yes]         # Share with specific teams (--private | --engine for admins)
threadify rule deprecate refunds --message "Use refunds-v2" --date 2027-01-31
threadify rule deprecate refunds --remove                            # Remove deprecation notice
threadify rule delete refunds [--version N] [--yes]                  # Delete rulebook or version (blocked while active importers exist)
```

To start from scratch, run `threadify rule init refunds` in your repository.
It works without an Engine URL or login and never overwrites an existing file.
Use `--dir PATH` to choose another output directory, or `--json` for structured output.
Open the generated file and copy its example check into the rules array, then
uncomment and adapt it, or write your own check. An empty
scaffold must contain at least one rule or import before the Engine accepts it.

Then [sign in](#connect-and-sign-in) and upload with
`threadify rule sync threadify/rulebooks/refunds.rulebook.ts`.
Sync creates a draft for review before publishing.

`threadify rule sync` with a folder, or with no argument for `threadify/rulebooks`,
finds every `.rulebook.ts`, shows which rulebooks changed and the version each
would become, and asks once before syncing. Unchanged rulebooks are skipped,
imported rulebooks are synced first, and `--y` (or `--yes`) confirms without asking.
A rulebook changed on the Engine since your last sync stops the whole run until
you pull and merge, or pass `--force`. `--json` needs `--y`.

`init`, `pull`, `diff`, `test`, and `sync` automatically download missing editor
types into `.threadify/rules.d.ts` and create a missing `.threadify/tsconfig.json`.
Existing files are reused. Offline `init` still creates the scaffold; a later
connected rule command retries the download. Editor setup failures never block
the main command, and setup notices stay silent unless you pass `--verbose`
(they go to stderr, so `--json` output stays valid).
Use `threadify rule setup` only to refresh the types explicitly; it preserves
your existing editor config.

## Hosted jobs

Choose a connector when creating a job:

```sh
threadify job init notify_customer --provider=nango
threadify job init refund_order --provider=fused
```

Unified `ctx.connectors(op, input?, opts?)` auto-routes to Fused or Nango and
exposes `.fused` and `.nango` sub-clients. Nango starters use `ctx.nango` with
`providerConfigKey` and `connectionId` from the job input. Fused starters use
`ctx.fused` and refresh operation types from the connected Fused App. Both put
the connector call inside a checkpointed step; replace the example action or
operation with one configured in your connector. Credentials stay in the team's
Engine connector configuration.

Omit `--provider` for the existing HTTP starter. Omit the job name to refresh
editor types only. `--provider=nango` skips Fused type discovery and preserves
any existing Fused types. Scaffolding also works offline.

## Coding-agent skills

Every binary embeds the **11 modular canonical Threadify Agent Skills**
(`cli-guidance`, `sdk-guidance`, `otel-guidance`, `rulebook-design`,
`profile-design`, `job-design`, `connector-guidance`, `process-design`,
`process-audit`, `repo-inspection`, `thread-analysis`). They teach coding agents
to instrument workflows, author and test rulebooks, entity profiles, and hosted
jobs, audit processes against live threads/code/docs, and verify results.
Install them for a supported coding agent at user scope:

```sh
threadify skills install --agent copilot
threadify skills install --agent claude
threadify skills install --agent cursor
threadify skills install --agent codex
# Or install all four native copies:
threadify skills install --agent all
```

Use `--project` to install into the current Git repository rather than the user
profile. User scope is the default; `--user` makes it explicit. Existing local
edits are preserved: installation stops if a different copy exists unless
`--force` is supplied. The command lists each target path and whether it was
installed, unchanged, or replaced (`--json` for the same as JSON).

The native destinations are (`<skill>` is each of the 11 skill names):

| Agent | User scope | Project scope |
| --- | --- | --- |
| GitHub Copilot | `~/.copilot/skills/<skill>` | `.github/skills/<skill>` |
| Claude Code | `~/.claude/skills/<skill>` | `.claude/skills/<skill>` |
| Cursor | `~/.cursor/skills/<skill>` | `.cursor/skills/<skill>` |
| OpenAI Codex | `$CODEX_HOME/skills/<skill>` or `~/.codex/skills/<skill>` | `.agents/skills/<skill>` |

General ChatGPT does not load local skill directories; use the `codex` target
for OpenAI's coding agent. Release archives also contain the reviewable source
under `skills/<skill>`. The skills contain no credentials and do not
configure an Engine by itself.

## Automation and configuration

For scripts and service accounts, configure the URL and supply an API key:

```sh
threadify config set api-url https://threadify.example.com
export THREADIFY_API_KEY='<personal-or-service-account-key>'
threadify rulebooks list
```

To save a key without putting it in command arguments, pipe it on stdin:

```sh
printf '%s' "$THREADIFY_API_KEY" | threadify config set --api-key-stdin
```

`threadify config set api-key KEY` is also supported, but shell history can
record arguments. CLI config lives at `$XDG_CONFIG_HOME/threadify/cli.yaml`,
defaulting to `$HOME/.config/threadify/cli.yaml`. Override it with
`THREADIFY_CLI_CONFIG`. It is separate from the server's `config.yaml` and is
written atomically with file mode `0600` on Unix. Changing its API URL clears
the saved credential to avoid sending it to a different Engine.

URL precedence: `--api-url` (alias `--engine-url`), `THREADIFY_API_URL`,
`THREADIFY_ENGINE_URL`, saved config. Credential precedence: `--key`, saved
credential for that exact Engine URL, then `THREADIFY_API_KEY`. Global
connection flags can precede the command or follow it. Proxy path prefixes
are retained. HTTP redirects are rejected so credentials cannot be forwarded
to a different endpoint.

Resource commands print readable text to stdout by default (pass `--json` for
machine-readable JSON; `graphql` always prints JSON), write errors to stderr,
exit nonzero on failure, and accept `--timeout 30s`. Writes are not automatically retried.
An acknowledgement timeout can mean the operation succeeded; query its state
before retrying. Use `--file -` to read a document from stdin.

## Commands

### Rulebooks

```sh
threadify rulebooks list --search checkout --limit 25 --offset 0
threadify rulebooks get --id RULEBOOK_ID
threadify rulebooks versions --id RULEBOOK_ID
threadify rulebooks get --id RULEBOOK_ID --version 1
threadify rulebooks delete --id RULEBOOK_ID --yes
```

Use `threadify rule sync` (above) to compile and upload TypeScript rulebooks,
and `threadify rule share` / `rule deprecate` / `rule delete` to manage
cross-team sharing, deprecation notices, and deletion.
Deletion requires `--yes` and is refused (`409`) while any active importer
(`live`, `testing`, or `draft`) still imports the rulebook or version. Rulebook
validation and permissions are enforced by the Engine.

### Entity profile definitions and profiles

Profiles bring together the workflows associated with a customer, order or other
entity. Manage TypeScript entity profile definitions (`@threadify/profiles`)
directly from your repo without Node.js (compiled locally via embedded `esbuild`):

```sh
threadify profile init customers                                     # Create threadify/profiles/customers.profile.ts
threadify profile setup                                              # Refresh editor types (optional)
threadify profile pull [slug] [--version N]                          # Pull profile definition(s) into threadify/profiles/
threadify profile diff threadify/profiles/customers.profile.ts [--against N]
threadify profile diff customers@1 customers@2                       # Compare two remote versions
threadify profile test threadify/profiles/customers.profile.ts --range 30d --limit 5 [--show-sql]
threadify profile sync threadify/profiles/customers.profile.ts       # Uploads a Draft version by default
threadify profile publish customers --version 1                      # Promotes a version to Live
threadify profile delete customers [--version N] --yes               # Delete a profile definition or version
threadify profile sync threadify/profiles/customers.profile.ts --publish
threadify profile sync [threadify/profiles] [--yes]                  # Syncs every changed profile in a folder after one preview
```

`init` works without an Engine URL or login and never overwrites an existing file.
Connected profile commands automatically download missing editor types into
`.threadify/profiles.d.ts` and create an isolated `threadify/profiles/tsconfig.json`
(plus `.threadify/profiles.tsconfig.json`).
A profile definition can match one to five reference keys (`refs`), define custom
metrics (`query`, `agg`, `col`, `and`), and configure an `overview: view(...)`
layout.

Manage explicit runtime entity profile instances with `threadify profiles`:

```sh
threadify profiles create --type-id TYPE_ID --ref-value CUST-001 --name 'Jane Doe'
threadify profiles list --type Customers
threadify profiles get --type Customers --ref-value CUST-001
threadify profiles get --id PROFILE_ID
threadify profiles history --id PROFILE_ID
```

Use the profile definition ID returned by `profile sync --json` (or GraphQL
`profileDefinitions`) for `TYPE_ID`. With a live `customers` definition matching
`customer_id`, threads carrying a `customer_id` reference contribute to that
customer's profile automatically.

Create a named profile before activity arrives, or let Threadify create it from
matching references. Repeating `profiles create` for the same type and reference
updates its name while keeping its ID. New activity may take a moment to appear.

You need `entity_profile_type.update` to sync or publish a profile definition
and to create or rename a profile. Your installation's profile limits apply.

### Threads and references

`threads resolve --thread-key KEY` atomically creates or resumes an application key.
Creation options preserve their stored values on resume. Use only the same key on
later requests to load the pinned rulebook; a conflicting rulebook is rejected.
Closed threads cannot accept writes. `threads start` creates an unkeyed thread;
prefer `threads resolve` for keyed threads.


```sh
threadify threads resolve --thread-key order:ORD-1001 --label 'Order ORD-1001' --rulebook checkout --role worker \
  --refs '{"order_id":"ORD-1001","customer_id":"CUST-001"}' --tags '["checkout"]'
threadify threads get --id THREAD_ID
threadify threads list --status active --limit 25 --offset 0
threadify threads find --ref-key order_id --ref-value ORD-1001
threadify threads add-refs --id THREAD_ID --refs '{"ticket_id":"T-123"}'
threadify threads attach-rulebook --id THREAD_ID --rulebook eu-gdpr --reason "Billing country is DE"
threadify threads close --id THREAD_ID --status completed
threadify threads verify --id THREAD_ID
threadify threads delete --id THREAD_ID --yes
```

`--rulebook` and `--role` are optional for rulebook-free threads. Finding by ref
returns every matching thread; refs are not unique thread identifiers. `close`
requires an explicit `completed` or `cancelled` status. `verify` prints integrity
results and exits nonzero when verification fails. Use SDKs or OTEL for event
instrumentation; the CLI manages and inspects resources.

For other Engine queries:

```sh
threadify graphql --file query.graphql --variables '{"id":"THREAD_ID"}'
threadify help all
```

### Jobs

Manage code, scheduled, event-triggered, and `ctx.agent` jobs with `threadify job`:

```sh
threadify job init weekly_drift_audit --agent --skill process-audit --schedule "0 9 * * 1" \
  --instructions "Check thread, rulebook, and code drift"
threadify job list [--json]
threadify job test threadify/jobs/weekly_drift_audit.job.ts [--mock-decisions mocks.json] [--json]
threadify job sync threadify/jobs/weekly_drift_audit.job.ts [--team <slug>] [--publish]
threadify job run weekly_drift_audit [--input JSON] [--json]
threadify job pause weekly_drift_audit [--json]
threadify job resume weekly_drift_audit [--json]
threadify job runs [name] [--status STATUS] [--limit 20] [--json]
```

### API keys

```sh
threadify api-keys list [--json]
threadify api-keys roles [--json]
threadify api-keys create "CI key" [--ttl 30d | --expires-in 90 | --expires-at YYYY-MM-DD] \
  [--role ci_deployer --team <slug> | --service-account <id-or-name> | --new-service-account] [--json]
threadify api-keys revoke <id> [--yes] [--json]
```

### OpenTelemetry bridge (`threadify-otel`)

OpenTelemetry ingestion runs as an optional standalone binary (`threadify-otel`)
in your own infrastructure so unticked spans and sensitive attributes are
filtered locally before reaching your Threadify Engine. `threadify otel install`
is the only `threadify` command for it; it downloads and verifies the binary.
Everything else is run with `threadify-otel` directly:

```sh
threadify otel install
threadify-otel init                           # Creates threadify-otel.toml (includes threadify/otel/*.toml)
threadify-otel init --service payments        # Optional per-service file in threadify/otel/payments.toml
threadify-otel start --config threadify-otel.toml
```

Inspect observed `(service, operation)` names and available attribute keys from
a running bridge, then edit `threadify-otel.toml` or per-service TOML files in
`threadify/otel/` — policy edits hot-reload automatically on save (~2s poll, or
send `SIGHUP` for immediate reload):

```sh
threadify-otel operations
threadify-otel status
threadify-otel validate                       # Validates threadify-otel.toml + includes (or threadify/otel/)
```

`threadify-otel` also runs on servers or containers without `threadify`
(download it from the releases page). Credentials automatically inherit `~/.config/threadify/cli.yaml` or
`THREADIFY_API_URL` + `THREADIFY_API_KEY`.

## Build and test

```sh
make build
make test
./bin/threadify --help
```

The CLI bundles TypeScript with embedded `esbuild` and reads the resulting
JavaScript syntax tree with `tdewolff/parse`. Profiles and hosted jobs check
restricted packages in esbuild's import records, including unused imports and
dependencies of local helpers. Use `import type` or `export type` for declarations
that should disappear during compilation.

The CLI also uses gRPC and YAML parsing. HTTP, crypto, configuration
and command parsing use the Go standard library.
The bundle script rejects Engine runtime dependencies in the client build graph.

The remote is `https://github.com/ThreadifyDev/cli.git`.

## CI and releases

`.github/workflows/cli.yml` runs CLI race tests and packages the CLI and
OpenTelemetry helper for all three platforms with checksums. Every run tests
the packaged CLI on Linux and Windows. Release tags, manual runs, platform
or packaging changes, and runs with missing Git history also test on Apple Silicon.

With `THREADIFY_ENGINE_INTEGRATION=true`, the integration job checks out the
Engine, runs the Engine authentication suite with
PostgreSQL, and exercises the packaged CLI against a real compiled Engine using
disposable PostgreSQL and a Registry fixture. Login approval, revocation,
rulebooks, profiles, thread refs and integrity verification are covered.

Configure repository variables `THREADIFY_ENGINE_REPOSITORY` (default
`ThreadifyDev/engine`) and `THREADIFY_ENGINE_REF` (default `main`). Pin a
compatible commit for reproducible releases. For a private Engine repository,
set a read-only `THREADIFY_ENGINE_READ_TOKEN` secret. This CLI needs an Engine
revision with `/auth/cli/*`, `/v1/profiles/sync`, `/v1/entity-profiles` and
support for `THREADIFY_E2E_CLI_BINARY` in the Engine E2E harness. Publish those
Engine changes before enabling releases here. The browser approval UI must also
be deployed for interactive login.

Main/PR builds upload workflow artifacts without publishing. A stable `vX.Y.Z`
tag publishes a GitHub release only after all test and native smoke jobs pass.
The release is in this CLI repository, independent of Engine release versions.

To build bundles locally, choose a fresh output directory:

```sh
python3 .github/scripts/build_cli.py --version 1.2.3 \
  --commit "$(git rev-parse HEAD)" --output /tmp/threadify-cli-release
```

To run E2E locally, from an Engine checkout's `threadify-go` directory:

```sh
THREADIFY_SMOKE_BINARY=/absolute/path/to/threadify-engine \
THREADIFY_E2E_CLI_BINARY=/absolute/path/to/threadify \
  go test ./cmd/server -run '^TestStandaloneJobs$/^management_cli$' -v -count=1
```
