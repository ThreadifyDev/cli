---
name: job-design
description: Design and test hosted @threadify/jobs (code, scheduled, event-triggered, ctx.decide, and ctx.agent jobs), reusable ctx.repo/ctx.doc/ctx.rulebook handles, ctx.checkKnowledge, inbound triggers (on), cron schedules, Fused operations (ctx.fused inside ctx.step), rulebook triggerJob and triggerStep actions, trigger-only SDK steps, and safe retries.
---

# Job design

All hosted automations in Threadify—code, scheduled, event-driven, and
agent-powered—use `@threadify/jobs`:
`job(name, { on?, schedule?, tags?, enabled?, timeout?, retries?, async run(ctx) { ... } })`.

A live hosted job can run on a cron `schedule`, subscribe to events with `on`
(or both), run manually via CLI/API, or be dispatched from a rulebook. Keep
rule conditions in the rulebook and dispatch work explicitly:
- `ctx.triggerJob(name, input?)` runs a **hosted `@threadify/jobs` job**.
- `ctx.triggerStep(name, input?)` runs a **trigger-only step in your application service**.
Ordinary application work stays in the service as regular steps.

## Choose where it runs

| Situation | Use |
| --- | --- |
| The app is already doing this work now | Regular step |
| Needs the app's own code, database, or private network | Trigger-only SDK step |
| Must run while the app is down, on a schedule, on inbound events, or calling external APIs | Hosted `@threadify/jobs` job (`run(ctx)`) |
| Needs fast calibrated verification, classification, or triage before escalating to `ctx.agent` | Hosted job using `ctx.decide` (`.yesNo` / `.choose` / `.score`), optionally escalating to `ctx.agent` |
| Needs AI reasoning over threads, rulebooks, repos, or docs (optionally paired with connector calls) | Hosted job using `ctx.agent...run(...)` inside `run(ctx)` |
| Only needs a best-effort reaction in app code | Subscribe in the application |

A common pairing is a trigger-only step that attempts the fix, and a hosted job
that alerts someone or runs a `ctx.agent` investigation if the fix fails.

Ask the user when the action itself is unclear: what should happen, who
should be told, and whether a person must approve it. Never invent a remedy that
moves money, deletes data, changes access, or contacts a customer.

## Check the current API

Check current SDK or `@threadify/jobs` signatures (from installed types in
`.threadify/jobs.d.ts`, published docs, or `threadify job init`) before writing
code. For trigger-only SDK steps, also load `sdk-guidance`. For Fused (`ctx.fused`),
Nango (`ctx.nango`), direct outbound HTTP (`ctx.http`), or provider inbound event
delivery, also load `connector-guidance`. If current docs are
unavailable, use the example below and note that signatures were not checked
against live documentation.

## Inbound job triggers and ctx.fused

For event-triggered hosted jobs (filtered in the dashboard under **Jobs** via `/u/jobs?kind=event`), use `job(name, { on, async run(ctx) { ... } })`.
Publishing activates the subscription immediately without requiring a rulebook.

Use exact `on` event names, optionally narrowed with `:<target>` using the same target syntax as `@repo:` and `@doc:` mentions (non-matching deliveries are filtered before enqueuing a run):
- **Fused** exposes `<service>.<event>` keys such as `stripe.charge.disputed` in `fused_operations` → `events`. Check `webhooksEnabled` separately. For Nango, check the Nango subscription for events such as `nango.forward` and `nango.auth`.
- **Code & Docs connector events**: `code.push`, `code.pr_opened`, `code.pr_merged` (scopeable as `code.push:owner/repo`, `code.push:owner/repo:branch`, or `code.push:github:owner/repo:branch`); `docs.page_updated`, `docs.page_created` (scopeable as `docs.page_updated:provider:spaceId` or `docs.page_updated:provider:spaceId:pageId`).
- **Internal Engine activity events**: `rule.violated`, `step.failed`, `thread.completed`, `thread.timeout`, `job.completed`, `job.recovery_exhausted` (scopeable by rulebook/step/job name, e.g. `thread.timeout:checkout`, `step.failed:checkout:charge_card`, `job.completed:weekly-audit`; self-triggers and agent-to-agent loops are guarded).

The Engine supplies `ctx.input` as `{ service, event, deliveryId, payload }` (plus top-level `threadId` and `payload.threadId` for thread-scoped Engine events such as `rule.violated`, `step.failed`, `thread.completed`, `thread.timeout`, `job.completed`, and `job.recovery_exhausted`, along with a read-only `ctx.thread` snapshot). Read
event/provider fields from `ctx.input.payload` and triggering thread refs/steps from `ctx.thread`. A threadless or event-triggered job checkpoints
`ctx.step` in job run storage without mutating the triggering thread. To attach to or update a thread from an inbound job, use the
exact lifecycle signatures:
- `await ctx.findThread({ ref, value })` (uses `ref` and `value`, never `refKey`/`refValue`)
- `await ctx.startThread({ threadKey, label, rulebook, refs, tags })`
- `await ctx.recordStep(stepName, { threadId, status, context, refs, idempotencyKey })`
- `await ctx.attachRulebook(threadId, rulebook, { reason })` (attaches a published rulebook `"name"` or `"name:version"` mid-flight to an active thread)
- `await ctx.closeThread(threadId, { status, reason })`
- `await ctx.linkThread(targetThreadId, { threadId, relationship })` (defaults `threadId` to `ctx.thread.id` and `relationship` to `"parent"`; links distinct threads via `linkedThread:<relationship>` without using raw reserved refs)

For outbound calls via Fused, load `connector-guidance` and call `fused_operations`
first to check the connected App. For Fused deliveries, pick the inbound key from `events`. For any trigger, pick the exact
outbound operation name from `operations` for `await ctx.fused(operation, input, options)`
inside `ctx.step(...)`. Check its `inputFields` and the generated types for exact shapes.
If discovery is unavailable or the mapping is ambiguous, ask for the exact names
and fields. Never request credentials. Treat the following names and payload
shape as examples only.

```ts
import { job, NonRetryableError } from "@threadify/jobs";

export default job("flag_dispute", {
  on: ["stripe.charge.disputed"],
  async run(ctx) {
    const payload = ctx.input.payload;
    if (!payload || typeof payload !== "object" || Array.isArray(payload) ||
        typeof payload.id !== "string" || !payload.id) {
      throw new NonRetryableError("Missing dispute ID");
    }
    const disputeId = payload.id;
    return await ctx.step("open_dispute_issue", async () => {
      const res = await ctx.fused("createIssue", {
        project: "OPS", summary: "Review dispute " + disputeId,
      }, { idempotencyKey: "dispute-" + disputeId });
      if (!res.ok) throw new Error("createIssue failed (" + res.status + ")");
      return { opened: true };
    });
  },
});
```

Use `test_job_draft` with the source above and these arguments.

```json
{
  "triggerType": "event",
  "rule": "stripe.charge.disputed",
  "input": {"service": "stripe", "event": "charge.disputed", "deliveryId": "evt_1", "payload": {"id": "dp_1"}},
  "mockFused": {"createIssue": {"status": 201, "data": {"key": "OPS-42"}}}
}
```

Check `declaredTriggers`, `fusedCalls`, `decisionCalls`, `resolvedSources`, `agentCalls`, step results and errors (pass `mockDecisions` alongside `mockFused`/`mockHttp`/`mockNango` when testing `ctx.decide`). A mock checks
the draft's behavior. It cannot verify provider access, live AI output, or the live subscription.
For a rule-triggered hosted job, `ctx.input` instead holds the object passed to `triggerJob`.

## Agent and hybrid jobs (ctx.agent)

Call `ctx.agent` inside `run(ctx)` to run the headless Threadify Agent (requires
`--with-agent`; there is no top-level `agent:` option):

| Method | Purpose |
| --- | --- |
| `.skill(name)` | Preload an embedded skill (e.g. `"process-audit"`, `"thread-analysis"`, `"rulebook-design"`, `"job-design"`). |
| `.rulebooks(...names)` | Pin rulebooks for context (strings or arrays). |
| `.repo(target, opts?)` | Grant read-only access to an allowlisted repo (`"acme/payments"` or `"gitlab:acme/payments"`, optional `{ provider?, branch?, paths?, load? }`). Repeatable. |
| `.doc(target, opts?)` | Grant read-only access to an allowlisted doc space/page (`"notion:space-ops"`, optional `{ provider?, spaceName?, pageId?, pageIds?, load? }`). Repeatable. |
| `.context(...handles)` | Attach reusable `ctx.repo()`, `ctx.doc()`, or `ctx.rulebook()` handles (or arrays thereof) directly to the agent scope. |
| `.limits(limits)` | Cap `{ maxRuntime?, maxTurns?, maxCostUsd? }` (`10s`–`1h`, `1`–`50`, `> 0`–`50`; defaults `3m`, `12`, `0.50`). |
| `.run(instructions, opts?)` | Run and checkpoint the agent turn (`{ name }` sets the checkpoint name; defaults to `"agent"`, `"agent_2"`, ...). Returns `{ kind, summary, outcome?: "no_action" | "action_recommended" | "decision_needed" | "blocked", skill?, actions?, details?, proposalCount?, proposals? }`. |

Combine `ctx.agent` with `ctx.thread`, `ctx.input`, and checkpointed connector
calls (`ctx.step` + `ctx.fused` / `ctx.connectors` / `ctx.http`) in one job:

```ts
import { job } from "@threadify/jobs";

export default job("docs_drift_watch", {
  description: "Audit updated ops docs against checkout rulebooks and alert on drift",
  on: ["docs.page_updated:notion:space-ops"],
  schedule: { cron: "0 9 * * 1", timezone: "America/New_York" },
  async run(ctx) {
    const audit = await ctx.agent
      .skill("process-audit")
      .rulebooks("checkout", "refunds")
      .repo("acme/payments", { branch: "main", paths: ["src/billing"] })
      .doc("notion:space-ops", { spaceName: "Ops Runbooks", pageIds: ["page-refunds"] })
      .limits({ maxRuntime: "3m", maxTurns: 12, maxCostUsd: 0.5 })
      .run(
        "Compare the updated Ops Runbooks policy against the checkout/refunds rulebooks and billing code. " +
        "Emit a threadify-proposal block only when an actionable rulebook or doc update is needed.",
        { name: "audit_drift" },
      );

    if (audit.outcome === "action_recommended") {
      await ctx.step("notify_ops", async () => {
        const res = await ctx.fused("slack_post_message", {
          channel: "#ops-drift",
          text: `Docs drift detected: ${audit.summary}`,
        });
        if (!res.ok) throw new Error(`slack_post_message failed (${res.status})`);
        return { notified: true };
      });
    }

    return audit;
  },
});
```

- **Checkpointed on retry:** Each `.run(...)` result is checkpointed like `ctx.step`. If a later step fails and retries, completed agent calls replay their saved output without calling the model again.
- **Declared scope:** Pass literal strings/arrays to `.repo()`, `.doc()`, `.rulebooks()`, `.skill()`, and `.limits()` so Threadify enforces read-only scope and links the job in `get_process_context`.
- **Approvals:** Only actionable `threadify-proposal` blocks create items in **Approvals** (`/v1/proposals`); `no_action` runs stay in run history.
- **Dry runs:** `test_job_draft` and `threadify job test` simulate `ctx.agent` without calling the AI gateway (`POST /v1/jobs/test` also accepts `mockAgent`), reporting calls in `agentCalls`.

## Context handles and calibrated decisions (ctx.decide)

Create reusable, governed context handles once and share them across `ctx.decide`, `ctx.agent.context(...)`, and bound connector reads inside `ctx.step(...)`:

- `ctx.repo(target, { provider?, branch?, paths?, load? })` — allowlisted repo handle (`load`: `"auto" | "diff" | "excerpt" | "summary"`; bound `.readFile()`, `.diff()`, `.search()`, `.commits()`, `.tree()`, `.branches()` inside `ctx.step`).
- `ctx.doc(target, { provider?, spaceName?, pageId?, pageIds?, load? })` — allowlisted doc handle (`load`: `"auto" | "excerpt" | "summary"`; bound `.read()`, `.pages()`, `.search()`, `.revisions()` inside `ctx.step`).
- `ctx.rulebook(name)` — team-scoped rulebook handle for `ctx.decide` and `ctx.agent.context(...)`.

Use `ctx.decide` for fast, checkpointed, calibrated probabilistic judgments before escalating to a full `ctx.agent` turn:

- **Batch:** `await ctx.decide({ name?, input?, context?, model?, cache?, timeout?, onUnavailable?, questions })` evaluates 1–64 keyed questions (`yes_no`, `choice`, `score`) in one call and returns keyed answers plus `$meta` (`model`, `cached`, `unavailable`, `questionHash`, `inputHash`, `durationMs`).
- **Shorthands:**
  - `await ctx.decide.yesNo(prompt, { threshold?, uncertainBand?, ... })` → `{ kind: "yes_no", yes, p, uncertain, $meta }`
  - `await ctx.decide.choose(prompt, choices, { minConfidence?, threshold?, minMargin?, ... })` (`choices` accepts string keys or `{ key, label?, description? }`) → `{ kind: "choice", value, confidence, probs, margin, uncertain, $meta }`
  - `await ctx.decide.score(prompt, { min, max, step?, anchors?, maxStdDev?, ... })` → `{ kind: "score", value, expected, stdDev, distribution, uncertain, $meta }`
- **`context`:** Pass `[repo, doc, rulebook, ctx.thread]` or `{ thread?: boolean | { steps?: "all" | number | string[], includeRefs?, includeDenials? }, parent?, rulebooks?, repos?, docs?, knowledge? }`. The Engine loads governed diffs, bounded excerpts (up to 3 files/pages × 200 lines), or team Knowledge summaries under a bounded byte cap and enforces allowlists.
- **Caching & resilience:** Pass `cache: "1h"` for deterministic TTL reuse on identical `(model, questions, input, context)`. Set `onUnavailable: "retry"` (default), `"fail"`, or `"uncertain"` (returns calibrated uncertain answers with `$meta.unavailable === true`).
- **Dry runs:** In `test_job_draft` or `POST /v1/jobs/test`, pass `mockDecisions` keyed by call `name`, step name, `"decide"`, or question key (booleans/probabilities for `yes_no`, choice keys/probability maps for `choice`, numbers/distributions for `score`), and inspect `decisionCalls` and `resolvedSources`.

```ts
const billingRepo = ctx.repo("acme/payments", { branch: "main", paths: ["src/billing/refund.ts"] });
const policyDoc = ctx.doc("notion:space-ops", { pageIds: ["page-refunds"] });

const triage = await ctx.decide({
  name: "triage_refund",
  input: { amount: ctx.input.amount, reason: ctx.input.reason },
  context: [billingRepo, policyDoc, ctx.thread],
  cache: "1h",
  onUnavailable: "uncertain",
  questions: {
    needsAudit: { kind: "yes_no", prompt: "Does this refund deviate from policy?", threshold: 0.7 },
    route: { kind: "choice", prompt: "Select handling route", choices: ["auto_approve", "manual_review", "escalate"] },
    risk: { kind: "score", prompt: "Risk score 1-5", min: 1, max: 5, step: 1, anchors: { "1": "low", "5": "critical" } },
  },
});

if (triage.needsAudit.yes || triage.needsAudit.uncertain) {
  return await ctx.agent.skill("process-audit").context(billingRepo, policyDoc).run("Audit refund anomaly");
}
```

## Schedules, pausing, and system jobs

Any hosted job supports:

- **`schedule`:** 5-field cron in UTC (`"0 9 * * 1"`) or `{ cron: "0 9 * * 1", timezone: "America/New_York" }`. Combinable with `on`, manual runs, and `ctx.triggerJob`.
- **`enabled`:** Defaults to `true`. `threadify job pause <name>` / `resume <name>` (or `POST /v1/jobs/:name/pause`) toggles scheduled and event triggers.
- **`tags`:** Optional labels. Every team starts with three editable, pausable `["system"]` jobs: `investigate-inconsistent-steps` (weekly `process-audit`), `investigate-failed-recovery` (`job.recovery_exhausted`, `thread-analysis`), and `check-knowledge-revisions` (every 15m, calls `await ctx.checkKnowledge()` to check connector revisions without calling the AI gateway).

## Connect it to the rule

```ts
import { rulebook, buildRule } from "@threadify/rules";

export default rulebook("employee-offboarding", [
  buildRule("Revoke access within an hour", {
    after: { step: "employee_offboarded", wait: "1h" },
    check({ thread, violate, triggerStep }) {
      if (thread.succeeded("access_revoked")) return;
      const employeeId = thread.refs.employee_id;
      if (!employeeId) {
        violate("Access is still active and the thread has no employee_id");
        return;
      }
      violate("Access is still active an hour after offboarding");
      triggerStep("access_revoked", { employeeId });
    },
  }),
  buildRule("Escalate a failed revocation", {
    on: "$job.access_revoked.failed",
    severity: "critical",
    check({ job, violate, triggerJob }) {
      violate(`Revoking access failed after ${job.attempts} attempts`);
      triggerJob("open_access_ticket", { employeeId: job.input.employeeId ?? "" });
    },
  }),
]);
```

Here `access_revoked` is a trigger-only step in the identity service, and
`open_access_ticket` is a hosted job:

```ts
import { job, NonRetryableError } from "@threadify/jobs";

export default job("open_access_ticket", {
  description: "Ask the security team to revoke access by hand",
  async run(ctx) {
    const employeeId = String(ctx.input.employeeId ?? "");
    if (!employeeId) {
      throw new NonRetryableError("Missing employeeId");
    }
    await ctx.step("access_ticket_opened", async () => {
      const res = await ctx.connectors("security.openAccessTicket", { employeeId }, {
        idempotencyKey: `access-ticket-${employeeId}`,
      });
      if (!res.ok) throw new Error(`Security ticket connector returned ${res.status}`);
      return { opened: true };
    });
  },
});
```

- `before` rules cannot trigger work. Use `on`, `after`, `$thread.*`, or `$job.*`.
- For a rule-driven chain, react to `"$job.<name>.completed"` / `"$job.<name>.failed"` / `"$job.<name>.*"` (or unscoped `"$job.completed"` / `"$job.failed"` / `"$job.*"`) in the rulebook.
- A completed job is not proof that the process is correct. The rulebook should
  still check for the step that shows the problem is fixed.
- Give every job a failure path. Without a `$job.failed` rule, a fix that gives
  up is recorded but nobody is told.
- Avoid loops: a step the job records can match the rule that triggered it.
  Check for success first, as above.

## Make it safe to repeat

The same action can run twice in two ways, and each needs its own protection:

1. **A retry of one run.** The work can finish just before its result is saved.
   `ctx.run.id` stays the same across retries of that run.
2. **Two separate runs.** A rule can trigger again when a step is reported again.
   Each trigger is a new run with a new `ctx.run.id`, so a key based on it does
   not help.

If the action must happen once per order, employee, or ticket, build the
idempotency key from that business ID. Use `ctx.run.id` only when repeating the
action for a new trigger is correct. Never generate a key inside the job.

Also:

- In a hosted job, put each side effect in its own `ctx.step`. Finished steps are
  not repeated on retry.
- Stop retrying when a retry cannot help, such as invalid input. Throw
  `NonRetryableError` in a hosted job, or use `ctx.failed` in a trigger-only step.
- Pass IDs, not records or files. Inputs and results are size-limited JSON kept
  on the thread, so leave out secrets and personal data.

Warn the user when the target system does not support idempotency keys. Suggest
checking whether the action was already done before repeating it.

## Connectors and external systems

Outbound connector calls (`ctx.fused`, `ctx.nango`, `ctx.code`, `ctx.docs`, `ctx.connectors`, `ctx.http`)
and inbound provider event delivery (Fused, Nango, Code, Docs)
are covered in `connector-guidance`. Always place outbound connector calls inside
`ctx.step(...)` so retries replay checkpoints instead of repeating remote side effects.

## Deliver it

1. Save rulebook triggers in `threadify/rulebooks/<name>.rulebook.ts`.
2. Register trigger-only steps in your app at startup, or save hosted jobs in `threadify/jobs/<name>.job.ts` (scaffold with `threadify job init`, which also installs `.threadify/jobs.d.ts`, `fused-operations.d.ts`, and `job-events.d.ts`). In chat or via MCP, use `create_job_draft` when the user explicitly asks to save an unpublished draft.
3. Inspect existing jobs and wiring with `jobs`, `fused_operations`, and `get_flow_graph`. Dry-run drafts with `test_job_draft` (strictly mocked via `mockFused`/`mockHttp`/`mockNango`/`mockDecisions`, inspecting `decisionCalls` and `resolvedSources`) or the CLI (`cli-guidance`):

```sh
threadify job init weekly_audit --agent --skill process-audit --schedule "0 9 * * 1"
threadify job test threadify/jobs/<name>.job.ts [--event <event>] --input '<json>' [--mock-fused mocks.json]
threadify job diff threadify/jobs/<name>.job.ts
threadify job sync threadify/jobs/<name>.job.ts            # uploads Draft (safe default)
threadify job run <name> [--input '<json>']               # run a live job now
threadify job pause <name> && threadify job resume <name> # toggle schedule & event triggers
threadify job graph
```

A dry run simulates outbound calls by default. Point out that the `--live-*`
flags call the real systems, and that `--publish` makes the job live. Suggest
either only when the user asks. Remind the user to connect any required
connector provider (**Settings → Engine & AI → Connector providers**) and pass
`privateKeys` on `ctx.step(name, fn, { privateKeys })` for sensitive step
context, and to publish the job before a live rule triggers it: an unknown name
is skipped, not retried.

Never claim that a job was tested, synced, or published without a confirming
command or tool result.
