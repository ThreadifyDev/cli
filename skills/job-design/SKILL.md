---
name: job-design
description: Design the corrective work a rule triggers when a process goes wrong, such as a retry, fix, alert, escalation, or partner API call. Use to choose between a trigger-only SDK step and a hosted job (@threadify/jobs), make retries safe, connect it to a rule with triggerStep, and test it.
---

# Job design

Design corrective work triggered by a rulebook — choosing between a trigger-only SDK step and a hosted `@threadify/jobs` job, wiring `triggerStep`, and making retries idempotent.

A rule decides when corrective work runs. A job does it. Keep the condition in
the rulebook and the action in the job, so the logic exists once.

Jobs correct a process. Do not move the process's normal work into them; that
stays in the application as regular steps.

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
Nango (`ctx.nango`), direct outbound HTTP (`ctx.http`), or connector-backed inbound
webhooks (`@threadify/webhooks`), also load `connector-guidance`. If current docs are
unavailable, use the example below and note that signatures were not checked
against live documentation.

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
    on: "$job.failed",
    severity: "critical",
    check({ job, violate, triggerStep }) {
      if (job?.name !== "access_revoked") return;
      violate(`Revoking access failed after ${job.attempts} attempts`);
      triggerStep("open_access_ticket", { employeeId: job.input.employeeId ?? "" });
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
- Only rules trigger jobs. To chain them, react to `$job.completed` or
  `$job.failed` in the rulebook.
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

Outbound connector calls (`ctx.connectors`, `ctx.connectors.fused`, `ctx.connectors.nango`, `ctx.http`)
and connector-backed inbound webhooks (`@threadify/webhooks` from Fused or Nango)
are covered in `connector-guidance`. Always place outbound connector calls inside
`ctx.step(...)` so retries replay checkpoints instead of repeating remote side effects.

## Deliver it

1. Save the triggering rule in `threadify/rulebooks/<name>.rulebook.ts`.
2. Save a trigger-only step in the application service and register it at
   startup, or save a hosted job in `threadify/jobs/<name>.job.ts`
   (`threadify job init <name> [--provider=fused|nango]` scaffolds the file and
   installs `.threadify/jobs.d.ts`).
3. Inspect existing hosted/app jobs and rule-to-job wiring with `jobs` (omit
   `name` to list, pass `name` to read source) and `get_flow_graph` (which
   surfaces missing jobs, unpublished drafts, and feedback cycles), and dry-run
   candidate TypeScript drafts via `test_job_draft` (strictly mocked, never live
   external calls) before syncing. Or test and sync via the CLI (see
   `cli-guidance` for full flags):

```sh
threadify job test threadify/jobs/<name>.job.ts --input '<json>' [--mock-fused mocks.json]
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
