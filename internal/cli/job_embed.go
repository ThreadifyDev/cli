package cli

const embeddedJobsDTS = `// Types for "@threadify/jobs", the Threadify hosted jobs SDK.
//
// The SDK isn't published to npm. It ships inside the Threadify engine, which
// runs jobs in a QuickJS sandbox; the CLI downloads this file so editors
// can autocomplete. The implementation is sdk.js in the same engine package.
declare module "@threadify/jobs" {
  /** Plain JSON data, as stored on steps and returned from HTTP and Fused APIs. */
  export type Json = string | number | boolean | null | Json[] | { [key: string]: Json };

  export interface Step {
    readonly name: string;
    /** e.g. "success", "failed", "error", "in_progress". */
    readonly status: string;
    readonly context: Readonly<Record<string, Json>>;
    readonly actor: string;
    readonly service: string;
    readonly at: string;
    readonly retries: number;
  }

  export interface ThreadSnapshot {
    readonly id: string;
    /** Name of the rulebook the thread follows, or empty string. */
    readonly rulebook: string;
    readonly status: string;
    readonly startedAt: string;
    /** Linked parent thread ID from ` + "`" + `linkedThread:parent` + "`" + `, or null. */
    readonly parentId: string | null;
    readonly refs: Readonly<Record<string, string>>;
    readonly tags: readonly string[];
    /** Steps recorded so far, oldest first. */
    readonly steps: readonly Step[];
    /** The latest step with this name, or null. */
    step(name: string): Step | null;
    /** Every step with this name, oldest first. */
    stepsNamed(name: string): readonly Step[];
    has(name: string): boolean;
    /** True when the latest step with this name succeeded. */
    succeeded(name: string): boolean;
  }

  export type JobTriggerType = "step" | "after" | "thread_end" | "manual" | "event" | "schedule";

  export interface JobTriggerInfo {
    readonly rulebook: string;
    readonly rulebookVersion: number;
    readonly rule: string;
    readonly triggerType: JobTriggerType;
    readonly eventId: string;
    readonly stepName?: string;
  }

  export interface JobHttpOptions {
    readonly method?: string;
    readonly headers?: Readonly<Record<string, string>>;
    readonly body?: Json;
    readonly timeoutMs?: number;
  }

  export interface JobHttpResponse<T = Json> {
    readonly ok: boolean;
    readonly status: number;
    readonly headers: Readonly<Record<string, string>>;
    readonly data: T;
    readonly text: string;
  }

  /**
   * Extensible map of Fused App operations for compile-time autocomplete.
   * ` + "`" + `threadify job init` + "`" + ` generates ` + "`" + `.threadify/types/fused-operations.d.ts` + "`" + `
   * to augment this interface from the team's connected Fused App OpenAPI schema.
   */
  export interface FusedOperations { }

  export type FusedOperationInput<K extends string> =
    K extends keyof FusedOperations
    ? FusedOperations[K] extends { input: infer I }
    ? I
    : Record<string, Json>
    : Record<string, Json>;

  export type FusedOperationOutput<K extends string> =
    K extends keyof FusedOperations
    ? FusedOperations[K] extends { output: infer O }
    ? O
    : Json
    : Json;

  export interface FusedSelector {
    readonly endUserRef?: string;
    readonly authType?: "api_key" | "oauth" | "oidc" | "basic" | "bearer" | "mtls" | (string & {});
    readonly authName?: string;
    readonly resourceId?: string;
    readonly environment?: string;
  }

  export interface FusedPagination {
    readonly maxPages: number;
  }

  export interface JobFusedOptions {
    /** Physical operation connected-user or runtime environment selector. */
    readonly selector?: FusedSelector;
    /** Optional runtime Fused bucket UUID override. */
    readonly bucketId?: string;
    /** Physical operation page limit tightening (` + "`" + `{ maxPages }` + "`" + `). */
    readonly pagination?: FusedPagination;
    /** Unified operation explicit target binding keys. */
    readonly targets?: readonly string[];
    /** Unified operation service-keyed selectors. */
    readonly selectors?: Readonly<Record<string, FusedSelector>>;
    /** Unified operation target-keyed pagination bounds. */
    readonly targetPagination?: Readonly<Record<string, FusedPagination>>;
    /** Optional timeout override in milliseconds. */
    readonly timeoutMs?: number;
    /** Optional explicit idempotency key override (defaults to deterministic step key). */
    readonly idempotencyKey?: string;
  }

  export interface JobFusedResponse<T = Json> {
    readonly ok: boolean;
    readonly status: number;
    readonly kind?: string;
    readonly data: T;
  }

  export interface JobStepOptions<T = Json> {
    /** Shapes the context written to the thread ledger (defaults to the step return value). */
    readonly context?: (res: T) => Record<string, Json>;
    /** Attaches business refs to the thread from the step result. */
    readonly refs?: (res: T) => Record<string, string>;
    /** Context keys whose values should be marked private in step metadata. */
    readonly privateKeys?: readonly string[];
  }

  export interface JobRunInfo {
    readonly id: string;
    readonly attempt: number;
    readonly version: string;
  }

  export interface JobStartThreadOptions {
    readonly threadKey?: string;
    readonly rulebook?: string;
    readonly label?: string;
    readonly refs?: Record<string, string>;
    readonly tags?: readonly string[];
  }

  export interface JobStartThreadResult {
    readonly id: string;
    readonly created: boolean;
    readonly rulebook: string;
  }

  export interface JobFindThreadOptions {
    readonly ref: string;
    readonly value: string;
  }

  export interface JobFindThreadResult {
    readonly id: string;
    readonly rulebook: string;
    readonly status: string;
  }

  export type JobStepStatus = "success" | "failed" | "error" | "in_progress";

  export interface JobRecordStepOptions {
    readonly threadId?: string;
    readonly status?: JobStepStatus;
    readonly context?: Record<string, unknown>;
    readonly refs?: Record<string, string>;
    readonly idempotencyKey?: string;
  }

  export interface JobRecordStepResult {
    readonly stepId: string;
    readonly threadId: string;
    readonly duplicate?: boolean;
  }

  export interface JobCloseThreadOptions {
    readonly status?: "completed" | "cancelled";
    readonly reason?: string;
  }

  export interface JobCloseThreadResult {
    readonly id: string;
    readonly status: string;
    readonly closed: boolean;
  }

  export interface JobLinkThreadOptions {
    readonly threadId?: string;
    readonly relationship?: string;
  }

  export interface JobLinkThreadResult {
    readonly threadId: string;
    readonly targetThreadId: string;
    readonly relationship: string;
    readonly refKey: string;
  }

  export interface JobAttachRulebookOptions {
    readonly reason?: string;
  }

  export interface JobAttachRulebookResult {
    readonly threadId: string;
    readonly rulebook: string;
    readonly version: number;
    readonly alreadyAttached?: boolean;
  }

  export interface JobCategoryConnectorResponse<T = Json> {
    readonly ok: boolean;
    readonly status: number;
    readonly data: T;
  }

  export interface JobAgentRepoOptions {
    readonly provider?: "github" | "gitlab" | "bitbucket" | (string & {});
    readonly branch?: string;
    readonly paths?: readonly string[];
  }

  export interface JobAgentDocOptions {
    readonly provider?: "notion" | "confluence" | "google_docs" | (string & {});
    readonly spaceName?: string;
    readonly pageId?: string;
    readonly pageIds?: readonly string[];
  }

  export type JobSchedule =
    | string
    | {
        readonly cron: string;
        readonly timezone?: string;
      };

  export interface AgentJobLimits {
    /** Maximum agent run duration, e.g. "3m" or milliseconds (default "3m", range 10s..1h). */
    readonly maxRuntime?: string | number;
    /** Maximum model turns per run (default 12, range 1..50). */
    readonly maxTurns?: number;
    /** Maximum cost budget in USD per run (default 0.50, range 0..50). */
    readonly maxCostUsd?: number;
  }

  export interface JobAgentRunOptions {
    /** Optional checkpoint step name recorded in ` + "`" + `job_run_steps` + "`" + ` (defaults to ` + "`" + `"agent"` + "`" + `, ` + "`" + `"agent_2"` + "`" + `, ...). */
    readonly name?: string;
  }

  export interface AgentRunResult {
    readonly kind: string;
    readonly summary: string;
    readonly outcome?: "action_recommended" | "no_action" | (string & {});
    readonly skill?: string;
    readonly [key: string]: Json | undefined;
  }

  export interface KnowledgeCheckResult {
    readonly kind: "knowledge_check";
    readonly checked: number;
    readonly stale: number;
    readonly summary: string;
    readonly outcome: "no_action";
  }

  /** Immutable fluent builder for invoking the headless Threadify Agent inside ` + "`" + `run(ctx)` + "`" + `. */
  export interface JobAgentBuilder {
    /** Preload an embedded skill (e.g. ` + "`" + `"process-audit"` + "`" + `, ` + "`" + `"thread-analysis"` + "`" + `, ` + "`" + `"job-design"` + "`" + `). */
    skill(name: string): JobAgentBuilder;
    /** Pin one or more target rulebooks for context briefing. */
    rulebooks(...names: readonly (string | readonly string[])[]): JobAgentBuilder;
    /** Scope read-only repository access (` + "`" + `"acme/payments"` + "`" + `, ` + "`" + `"gitlab:acme/payments"` + "`" + `, or with ` + "`" + `{ branch?, paths? }` + "`" + `). */
    repo(target: string, opts?: JobAgentRepoOptions): JobAgentBuilder;
    /** Scope read-only documentation access (` + "`" + `"notion:space-ops"` + "`" + ` or with ` + "`" + `{ spaceName?, pageIds? }` + "`" + `). */
    doc(target: string, opts?: JobAgentDocOptions): JobAgentBuilder;
    /** Override runtime, turn, and USD cost limits for this agent call. */
    limits(limits: AgentJobLimits): JobAgentBuilder;
    /** Execute and checkpoint the headless agent call in ` + "`" + `job_run_steps` + "`" + `. */
    run(instructions: string, opts?: JobAgentRunOptions): Promise<AgentRunResult>;
  }

  export interface JobContext {
    readonly runId: string;
    readonly run: JobRunInfo;
    /** Structured JSON payload passed from a rulebook's ` + "`" + `ctx.triggerJob(name, input)` + "`" + `, inbound event, schedule, or manual run. */
    readonly input: Readonly<Record<string, Json>>;
    readonly trigger: JobTriggerInfo;
    readonly thread: ThreadSnapshot;
    /** Immutable fluent builder for checkpointed headless Threadify Agent runs. */
    readonly agent: JobAgentBuilder;
    /** Built-in knowledge freshness check used by the team's scheduled ` + "`" + `check-knowledge-revisions` + "`" + ` job. */
    checkKnowledge(): Promise<KnowledgeCheckResult>;
    /**
     * Starts (or idempotently attaches to) a Threadify thread.
     * Usable both directly inside ` + "`" + `run(ctx)` + "`" + ` and inside ` + "`" + `ctx.step(...)` + "`" + `.
     */
    startThread(opts?: JobStartThreadOptions): Promise<JobStartThreadResult>;
    /**
     * Finds the most recent active thread in the team matching a business ref.
     * Usable both directly inside ` + "`" + `run(ctx)` + "`" + ` and inside ` + "`" + `ctx.step(...)` + "`" + `.
     */
    findThread(opts: JobFindThreadOptions): Promise<JobFindThreadResult | null>;
    /**
     * Records a step directly on the target (or active) thread ledger.
     * Usable both directly inside ` + "`" + `run(ctx)` + "`" + ` and inside ` + "`" + `ctx.step(...)` + "`" + `.
     */
    recordStep(stepName: string, opts?: JobRecordStepOptions): Promise<JobRecordStepResult>;
    /**
     * Closes an active thread as ` + "`" + `"completed"` + "`" + ` (default) or ` + "`" + `"cancelled"` + "`" + `.
     * Usable both directly inside ` + "`" + `run(ctx)` + "`" + ` and inside ` + "`" + `ctx.step(...)` + "`" + `.
     */
    closeThread(threadId: string, opts?: JobCloseThreadOptions): Promise<JobCloseThreadResult>;
    /**
     * Links two threads with different thread IDs via ` + "`" + `linkedThread:<relationship>` + "`" + `
     * (defaults to ` + "`" + `"parent"` + "`" + `). Source defaults to the job's active thread (` + "`" + `opts.threadId` + "`" + ` overrides).
     */
    linkThread(targetThreadId: string, opts?: JobLinkThreadOptions): Promise<JobLinkThreadResult>;
    /**
     * Attaches an additional published rulebook (` + "`" + `"eu-gdpr"` + "`" + ` or ` + "`" + `"eu-gdpr:2"` + "`" + `) to an active thread
     * mid-flight so its rules govern all subsequent steps from this stage onward.
     */
    attachRulebook(threadId: string, rulebook: string, opts?: JobAttachRulebookOptions): Promise<JobAttachRulebookResult>;
    /**
     * Makes an outbound HTTP (` + "`" + `http://` + "`" + ` or ` + "`" + `https://` + "`" + `) request.
     * MUST only be called inside ` + "`" + `ctx.step(...)` + "`" + ` so side effects are checkpointed.
     */
    http<T = Json>(url: string, options?: JobHttpOptions): Promise<JobHttpResponse<T>>;
    /** Unified connector client (auto-routes to Fused or Nango, plus ` + "`" + `.fused` + "`" + ` and ` + "`" + `.nango` + "`" + `). Must run inside ` + "`" + `ctx.step(...)` + "`" + `. */
    readonly connectors: JobConnectors;
    /**
     * Executes an operation on the connected Fused App (` + "`" + `POST /v1/apps/{app_id}/executions` + "`" + `).
     * MUST only be called inside ` + "`" + `ctx.step(...)` + "`" + ` so side effects are checkpointed with a deterministic ` + "`" + `Idempotency-Key` + "`" + `.
     */
    fused<K extends keyof FusedOperations & string>(
      operation: K,
      input?: FusedOperationInput<K>,
      options?: JobFusedOptions
    ): Promise<JobFusedResponse<FusedOperationOutput<K>>>;
    fused<T = Json>(
      operation: string,
      input?: Record<string, Json>,
      options?: JobFusedOptions
    ): Promise<JobFusedResponse<T>>;
    /** Runs a Nango action using this organization's or team's credentials. Must be inside ctx.step(...).
     * Completed steps replay locally; Nango does not guarantee action idempotency.
     */
    nango<T = Json>(action: string, input: Json, options: JobNangoOptions): Promise<JobNangoResponse<T>>;
    /**
     * Executes an org-configured Code connector action (e.g. ` + "`" + `"list"` + "`" + `, ` + "`" + `"read_file"` + "`" + `, ` + "`" + `"search"` + "`" + `, ` + "`" + `"diff"` + "`" + `, ` + "`" + `"create_pull_request"` + "`" + `).
     * MUST only be called inside ` + "`" + `ctx.step(...)` + "`" + ` so side effects are checkpointed.
     */
    code<T = Json>(
      action: string,
      input?: Record<string, unknown>
    ): Promise<JobCategoryConnectorResponse<T>>;
    /**
     * Executes an org-configured Docs connector action (e.g. ` + "`" + `"list"` + "`" + `, ` + "`" + `"spaces"` + "`" + `, ` + "`" + `"pages"` + "`" + `, ` + "`" + `"read_page"` + "`" + `, ` + "`" + `"search"` + "`" + `, ` + "`" + `"create_or_update_doc"` + "`" + `).
     * MUST only be called inside ` + "`" + `ctx.step(...)` + "`" + ` so side effects are checkpointed.
     */
    docs<T = Json>(
      action: string,
      input?: Record<string, unknown>
    ): Promise<JobCategoryConnectorResponse<T>>;
    /**
     * Checkpointed step: returns the persisted ledger result immediately on replay
     * without re-executing ` + "`" + `fn()` + "`" + `, or runs ` + "`" + `fn()` + "`" + ` and records the step onto the thread ledger.
     */
    step<T = Json>(
      name: string,
      fn: () => Promise<T> | T,
      options?: JobStepOptions<T>
    ): Promise<T>;
  }

  /** Options for ` + "`" + `ctx.connectors(...)` + "`" + `, supporting explicit provider routing or Nango connection overrides. */
  export interface JobConnectorOptions extends JobFusedOptions {
    readonly provider?: "fused" | "nango";
    readonly providerConfigKey?: string;
    readonly connectionId?: string;
  }

  /** Callable unified connector client exposed at ` + "`" + `ctx.connectors` + "`" + `, with ` + "`" + `.fused` + "`" + ` and ` + "`" + `.nango` + "`" + ` sub-clients. */
  export interface JobConnectors {
    <K extends keyof FusedOperations & string>(operation: K, input?: FusedOperationInput<K>, options?: JobConnectorOptions): Promise<JobFusedResponse<FusedOperationOutput<K>>>;
    <T = Json>(operation: string, input?: Record<string, Json>, options?: JobConnectorOptions): Promise<JobFusedResponse<T>>;
    fused: JobContext["fused"];
    nango: JobContext["nango"];
  }

  export interface JobNangoOptions {
    readonly providerConfigKey: string;
    readonly connectionId: string;
    /** Request deadline, capped at 60 seconds and the job deadline. */
    readonly timeoutMs?: number;
  }

  export interface JobNangoResponse<T = Json> {
    readonly ok: boolean;
    readonly status: number;
    readonly data: T;
  }

  export interface JobRetryOptions {
    /** Maximum number of attempts before failing permanently (default 5). */
    readonly attempts?: number;
    /** Initial retry backoff delay, e.g. "5s" or milliseconds (default "5s", doubles up to 5m). */
    readonly backoff?: string | number;
  }

  /**
   * Extensible map of connected inbound provider events for compile-time autocomplete.
   * ` + "`" + `threadify job init` + "`" + ` generates ` + "`" + `.threadify/types/job-events.d.ts` + "`" + ` to augment this
   * interface from your connected providers (Fused, Nango, etc.).
   */
  export interface JobEvents { }

  export type BuiltinJobEvent =
    | "rule.violated"
    | "step.failed"
    | "thread.completed"
    | "thread.timeout"
    | "job.completed"
    | "job.recovery_exhausted"
    | "code.push"
    | "code.pr_opened"
    | "code.pr_merged"
    | "docs.page_updated"
    | "docs.page_created";

  /**
   * Optional ` + "`" + `<event>:<target>` + "`" + ` scoped trigger forms using the same target syntax
   * as ` + "`" + `@repo:` + "`" + ` and ` + "`" + `@doc:` + "`" + ` mentions:
   * - ` + "`" + `code.push:owner/repo[:branch]` + "`" + ` or ` + "`" + `code.push:github:owner/repo[:branch]` + "`" + `
   * - ` + "`" + `docs.page_updated:provider:spaceId[:pageId]` + "`" + ` or ` + "`" + `docs.page_updated:spaceId[/pageId]` + "`" + `
   * - ` + "`" + `rule.violated:rulebook[:step]` + "`" + `, ` + "`" + `step.failed:[rulebook:]step` + "`" + `, ` + "`" + `thread.timeout:rulebook` + "`" + `
   * - ` + "`" + `job.completed:job_name` + "`" + `, ` + "`" + `job.recovery_exhausted:job_name` + "`" + `
   */
  export type ScopedBuiltinJobEvent = ` + "`" + `${BuiltinJobEvent}:${string}` + "`" + `;

  export type JobEventName = (keyof JobEvents & string) | BuiltinJobEvent | ScopedBuiltinJobEvent | (string & {});

  export interface JobOptions {
    readonly description?: string;
    /**
     * Inbound provider events (e.g. ` + "`" + `"stripe.invoice.payment_failed"` + "`" + `), connector events
     * (e.g. ` + "`" + `"code.push"` + "`" + `, ` + "`" + `"code.push:org/repo:main"` + "`" + `, ` + "`" + `"docs.page_updated:notion:ops:runbook"` + "`" + `),
     * or internal Engine activity events (e.g. ` + "`" + `"rule.violated:checkout"` + "`" + `, ` + "`" + `"thread.timeout"` + "`" + `, ` + "`" + `"job.recovery_exhausted"` + "`" + `)
     * that automatically trigger this job when live and enabled.
     */
    readonly on?: JobEventName | readonly JobEventName[];
    /** Optional 5-field cron schedule (UTC string or ` + "`" + `{ cron, timezone? }` + "`" + `). */
    readonly schedule?: JobSchedule;
    /** Optional tags (e.g. ` + "`" + `["system"]` + "`" + ` on system-generated jobs). */
    readonly tags?: readonly string[];
    /** Whether this job is enabled (default true). Paused jobs skip scheduled and event-driven triggers. */
    readonly enabled?: boolean;
    /** Overall run timeout, e.g. "5m" or milliseconds (default "15m"). */
    readonly timeout?: string | number;
    /** Per-job retry policy overriding the default 5 attempts / 5s backoff. */
    readonly retries?: JobRetryOptions;
    /** Job handler executed inside the QuickJS sandbox; use ` + "`" + `ctx.agent...run(...)` + "`" + ` for agentic steps. */
    run(ctx: JobContext): Promise<Json | void> | Json | void;
  }

  /** Throw to fail a job run immediately without retrying. */
  export class NonRetryableError extends Error {
    readonly nonRetryable: true;
    constructor(message?: string);
  }

  export interface Job {
    readonly name: string;
    readonly description: string;
    readonly on?: readonly string[];
    readonly tags?: readonly string[];
    readonly enabled?: boolean | null;
    readonly schedule?: { readonly cron: string; readonly timezone: string } | null;
  }

  export function job(name: string, options: JobOptions): Job;
}
`
