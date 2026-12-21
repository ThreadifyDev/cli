# Threadify CLI fallback

Download and verify a `threadify` (`threadify-cli`) release from the official
CLI repository. It is installed separately from the `threadify` Engine server.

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
threadify rule setup                                  # Download .threadify/rules.d.ts, rulebook-jobs.d.ts & rulebook-profiles.d.ts
threadify rule pull [name] [--version N]              # Pull rulebooks into threadify/rulebooks/
threadify rule test threadify/rulebooks/refunds.rulebook.ts --since 7d --fail-on 'new-violations>0' --strict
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

```sh
threadify job init refund_notify [--provider nango|fused] # Scaffold threadify/jobs/refund_notify.job.ts & install types
threadify job pull [name] [--version N]               # Pull jobs into threadify/jobs/
threadify job test threadify/jobs/refund_notify.job.ts [--input JSON] [--mock-fused mocks.json]
threadify job diff threadify/jobs/refund_notify.job.ts [--against N]
threadify job sync threadify/jobs/refund_notify.job.ts [--team <slug>] [--publish]
threadify job publish refund_notify --version 1
threadify job runs [name] [--thread-id ID] [--status STATUS]
threadify job graph [--rulebook <name>] [--include-drafts]
```

## Inbound webhooks (`@threadify/webhooks`)

```sh
threadify webhook init stripe-charges                 # Scaffold threadify/webhooks/stripe-charges.webhook.ts & webhook-events.d.ts
threadify webhook pull [name] [--version N]           # Pull webhook handlers into threadify/webhooks/
threadify webhook test threadify/webhooks/stripe-charges.webhook.ts --event stripe.charge.disputed --payload '{"id":"ch_1"}'
threadify webhook diff threadify/webhooks/stripe-charges.webhook.ts [--against N]
threadify webhook sync threadify/webhooks/stripe-charges.webhook.ts [--team <slug>] [--publish]
threadify webhook publish stripe-charges --version 1
threadify webhook list [--team <slug>]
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
threadify profile sync threadify/profiles --yes                              # Syncs every changed .profile.ts in the folder
```

## Resources

```sh
threadify teams list [--include-deleted] [--json]
threadify instructions list [--team <slug>] [--json]
threadify instructions get <slug-or-id> [--team <slug>] [--json]
threadify instructions create --name "Weekly drift audit" --skill process-audit --prompt "Check thread, rulebook, and code drift" --trigger manual [--rulebook NAME ...]
threadify instructions run <slug-or-id> [--wait] [--json]
threadify instructions runs [slug-or-id] [--show-output] [--json]
threadify instructions pause|resume|delete <slug-or-id> [--yes]
threadify api-keys list [--json]
threadify api-keys roles [--json]
threadify api-keys create "CI key" [--ttl 30d | --expires-in 90 | --expires-at YYYY-MM-DD] [--role ci_deployer --team <slug> | --service-account <id-or-name>] [--json]
threadify api-keys revoke <id> [--yes] [--json]
threadify rulebooks list
threadify rulebooks get --id RULEBOOK_ID
threadify rulebooks versions --id RULEBOOK_ID
threadify threads list --status active
threadify threads get --id THREAD_ID
threadify threads resolve --key KEY
threadify threads delete --id THREAD_ID --yes
threadify profiles create --type-id TYPE_ID --ref-value CUST-001 --name "Jane Doe"
threadify profiles list --type customers
threadify profiles get --type customers --ref-value CUST-001
threadify profiles history --id PROFILE_ID
threadify skills install --agent all [--project]
threadify ai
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
