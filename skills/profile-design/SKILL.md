---
name: profile-design
description: Design, review, or explain API-first Threadify TypeScript entity profiles (@threadify/profiles) with sectioned execution data (metrics and extracted facts), optional Overview layouts, and REST/GraphQL/SDK reads.
---

# Threadify entity profile design

A profile gathers what happened to one entity (a customer, vendor, account or agent) across every thread that references it. Apps, rulebooks and exports read it through an API. The dashboard Overview is optional.

Profiles are TypeScript files in the user's repo, such as `threadify/profiles/customers.profile.ts`. YAML configs and dashboard forms no longer exist.

## Gathering evidence

1. Check existing profile types and real threads first, to confirm the actual ref keys, step names and context fields.
2. Ask when the identity key, sections, fields or owning team are unclear. Never invent step names or context keys.

## Authoring sectioned entity profiles (`@threadify/profiles`)

```ts
import { profile, section, query, agg, col, and, view } from "@threadify/profiles";

const refundCount = query.steps("issue_refund").where(col.status.eq("success")).select({ count: agg.count() });

const dailyRefunds = query
  .steps("issue_refund")
  .where(and(col.status.eq("success"), col.context("currency").eq("USD")))
  .select({ period: col.thread.createdAt.bucket("day"), value: agg.sum(col.contextNumber("amount")) })
  .groupBy("period")
  .orderBy("period", "asc");

// A fact rather than a metric: the latest plan.
const latestPlan = query
  .steps("subscription_updated")
  .where(col.status.eq("success"))
  .select({ plan: col.context("plan"), updatedAt: col.finishedAt })
  .orderBy("updatedAt", "desc")
  .limit(1);

export default profile("customers", {
  name: "Customers",
  refs: ["customer_id"],
  sections: {
    billing: section({
      label: "Billing",
      fields: {
        refund_count: { label: "Refunds", query: refundCount },
        daily_refunds: { label: "Daily refunds", unit: "USD", query: dailyRefunds },
        latest_plan: { label: "Current plan", query: latestPlan },
      },
    }),
  },
  // Optional. Fields left out are still served by the API.
  overview: view({
    title: "Customer overview",
    range: "30d",
    columns: 2,
    blocks: [
      { field: "refund_count", display: "stat" },
      { field: "daily_refunds", display: "line" },
    ],
  }),
});
```

### Key rules & API summary

- **Identity:** 1–5 durable ref keys, never something that changes, such as a display name.
- **Names:** the slug and section keys use `[a-z0-9_-]`. Field keys must be unique across the whole profile.
- **Limits:** 25 sections, 50 fields each, 100 in total; 10 selected columns per query.
- **Old profiles** may use flat `metrics`. It still works, but write `sections`.
- **Result shape:** one row gives a single value, or an object if it selects several columns, or `null`. A grouped query or a list gives an array.
- **Rulebooks** can read a field only when it is a single `agg.count()` or `agg.countDistinct(...)` over `query.steps(...)`.

| Query | Columns (`col.*`) |
| --- | --- |
| `query.threads()` | `id`, `rulebook`, `rulebookVersion`, `status`, `owner`, `createdAt`, `completedAt`, `durationMs` |
| `query.steps(name?)` | `id`, `threadId`, `stepName`, `status`, `retries`, `actor`, `service`, `startedAt`, `finishedAt`, `durationMs`, `firstSeenAt`, `lastUpdatedAt` |
| `query.violations()` | `id`, `threadId`, `stepId`, `stepName`, `severity`, `violationType`, `rule`, `rulebook`, `timestamp` |
| `query.substeps(name?, step?)` | `id`, `threadId`, `stepId`, `name`, `status`, `recordedAt`, and `col.step.*` |

- Every query except `threads` also has `col.thread.*`.
- **Context:** `col.context(path)`, `contextNumber`, `contextBool`. Sub-steps also have `payload`, `payloadNumber`, `payloadBool`.
- **Clauses:** `.where`, `.select`, `.groupBy`, `.having`, `.orderBy`, `.limit(1–1000)`.
- **Conditions:** `.eq`, `.neq`, `.in`, `.gt`, `.gte`, `.lt`, `.lte`, `.isNull()`, `.isNotNull()`, `.contains()`, combined with `and`, `or`, `not`. For threads: `hasTag(tag)`, `hasStep(step, status?)`, `hasViolation(severity?)`.
- **Maths:** `agg.count`, `countDistinct`, `sum`, `avg`, `min`, `max`, `rate(condition)`, `percentile(p, expr)`; `expr.add`, `sub`, `mul`, `div`, `round`, `lit`. Group times with `.bucket("hour" | "day" | "week" | "month")`.
- **Overview:** `range` is `"7d"`, `"30d"` or `"90d"`. `display` is `stat`, `card`, `gauge`, `line`, `bar`, `donut`, `ranking` or `table`.

## Consuming profile data via REST, GraphQL, and SDKs

Reads need the `entity_profile_type.read` permission.

```text
GET /v1/profiles/:slug/entities/:refValue?sections=billing&range=30d
GET /v1/profiles/:slug/entities/:refValue/sections/:section?range=30d
GET /v1/profiles/:slug/entities?sections=billing&updated_since=2026-01-01T00:00:00Z&limit=50&offset=0
```

| Read | TypeScript | Python | Go |
| --- | --- | --- | --- |
| One entity | `conn.getProfile(slug, ref, { sections, range })` | `conn.get_profile(slug, ref, sections=, range=)` | `conn.GetProfile(ctx, slug, ref, threadify.ProfileDataOptions{...})` |
| One section | `conn.getProfileSection(slug, ref, section)` | `conn.get_profile_section(...)` | `conn.GetProfileSection(...)` |
| Many entities | `conn.listProfileEntities(slug, { updatedSince, limit })` | `conn.list_profile_entities(...)` | `conn.ListProfileEntities(...)` |

GraphQL: `profileData(slug, refValue, sections, range) { slug version refValue range evaluatedAt sections { key label data } data }`.

## Delivering, backtesting, and syncing the profile

```sh
threadify profile init <slug>     # scaffold; editor types install when connected
threadify profile test threadify/profiles/<slug>.profile.ts --range 30d --show-sql
threadify profile diff threadify/profiles/<slug>.profile.ts
threadify profile sync threadify/profiles/<slug>.profile.ts    # draft
threadify profile publish <slug> --version 1                   # only when asked
threadify profiles get --type <slug> --ref-value CUST-001      # read one entity
```

Never claim a profile was compiled, tested, synced or published without a command or tool result that confirms it.
