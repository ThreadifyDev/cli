# Trigger-only steps

When a rule decides **when to run** a function inside your own service (accessing private databases, code, or networks), register a trigger-only step at startup. The rule invokes `ctx.triggerStep(name, input)`. The SDK checkpoints the action on success—pass `ctx.run.id` as an idempotency key for external side effects, and use `ctx.step` only for extra mid-run checkpoints.

## JavaScript / TypeScript

Import `triggeredStep` from `@threadify/sdk`, define the handler before connecting, and pass `{ steps: [receipt] }` as the fourth argument to `Threadify.connect`.

```ts
import { Threadify, triggeredStep } from '@threadify/sdk';

const receipt = triggeredStep('send_receipt', {
  run: async (ctx) => {
    await emailReceipt(ctx.input.orderId, { idempotencyKey: ctx.run.id });
  },
});

export const conn = await Threadify.connect(
  process.env.THREADIFY_ENGINE_URL!,
  process.env.THREADIFY_API_KEY!,
  'billing-service',
  { steps: [receipt] },
);
```

## Python

Import `triggered_step` from `threadify`, define the handler before connecting, and pass `steps=[send_receipt]` to `Threadify.connect`. `ctx.input` is a read-only `Mapping` (`MappingProxyType`, not a `dict`), so read keys with `ctx.input.get(...)` or `ctx.input[...]` rather than checking `isinstance(ctx.input, dict)`.

```python
from threadify import Threadify, triggered_step

async def handle_send_receipt(ctx):
    await email_receipt(ctx.input["orderId"], idempotency_key=ctx.run.id)

send_receipt = triggered_step("send_receipt", handle_send_receipt)

conn = await Threadify.connect(
    os.environ["THREADIFY_ENGINE_URL"],
    os.environ["THREADIFY_API_KEY"],
    service_name="billing-service",
    steps=[send_receipt],
)
```

## Go

Define a `threadify.TriggeredStep` and register it with `threadify.WithSteps(...)` on `threadify.Connect`.

```go
receipt := threadify.TriggeredStep{
    Name: "send_receipt",
    Run: func(ctx *threadify.TriggeredStepContext) (any, error) {
        orderID, _ := ctx.Input["orderId"].(string)
        if orderID == "" {
            ctx.Failed("Missing order ID")
            return nil, nil
        }
        return nil, emailReceipt(ctx.Context(), orderID, ctx.Run.ID)
    },
}

conn, err := threadify.Connect(
    ctx,
    os.Getenv("THREADIFY_ENGINE_URL"),
    os.Getenv("THREADIFY_API_KEY"),
    threadify.WithServiceName("billing-service"),
    threadify.WithSteps(receipt),
)
```
