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

A Notification is one row. Its `spec.kind` is one of EVENT, QUOTA, METER,
BILLING, or ANNOUNCEMENT. METER and BILLING have no producers yet; the kind
exists so metering and billing can publish without another contract change.

Severity carries meaning, not urgency theater:

- `info` — a state change. Nothing to do. Example: a compute instance became
  ready.
- `warning` — pressure or misconfiguration. Act soon. Example: quota usage
  crossed a threshold, or a quota request was denied.
- `critical` — something failed. Act now. Example: provisioning failed.

An inbox row starts `state = UNREAD`. Reading sets `state = READ`. Dismissing
deletes the row. Both act on the row's recipient only.

## Who gets what

Producers decide recipients. Nobody configures their way into an inbox.

| Event | Recipients |
|---|---|
| Resource lifecycle (provisioning, ready, failed) | The resource's creator |
| Quota threshold crossed | The tenant's tenant-admins |
| Quota request decided (approved or denied) | The request's creator |
| Announcement | Every existing user of the scope (see below) |
| Billing failure | No producer yet |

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
3. osac-notifications validates the event (source and kind must be granted,
   announcements are rejected on Kafka), stores a durable intent row, matches
   subscriptions, and creates one inbox row per `USER` recipient through the
   private API. Permanent failures go to `osac.notifications.dlq.<tenant>`.
4. The UI lists rows through the public API. A regular user sees only the rows
   addressed to them, including their announcement copies. Each admin class
   sees only the masters of the scope it manages — platform admins the
   platform masters, tenant admins the tenant masters of their tenants —
   which is what the broadcasts panel lists. Nobody sees another user's rows.

The CloudEvent on the wire:

```json
{
  "specversion": "1.0",
  "type": "osac.notification.quota.warning",
  "source": "osac-fulfillment",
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

Four event types are published today:

- `osac.notification.event.resource_provisioning`, `resource_ready`, and
  `resource_failed` — lifecycle of compute instances, clusters, and bare metal
  instances.
- `osac.notification.quota.warning` — a threshold was crossed.
- `osac.notification.quota.request_decision` — a limit request was approved
  (`info`) or denied (`warning`).
- `osac.notification.announcement.<name>` — announcements, which enter through
  the admin API only and never through Kafka.

## Announcements

An announcement is a master row plus one copy per user. An admin creates the
master through the public API: tenant admins manage tenant announcements,
platform admins manage platform announcements. The master has no recipient and
appears only in admin lists; every recipient sees their copy.

On create, the server fans out in the same transaction: tenant scope reaches
every user of the tenant, platform scope reaches every user of the platform.
Each copy is a normal inbox row with `spec.recipient_id` set to the user's
username, `spec.state = UNREAD`, and the internal annotation
`osac.notifications/source-announcement` naming the master. The copy lives in
the recipient's tenant, so reading and dismissing it stays inside the
recipient's own visibility; only the master is shared-tenant. The annotation
is internal; create strips it from caller input.

Consequences:

- No backfill. A user created after an announcement does not see it.
- No expiry.
- Deleting the master removes every copy in the same transaction, so no reader
  keeps a dangling row.
- Reading or dismissing a copy touches only that copy. The master survives.

## Preferences

Today a preference is a tenant webhook route: a NotificationSubscription with
a webhook channel, a CEL filter, and a paused flag. Matching events are POSTed
to the target with a Standard Webhooks signature; the signing secret is
returned once on create. Failures pause the route automatically.

Preferences are tenant-scoped. User-scoped preferences and Slack or email
channels are future work; the name anticipates them.

## CEL filters and matching

Filters are CEL boolean expressions over a Notification bound as `this`.
Subscriptions match with cel-go; the API's List translates the same expression
shapes to SQL.

Available fields include `this.spec.kind`, `this.spec.severity`,
`this.spec.type`, `this.spec.title`, `this.spec.source`,
`this.spec.object.<type>.id`, `this.spec.details` keys, and the metadata
fields. Kind and severity compare as enum integers. Only lifecycle events
carry `spec.object`.

The environment has no `has()` macro, and an unset oneof arm reads as a zero
value:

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
