---
name: cli-guidance
description: Install, authenticate, and run the Threadify CLI (threadify) to manage rulebooks, entity profiles, hosted jobs (code, scheduled, event-triggered, and ctx.agent), teams, threads, and the standalone OpenTelemetry bridge (threadify-otel).
---

# Threadify CLI guidance

Use the `threadify` CLI to manage Engine resources, backtest and sync TypeScript definitions, and operate `threadify-otel` from a terminal.

## Before you start

- Run `threadify --version`. If the CLI is missing, show the user the install command (`curl -fsSL https://raw.githubusercontent.com/ThreadifyDev/cli/main/install.sh | sh`) and ask before running it.
- Run `threadify whoami`. If not signed in (connecting via MCP does not sign the CLI in), ask the user to run `threadify login`.
- Confirm the CLI points at the intended Engine URL (if connected via MCP, the same Engine; update with `threadify config set api-url <url>` or `threadify login --api-url <url>`).
- If a command or flag in a skill is not recognised, the CLI is probably older than the Engine; suggest updating it with the installer.
- If there is no terminal available, use any connected read/MCP tools for Engine queries and tell the user which repository steps need the `threadify` CLI.

## Commands and workflow

Consult [references/commands.md](references/commands.md) for the bundled command reference, or run `threadify help <command>` (`threadify help all` for every flag) instead of inventing flags. Give the smallest copyable command sequence for the requested task.

- `threadify` is a separate client binary from the Threadify Engine server. It manages rulebooks, entity profiles, hosted jobs (code, scheduled, event-triggered, and `ctx.agent` via `job-design` / `connector-guidance`), teams, threads, and `threadify otel install`. Use a Threadify SDK (`sdk-guidance`) or `threadify-otel` (`otel-guidance`) to record runtime events.
- Use `threadify teams list` to inspect active team slugs. When syncing a new rulebook, profile, or job, non-admins sync into their own team; admins default to `Default` or pass `--team <slug>`.
- Sync commands upload a **draft** version by default; pass `--publish` (or run `publish`) only when the user explicitly asks to promote live.
- Manage cross-team rulebook sharing, deprecation notices, and deletion with `threadify rule share`, `threadify rule deprecate`, and `threadify rule delete`; use `--fail-on deprecated-imports` in CI.
- Entity profile definitions are authored in TypeScript (`@threadify/profiles`, `threadify profile ...`), not YAML (`threadify profile-types` was removed).

## Operational invariants

- Resource commands print human-readable text to stdout by default; pass `--json` for machine-readable JSON (`graphql` always prints JSON). Errors go to stderr.
- Never request, log, or place API keys in command arguments or committed files. Prefer `threadify login` interactively, `THREADIFY_API_KEY` in automation, or `threadify config set --api-key-stdin`.
- Writes are not automatically retried. If a write times out, query state before retrying because it may have succeeded.
- Do not claim a command ran or changed Engine state unless a command or tool result confirms it.
