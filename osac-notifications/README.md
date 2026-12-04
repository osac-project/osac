# osac-notifications

Consumes CloudEvents from `osac.notifications.<tenant>`, validates them, stores
a durable `notification_intent` row for dedupe, and creates inbox
`Notification` objects through the fulfillment-service private API.

Validation rejects and permanent fan-out failures are written to
`osac.notifications.dlq.<tenant>`. Permanent fan-out failures also set intent
`status=failed`.

`--fulfillment-token` / `FULFILLMENT_TOKEN` is required.

Topic discovery matches metering adapters: refresh metadata, filter by the
`osac.notifications.<tenant>` prefix, and bound consume sessions so new tenant
topics are rediscovered.

## Run

Local plaintext Kafka (TLS off):

```bash
KAFKA_TLS_ENABLED=false go run ./cmd/osac-notifications \
  --kafka-brokers localhost:9092 \
  --db-url postgres://... \
  --fulfillment-grpc localhost:8000 \
  --fulfillment-grpc-plaintext \
  --fulfillment-token "$TOKEN"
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
