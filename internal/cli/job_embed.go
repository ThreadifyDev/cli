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
    /** Linked parent thread ID from ` + "`linkedThread:parent`" + `, or null. */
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

  export type JobTriggerType = "step" | "after" | "thread_end" | "manual";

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
   * ` + "`threadify job init`" + ` generates ` + "`.threadify/types/fused-operations.d.ts`" + `
   * to augment this interface from the team's connected Fused App OpenAPI schema.
   */
  export interface FusedOperations {}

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
    /** Physical operation page limit tightening (` + "`{ maxPages }`" + `). */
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

  export interface JobContext {
    readonly runId: string;
    readonly run: JobRunInfo;
    /** Structured JSON payload passed from a rulebook's ` + "`ctx.triggerStep(name, input)`" + `. */
    readonly input: Readonly<Record<string, Json>>;
    readonly trigger: JobTriggerInfo;
    readonly thread: ThreadSnapshot;
    /**
     * Makes an outbound HTTP (` + "`http://`" + ` or ` + "`https://`" + `) request.
     * MUST only be called inside ` + "`ctx.step(...)`" + ` so side effects are checkpointed.
     */
    http<T = Json>(url: string, options?: JobHttpOptions): Promise<JobHttpResponse<T>>;
    /** Unified connector client (auto-routes to Fused or Nango, plus ` + "`.fused`" + ` and ` + "`.nango`" + `). Must run inside ` + "`ctx.step(...)`" + `. */
    readonly connectors: JobConnectors;
    /**
     * Executes an operation on the team's connected Fused App (` + "`POST /v1/apps/{app_id}/executions`" + `).
     * MUST only be called inside ` + "`ctx.step(...)`" + ` so side effects are checkpointed with a deterministic ` + "`Idempotency-Key`" + `.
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
    /** Runs a Nango action using this team's credentials. Must be inside ctx.step(...).
     * Completed steps replay locally; Nango does not guarantee action idempotency.
     */
    nango<T = Json>(action: string, input: Json, options: JobNangoOptions): Promise<JobNangoResponse<T>>;
    /**
     * Checkpointed step: returns the persisted ledger result immediately on replay
     * without re-executing ` + "`fn()`" + `, or runs ` + "`fn()`" + ` and records the step onto the thread ledger.
     */
    step<T = Json>(
      name: string,
      fn: () => Promise<T> | T,
      options?: JobStepOptions<T>
    ): Promise<T>;
  }

  export interface JobConnectorOptions extends JobFusedOptions {
    readonly provider?: "fused" | "nango";
    readonly providerConfigKey?: string;
    readonly connectionId?: string;
  }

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
    readonly attempts?: number;
    readonly backoff?: string | number;
  }

  export interface JobOptions {
    readonly description?: string;
    readonly timeout?: string | number;
    readonly retries?: JobRetryOptions;
    run(ctx: JobContext): Promise<Json | void> | Json | void;
  }

  export class NonRetryableError extends Error {
    readonly nonRetryable: true;
    constructor(message?: string);
  }

  export interface Job {
    readonly name: string;
    readonly description: string;
  }

  export function job(name: string, options: JobOptions): Job;
}
`
