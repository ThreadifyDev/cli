# Contract outcomes

Create contracts from the delivery promise outward: define what must happen,
who owns each milestone, which facts make it valid, and what completion means.

## Design the workflow

Determine or infer:

- a stable snake_case workflow name and a short delivery-focused description;
- the observable business milestones, not internal implementation functions;
- the service or role responsible for each milestone;
- valid entry points and successful terminal outcomes;
- prerequisites versus strict immediate transitions;
- required business facts, allowed values, cross-step equality checks, time
  limits, and retry limits that Threadify should enforce.

Do not force a linear sequence when work can start independently or run in
parallel. A prerequisite means an earlier milestone must have succeeded; a
`next step` clause additionally restricts the immediate transition.

## Create from an observed Thread

If a Thread ID is available, inspect its actual steps, actors, attempts, and
context before designing the contract. `threads get` is a summary; use GraphQL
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

Run it through the CLI with a query file or `--file -` and JSON variables. Infer
entry points from the earliest independent work, owners from `actorService`,
required business fields from stable context keys, and terminal steps from
milestones with no observed successors. Treat one execution as evidence, not
proof that every observed ordering must be mandatory.

## Author Gherkin

Prefer Threadify's deterministic Gherkin format for new contracts. YAML remains
accepted for compatibility but is not the primary authoring format.

```gherkin
Feature: payment_processing
Version: 1
Description: Record an approved payment with valid charge details.

Background:
  Given the thread must finish within "1h"

Rule: Approval is recorded
  When step "approval" is submitted
  Then owner must be "reviewer"
  And this step is an entry point
  And content "reference" must not be empty

Rule: The approved payment is charged
  When step "charge" is submitted
  Then owner must be "payment_processor"
  And step "approval" must have succeeded
  And content "amount" must be a number greater than 0
  And content "currency" must be one of "GBP", "USD", "EUR"
  And this step is terminal
```

Useful clauses include:

- `step "approval" must have succeeded`
- `step "approval" must succeed before each invocation`
- `next step must be one of "settled", "failed"`
- `this step must finish within "30s"`
- `the next step must start within "5m"`
- `this step may be retried at most 2 times`
- `content "reference" must be present`
- `content "reference" must not be empty`
- `content "amount" must be a number greater than 0`
- `content "confirmed" must be a boolean`
- `content "currency" must be one of "GBP", "USD"`
- `content "status" must equal "approved"`
- `content "tracking_number" must equal order_shipped.tracking_number`

Use only supported deterministic clauses. Do not add free-form Gherkin prose,
tables, arbitrary scenarios, semantic text checks, or content-based branches.

## Preview, save, and verify

For a new contract:

```sh
threadify-cli contracts preview --file payment_processing.feature
threadify-cli contracts create --file payment_processing.feature
```

Preview must return `valid: true`. If it does not, resolve every diagnostic and
preview again. After create, capture the returned contract ID and verify it:

```sh
threadify-cli contracts get --id CONTRACT_ID
```

For an update, inspect current versions, increase `Version`, preview the revised
source, then persist against the stable contract ID:

```sh
threadify-cli contracts versions --id CONTRACT_ID
threadify-cli contracts preview --file payment_processing-v2.feature
threadify-cli contracts update --id CONTRACT_ID --file payment_processing-v2.feature
threadify-cli contracts get --id CONTRACT_ID --version 2
```

Completion means the source is valid, stored, and readable at the intended
version. Return the contract name, ID, version, and a concise explanation of the
delivery rules now enforced.
