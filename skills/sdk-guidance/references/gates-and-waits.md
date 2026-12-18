# Gates and waits

Use `can` to ask a rulebook for permission **before** doing work (bind the rulebook on `conn.thread`, stop on denial, and run the step on that handle). Use synchronous `waitFor`/`wait_for` on a step to block until rules finish evaluating on exit, or `thread.waitFor`/`thread.wait_for` to wait for another service's step to land.

## JavaScript / TypeScript

Timeouts are in **milliseconds**.

```ts
// Pre-action gate: check before charging; call grant.cancel() if you decide not to act.
const grant = await thread.can('charge_card', {
  context: { amount: amountCents },
  timeout: 10_000,
});
// Stop if can() throws a denial or timeout; otherwise run the step on the same thread handle.
await thread.step('charge_card', async (ctx) => {
  ctx.waitFor({ timeout: 10_000 }); // Optional: wait for synchronous rule validation on exit
  ctx.addContext({ amount: amountCents });
  return chargeCard(orderId, amountCents);
});

// Wait for another service or worker to report a step on this thread.
await thread.waitFor('funds_settled', { timeout: 30_000 });
```

## Python

Timeouts are in **seconds** and use `WaitOptions` from `threadify`.

```python
from threadify import WaitOptions

# Pre-action gate: check before charging; call await grant.cancel() if you decide not to act.
grant = await thread.can(
    "charge_card",
    WaitOptions(timeout=10),
    context={"amount": amount_cents},
)
# Stop if can() raises; otherwise run the step on the same thread handle.
async with thread.step("charge_card", wait_for=True, timeout=10) as ctx:
    ctx.add_context({"amount": amount_cents})
    await charge_card(order_id, amount_cents)

# Wait for another service or worker to report a step on this thread.
await thread.wait_for("funds_settled", WaitOptions(timeout=30))
```

## Go

Timeouts use `time.Duration`.

```go
// Pre-action gate: check before charging; call grant.Cancel(ctx) if you decide not to act.
grant, err := thread.Can(ctx, "charge_card", &threadify.CanOptions{
    Context: map[string]any{"amount": amountCents},
    Timeout: 10 * time.Second,
})
if err != nil {
    return err
}
_ = grant

// Synchronous rule validation on exit via ReportOptions{WaitFor: true}.
err = thread.Step("charge_card").
    WithOptions(threadify.ReportOptions{WaitFor: true, Timeout: 10 * time.Second}).
    Run(ctx, func(step *threadify.StepContext) error {
        step.AddContext(map[string]any{"amount": amountCents})
        return chargeCard(step, orderID, amountCents)
    })
if err != nil {
    return err
}

// Wait for another service or worker to report a step on this thread.
_, err = thread.WaitFor(ctx, "funds_settled", &threadify.WaitForOptions{Timeout: 30 * time.Second})
```
