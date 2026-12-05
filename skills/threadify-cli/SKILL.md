---
name: threadify-cli
description: Model, test, and sync TypeScript code rulebooks (@threadify/rules) and entity profiles (@threadify/profiles) in Threadify using the threadify CLI. Use when turning a business workflow or observed Thread into a TypeScript rulebook, backtesting/diffing/syncing rulebooks or entity profiles, defining an entity profile type, creating or finding an entity profile, or connecting customer and business identities to Threads through refs. Do not use as a generic CLI command reference or for Engine administration.
---

# Deliver outcomes with Threadify

Work backward from the business outcome. Use `threadify` (`threadify-cli`) as the
execution channel, not as the subject of the task.

When the user asks to create and save something, carry the work through design,
backtesting/validation, persistence, and verification. Stop after drafting only
when the user explicitly asks for a draft.

## Route the outcome

- To turn a workflow, policy, or observed execution into an enforceable
  TypeScript code rulebook (`@threadify/rules`), read
  [references/contracts.md](references/contracts.md).
- To model a customer or business entity, define its identity keys, create its
  profile type, or create/find a profile, read
  [references/entity-profiles.md](references/entity-profiles.md).
- If the task includes both, create the profile type first when its reference
  keys should automatically associate future Threads with that entity.

## Shared execution rules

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
     automatically fetch missing `.threadify/rules.d.ts` editor types.
   - For entity profiles, write a `.profile.ts` file under `threadify/profiles/`
     importing `profile` (and optionally `query`, `agg`, `col`, `and`, `view`)
     from `@threadify/profiles`. Use `threadify profile init <slug>` for a
     starter scaffold; connected profile commands automatically fetch missing
     `.threadify/profiles.d.ts` editor types.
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
     confirms.
   - For entity profiles, run `threadify profile test <file>` to backtest entity
     matching and metric queries against historical threads and
     `threadify profile diff <file>` to inspect changes before syncing.
     `threadify profile sync <file>` compiles TypeScript locally (embedded
     `esbuild`) and uploads a **draft** version by default (`--team <slug>` for
     admins); pass `--publish` or run
     `threadify profile publish <slug> --version N` only when the user asks to
     promote it live. `threadify profile sync <folder>` (default
     `threadify/profiles`) previews changes and asks once (`--yes` confirms);
     `threadify profile pull [slug]` pulls remote definitions locally.
5. After a successful write, verify the stored result (`contracts list` /
   `contracts versions`, `profile pull` / `profile diff`, or `profiles list` /
   `profiles get` / `profiles history`). Report the business result and stable
   identifier, not a transcript of commands.

## Operational invariants

- Resource commands emit JSON to stdout and errors to stderr. Parse stdout and
  preserve it for machine-readable results.
- Writes are not automatically retried. If acknowledgement times out, query
  state before retrying because the write may already have succeeded.
- Do not delete rulebooks/contracts or replace a locally edited skill unless the
  user explicitly authorizes that destructive action.
- Never place API keys in command arguments, committed files, logs, or output.
  Use managed login, `THREADIFY_API_KEY`, or `config set --api-key-stdin`.
- Use the Threadify SDKs or OTLP to record runtime events (use the CLI to model,
  backtest, sync, inspect, and verify resources):
  - Node.js / TypeScript: `npm install @threadify/sdk` (`Threadify.connect`,
    `thread.can({ action })`, `thread.waitFor(step)` which throws
    `THREADIFY_PERMISSION_DENIED` when a `before` rule denies, and
    `step.success(..., { waitFor: true })` which throws
    `THREADIFY_VALIDATION_VIOLATED` on rule violation).
  - Python: `pip install threadify-sdk`; Go: `github.com/ThreadifyDev/go-sdk`.
  - `threadKey` and OTel trace IDs are scoped **per team** (`Default` keeps
    legacy derivation). To join a thread across teams or organizations, mint a
    signed invite token (`inviteParty` or Dashboard **Invite a team / party**)
    and redeem it via `join(token)`; direct `join(threadId)` is same-team only
    and fails with `code: "invite_required"` across teams.
  - Full SDK & runtime guide: `https://docs.threadify.dev`.
  - OTLP ingestion: `POST /v1/traces` with `Content-Type: application/x-protobuf`
    and header `X-API-Key` (JSON and gRPC are not accepted). Set
    `threadify.thread_token` to attach cross-team spans to an existing thread
    (`threadify.thread_id` is same-team only and returns `invite_required`
    across teams).
