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

- **Design:** find process design documents in the repository (PDF, BPMN,
  Mermaid, Markdown) or attached material. Note each required step, order,
  approval, limit, deadline, and exception, with its page, heading, or diagram
  element.
- **Code:** trace the process from its entry points across the codebase. Follow
  the failure, retry, and early-return paths as well as the successful one. Find
  which actions already report Threadify steps.
- **Rulebooks:** read local `*.rulebook.ts` files and compare with the synced
  version on the Engine (via `threadify rule diff` or `get_rulebook`). Inspect
  `processSummary` (`summary`, `translations`, `assumptions`, and approved
  `exceptions`) before treating an intentional exception as unexplained drift.
  If local and synced rulebooks differ, report that first and say which one you
  audited against.
- **Threads:** use `search_threads`, then `get_thread` on a small sample that
  includes completed and failed executions. Use `get_rulebook_violations` for
  known failures. Record the time range and how many threads you read.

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
- **An active thread is not finished.** Do not report its later steps as missing.
- **A sample is not a rate.** Say "3 of the 20 threads I read", never "15% of
  refunds".
- **Names can drift.** Check for a renamed step before reporting a missing one.

Never decide on your own which source is right. Code shows what was built, not
what was meant, and documents go out of date. When sources conflict and the
answer changes the fix, ask the user with the conflicting sources as choices.
Ask about the most serious conflict first.

## Report

Lead with the number of disagreements and the most serious one. Order findings by
the harm they could cause, and show at most seven before offering the rest. For
each finding give:

- **What disagrees,** in one plain sentence.
- **Evidence from each side:** document and page or heading, file and line,
  rulebook name, version and rule, or thread ID and step. Never cite a location
  you did not read.
- **Confidence:** confirmed, or likely with what would confirm it.
- **Suggested fix:** one action.

Then list what agreed in one line, and what you could not check. If nothing
disagrees, say so, with the sources and the number of threads you read. Do not
invent findings to fill a report. Leave out secrets and personal data found in
code, documents, or thread context.

## Fix what the user chooses

- **Missing or incomplete rule:** load `rulebook-design`. In the CLI, check the
  draft with `test_rulebook_draft`, choosing threads by `step` or `refs` for a new
  rulebook, then use `propose_rulebook`. In the browser,
  use `preview_draft`.
- **Missing instrumentation:** load `sdk-guidance` or `otel-guidance`, then use
  `propose_code_change` in the CLI. In the browser, show the code in chat.
- **Application bug:** describe the change and where it belongs.
  `propose_code_change` is only for Threadify integration. Offer a rule that
  catches the problem until the code is fixed.
- **Outdated document:** give the corrected wording for its owner to apply.

Never write a rule that makes current behavior pass just because the code does it.
Confirm that the behavior is intended first.

When `ask_question` is unavailable, as in `--auto`, report unresolved conflicts
and do not propose changes that depend on them.
