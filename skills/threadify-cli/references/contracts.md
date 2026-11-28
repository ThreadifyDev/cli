# Rulebook (Contract) outcomes

Create rulebooks from the delivery promise outward: define what must happen,
what must succeed before an action proceeds, which facts make a step valid, and
what invariants must hold when a thread finishes.

## Design the workflow

Determine or infer:

- a stable snake_case rulebook name;
- the observable business milestones, not internal implementation functions;
- pre-action gates (`before`) versus post-step checks (`on`) and end-of-thread checks (`atThreadEnd`);
- required business facts, allowed values, and cross-step comparisons that Threadify should enforce.

## Create from an observed Thread

If a Thread ID is available, inspect its actual steps, actors, attempts, and
context before designing the rulebook. `threads get` is a summary; use GraphQL
when execution history is needed:

```graphql
query($id: ID!) {
  thread(id: $id) {
    id
    contractName
    status
    steps {
      stepName
      status
      actorService
      firstSeenAt
      lastUpdatedAt
      history { context error metadata timestamp }
    }
  }
}
```

Run it through the CLI with a query file or `--file -` and JSON variables. Treat
one execution as evidence, not proof that every observed ordering must be mandatory.

## Author TypeScript rulebooks

Author rulebooks in TypeScript using `@threadify/rules` under
`threadify/rulebooks/<name>.rulebook.ts`:

```ts
import { rulebook, buildRule } from "@threadify/rules";

export default rulebook("payment_processing", [
  buildRule("Approval requires a reference", {
    description: "Every payment approval must carry a non-empty reference.",
    on: "approval",
    severity: "critical",
    check({ step, violate }) {
      if (!String(step.context.reference ?? "").trim()) {
        violate("reference must not be empty");
      }
    },
  }),
  buildRule("Gate charge on approval", {
    before: "charge",
    check({ thread, deny }) {
      if (!thread.succeeded("approval")) {
        deny("approval must succeed before charge");
      }
    },
  }),
  buildRule("Validate charge payload", {
    on: "charge",
    severity: "critical",
    check({ step, violate }) {
      if (!(Number(step.context.amount) > 0)) {
        violate("amount must be greater than 0");
      }
      if (!["GBP", "USD", "EUR"].includes(String(step.context.currency ?? ""))) {
        violate("currency must be GBP, USD, or EUR");
      }
    },
  }),
]);
```

## Backtest, sync, and verify

Set up types, backtest against recent threads, diff, and sync to the Engine:

```sh
threadify rule setup
threadify rule test threadify/rulebooks/payment_processing.rulebook.ts --since 7d
threadify rule diff threadify/rulebooks/payment_processing.rulebook.ts
threadify rule sync threadify/rulebooks/payment_processing.rulebook.ts
```

`rule sync` compiles the TypeScript rulebook and uploads a new **draft** version.
Pass `--publish` to promote directly to `live`. Verify stored versions with:

```sh
threadify contracts list --search payment_processing
threadify contracts versions --id CONTRACT_ID
```
