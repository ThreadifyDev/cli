# Hosted jobs (`@threadify/jobs`)

Hosted jobs execute durable, async side effects (external HTTP calls or Fused operations) when a rulebook calls `ctx.triggerJob(name, input)`.

## Authoring rules

- Store files under `threadify/jobs/<name>.job.ts`.
- Default-export `job(name, { description?, async run(ctx) { ... } })` imported from `@threadify/jobs`.
- **Rulebooks are the only trigger for jobs.** Jobs cannot trigger other jobs directly; to chain jobs, record a step or react to `$job.completed` / `$job.failed` in a rulebook.
- **All side effects (`ctx.http(...)`, `ctx.fused(...)`) must run inside `ctx.step(name, fn, opts?)`** so each call is checkpointed on the thread ledger with a deterministic `Idempotency-Key` and safely skipped on retry/restart.
- Use `options.refs` on `ctx.step` to attach external IDs (`stripe_refund_id`, `jira_issue`) back onto the thread so future inbound webhooks stitch onto the same thread. Reserved ref prefixes (`threadify.`, `linkedThread:`) are rejected.
- `threadify job init` installs `.threadify/jobs.d.ts`, `.threadify/types/fused-operations.d.ts` (when Fused is connected in `/u/connectors/providers/fused`), and updates `.threadify/types/rulebook-jobs.d.ts` so rulebooks get `ctx.triggerJob(...)` autocomplete.

```ts
import { job } from "@threadify/jobs";

export default job("refund_and_notify", {
  description: "Refund a disputed charge via Fused and notify ops",
  async run(ctx) {
    const refund = await ctx.step(
      "create_refund",
      async () => {
        const res = await ctx.fused("createRefund", { charge: String(ctx.input.chargeId) });
        if (!res.ok) throw new Error(`Fused failed: ${res.status}`);
        return { refundId: String((res.data as any)?.id ?? "") };
      },
      { refs: (r) => (r.refundId ? { stripe_refund_id: r.refundId } : {}) },
    );

    await ctx.step("notify_slack", async () => {
      const res = await ctx.http(ctx.secret("SLACK_WEBHOOK_URL")!, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: { refundId: refund.refundId },
      });
      if (!res.ok) throw new Error(`Slack failed: ${res.status}`);
      return { ok: true };
    });
  },
});
```

## Validate, sync, and verify

```sh
threadify job init refund_and_notify
threadify job test threadify/jobs/refund_and_notify.job.ts --input '{"chargeId":"ch_1"}' [--mock-fused mocks.json]
threadify job diff threadify/jobs/refund_and_notify.job.ts
threadify job sync threadify/jobs/refund_and_notify.job.ts            # draft by default
threadify job sync threadify/jobs/refund_and_notify.job.ts --publish  # only when asked to go live
threadify job runs refund_and_notify --limit 20
threadify job graph
```
