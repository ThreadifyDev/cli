package cli

const embeddedWorkflowsDTS = `// Types for "@threadify/workflows", the Threadify hosted workflows SDK.
//
// The SDK isn't published to npm. It ships inside the Threadify engine, which
// runs workflows in a QuickJS sandbox; the CLI downloads this file so editors
// can autocomplete. The implementation is sdk.js in the same engine package.
declare module "@threadify/workflows" {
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
    /** Name of the rulebook (contract) the thread follows, or empty string. */
    readonly contract: string;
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

  export type WorkflowTriggerType = "step" | "after" | "thread_end" | "manual";

  export interface WorkflowTriggerInfo {
    readonly rulebook: string;
    readonly rulebookVersion: number;
    readonly rule: string;
    readonly triggerType: WorkflowTriggerType;
    readonly eventId: string;
    readonly stepName?: string;
  }

  export interface WorkflowHttpOptions {
    readonly method?: string;
    readonly headers?: Readonly<Record<string, string>>;
    readonly body?: Json;
    readonly timeoutMs?: number;
  }

  export interface WorkflowHttpResponse<T = Json> {
    readonly ok: boolean;
    readonly status: number;
    readonly headers: Readonly<Record<string, string>>;
    readonly data: T;
    readonly text: string;
  }

  /**
   * Extensible map of Fused App operations for compile-time autocomplete.
   * ` + "`threadify workflow init`" + ` generates ` + "`.threadify/types/fused-operations.d.ts`" + `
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

  export interface WorkflowFusedOptions {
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

  export interface WorkflowFusedResponse<T = Json> {
    readonly ok: boolean;
    readonly status: number;
    readonly kind?: string;
    readonly data: T;
  }

  export interface WorkflowStepOptions<T = Json> {
    /** Shapes the context written to the thread ledger (defaults to the step return value). */
    readonly context?: (res: T) => Record<string, Json>;
    /** Attaches business refs to the thread from the step result. */
    readonly refs?: (res: T) => Record<string, string>;
    /** Context keys whose values should be marked private in step metadata. */
    readonly privateKeys?: readonly string[];
  }

  export interface WorkflowContext {
    readonly runId: string;
    /** Structured JSON payload passed from a rulebook's ` + "`ctx.triggerWorkflow(name, input)`" + `. */
    readonly input: Readonly<Record<string, Json>>;
    readonly trigger: WorkflowTriggerInfo;
    readonly thread: ThreadSnapshot;
    /** Resolves a secret from Engine-configured workflow secrets / env allowlist. */
    secret(name: string): string | undefined;
    /**
     * Makes an outbound HTTP (` + "`http://`" + ` or ` + "`https://`" + `) request.
     * MUST only be called inside ` + "`ctx.step(...)`" + ` so side effects are checkpointed.
     */
    http<T = Json>(url: string, options?: WorkflowHttpOptions): Promise<WorkflowHttpResponse<T>>;
    /**
     * Executes an operation on the team's connected Fused App (` + "`POST /v1/apps/{app_id}/executions`" + `).
     * MUST only be called inside ` + "`ctx.step(...)`" + ` so side effects are checkpointed with a deterministic ` + "`Idempotency-Key`" + `.
     */
    fused<K extends keyof FusedOperations & string>(
      operation: K,
      input?: FusedOperationInput<K>,
      options?: WorkflowFusedOptions
    ): Promise<WorkflowFusedResponse<FusedOperationOutput<K>>>;
    fused<T = Json>(
      operation: string,
      input?: Record<string, Json>,
      options?: WorkflowFusedOptions
    ): Promise<WorkflowFusedResponse<T>>;
    /**
     * Checkpointed step: returns the persisted ledger result immediately on replay
     * without re-executing ` + "`fn()`" + `, or runs ` + "`fn()`" + ` and records the step onto the thread ledger.
     */
    step<T = Json>(
      name: string,
      fn: () => Promise<T> | T,
      options?: WorkflowStepOptions<T>
    ): Promise<T>;
  }

  export interface WorkflowOptions {
    readonly description?: string;
    run(ctx: WorkflowContext): Promise<void> | void;
  }

  export interface Workflow {
    readonly name: string;
    readonly description: string;
  }

  export function workflow(name: string, options: WorkflowOptions): Workflow;
}
`
