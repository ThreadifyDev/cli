# Instrument an application with Threadify

**Share one connection for the application's lifetime.** Connect at startup
and close on shutdown. Keep each thread local to its workflow.

Find the critical business functions and wrap each action once, where it runs.
Choose the first case that applies.

1. **Already have a thread?** Reuse it with `thread.step`. Pass the same
   handle to downstream functions through arguments or the existing context.
2. **Will several actions share the thread, or do you need a permission
   check or wait?** Call `connection.thread(key)` once when the key becomes
   known. Pass the handle along and use `thread.step` for each action.
3. **One action with only a key or ID?** Use `connection.step` directly.
   It sends the target with the finished step and skips the initial lookup.
   A string such as `order:123` is a business key. For an existing Threadify
   ID, use the language's explicit ID form.

Across processes, pass the key or ID and apply the same choice in the receiving
process. Preserve return values and let errors propagate. The SDK reports once
on exit. Leave ordinary helper calls alone.

Use the application's existing lifecycle and match its business functions and
rulebook step names. Replace manual step builders and record calls directly.

## JavaScript and TypeScript

Install `@threadify/sdk`. Create the connection in the app's startup module.
Register `await conn.close()` in the application's shutdown hook.

```js
import { Threadify } from '@threadify/sdk';

const { THREADIFY_ENGINE_URL, THREADIFY_API_KEY } = process.env;
if (!THREADIFY_ENGINE_URL || !THREADIFY_API_KEY) throw new Error('Missing Threadify configuration');
const conn = await Threadify.connect(THREADIFY_ENGINE_URL, THREADIFY_API_KEY, 'orders-service');

async function processOrder(order) {
  const thread = await conn.thread(`order:${order.id}`);
  return fulfillOrder(thread, order);
}

async function fulfillOrder(thread, order) {
  await thread.step('reserve_stock', () => reserveStock(order));
  return thread.step('ship_order', () => shipOrder(order));
}
```

If the caller already has a thread, call `fulfillOrder(thread, order)` directly.
To get a handle from a same-team Threadify ID, use `await conn.join(threadId)`.

For a business decline, use `ctx.failed('Card declined')` inside the callback.
Use `ctx.addContext({ amount })` for rule inputs. For a gated step, bind the
rulebook at creation with `conn.thread(key, { rulebook: 'orders' })` and
`await thread.can('charge_card', { context: { amount } })` before charging.
`ctx.waitFor()` requests validation on exit. `await thread.waitFor('funds_settled')`
waits for another step. Timeouts use milliseconds.

### One action with only an order ID

```js
async function sendOrderReceipt(orderId) {
  return conn.step(`order:${orderId}`, 'send_receipt', () => sendReceipt(orderId));
}
```

For an internal ID use `await conn.step({ threadId }, 'send_receipt', send)`,
where `send` is the callback.

### Trigger-only steps on the server

Import `step` from `@threadify/sdk`. Define this before connecting and add
`{ steps: [receipt] }` as the fourth argument to the shared `Threadify.connect`.

```js
const receipt = step('send_receipt', async ctx => {
  await emailReceipt(ctx.input.orderId, { idempotencyKey: ctx.run.id });
}, { triggerOnly: true });
```

### Browser

Use `@threadify/sdk/browser` with a short-lived grant. The backend authorizes
the order and posts to `/v1/browser-tokens` with its service key, exact `origin`,
`thread_keys: [orderKey]` and `actions: ['startThread', 'recordThreadEvent']`.
Return only `{ token, expires_at }` to the page.

```js
import { ThreadifyBrowser } from '@threadify/sdk/browser';

const conn = await ThreadifyBrowser.connect(engineUrl, {
  getAccessToken: async () => {
    const res = await fetch(`/api/orders/${orderId}/threadify-grant`, { method: 'POST' });
    if (!res.ok) throw new Error('Could not obtain a browser grant');
    return res.json();
  },
});

async function onCheckout() {
  return conn.step(`order:${orderId}`, 'order_placed', () => placeOrder(orderId));
}
```

Share the connection within the authorized session. If you also need to capture
marked UI interactions, open the thread once and reuse it for `thread.step` and
`ThreadifyBrowser.autoCapture({ thread })`. Stop capture and close the connection
on teardown.

## Python

Install `threadify-sdk`. Enter `async with application_connection() as conn:`
once around the application's work. Pass `conn` to each workflow.

```python
import os
from contextlib import asynccontextmanager
from threadify import Threadify

@asynccontextmanager
async def application_connection():
    conn = await Threadify.connect(
        os.environ["THREADIFY_ENGINE_URL"],
        os.environ["THREADIFY_API_KEY"],
        service_name="orders-service",
    )
    try:
        yield conn
    finally:
        await conn.close()

async def process_order(conn, order):
    thread = await conn.thread(f"order:{order.id}")
    return await fulfill_order(thread, order)

async def fulfill_order(thread, order):
    async with thread.step("reserve_stock"):
        await reserve_stock(order)
    async with thread.step("ship_order"):
        return await ship_order(order)
```

If the caller already has a thread, call `await fulfill_order(thread, order)`.
To get a handle from a same-team Threadify ID, use `await conn.join(thread_id=thread_id)`.

Use `async with thread.step("charge_card") as ctx:` for optional details,
such as `ctx.add_context({"amount": amount})` or `ctx.failed("Card declined")`.
For a gated step, bind the rulebook with `await conn.thread(key, {"rulebook": "orders"})`
and call `await thread.can("charge_card", context={"amount": amount})` before charging.
`wait_for=True` on the step requests validation. `await thread.wait_for("funds_settled")`
waits for another step. Timeouts use seconds.

### One action with only an order ID

```python
async def send_order_receipt(conn, order_id):
    async with conn.step(f"order:{order_id}", "send_receipt"):
        return await send_receipt(order_id)
```

For an internal ID use `async with conn.step({"thread_id": thread_id}, "send_receipt"):`.

### Trigger-only steps

Import `step` from `threadify`. Define this before connecting and add
`steps=[send_receipt]` to the shared `Threadify.connect`.

```python
@step("send_receipt", trigger_only=True)
async def send_receipt(ctx):
    await email_receipt(ctx.input["orderId"], idempotency_key=ctx.run.id)
```

## Go

Install `github.com/ThreadifyDev/go-sdk` and import it as `threadify`.
Connect once at startup. Here `runWorkflows` represents the application's
existing work and passes the shared connection to `processOrder`.

```go
func run(ctx context.Context) error {
    conn, err := threadify.Connect(ctx, os.Getenv("THREADIFY_ENGINE_URL"),
        os.Getenv("THREADIFY_API_KEY"), threadify.WithServiceName("orders-service"))
    if err != nil {
        return err
    }
    defer conn.Close()
    return runWorkflows(ctx, conn)
}

func processOrder(ctx context.Context, conn *threadify.Connection, order Order) error {
    thread, err := conn.Thread(ctx, "order:"+order.ID)
    if err != nil {
        return err
    }
    return fulfillOrder(ctx, thread, order)
}

func fulfillOrder(ctx context.Context, thread *threadify.ThreadInstance, order Order) error {
    if err := thread.Step("reserve_stock").Run(ctx, func(step *threadify.StepContext) error {
        return reserveStock(step, order)
    }); err != nil {
        return err
    }
    return thread.Step("ship_order").Run(ctx, func(step *threadify.StepContext) error {
        return shipOrder(step, order)
    })
}
```

If the caller already has a thread, call `fulfillOrder(ctx, thread, order)`.
To get a handle from a same-team Threadify ID, use
`conn.Join(ctx, threadify.WithJoinThreadID(id))` and check the error.

`*threadify.StepContext` implements `context.Context`. Use `step.Failed("Card declined")`
and return `nil` for a business decline. Use `threadify.RunStep(ctx, thread, name, fn)`
for a callback returning `(T, error)`. For a gated step, create the thread with
`threadify.ThreadOptions{Rulebook: "orders"}`, then check the error from
`thread.Can(ctx, "charge_card", opts)` before charging.

### One action with only an order ID

```go
func sendOrderReceipt(ctx context.Context, conn *threadify.Connection, orderID string) error {
    return conn.Step("order:"+orderID, "send_receipt").Run(ctx, func(step *threadify.StepContext) error {
        return sendReceipt(step, orderID)
    })
}
```

For an internal ID use `conn.StepByID(id, "send_receipt").Run(ctx, fn)`.

### Trigger-only steps

Add `threadify.WithSteps(receipt)` to the shared `threadify.Connect`.

```go
receipt := threadify.StepDefinition{
    Name: "send_receipt", TriggerOnly: true,
    Run: func(ctx *threadify.TriggeredStepContext) (any, error) {
        orderID, _ := ctx.Input["orderId"].(string)
        if orderID == "" {
            ctx.Failed("Missing order ID")
            return nil, nil
        }
        return nil, emailReceipt(ctx.Context(), orderID, ctx.Run.ID)
    },
}
```

## Only when needed

- To customize the outcome, use `ctx.success(text)`, `ctx.failed(text)` for a
  business rejection, or `ctx.error(text)` for a handled error. Normal returns
  default to success, including false values. Escaping exceptions and Go
  errors or panics report an error automatically. No manual finish call.
- When a rule decides **when to run** a service function, register a
  trigger-only step at startup. The rule calls `ctx.triggerStep(name, input)`.
  The SDK checkpoints the named action on success. Use a stable run ID for
  external side effects and `ctx.step` only for additional checkpoints.
- To include a substep in an immediate step, wrap it in `ctx.step` and finish it inside the parent.
  The SDK includes one level of substeps in the parent's report.
- If a rulebook must authorize the action, open a thread with that rulebook
  and call `can` before doing the work. Stop on denial. Run the same step
  on that handle. A direct connection step checks the target after the work.
- Use a stable idempotency key for retries. It deduplicates reports only.
  Never repeat a side effect just because its report failed.
- Keep secrets and personal data out of context and refs. A thread key is
  scoped to the team. Use a signed invite token to join across teams.

When matching an existing rulebook, inspect `threadify rulebooks list` and
`threadify rulebooks get --id <id>`. Use the exact context and profile `refs` keys.
Map inbound provider events using [webhooks](webhooks.md).

## OpenTelemetry (`threadify-otel` standalone binary)

The SDKs do **not** include an OTel span exporter or `mark()` helper. To bridge
existing OpenTelemetry spans into Threadify:

1. **Install & run `threadify-otel`** locally or alongside your OTel Collector:
   ```sh
   threadify otel install
   threadify-otel init
   threadify-otel init --service payments    # optional per-service file in threadify/otel/payments.toml
   threadify-otel start
   ```
   Listens on OTLP/gRPC (`:4317`), OTLP/HTTP protobuf (`:4318/v1/traces`), and
   loopback admin (`127.0.0.1:4319`). Default-deny: unticked spans are dropped
   locally before leaving the VPC.
2. **Mark business spans in code** using the standard OpenTelemetry SDK (sets
   span attributes directly; captured automatically without ticking in TOML):
   - `threadify.step_name` — business step name (marks the span)
   - `threadify.thread_key` — run correlation key (marks the span; interoperates
     with SDK `connection.thread(key)`)
   - `threadify.rulebook` — rulebook name on start
   - `threadify.ref.<key>` — entity reference (e.g. `threadify.ref.customer_id`)
   - `threadify.context.<key>` — explicit step context
   - `threadify.thread_token` — signed invite token for cross-team joins
   - `threadify.invocation_id` — correlates with an SDK `can()` grant
   - `threadify.run.complete` (`true`) — closes a rulebook-free keyed run
3. **Or select existing spans in `threadify-otel.toml` and/or per-service files under `threadify/otel/*.toml`** (with local PII
   stripping via `strip_attributes`):
   ```sh
   threadify-otel operations        # discover operations & attribute names seen in last 24h
   threadify-otel validate          # validate threadify-otel.toml + included service TOML files
   kill -HUP <pid>                  # hot-reload TOML configs without dropping connections
   ```

## Verify instrumentation

Run the workflow with two different keys. Use `threadify threads list --limit 10`
and `threadify threads get --id <THREAD_ID>` to check that each run has its own
thread, related actions stay together and each action reports once with the
expected status. Check refs, rulebook results and context for sensitive data.
For the OTel bridge, use `threadify-otel status` and `threadify-otel operations`.
