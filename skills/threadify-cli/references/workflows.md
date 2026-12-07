# Hosted workflows (`@threadify/workflows`)

Hosted workflows execute durable, async side effects (external HTTP calls or Fused operations) when a rulebook calls `ctx.triggerWorkflow(name, input)`.

## Authoring rules

- Store files under `threadify/workflows/<name>.workflow.ts`.
- Default-export `workflow(name, { description?, async run(ctx) { ... } })` imported from `@threadify/workflows`.
- **Rulebooks are the only trigger for workflows.** Workflows cannot trigger other workflows directly; to chain workflows, record a step or react to `$workflow.completed` / `$workflow.failed` in a rulebook.
- **All side effects (`ctx.http(...)`, `ctx.fused(...)`) must run inside `ctx.step(name, fn, opts?)`** so each call is checkpointed on the thread ledger with a deterministic `Idempotency-Key` and safely skipped on retry/restart.
- Use `options.refs` on `ctx.step` to attach external IDs (`stripe_refund_id`, `jira_issue`) back onto the thread so future inbound webhooks stitch onto the same thread. Reserved ref prefixes (`threadify.`, `linkedThread:`) are rejected.
- `threadify workflow init` installs `.threadify/workflows.d.ts`, `.threadify/types/fused-operations.d.ts` (when Fused is connected in `/u/connectors/providers/fused`), and updates `.threadify/types/rulebook-workflows.d.ts` so rulebooks get `ctx.triggerWorkflow(...)` autocomplete.

```ts
import { workflow } from "@threadify/workflows";

export default workflow("refund_and_notify", {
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
threadify workflow init refund_and_notify
threadify workflow test threadify/workflows/refund_and_notify.workflow.ts --payload '{"chargeId":"ch_1"}' [--mock-fused mocks.json]
threadify workflow diff threadify/workflows/refund_and_notify.workflow.ts
threadify workflow sync threadify/workflows/refund_and_notify.workflow.ts            # draft by default
threadify workflow sync threadify/workflows/refund_and_notify.workflow.ts --publish  # only when asked to go live
threadify workflow runs refund_and_notify --limit 20
threadify workflow graph
```
