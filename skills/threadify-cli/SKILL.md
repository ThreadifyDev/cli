---
name: threadify-cli
description: Model and persist service-delivery outcomes in Threadify using threadify-cli. Use when turning a business workflow or observed Thread into a validated contract, creating or updating a contract, defining an entity profile type, creating or finding an entity profile, or connecting customer and business identities to Threads through refs. Do not use as a generic CLI command reference or for Engine administration.
---

# Deliver outcomes with Threadify

Work backward from the business outcome. Use `threadify-cli` as the execution
channel, not as the subject of the task.

When the user asks to create and save something, carry the work through design,
validation, persistence, and verification. Stop after drafting only when the
user explicitly asks for a draft.

## Route the outcome

- To turn a workflow, policy, or observed execution into an enforceable
  contract, read [references/contracts.md](references/contracts.md).
- To model a customer or business entity, define its identity keys, create its
  profile type, or create/find a profile, read
  [references/entity-profiles.md](references/entity-profiles.md).
- If the task includes both, create the profile type first when its reference
  keys should automatically associate future Threads with that entity.

## Shared execution rules

1. Establish the intended Engine and identity with `threadify-cli whoami` before
   mutations when the target is not already clear. Authentication is a
   prerequisite, not the deliverable.
2. Infer reasonable business structure from the user's description and existing
   Thread data. Ask only for information whose absence would materially change
   identity, ownership, or enforcement.
3. Produce a reviewable artifact before persistence: a `.feature` contract or a
   profile-type YAML file. Keep it in the user's project when it belongs in
   version control; otherwise pass it with `--file -`.
4. Validate before saving whenever the resource supports preview. Resolve
   diagnostics rather than persisting a known-invalid artifact.
5. After a successful write, use the returned ID and a read command to verify
   the stored result. Report the business result and stable identifier, not a
   transcript of commands.

## Operational invariants

- Resource commands emit JSON to stdout and errors to stderr. Parse stdout and
  preserve it for machine-readable results.
- Writes are not automatically retried. If acknowledgement times out, query
  state before retrying because the write may already have succeeded.
- Do not delete contracts or replace a locally edited skill unless the user
  explicitly authorizes that destructive action.
- Never place API keys in command arguments, committed files, logs, or output.
  Use managed login, `THREADIFY_API_KEY`, or `config set --api-key-stdin`.
- Use SDKs or OTLP to record runtime events. Use the CLI to model, persist,
  inspect, and verify Threadify resources.
