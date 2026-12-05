# Entity-profile outcomes

Use entity profiles to make Threads navigable around a real business entity—a
customer, merchant, order, account, device, shipment, or another durable subject.

## Define identity first

Choose:

- a clear plural profile-type name such as `Customers` or `Merchants`;
- one to five Thread reference keys that can identify the entity, such as
  `customer_id`, `crm_contact_id`, or `merchant_id`;
- a short description of the workflows grouped by that identity.

Prefer stable external identifiers. Do not use mutable display names, email
addresses, statuses, or transaction-specific values as identity keys unless the
business explicitly treats them as durable identifiers.

Create a reviewable YAML declaration:

```yaml
name: Customers
type: [customer_id, crm_contact_id]
description: Customer delivery history across ordering and support workflows
```

The keys in `type` are Thread ref keys that can associate executions with this
entity category; they are not fields copied onto the profile itself.

## Save the profile type

```sh
threadify profile-types create --file customers.yaml
threadify profile-types list
```

Capture the returned profile-type ID. Confirm that the stored name, description,
and identity keys match the intended entity before creating explicit profiles.

The CLI creates basic profile types. Custom metric definitions, profile-type
updates, and archiving remain Web API or UI workflows.

### Team scoping

Every entity profile type is owned by one team:

- Non-admins create and view profile types and profiles only within their own
  team.
- Automatic profile creation from thread refs only populates profile types
  owned by a team on that thread.
- Admins see across all teams (run `threadify teams list` to inspect teams) and
  can move a profile type to another team in the dashboard or via
  `PUT /v1/entity-profile-types/:slug/team`, provided the destination team does
  not already define a profile type with the same ref keys.

## Create or update an explicit profile

Use the profile-type ID, the canonical entity reference value, and a human label:

```sh
threadify profiles create \
  --type-id TYPE_ID \
  --ref-value CUST-001 \
  --name 'Jane Doe'
```

This is an upsert: the same profile type and reference value keeps its ID and
updates its display name. Verify the result by ID or by type and reference:

```sh
threadify profiles get --id PROFILE_ID
threadify profiles get --type Customers --ref-value CUST-001
threadify profiles history --id PROFILE_ID
```

## Associate Threads automatically

Once a profile type exists, Threads carrying a matching ref key and entity value
can create or update the profile association asynchronously:

```sh
threadify threads resolve --thread-key order:ORD-1001 \
  --label 'Order ORD-1001' \
  --refs '{"order_id":"ORD-1001","customer_id":"CUST-001"}'
```

Allow a short delay before querying a newly derived profile. Confirm both the
profile and its Thread history rather than assuming the asynchronous projection
has completed.

Completion means the entity has an intentional identity model, the profile type
is stored, the requested profile exists under a stable ID, and matching Threads
can be retrieved through that profile's history.
