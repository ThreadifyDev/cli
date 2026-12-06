package cli

const embeddedWorkflowsDTS = `// Types for "@threadify/workflows", the Threadify hosted workflows SDK.
//
// The SDK isn't published to npm. It ships inside the Threadify engine, which
// runs workflows in a QuickJS sandbox; the CLI downloads this file so editors
// can autocomplete. The implementation is sdk.js in the same engine package.
declare module "@threadify/workflows" {
  /** Plain JSON data, as stored on steps and returned from HTTP APIs. */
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
