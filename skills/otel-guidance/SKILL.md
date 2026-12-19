---
name: otel-guidance
description: "Configure and operate Threadify's standalone OpenTelemetry bridge (threadify-otel) and its install command: install, connect OTLP/gRPC or OTLP/HTTP traces and OpenTelemetry Collector, author threadify-otel.toml and per-service threadify/otel/*.toml capture/stripping/ref policies, mark spans with threadify.* attributes, and pair OTel steps with @threadify/rules rulebooks."
---

# Threadify OpenTelemetry bridge (`threadify-otel`)

`threadify-otel` is a separate binary that runs next to your services or behind an OpenTelemetry Collector. It drops every span you haven't selected, strips sensitive attributes locally, and forwards the rest to the Engine as steps. The Engine itself has no OTLP endpoint, so never invent one such as `POST /v1/traces`.

Load [references/attributes.md](references/attributes.md) for the `threadify.*` attributes, thread correlation and completion rules, and code for marking spans.

## Important invariants

- **Spans arrive after the work is done, so they can't block it.** To stop an action, call `can()` or `waitFor()` from an SDK first, then put the returned ID on the span as `threadify.invocation_id`.
- **Report each operation once,** through the bridge or an SDK, never both. To leave one tool to the SDK under a wildcard row, add it to `exclude`.
- **Context values arrive as strings.** Rules must convert them: `Number(...)`, `v === true || v === "true"`.
- **Never commit `api_key` to TOML,** and never ask for or print a key. It only needs `thread.write`.

## Repository workflow

1. Look for existing tracers, spans, Collector YAML, `threadify-otel.toml` and `threadify/otel/*.toml`.
2. Draft the TOML from real operation names. Once spans are flowing, `threadify-otel operations` lists what it has seen.
3. Run `threadify-otel validate`. Add `threadify.*` attributes in code only where TOML can't select or name the step.
4. If the user wants rules, load `rulebook-design` and use the exact step names, refs and context keys this setup emits.

## Commands

```sh
threadify otel install              # the only `threadify` subcommand; installs the binary
threadify-otel init [SERVICE]       # starter threadify-otel.toml, or threadify/otel/<service>.toml
threadify-otel validate [--json]    # check the config offline
threadify-otel test                 # check the Engine URL and key
threadify-otel start                # receive traces
threadify-otel operations [--json]  # operations seen, whether captured, and attribute names (never values)
threadify-otel status               # health, Engine connection, span counts
```

- `--config` takes a file or directory. The default is `threadify-otel.toml`, then `threadify/otel/`.
- Config edits reload within about 2 seconds. Restart only for `[listen]` or credential changes.
- Credentials, highest first: flags (`--api-url`, `--key`), environment (`THREADIFY_API_URL`, `THREADIFY_ENGINE_URL`, `THREADIFY_API_KEY`), TOML, then `threadify login`.

## Connect apps or a Collector

| Listener | Address | App environment |
| --- | --- | --- |
| OTLP/gRPC | `:4317` | `OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4317`, `OTEL_EXPORTER_OTLP_PROTOCOL=grpc` |
| OTLP/HTTP (protobuf only) | `:4318/v1/traces` | `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=http://127.0.0.1:4318/v1/traces`, `OTEL_EXPORTER_OTLP_TRACES_PROTOCOL=http/protobuf` |
| Admin (local only) | `127.0.0.1:4319` | |

From a Collector, add this exporter to the traces pipeline:

```yaml
exporters:
  otlp/threadify:
    endpoint: 127.0.0.1:4317
    tls: { insecure: true }
```

## `threadify-otel.toml`

TOML only. Put top-level keys before the first `[table]`, and quote dotted keys under `[refs]`.

```toml
service = "payments"                  # every row inherits it; leave out when one bridge serves several services
# include = ["threadify/otel/*.toml"] # one file per service

use_workflow_run_id = true            # default: fall back to workflow.run_id as the thread key
thread_key_attributes = ["order.id", "app.order_id"]  # first non-empty wins
thread_key_name = "order"             # gives "order:<value>" whichever attribute matched

strip_attributes = ["http.request.header.authorization", "http.request.header.cookie", "user.email", "db.statement"]
exclude = ["GET /health*", "execute_tool payment_status", "regex:^internal\\."]

[listen]                              # optional; these are the defaults
grpc = ":4317"
http = ":4318"
admin = "127.0.0.1:4319"

[refs]                                # span attribute -> thread ref
"customer.id" = "customer_id"

[[rows]]
operation = "POST /refunds"
ticked = true
step_name = "issue_refund"
thread_key_attribute = "order.id"     # overrides thread_key_attributes; order.id = 123 -> "order:123"
rulebook = "refund_review"

[[rows]]
operation = "execute_tool *"
ticked = true
step_name = "tool_call"
rulebook = "refund_review"
```

- **`operation`** is the span name, or `METHOD /route` with IDs collapsed to `:id`. Use an exact name, one trailing `*`, or `regex:<expr>`.
- **`service`** matches `threadify.service`, then `service.name`, then the scope name.
- **Several services:** leave `service` out of the root file and give each one `threadify/otel/<service>.toml` with its own `service`. Its `thread_key_attributes`, `thread_key_name`, `strip_attributes`, `exclude`, `[refs]` and `[[rows]]` apply to that service only, on top of the root defaults. Everything else belongs in the root file.

### Which spans are captured

The first match decides:

1. An exact `[[rows]]` entry: `ticked = true` captures, `false` drops.
2. `exclude` drops, even when a wildcard row or a code marker matches.
3. A wildcard or regex row, in file order.
4. A `threadify.*` marker on the span (see the reference).
5. Everything else is dropped.

Older configs may have `[advanced]` `include` / `exclude`. They still work, but use `exclude` and `[[rows]]` in new ones.
