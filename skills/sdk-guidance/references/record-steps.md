# Record steps

Default to **Way 1 (`conn.step`)** for independent handlers, routes, agent tools, or workers—separate handlers calling `conn.step` with the same business key automatically share one thread with no upfront lookup. Use **Way 2 (`conn.thread` + `thread.step`)** only when one call stack runs multiple steps in sequence on a shared handle, or needs gates, waits, `addRefs`, or `complete`/`close`/`cancel`.

## JavaScript / TypeScript

```ts
// Way 1 (default): independent handler/tool — business key creates or resumes the thread on exit.
export async function refundOrder(orderId: string, customerId: string, amountCents: number, reason: string) {
  return conn.step(`order:${orderId}`, 'refund_order', async (ctx) => {
    ctx.thread({
      label: `Order ${orderId}`,
      refs: { order_id: orderId, customer_id: customerId }, // Creation defaults only (string values)
      tags: ['billing'],
    });
    ctx.addContext({ amount_cents: amountCents, reason });  // Rule inputs; pass true as 2nd arg for private/PII fields ($tok:v1:)
    ctx.idempotencyKey(`refund:${orderId}`);                // Optional dedup key for retries
    if (amountCents > 50_000) {
      ctx.failed('Refund over $500 requires manager approval'); // Business rejection -> status="failed"
      return { status: 'rejected', orderId };
    }
    return { status: 'refunded', orderId };                 // Normal return -> "success"; thrown error -> "error"
  });
}

// Way 1 by existing Threadify ID (no creation defaults allowed):
export async function sendReceipt(threadId: string, orderId: string) {
  return conn.step({ threadId }, 'send_receipt', async (ctx) => {
    await ctx.step('render_pdf', async (child) => {         // Optional one-level sub-step
      child.addContext({ order_id: orderId });
      await renderPdf(orderId);
    });
    return emailReceipt(orderId);
  });
}

// Way 2: one call stack running multiple steps on a shared handle.
export async function processOrder(order: Order) {
  const thread = await conn.thread(`order:${order.id}`, {
    label: `Order ${order.id}`,
    rulebook: 'orders',
    refs: { order_id: String(order.id), customer_id: String(order.customerId) },
    tags: ['checkout'],
  });
  await thread.step('reserve_stock', () => reserveStock(order));
  const shipment = await thread.step('ship_order', async (ctx) => {
    const res = await shipOrder(order);
    ctx.addContext({ carrier: res.carrier });
    return res;
  });
  await thread.complete('Order fulfilled');
  return shipment;
}
```

## Python

```python
# Way 1 (default): independent handler/tool — business key creates or resumes the thread on exit.
async def refund_order(conn: Connection, order_id: str, customer_id: str, amount_cents: int, reason: str) -> dict:
    async with conn.step(
        f"order:{order_id}",
        "refund_order",
        thread={
            "label": f"Order {order_id}",
            "refs": {"order_id": order_id, "customer_id": customer_id},  # Creation defaults only (string values)
            "tags": ["billing"],
        },
    ) as ctx:
        ctx.add_context({"amount_cents": amount_cents, "reason": reason})  # Rule inputs; pass private=True for private/PII fields ($tok:v1:)
        ctx.idempotency_key(f"refund:{order_id}")                          # Optional dedup key for retries
        if amount_cents > 50_000:
            ctx.failed("Refund over $500 requires manager approval")       # Business rejection -> status="failed"
            return {"status": "rejected", "order_id": order_id}
        return {"status": "refunded", "order_id": order_id}                # Normal return -> "success"; exception -> "error"


# Way 1 by existing Threadify ID (cannot pass thread={...} with thread_id):
async def send_receipt(conn: Connection, thread_id: str, order_id: str) -> None:
    async with conn.step({"thread_id": thread_id}, "send_receipt") as ctx:
        async with ctx.step("render_pdf") as child:                        # Optional one-level sub-step
            child.add_context({"order_id": order_id})
            await render_pdf(order_id)
        await email_receipt(order_id)


# Way 2: one call stack running multiple steps on a shared handle.
async def process_order(conn: Connection, order) -> dict:
    thread = await conn.thread(
        f"order:{order.id}",
        {
            "label": f"Order {order.id}",
            "rulebook": "orders",
            "refs": {"order_id": str(order.id), "customer_id": str(order.customer_id)},
            "tags": ["checkout"],
        },
    )
    async with thread.step("reserve_stock"):
        await reserve_stock(order)
    async with thread.step("ship_order") as ctx:
        shipment = await ship_order(order)
        ctx.add_context({"carrier": shipment.carrier})
    await thread.complete("Order fulfilled")
    return shipment
```

## Go

Use `threadify.RunStep(ctx, thread, name, fn)` (Way 2) or `threadify.RunStepAs(ctx, conn.Step(...), fn)` (Way 1) whenever the wrapped call returns a value; only use `.Run(...)` when the call returns `error` alone.

```go
// Way 1 (default): independent handler/RPC returning a value — use threadify.RunStepAs
// so the typed result is returned directly without mutating outer variables.
func chargeOrder(ctx context.Context, conn *threadify.Connection, orderID, customerID string, amountCents int) (Receipt, error) {
    defaults := threadify.ThreadOptions{
        Label: "Order " + orderID,
        Refs:  map[string]string{"order_id": orderID, "customer_id": customerID}, // Creation defaults only
        Tags:  []string{"billing"},
    }
    step := conn.Step("order:"+orderID, "charge_order").
        WithOptions(threadify.ReportOptions{Thread: &defaults})
    return threadify.RunStepAs(ctx, step, func(sc *threadify.StepContext) (Receipt, error) {
        sc.AddContext(map[string]any{"amount_cents": amountCents})
        sc.IdempotencyKey("charge:" + orderID) // Optional dedup key for retries
        if amountCents > 50_000 {
            sc.Failed("Charge over $500 requires manager approval") // Business rejection -> status="failed"
            return Receipt{Status: "rejected"}, nil                 // Return nil so it isn't recorded as "error"
        }
        return gateway.Charge(sc, orderID, amountCents)             // Returned error -> status="error"
    })
}

// Way 1 (error-only) by existing Threadify ID:
func sendReceipt(ctx context.Context, conn *threadify.Connection, threadID, orderID string) error {
    return conn.StepByID(threadID, "send_receipt").Run(ctx, func(step *threadify.StepContext) error {
        if err := step.Step("render_pdf", func(child *threadify.StepContext) error {
            child.AddContext(map[string]any{"order_id": orderID})
            return renderPDF(child, orderID)
        }); err != nil {
            return err
        }
        return emailReceipt(step, orderID)
    })
}

// Way 2: one call stack running multiple steps on a shared handle.
func processOrder(ctx context.Context, conn *threadify.Connection, order Order) error {
    thread, err := conn.Thread(ctx, "order:"+order.ID, threadify.ThreadOptions{
        Label:    "Order " + order.ID,
        Rulebook: "orders",
        Refs:     map[string]string{"order_id": order.ID, "customer_id": order.CustomerID},
        Tags:     []string{"checkout"},
    })
    if err != nil {
        return err
    }
    if err := thread.Step("reserve_stock").Run(ctx, func(step *threadify.StepContext) error {
        return reserveStock(step, order)
    }); err != nil {
        return err
    }
    shipment, err := threadify.RunStep(ctx, thread, "ship_order", func(step *threadify.StepContext) (Shipment, error) {
        s, err := shipOrder(step, order)
        step.AddContext(map[string]any{"carrier": s.Carrier})
        return s, err
    })
    if err != nil {
        return err
    }
    _, err = thread.Complete(ctx, "Order fulfilled")
    return err
}
```
