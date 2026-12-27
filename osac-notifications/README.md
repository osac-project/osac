# osac-notifications

Consumes CloudEvents from `osac.notifications.<tenant>`, validates them, stores
a durable `notification_intent` row for dedupe, and creates inbox
`Notification` objects through the fulfillment-service private API.

Validation rejects and permanent fan-out failures are written to
`osac.notifications.dlq.<tenant>` on a best-effort basis: if DLQ publish fails,
ingest logs the error and still advances the consumer offset, so the event may
not appear in the DLQ. Permanent fan-out failures also set intent
`status=failed`.

Fulfillment auth prefers OAuth2 `client_credentials` (same as CSI/operator) so
access tokens refresh for the process lifetime. A static
`--fulfillment-token` / `FULFILLMENT_TOKEN` works with TLS or plaintext; plaintext
is intended for local use.

Topic discovery matches metering adapters: refresh metadata, filter by the
`osac.notifications.<tenant>` prefix, and bound consume sessions so new tenant
topics are rediscovered.

## Run

Local plaintext Kafka (TLS off), static token:

```bash
KAFKA_TLS_ENABLED=false go run ./cmd/osac-notifications \
  --kafka-brokers localhost:9092 \
  --db-url postgres://... \
  --fulfillment-grpc localhost:8000 \
  --fulfillment-grpc-plaintext \
  --fulfillment-token "$TOKEN"
```

Cluster-style client_credentials (set brokers via flag or `KAFKA_BROKERS`):

```bash
go run ./cmd/osac-notifications \
  --kafka-brokers kafka.example.com:9093 \
  --db-url postgres://... \
  --fulfillment-grpc fulfillment.example.com:443 \
  --fulfillment-client-id osac-notifications \
  --fulfillment-client-secret-file /run/secrets/client-secret \
  --fulfillment-issuer-url https://keycloak.example.com/realms/osac
```

## Kafka TLS / SASL

TLS is enabled by default (same as metering). For cluster Kafka, set:

| Flag / env | Purpose |
|---|---|
| `--kafka-tls` / `KAFKA_TLS_ENABLED` | TLS on/off (`false` disables; default enabled) |
| `--kafka-tls-ca-cert` / `KAFKA_TLS_CA_CERT` | CA cert path (empty = system CAs) |
| `--kafka-sasl-username` / `KAFKA_SASL_USERNAME` | SCRAM-SHA-512 username |
| `--kafka-sasl-password-file` / `KAFKA_SASL_PASSWORD_FILE` | Path to password file (required when username is set) |

SASL requires TLS. Password is always read from a file, never from an env var.
