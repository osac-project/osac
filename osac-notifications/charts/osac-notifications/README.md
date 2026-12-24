# osac-notifications chart

Deploys the OSAC notifications service: one Deployment that consumes
lifecycle notification CloudEvents from the per-tenant
`osac.notifications.<tenant>` Kafka topics, stores a durable
`notification_intent` row for dedupe in the fulfillment database, and fans
accepted events out to tenant inbox `Notification` objects through the
fulfillment private API and to matching subscription webhooks. Validation
rejects and permanent fan-out failures are written to
`osac.notifications.dlq.<tenant>` on a best-effort basis.

## Values

See `values.yaml`. The notable groups:

- `replicaCount` — keep 1; the service is a single Kafka consumer group and
  the intent drain is not designed to race.
- `kafka.*` — bootstrap address and the Strimzi cluster name/namespace used
  for the KafkaUser. Override brokers to point at an external cluster.
- `database.urlSecret` — the Secret key read as the `DATABASE_URL` env var.
  `database.connection` projects the client certificate files the URL
  references.
- `fulfillment.*` — the private API dial address, the Keycloak issuer URL,
  and the credentials Secret used for the `client_credentials` token
  exchange.
- `podSecurityContext` — merged into the pod-level securityContext. The
  image runs as `65532:65532` and mounts the client secret group-readable
  (`defaultMode: 0440`), so platforms that assign no fsGroup (e.g. kind)
  must set `fsGroup: 65532` or the process cannot read the secret;
  OpenShift's restricted SCC assigns one, so the default is empty.

## KafkaUser and ACLs

The chart creates the Strimzi KafkaUser `osac-notifications` with
SCRAM-SHA-512 credentials in the Kafka cluster namespace. It may read and
describe the ingest topics under the notification topic prefix, create,
write, describe, and read the config of the dead-letter topics under that
same prefix, and read its own consumer group. It gets nothing else: it
cannot write an ingest topic or touch event or metering topics.

## No Service, no probes

The service exposes no HTTP or gRPC port of its own, so the chart deploys no
Service, no ServiceMonitor, and no liveness or readiness probe. A crashed
process is visible through container restarts; a metrics endpoint can be
added with the service code.

## Standalone lint

`helm lint charts/osac-notifications -f charts/osac-notifications/ci-values.yaml`
— the fixture supplies the `required` issuer URL the umbrella chart always
provides.
