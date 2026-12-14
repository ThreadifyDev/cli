---
name: threadify-cli
description: Instrument applications with Threadify (JS/TS, Python, Go, Browser SDKs, and standalone threadify-otel) and model, test, and sync TypeScript code rulebooks (@threadify/rules), entity profiles (@threadify/profiles), hosted jobs (@threadify/jobs), and inbound webhooks (@threadify/webhooks) using the threadify CLI. Use when adding or migrating Threadify step tracking or pre-action gates to a codebase, configuring threadify-otel, turning a business job or observed Thread into a rulebook, building hosted jobs with ctx.http/ctx.fused, authoring inbound provider webhook handlers, defining entity profile types, or verifying/syncing Threadify resources. Do not use as a generic Engine administration reference.
---

# Deliver outcomes with Threadify

## Instrument an application

Share one connection from startup to shutdown. Wrap each critical business
function once. Reuse an existing thread with `thread.step`. If several actions
need the same thread, or you need a permission check or wait, open the thread
once when its key becomes known and pass it downstream. For one action with
only a key or ID, use `connection.step` directly.
See [the SDK examples](references/instrumentation.md).

## Route other requests

- To turn a workflow, policy, or observed execution into an enforceable
  TypeScript code rulebook (`@threadify/rules`), read
  [references/rulebooks.md](references/rulebooks.md).
- To model a customer or business entity, define its identity keys, create its
  profile type, or create/find a profile, read
  [references/entity-profiles.md](references/entity-profiles.md).
- To let a rule trigger code in a service, register a trigger-only step on
  the shared SDK connection. See [references/instrumentation.md](references/instrumentation.md).
- To build a durable async hosted job (`@threadify/jobs`) triggered by
  a rulebook's `ctx.triggerStep(...)` (using `ctx.http` or `ctx.fused`),
  read [references/jobs.md](references/jobs.md).
- To map inbound external provider webhooks (`@threadify/webhooks`) onto
  Threadify thread steps, read [references/webhooks.md](references/webhooks.md).
- If the task includes both, create the profile type first when its reference
  keys should automatically associate future Threads with that entity.

## Shared execution rules

When asked to create and save a resource, carry it through design, validation,
persistence and verification. Stop at a draft when the user requests one.

1. Establish the intended Engine and identity with `threadify whoami` before
   mutations when the target is not already clear. Authentication is a
   prerequisite, not the deliverable. Every user and service account belongs to
   one team (admins belong to the `Default` team and see across all teams; run
   `threadify teams list` to inspect team slugs).
2. Infer reasonable business structure from the user's description and existing
   Thread data. Ask only for information whose absence would materially change
   identity, prerequisites, or enforcement.
3. Produce a reviewable artifact before persistence:
   - For rulebooks, write a `.rulebook.ts` file under `threadify/rulebooks/`
     importing `rulebook` and `buildRule` from `@threadify/rules`. Use
     `threadify rule init <name>` for an empty scaffold; connected rule commands
     automatically fetch missing `.threadify/rules.d.ts`,
     `.threadify/types/rulebook-jobs.d.ts`, and
     `.threadify/types/rulebook-profiles.d.ts` editor types.
   - For entity profiles, write a `.profile.ts` file under `threadify/profiles/`
     importing `profile` (and optionally `query`, `agg`, `col`, `and`, `view`)
     from `@threadify/profiles`. Use `threadify profile init <slug>` for a
     starter scaffold; connected profile commands automatically fetch missing
     `.threadify/profiles.d.ts` editor types, and `profile setup`, `profile sync`,
     and `profile publish` refresh `.threadify/types/rulebook-profiles.d.ts` for
     `ctx.profiles.*` autocomplete in rulebooks.
   - For hosted jobs, write a `.job.ts` file under `threadify/jobs/`
     importing `job` from `@threadify/jobs`. Use `threadify job init <name>`
     to scaffold and install `.threadify/jobs.d.ts`, `.threadify/types/fused-operations.d.ts`,
     and `.threadify/types/rulebook-jobs.d.ts`.
   - For inbound webhooks, write a `.webhook.ts` file under `threadify/webhooks/`
     importing `webhook` from `@threadify/webhooks`. Use `threadify webhook init <name>`
     to scaffold and install `.threadify/webhooks.d.ts` + `.threadify/types/webhook-events.d.ts`.
4. Validate before publishing:
   - For rulebooks, run `threadify rule test <file>` to backtest against
     historical threads and `threadify rule diff <file>` to inspect changes
     before syncing. `threadify rule sync <file>` compiles TypeScript locally
     (embedded `esbuild`, no Node.js required) and uploads a **draft** version
     by default; only pass `--publish` when the user asks to promote it live
     immediately. New rulebooks belong to the caller's team (admins default to
     `Default`, or pass `--team <slug>` to assign a specific team).
     `threadify rule sync <folder>` (default `threadify/rulebooks`) previews
     which rulebooks changed and their new versions, then asks once; `--y`
     confirms. Use `threadify rule share <name> --private | --teams a,b | --engine`
     to share a rulebook for cross-team imports (imports only; never shares
     threads), `threadify rule deprecate <name> --message "..." [--date YYYY-MM-DD]`
     (or `--remove`) for notice-only deprecation warnings (`--fail-on deprecated-imports`
     in CI), and `threadify rule delete <name> [--version N] --yes` to remove
     unused rulebooks or versions.
   - For entity profiles, run `threadify profile test <file>` to backtest entity
     matching and metric queries against historical threads and
     `threadify profile diff <file>` to inspect changes before syncing.
     `threadify profile sync <file>` compiles TypeScript locally (embedded
     `esbuild`) and uploads a **draft** version by default (`--team <slug>` for
     admins); pass `--publish` or run
     `threadify profile publish <slug> --version N` only when the user asks to
     promote it live. `threadify profile sync <folder>` (default
     `threadify/profiles`) previews changes and asks once (`--yes` confirms);
     `threadify profile pull [slug]` pulls synced code definitions locally
     (profiles with no synced code version yet must be created with
     `threadify profile init` and synced).
   - For hosted jobs, run `threadify job test <file>` (with `--mock-fused`
     or `--mock-http` for safe dry runs) and `threadify job diff <file>` before
     `threadify job sync <file>` (`draft` by default; pass `--publish` or run
     `threadify job publish <name> --version N` only when asked). Verify wiring
     with `threadify job graph`.
   - For inbound webhooks, run `threadify webhook test <file> --event <service.event> --payload '...'`
     to verify step mapping and dry-run thread resolution (`join_existing` vs `start_new`)
     before `threadify webhook sync <file>` (`draft` by default; `--publish` when asked).
5. After a successful write, verify the stored result (`rulebooks list` /
   `rulebooks versions`, `profile pull` / `profile diff`, `profiles list` /
   `profiles get` / `profiles history`, `job graph` / `job runs`, or
   `webhook list`). Report the business result and stable identifier, not a
   transcript of commands.

## Operational invariants

- Resource commands emit human-readable text to stdout by default; pass
  `--json` for machine-readable JSON (`graphql` always prints JSON). Errors go
  to stderr.
- Writes are not automatically retried. If acknowledgement times out, query
  state before retrying because the write may already have succeeded.
- Do not delete rulebooks or replace a locally edited skill unless the
  user explicitly authorizes that destructive action.
- Never place API keys in command arguments, committed files, logs, or output.
  Use managed login, `THREADIFY_API_KEY`, or `config set --api-key-stdin`.
- Use the Threadify SDKs (`@threadify/sdk`, `@threadify/sdk/browser`,
  `threadify-sdk`, `github.com/ThreadifyDev/go-sdk`) or standalone
  `threadify-otel` to record runtime events, and the CLI to model, backtest,
  sync, inspect, and verify resources. See
  [references/instrumentation.md](references/instrumentation.md) for exact SDK
  signatures, connection lifecycle, `can()`/`waitFor()` gating, `threadKey`
  team scoping, cross-team invite tokens, and `threadify-otel` setup. Full docs:
  `https://docs.threadify.dev`.
