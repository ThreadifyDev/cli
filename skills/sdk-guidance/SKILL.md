---
name: sdk-guidance
description: Instrument an app or service with Threadify across JavaScript/TypeScript, browser, Python, or Go. Choose conn.step vs conn.thread, load capability recipes (connect, record steps, gates and waits, threads and refs, triggered steps, browser), and search generated SDK type stubs on demand.
---

# Instrument an application with Threadify

Instrument JavaScript/TypeScript, browser, Python, or Go applications directly with the official Threadify SDKs using one shared connection and scoped steps.

## Default decision rule

Share **one connection** for the process lifetime (connect once at startup or lazily in one tiny helper; close on shutdown). Then wrap each critical business action using the first case that fits:

1. **Default — independent handler, route, agent tool, or worker (`conn.step`):** When each invocation runs one action with a business key (`order:123`) or existing Threadify ID (`{ threadId }` / `{"thread_id": id}` / `StepByID`), call `conn.step` directly. **Separate handlers calling `conn.step("order:123", ...)` automatically share the same thread** with creation defaults (`label`, `refs`, `tags`) applied once and zero upfront `conn.thread` lookup.
2. **Multi-step call stack, gate, or lifecycle (`conn.thread` + `thread.step`):** Call `conn.thread(key, options)` only when **one call stack** runs multiple steps in sequence on a shared handle, or when you need `can` (permission gate), `waitFor`/`wait_for`, `addRefs`/`add_refs`, `attachRulebook`/`attach_rulebook`, or `complete`/`close`/`cancel`.

## Capability guides & SDK type stubs

Load only the capability guide(s) you need — each covers **JavaScript/TypeScript**, **Python**, and **Go** side by side:

- [Connect and install](references/connect.md) — package managers, shared connection, async pitfall, shutdown
- [Record steps](references/record-steps.md) — `conn.step` vs `conn.thread` + `thread.step`, context, outcomes, sub-steps, idempotency
- [Gates and waits](references/gates-and-waits.md) — pre-action `can` gates, synchronous `waitFor`/`wait_for` validation, cross-step waits
- [Threads, refs, and lifecycle](references/threads-and-refs.md) — thread options, `addRefs`, joining/inviting across teams, `complete`/`close`/`cancel`
- [Trigger-only steps](references/triggered-steps.md) — rule-triggered service functions registered on `connect`
- [Browser instrumentation](references/browser.md) — `@threadify/sdk/browser`, short-lived grants, `autoCapture` (JS/TS only)

For exact option fields or methods not shown in the capability recipes (subscriptions, archived reads, entity profile reads `getProfile`/`getProfileSection`/`listProfileEntities`, `StepRetryOptions`, invite tokens), search or read the generated public SDK type stub for the target language:

- [TypeScript SDK types](references/types-typescript.d.ts)
- [Python SDK types](references/types-python.pyi)
- [Go SDK types](references/types-go.txt)

## Install, framework conventions, and version checks

1. **Check the repo first:** Inspect `package.json`, `pyproject.toml`, `requirements.txt`, `go.mod`, and lockfiles. If the official SDK is missing, install it with the repo's package manager (see [Connect and install](references/connect.md)). If you have an approval-gated command runner (`repo_run_command`), offer to run the install command and then run the repo's build/test/import check after applying edits.
2. **Check the installed SDK version in both directions:** Each bundled SDK type stub shows the Engine's SDK version in its header.
   - **Installed SDK is older than the stub:** say so and ask whether to upgrade before proposing code the project cannot run.
   - **Installed SDK is newer than the stub:** treat the installed package's own types as authoritative—inspect `node_modules/@threadify/sdk/index.d.ts`, `go doc github.com/ThreadifyDev/go-sdk`, or the installed Python `threadify` module (`inspect` / `pydoc`), and check live docs (`lookup_docs` when available)—rather than relying on the older bundled stub.
3. **Follow the repository's own framework conventions:** Before placing a new helper module or wiring imports in an unfamiliar framework, read local `README`/`_README` files, in-repo skills (`AGENTS.md`, `CLAUDE.md`, `.agents/skills/`, `.claude/skills/`, `@skills/`), or any doc URL the user provided. Verify any existing local helper you mirror is actually defined in the repo—flag missing imports instead of assuming a runtime injects them.
4. **Clarify broad requests once:** When asked broadly to "add Threadify" without specifying direct SDK vs. `threadify-otel` or which actions/tools to cover, ask one concise clarifying question before editing files.

## Core rules

- **Use the SDK directly — do not wrap or rebuild it.** Never invent a `ThreadifyClient`, `ThreadifyService`, `WorkflowTracker`, or custom `recordStep()` abstraction. At most keep one tiny connection helper module. Call `conn.step`, `conn.thread`, `thread.step`, `thread.can`, and `thread.complete` directly so return values and exceptions stay intact. In Go, whenever the wrapped call returns a value, use `threadify.RunStep(ctx, thread, name, fn)` or `threadify.RunStepAs(ctx, conn.Step(...), fn)` so the typed `(T, error)` result is returned directly—never write a custom wrapper or rely on mutating an outer variable inside `.Run(...)` (where `:=` shadowing silently leaves zero values).
- **Keep keys, refs, and context distinct:**
  - **Thread key** (`order:123`): identifies one run (team-scoped; use a signed invite token across teams).
  - **Refs** (`refs` / `addRefs`, string values only): links threads to entity IDs for lookup and entity profiles.
  - **Context** (`addContext` / `add_context`): facts and inputs rules evaluate. Keep raw secrets out of context and refs; when a rule must inspect sensitive/PII context fields, mark them private (`ctx.addContext(data, true)` in JS, `step.AddPrivateContext(data)` / `step.AddContext(data, true)` in Go, `ctx.add_context(data, private=True)` in Python, or `privateKeys` on triggered-step checkpoints) so they are vaulted as `$tok:v1:` tokens before storage.
- **Outcomes & retries:** normal returns default to `success` (including `false`/`False`); escaping exceptions and Go errors/panics report `error` automatically; call `ctx.failed(reason)` for business rejections. Use a stable idempotency key to deduplicate reports—never repeat a side effect just because reporting failed.
- **Match instrumentation to every rulebook trigger and lifecycle:**
  - If the rulebook uses a `before: "step"` gate (`deny`), passive `conn.step` / `conn.Step` alone will **not** evaluate it (leaving `before` rules unexercised and backtests incomplete). Always call `thread.can("step")` / `thread.Can(ctx, "step")` before executing the gated action—or, if the codebase only reports passively without pre-flight gating, check ordering on `on: "step"` with `violate(...)` instead.
  - If the rulebook has `$thread.completed` or `maxDuration` completion rules, call `thread.complete()` / `thread.Complete(ctx)` (or `close` / `cancel`) **after** the terminal `thread.step` / `RunStep` returns—never inside a step callback (ended threads reject the enclosing step report and evaluate `$thread.completed` before the step lands).
  - For a lazy process-lifetime Go connection (`sync.Once`), pass `context.Background()` into `threadify.Connect(...)` rather than a request-scoped `ctx`.
  - Ensure every context field referenced by a rulebook (such as `approved_by`, `amount`, `topic`, etc.) is actually passed via `addContext` / `AddContext` on the instrumented step—or explicitly flag if the host struct does not yet expose that field.
- **Environment & OTel:** read `THREADIFY_ENGINE_URL` and `THREADIFY_API_KEY` from environment variables (keep service keys server-side). For existing OpenTelemetry spans, load `otel-guidance` and use `threadify-otel`; never report the same operation through both the bridge and SDK.

## Verify instrumentation

1. **Re-read your diff and every file's imports** before finishing or proposing edits: verify every edited file explicitly imports the Threadify SDK package it references (e.g., `"github.com/ThreadifyDev/go-sdk"` in **every** Go file referencing `threadify.ThreadOptions`, `*threadify.StepContext`, or `threadify.RunStep`—not only the helper file!), and verify every wrapped call still returns the same values, IDs, and errors as before (check for shadowed variables, dropped return values, or swallowed errors).
2. **Run the repository's tests**, not just a build (`go test ./...`, `pytest`, `npm test`, etc.)—a passing build does not prove behavior. If the repository has no tests, run the build/typecheck and report **"builds, not tested"** rather than claiming the change is tested.
3. **Verify live runs** with two different keys. Use `threadify threads list --limit 10` and `threadify threads get --id <THREAD_ID>` (or `threads` search / `threads(id=...)`) to confirm each run has its own thread, related actions land on the same thread, each action reports once with the expected status, and context/refs hold no secrets.
