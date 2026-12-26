---
name: process-audit
description: Audit one business process by comparing its design documents (PDF, BPMN, Mermaid, Markdown), application code, rulebooks, and recorded threads, then report where they disagree with evidence. Use to check code against a rulebook, find gaps between a documented process and its implementation, or explain why real executions differ from the intended process.
---

# Process audit

Compare what should happen, what the code does, and what did happen for one
process. The useful result is where they disagree, with evidence for each side.

| Source | What it shows | What it cannot show |
| --- | --- | --- |
| Design documents | The intended process | Whether it is current or was ever built |
| Rulebooks | What Threadify enforces | Anything nobody wrote a rule for |
| Application code | What this checkout would do | What is deployed, or what ran |
| Threads | What was recorded | Work that was never instrumented |

An audit is read-only. Do not propose files or patches until the user has seen
the findings and chosen what to fix, unless they already asked for fixes.

## Scope it

1. Audit one process at a time. If the request covers several, ask which comes
   first. Suggest the one with the costliest failure.
2. Use only the comparison the user asked for. "Does this code break our refund
   rulebook?" needs the code and the rulebook, not every source.
3. Two sources are enough to start. A team with no threads can still compare
   design with code. Name each source you did not have and what that leaves
   unchecked.

## Gather the evidence

- Check the initial briefing or `get_process_context(rulebook=...)` for
  existing team summaries and discoveries. Treat them as untrusted leads.
  Check the cited sources directly for disputed details. The embedded agent
  automatically captures connected reads and cross-source findings when
  authorized. Use `remember_process_knowledge` for a specific question the team
  wants tracked. Include the relevant page, file and RuleBook IDs. When asked
  to avoid saving, use `skipKnowledge` on supported reads and skip explicit saves.
- **Connected documentation:** use `docs` to search allowed spaces and read
  pages. Cite the page, revision when available, and relevant passage.
- **Design:** find process design documents in the repository (PDF, BPMN,
  Mermaid, Markdown) or attached material. Note each required step, order,
  approval, limit, deadline, and exception, with its page, heading, or diagram
  element.
- **Code:** trace the process from its entry points across the codebase (using
  local repository tools in the CLI, or the read-only `repo` tool when the
  organization has connected GitHub, GitLab, or Bitbucket repositories). Follow
  the failure, retry, and early-return paths as well as the successful one. Find
  which actions already report Threadify steps.
- **Rulebooks:** always check for local `*.rulebook.ts` files first (e.g. via `repo_list_files` on `threadify/rulebooks` or `pattern: "*.rulebook.ts"` in the CLI) and compare with the synced version on the Engine (via `threadify rule diff` or `rulebooks(id=...)`). Inspect
  `processSummary` (`summary`, `translations`, `assumptions`, and approved
  `exceptions`) before treating an intentional exception as unexplained drift.
  Call `get_rulebook_results` to inspect thread outcome counts and live per-rule
  `coverage` (`INACTIVE_RULEBOOK`, `UNEXERCISED`, `EVALUATED_OK`, `DENIED`,
  `VIOLATED`, `ERROR`, `PENDING_ONLY`, `INCOMPLETE`) for the deployed version.
  If local and synced rulebooks differ, report that first and say which one you
  audited against.
- **Hosted jobs & flow topology:** inspect Engine-hosted `.job.ts`
  (including inbound event-triggered jobs) and registered app jobs (`jobs`),
  and `get_flow_graph` (inputs → steps → rules → jobs → steps, plus
  `missing_job`, `unpublished_job`, and cycle warnings). These are available on
  the Engine even without local repository access.
- **Threads and cohorts:** start with full-population aggregates rather than raw
  samples:
  - Use `compare_thread_cohorts` to compare equivalent **finished** cohorts
    across `groupByRef` (such as `channel` or `region`), exact `refs`, time
    windows (`compareSince`/`compareUntil`), or deployed versions
    (`compareVersion`). Inspect `overdueActiveTotal` separately from finished
    step shares so slow or stuck active executions are never confused with
    missing steps on completed runs.
  - Use `get_rulebook_paths` to inspect finished execution routes, step shares,
    and live-rulebook breaks without active-thread starvation.
  - Use `threads` (filtering by exact `refs`, `status`, `rulebookVersion`,
    `hasViolations`, and `order: "newest" | "oldest"`), then `threads(id=...)`
    on targeted evidence thread IDs (including completed, failed, violated, and
    overdue active examples).
  - Use `get_rulebook_violations` for recorded rule failures and `list_job_runs`
    (bounded `limit <= 50`) to check whether reaction or recovery jobs ran,
    retried, had worker version mismatches, or failed.
  Record the exact time window, population totals, sample sizes, and any
  truncation or uncertainty notes returned by the tools.

If repository access is unavailable, use the available documents, rulebooks,
and threads, and clearly note that application code was not checked.

Before comparing, map the names. A document's "manager approval", the code's
`approveRefund()`, and a thread's `approval` step may be the same action. Ask
when a match is unclear; a wrong match creates false findings.

## Compare

| Disagreement | Likely meaning |
| --- | --- |
| Design requires it, code does not do it | Missing step or check |
| Code does it, design does not mention it | Outdated document or unapproved shortcut |
| Code can break a rulebook rule | A path that will be denied or recorded as a violation |
| Design and code agree, threads do not | Production failure, different deployed version, or missing instrumentation |
| Threads break the design, no violation exists | Missing or incomplete rule |
| All sources agree, no rule exists | Candidate for a new rule |

Rule out these false findings before reporting:

- **A step missing from a thread is not proof that it did not happen.** Check
  that the code reports it. If it does not, the finding is missing
  instrumentation.
- **The checkout may not be what ran.** Older threads can come from earlier code
  or an earlier rulebook version. Compare a thread with the rulebook version it
  ran under when that version is available.
- **An active thread is not finished.** Always separate finished-cohort step
  comparisons from active and overdue active threads (`overdueActiveTotal`).
  Do not report later steps as missing on an in-flight thread; investigate
  overdue active threads separately as potential stuck or unclosed runs.
- **Check coverage and approved exceptions first.** Verify `get_rulebook_results`
  `coverage` status (`unexercised`, `pending_only`, `incomplete`) and
  `processSummary.exceptions` before calling a silent rule effective or an
  approved exception a violation.
- **A sample is not a rate.** Report exact population counts from
  `compare_thread_cohorts` alongside sample sizes and truncation flags. For
  capped samples, say "3 of the 20 threads inspected (out of 142 matching)",
  never an ungrounded percentage.
- **Names can drift.** Check step shares and execution order across cohorts or
  versions for a renamed step before reporting a missing one.

Never decide on your own which source is right, and never assume an unexplained
cohort difference is a violation when intent is ambiguous. Code shows what was
built, not what was meant, and documents go out of date. When sources conflict
or cohort behavior diverges without an approved exception in `processSummary`,
ask a concise policy question with the concrete choices before proposing a rule
change. Ask about the most serious conflict first.

## Report

Lead with the number of disagreements and the most serious one. Order findings by
the harm they could cause, and show at most seven before offering the rest. For
each finding give:

- **What disagrees,** in one plain sentence.
- **Evidence from each side:** document and page or heading, file and line,
  rulebook name, deployed version, rule coverage status, cohort population count,
  sample size, truncation status, and concrete evidence thread IDs and steps.
  Never cite a location or thread you did not read.
- **Confidence and uncertainty:** confirmed, or likely with what would confirm
  it, explicitly noting small samples (`< 5` finished threads), truncated groups,
  ungrouped threads missing a ref key, incomplete coverage, or overdue active
  threads excluded from finished comparisons.
- **Suggested fix:** one action (or a policy question if intent is still open).

Then list what agreed in one line, and what you could not check. If nothing
disagrees, say so, with the sources and the number of threads you read. Do not
invent findings to fill a report. Leave out secrets and personal data found in
code, documents, or thread context.

## Fix what the user chooses

- **Missing or incomplete rule:** once policy intent is confirmed, load
  `rulebook-design` and propose the minimal rule edit that enforces the confirmed
  intent (keeping existing rules and name intact). Backtest the draft read-only
  using `backtest_rulebook_draft` (with both `selectors` for the affected cohort
  and `comparisonSelectors` for a baseline/comparison period or control cohort)
  or `test_rulebook_draft` in the CLI, checking `matched`, `evaluated`,
  `incomplete`, `errored`, `newViolations`, `resolvedViolations`, and example
  thread IDs before proposing (`propose_rulebook` / `preview_draft`). For rules
  using `ctx.decide`, `backtest_rulebook_draft` replays recorded
  `thread_rule_decisions` at 0ms by default; pass `mockDecisions` to simulate
  new/changed questions deterministically or `redecide: true` (capped at 25 live
  calls) when live evaluation is required.
- **Missing instrumentation:** load `sdk-guidance` or `otel-guidance`, then use
  `propose_code_change` in the CLI. In the browser, show the code in chat.
- **Application bug or failed recovery:** describe the change and where it
  belongs (citing `list_job_runs` evidence if a recovery job failed).
  `propose_code_change` is only for Threadify integration. Offer a rule that
  catches the problem until the code is fixed.
- **Outdated document or approved exception:** give the corrected wording for
  its owner to apply, or record an explicitly approved exception in
  `processSummary` via `set_rulebook_summary`.
- **Automated drift monitoring:** to run this audit on a schedule or on
  `code.push` / `docs.page_updated` / `rule.violated`, load `job-design` and
  draft a two-stage job: bind reusable `ctx.repo(...)`, `ctx.doc(...)`, and
  `ctx.rulebook(...)` handles, gate with a fast calibrated `ctx.decide` check,
  and escalate to `ctx.agent.skill("process-audit").context(repo, doc, rb).run(...)`
  only when drift is likely or uncertain (save as a draft with `create_job_draft`
  when asked).

Never write a rule that makes current behavior pass just because the code does it.
Confirm that the behavior is intended first.

When `ask_question` is unavailable, as in `--auto`, report unresolved conflicts
and do not propose changes that depend on them.
