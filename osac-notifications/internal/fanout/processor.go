/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package fanout

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/osac-project/osac/osac-notifications/internal/cevent"
	"github.com/osac-project/osac/osac-notifications/internal/dlq"
	"github.com/osac-project/osac/osac-notifications/internal/intent"
)

// MaxFanOutAttempts is how many transient fan-out failures we tolerate before
// DLQ (~3 minutes at the default 5s drain interval).
const MaxFanOutAttempts = 36

// Processor fans out accepted intents and handles permanent vs transient failures.
type Processor struct {
	logger  *slog.Logger
	inbox   *Inbox
	matcher SubscriptionMatcher
	dlq     dlq.Publisher
}

// NewProcessor builds a Processor.
func NewProcessor(logger *slog.Logger, inbox *Inbox, deadLetter dlq.Publisher) *Processor {
	if logger == nil {
		logger = slog.Default()
	}
	if deadLetter == nil {
		deadLetter = dlq.Nop{}
	}
	return &Processor{logger: logger, inbox: inbox, dlq: deadLetter}
}

// WithMatcher attaches optional subscription matching after inbox fan-out.
func (p *Processor) WithMatcher(matcher SubscriptionMatcher) *Processor {
	if p != nil {
		p.matcher = matcher
	}
	return p
}

// Intent fans out accepted. On permanent fail it DLQs and MarkFailed (returning that
// error). On transient fail it records an attempt.
func (p *Processor) Intent(ctx context.Context, store intent.Intents, accepted *cevent.Accepted, payload []byte) error {
	dispatcher := NewDispatcher(p.inbox, p.matcher)
	if err := dispatcher.FanOut(ctx, accepted); err != nil {
		if Permanent(err) {
			p.logger.ErrorContext(ctx, "Permanent fan-out failure; writing DLQ and marking failed",
				slog.String("tenant", accepted.Tenant),
				slog.String("source", accepted.Source),
				slog.String("id", accepted.ID),
				slog.Any("error", err),
			)
			return p.Fail(ctx, store, accepted.Tenant, accepted.Source, accepted.ID, payload, err.Error())
		}
		attempts, recErr := store.RecordAttempt(ctx, accepted.Tenant, accepted.Source, accepted.ID)
		if recErr != nil {
			p.logger.ErrorContext(ctx, "Failed to record fan-out attempt; leaving intent pending",
				slog.String("tenant", accepted.Tenant),
				slog.String("source", accepted.Source),
				slog.String("id", accepted.ID),
				slog.Any("error", recErr),
			)
			return nil
		}
		if attempts >= MaxFanOutAttempts {
			reason := fmt.Sprintf("fan-out failed after %d attempts: %v", attempts, err)
			p.logger.ErrorContext(ctx, "Fan-out exhausted attempts; writing DLQ and marking failed",
				slog.String("tenant", accepted.Tenant),
				slog.String("source", accepted.Source),
				slog.String("id", accepted.ID),
				slog.Int("attempts", attempts),
				slog.Any("error", err),
			)
			return p.Fail(ctx, store, accepted.Tenant, accepted.Source, accepted.ID, payload, reason)
		}
		p.logger.ErrorContext(ctx, "Fan-out failed; leaving intent pending",
			slog.String("tenant", accepted.Tenant),
			slog.String("source", accepted.Source),
			slog.String("id", accepted.ID),
			slog.Int("attempts", attempts),
			slog.Any("error", err),
		)
		return nil
	}

	if err := store.MarkStatus(ctx, accepted.Tenant, accepted.Source, accepted.ID, intent.StatusCompleted); err != nil {
		p.logger.ErrorContext(ctx, "Failed to mark intent done after fan-out; will retry",
			slog.String("tenant", accepted.Tenant),
			slog.String("source", accepted.Source),
			slog.String("id", accepted.ID),
			slog.Any("error", err),
		)
	}
	return nil
}

// Fail publishes to DLQ and marks the intent failed (e.g. corrupt payload).
func (p *Processor) Fail(ctx context.Context, store intent.Intents, tenant, source, id string, payload []byte, reason string) error {
	if err := p.dlq.Publish(ctx, tenant, payload, reason); err != nil {
		return fmt.Errorf("dlq publish: %w", err)
	}
	if err := store.MarkStatus(ctx, tenant, source, id, intent.StatusFailed); err != nil {
		return fmt.Errorf("mark intent failed: %w", err)
	}
	return nil
}
