# Span attributes and threads

The bridge reads these attributes from the span first, then the resource. Every other attribute that isn't in `strip_attributes` becomes `step.context`.

## `threadify.*` span attributes

| Attribute | Purpose |
| --- | --- |
| `threadify.step_name` ● | Step name, unless a row sets one |
| `threadify.thread_key` ● ◆ | Your key for the run, up to 1024 bytes. The same key as SDK `thread(key)` |
| `threadify.thread_id` ● ◆ | An existing thread in your own team |
| `threadify.thread_token` ● ◆ | Signed invitation to join another team's thread |
| `threadify.rulebook` ● | `name` or `name:version`, used when the thread starts. Overrides the row |
| `threadify.ref.<key>` | Thread ref. Overrides `[refs]` |
| `threadify.context.<key>` | Step context. Overrides a plain attribute of the same name, and is still subject to `strip_attributes` |
| `threadify.label` | Thread label. Defaults to the operation name |
| `threadify.tags` | String or string array |
| `threadify.service` | Overrides `service.name` |
| `threadify.role` | Role reporting the step. Defaults to `owner` |
| `threadify.invocation_id` | Links the span to an earlier SDK `can()` |
| `threadify.run.complete` | `true` on the last span completes the thread. Span only |

● On a span, this marks it for capture without a row. ◆ On the resource, it marks every span. An exact row with `ticked = false`, or `exclude`, still drops a marked span.

## How spans map

| OpenTelemetry | Threadify |
| --- | --- |
| Span | Step |
| Span event | Sub-step, `failed` for `exception` and `success` otherwise |
| Status `OK` or unset | `success` |
| Status `ERROR` | `error`, with the message in `step.context.error` |

## Thread correlation precedence

The first match wins:

1. `threadify.thread_token`
2. `threadify.thread_id`
3. `threadify.thread_key`
4. `workflow.run_id`, as `workflow:<id>`, unless `use_workflow_run_id = false`
5. The matching row's `thread_key_attribute`
6. The service's `thread_key_attributes`, then the root file's
7. A key already found on another span in the same trace, remembered for 10 minutes. Unticked parent spans count, so a parent can supply the key for its children
8. The `X-Threadify-Thread-Key` header, only with `use_thread_key_header = true`. Turn it on only when each export request carries a single run, because exporters batch traces together
9. The trace ID

## Thread completion rules

- `threadify.run.complete: true` always completes the thread.
- A thread keyed only by trace ID, with no rulebook, completes when its root span arrives.
- Any other thread stays open until that attribute, its rulebook or `maxDuration` ends it.

## Marking spans in code

```ts
span.setAttributes({
  "threadify.step_name": "workspace_provisioned",
  "threadify.thread_key": `workspace:${workspaceId}`,
  "threadify.rulebook": "customer_onboarding",
  "threadify.ref.crm_account_id": crmAccountId,
  "threadify.context.seats": 40,
});
```

Python takes the same keys in `span.set_attributes({...})`. Go uses typed attributes:

```go
span.SetAttributes(
	attribute.String("threadify.step_name", "workspace_provisioned"),
	attribute.String("threadify.thread_key", "workspace:"+workspaceID),
	attribute.Int("threadify.context.seats", 40),
)
```
