# Instrumenting applications with Threadify

Instrument from the business process outward: record meaningful business
milestones (e.g. `order_received`, `payment_authorized`, `refund_issued`,
`shipment_dispatched`), not low-level HTTP middleware, healthchecks, or raw SQL
queries.

## 1. Discover before writing code

Before editing application code:

1. **Map the workflow in the codebase**:
   - Identify the durable business entity / run key (`threadKey`, e.g.
     `order:${orderId}`, `refund:${refundId}`, `claim:${claimId}`).
   - Identify the entity references (`refs`, e.g. `{ customer_id, order_id }`)
     that tie threads to Entity Profiles.
   - Identify the 3–10 business milestones that matter, plus which ones need
     pre-execution gating (`before` rules) vs. post-step recording.
2. **Check existing Engine definitions** (when authenticated):
   - Run `threadify rulebooks list` / `threadify rulebooks get --id <id>` to
     align `rulebook`, `role`, `stepName`, and required `context` fields with
     existing rulebooks.
   - Run `threadify profile pull` (or `threadify profile diff`) to match entity
     profile `refs` keys (e.g. `customer_id`, not `customerId`, if the profile
     expects `customer_id`).

## 2. Pick the right integration channel

| Need | Use | Why |
| --- | --- | --- |
| Backend services (new instrumentation or rulebook gating) | **Threadify SDK** (`@threadify/sdk`, `threadify-sdk`, `go-sdk`) | Supports `can()` pre-action gates, synchronous `waitFor: true`, cross-service `waitFor()`, and clean business `context`/`refs`. |
| User-facing web apps (clicks, forms, UI steps) | **Browser SDK** (`@threadify/sdk/browser`) | Uses short-lived backend-minted `tfb_*` grants (never exposes Engine API keys) and optional `data-threadify-step` auto-capture. |
| Services already emitting OpenTelemetry traces (observation only) | **Standalone `threadify-otel`** (`threadify otel install`) | Filters spans locally via `threadify-otel.yaml` (default-deny + `strip_attributes`) and forwards only selected steps over WebSocket. |
| External SaaS / third-party provider events (Stripe, Shopify, etc.) | **Inbound Webhooks** (`@threadify/webhooks`) | Maps provider events directly onto threads; see [references/webhooks.md](webhooks.md). |

**Never double-report**: emit each business step either from an SDK or from
`threadify-otel`, not both.

## 3. Core SDK instrumentation rules

1. **One long-lived `Connection` per process**: call `Threadify.connect(...)`
   once at startup (singleton / DI container) and `connection.close()` on
   graceful shutdown (`SIGTERM`/`SIGINT`). Never open a new WebSocket per HTTP
   request.
2. **Required Engine URL**: Threadify is self-hosted — always pass the Engine
   base URL (e.g. `process.env.THREADIFY_ENGINE_URL`) and API key
   (`process.env.THREADIFY_API_KEY`); the SDK derives WebSocket and GraphQL
   paths automatically (including proxy prefixes).
3. **Prefer `connection.record(...)` for single-step handlers**: stateless HTTP
   endpoints, queue consumers, and serverless functions that emit one step
   should use `connection.record(threadKey, stepName, ...)`. It creates or
   resumes the thread and records the step in one atomic message, so a process
   exiting mid-flight never leaves an empty thread.
4. **Use `connection.thread(threadKey, ...)` for multi-step or gated flows**:
   - Pass `{ label, rulebook, role, refs, tags }` as creation defaults; resuming
     an existing key keeps its stored rulebook and metadata (a conflicting
     rulebook is rejected).
   - **Pre-execution gate (`can`)**: before an irreversible side effect guarded
     by a rulebook `before` rule, call `can(stepName, { context })`. It reserves
     the step and throws/returns `THREADIFY_PERMISSION_DENIED` if denied. If
     your code aborts before running the side effect, call `grant.cancel()`.
   - **Report real outcome**: after the work runs, report `.success(...)` or
     `.failed(...)`. Pass `{ waitFor: true }` when you must block until the
     rulebook's `on` rules validate (`THREADIFY_VALIDATION_VIOLATED` on failure).
   - **Wait on another service (`waitFor`)**: block until another actor's step
     succeeds and passes validation.
5. **Set `idempotencyKey` on retried work**: queue workers, webhooks, and cron
   jobs must pass a deterministic `idempotencyKey` (e.g. `${jobId}:charge`) so
   retries do not create duplicate step records.
6. **Team scoping & cross-team joins**: `threadKey` is scoped **per team**.
   Joining a thread owned by another team or partner requires a signed invite
   token (`thread.inviteParty(...)` → `connection.join(token)`); direct
   `join(threadId)` is same-team only (`code: "invite_required"` across teams).
7. **Thread completion**:
   - Rulebook-bound threads complete automatically when their terminal rulebook step
     passes — do not call `thread.complete()` manually unless ending early.
   - Rulebook-free multi-step threads should call `thread.complete()` (or
     `thread.cancel(reason)`) when the workflow finishes.
8. **Data hygiene**: pass explicit, minimal business fields in `context` and
   `refs`. Never dump raw request headers, auth tokens, passwords, or full card
   numbers. Never use a non-unique category (`"payments"`) as a `threadKey`
   (max 1024 UTF-8 bytes).

## 4. Language patterns

### JavaScript / TypeScript (`@threadify/sdk`)

```sh
npm install @threadify/sdk
```

```ts
import { Threadify } from '@threadify/sdk';

// 1. Long-lived singleton connection per process
export const threadify = await Threadify.connect(
  process.env.THREADIFY_ENGINE_URL!,
  process.env.THREADIFY_API_KEY!,
  'orders-service',
);
process.on('SIGTERM', () => threadify.close({ timeout: 5000 }));

// 2. Single-step stateless handler (atomic create-or-resume + step)
await threadify.record(`order:${order.id}`, 'order_received', {
  context: { amount: order.total, currency: order.currency },
  idempotencyKey: `order:${order.id}:received`,
  thread: {
    label: `Order ${order.id}`,
    rulebook: 'order_processing',
    refs: { order_id: order.id, customer_id: order.customerId },
  },
});

// 3. Rulebook-gated side effect (can -> execute -> report with waitFor)
const thread = await threadify.thread(`order:${order.id}`, { role: 'billing' });
const grant = await thread.can('charge_card', {
  context: { amount: order.total },
  timeout: 15_000,
});
try {
  const charge = await stripe.charges.create({ amount: order.total });
  await thread.step('charge_card')
    .idempotencyKey(`order:${order.id}:charge:${charge.id}`)
    .addContext({ amount: order.total, chargeId: charge.id })
    .success('Card charged', { waitFor: true, timeout: 15_000 });
} catch (err) {
  await grant.cancel().catch(() => {});
  await thread.step('charge_card')
    .addContext({ amount: order.total })
    .failed(String(err));
  throw err;
}

// 4. Wait for another service's validated step
await thread.waitFor('funds_settled', { timeout: 30_000 });
```

### Browser SDK (`@threadify/sdk/browser`)

Never place an Engine API key in browser code. Mint a thread-scoped `tfb_*`
browser grant on your backend (`POST /v1/threads/:id/browser-grants`) and pass a
`getAccessToken` callback:

```ts
import { ThreadifyBrowser } from '@threadify/sdk/browser';

const conn = await ThreadifyBrowser.connect(ENGINE_URL, {
  serviceName: 'checkout-web',
  getAccessToken: async () => {
    const res = await fetch(`/api/orders/${orderId}/threadify-grant`, { method: 'POST' });
    return res.json(); // { token: 'tfb_...', expires_at: '...' }
  },
});
const thread = await conn.join(threadId, 'customer');

// Declarative auto-capture: records clicks/submits/changes ONLY on elements
// marked with data-threadify-step (everything else is ignored).
const capture = ThreadifyBrowser.autoCapture({ thread });
// HTML: <button data-threadify-step="checkout_submitted" data-threadify-context-plan="pro">Pay</button>
// On unmount: capture.stop(); await conn.close();
```

### Python (`threadify-sdk`)

```sh
pip install threadify-sdk
```

```python
import os
from threadify import RecordThreadOptions, Threadify, WaitOptions

# 1. Long-lived connection (app startup / lifespan)
conn = await Threadify.connect(
    os.environ["THREADIFY_ENGINE_URL"],
    os.environ["THREADIFY_API_KEY"],
    service_name="orders-service",
)

# 2. Single-step stateless handler
await conn.record(
    f"order:{order.id}",
    "order_received",
    context={"amount": order.total, "currency": order.currency},
    idempotency_key=f"order:{order.id}:received",
    thread=RecordThreadOptions(
        label=f"Order {order.id}",
        rulebook="order_processing",
        refs={"order_id": order.id, "customer_id": order.customer_id},
    ),
)

# 3. Rulebook-gated side effect
thread = await conn.thread(f"order:{order.id}", {"role": "billing"})
grant = await thread.can("charge_card", WaitOptions(timeout=15.0), context={"amount": order.total})
try:
    charge = await charge_card(order)
    await (
        thread.step("charge_card")
        .idempotency_key(f"order:{order.id}:charge:{charge.id}")
        .add_context({"amount": order.total, "charge_id": charge.id})
        .success("Card charged", wait_for=True, timeout=15.0)
    )
except Exception as exc:
    await grant.cancel()
    await thread.step("charge_card").add_context({"amount": order.total}).failed(str(exc))
    raise

# On shutdown: await conn.close(timeout=5.0)
```

### Go (`github.com/ThreadifyDev/go-sdk`)

```sh
go get github.com/ThreadifyDev/go-sdk
```

```go
conn, err := threadify.Connect(ctx, os.Getenv("THREADIFY_ENGINE_URL"), os.Getenv("THREADIFY_API_KEY"),
	threadify.WithServiceName("orders-service"))
if err != nil {
	return err
}
defer conn.Close()

// Single-step stateless handler
_, err = conn.Record(ctx, "order:"+order.ID, "order_received", threadify.RecordOptions{
	Context:        map[string]any{"amount": order.Total, "currency": order.Currency},
	IdempotencyKey: "order:" + order.ID + ":received",
	Thread: threadify.RecordThreadOptions{
		Label:    "Order " + order.ID,
		Rulebook: "order_processing",
		Refs:     map[string]string{"order_id": order.ID, "customer_id": order.CustomerID},
	},
})

// Rulebook-gated side effect
thread, err := conn.Thread(ctx, "order:"+order.ID, threadify.ThreadOptions{Role: "billing"})
if err != nil {
	return err
}
grant, err := thread.Can(ctx, "charge_card", &threadify.CanOptions{
	Context: map[string]any{"amount": order.Total},
	Timeout: 15 * time.Second,
})
if err != nil {
	return err
}
charge, err := chargeCard(ctx, order)
if err != nil {
	_, _ = grant.Cancel(ctx)
	_, _ = thread.Step("charge_card").AddContext(map[string]any{"amount": order.Total}).Failed(ctx, err.Error())
	return err
}
_, err = thread.Step("charge_card").
	IdempotencyKey("order:"+order.ID+":charge:"+charge.ID).
	AddContext(map[string]any{"amount": order.Total, "charge_id": charge.ID}).
	Success(ctx, "Card charged", threadify.ReportOptions{WaitFor: true, Timeout: 15 * time.Second})
```

### OpenTelemetry (`threadify-otel` standalone binary)

The SDKs do **not** include an OTel span exporter or `mark()` helper. To bridge
existing OpenTelemetry spans into Threadify:

1. **Install & run `threadify-otel`** locally or alongside your OTel Collector:
   ```sh
   threadify otel install
   threadify otel init --file threadify-otel.yaml
   threadify otel start --config threadify-otel.yaml
   ```
   Listens on OTLP/gRPC (`:4317`), OTLP/HTTP protobuf (`:4318/v1/traces`), and
   loopback admin (`127.0.0.1:4319`). Default-deny: unticked spans are dropped
   locally before leaving the VPC.
2. **Mark business spans in code** using the standard OpenTelemetry SDK (sets
   span attributes directly; captured automatically without ticking in YAML):
   - `threadify.step_name` — business step name (marks the span)
   - `threadify.thread_key` — run correlation key (marks the span; interoperates
     with SDK `connection.thread(key)`)
   - `threadify.rulebook` — rulebook name on start
   - `threadify.ref.<key>` — entity reference (e.g. `threadify.ref.customer_id`)
   - `threadify.context.<key>` — explicit step context
   - `threadify.thread_token` — signed invite token for cross-team joins
   - `threadify.invocation_id` — correlates with an SDK `can()` grant
   - `threadify.run.complete` (`true`) — closes a rulebook-free keyed run
3. **Or select existing spans in `threadify-otel.yaml`** (with local PII
   stripping via `strip_attributes:`):
   ```sh
   threadify otel operations        # discover operations & attribute names seen in last 24h
   threadify otel validate          # validate threadify-otel.yaml
   kill -HUP <pid>                  # hot-reload YAML without dropping connections
   ```

## 5. Verify instrumentation

After running a test request or job against your Engine:

```sh
threadify threads list --limit 10
threadify threads get --id <THREAD_ID>
# If using threadify-otel:
threadify otel status
threadify otel operations
```

Confirm:
- Every expected business milestone landed with the right `stepName`, `status`,
  `context`, and `refs`.
- Correlated steps from multiple handlers/services landed on **one** thread
  (not split across separate threads).
- No sensitive headers/secrets leaked into step `context`.
- Rulebook-bound runs show expected validation results (`passed` / no unexpected
  `violated` or `unexpected_next_step` errors).
