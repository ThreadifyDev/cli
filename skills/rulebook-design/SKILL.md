---
name: rulebook-design
description: Write, create, revise, review, or explain a Threadify TypeScript code rulebook (@threadify/rules) — including cached repo/doc handles, hooks.context, hooks.beforeStore, and ctx.decide — using observed workflow evidence and the user's intent.
---

# Threadify rulebook design

Rulebooks are TypeScript files in the user's repo, such as `threadify/rulebooks/refunds.rulebook.ts`. Keep one focused rulebook per process.

## Gathering evidence

1. For an existing thread or rulebook, find that exact one first. Don't pick an unrelated recent thread as the user's workflow. Load [references/graphql.md](references/graphql.md) for reading threads, and [references/wait-for.md](references/wait-for.md) only for questions about `can` and `waitFor`.
2. Base rules on what the user wants and what the evidence shows. Steps seen in one order don't prove that order is required, and a field seen once isn't mandatory. Ask about unclear prerequisites, failures or approvals before encoding them, and state your assumptions.

## Authoring code rulebooks (`@threadify/rules`)

```ts
import { rulebook, buildRule, threadify } from "@threadify/rules";

export default rulebook(
  "refunds",
  [
    buildRule("Refund no more than paid", {
      description: "A refund can't be bigger than the payment",
      on: "issue_refund",
      severity: "critical", // "critical" | "major" (default) | "minor" | "warning" | "info"
      check({ thread, step, violate }) {
        const paid = Number(thread.step("take_payment")?.context.amount ?? 0);
        const refund = Number(step?.context.amount ?? 0);
        if (refund > paid) violate(`Refund of ${refund} is more than the ${paid} paid`, { evidence: { refund, paid } });
      },
    }),
    buildRule("Fresh approval before each refund", {
      before: "issue_refund",
      check({ thread, deny, next }) {
        const approval = thread.step("approval");
        const lastRefund = thread.step("issue_refund");
        if (approval?.status !== "success" || (lastRefund && approval.at <= lastRefund.at)) {
          deny("Each refund needs its own approval");
          next("approval", { reason: "Collect manager approval first" });
        }
      },
    }),
    buildRule("Escalate a refund that didn't go through", {
      after: { step: "issue_refund", wait: "15m", status: "*" },
      check({ thread, violate, triggerJob }) {
        if (thread.succeeded("issue_refund")) return;
        violate("The refund failed and nobody has fixed it");
        triggerJob("page_support", { order: thread.refs.order_id });
      },
    }),
  ],
  {
    imports: ["identity_checks"], // latest live version; "name@3" pins one
    maxDuration: "24h", // 100ms–7d; records a violation and closes the thread
    steps: { allow: threadify.DECLARED, ignore: ["llm.*"], onUnknown: threadify.DENY },
    hooks: {
      beforeStore({ step, repo, set, drop, tokenize }) {
        if (typeof step.context.currency === "string") step.context.currency = step.context.currency.toUpperCase();
        set("region", "eu");
        drop("card_cvv", "*_secret");
        tokenize("customer_email", "ssn");
      },
      context({ repo, doc }) {
        return {
          limits: repo("acme/payments", { branch: "main", paths: ["config/refund-limits.json"] }),
          policy: doc("notion:space-ops:refund-policy"),
        };
      },
    },
    summary: {
      summary: "Refunds cannot exceed the payment and require a fresh manager approval.",
      sourceLabel: "Refund policy notes",
      translations: [
        {
          requirement: "Each refund needs its own manager approval",
          implementation: "Before rule checks for a fresh 'approval' step before 'issue_refund'",
          rules: ["Fresh approval before each refund"],
        },
      ],
      assumptions: ["Escalations page support when issue_refund stays unrecovered for 15m"],
    },
  },
);
```

### Triggers and step scope

| Trigger | Runs |
| --- | --- |
| `on: "step"` | When the step lands |
| `before: "step"` | When code calls `can`, before a step runs. The only trigger that can `deny` a step. Note: `before` only fires when instrumented code calls `can("step")`; for ordering rules that must also catch passive/un-gated step reports, add an `on: "step"` violation check (or use `on: "step"` when the app does not gate with `can`) |
| `after: "10m"`, or `after: { step, wait, status? }` | That long after the thread starts (or from `attachedAt` when attached mid-flight) or the step lands, while the thread is active. `status` defaults to `"success"`; `"*"` means any |
| `on: "$thread.started"` | When the thread is created or when the rulebook is attached mid-flight. Use it to set the first `next` or chain `attachRulebook(...)` |
| `on: "$thread.completed"`, `"$thread.cancelled"`, `"$thread.closed"`, `"$thread.*"` | When the thread ends. Check completed threads did the right things, and cancelled ones cleaned up |
| `on: "$job.completed"`, `"$job.failed"`, `"$job.*"`, or scoped `"$job.<name>.completed"`, `"$job.<name>.failed"`, `"$job.<name>.*"` | When a triggered step or hosted job finishes (`<name>` supports exact names or `*`/`?` globs), with `ctx.job` |

Step names accept `*` and `?` wildcards, and `on` accepts a list.

**`steps` limits which steps a thread accepts.** Leave it out unless you need to: everything is allowed by default. Use the `threadify.*` values, never strings like `"deny"`.

- `allow`: `threadify.DECLARED` (steps named in this rulebook and its imports), a list of patterns, or `threadify.ALL`.
- `ignore`: noisy steps to drop. They are only counted, in `thread.omittedSteps`.
- `onUnknown`: `threadify.DENY` refuses other steps, `threadify.IGNORE` drops them.

### `CheckContext` fields, verdicts, and actions

- **`thread`:** `id`, `rulebook`, `status`, `startedAt`, `refs`, `tags`, `steps` (oldest first), `nextSteps`, `denials`. Look up steps with `step(name)` (latest, or `null`), `stepsNamed(name)`, `stepsMatching(pattern)`, `has(name)` and `succeeded(name)`. Also `denialCount(pattern?)`, `parent()`, `children(rulebook?)` and `child(rulebook?)`.
- **`step`:** `name`, `status`, `context`, `actor`, `service`, `at`, `retries`. It is `null` for thread and job events.
- **Status:** `success`, `failed` (the code called `ctx.failed`, a business rejection) or `error` (an exception, a returned Go error, or an OpenTelemetry span error). A rule that waits on `failed` alone misses errors. To catch both, use `status: "*"` and check for success.
- **Who did it:** `step.actor` is the API key's ID and `step.service` is the service name. For human approvers, read a user ID from `step.context`.
- **Context values may be strings,** and `"false"` is truthy. Use `Number(...)`, `String(...)`, and `v === true || v === "true"`.
- **`profiles`** (`before` only): `profiles.<slug>.<field>.within("7d")` or `.allTime()` reads a published step count for an entity this thread references.
- **`repo` / `doc` / `context`** (all triggers + hooks): `ctx.repo("owner/repo", { provider?, branch?, paths?, ref?, load? })` and `ctx.doc("provider:spaceId:pageId", { provider?, spaceName?, pageId?, pageIds?, revision?, load? })` return frozen synchronous handles backed strictly by team-scoped Engine-cached snapshots (`rulebook_source_snapshots`, pre-warmed on sync/publish and refreshed on `code.push` / `docs.page_updated`; zero live HTTP during checks; `repo` `ref` reads an isolated pinned-ref snapshot unaffected by `code.push`, while `doc` `revision` sets advisory `.pinnedRevision` to compare against cached `.revision()` since upstream docs connectors read the latest revision). Use `.json(path?)`, `.text(path?)`, `.file(path?)`, `.commitSha()`, `.summary()`, `.available()` on repos and `.content()`, `.title()`, `.revision()`, `.pinnedRevision`, `.json()`, `.summary()`, `.text()`, `.available()` on docs. Declare shared handles once in `hooks.context({ repo, doc })` (inherited from imports, overridable by the root rulebook) and read them via `ctx.context.<key>` in `before`, `on`, and `after` checks. `hooks.beforeStore({ step, repo, doc, set, drop, tokenize })` can read cached repo/doc config (e.g. JSON scrub rules) during input scrubbing.
- **`decide`** (`before`, `on`, and `after` checks; disallowed in `hooks.beforeStore` and `hooks.context`): calibrated synchronous judgment calls (`decide({ name?, input?, context?, questions, model?, cache?, timeout?, onUnavailable? })` for 1–64 keyed questions, or shorthands `decide.yesNo(prompt, { threshold?, uncertainBand?, ... })`, `decide.choose(prompt, choices, { minConfidence?, threshold?, minMargin?, ... })` where `choices` takes keys or `{ key, label?, description? }`, and `decide.score(prompt, { min, max, step?, anchors?, maxStdDev?, ... })`). Returns calibrated probabilities and uncertainty (`yes`/`p`/`uncertain`, `value`/`confidence`/`probs`/`margin`/`uncertain`, `value`/`expected`/`stdDev`/`distribution`/`uncertain`, plus `$meta: { model, cached, unavailable, questionHash, inputHash, durationMs }`). Pass governed context via `context: [ctx.context.policy, thread]`. Capped at `MaxRuleDecisions = 4` calls per rule and `10s` timeout, with `onUnavailable: "error" | "uncertain"` (default `"error"`); every call is recorded immutably to `thread_rule_decisions` for 0ms deterministic backtest replay. In `before` (`can()`) checks, prefer fast deterministic short-circuits and `cache` when latency matters.

| Action | Allowed in | Effect |
| --- | --- | --- |
| `violate(message, { severity, evidence })` | Any check | Records a violation. Only the first call per check counts, so combine issues or split rules |
| `deny(message)` | `before` | Stops the step |
| `next(steps, { reason?, mode? })` | All but thread end | Suggests the next step. `mode: threadify.STRICT` refuses any other until one succeeds |
| `closeThread(reason?, { status? })` | `on` a step, `after` | Ends the thread |
| `attachRulebook(name, { reason? })` | `on` (step, `$thread.started`, `$job.*`), `after` | Attaches a published rulebook (`"name"`, `"name:version"`, or `"name@version"`) mid-flight so its rules govern all subsequent steps and timers while reading prior step history |
| `decide(...)` / `decide.yesNo` / `.choose` / `.score` | `before`, `on`, `after` (never hooks) | Runs calibrated judgment (up to 4 calls/rule, `onUnavailable: "error" \| "uncertain"`) against governed thread + cached source context and records to `thread_rule_decisions` for 0ms replay |
| `triggerJob(name, input?)` | `on` (step), `after`, terminal `$thread.*`, `$job.*` (never `before`; not dispatched from `$thread.started`) | Runs a Threadify-hosted `@threadify/jobs` job. Load `job-design` first |
| `triggerStep(name, input?)` | `on` (step), `after`, terminal `$thread.*`, `$job.*` (never `before`; not dispatched from `$thread.started`) | Runs a trigger-only step registered in your application service. Load `job-design` / `sdk-guidance` first |

A check that calls neither `violate` nor `deny` passes.

### Team sharing, composition, and sandbox constraints

- **Sharing with another team:** the owner shares a rulebook with `threadify rule share <name> --teams a,b` (`--private` is the default; `--engine` needs an admin). Other teams can then import it or attach it mid-flight, but sharing never shows them threads, and `triggerJob` / `triggerStep` calls to the owning team's jobs or app steps are skipped on their threads.
- **Static imports vs. mid-flight attachment:** use `imports: ["shared_checks"]` when every thread in the process needs those rules from step 1; use `attachRulebook("eu-gdpr", { reason: "Billing country is DE" })` (or `thread.attachRulebook(...)` from an SDK / `ctx.attachRulebook(...)` from a hosted job / `threadify threads attach-rulebook`) when a rulebook only applies once runtime context (such as region, tier, or risk level) is known. Mid-flight attachment is append-only, version-pinned at attach time, idempotent, unions declared rule trigger patterns (`on`, `before`, `after.step`) across attached roots (explicit `steps.allow` lists remain per-root and `steps.ignore` takes precedence), rejects bidirectional `beforeStore` drop/read conflicts (`409 hook_conflict`), backfills prior steps (and arms `maxDuration`) when promoting an ungoverned thread, and records stage attribution on `thread.rulebooks` (`stage: "midflight"`, `attachedAtStep`, `attachedAtStepIndex`).
- **Privacy hooks (`hooks.beforeStore`):** inherited monotonically across `imports` (`drop` overrides `tokenize`; `tokenize` vaults values as `$tok:v1:` PQ SIV tokens; sync/publish rejects static reads of unconditionally dropped keys with HTTP `400` and warns on dynamic `step.context` reads). Detokenized/private values are scrubbed to `"[private]"` in violation `message`, `evidence`, `closeThread.reason`, `attachRulebooks[].reason`, and trigger inputs, stripped from `ctx.decide`, and sealed on MCP egress.
- **Changing a shared rulebook:** publish it before live threads depend on it, and test it against an importer with `threadify rule test <shared>.rulebook.ts --rulebook <parent>`. Run `threadify rule deprecate` before unsharing; unsharing blocks new threads, and running ones finish.
- **Sandbox:** checks are synchronous, with no network, randomness or clock. `Date.now()` and `new Date()` throw, so compare step times. Import only `@threadify/rules`.

## Delivering, backtesting, and syncing the rulebook

```sh
threadify rule init <name>        # scaffold; editor types install when connected
threadify rule test threadify/rulebooks/<name>.rulebook.ts --since 7d
threadify rule diff threadify/rulebooks/<name>.rulebook.ts
threadify rule sync threadify/rulebooks/<name>.rulebook.ts    # draft; add --publish --yes only when asked
threadify rule summary <name>     # read or update the lightweight process summary without bumping version
```

- Keep `summary` concise (what was requested, how requirements mapped to rules, open assumptions, and any approved exceptions)—never paste raw document dumps. For an existing synced rulebook, agents can also call the `set_rulebook_summary` MCP tool (or pipe JSON into `threadify rule summary <name> --stdin`).

- For a new rulebook with no threads yet, test with `--rulebook "*"` or `--step <step_name>`. If no threads match, it wasn't tested, so say so.
- **Deterministic backtest replay for `ctx.decide`:** `backtest_rulebook_draft` replays recorded `thread_rule_decisions` at 0ms whenever `(questionHash, inputHash)` matches—including recalibrating threshold edits (e.g. `0.85 -> 0.70`) with zero live model calls. For new or rewritten questions with no recorded evidence, pass `mockDecisions` (keyed by decision `name`, rule name, `"decide"`, or question key) to simulate answers deterministically, or `redecide: true` to run the live model (capped at 25 calls per backtest); unrecorded and unmocked calls report `missingEvidence: ["rule_decision"]`.
- Never claim a rulebook was compiled, tested, synced or published without a command or tool result that confirms it.
