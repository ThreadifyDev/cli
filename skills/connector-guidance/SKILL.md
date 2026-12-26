---
name: connector-guidance
description: Connect external systems via unified connectors (Fused or Nango) or internal HTTP in Threadify — covering inbound provider event delivery into @threadify/jobs (on) and outbound calls from hosted jobs (ctx.connectors, ctx.fused, ctx.nango, ctx.code, ctx.docs, ctx.http).
---

# Connector guidance

| Need | Use |
| --- | --- |
| Send outbound requests via connected Fused App services | `ctx.fused(operation, input?, options?)` inside `ctx.step(...)` |
| Send outbound requests via connected Nango integrations | `ctx.nango(action, input, options)` inside `ctx.step(...)` |
| Read connected Git repos or Docs (Notion, Confluence, Google Docs) | Reusable `ctx.repo(...)` / `ctx.doc(...)` handles (bound read methods inside `ctx.step(...)`, or pass to `ctx.decide` / `ctx.agent.context(...)`), or `ctx.code` / `ctx.docs` inside `ctx.step(...)` |
| Call an authenticated external operation (auto-routed to Fused or Nango) | `ctx.connectors` inside `ctx.step(...)` |
| Call an allowlisted internal VPC / HTTP endpoint | `ctx.http` inside `ctx.step(...)` |
| React to inbound provider, connector, or Engine events | `@threadify/jobs` with `on: [...]` |

- **Outbound calls go inside `ctx.step(...)`**, so retries replay the saved result instead of repeating the call. Load `job-design` for rulebook wiring, schedules, inbound triggers, `ctx.agent` jobs, retries, and idempotency.
- **Hosted jobs can't reach private databases or networks.** Use a trigger-only SDK step for that (`job-design` + `sdk-guidance`).
- Inbound provider webhook deliveries (Fused, Nango, Code, Docs) trigger live `@threadify/jobs` directly via `on: [...]`. Inside the job, use `ctx.findThread`, `ctx.startThread`, `ctx.recordStep`, `ctx.closeThread`, and `ctx.linkThread` to attach to, link, or update threads, and place any outbound calls (`ctx.fused`, `ctx.nango`, `ctx.http`) inside `ctx.step(...)`.
- Configure providers in Settings → Engine & AI → Connector providers. Credentials never reach job code.
- For OpenTelemetry, load `otel-guidance`.

## Outbound calls via Fused (`ctx.fused`)

For both rule-triggered and event-triggered hosted jobs, use `fused_operations`
with optional `search`, `limit` and `offset` to read the cached App metadata.
The `events` list contains Fused keys for `on`. Code, Docs, Nango and Engine events have their own keys. Pick an exact `operations[].name` for `ctx.fused`
and check `inputFields`. A service name alone does not identify an operation.
If the catalog is empty or inaccessible, use the generated types or ask for the
operation contract. Never claim that a mock proves an operation exists.
Load `job-design` for an inbound job example with `ctx.input.payload`, a
checkpointed Fused call and a `mockFused` dry run.

`ctx.fused(operation, input?, options?)` calls an operation on the connected Fused App. `threadify job init [name] --provider fused` scaffolds a job and generates both `.threadify/types/fused-operations.d.ts` and `.threadify/types/job-events.d.ts` (omit the name to refresh types only).

```ts
import { job } from "@threadify/jobs";

export default job("open_incident", {
  description: "Open a Jira issue and attach its key to the thread",
  async run(ctx) {
    await ctx.step(
      "incident_opened",
      async () => {
        const res = await ctx.fused(
          "createIssue",
          { project: "OPS", summary: `Workspace ${String(ctx.input.workspaceId)} failed to provision` },
          { selector: { endUserRef: String(ctx.input.accountId), authType: "oauth" } },
        );
        if (!res.ok) throw new Error(`createIssue failed (${res.status})`);
        return { issueKey: String((res.data as { key?: string })?.key ?? "") };
      },
      // A later inbound event job can rejoin this thread with ctx.findThread({ ref: "jira_issue", value: ... }).
      { refs: (res) => ({ jira_issue: res.issueKey }) },
    );
  },
});
```

- Returns `{ ok, status, data }` and sends a stable `Idempotency-Key` per run and step.
- Options: `selector` (`endUserRef`, `authType`, `authName`, `resourceId`, `environment`), `bucketId`, `pagination` (`{ maxPages }`), `timeoutMs`, `idempotencyKey`, and `targets` / `selectors` / `targetPagination` for Unified Operations.

## Outbound calls via Nango (`ctx.nango`)

`threadify job init <name> --provider nango` scaffolds a job. Returns `{ ok, status, data }`, as `ctx.fused` does.

```ts
const res = await ctx.nango("send-message", { channel: "#on-call", text, dedupKey }, { providerConfigKey: "slack", connectionId });
```

- Throw `NonRetryableError` when `connectionId` is missing.
- Nango gets no automatic idempotency key. A crash after the call but before the step is saved can repeat it, so put a deduplication key in the input of any write.
- The default timeout is 20 seconds and the maximum is 60.

## Direct outbound HTTP (`ctx.http`)

- Use `ctx.connectors(...)` for authenticated SaaS/external APIs (credentials stay encrypted in Engine Settings) and `ctx.http(...)` for allowlisted internal VPC or webhook endpoints.
- Send an `Idempotency-Key` built from a business ID where the target supports one, never a random one.

## Code and Docs handles (`ctx.repo` and `ctx.doc`)

Create reusable, allowlisted handles once in a hosted job and share them across bound reads, `ctx.decide`, and `ctx.agent.context(...)`:

- `const repo = ctx.repo("acme/payments", { provider?, branch?, paths?, load? })` — call bound read methods (`repo.readFile(path)`, `repo.diff()`, `repo.search(q)`, `repo.commits()`, `repo.tree(path?)`, `repo.branches()`, `repo.call(action, input?)`) inside `ctx.step(...)`, or pass `repo` to `ctx.decide({ context: [repo] })` and `ctx.agent.context(repo)`.
- `const doc = ctx.doc("notion:space-ops", { provider?, spaceName?, pageId?, pageIds?, load? })` — call bound read methods (`doc.read(pageId?)`, `doc.pages()`, `doc.search(q)`, `doc.revisions(pageId?)`, `doc.call(action, input?)`) inside `ctx.step(...)`, or pass `doc` to `ctx.decide({ context: [doc] })` and `ctx.agent.context(doc)`.
- Raw `ctx.code(action, input)` and `ctx.docs(action, input)` inside `ctx.step(...)` remain available for write actions (e.g. `create_pull_request`, `create_or_update_doc`).

## Inbound provider events (`@threadify/jobs`)

External provider webhooks feed directly into live hosted jobs declaring `on: [...]`:

- **Fused** streams subscribed `<service>.<event>` deliveries over gRPC or signed HTTP (`POST /v1/webhooks/fused/<team-slug>`), with typed `JobEvents` generated into `.threadify/types/job-events.d.ts` from the App's OpenAPI webhooks.
- **Nango** needs its webhook signing key saved in Threadify, and `/v1/webhooks/nango/<team-slug>` added to its **Webhook URLs**. Threadify verifies `X-Nango-Hmac-Sha256` and dispatches `nango.auth`, `nango.sync`, `nango.async_action`, and `nango.forward` directly to subscribed jobs. `ctx.input.payload` holds `providerConfigKey`, `connectionId` and, for forwarded events, the provider's `payload`.
- **Code & Docs connectors** deliver `code.push`, `code.pr_opened`, `code.pr_merged`, `docs.page_updated`, and `docs.page_created`. Append `:<target>` to trigger only on a specific repo/branch or doc space/page (e.g. `"code.push:acme/payments:main"` or `"docs.page_updated:notion:ops:runbook-1"`). Incoming `code.push` and `docs.page_updated` webhooks also refresh team-scoped cached `rulebook_source_snapshots` backing synchronous `repo(...)`/`doc(...)` handles in rulebooks.
- **Internal Engine events** deliver `rule.violated`, `step.failed`, `thread.completed`, `thread.timeout`, `job.completed`, and `job.recovery_exhausted` (also scopeable with `:<rulebook>`, `:<rulebook>:<step>`, or `:<job_name>`).

```sh
threadify job init okta-sso --on okta.user.activated    # scaffold inbound job & refresh event types
threadify job test threadify/jobs/okta-sso.job.ts --event okta.user.activated --input '{"payload":{"userId":"u_1"}}'
threadify job sync threadify/jobs/okta-sso.job.ts      # draft; add --publish only when asked
```

## Test jobs

Dry runs simulate every outbound call. Supply responses with `--mock-fused` or `--mock-http` (or `test_job_draft` with `mockFused`/`mockHttp`/`mockNango`/`mockDecisions`); use `--live-fused` or `--live-http` only when the user asks for live calls.

```sh
threadify job test threadify/jobs/open_incident.job.ts --input '{"workspaceId":"ws_1","accountId":"acct_1"}' \
  --mock-fused '{"createIssue":{"status":200,"data":{"key":"OPS-42"}}}'
```

Inspect existing jobs with `jobs`, check Fused operations and events with `fused_operations`, and inspect end-to-end wiring with `get_flow_graph`. Manage hosted jobs under **Jobs** (`/u/jobs`).

Never claim a job was tested, synced or published without a command or tool result that confirms it.
