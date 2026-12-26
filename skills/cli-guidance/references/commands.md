# Threadify CLI fallback

Download and verify a `threadify` (`threadify-cli`) release from the official
CLI repository. It is installed separately from the `threadify-engine` server.

```sh
threadify config set api-url https://threadify.example.com
threadify login
threadify whoami
```

For remote terminals, use `threadify login --no-browser`. For automation,
set `THREADIFY_API_KEY` in the process environment. Avoid passing keys as
command arguments.

## Code rulebooks (`@threadify/rules`)

```sh
threadify rule init refunds                           # Scaffold threadify/rulebooks/refunds.rulebook.ts (offline)
threadify rule setup                                  # Download .threadify/rules.d.ts, rulebook-jobs.d.ts & rulebook-profiles.d.ts
threadify rule pull [name] [--version N]              # Pull rulebooks into threadify/rulebooks/
threadify rule test threadify/rulebooks/refunds.rulebook.ts --since 7d [--mock-decisions mocks.json] [--redecide] --fail-on 'new-violations>0' --strict
threadify rule test threadify/rulebooks/refunds.rulebook.ts --fail-on deprecated-imports
threadify rule diff threadify/rulebooks/refunds.rulebook.ts
threadify rule sync threadify/rulebooks/refunds.rulebook.ts            # Uploads Draft (own team, or Default for admins)
threadify rule sync threadify/rulebooks/refunds.rulebook.ts --team payments # Admins: assign new rulebook to a team slug
threadify rule sync threadify/rulebooks/refunds.rulebook.ts --publish  # Promotes Live
threadify rule sync threadify/rulebooks --y                              # Syncs every changed rulebook in the folder
threadify rule share payments --teams checkout,billing                  # Share read-only for cross-team imports (--private | --teams | --engine)
threadify rule summary payments [--summary "..." | --file summary.json | --stdin | --remove] # View or update the lightweight process summary
threadify rule deprecate payments --message "Use payments-v2" --date 2027-01-31 # Notice-only deprecation (--remove to clear)
threadify rule delete payments --yes                                    # Delete rulebook (blocked if active importers exist)
```

## Hosted jobs (`@threadify/jobs`)

Manage code, scheduled, event-triggered, and `ctx.agent` jobs with `threadify job`:

```sh
threadify job init refund_notify [--agent] [--skill SKILL] [--schedule CRON] [--instructions TEXT] [--on EVENT[:TARGET],...] [--provider nango|fused] # Scaffold threadify/jobs/<name>.job.ts & install types
threadify job list [--search TEXT] [--team <slug>] [--limit 50] [--offset 0] [--json]
threadify job pull [name] [--version N]               # Pull jobs into threadify/jobs/
threadify job test threadify/jobs/refund_notify.job.ts [--event NAME] [--input JSON] [--mock-fused mocks.json] [--mock-decisions mocks.json]
threadify job diff threadify/jobs/refund_notify.job.ts [--against N]
threadify job sync threadify/jobs/refund_notify.job.ts [--team <slug>] [--publish]
threadify job publish refund_notify --version 1
threadify job run refund_notify [--input JSON] [--json] # Run a live job now
threadify job pause refund_notify [--json]            # Pause scheduled & event triggers
threadify job resume refund_notify [--json]           # Resume scheduled & event triggers
threadify job delete refund_notify [--version N] --yes # Delete a job or version
threadify job runs [name] [--thread-id ID] [--status STATUS]
threadify job graph [--rulebook <name>] [--include-drafts]
```

## Code entity profiles (`@threadify/profiles`)

```sh
threadify profile init customers                                             # Scaffold threadify/profiles/customers.profile.ts
threadify profile setup                                                      # Refresh .threadify/profiles.d.ts & rulebook-profiles.d.ts (auto-installed by connected commands)
threadify profile pull [slug] [--version N]                                  # Pull profile definitions into threadify/profiles/
threadify profile test threadify/profiles/customers.profile.ts --range 30d --limit 5 [--show-sql]
threadify profile diff threadify/profiles/customers.profile.ts [--against N]
threadify profile sync threadify/profiles/customers.profile.ts               # Uploads Draft (own team, or Default for admins)
threadify profile sync threadify/profiles/customers.profile.ts --team growth # Admins: assign new profile definition to a team slug
threadify profile sync threadify/profiles/customers.profile.ts --publish     # Uploads and promotes Live
threadify profile publish customers --version 1                              # Promotes an existing Draft version to Live
threadify profile delete customers [--version N] --yes                       # Delete profile definition or version
threadify profile sync threadify/profiles --yes                              # Syncs every changed .profile.ts in the folder
```

## Resources

```sh
threadify teams list [--include-deleted] [--json]
threadify api-keys list [--json]
threadify api-keys roles [--json]
threadify api-keys create "CI key" [--ttl 30d | --expires-in 90 | --expires-at YYYY-MM-DD] [--role ci_deployer --team <slug> | --service-account <id-or-name> | --new-service-account] [--json]
threadify api-keys revoke <id> [--yes] [--json]
threadify rulebooks list
threadify rulebooks get --id RULEBOOK_ID
threadify rulebooks versions --id RULEBOOK_ID
threadify threads list --status active
threadify threads get --id THREAD_ID
threadify threads resolve --thread-key KEY
threadify threads find --ref-value VAL [--ref-key KEY]
threadify threads add-refs --id THREAD_ID --refs '{"order_id":"123"}'
threadify threads attach-rulebook --id THREAD_ID --rulebook eu-gdpr --reason "Billing country is DE"
threadify threads close --id THREAD_ID --status completed [--reason "..."]
threadify threads verify --id THREAD_ID
threadify threads delete --id THREAD_ID --yes
threadify profiles create --type-id TYPE_ID --ref-value CUST-001 --name "Jane Doe"
threadify profiles list --type customers
threadify profiles get --type customers --ref-value CUST-001
threadify profiles history --id PROFILE_ID
threadify skills install --agent all [--project]
threadify agent [PROMPT] [--once] [--auto] [--read-only] [--max-turns N] [--doc PATH] [--skill PATH] [--json]
threadify ai status | set [--enabled] [--base-url URL] [--model ID] [--decision-model ID | --clear-decision-model] | test | reset
threadify otel install
threadify-otel init
threadify-otel init --service payments
threadify-otel start --config threadify-otel.toml
threadify-otel operations
threadify-otel status
```

Use `threadify help <command>`, `threadify help all` or the public command guide for flags beyond these.
The CLI prints human-readable text to stdout by default (pass `--json` for
machine-readable JSON; `graphql` always prints JSON) and writes errors to stderr. It does not record
runtime step events directly; use a Threadify SDK or `threadify-otel` for those.
