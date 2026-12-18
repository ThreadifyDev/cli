---
name: rulebook-design
description: Write, create, revise, review, or explain a Threadify TypeScript code rulebook (@threadify/rules) using observed workflow evidence and the user's intent.
---

# Threadify rulebook design

Author, backtest, share, and sync TypeScript code rulebooks (`@threadify/rules`) that gate steps, enforce invariants, and manage thread deadlines.

Rulebooks are TypeScript files in the user's repo, for example
`threadify/rulebooks/refunds.rulebook.ts`. The Engine compiles and executes them
deterministically inside an isolated JavaScript sandbox.

## Gathering evidence

1. For an existing thread or rulebook, recover its exact identity first (for
   example via `search_threads`, `get_thread`, or `threadify rulebooks list`).
   Do not silently choose an unrelated recent thread as the user's workflow.
   Load [references/graphql.md](references/graphql.md) for the evidence workflow
   and [references/wait-for.md](references/wait-for.md) only when the user asks
   about execution waits or permission claims.
2. Propose rules and prerequisites from the user's intent and observed evidence.
   An observed sequence does not prove a strict ordering requirement. A field
   seen once does not establish that it is mandatory. Ask focused questions
   about unclear prerequisites, failure behavior, or approval semantics before
   encoding those decisions in a draft. Surface important assumptions.

## Authoring code rulebooks (`@threadify/rules`)

```ts
import { rulebook, buildRule, threadify } from "@threadify/rules";

export default rulebook(
  "refunds",
  [
    buildRule("Refund no more than paid", {
      description: "A refund can't be bigger than the payment",
      on: "issue_refund",          // string | string[] (exact names, `*`/`?` globs, or `$` events); or before: "ship_order"
      severity: "critical",        // "critical" | "major" (default) | "minor" | "warning" | "info"
      check({ thread, step, violate }) {
        const paid = Number(thread.step("take_payment")?.context.amount ?? 0);
        const refund = Number(step?.context.amount ?? 0);
        if (refund > paid) {
          violate(`Refund of ${refund} is more than the ${paid} paid`, {
            evidence: { refund, paid },
          });
        }
      },
    }),
    buildRule("Require fresh approval before refund", {
      before: "issue_refund",
      check({ thread, deny, next }) {
        const approval = thread.step("approval");
        const lastRefund = thread.step("issue_refund");
        if (!approval || approval.status !== "success") {
          deny("approval must succeed before issue_refund");
          next("approval", { reason: "Collect manager approval first" });
        } else if (lastRefund && approval.at <= lastRefund.at) {
          deny("A fresh approval is required before each issue_refund");
          next("approval", { reason: "Collect a fresh approval before refunding again" });
        }
      },
    }),
    buildRule("Send receipt before closing", {
      on: "$thread.completed",
      severity: "minor",
      check({ thread, violate }) {
        if (!thread.succeeded("send_receipt")) violate("No receipt was sent");
      },
    }),
  ],
  {
    // Optional: include reusable rulebooks ("name" follows latest live; "name@3" or { name, version } pins)
    imports: ["identity_checks"],
    // Optional: max active thread lifetime (100ms–7d); auto-closes with timeout violation
    maxDuration: "24h",
    // Optional: omit `steps` unless restricting allowed steps or ignoring noisy chatter
    // (never emit `steps: { allow: threadify.ALL }` alone — allowing all steps is the default)
    steps: {
      allow: threadify.DECLARED, // or ["take_payment", "mcp:stripe:*"] (always use threadify.* enums)
      ignore: ["llm.*", "debug.*"],
      onUnknown: threadify.DENY, // or threadify.IGNORE
    },
  },
);
```

### Triggers and step scope

- **Triggers**: Step triggers (`on` for non-`$` names, `before`, and `after.step`)
  support exact names as well as `*` and `?` glob wildcards (e.g. `"mcp:stripe:*"`,
  `"*"`). `on` runs when a matching step lands (`trigger === "step"`); `before`
  runs before a step executes when code calls `can` (`trigger === "before"`);
  `after` runs after a duration (`after: "10m"` from thread start or
  `after: { step: "approval", wait: "30m" }` after a matching step lands,
  `trigger === "after"`, with `deadlineAt`); `on: "$thread.started"` runs when a
  thread is created (`trigger === "thread_start"`, ideal for setting initial
  `next(...)` steps); `on: "$thread.completed"`, `"$thread.cancelled"`,
  `"$thread.closed"`, or `"$thread.*"` runs when the thread ends
  (`trigger === "thread_end"`, does not fire on start); `on: "$job.completed"`,
  `"$job.failed"`, or `"$job.*"` runs when a trigger-only step or hosted job
  finishes (`trigger === "job"`, with `ctx.job`). Use `$thread.completed`
  for "did it do the right things" and `$thread.cancelled` for "did it clean up"
  (e.g. payment taken, no refund). Names in `on` starting with `$` are always
  events, never steps.
- **Step scope & `threadify.*` enums**: Only include `RulebookOptions.steps`
  when actually restricting allowed steps or ignoring noisy steps — omit `steps`
  completely when all steps are allowed (do **not** emit redundant
  `steps: { allow: threadify.ALL }`, because `threadify.ALL` is already the
  default). Always use the frozen `threadify` enum namespace (never raw strings
  like `"declared"`, `"deny"`, or `"strict"`, which are rejected): `allow`
  accepts `threadify.DECLARED` (auto-derived from all `on`, `before`, and
  `after.step` patterns across this rulebook and its `imports`, excluding bare
  `"*"` catch-all guards), a list of exact/glob patterns, or `threadify.ALL`
  (only needed when paired with `ignore`); `ignore` drops noisy steps at ingest
  into the thread's capped `omittedSteps` counter map (max 32 keys + `"_other"`);
  `onUnknown` accepts `threadify.DENY` (denies `can()` with `"$steps.allow"` and
  rejects direct recording with `code: "step_not_allowed"`, logging a coalesced
  denial) or `threadify.IGNORE` (drops into `omittedSteps`).

### `CheckContext` fields, verdicts, and actions

- **`thread`**: `id`, `rulebook`, `status`, `startedAt`, `parentId`, `refs`, `tags`,
  `steps` (oldest first), `denials` (coalesced denied `can` / disallowed step
  attempts), `omittedSteps` (capped counter map), `nextSteps` (active `ctx.next(...)`
  expectations), `step(name)` (latest or `null`), `stepsNamed(name)`,
  `stepsMatching(pattern)` (glob filter), `denialCount(stepPattern?)` (sum of
  coalesced denial counts), `has(name)`, `succeeded(name)`, and lazy relation
  helpers `parent()`, `children(rulebook?)`, `child(rulebook?)`.
  In rulebooks, `thread.step(name)` reads history. Keep this single-argument
  lookup when migrating application SDK calls.
- **`step`** (`Step | null`): `name`, `status`, `context`, `actor`, `service`,
  `at` (ISO-8601 time), `retries`. `null` on thread events, `$job.*`, and
  thread-start `after`.
  **Note:** `step.actor` is the authenticated API-key / principal ID (not the SDK
  service name or human user ID); use `step.service` for the SDK `serviceName`, and
  read human/business user IDs from `step.context` when enforcing separation of duties.
- **`profiles`** (`before` rules only): `ctx.profiles.<slug>.<metric>.within("24h" | "45d")`
  and `.allTime()` read published scalar step-count (`count` / `countDistinct`)
  metrics from `@threadify/profiles` for entities referenced by the thread.
  Profile versions are pinned at rulebook publish time, evaluated in a
  consistent `asOf` snapshot, and recorded in `Thread.profileDecisions` (also
  queryable via GraphQL `profileValues`). `.threadify/types/rulebook-profiles.d.ts`
  provides autocomplete and is refreshed by `threadify rule setup`,
  `profile setup`, `profile sync`, and `profile publish`.
- **Verdicts & actions**: `violate(message, { severity, evidence })` records a violation —
  **only the first call in a check is recorded**, so aggregate multiple issues into
  one message or split them into separate `buildRule(...)` definitions. `deny(message)`
  blocks the step in `before` rules and records a coalesced denial on the thread.
  `next(steps, { reason?, mode? })` declares what the next step should be using
  `threadify.GUIDED` (default advisory guidance surfaced on `thread.nextSteps`,
  `can()` responses, and GraphQL) or `threadify.STRICT` (enforces that the very
  next non-ignored step in the thread must match one of `steps`, denying other
  `can()` calls with `"$next.strict"` and rejecting other recordings with
  `code: "unexpected_next_step"` until a matching step succeeds; allowed in `on`,
  `$thread.started`, `$job.*`, `after`, and `before`, disallowed in terminal
  `$thread.*`). `closeThread(reason?, { status? })` ends the thread in `on` (step)
  and `after` rules. `triggerStep(name, input?)` queues a registered
  trigger-only SDK step or hosted `@threadify/jobs` job (allowed in `on`, `after`,
  `$thread.*`, and `$job.*` rules; disallowed in `before` rules). A check
  that calls neither `violate` nor `deny` passes.
  Load `job-design` before designing the work that `triggerStep` runs.

### Team sharing, composition, and sandbox constraints

- **Lifetime**: Pass `{ maxDuration: "24h" }` (`100ms`–`7d`) to `rulebook(...)` to
  record a timeout violation and auto-close threads that stay active too long.
- **Composition & sharing**: Pass `{ imports: ["payments", "fraud@3"] }` as the third
  argument to `rulebook(...)` to reuse rulebooks without duplicating rules.
  Unpinned imports follow the latest published `live` version (publish shared rulebooks
  before live threads depend on them); backtest a shared rulebook against a parent
  workflow with `threadify rule test <shared>.rulebook.ts --rulebook <parent>`.
  Cross-team imports require the imported rulebook to be shared (`teams` or
  admin-only `engine`, default `private`) with the importing rulebook's owning
  team — sharing grants read access for imports only (never thread visibility),
  and shared-rule `triggerStep` calls for owning-team jobs are skipped
  on importer threads. Unsharing blocks new threads and publishing while running
  threads finish; deprecate first (`threadify rule deprecate`) to warn importers.
- **Sandbox**: Checks are synchronous and deterministic with no network,
  environment, randomness, or clock: `Date.now()` and `new Date()` throw, so use
  step timestamps (`new Date(step.at)` or ISO string comparison). Only
  `@threadify/rules` may be imported. Time and memory are bounded.
- **Types**: Context values are flat primitives and may arrive stringified (for
  example `false` as `"false"`, which is truthy in JS); coerce explicitly with
  `Number(...)`, `String(...)`, and `v === true || v === "true"` for booleans.
- Keep one focused rulebook per process. Check `step.actor` or `step.service`
  only for actors/services the user names.

## Delivering, backtesting, and syncing the rulebook

Write the rulebook to `threadify/rulebooks/<name>.rulebook.ts` (use
`threadify rule init <name>` for a starter scaffold; connected rule commands
automatically fetch `.threadify/rules.d.ts`, `.threadify/types/rulebook-jobs.d.ts`,
and `.threadify/types/rulebook-profiles.d.ts`).

```sh
threadify rule test threadify/rulebooks/<name>.rulebook.ts --since 7d --limit 100
threadify rule diff threadify/rulebooks/<name>.rulebook.ts
threadify rule sync threadify/rulebooks/<name>.rulebook.ts          # uploads Draft (safe default)
threadify rule sync threadify/rulebooks/<name>.rulebook.ts --publish --yes # only when asked
```

- For a brand-new rulebook with no historical threads under its name yet, pass
  `--rulebook "*"` or `--step <step_name>` to `threadify rule test`.
- Manage cross-team sharing (`threadify rule share <name> --private | --teams a,b | --engine`),
  deprecation notices (`threadify rule deprecate <name> --message "..." [--date YYYY-MM-DD]`),
  and deletion (`threadify rule delete <name> [--version N] --yes`).
- Verify stored versions with `threadify rulebooks list` / `threadify rulebooks versions`.
  Never claim a rulebook was compiled, backtested, synced, or published without
  a confirming command or tool result.
