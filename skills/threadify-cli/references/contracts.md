# TypeScript Code Rulebooks (Contracts)

Create rulebooks from the delivery promise outward: define which actions must be
gated (`before`), which facts and ordering invariants must hold when steps land
(`on`), which deadlines must be met while a thread is active (`after`), and what
must be true when a thread is completed or cancelled (`on: "$thread.completed"`,
`"$thread.cancelled"` or `"$thread.*"`).

Rulebooks live in the repository as TypeScript files under
`threadify/rulebooks/<name>.rulebook.ts`, compiled by `threadify rule sync` and
executed deterministically inside the Engine's sandbox.

## Design the workflow

Determine or infer:

- a stable lowercase name (`[a-z0-9_-]+`) scoped to one business process;
- observable business milestones (not internal helper functions);
- pre-action gates (`before` + `deny`) vs. post-step checks (`on` + `violate`)
  vs. deadline/SLA timers (`after` + `violate`) vs. completion checks
  (`on: "$thread.completed"` + `violate`) vs. clean-up checks on cancellation
  (`on: "$thread.cancelled"` + `violate`, e.g. payment taken but no refund);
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
    contractName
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
download missing `.threadify/rules.d.ts` editor types when connected. Use
`threadify rule setup` only for an explicit refresh.

```ts
import { rulebook, buildRule } from "@threadify/rules";

export default rulebook(
  "refund_review",
  [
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
      check({ thread, deny }) {
        const approval = thread.step("approval");
        const lastRefund = thread.step("refund_issued");
        if (!approval || approval.status !== "success") {
          deny("approval must succeed before refund_issued");
        } else if (lastRefund && approval.at <= lastRefund.at) {
          deny("A fresh approval is required before each refund_issued");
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
  },
);
```

### `CheckContext` fields & helpers

- `thread`:
  - `id`, `contract`, `status`, `startedAt` (ISO-8601), `refs` (`Record<string, string>`), `tags` (`string[]`)
  - `steps`: recorded steps oldest first
  - `step(name)`: latest step with `name`, or `null`
  - `stepsNamed(name)`: all steps with `name`, oldest first
  - `has(name)`: true if `name` has been recorded
  - `succeeded(name)`: true if the latest step with `name` succeeded
- `step` (`Step | null`): present for `on` (step that landed), `before` (step asking to run), and step-based `after` (step that started the timer); `null` for thread events (`$thread.completed`, `$thread.cancelled`, `$thread.*`) and thread-start `after`:
  - `name`, `status`, `context`, `actor`, `service`, `at` (ISO-8601 string), `retries`
  - **`actor` vs. `service` vs. `context`:** `step.actor` is the authenticated API-key / principal ID (NOT the SDK service name or end-user ID). Use `step.service` for the SDK `serviceName`, and put human/business actor IDs in `step.context` (e.g., `booked_by`, `approver_id`) when enforcing separation of duties across services that share an API key.
- `trigger`: `"step" | "before" | "thread_end" | "after"` (`"thread_end"` for thread events; read `thread.status` to see how it ended)
- `deadlineAt` (`string | null`): ISO-8601 timer expiry for `after` rules; `null` otherwise.
- `violate(message, { severity?, evidence? })`: records a violation. **Only the first `violate()` call in a `check` is kept** — aggregate multiple issues into one message (as shown above) or split them into separate `buildRule(...)` definitions.
- `deny(message)`: blocks the step in `before` rules (`can` throws `THREADIFY_PERMISSION_DENIED`).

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
#    (defaults to threads for this rulebook's contract; pass --contract "*" for all threads)
threadify rule test threadify/rulebooks/refund_review.rulebook.ts \
  --since 7d --limit 100 --fail-on new-violations>0

# Backtest an imported shared rulebook against a parent workflow's threads
threadify rule test threadify/rulebooks/identity_checks.rulebook.ts \
  --contract refund_review --limit 100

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
threadify contracts list --search refund_review
threadify contracts versions --id CONTRACT_ID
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

## Team ownership

- Every rulebook belongs to one team. Non-admins create, view, and sync
  rulebooks only in their own team.
- Admins default to the `Default` team when creating a new rulebook, or pass
  `--team <slug>` (team slug or ID; run `threadify teams list` to see slugs).
- Threads started with a rulebook automatically include both the starter's team
  and the rulebook's owning team.
- Admins can move a rulebook between teams from the dashboard (**Move to team**)
  or `PUT /v1/rulebooks/:name/team` (optionally reassigning existing threads).
