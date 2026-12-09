# Inbound webhooks (`@threadify/webhooks`)

Inbound webhook handlers are synchronous TypeScript files under `threadify/webhooks/<name>.webhook.ts` that map subscribed provider webhook events (from connected providers such as Fused) into Threadify thread steps.

## Authoring rules

- Default-export `webhook(name, { description?, on, handle(event) })` imported from `@threadify/webhooks`.
- `on` accepts one `<service>.<event>` string or a non-empty array of related paths (`["stripe.charge.disputed", "stripe.charge.succeeded"]`).
- **No client-side filtering:** Wildcards (`*`) are rejected, and `handle(event)` must return a non-null `{ step, ... }` contribution (never `null`/`undefined`). Connected providers filter server-side to your exact `on` list.
- **Webhooks never trigger workflows directly.** They contribute steps onto threads; rulebooks evaluate those steps and call `ctx.triggerWorkflow(...)`.
- Shape explicit `context` fields instead of dumping raw provider payloads. Reserved ref prefixes (`threadify.`, `linkedThread:`) are rejected in `refs`.
- `thread` resolution:
  - `{ ref: "order_id", value: "ord_123", rulebook?, label? }` joins the latest active thread in the team matching that ref (regardless of rulebook), or starts a new general thread (or one governed by `rulebook`).
  - `{ key: "ord_123", rulebook?, label? }` joins/starts by `threadify.thread_key`.
  - Omitting `thread` starts a new thread per event.
- `threadify webhook init` downloads `.threadify/webhooks.d.ts` and `.threadify/types/webhook-events.d.ts` (from `GET /v1/webhooks/types`), providing typed `event.body` narrowing across `if (event.name === "...")` branches.

```ts
import { webhook } from "@threadify/webhooks";

export default webhook("stripe-charges", {
  description: "Route Stripe charge events onto order threads",
  on: ["stripe.charge.disputed", "stripe.charge.succeeded"],
  handle(event) {
    const disputed = event.name === "stripe.charge.disputed";
    const orderId = String(event.body.metadata?.order_id ?? "");
    return {
      thread: orderId ? { ref: "order_id", value: orderId } : undefined,
      step: disputed ? "charge_disputed" : "charge_succeeded",
      status: disputed ? "failed" : "success",
      context: { chargeId: event.body.id, amount: event.body.amount },
      refs: { stripe_charge_id: String(event.body.id ?? "") },
    };
  },
});
```

## Validate, sync, and verify

```sh
threadify webhook init stripe-charges
threadify webhook test threadify/webhooks/stripe-charges.webhook.ts \
  --event stripe.charge.disputed \
  --payload '{"id":"ch_1","amount":4200,"metadata":{"order_id":"ord_1"}}'
threadify webhook diff threadify/webhooks/stripe-charges.webhook.ts
threadify webhook sync threadify/webhooks/stripe-charges.webhook.ts            # draft by default
threadify webhook sync threadify/webhooks/stripe-charges.webhook.ts --publish  # only when asked to go live
threadify webhook list
```

`threadify webhook test` performs a read-only active-thread lookup and reports whether the event would `join_existing` (with `threadId`, `contract`, `label`) or `start_new`. Operators can pause or resume live handlers on **Connectors → Inbound webhooks** (`/u/connectors/webhooks`).
