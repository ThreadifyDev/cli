// Generated from @threadify/sdk v0.10.0 (threadify-sdk/index.d.ts + browser.d.ts) by scripts/sync-sdk-types.sh.
// Public surface only. Do not edit by hand.

// === @threadify/sdk ===

/**
 * TypeScript definitions for @threadify/sdk
 */

/** Exactly one reference key/value pair. Validated at runtime. */
export type ThreadRef = Record<string, string>;

export interface ThreadRefQueryOptions {
  status?: string;
  startedAfter?: string;
  startedBefore?: string;
  limit?: number;
  offset?: number;
}

export interface ThreadifyConnectOptions {
  /** Enable debug logging (default: false) */
  debug?: boolean;
  /** How many notifications may await acknowledgement at once, 1-100 (default: 10) */
  maxInFlight?: number;
  /** Triggered steps to register on connect */
  steps?: ReadonlyArray<TriggeredStepDefinition<any, any>>;
  /** Maximum concurrent triggered step runs for this worker, 1-100 (default: 10) */
  stepConcurrency?: number;
}

export interface StepContext {
  [key: string]: string | number | boolean;
}

export interface ThreadRefs {
  [key: string]: string;
}

export type StepStatus = 'success' | 'failed' | 'error';

export interface SubStepData {
  /** Execution duration in milliseconds */
  duration?: number;
  /** Error message if sub-step failed */
  error?: string;
  /** Additional metadata */
  metadata?: Record<string, any>;
  /** Any other custom fields */
  [key: string]: any;
}

export interface WaitOptions {
  /** Caller wait deadline in ms (default 10000), also sent as the Engine wait budget. */
  timeout?: number;
  /** Cancels waiting without undoing an event or a permission already granted. */
  signal?: AbortSignal;
}
export interface ValidationDecision {
  threadId: string; stepName: string; stepId?: string; invocationId?: string;
  decision: 'allowed' | 'pending' | 'passed' | 'violated' | 'failed' | 'unvalidated' | 'denied' | 'unavailable' | 'cancelled' | 'timed_out';
  message?: string; violations?: Array<Record<string, unknown>>;
}
export interface InvocationGrant extends ValidationDecision { invocationId: string; cancel(): Promise<ValidationDecision>; }
export interface CanOptions extends WaitOptions {
  /** The data the step will be reported with, so `before` rules can judge it (for example the amount). */
  context?: Record<string, unknown>;
  /** Reuse a known invocation to get the same reservation back after a crash or lost response. */
  invocationId?: string;
}
export interface WaitForOptions extends WaitOptions {
  /** Wait on this exact event instead of the latest report of the step. */
  stepId?: string;
}
export interface StepResult {
  threadKey?: string;
  stepId?: string;
  validation?: ValidationDecision;
  stepName: string;
  /** A duplicate by key can lack the resolved ID. */
  threadId: string | null;
  status: StepStatus;
  idempotencyKey: string;
  timestamp: string;
  duplicate?: boolean;
}

/** Creation defaults for a keyed thread. Existing threads keep their stored metadata. */
export interface ThreadCreationOptions {
  role?: string;
  refs?: ThreadRefs;
  label?: string;
  /** Used only at creation; a conflicting rulebook on resume is rejected. */
  rulebook?: string;
  serviceName?: string;
  tags?: string[];
}

export interface CloseOptions {
  /** Maximum drain time for active step callbacks and requests in ms (default 5000). */
  timeout?: number;
}

export interface ArchivedStepData {
  threadId: string;
  stepName: string;
  idempotencyKey: string;
  status: StepStatus;
  retryCount: number;
  firstSeenAt: string;
  lastUpdatedAt: string;
  latestStepID: string;
  previousStep?: string;
  verified: boolean;
  verificationError?: string;
}

export interface StepHistoryData {
  attempt: number;
  timestamp: string;
  status: StepStatus;
  context: string;
  duration: number;
  error?: string;
}

export interface ValidationResult {
  validationId: string;
  threadId: string;
  stepId: string;
  stepName: string;
  idempotencyKey?: string;
  timestamp: string;
  validations: Array<{
    type: string;
    severity: 'critical' | 'warning' | 'info';
    message: string;
    details?: any;
  }>;
  overallStatus: 'critical' | 'warning' | 'info';
  hasCriticalViolation: boolean;
  criticalCount: number;
  warningCount: number;
  infoCount: number;
}

export class ArchivedStep {
  readonly threadId: string;
  readonly stepName: string;
  readonly idempotencyKey: string;
  readonly status: StepStatus;
  readonly retryCount: number;
  readonly firstSeenAt: string;
  readonly lastUpdatedAt: string;
  readonly latestStepID: string;
  readonly previousStep?: string;
  readonly verified: boolean;
  readonly verificationError?: string;
  readonly lastExecution: StepHistoryData | null;

  /**
   * Get execution history for this step
   * @param options - Query options
   * @returns Promise resolving to step history
   */
  history(options?: {
    limit?: number;
    activityType?: string;
    startAt?: string;
    endAt?: string;
  }): Promise<StepHistoryData[]>;

  /** Get sub-steps recorded within this step */
  subSteps(): Promise<Array<Record<string, any>>>;
}

export class ArchivedThread {
  readonly id: string;
  readonly threadId: string;
  readonly rulebookId: string;
  readonly rulebookName: string;
  readonly rulebookVersion: string;
  readonly ownerId: string;
  readonly companyId: string;
  readonly status: string;
  readonly startedAt: string;
  readonly createdAt: string;
  readonly completedAt?: string;
  readonly error?: string;
  readonly refs: any;

  /**
   * Get all steps for this thread, optionally filtered
   * @param stepIdentifier - Optional filter: "stepName" or "stepName:idempotencyKey"
   * @param options - Optional query options
   * @returns Promise resolving to array of archived steps
   */
  steps(stepIdentifier?: string, options?: { status?: StepStatus }): Promise<ArchivedStep[]>;

  /**
   * Get validation results for this thread
   * @param options - Query options
   * @returns Promise resolving to validation results
   */
  validationResults(options?: {
    limit?: number;
    stepName?: string;
    validationType?: string;
  }): Promise<ValidationResult[]>;

  /**
   * Get complete thread data in a single query (recommended for efficiency)
   * Fetches thread metadata, steps with history, and validation results in one GraphQL call
   * @param options - Query options
   * @returns Promise resolving to complete thread data
   */
  getCompleteData(options?: {
    stepHistoryLimit?: number;
    validationLimit?: number;
    stepName?: string;
    idempotencyKey?: string;
    status?: StepStatus;
  }): Promise<{
    id: string;
    rulebookId: string;
    rulebookName: string;
    rulebookVersion: string;
    ownerId: string;
    companyId: string;
    status: string;
    startedAt: string;
    completedAt?: string;
    error?: string;
    refs: any;
    steps: Array<ArchivedStepData & { history: StepHistoryData[] }>;
    validationResults: ValidationResult[];
  }>;
}

/** Local methods. None sends an event or ends the callback. */
export interface SubStepScope {
  /** Merge step context fields; pass `true` to mark these keys private (tokenized by the Engine before storage). */
  addContext(data: StepContext, isPrivate?: boolean): void;
  success(messageOrData?: string | Record<string, unknown>): void;
  failed(messageOrData?: string | Record<string, unknown>): void;
  error(messageOrData?: string | Record<string, unknown>): void;
}

export interface StepScope extends SubStepScope {
  /** Available once the outer step promise resolves. */
  readonly result?: StepResult;
  idempotencyKey(key: string): void;
  serviceName(name: string): void;
  /** Request validation with the final report, before step() resolves. */
  waitFor(options?: WaitOptions): void;
  /** Run one nested operation and include it in the final report. */
  step<T>(name: string, fn: (ctx: SubStepScope) => T | PromiseLike<T>): Promise<T>;
  /** Include an already completed nested operation. */
  subStep(name: string, data?: SubStepData, status?: 'success' | 'failed'): void;
}

export interface KeyedStepScope extends StepScope {
  /** Creation defaults only. Resuming preserves stored thread metadata. */
  thread(options: Omit<ThreadCreationOptions, 'serviceName'>): void;
}

export interface InvitePartyOptions {
  /** Role for the invited user */
  role: string;
  /** Access level for the invited user. Use Threadify.FOR_EXTERNAL (default), Threadify.FOR_OBSERVER, or Threadify.FOR_PARTICIPANT */
  accessLevel?: 'external' | 'observer' | 'participant';
  /** Token expiration (e.g., '24h', '7d', '30d') */
  expiresIn?: string;
}

export interface InvitePartyResponse {
  /** JWT invitation token to share with invited user */
  token: string;
  /** Thread ID */
  threadId: string;
  /** Role assigned to invited user */
  role: string;
  /** Access level granted */
  accessLevel: 'external' | 'observer' | 'participant' | 'owner';
  /** Token expiration timestamp */
  expiresAt: string;
}

export type BrowserTokenAction =
  | 'startThread'
  | 'recordThreadEvent'
  | 'can'
  | 'waitFor'
  | 'addRefs'
  | 'attachRulebook'
  | 'closeThread'
  | 'threadEnd';

export interface ThreadRulebookAttachment {
  rulebookId?: string;
  rulebookName: string;
  rulebookVersion: number;
  isPrimary?: boolean;
  stage: 'start' | 'midflight' | (string & {});
  attachedAtStep?: string;
  attachedAtStepIndex: number;
  attachedBy?: string;
  reason?: string;
  attachedAt: string;
}

export interface AttachRulebookOptions {
  /** Optional audit reason describing why this rulebook was attached mid-flight */
  reason?: string;
}

export interface AttachRulebookResult {
  threadId: string;
  rulebookId?: string;
  rulebookName: string;
  rulebookVersion: number;
  alreadyAttached?: boolean;
  attachment?: ThreadRulebookAttachment;
  attachedRulebooks?: ThreadRulebookAttachment[];
  message?: string;
}

export interface BrowserGrant {
  token: string;
  expires_at: string;
}

export interface BrowserTokenOptions {
  /** Exact allowed browser origin, e.g. 'https://app.example.com' (must match THREADIFY_BROWSER_ORIGINS) */
  origin: string;
  /** Allowed thread keys (required when `actions` includes `'startThread'`) */
  threadKeys?: string[];
  /** Allowed existing thread IDs */
  threadIds?: string[];
  /** Allowed browser SDK actions; defaults to `['startThread', 'recordThreadEvent']` when `threadKeys` is set, otherwise `['recordThreadEvent']` */
  actions?: BrowserTokenAction[];
  /** Grant lifetime in seconds, 1-300 (default: 300) */
  ttlSeconds?: number;
}

export interface ThreadBrowserTokenOptions {
  /** Exact allowed browser origin, e.g. 'https://app.example.com' (must match THREADIFY_BROWSER_ORIGINS) */
  origin: string;
  /** Optional thread keys to allow alongside this thread's ID */
  threadKeys?: string[];
  /** Allowed browser SDK actions; defaults to `['recordThreadEvent']` (or `['startThread', 'recordThreadEvent']` when `threadKeys` is set) */
  actions?: BrowserTokenAction[];
  /** Grant lifetime in seconds, 1-300 (default: 300) */
  ttlSeconds?: number;
}

export interface ThreadEndResult {
  threadId: string;
  status: string;
  endedAt?: string;
  message?: string;
}

export type ProfileDataRange = '7d' | '30d' | '90d' | 'all';

export interface ProfileDataOptions {
  /** Optional list of section keys to evaluate; omit to fetch all sections. */
  sections?: string[];
  /** Time window to evaluate: '7d', '30d', '90d', or 'all'. */
  range?: ProfileDataRange;
  /** Optional pinned profile definition version; defaults to the live version. */
  version?: number;
}

export interface ProfileSectionOptions {
  range?: ProfileDataRange;
  version?: number;
}

export interface ProfileEntitiesListOptions extends ProfileDataOptions {
  /** Only return entities active at or after this RFC3339 timestamp or Date (for incremental ETL syncs). */
  updatedSince?: string | Date;
  limit?: number;
  offset?: number;
  /** Set false to return entity metadata without evaluating section queries (default true). */
  includeData?: boolean;
}

export interface ProfileDataMeta {
  slug: string;
  name: string;
  version: number;
  refs: string[];
}

export interface ProfileDataEntityMeta {
  id?: string;
  ref: string;
  name?: string;
  createdAt?: string;
  lastActiveAt?: string;
}

export interface ProfileSectionData {
  key: string;
  label: string;
  description?: string;
  data: Record<string, any>;
}

export interface ProfileDataResponse {
  profile: ProfileDataMeta;
  entity: ProfileDataEntityMeta;
  range: string;
  evaluatedAt: string;
  sections: Record<string, ProfileSectionData>;
  data: Record<string, Record<string, any>>;
}

export interface ProfileSectionResponse {
  profile: ProfileDataMeta;
  entity: ProfileDataEntityMeta;
  range: string;
  evaluatedAt: string;
  section: ProfileSectionData;
}

export interface ProfileEntityExportItem {
  entity: ProfileDataEntityMeta;
  sections?: Record<string, ProfileSectionData>;
  data?: Record<string, Record<string, any>>;
}

export interface ProfileEntitiesExportResponse {
  profile: ProfileDataMeta;
  range: string;
  evaluatedAt: string;
  totalCount: number;
  limit: number;
  offset: number;
  items: ProfileEntityExportItem[];
}

export class ThreadInstance {
  /** Thread ID */
  readonly threadId: string;
  readonly id: string;
  readonly threadKey?: string;
  readonly label?: string;
  readonly rulebookName?: string | null;
  readonly rulebookVersion?: number | null;
  readonly refs: ThreadRefs;
  readonly tags: string[];
  readonly attachedRulebooks?: ThreadRulebookAttachment[];
  /** Rulebook ID */
  readonly rulebookId: string | null;
  /** User's business role in this thread */
  readonly role?: string;
  /** User's runtime access level in this thread (external/observer/participant/owner) */
  readonly accessLevel?: 'external' | 'observer' | 'participant' | 'owner';

  /** Run locally, report the final outcome, and return the callback value. */
  step<T>(stepName: string, fn: (ctx: StepScope) => T | PromiseLike<T>): Promise<T>;
  /**
   * Ask whether this step may run next. Runs the rulebook's `before` rules with
   * `options.context`; on "allowed" the step is reserved for this invocation
   * until it's reported or the grant is cancelled. Throws THREADIFY_PERMISSION_DENIED otherwise.
   */
  can(stepName: string, options?: CanOptions): Promise<InvocationGrant>;
  /**
   * Wait until a step has happened and been judged correct (it succeeded and
   * every rule on it passed): the latest report of `stepName`, or the exact
   * event in `options.stepId`. Throws THREADIFY_VALIDATION_VIOLATED,
   * THREADIFY_STEP_FAILED or THREADIFY_VALIDATION_UNAVAILABLE otherwise.
   */
  waitFor(stepName: string, options?: WaitForOptions): Promise<ValidationDecision>;

  /**
   * Add external references to this thread
   * @param refs - Reference key-value pairs
   * @returns Promise resolving to the updated thread
   */
  addRefs(refs: ThreadRefs): Promise<ThreadInstance>;

  /**
   * Attach a published rulebook (`"name"`, `"name:version"`, or `"name@version"`) to this active thread mid-flight.
   */
  attachRulebook(rulebook: string, options?: AttachRulebookOptions): Promise<AttachRulebookResult>;

  /**
   * Link another thread to this one
   * @param threadId - Thread ID to link
   * @param relationship - Relationship type (e.g., 'parent', 'child')
   * @returns Promise resolving to the updated thread
   */
  linkThread(threadId: string, relationship: string): Promise<ThreadInstance>;

  /**
   * Invite another user to join this thread
   * @param options - Invitation options (role, permissions, expiration)
   * @returns Promise resolving to invitation response with token
   */
  inviteParty(options: InvitePartyOptions): Promise<InvitePartyResponse>;

  /**
   * Mint a short-lived, origin-scoped browser capability grant (`{ token, expires_at }`)
   * pre-scoped to this thread's ID for `@threadify/sdk/browser`.
   */
  createBrowserToken(options: ThreadBrowserTokenOptions): Promise<BrowserGrant>;

  /**
   * Cancel the thread when a run is abandoned.
   * @param reason - Optional reason (string) or data object
   * @example
   * await thread.cancel('Order cancelled by customer');
   */
  cancel(reason?: string | Record<string, any>): Promise<ThreadEndResult>;

  /**
   * Mark the thread as completed on the server.
   * Requires appropriate permissions (owner or participant with thread.end permission).
   * @param reason - Optional reason for completion (string) or data object
   * @returns Promise resolving to completion response
   * @example
   * await thread.complete('All steps finished');
   * await thread.complete({ totalSteps: 5, duration: 120 });
   */
  complete(reason?: string | Record<string, any>): Promise<ThreadEndResult>;

  /** Get this thread's ID */
  getThreadId(): string;
  /** Get this thread's rulebook ID, or null if none */
  getRulebookId(): string | null;
}

export class Connection {
  /** Connection status (native gRPC or browser gRPC-Web) */
  readonly isConnected: boolean;
  /** GraphQL endpoint URL */
  readonly graphqlUrl: string;

  /** Atomically create or resume a tenant-scoped key. Terminal threads cannot resume. */
  thread(threadKey: string, options?: ThreadCreationOptions): Promise<ThreadInstance>;

  /** Create or resume by application key in the single final report. */
  step<T>(threadKey: string, stepName: string, fn: (ctx: KeyedStepScope) => T | PromiseLike<T>): Promise<T>;
  /** Report on an existing internal thread ID without joining. */
  step<T>(target: { threadId: string }, stepName: string, fn: (ctx: StepScope) => T | PromiseLike<T>): Promise<T>;

  /**
   * Start a new thread
   * @deprecated Use thread(threadKey, options) to create or resume.
   * @param label - Optional label for the thread
   * @param rulebookName - Rulebook name (optional for free-form workflows)
   * @param options - Additional options (serviceName, refs)
   * @returns Promise resolving to new ThreadInstance
   */
  start(label?: string, rulebookName?: string | null, options?: { serviceName?: string; refs?: ThreadRefs; tags?: string[] }): Promise<ThreadInstance>;
  start(label: string, options: { serviceName?: string; refs?: ThreadRefs; tags?: string[] }): Promise<ThreadInstance>;

  /**
   * Join an existing thread using an invite token (standard across teams and
   * external parties) or by thread ID (same-team services only).
   *
   * @param tokenOrThreadId - Invite token from `inviteParty()` (standard across teams), or a same-team thread ID
   * @param role - Optional business role for same-team direct `threadId` joins (omitted for invite tokens)
   * @returns Promise resolving to ThreadInstance
   * @remarks
   * - Invite token (recommended / required across teams): `role` and `accessLevel` are read from the invitation token created via `inviteParty()`.
   * - Direct join (`threadId`, same-team only): `accessLevel` defaults to `participant`. Joining another team's thread by plain `threadId` rejects with an `Error` having `code === 'invite_required'`.
   */
  join(tokenOrThreadId: string, role?: string): Promise<ThreadInstance>;

  /**
   * Get archived thread by ID
   * @param threadId - Thread ID
   * @returns Promise resolving to archived thread
   */
  getThread(threadId: string): Promise<ArchivedThread>;

  /**
   * Get archived thread by reference
   * @param refs - Exactly one reference key/value pair
   * @returns Promise resolving to archived thread
   */
  getThreadByRef(refs: ThreadRef): Promise<ArchivedThread | null>;

  /**
   * Get multiple threads by reference
   * @param refs - Exactly one reference key/value pair
   * @param options - Optional filters and pagination
   * @returns Promise resolving to array of archived threads
   */
  getThreadsByRef(refs: ThreadRef, options?: ThreadRefQueryOptions): Promise<ArchivedThread[]>;

  /**
   * Get thread chain starting from any thread
   * @param startThreadId - Starting thread ID (can be any thread in the chain)
   * @param maxDepth - Maximum depth to traverse downward (default: 3)
   * @returns Promise resolving to array of threads from starting thread to descendants
   */
  getThreadChain(startThreadId: string, maxDepth?: number): Promise<ArchivedThread[]>;

  /**
   * Get validation results for a thread, optionally for one step
   */
  getValidationResults(threadId: string, stepName?: string): Promise<ValidationResult[]>;

  /** Fetch evaluated sectioned profile data for an entity (full profile or selected sections). */
  getProfile(slug: string, refValue: string, options?: ProfileDataOptions): Promise<ProfileDataResponse>;

  /** Fetch a single named section of an entity's profile data. */
  getProfileSection(slug: string, refValue: string, section: string, options?: ProfileSectionOptions): Promise<ProfileSectionResponse>;

  /** List or incrementally export entity profiles with sectioned data (for ETL pipelines). */
  listProfileEntities(slug: string, options?: ProfileEntitiesListOptions): Promise<ProfileEntitiesExportResponse>;

  /** Mint a short-lived, origin-scoped browser capability grant (`{ token, expires_at }`) for `@threadify/sdk/browser`. */
  createBrowserToken(options: BrowserTokenOptions): Promise<BrowserGrant>;

  /**
   * Subscribe to notification events (`'step.success'`, `'step.failed'`, `'rule.violated'`, `'rule.passed'`, `'step.*'`, `'rule.*'`, `'*'`)
   * for `stepName` or `"rulebookName@stepName"`.
   */
  subscribe(event: string, stepIdentifier: string, handler: (notification: Notification) => void): Connection;
  /** Thread-level events such as 'thread.completed' ('$thread.completed', the rulebook spelling, also works) */
  subscribe(event: string, handler: (notification: Notification) => void): Connection;

  /**
   * Unsubscribe from notification events
   * @param event - Event pattern to unsubscribe from
   * @param stepIdentifier - Step name or "rulebookName@stepName"; omit for thread-level events
   * @returns Connection instance for chaining
   */
  unsubscribe(event: string, stepIdentifier?: string): Connection;

  /**
   * Close the connection. Active step callbacks and requests get up to
   * `timeout` ms (default 5000) to finish first.
   */
  close(options?: CloseOptions): Promise<void>;
}

export class Threadify {
  /** Access level enum: external parties (default for inviteParty) */
  static readonly FOR_EXTERNAL: 'external';
  /** Access level enum: read-only observer */
  static readonly FOR_OBSERVER: 'observer';
  /** Access level enum: active participant */
  static readonly FOR_PARTICIPANT: 'participant';

  /**
   * Connect to Threadify Engine over native gRPC
   * @param engineUrl - Your Engine's base URL, e.g. https://threadify.example.com.
   *   The SDK connects over native gRPC and derives the GraphQL path, including reverse-proxy prefixes.
   * @param apiKey - Your API key
   * @param serviceName - Optional service name for identification
   * @param options - Connection options
   * @returns Promise resolving to Connection instance
   */
  static connect(engineUrl: string, apiKey: string, serviceName?: string, options?: ThreadifyConnectOptions): Promise<Connection>;

  /**
   * Statelessly mint a short-lived browser capability grant (`{ token, expires_at }`)
   * over HTTP/HTTPS without opening a persistent gRPC connection.
   */
  static createBrowserToken(engineUrl: string, apiKey: string, options: BrowserTokenOptions): Promise<BrowserGrant>;

  /**
   * Create a Threadify instance with configuration
   * @param config - Configuration object
   * @returns Configured Threadify instance
   */
  static create(config: {
    /** Your Engine's base URL, e.g. https://threadify.example.com */
    engineUrl: string;
    apiKey: string;
    serviceName?: string;
    debug?: boolean;
    maxInFlight?: number;
    steps?: ReadonlyArray<TriggeredStepDefinition<any, any>>;
    stepConcurrency?: number;
  }): {
    connect(serviceName?: string): Promise<Connection>;
    createBrowserToken(options: BrowserTokenOptions): Promise<BrowserGrant>;
  };
}

export class Notification {
  /** Unique notification ID; use it to ignore redeliveries */
  readonly notificationId: string;
  readonly threadId: string;
  readonly stepId?: string;
  readonly stepName: string;
  /** Rulebook name; empty for threads without a rulebook */
  readonly rulebookName: string;
  /** 'passed', 'violated' or 'none' */
  readonly status: string;
  /** 'success', 'failed' or 'error' */
  readonly stepStatus?: string;
  /** 'critical', 'major', 'minor', 'warning' or 'info' */
  readonly severity?: string;
  readonly message?: string;
  readonly details: Record<string, any>;
  readonly timestamp: Date;
  readonly violationType: string | null;
  readonly ownerId?: string;

  /** Acknowledge the notification after handling it; unacknowledged notifications are redelivered */
  ack(): void;
  isViolated(): boolean;
  isPassed(): boolean;
  isCritical(): boolean;
  isWarning(): boolean;
  isInfo(): boolean;
  isSuccess(): boolean;
  isFailed(): boolean;
  isError(): boolean;
}

export type JobJson = string | number | boolean | null | JobJson[] | { [key: string]: JobJson };

export interface JobSnapshotStep {
  readonly name: string;
  readonly status: string;
  readonly context: Readonly<Record<string, JobJson>>;
  readonly actor: string;
  readonly service: string;
  readonly at: string;
  readonly retries: number;
}

export interface JobThreadSnapshot {
  readonly id: string;
  readonly rulebook: string;
  readonly status: string;
  readonly startedAt: string;
  readonly parentId: string | null;
  readonly refs: Readonly<Record<string, string>>;
  readonly tags: readonly string[];
  readonly steps: readonly JobSnapshotStep[];
  step(name: string): JobSnapshotStep | null;
  stepsNamed(name: string): readonly JobSnapshotStep[];
  has(name: string): boolean;
  succeeded(name: string): boolean;
}

export interface JobTriggerInfo {
  readonly rulebook: string;
  readonly rulebookVersion: number;
  readonly rule: string;
  readonly triggerType: 'step' | 'after' | 'thread_end' | 'manual' | (string & {});
  readonly eventId: string;
  readonly stepName?: string;
}

export interface JobRunMeta {
  readonly id: string;
  readonly attempt: number;
  readonly version: string;
}

export interface CheckpointOptions<T = JobJson> {
  readonly context?: (res: T) => Record<string, JobJson>;
  readonly refs?: (res: T) => Record<string, string>;
  readonly privateKeys?: readonly string[];
}

export interface TriggeredStepContext<Input extends Record<string, any> = Record<string, JobJson>> extends SubStepScope {
  readonly runId: string;
  readonly run: JobRunMeta;
  readonly input: Readonly<Input>;
  readonly trigger: JobTriggerInfo;
  readonly thread: JobThreadSnapshot;
  step<T = JobJson>(
    name: string,
    fn: () => Promise<T> | T,
    options?: CheckpointOptions<T>
  ): Promise<T>;
}

export interface StepRetryOptions {
  readonly attempts?: number;
  readonly backoff?: string | number;
}

export interface TriggeredStepOptions<Input extends Record<string, any> = Record<string, JobJson>, Output = JobJson | void> {
  readonly description?: string;
  readonly version?: string | number;
  readonly inputSchema?: Record<string, any>;
  readonly timeout?: string | number;
  readonly retries?: StepRetryOptions;
  readonly run: (ctx: TriggeredStepContext<Input>) => Promise<Output> | Output;
}

export interface TriggeredStepDefinition<Input extends Record<string, any> = Record<string, JobJson>, Output = JobJson | void> {
  readonly name: string;
  readonly description: string;
  readonly version: string;
  readonly inputSchema?: Record<string, any>;
  readonly timeoutMs: number;
  readonly retryAttempts: number;
  readonly retryBackoffMs: number;
  readonly run: (ctx: TriggeredStepContext<Input>) => Promise<Output> | Output;
}

export class NonRetryableError extends Error {
  readonly nonRetryable: true;
  constructor(message?: string);
}

export function triggeredStep<Input extends Record<string, any> = Record<string, JobJson>, Output = JobJson | void>(
  name: string,
  options: TriggeredStepOptions<Input, Output>
): TriggeredStepDefinition<Input, Output>;

// === @threadify/sdk/browser ===

export interface BrowserConnectOptions {
  /** Same-origin application proxy for archived GraphQL reads (the browser never holds the service key). */
  graphqlUrl?: string;
  serviceName?: string;
  debug?: boolean;
  getAccessToken(): Promise<BrowserGrant> | BrowserGrant;
}

export class ThreadifyBrowser {
  /** Connect to Threadify Engine over binary gRPC-Web using scoped browser grants.
   * @param engineUrl - Your Engine's base URL, e.g. https://threadify.example.com
   */
  static connect(engineUrl: string, options: BrowserConnectOptions): Promise<Connection>;
  static autoCapture(options: BrowserAutoCaptureOptions): BrowserAutoCapture;
}

/** Records steps for elements marked with data-threadify-step; everything else is ignored. */
export interface BrowserAutoCaptureOptions {
  thread: ThreadInstance;
  root?: Document | Element;
  events?: Array<'click' | 'submit' | 'change'>;
  onError?: (error: Error) => void;
  onRecorded?: (action: { step: string; context: StepContext; eventType: string; path: string; result?: StepResult }) => void;
}

export class BrowserAutoCapture {
  constructor(options: BrowserAutoCaptureOptions);
  /** Record a component's marked elements on its own thread. */
  scope(root: Element, options?: { thread?: ThreadInstance }): () => void;
  stop(): void;
}

export default ThreadifyBrowser;
