# Rulebook evidence workflow

Use the typed Threadify tools; never construct custom GraphQL.

1. If the user supplied a Threadify thread ID, call `threads(id=...)` with that ID.
2. Otherwise call `threads(limit=1)` to find the newest thread, then pass the
   returned ID to `threads(id=...)` exactly once.
3. Use the returned step timestamps, actor services, statuses, and bounded
   history as evidence for the rulebook.

The `threads(id=...)` result includes up to 20 history entries per step. A history
`context` value may be a JSON string. Derive business-context keys only when that
string parses successfully, and only from successful observed history.

One execution cannot prove every possible branch. Preserve observed concurrency
and identify any inferred ordering or terminal checks as uncertain where the
evidence is incomplete. Compare step start/end times and dependencies; an order
in the history list alone does not prove concurrent execution. Ask the user when
the workflow is intended to allow parallel work but the evidence is
inconclusive. Treat context keys seen in history as candidates: one occurrence
does not make a field required.
