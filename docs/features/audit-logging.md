# Audit logging

The Fulfillment Service records selected public and private API calls. Each
captured call produces a `PENDING` request event and a response event with the
handler's gRPC status, such as `OK` or `PermissionDenied`, correlated by
`request_id`. An `OK` outcome means the handler returned without error, not
that the transaction committed or provisioning finished. A later commit
failure can still return an error to the caller.

## Captured activity

- Mutation methods, such as Create, Update, and Delete, that create resources,
  change their configuration, or request their removal.
- Sensitive calls, such as Secret Get and List, and public AuditRecords List.
- Other GET calls returning `Unauthenticated` or `PermissionDenied` after
  reaching the audit interceptor.

Successful ordinary GET calls, health checks, and gRPC reflection are excluded.
Authentication and request schema validation run before capture; requests
rejected there, including invalid bearer tokens, do not produce audit records.
Authorization and reference validation run after capture, so rejected mutations
are still recorded.

Records contain an event timestamp, API method, outcome, owning tenant, actor
snapshot, and a target reference when available. They do not contain request or
response bodies, credentials, or free-text errors. Platform-scoped calls belong
to the actor's home tenant when known; other calls use the authorized tenant,
falling back to `system`.

## Storage and delivery

The gRPC server publishes protobuf records asynchronously to
`osac.audit.<owning-tenant>`. A separate `fulfillment-audit-consumer` deployment
persists them in PostgreSQL for the read-only API. Records appear only after
consumption; repeated Kafka deliveries are deduplicated by record ID.

Publication does not block API calls. The in-memory queue is bounded, retries
are limited, and records can be lost on queue overflow, publication failure, or
process termination. Audit logging is not a guaranteed complete history.
New audit topics have one partition, replication factor one, and
`retention.ms=-1`; review storage and replication with the Kafka administrator.

See [Managing audit records](../guides/admin/audit-logging.md) for access,
queries, and deployment settings. The
[API contract](../../proto/private/osac/private/v1/audit_records_service.proto)
and [capture implementation](../../fulfillment-service/internal/servers/audit/audit_interceptor.go)
define the available behavior.
