---
name: connector-guidance
description: Connect external systems via unified connectors (Fused or Nango) or internal HTTP in Threadify — covering outbound calls from hosted jobs (ctx.connectors, ctx.fused, ctx.nango, ctx.http) and connector-backed inbound webhooks (@threadify/webhooks) that route external events onto threads.
---

# Connector guidance

| Need | Use |
| --- | --- |
| Call an authenticated external operation (auto-routed to Fused or Nango) | `ctx.connectors` in a hosted job |
| Call Fused- or Nango-specific provider options directly | `ctx.connectors.fused` / `ctx.fused` or `ctx.connectors.nango` / `ctx.nango` |
| Call an allowlisted internal VPC / HTTP endpoint | `ctx.http` in a hosted job |
| Turn provider events from Fused or Nango into thread steps | `@threadify/webhooks` handler |

- **Outbound calls go inside `ctx.step(...)`**, so retries replay the saved result instead of repeating the call. Load `job-design` for rulebook wiring, retries and idempotency.
- **Hosted jobs can't reach private databases or networks.** Use a trigger-only SDK step for that (`job-design` + `sdk-guidance`).
- **Webhooks never trigger jobs directly.** They record steps; rules decide whether to call `ctx.triggerStep(...)`.
- Teams connect providers on `/u/connectors/providers/fused` and `/u/connectors/providers/nango`. Credentials never reach job or webhook code.
- For OpenTelemetry, load `otel-guidance`.

## Outbound calls via Fused (`ctx.fused`)

`ctx.fused(operation, input?, options?)` calls an operation on the team's Fused App. `threadify job init [name] --provider fused` scaffolds a job and generates operation types (omit the name to refresh types only).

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
      // A later webhook can rejoin this thread with { ref: "jira_issue", value: ... }.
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

## Test jobs

Dry runs simulate every outbound call. Supply responses with `--mock-fused` or `--mock-http`; use `--live-fused` or `--live-http` only when the user asks for live calls. For Nango, `POST /v1/jobs/test` accepts `mockNango` or `liveNango: true`.

```sh
threadify job test threadify/jobs/open_incident.job.ts --input '{"workspaceId":"ws_1","accountId":"acct_1"}' \
  --mock-fused '{"createIssue":{"status":200,"data":{"key":"OPS-42"}}}'
```

## Inbound connector webhooks (`@threadify/webhooks`)

Handlers are small, synchronous files under `threadify/webhooks/*.webhook.ts`.

### Fused and Nango inbound delivery

- **Fused** streams subscribed events over gRPC or signed HTTP, with typed `event.body` from the App's OpenAPI webhooks.
- **Nango** needs its webhook signing key saved in Threadify, and `/v1/webhooks/nango/<team-slug>` added to its **Webhook URLs**. Threadify verifies `X-Nango-Hmac-Sha256`. `event.body` holds `providerConfigKey`, `connectionId` and, for forwarded events, the provider's `payload`.

### Authoring and thread resolution

```ts
import { webhook } from "@threadify/webhooks";

export default webhook("nango-hubspot", {
  description: "Record HubSpot updates on the account's thread",
  on: ["nango.forward"],
  handle(event) {
    const payload = event.body.payload as Record<string, unknown>;
    if (event.body.providerConfigKey !== "hubspot") return { skip: "not a HubSpot event" };
    if (!payload.objectId) return { skip: "no objectId" };
    return {
      thread: { ref: "crm_account_id", value: String(payload.objectId), rulebook: "account-sync" },
      step: "crm_account_updated",
      context: { connectionId: event.body.connectionId ?? "" },
    };
  },
});
```

- **`on`:** exact `<service>.<event>` names, no wildcards. Nango sends `nango.auth`, `nango.sync`, `nango.async_action`, and `nango.forward` for every integration's forwarded events.
- **Return a step, or `{ skip: "why" }`** for an event that isn't relevant. A skip is logged and not retried. Returning nothing, or throwing, fails the delivery.
- **Missing ID:** an empty `thread.value` throws. Ask the user whether to skip the event or record a `failed` step on its own thread.
- **Rulebook:** find where the code opens this thread and name the same `rulebook`, even if the dry run joins an existing thread. If the event arrives first without one, no rules check the thread, and code opening the same key with a rulebook is refused.
- **`context`:** chosen fields only, never the raw payload. Refs can't start with `threadify.` or `linkedThread:`.

| `thread` | Joins | Otherwise |
| --- | --- | --- |
| `{ ref, value, rulebook?, label? }` | Latest active thread with that ref | Starts a thread |
| `{ key, rulebook?, label? }` | Active thread with that key, as SDK `thread(key)` uses | Starts a thread |
| No `ref` or `key` | Never | Starts a thread per event |

### Test, sync, and pause webhook handlers

Inspect existing `@threadify/webhooks` handlers with `webhooks` (omit `name` to list, pass `name` to read source), check end-to-end input-to-step wiring with `get_flow_graph`, and dry-run candidate TypeScript handlers with `test_webhook_draft` (stateless, read-only thread resolution) before syncing via the CLI:

```sh
threadify webhook init okta-sso    # scaffold, and refresh event types
threadify webhook test threadify/webhooks/okta-sso.webhook.ts --event okta.user.activated --payload @sample.json
threadify webhook sync threadify/webhooks/okta-sso.webhook.ts    # draft; add --publish only when asked
```

`webhook test` changes nothing and shows which thread the event would join. "No rulebook" there describes the matched thread, not a failed match. Resolve any `Warning` before finishing. Live handlers can be paused on `/u/connectors/webhooks`.

Never claim a job or webhook was tested, synced or published without a command or tool result that confirms it.
