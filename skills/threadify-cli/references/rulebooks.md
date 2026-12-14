# TypeScript Code Rulebooks

Create rulebooks from the delivery promise outward: define which steps may enter
the thread (`steps` scope with `threadify.*` enums), which actions must be gated
(`before` + `deny`), which facts and ordering invariants must hold when steps land
(`on`), which next steps should be guided or strictly enforced (`ctx.next`), which
deadlines must be met while a thread is active (`after` / `maxDuration`), and what
must be true when a thread starts or ends (`"$thread.started"`, `"$thread.completed"`,
`"$thread.cancelled"`, `"$thread.closed"`, `"$thread.*"`) or when a trigger-only step or hosted job
finishes (`"$job.completed"`, `"$job.failed"`, `"$job.*"`).

Rulebooks live in the repository as TypeScript files under
`threadify/rulebooks/<name>.rulebook.ts`, compiled by `threadify rule sync` and
executed deterministically inside the Engine's sandbox.

## Design the workflow

Determine or infer:

- a stable lowercase name (`[a-z0-9_-]+`) scoped to one business process;
- observable business milestones (not internal helper functions);
- pre-action gates (`before` + `deny`, supports `*`/`?` globs such as `"mcp:stripe:*"` or `"*"`)
  vs. post-step checks (`on` + `violate`, supports `*`/`?` globs)
  vs. next-step guidance or strict sequencing (`ctx.next(steps, { mode: threadify.GUIDED | threadify.STRICT, reason? })`)
  vs. deadline/SLA timers (`after` + `violate` / `closeThread` / `triggerStep` / `next`, plus thread-level `maxDuration`)
  vs. start/completion/cancellation/job hooks (`on: "$thread.started"`, `"$thread.completed"`,
  `"$thread.cancelled"`, `"$thread.closed"`, `"$thread.*"`, `"$job.*"`);
- closed step vocabularies and anti-bloat noise filtering via `RulebookOptions.steps`
  (`allow: threadify.ALL | threadify.DECLARED | string[]`, `ignore: string[]`,
  `onUnknown: threadify.DENY | threadify.IGNORE`);
- shared rulebooks to reuse via `imports` (unpinned names follow the latest
  published `live` version, so publish shared rulebooks before live threads
  depend on them; pin with `"name@3"` or `{ name, version }`);
- required context fields, numeric/regex checks, and cross-step comparisons.

## Create from an observed Thread

If a Thread ID is available, inspect its actual steps, actors, attempts, and
context before authoring the rulebook. `threads get` is a summary; use GraphQL
when execution history is needed:

```graphql
query($id: ID!) {
  thread(id: $id) {
    id
    rulebookName
    status
    steps {
      stepName
      status
      actorService
      firstSeenAt
      lastUpdatedAt
      history { context error metadata timestamp }
    }
  }
}
```

Run it through the CLI with `threadify graphql --file - --variables '{"id":"..."}'`.
Treat one execution as evidence, not proof that every observed ordering or key
must be mandatory.

## `@threadify/rules` API reference

`@threadify/rules` ships inside the Engine (not npm). Rule commands automatically
download missing `.threadify/rules.d.ts`, `.threadify/types/rulebook-jobs.d.ts`,
and `.threadify/types/rulebook-profiles.d.ts` editor types when connected. Use
`threadify rule setup` for an explicit refresh.

In `before` rules, `ctx.profiles.<slug>.<metric>.within("24h" | "45d")` and
`.allTime()` read published scalar step-count (`count` / `countDistinct`) entity
profile metrics pinned at rulebook publish time and audited on
`Thread.profileDecisions` (also queryable via GraphQL `profileValues`).

```ts
import { rulebook, buildRule, threadify } from "@threadify/rules";

export default rulebook(
  "refund_review",
  [
    buildRule("Start with refund request", {
      on: "$thread.started",
      check({ next }) {
        next("refund_requested", {
          mode: threadify.STRICT,
          reason: "Every refund thread must begin with refund_requested",
        });
      },
    }),

    buildRule("Approval requires payment reference", {
      description: "Every refund approval must include a formatted payment reference.",
      on: "approval",
      severity: "critical", // "critical" | "major" (default) | "minor" | "warning" | "info"
      check({ step, violate }) {
        if (!/^PAY-[0-9]{8}$/.test(String(step?.context.payment_reference ?? ""))) {
          violate("payment_reference must match ^PAY-[0-9]{8}$", {
            evidence: { payment_reference: step?.context.payment_reference ?? null },
          });
        }
      },
    }),

    buildRule("Require fresh approval before each refund", {
      description: "Block refund execution unless an approval succeeded since the last refund.",
      before: "refund_issued",
      check({ thread, deny, next }) {
        const approval = thread.step("approval");
        const lastRefund = thread.step("refund_issued");
        if (!approval || approval.status !== "success") {
          deny("approval must succeed before refund_issued");
          next("approval", { reason: "Obtain manager approval before issuing refund" });
        } else if (lastRefund && approval.at <= lastRefund.at) {
          deny("A fresh approval is required before each refund_issued");
          next("approval", { reason: "Obtain a fresh approval for the next refund" });
        }
      },
    }),

    buildRule("Refund cannot exceed paid amount", {
      description: "Validate refund amount and currency against payment.",
      on: "refund_issued",
      severity: "critical",
      check({ thread, step, violate }) {
        const pay = thread.step("take_payment");
        const paid = Number(pay?.context.amount ?? 0);
        const refund = Number(step?.context.amount ?? 0);
        const currency = String(step?.context.currency ?? "");
        const issues: string[] = [];
        if (!(refund > 0) || refund > paid) {
          issues.push(`refund ${refund} must be > 0 and <= ${paid} paid`);
        }
        if (!["GBP", "USD", "EUR"].includes(currency)) {
          issues.push(`currency "${currency || "missing"}" must be GBP, USD, or EUR`);
        }
        if (issues.length > 0) {
          violate(`Invalid refund: ${issues.join("; ")}`, {
            evidence: { refund, paid, currency, issues },
          });
        }
      },
    }),

    buildRule("Approval SLA deadline", {
      description: "Flag when approval takes more than 30m after refund_requested.",
      after: { step: "refund_requested", wait: "30m" },
      severity: "warning",
      check({ thread, violate }) {
        if (!thread.succeeded("approval")) {
          violate("approval did not succeed within 30m of refund_requested");
        }
      },
    }),

    buildRule("Circuit breaker after 3 denials", {
      before: "*",
      check({ thread, deny }) {
        if (thread.denialCount() >= 3) {
          deny("Blocked after 3 denied attempts on this thread");
        }
      },
    }),

    buildRule("Thread closes with receipt", {
      description: "Every completed refund thread should send a customer receipt.",
      on: "$thread.completed",
      severity: "minor",
      check({ thread, violate }) {
        if (!thread.succeeded("send_receipt")) {
          violate("No receipt was sent before thread completion");
        }
      },
    }),
  ],
  {
    // Optional: compose reusable rulebooks ("name" follows latest live; "name@3" or { name, version } pins)
    imports: ["identity_checks", "fraud_guard@2"],
    // Optional: max active thread lifetime (100ms–7d); auto-closes with timeout violation
    maxDuration: "24h",
    // Optional: restrict allowed steps and drop noisy chatter (always use threadify.* enums)
    steps: {
      allow: threadify.DECLARED, // or threadify.ALL or ["step_a", "mcp:stripe:*"]
      ignore: ["llm.*", "debug.*"],
      onUnknown: threadify.DENY, // or threadify.IGNORE
    },
  },
);
```

### `threadify` enums & `RulebookOptions.steps`

Always import and use the frozen `threadify` enum constants (raw strings like `"declared"`, `"deny"`, or `"strict"` are rejected):

- `threadify.ALL`: allow all steps (default when `steps.allow` is omitted).
- `threadify.DECLARED`: auto-derive allowed patterns from all `on`, `before`, and `after.step` triggers across this rulebook and its `imports` (excluding bare `"*"` catch-all guards).
- `threadify.DENY`: for `steps.onUnknown` — `can()` denies with rule `"$steps.allow"`, direct step recording fails with `code: "step_not_allowed"`, and both record a coalesced denial.
- `threadify.IGNORE`: for `steps.onUnknown` — unlisted steps (and any `steps.ignore` matches, evaluated first) are dropped at ingest (`code: "step_omitted"`) and counted in the thread's capped `omittedSteps` counter map (max 32 distinct keys + `"_other"`).
- `threadify.GUIDED`: default `ctx.next(...)` mode — advisory guidance returned on `thread.nextSteps`, `can()` responses, and GraphQL without blocking other steps.
- `threadify.STRICT`: enforced `ctx.next(...)` mode — the very next non-ignored step in the thread must match one of the declared `next(...)` patterns (`can()` denies with `"$next.strict"`, direct recording fails with `code: "unexpected_next_step"`, both record a coalesced denial).

### `CheckContext` fields & helpers

- `thread`:
  - `id`, `rulebook`, `status`, `startedAt` (ISO-8601), `parentId` (`string | null`), `refs` (`Record<string, string>`), `tags` (`string[]`)
  - `steps`: recorded steps oldest first
  - `denials`: coalesced denied `can` / disallowed step attempts (`step`, `rule`, `message`, `actor`, `count`, `firstAt`, `lastAt`), oldest first
  - `omittedSteps`: capped counter map of ignored/omitted steps (`Record<string, number>`, max 32 keys + `"_other"`)
  - `nextSteps`: active `ctx.next(...)` expectations (`steps`, `mode`, `reason`, `rule`, `rulebook`, `setAt`)
  - `step(name)` reads the latest step with `name` or returns `null`. Keep this
    history lookup unchanged when migrating SDK step callbacks.
  - `stepsNamed(name)`: all steps with `name`, oldest first
  - `stepsMatching(pattern)`: all steps matching a `*`/`?` glob pattern, oldest first
  - `denialCount(stepPattern?)`: total denied attempts (summing coalesced `count`), optionally filtered by exact name or glob pattern
  - `has(name)`: true if `name` has been recorded
  - `succeeded(name)`: true if the latest step with `name` succeeded
  - `parent()`, `children(rulebook?)`, `child(rulebook?)`: lazily load linked parent/child threads (cached for the evaluation)
- `step` (`Step | null`): present for `on` (step that landed), `before` (step asking to run), and step-based `after` (step that started the timer); `null` for thread events (`$thread.started`, `$thread.completed`, `$thread.cancelled`, `$thread.closed`, `$thread.*`), `$job.*`, and thread-start `after`:
  - `name`, `status`, `context`, `actor`, `service`, `at` (ISO-8601 string), `retries`
  - **`actor` vs. `service` vs. `context`:** `step.actor` is the authenticated API-key / principal ID (NOT the SDK service name or end-user ID). Use `step.service` for the SDK `serviceName`, and put human/business actor IDs in `step.context` (e.g., `booked_by`, `approver_id`) when enforcing separation of duties across services that share an API key.
- `trigger`: `"step" | "before" | "thread_start" | "thread_end" | "after" | "job"`
- `job` (`JobOutcome | null`): final outcome of a trigger-only step or hosted job for `$job.*` rules; `null` otherwise.
- `deadlineAt` (`string | null`): ISO-8601 timer expiry for `after` rules; `null` otherwise.
- `violate(message, { severity?, evidence? })`: records a violation. **Only the first `violate()` call in a `check` is kept** — aggregate multiple issues into one message (as shown above) or split them into separate `buildRule(...)` definitions.
- `deny(message)`: blocks the step in `before` rules (`can` throws `THREADIFY_PERMISSION_DENIED`) and records a coalesced denial on the thread.
- `next(steps, { reason?, mode? })`: declares the expected next step(s) (exact name, `*`/`?` glob, or array; `mode`: `threadify.GUIDED` default or `threadify.STRICT`). Cleared when a matching step succeeds; allowed in `on` (step, `$thread.started`, `$job.*`), `after`, and `before` rules; disallowed in terminal `$thread.*` rules.
- `closeThread(reason?, { status? })`: ends the thread with `"closed"` (default), `"completed"`, or `"cancelled"` (`on` step and `after` rules only).
- `triggerStep(name, input?)` queues a registered trigger-only SDK step or hosted `@threadify/jobs` job (`on`, `after`, `$thread.*`, `$job.*`; disallowed in `before`).

### Sandbox constraints

- Checks must be **synchronous and pure** — no network, filesystem, env vars, timers, or randomness.
- `Date.now()` and `new Date()` (with no args) throw; parse step timestamps via `new Date(step.at)` or compare ISO `step.at` / `thread.startedAt` / `deadlineAt` strings.
- Context values are flat primitives (`string | number | boolean`) and SDKs such as `@threadify/sdk` stringify all values (`false` arrives as `"false"`, which is truthy in JS). Coerce explicitly: `Number(...)`, `String(...)`, and `v === true || v === "true"` for booleans.
- Only `@threadify/rules` may be imported inside a rulebook file. Execution time and memory are strictly bounded.

## Backtest, diff, sync, and verify

```sh
# 1. Create a local scaffold if starting a new rulebook, then add your rules
#    Missing editor types download automatically when connected
threadify rule init refund_review

# 2. Pull existing remote rulebooks into threadify/rulebooks/ (optional)
threadify rule pull [name]

# 3. Backtest against historical threads without affecting live traffic
#    (defaults to threads for this rulebook; pass --rulebook "*" for all threads)
threadify rule test threadify/rulebooks/refund_review.rulebook.ts \
  --since 7d --limit 100 --fail-on new-violations>0

# Backtest an imported shared rulebook against a parent workflow's threads
threadify rule test threadify/rulebooks/identity_checks.rulebook.ts \
  --rulebook refund_review --limit 100

# 4. Inspect git-style diff against the current remote version
threadify rule diff threadify/rulebooks/refund_review.rulebook.ts

# 5. Compile and upload as a Draft version (safe default)
threadify rule sync threadify/rulebooks/refund_review.rulebook.ts

# Admins creating a new rulebook for a specific team (check slugs with `threadify teams list`):
threadify rule sync threadify/rulebooks/refund_review.rulebook.ts --team payments

# Or promote straight to Live (only when the user asks to publish;
# publish imported shared rulebooks live before live threads depend on them)
threadify rule sync threadify/rulebooks/refund_review.rulebook.ts --publish --yes

# Or sync every changed rulebook in the folder at once (imports first).
# Show the user the preview and let them confirm; use --y only when asked.
threadify rule sync threadify/rulebooks
```

Verify stored versions and status:

```sh
threadify rulebooks list --search refund_review
threadify rulebooks versions --id RULEBOOK_ID
```

Inspect persisted rulebook violations on a Thread via GraphQL (archival is
asynchronous and typically settles within ~1–2s after a step or thread closes):

```graphql
query($id: ID!) {
  thread(id: $id) {
    id
    status
    validationResults {
      stepName
      overallStatus
      hasCriticalViolation
      validations { type message rule }
    }
    notifications {
      stepName
      notificationType
      violationType
      severity
      message
      details
    }
  }
}
```

Rulebook versions follow `draft` → `testing` → `live` → `replaced` / `archived`.
Running threads remain pinned to the version they started with.

## Team ownership and sharing

- Every rulebook belongs to one team. Non-admins edit, sync, share, deprecate,
  and delete rulebooks only in their own team.
- Admins default to the `Default` team when creating a new rulebook, or pass
  `--team <slug>` (team slug or ID; run `threadify teams list` to see slugs).
- Threads started with a rulebook automatically include both the starter's team
  and the rulebook's owning team (imports never change thread ownership or grant
  thread visibility across teams).
- Admins can move a rulebook between teams from the dashboard (**Move to team**)
  or `PUT /v1/rulebooks/:name/team` (optionally reassigning existing threads).
- **Rulebook sharing** (`threadify rule share <name> --private | --teams a,b | --engine [--yes]`):
  - `private` (default): owning team only.
  - `teams`: shared read-only with specific teams so they can inspect, backtest,
    and import it. Settable by the owning team or an admin.
  - `engine`: shared read-only with every team in the company (admins only).
  - Sharing is checked edge-by-edge (including transitive imports) against each
    importing rulebook's owning team on sync, publish, and thread start (admins
    do not bypass this check).
  - Unsharing or narrowing blocks new threads and publishing for teams that lose
    access while letting already-running threads finish.
- **Deprecation** (`threadify rule deprecate <name> --message "..." [--date YYYY-MM-DD]`
  and `--remove`) gives importers notice before unsharing without blocking
  traffic. `rule sync` and `rule test` print deprecation warnings; pass
  `--fail-on deprecated-imports` in CI to fail on deprecated dependencies.
- **Deleting** (`threadify rule delete <name> [--version N] --yes`) is refused
  with `409 rulebook_has_importers` while any active (`live`, `testing`, or
  `draft`) importer references the rulebook (or pins/follows the version).
