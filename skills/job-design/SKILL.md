---
name: job-design
description: Design and test hosted @threadify/jobs, inbound event triggers (on), Fused operations (ctx.fused inside ctx.step), rulebook triggerJob (hosted) and triggerStep (app) actions, trigger-only SDK steps and safe retries.
---

# Job design

Choose how the job starts and what it does. A live hosted job can listen directly
to a provider or Engine event via `on`. For corrective work conditional on a rule,
keep the condition in the rulebook and dispatch it explicitly:
- `ctx.triggerJob(name, input?)` runs a **Threadify-hosted `@threadify/jobs` job**.
- `ctx.triggerStep(name, input?)` runs a **trigger-only step registered in your application service**.
Ordinary application work stays in the service as regular steps.

## Choose where it runs

| Situation | Use |
| --- | --- |
| The application is already doing this work now | Regular step. Not a job |
| It needs the service's own code, database, or private network | Trigger-only SDK step |
| It must work while the application is down, or only calls other systems | Hosted job |
| Code only needs to react, and losing a reaction is acceptable | Subscribe in the application |

A common pairing is a trigger-only step that attempts the fix, and a hosted job
that alerts someone if the fix fails.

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

For Jobs → Inbound triggers, use `job(name, { on, async run(ctx) { ... } })`.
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

Check `declaredTriggers`, `fusedCalls`, step results and errors. A mock checks
the draft's behavior. It cannot verify provider access or the live subscription.
For a rule-triggered hosted job, `ctx.input` instead holds the object passed to `triggerJob`.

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

1. For rule-driven work, save the triggering rule in `threadify/rulebooks/<name>.rulebook.ts`.
2. Save a trigger-only step in the application service and register it at
   startup, or save a hosted job in `threadify/jobs/<name>.job.ts`
   (`threadify job init <name> [--on <event,...>] [--provider=fused|nango]` scaffolds the file and
   installs `.threadify/jobs.d.ts`, `.threadify/types/fused-operations.d.ts`, and
   `.threadify/types/job-events.d.ts`). In browser chat, when the user explicitly
   asks to save a draft, call `create_job_draft` (compiles and saves strictly as
   an unpublished draft for human review; never publishes live).
3. Inspect existing hosted/app jobs and rule-to-job wiring with `jobs` (omit
   `name` to list, pass `name` to read source), `fused_operations` (to verify
   outbound `ctx.fused` operation names/fields and inbound `on` event names), and
   `get_flow_graph` (which surfaces missing jobs, unpublished drafts, and
   feedback cycles), and dry-run candidate TypeScript drafts via `test_job_draft`
   (strictly mocked, never live external calls) before syncing. Or test and sync
   via the CLI (see `cli-guidance` for full flags):

```sh
threadify job test threadify/jobs/<name>.job.ts [--event <event>] --input '<json>' [--mock-fused mocks.json]
threadify job diff threadify/jobs/<name>.job.ts
threadify job sync threadify/jobs/<name>.job.ts            # uploads Draft (safe default)
threadify job graph
```

A dry run simulates outbound calls by default. Point out that the `--live-*`
flags call the real systems, and that `--publish` makes the job live. Suggest
either only when the user asks. Remind the user to configure any secret the job
reads, and to publish the job before a live rule triggers it: an unknown name is
skipped, not retried.

Never claim that a job was tested, synced, or published without a confirming
command or tool result.
