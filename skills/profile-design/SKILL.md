---
name: profile-design
description: Design, review, or explain Threadify TypeScript entity profiles (@threadify/profiles), custom metric queries, and Overview layouts using observed thread and entity data.
---

# Threadify entity profile design

Author, backtest, and sync TypeScript entity profiles (`@threadify/profiles`) with custom metric queries and overview layouts.

Entity profile definitions are TypeScript files kept in the user's repository,
for example `threadify/profiles/customers.profile.ts`. They are authored with
`@threadify/profiles`, compiled locally by `threadify profile sync` (embedded
`esbuild`, no Node.js required), and executed safely by the Engine. YAML profile
configs (`threadify profile-types`) and dashboard create/edit forms no longer
exist.

## Gathering evidence

1. Inspect existing workspace profile types and real entities or threads
   (via `get_entity_profile`, `search_threads`, `get_thread`, or `threadify profiles list`)
   before proposing a new slug or reference keys, to confirm actual `ref` keys,
   step names, and `step.context` fields.
2. Ask focused questions when identity keys, metric definitions, or team
   ownership are ambiguous; do not invent step names or context keys that were
   not observed or requested.

## Authoring code entity profiles (`@threadify/profiles`)

```ts
import { profile, query, agg, col, and, expr, view } from "@threadify/profiles";

const dailyRefundVolume = query
  .steps("issue_refund")
  .where(and(col.status.eq("success"), col.context("currency").eq("USD")))
  .select({
    period: col.thread.createdAt.bucket("day"),
    value: agg.sum(col.contextNumber("amount")),
  })
  .groupBy("period")
  .orderBy("period", "asc");

export default profile("customers", {
  name: "Customers",
  description: "Customer delivery and refund health",
  refs: ["customer_id", "crm_contact_id"],
  metrics: {
    daily_refund_volume: {
      label: "Daily refund volume (USD)",
      unit: "USD",
      query: dailyRefundVolume,
    },
  },
  overview: view({
    title: "Customer Overview",
    range: "30d",
    columns: 2,
    blocks: [
      { source: "totalDeliveries", title: "Total deliveries" },
      { metric: "daily_refund_volume", display: "line" },
      { source: "details", title: "Profile details" },
    ],
  }),
});
```

### Key rules & API summary

- **Identity**: `slug` is lowercase `[a-z0-9_-]+`; `refs` takes 1–5 unique,
  durable thread reference keys (avoid mutable fields like display names).
- **Imports**: Only `@threadify/profiles` may be imported (no `@threadify/sdk`
  or `@threadify/rules`). Connected CLI commands auto-install
  `.threadify/profiles.d.ts` and `threadify/profiles/tsconfig.json`;
  `profile setup`, `profile sync`, and `profile publish` also refresh
  `.threadify/types/rulebook-profiles.d.ts` so rulebook `before` checks can
  read scalar step-count (`count` / `countDistinct`) metrics via
  `ctx.profiles.<slug>.<metric>.within("24h" | "45d")` and `.allTime()`.
  `threadify profile pull` requires a synced code version (legacy UI synthesis
  was removed).
- **Query roots**: `query.threads()`, `query.steps(stepName?)`,
  `query.violations()`, `query.substeps(substepName?, stepName?)`.
- **Clauses**: `.where(...)`, `.select({ alias: expr })`, `.groupBy(...)`,
  `.having(...)`, `.orderBy(field, "asc" | "desc")`, `.limit(n)` (`1..1000`).
- **Columns (`col`)**:
  - `threads`: `id`, `rulebook`, `rulebookVersion`, `status`, `owner`,
    `createdAt`, `completedAt`, `durationMs`
  - `steps`: `id`, `threadId`, `stepName`, `status`, `retries`, `actor`,
    `service`, `startedAt`, `finishedAt`, `durationMs`, `firstSeenAt`,
    `lastUpdatedAt`, plus `col.thread.*`
  - `violations`: `id`, `threadId`, `stepId`, `stepName`, `severity`,
    `violationType`, `rule`, `rulebook`, `timestamp`, plus `col.thread.*`
  - `substeps`: `id`, `threadId`, `stepId`, `name`, `status`, `recordedAt`, plus
    `col.step.*` and `col.thread.*`
  - JSONB: `col.context(path)` / `col.contextNumber(path)` /
    `col.contextBool(path)` (on `steps`/`substeps`); `col.payload(path)` /
    `col.payloadNumber(path)` / `col.payloadBool(path)` (on `substeps`).
  - Helpers: `.bucket("hour" | "day" | "week" | "month")` on timestamps,
    `col.field(alias)`.
- **Predicates**: `.eq`, `.neq`, `.in`, `.gt`, `.gte`, `.lt`, `.lte`,
  `.isNull()`, `.isNotNull()`, `.contains(substr)`; combinators `and`, `or`,
  `not`; thread predicates `hasTag(tag)`, `hasStep(step, status?)`,
  `hasViolation(severity?)`.
- **Aggregations (`agg`) & arithmetic (`expr`)**: `agg.count(expr?)`,
  `agg.countDistinct(expr)`, `agg.sum`, `agg.avg`, `agg.min`, `agg.max`,
  `agg.rate(predicate)`, `agg.percentile(p, expr)` (`0 < p < 1`);
  `expr.lit`, `expr.add`, `expr.sub`, `expr.mul`, `expr.div`, `expr.round`.
- **Safety bounds**: Engine always injects entity ref, team, and time-window
  scoping with parameterized args; max AST depth 8, max predicates 32, max
  select fields 10, max JSONB path depth 6.
- **Overview (`view(...)`)**: `range` is `"7d" | "30d" | "90d"`, optional
  `columns: 1 | 2`, and `blocks` combining built-in sources
  (`totalDeliveries`, `completedSuccessfully`, `validationViolations`,
  `averageDeliveryTimeMs`, `deliveryHealthScore`, `details`, `computedMetrics`,
  `deliveryHealth`, `deliveryTrendChart`, `deliveryHealthChart`) and custom
  metric blocks `{ metric: "<key>", display: "card" | "table" | "line" | "bar" }`.

## Delivering, backtesting, and syncing the profile

Write the definition to `threadify/profiles/<slug>.profile.ts` (use
`threadify profile init <slug>` for a starter scaffold). The CLI workflow to
backtest, diff, and upload it is:

```sh
threadify profile test threadify/profiles/<slug>.profile.ts --range 30d --show-sql
threadify profile diff threadify/profiles/<slug>.profile.ts
threadify profile sync threadify/profiles/<slug>.profile.ts          # uploads Draft (safe default)
threadify profile publish <slug> --version 1                         # promotes Live when asked
```

To upsert or inspect explicit entity profiles after a live definition exists:

```sh
threadify profiles create --type-id TYPE_ID --ref-value CUST-001 --name 'Jane Doe'
threadify profiles list --type Customers
threadify profiles get --type Customers --ref-value CUST-001
threadify profiles history --id PROFILE_ID
```

Never claim a profile was compiled, backtested, synced, or published without a
confirming command or tool result.
