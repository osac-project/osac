# Managing audit records

**Audience:** Platform administrators and authorized tenant audit readers.

For captured activity, record contents, and delivery limits, see
[Audit logging](../../features/audit-logging.md).

## Deployment

The current [OSAC platform chart](../../../osac-installer/charts/osac/values.yaml)
enables both `service.audit.producer.enabled` and
`service.audit.consumer.enabled`. It provisions separate Kafka identities for
publication and consumption, and a dedicated database identity for the consumer.
The standalone Fulfillment chart enables the producer but disables the consumer
by default; it requires explicit connection settings.
Missing or unusable publisher configuration can prevent the gRPC server from
starting while audit publication is enabled.

Audit connections are separate from `service.kafka.connection`:

- `service.audit.producer.kafka.connection`: publisher credentials.
- `service.audit.consumer.kafka.connection`: read-only Kafka consumer credentials.
- `service.audit.consumer.database.connection`: consumer database credentials.

For an external broker, configure the
[audit Kafka connections](../installation/kafka-configuration.md#audit-logging).
Disabling the producer stops new capture; disabling only the consumer stops
database ingestion, not publication or access to stored records.

## Access

Reading requires permission for `osac.public.v1.AuditRecords/List`. The seeded
`cloud-provider-admin`, `cloud-provider-reader`, and `tenant-admin` roles include
it; `tenant-reader` does not. Use existing
[RoleBindings](../tenant-identity-and-access-guide.md#flow-6--rolebinding-tenant-admin)
to assign roles.

Tenant-scoped readers see records owned by their authorized tenant across all
projects. Platform-scoped readers see all owning tenants. Filters cannot expand
that scope. Ownership follows the caller's attribution, not necessarily the
target resource's tenant.

## Read records

From any working directory, use `curl` with a trusted API certificate and an
authorized bearer token already loaded into `TOKEN`. Set `OSAC_API` to the HTTPS
API base URL, for example `https://api.example.com`. Do not print or save tokens
in shared logs.

```bash
curl --fail-with-body --silent --show-error --get \
  --header "Authorization: Bearer ${TOKEN}" \
  --data-urlencode 'limit=100' \
  --data-urlencode 'offset=0' \
  --data-urlencode "filter=this.action == '/osac.public.v1.Clusters/Create'" \
  "${OSAC_API}/api/fulfillment/v1/audit_records"
```

The response contains `items`, `size`, and `total`. Increase `offset` to read
further pages. Pages are not a stable snapshot: late-arriving records can be
missed or repeated between requests. To correlate a call's events, filter by
`this.request_id == 'REQUEST_ID'`, substituting a returned request ID.
See [Filter expressions](../../../fulfillment-service/docs/FILTER.md) for CEL
syntax. The API provides List only, not Get, Create, Update, or Delete.

If expected records are absent, check the `fulfillment-grpc-server` and
`fulfillment-audit-consumer` deployment logs in the OSAC namespace, Kafka ACLs,
and the consumer database connection. Allow for asynchronous ingestion and
check whether the call is [captured](../../features/audit-logging.md#captured-activity);
pod readiness alone does not prove delivery.
