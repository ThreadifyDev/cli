package cli

// embeddedWebhooksDTS mirrors `threadify-go/pkg/webhook/webhooks.d.ts` so
// `threadify webhook init` works offline before connecting to an Engine.
const embeddedWebhooksDTS = `// TypeScript definitions for @threadify/webhooks.
//
// Author inbound provider webhook handlers in TypeScript under ` + "`threadify/webhooks/*.webhook.ts`" + `.
// Connected providers filter events server-side to the exact ` + "`on`" + ` list; each delivered event either
// records a step or is skipped with a reason. Returning nothing is an error, so events are never lost silently.

declare module "@threadify/webhooks" {
  export interface WebhookEvents {}

  export type KnownWebhookEvent = keyof WebhookEvents extends never
    ? ` + "`${string}.${string}`" + `
    : Extract<keyof WebhookEvents, string> | (` + "`${string}.${string}`" + ` & {});

  export type WebhookPayloadFor<E extends string> = E extends keyof WebhookEvents
    ? WebhookEvents[E]
    : Record<string, any>;

  export type WebhookStepStatus = "success" | "failed" | "error" | "in_progress";

  export type WebhookThreadMatch =
    | {
        ref: string;
        value: string;
        rulebook?: string;
        label?: string;
      }
    | {
        key: string;
        rulebook?: string;
        label?: string;
      }
    | {
        rulebook?: string;
        label?: string;
      };

  export interface WebhookEvent<E extends string = string> {
    readonly id: string;
    readonly name: E;
    readonly service: string;
    readonly event: E extends ` + "`${string}.${infer Rest}`" + ` ? Rest : string;
    readonly body: WebhookPayloadFor<E>;
    readonly headers: Readonly<Record<string, string>>;
    readonly raw: Readonly<Record<string, any>>;
  }

  export interface WebhookStepResult {
    skip?: never;
    step: string;
    status?: WebhookStepStatus;
    thread?: WebhookThreadMatch;
    context?: Record<string, unknown>;
    refs?: Record<string, string>;
  }

  /** Ignores the event on purpose, with a reason. No thread or step is recorded, and it is not retried. */
  export interface WebhookSkipResult {
    skip: string;
    step?: never;
  }

  export type WebhookResult = WebhookStepResult | WebhookSkipResult;

  type EventUnion<On> = On extends readonly (infer Item)[]
    ? Extract<Item, string>
    : Extract<On, string>;

  type DistributedWebhookEvent<E extends string> = E extends string ? WebhookEvent<E> : never;

  export interface WebhookOptions<
    On extends readonly [KnownWebhookEvent, ...KnownWebhookEvent[]] | KnownWebhookEvent,
  > {
    description?: string;
    on: On;
    handle(event: DistributedWebhookEvent<EventUnion<On>>): WebhookResult;
  }

  export interface WebhookDefinition {
    readonly name: string;
    readonly description: string;
    readonly events: readonly string[];
  }

  export function webhook<
    const On extends readonly [KnownWebhookEvent, ...KnownWebhookEvent[]] | KnownWebhookEvent,
  >(name: string, options: WebhookOptions<On>): WebhookDefinition;
}
`
