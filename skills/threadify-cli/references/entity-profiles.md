# Entity-profile outcomes

Use entity profiles to make Threads navigable around a real business entity—a
customer, merchant, order, account, device, shipment, or another durable subject.

Entity profile definitions live in the repository as TypeScript files under
`threadify/profiles/<slug>.profile.ts`, compiled locally by
`threadify profile sync` (embedded `esbuild`, no Node.js required).

## Define identity, metrics, and overview

Choose:

- a stable lowercase slug (`[a-z0-9_-]+`, e.g. `customers`) and a clear plural
  display name such as `Customers` or `Merchants`;
- one to five Thread reference keys that can identify the entity, such as
  `customer_id`, `crm_contact_id`, or `merchant_id`;
- a short description of the workflows grouped by that identity;
- optional custom metrics (`query`, `agg`, `col`, `and`) and an optional
  `overview: view(...)` layout.

Prefer stable external identifiers. Do not use mutable display names, email
addresses, statuses, or transaction-specific values as identity keys unless the
business explicitly treats them as durable identifiers.

Scaffold a local `.profile.ts` file (works offline and never overwrites an
existing file):

```sh
threadify profile init customers
```

`@threadify/profiles` ships inside the Engine (not npm). Connected profile
commands automatically download missing `.threadify/profiles.d.ts` editor types
and create an isolated `threadify/profiles/tsconfig.json` (plus
`.threadify/profiles.tsconfig.json`). `threadify profile setup`,
`threadify profile sync`, and `threadify profile publish` also refresh
`.threadify/types/rulebook-profiles.d.ts` so `before` rules get autocomplete for
scalar step-count (`count` / `countDistinct`) metrics via
`ctx.profiles.<slug>.<metric>.within("24h" | "45d")` and `.allTime()`.
`threadify profile pull` requires a synced code version (legacy UI profile
synthesis has been removed).

Example `threadify/profiles/customers.profile.ts`:

```ts
import { profile, query, agg, col, and, view } from "@threadify/profiles";

const dailyVolume = query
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
  description: "Customer delivery history across ordering and support workflows",
  refs: ["customer_id", "crm_contact_id"],
  metrics: {
    daily_volume: {
      label: "Daily volume (USD)",
      unit: "USD",
      query: dailyVolume,
    },
  },
  overview: view({
    title: "Customers Overview",
    range: "30d",
    columns: 2,
    blocks: [
      { source: "totalDeliveries", title: "Total deliveries" },
      { metric: "daily_volume", display: "line" },
      { source: "details", title: "Profile details" },
    ],
  }),
});
```

The keys in `refs` are Thread ref keys that can associate executions with this
entity category; they are not fields copied onto the profile itself. Only
`@threadify/profiles` may be imported inside `.profile.ts` (imports of
`@threadify/sdk` or `@threadify/rules` are rejected).

## `@threadify/profiles` query builder & overview reference

- **Query roots**: `query.threads()`, `query.steps(stepName?)`,
  `query.violations()`, `query.substeps(substepName?, stepName?)`.
- **Clauses**: `.where(predicate)`, `.select({ alias: expr })`,
  `.groupBy(...fields)`, `.having(predicate)`, `.orderBy(field, "asc" | "desc")`,
  `.limit(n)` (clamped `1..1000`).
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
  - Time bucketing & aliases: `expr.bucket("hour" | "day" | "week" | "month")`,
    `col.field(alias)`.
- **Predicates**: `.eq(v)`, `.neq(v)`, `.in(values)`, `.gt(v)`, `.gte(v)`,
  `.lt(v)`, `.lte(v)`, `.isNull()`, `.isNotNull()`, `.contains(substr)`;
  combinators `and(...)`, `or(...)`, `not(...)`; thread helpers `hasTag(tag)`,
  `hasStep(step, status?)`, `hasViolation(severity?)`.
- **Aggregations (`agg`) & arithmetic (`expr`)**: `agg.count(expr?)`,
  `agg.countDistinct(expr)`, `agg.sum(expr)`, `agg.avg(expr)`, `agg.min(expr)`,
  `agg.max(expr)`, `agg.rate(predicate)` (`0..1`), `agg.percentile(p, expr)`
  (`0 < p < 1`); `expr.lit(v)`, `expr.add/sub/mul/div(a, b)`,
  `expr.round(a, precision?)`.
- **Overview (`view(...)`)**: `{ title, description?, range: "7d" | "30d" | "90d", columns?: 1 | 2, blocks }`.
  - Built-in blocks `{ source, title?, id? }`: `"totalDeliveries"`,
    `"completedSuccessfully"`, `"validationViolations"`,
    `"averageDeliveryTimeMs"`, `"deliveryHealthScore"`, `"details"`,
    `"computedMetrics"`, `"deliveryHealth"`, `"deliveryTrendChart"`,
    `"deliveryHealthChart"`.
  - Custom metric blocks `{ metric, display, title?, id? }`: `metric` must match
    a key in `metrics`; `display` is `"card" | "table" | "line" | "bar"`.

## Backtest, diff, sync, publish, and pull

```sh
# 1. Pull existing remote profile definitions into threadify/profiles/ (optional)
threadify profile pull [slug] [--version N] [--dir threadify/profiles] [--force]

# 2. Backtest entity matching, metric SQL/EXPLAIN, and values against real threads
threadify profile test threadify/profiles/customers.profile.ts \
  [--ref CUST-001] [--range 7d|30d|90d] [--limit 5] [--show-sql] [--json]

# 3. Inspect ref/metric/overview summary and unified diff against live/remote
threadify profile diff threadify/profiles/customers.profile.ts [--against N]
threadify profile diff customers@1 customers@2

# 4. Compile and upload as a Draft version (safe default)
threadify profile sync threadify/profiles/customers.profile.ts [--json]

# Admins creating a new profile definition for a specific team:
threadify profile sync threadify/profiles/customers.profile.ts --team growth

# Promote a synced draft version to Live (only when the user asks to publish):
threadify profile publish customers --version 1 [--json]
# Or upload and promote straight to Live in one step:
threadify profile sync threadify/profiles/customers.profile.ts --publish [--json]

# Sync every changed .profile.ts in a folder (default threadify/profiles) after one preview:
threadify profile sync threadify/profiles [--yes]
```

Capture the returned `profile.id` (from `profile sync --json` or a GraphQL
`profileDefinitions` query) when you need `TYPE_ID` for creating explicit
profiles. Confirm that the stored name, description, refs, metrics, and status
match the intended entity before creating explicit profiles.

### Team scoping

Every entity profile definition is owned by one team:

- Non-admins create, view, and sync profile definitions and profiles only within
  their own team.
- Admins default to the `Default` team when syncing a new profile definition, or
  pass `--team <slug>` (run `threadify teams list` to inspect team slugs).
- Automatic profile creation from thread refs only populates profile types
  owned by a team on that thread.
- Admins see across all teams and can move a profile type to another team in the
  dashboard or via `PUT /v1/entity-profile-types/:slug/team`, provided the
  destination team does not already define a profile type with the same ref keys.

## Create or update an explicit profile

Use the profile-type ID, the canonical entity reference value, and a human label:

```sh
threadify profiles create \
  --type-id TYPE_ID \
  --ref-value CUST-001 \
  --name 'Jane Doe'
```

This is an upsert: the same profile type and reference value keeps its ID and
updates its display name. Verify the result by listing, by ID, or by type and
reference:

```sh
threadify profiles list --type Customers [--search TEXT] [--limit 50] [--offset 0]
threadify profiles get --id PROFILE_ID
threadify profiles get --type Customers --ref-value CUST-001
threadify profiles history --id PROFILE_ID [--limit 50] [--offset 0]
```

## Associate Threads automatically

Once a live profile definition exists, Threads carrying a matching ref key and
entity value can create or update the profile association asynchronously:

```sh
threadify threads resolve --thread-key order:ORD-1001 \
  --label 'Order ORD-1001' \
  --refs '{"order_id":"ORD-1001","customer_id":"CUST-001"}'
```

Allow a short delay before querying a newly derived profile. Confirm both the
profile and its Thread history rather than assuming the asynchronous projection
has completed.

Completion means the entity has an intentional identity model, the profile
definition is synced (and published when requested), the requested profile
exists under a stable ID, and matching Threads can be retrieved through that
profile's history.
