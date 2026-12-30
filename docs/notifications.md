# Notifications

Notifications tell people what changed in their infrastructure. One model
serves the inbox in the UI and the tenant webhook routes: a producer decides
who should hear about an event, fulfillment-service publishes a CloudEvent,
and osac-notifications turns it into inbox rows and webhook deliveries.

Contracts live in
[`../proto/private/osac/private/v1/notification_type.proto`](../proto/private/osac/private/v1/notification_type.proto)
and
[`../proto/private/osac/private/v1/notification_subscription_type.proto`](../proto/private/osac/private/v1/notification_subscription_type.proto).
The implementation lives in
[`../fulfillment-service/internal/servers/`](../fulfillment-service/internal/servers/)
and [`../osac-notifications/`](../osac-notifications/README.md).

## The model

A Notification is one row. Its `spec.kind` is one of EVENT, QUOTA, BILLING, or
ANNOUNCEMENT. The event type string follows the pattern
`osac.notification.<kind>.<name>`: the `<kind>` segment matches `spec.kind`
(for example `osac.notification.quota.warning`), and `<name>` is the producer's
event name.

Severity carries meaning, not urgency theater:

- `info` — a state change. Nothing to do. Example: a compute instance became
  ready.
- `warning` — pressure or misconfiguration. Act soon. Example: quota usage
  crossed a threshold, or a quota request was denied.
- `critical` — something failed. Act now. Example: provisioning failed.

An inbox row starts `state = UNREAD`. Reading sets `state = READ`. Dismissing
deletes the row. Both act on the row's recipient only.

## Bulk operations

The UI marks a whole inbox read, and the drawer's clear-all dismisses a whole
view, in one call: `Update` and `Delete` accept an optional CEL `filter`. When
it is set, the operation applies to every notification the filter matches
inside the caller's visibility, in one SQL statement.

For `Update`, the masked change — only `spec.state` is mutable — applies to
every matching row. The response reports the number of updated rows in `count`
and carries no object.

```cel
// Mark everything not opened yet:
this.spec.state == 1
```

Bulk mode has no single object, so the optimistic-concurrency `lock` does not
apply, and the update mask must name `spec.state`.

For `Delete`, every matching row is deleted and archived the way a one-by-one
dismissal is, and `count` reports how many went.
Dismiss is a delete — the state enum has no "dismissed" state — so the drawer
clears a filtered view with one call:

```cel
// Clear everything not opened yet:
this.spec.state == 1
```

Both operations run under the same visibility rules as List: a regular user
touches only their own rows, including their announcement copies, and each
admin class only the scope it manages. Master announcements never match —
like the single-object update, they do not support update, and only the
single-object delete may remove them, because it also removes their copies;
a bulk delete preserves every master and never cascades through one to its
copies. An announcement copy that matches the filter on its own is deleted
like any other row. Rows outside the caller's visibility are neither counted
nor touched.

Without a filter, `Update` and `Delete` behave exactly as before: one object
by `id`, `lock` honored, the updated object returned.

REST callers reach the bulk forms through the collection paths, the same
`/api/fulfillment/v1/notifications` that `List` reads. The single-object
bindings stay on the member paths, `/api/fulfillment/v1/notifications/{id}`:

- Bulk update: `PATCH /api/fulfillment/v1/notifications` with the whole
  request in the body — `filter`, `updateMask`, and the change — and the
  response reports `count` and carries no object.
- Bulk delete: `DELETE /api/fulfillment/v1/notifications?filter=...` with
  the filter as a query parameter, the way `List` carries its filter, and
  the response reports `count`.

The private API mirrors both under `/api/private/v1/notifications`.

## Who gets what

Producers decide recipients. Nobody configures their way into an inbox.

| Event | Recipients |
|---|---|
| Object lifecycle (provisioning, ready, failed) | The object's creator |
| Quota threshold crossed | The tenant's tenant-admins |
| Quota request decided (approved or denied) | The request's creator |
| Announcement | Every user of the scope when the pipeline fans out (see below) |

A recipient is always a login username. The inbox matches `spec.recipient_id`
against the caller's login, so producers resolve user ids to logins before
addressing an event. Attribution stores a creator as the user's id when a User
row backs the caller and the subject name otherwise (a service account, a
system user, a login without a User row); the same resolution covers both.
Tenant-admin recipients are resolved through the live `role_bindings` data and
the users table, never through the binding's sanitized reference name. An
event with zero recipients is still valid while subscription matching is
enabled; it produces deliveries but no inbox rows.

## From producer to inbox

1. A fulfillment server writes one row into `notification_outbox`, in the same
   transaction as the change it describes. A failed enqueue fails the change.
2. `NotificationOutboxPublisher` drains the table every few seconds and
   publishes one CloudEvent per row to the Kafka topic
   `osac.notifications.<tenant>`.
3. osac-notifications validates the event (source and kind must be granted),
   stores a durable intent row, matches subscriptions, and creates one inbox
   row per `USER` recipient through the private API. Permanent failures go to
   `osac.notifications.dlq.<tenant>`. Announcements ride the same pipeline:
   the grant rule resolves their recipients from the scope (tenant scope →
   the tenant's users, platform scope → all users) and creates one linked copy
   per user.
4. The UI lists rows through the public API. A regular user sees only the rows
   addressed to them, including their announcement copies. Each admin class
   sees only the masters of the scope it manages — platform admins the
   platform masters, tenant admins the tenant masters of their tenants —
   which is what the broadcasts panel lists. Nobody sees another user's rows.

The CloudEvent on the wire:

```json
{
  "specversion": "1.0",
  "id": "019a3f2e-8b1c-7c5a-9f0b-3a2b1c4d5e6f",
  "source": "osac-fulfillment",
  "type": "osac.notification.quota.warning",
  "time": "2026-12-24T09:30:00Z",
  "datacontenttype": "application/json",
  "osactenant": "acme",
  "kind": "quota",
  "severity": "warning",
  "osacmatchsubscriptions": true,
  "data": {
    "title": "Quota usage of compute.vcpus is at 90%",
    "recipients": [{"type": "user", "id": "alice"}],
    "details": {"dimension": "compute.vcpus", "percent": "90"}
  }
}
```

Ingest validation requires `specversion` to be `1.0`, `id` and `source` to be
non-empty and at most 1024 bytes each, `type` and `time` to be set, the
`osactenant` extension to match the topic's tenant, the `kind` extension to be
set, and `severity` to be one of `info`, `warning`, or `critical`. The `type`
must match `osac.notification.<kind>.<name>` with its `<kind>` segment equal
to the `kind` extension, and `data.title` must be non-empty. `datacontenttype`
is never checked. The grant check and the recipient requirement are described
above; the announcement envelope is described below.

## Announcements

An announcement is a master row plus one copy per user. An admin creates the
master through the public API: tenant admins manage tenant announcements,
platform admins manage platform announcements. A master requires a
`metadata.name`, so a retried create lands on the same row instead of
duplicating the announcement. The master has no recipient and appears only in
admin lists; every recipient sees their copy.

Creating a master writes one `announcement`-kind CloudEvent to
`notification_outbox` in the same transaction — no copies are created inline.
The event carries no recipients; the pipeline's grant rule resolves them from
the scope: tenant scope reaches every user of the tenant, platform scope
reaches every user of the platform. Announcements never match webhook
subscriptions, so their events always carry `osacmatchsubscriptions: false`
and a `data.announcement` envelope naming the master id and the scope.
Creation is asynchronous and at-least-once: the copies appear moments after
the create, and a retried fan-out adds no duplicates because every copy keeps
a deterministic name.

Each copy is a normal inbox row with `spec.recipient_id` set to the user's
username and `spec.state = UNREAD`. The copy lives in the recipient's tenant,
so reading and dismissing it stays inside the recipient's own visibility; only
the master is shared-tenant. The pipeline stores each copy together with its
`notification_announcement_copies` link row — the private Create it calls
carries the master id — and deleting the master removes every copy through
that link.

Consequences:

- No backfill. A user created after the pipeline resolved the announcement's
  recipients does not see it.
- No expiry.
- Deleting the master removes every copy in the same transaction, so no reader
  keeps a dangling row.
- Reading or dismissing a copy touches only that copy. The master survives.

## Preferences

Today a preference is a tenant webhook route: a NotificationSubscription with
a webhook channel, a CEL filter, and a paused flag. Matching events are POSTed
to the target with a Standard Webhooks signature; the signing secret is
returned once on create. Failures retry with a growing backoff (5s, 30s, 2m,
10m, 30m, 1h, then hourly); a route whose deliveries keep failing pauses
automatically after five sustained days of failure.

Preferences are tenant-scoped. User-scoped preferences and Slack or email
channels are future work; the name anticipates them.

## CEL filters and matching

Filters are CEL boolean expressions over a Notification bound as `this`.
Subscriptions match with cel-go; the API's List and bulk Update translate the
same expression shapes to SQL.

Available fields include `this.spec.kind`, `this.spec.severity`,
`this.spec.type`, `this.spec.title`, `this.spec.source`,
`this.spec.object.<type>.id`, `this.spec.details` keys, and the metadata
fields. Kind and severity compare as enum integers. Only lifecycle events
carry `spec.object`. Of the metadata fields, subscription matching populates
only `metadata.tenant`, building `this` from the CloudEvent: a filter on any
other metadata field reads an empty value. The full metadata is available in
List filters only.

Subscription matching has no `has()` macro, and an unset oneof arm reads as a
zero value. The List translator supports `has()`.

```cel
// Every cluster of the tenant, any severity:
this.spec.object.cluster.id != ""
// One specific virtual machine, failures only:
this.spec.object.compute_instance.id == "vm-42" && this.spec.severity == 3
```

String search in List is case-insensitive: `contains`, `startsWith`, and
`endsWith` translate to case-insensitive SQL matches, so
`this.spec.title.contains("QUOTA")` lists a row titled `Quota usage at 90%`.
Enum and equality filters stay exact, and an absent string field reads as the
empty string in both engines. Subscription matching is case-sensitive today: a
preference filter `this.spec.title.contains("quota")` does not match that row.
