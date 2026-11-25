# osac-notifications

## Build and test

```bash
go build ./cmd/osac-notifications
go test ./...
```

## Scope

See [README.md](README.md) for runtime behavior, flags, and DLQ handling.

Current story coverage: Kafka ingest validation, grant map, `notification_intent`
dedupe, USER recipient inbox fan-out, and DLQ for validation rejects / permanent
fan-out failures. Webhook delivery and installer chart/ACLs are later stories.
