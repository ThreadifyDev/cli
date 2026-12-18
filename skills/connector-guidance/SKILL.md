---
name: connector-guidance
description: Connect external systems via Fused, Nango, or direct HTTP in Threadify — covering both outbound calls from hosted jobs (ctx.fused, ctx.nango, ctx.http, ctx.secret) and connector-backed inbound webhooks (@threadify/webhooks) that route external events onto threads.
---

# Connector guidance

Connect external systems via Fused, Nango, or direct HTTP — covering outbound connector calls from hosted jobs and connector-backed inbound webhooks.

Threadify's **Connectors** (`/u/connectors`) handle both sides of external system integration: **outbound** calls from hosted `@threadify/jobs` and **inbound** provider webhooks routed through `@threadify/webhooks`. Credentials stay encrypted at rest on the Engine and are never exposed to job or webhook JavaScript.

## Choose the right connector pattern

| Need | Use | Where it runs |
| --- | --- | --- |
| Call an operation on a connected Fused App | `ctx.fused` in `@threadify/jobs` | Hosted job (inside `ctx.step`) |
| Call a Nango action / tool on a connected integration | `ctx.nango` in `@threadify/jobs` | Hosted job (inside `ctx.step`) |
| Call an arbitrary HTTP endpoint or custom webhook URL | `ctx.http` + `ctx.secret` in `@threadify/jobs` | Hosted job (inside `ctx.step`) |
| Turn external provider events (Fused or Nango) into thread steps | `@threadify/webhooks` (`threadify/webhooks/*.webhook.ts`) | Engine webhook sandbox |

Core boundaries:
- **Outbound calls always go inside `ctx.step(...)`** so retries replay checkpointed results instead of repeating external side effects. Load `job-design` for rulebook wiring (`triggerStep`, `$job.completed`/`$job.failed`) and retry/idempotency design.
- **Hosted jobs run in Threadify's sandbox and cannot reach private databases or internal networks.** For corrective work that needs your service's own code, database, or private network, use a **trigger-only SDK step** (`job-design` + `sdk-guidance`), not a hosted job.
- **Inbound webhooks never trigger jobs directly.** They map provider deliveries onto thread steps; `@threadify/rules` evaluates those steps and decides whether to violate, close, or call `ctx.triggerStep(...)`.
- For OpenTelemetry trace ingestion, load `otel-guidance` instead.

## Outbound calls via Fused (`ctx.fused`)

Connect a Fused Engine App per team on **Connectors → Providers → Fused** (`/u/connectors/providers/fused`) using **Fused OAuth** (PKCE, recommended) or an **App ID + execution token**.

Run `threadify job init [name] --provider fused` to scaffold a Fused job and generate `.threadify/types/fused-operations.d.ts` from the connected App's cached OpenAPI 3.1 spec (omit `<name>` to refresh types in place).

```ts
import { job } from "@threadify/jobs";

export default job("open_incident", {
  description: "Open a Jira issue via Fused and attach its key to the thread",
  async run(ctx) {
    await ctx.step(
      "incident_opened",
      async () => {
        const res = await ctx.fused(
          "createIssue",
          {
            project: "OPS",
            summary: `Workspace ${String(ctx.input.workspaceId)} failed to provision`,
          },
          {
            selector: { endUserRef: String(ctx.input.accountId), authType: "oauth" },
          },
        );
        if (!res.ok) throw new Error(`Fused createIssue failed (${res.status})`);
        return { issueKey: String((res.data as { key?: string })?.key ?? "") };
      },
      { refs: (res) => ({ jira_issue: res.issueKey }) },
    );
  },
});
```

- `ctx.fused(operation, input?, options?)` returns `{ ok, status, data }` and sends a deterministic per-run, per-step `Idempotency-Key` by default.
- Supported `options`: `selector` (`endUserRef`, `authType`, `authName`, `resourceId`, `environment`), `bucketId`, `pagination` (`{ maxPages }`), `targets` / `selectors` / `targetPagination` (for Fused Unified Operations), `timeoutMs`, and `idempotencyKey`.
- Test locally with mocked responses by default:

```sh
threadify job test threadify/jobs/open_incident.job.ts \
  --input '{"workspaceId":"ws_1","accountId":"acct_1"}' \
  --mock-fused '{"createIssue":{"status":200,"data":{"key":"OPS-42"}}}'
```

Pass `--live-fused` only when the user explicitly asks to make live Fused calls.

## Outbound calls via Nango (`ctx.nango`)

Connect a Nango environment per team on **Connectors → Providers → Nango** (`/u/connectors/providers/nango`) with:
- **Base URL:** `https://api.nango.dev` or your self-hosted Nango URL.
- **Environment API secret key:** needs `environment:integrations:list` (connection test) and `environment:tools:call` (job actions).
- **Webhook signing key:** required only when enabling Nango inbound webhooks.

Scaffold a starter job with `threadify job init <name> --provider nango`. Call `ctx.nango(action, input, { providerConfigKey, connectionId, timeoutMs? })` inside `ctx.step(...)`:

```ts
import { job, NonRetryableError } from "@threadify/jobs";

export default job("alert_on_call", {
  async run(ctx) {
    const connectionId = String(ctx.input.connectionId ?? "");
    if (!connectionId) throw new NonRetryableError("Missing connectionId");

    await ctx.step("on_call_alerted", async () => {
      const res = await ctx.nango(
        "send-message",
        {
          channel: "#on-call",
          text: `Workspace ${String(ctx.input.workspaceId)} needs attention`,
          dedupKey: `alert-${String(ctx.input.workspaceId)}`,
        },
        { providerConfigKey: "slack", connectionId },
      );
      if (!res.ok) throw new Error(`Nango action failed (${res.status})`);
      return res.data;
    });
  },
});
```

- Responses return `{ ok, status, data }`. Calls have a 20-second default timeout, a 60-second cap, respect the job deadline, and refuse HTTP redirects.
- **Idempotency caveat:** finished steps replay without re-calling Nango, but a crash after the remote action succeeds and before the step checkpoints can repeat the call. Include an application-level deduplication key in action input for non-idempotent writes.
- `threadify job test` simulates `ctx.nango` calls by default. For custom mocks or live Nango test runs, `POST /v1/jobs/test` accepts `mockNango` (keyed by `integration/action` or action name) or `liveNango: true`.

## Direct outbound HTTP (`ctx.http` and `ctx.secret`)

When calling an endpoint or outgoing webhook URL that is not backed by Fused or Nango, use `ctx.http(url, options?)` inside `ctx.step(...)` and read team-scoped secrets with `ctx.secret("NAME")`.

- Only `http://` and `https://` URLs allowed by the team's egress policy can be called.
- Pass a business-keyed `Idempotency-Key` header when the target supports it (never generate a random key inside the job).
- Dry runs simulate HTTP calls by default; supply `--mock-http '<json>'` for custom mock responses and use `--live-http` only when the user explicitly requests live calls.

## Inbound connector webhooks (`@threadify/webhooks`)

Inbound provider webhooks in Threadify are connector-powered (delivered via Fused or Nango, not unauthenticated raw endpoints). Small, synchronous TypeScript handlers under `threadify/webhooks/*.webhook.ts` translate delivered events into structured thread steps.

### Fused and Nango inbound delivery

- **Fused:** streams subscribed `<service>.<event>` events (via gRPC `SubscribeWebhooks` or signed HTTP ingress using the one-time signing secret on `/u/connectors/providers/fused`). OpenAPI 3.1 `webhooks` schemas automatically populate typed `event.body` interfaces.
- **Nango:** enable inbound webhooks and save the signing key on `/u/connectors/providers/nango`, then add `/v1/webhooks/nango/<team-slug>` to Nango's **Webhook URLs**. Threadify verifies `X-Nango-Hmac-Sha256` (rejecting unsigned or `unverified` deliveries), deduplicates identical signed bodies per team for 5 minutes, and enforces a 4 MiB / 18s limit. The shared catalog exposes `nango.auth`, `nango.sync`, `nango.forward`, and `nango.async_action` (`event.body` holds `providerConfigKey`, `connectionId`, and the forwarded provider event under `payload`).

### Authoring and thread resolution

- `on` must list one or more exact `<service>.<event>` paths (wildcards like `*` are rejected; filtering is server-side).
- `handle(event)` must always return `{ thread?, step, status, context, refs? }` — returning `null` or `undefined` throws.
- Return shaped `context` fields only (never dump raw payloads onto the ledger). Reserved ref prefixes (`threadify.` and `linkedThread:`) are rejected in `refs`.
- Attaching a ref in an outbound job (`refs: (res) => ({ jira_issue: res.issueKey })`) lets a later inbound webhook rejoin the exact same thread via `{ ref: "jira_issue", value: ... }`.

```ts
import { webhook } from "@threadify/webhooks";

export default webhook("nango-hubspot", {
  description: "Record HubSpot CRM updates from Nango onto the account thread",
  on: ["nango.forward"],
  handle(event) {
    const payload = event.body.payload as Record<string, unknown>;
    return {
      thread: { ref: "crm_account_id", value: String(payload.objectId ?? "") },
      step: "crm_account_updated",
      status: "success",
      context: {
        integration: event.body.providerConfigKey,
        connectionId: event.body.connectionId ?? "",
      },
    };
  },
});
```

Thread resolution returned in `handle(event)`:

| `thread` shape | Behavior |
| --- | --- |
| `{ ref: "workspace_id", value: "acme", rulebook?, label? }` | Joins the latest **active** thread in the team matching `ref == value`, or starts a new thread (governed by `rulebook` if given). |
| `{ key: "workspace:acme", rulebook?, label? }` | Joins or starts by `threadify.thread_key` (matches SDK `thread(key)` and OTel correlation). |
| Omitted (or empty `value`) | Starts a new thread per delivery. |

### Test, sync, and pause webhook handlers

```sh
threadify webhook init okta-sso                         # Scaffolds handler & refreshes .threadify/webhooks.d.ts + webhook-events.d.ts
threadify webhook test threadify/webhooks/okta-sso.webhook.ts \
  --event okta.user.activated \
  --payload '{"id":"00u1","profile":{"workspaceId":"acme"}}'
threadify webhook diff threadify/webhooks/okta-sso.webhook.ts
threadify webhook sync threadify/webhooks/okta-sso.webhook.ts    # Uploads Draft (add --publish only when asked)
threadify webhook publish okta-sso --version 1
threadify webhook pull [name]
threadify webhook list [--team <slug>]
```

- `threadify webhook test` runs `handle(event)` in the Engine sandbox with a **read-only active-thread lookup**, showing whether the payload would join an existing thread or start a new one without mutating state.
- View all synced handlers and pause or resume any live handler in one click without redeploying on **Connectors → Inbound webhooks** (`/u/connectors/webhooks`).
- Never claim a connector job or webhook was tested, synced, or published without a confirming command or tool result.
