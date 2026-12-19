# Check before acting, wait for what happened

`can` looks forward: may this run? `waitFor` looks back: did it happen, and was it right?

- **`can(name, { context })`** runs the rulebook's `before` rules on the data the action will carry. If allowed, it reserves the action for this caller, and others wait until the reservation is used or cancelled. It records nothing, so report the real outcome afterwards. If you give up first, call `await grant.cancel()`.
- **`waitFor(name)`** waits for a report that succeeded and passed every rule. It reads the latest one from any service; `{ stepId }` picks an exact one. Otherwise it throws `THREADIFY_VALIDATION_VIOLATED`, `THREADIFY_STEP_FAILED` or `THREADIFY_VALIDATION_UNAVAILABLE`.

The thread needs a rulebook. Without one, `can` is refused.

```js
const grant = await thread.can('charge_payment', { context: { amount }, timeout: 10000 });
const outcome = await thread.step('charge_payment', async ctx => {
  ctx.addContext({ amount });
  const payment = await chargePayment();
  if (payment.declined) ctx.failed('Card declined');
  return payment;
});

// Don't wait for a settlement that will never come.
if (!outcome.declined) await thread.waitFor('funds_settled', { timeout: 30000 });
```

- `ctx.waitFor()` inside the callback waits for that exact report. If it times out after the report was accepted, recover with `thread.waitFor(name, { stepId: error.stepId })`. Don't report it again.
- An approval is an ordinary step. To need a new one each time, compare times in the rule, as in the rulebook skill's example.
- Python and Go use their own names and time units. Load `sdk-guidance` for those.
