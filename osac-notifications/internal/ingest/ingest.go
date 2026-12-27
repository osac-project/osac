/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package ingest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/osac-project/osac/osac-notifications/internal/cevent"
	"github.com/osac-project/osac/osac-notifications/internal/dlq"
	"github.com/osac-project/osac/osac-notifications/internal/fanout"
	"github.com/osac-project/osac/osac-notifications/internal/grant"
	"github.com/osac-project/osac/osac-notifications/internal/intent"
)

// Outcome describes how a Kafka message was handled for offset commit.
type Outcome int

const (
	// Accepted means the intent is durable and the Kafka offset may be committed.
	Accepted Outcome = iota
	// Rejected means no intent was stored (validation or permanent input error).
	// The offset commits after a best-effort DLQ write, even if that write fails.
	Rejected
)

// Ingest validates CloudEvents, stores intents, and best-effort fans out.
type Ingest struct {
	logger    *slog.Logger
	grants    grant.Map
	intents   intent.Intents
	processor *fanout.Processor
	dlq       dlq.Publisher
}

// New builds an ingest pipeline.
func New(logger *slog.Logger, grants grant.Map, intents intent.Intents, processor *fanout.Processor,
	deadLetter dlq.Publisher) *Ingest {
	if logger == nil {
		logger = slog.Default()
	}
	if grants == nil {
		grants = grant.DefaultMap
	}
	if deadLetter == nil {
		deadLetter = dlq.Nop{}
	}
	return &Ingest{logger: logger, grants: grants, intents: intents, processor: processor, dlq: deadLetter}
}

// Handle validates, stores a durable intent, and best-effort fans out.
// Accepted allows Kafka commit while pending fan-out is drained asynchronously.
func (i *Ingest) Handle(ctx context.Context, topic string, body []byte) (Outcome, error) {
	// Step 1: Validate CE payload.
	accepted, err := cevent.Validate(topic, body, i.grants)
	if err != nil {
		i.logger.InfoContext(ctx, "Rejected notification CloudEvent",
			slog.String("topic", topic),
			slog.Any("error", err),
		)
		tenant, _ := cevent.TenantFromTopic(topic)
		if tenant == "" {
			tenant = "unknown"
		}
		// Best-effort DLQ; always reject so a DLQ outage cannot stall the partition.
		if dlqErr := i.dlq.Publish(ctx, tenant, body, err.Error()); dlqErr != nil {
			i.logger.ErrorContext(ctx, "Failed to DLQ rejected notification",
				slog.String("topic", topic),
				slog.String("tenant", tenant),
				slog.Any("error", dlqErr),
			)
		}
		return Rejected, nil
	}

	// Step 2: Accept the CE (intent) request.
	result, err := i.intents.AcceptIntent(ctx, accepted)
	if err != nil {
		if permanentInputError(err) {
			i.logger.InfoContext(ctx, "Rejected notification intent with permanent input error",
				slog.String("tenant", accepted.Tenant),
				slog.String("source", accepted.Source),
				slog.String("id", accepted.ID),
				slog.Any("error", err),
			)
			if dlqErr := i.dlq.Publish(ctx, accepted.Tenant, body, err.Error()); dlqErr != nil {
				i.logger.ErrorContext(ctx, "Failed to DLQ permanent input reject",
					slog.String("tenant", accepted.Tenant),
					slog.String("source", accepted.Source),
					slog.String("id", accepted.ID),
					slog.Any("error", dlqErr),
				)
			}
			return Rejected, nil
		}
		return 0, fmt.Errorf("store intent: %w", err)
	}
	if result == intent.Completed || result == intent.Failed {
		// Step 2b: Already terminal — skip fan-out; Kafka may commit.
		i.logger.DebugContext(ctx, "Duplicate notification intent already terminal; skipping fan-out",
			slog.String("tenant", accepted.Tenant),
			slog.String("source", accepted.Source),
			slog.String("id", accepted.ID),
		)
		return Accepted, nil
	}

	// Step 3: Process fanout for notification inbox.
	if result == intent.Pending {
		rec, ok, err := i.intents.Get(ctx, accepted.Tenant, accepted.Source, accepted.ID)
		if err != nil {
			return 0, fmt.Errorf("load pending intent: %w", err)
		}
		if !ok {
			return 0, fmt.Errorf("load pending intent: %w", intent.ErrNotFound)
		}
		stored, err := rec.ToAccepted()
		if err != nil {
			return 0, fmt.Errorf("rebuild pending intent: %w", err)
		}
		return Accepted, i.processor.Intent(ctx, i.intents, stored, rec.Payload)
	}

	return Accepted, i.processor.Intent(ctx, i.intents, accepted, body)
}

// permanentInputError detects non-retryable Postgres/input errors from AcceptIntent.
func permanentInputError(err error) bool {
	if err == nil {
		return false
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		// Class 22: data exception (e.g. 22003 numeric overflow on JSONB).
		if len(pgErr.Code) >= 2 && pgErr.Code[:2] == "22" {
			return true
		}
		// 54000: program_limit_exceeded (e.g. btree index tuple too large).
		if pgErr.Code == "54000" {
			return true
		}
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unsupported unicode") ||
		strings.Contains(msg, "invalid input") ||
		strings.Contains(msg, "cannot convert") ||
		strings.Contains(msg, "numeric value out of range") ||
		strings.Contains(msg, "index row requires")
}
