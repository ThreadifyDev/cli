# Threads, refs, and lifecycle

Attach string entity references (`refs` / `addRefs`) so threads are searchable and linked to entity profiles, join or invite across teams with signed invite tokens, and end threads once a workflow is done (ended threads reject new steps—always call `complete`/`close`/`cancel` **after** the final step finishes returning, never inside a step callback; use a new key for a new run).

## JavaScript / TypeScript

```ts
// Options apply on creation only; add references discovered later with addRefs (string values only).
const thread = await conn.thread(`order:${order.id}`, {
  label: `Order ${order.id}`,
  rulebook: 'orders',
  refs: { order_id: String(order.id), customer_id: String(order.customerId) },
  tags: ['checkout'],
});
await thread.addRefs({ shipment_id: String(shipment.id) });
// Attach an additional rulebook mid-flight once runtime context (e.g. region) is known:
await thread.attachRulebook('eu-gdpr', { reason: 'Billing country is DE' });

// Join by same-team thread ID, or invite/join another team with a signed token.
const sameTeam = await conn.join(threadId);
const invite = await thread.inviteParty({ role: 'carrier', accessLevel: Threadify.FOR_PARTICIPANT });
const partnerThread = await conn.join(invite.token);

// Finish the thread: complete() -> "completed", cancel() -> "cancelled".
await thread.complete('Order fulfilled');
// await thread.cancel('Customer cancelled');
```

## Python

Note: Python uses `thread.close(...)` (not `cancel`) to mark a thread `cancelled`.

```python
# Options apply on creation only; add references discovered later with add_refs (string values only).
thread = await conn.thread(
    f"order:{order.id}",
    {
        "label": f"Order {order.id}",
        "rulebook": "orders",
        "refs": {"order_id": str(order.id), "customer_id": str(order.customer_id)},
        "tags": ["checkout"],
    },
)
await thread.add_refs({"shipment_id": str(shipment.id)})
# Attach an additional rulebook mid-flight once runtime context (e.g. region) is known:
await thread.attach_rulebook("eu-gdpr", reason="Billing country is DE")

# Join by same-team thread ID, or invite/join another team with a signed token.
same_team = await conn.join(thread_id=thread_id)
invite = await thread.invite_party(InviteOptions(role="carrier", access_level=Threadify.FOR_PARTICIPANT))
partner_thread = await conn.join(token=invite.token)

# Finish the thread: complete() -> "completed", close() -> "cancelled".
await thread.complete("Order fulfilled")
# await thread.close("Customer cancelled")
```

## Go

```go
// Options apply on creation only; add references discovered later with AddRefs (string values only).
thread, err := conn.Thread(ctx, "order:"+order.ID, threadify.ThreadOptions{
    Label:    "Order " + order.ID,
    Rulebook: "orders",
    Refs:     map[string]string{"order_id": order.ID, "customer_id": order.CustomerID},
    Tags:     []string{"checkout"},
})
if err != nil {
    return err
}
_ = thread.AddRefs(ctx, map[string]string{"shipment_id": shipment.ID})
// Attach an additional rulebook mid-flight once runtime context (e.g. region) is known:
_, _ = thread.AttachRulebook(ctx, "eu-gdpr", "Billing country is DE")

// Join by same-team thread ID, or invite/join another team with a signed token.
sameTeam, err := conn.Join(ctx, threadify.WithJoinThreadID(threadID))
invite, err := thread.InviteParty(ctx, threadify.InviteOptions{Role: "carrier", AccessLevel: threadify.ForParticipant})
partnerThread, err := conn.Join(ctx, threadify.WithJoinToken(invite.Token))
_, _, _ = sameTeam, invite, partnerThread

// Finish the thread: Complete() -> "completed", Cancel() -> "cancelled".
_, err = thread.Complete(ctx, "Order fulfilled")
// _, err = thread.Cancel(ctx, "Customer cancelled")
```
