# osac-notifications

## Build and test

```bash
go build ./cmd/osac-notifications
go test ./...
```

## Scope

See [README.md](README.md) for runtime behavior, flags, and DLQ handling.

Current story coverage:

- Kafka ingest validation, grant map, `notification_intent` dedupe, USER recipient
  inbox fan-out, and DLQ for validation rejects / permanent fan-out failures
- Subscription CEL match + webhook delivery worker (Standard Webhooks signing,
  SSRF checks, retries / retained / auto-pause)
- Installer chart/ACLs are a later story
