/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package drain

import (
	"context"
	"log/slog"
	"time"

	"github.com/osac-project/osac/osac-notifications/internal/fanout"
	"github.com/osac-project/osac/osac-notifications/internal/intent"
)

const defaultBatch = 100

// Drain finishes pending notification_intent rows after Kafka commit-after-intent.
type Drain struct {
	logger    *slog.Logger
	intents   intent.Intents
	processor *fanout.Processor
	batch     int
	interval  time.Duration
}

// New builds a pending-intent drain loop.
func New(logger *slog.Logger, intents intent.Intents, processor *fanout.Processor, interval time.Duration) *Drain {
	if logger == nil {
		logger = slog.Default()
	}
	if interval <= 0 {
		interval = 5 * time.Second
	}
	return &Drain{
		logger:    logger,
		intents:   intents,
		processor: processor,
		batch:     defaultBatch,
		interval:  interval,
	}
}

// Run repeatedly drains pending intents until ctx is cancelled.
func (d *Drain) Run(ctx context.Context) {
	ticker := time.NewTicker(d.interval)
	defer ticker.Stop()
	for {
		if err := d.DrainBatch(ctx); err != nil && ctx.Err() == nil {
			d.logger.ErrorContext(ctx, "Intent drain pass failed", slog.Any("error", err))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// DrainBatch claims up to one batch of pending intents and fans each out to inboxes.
func (d *Drain) DrainBatch(ctx context.Context) error {
	if d == nil || d.intents == nil || d.processor == nil {
		return nil
	}
	return d.intents.ClaimPending(ctx, d.batch, d.processClaimed)
}

// processClaimed fans out each claimed record; store updates are per-row.
func (d *Drain) processClaimed(ctx context.Context, store intent.Intents, pending []intent.Record) error {
	for _, rec := range pending {
		if err := ctx.Err(); err != nil {
			return err
		}
		d.processRecord(ctx, store, rec)
	}
	return nil
}

func (d *Drain) processRecord(ctx context.Context, store intent.Intents, rec intent.Record) {
	accepted, err := rec.ToAccepted()
	if err != nil {
		d.logger.ErrorContext(ctx, "Corrupt pending intent, marked failed", recLog(rec, err)...)
		if failErr := d.processor.Fail(ctx, store, rec.Tenant, rec.Source, rec.ID, rec.Payload, err.Error()); failErr != nil {
			d.logger.ErrorContext(ctx, "Failed to DLQ/mark bad payload intent", recLog(rec, failErr)...)
		}
		return
	}

	if err := d.processor.Intent(ctx, store, accepted, rec.Payload); err != nil {
		d.logger.ErrorContext(ctx, "Failed to DLQ/mark permanent fan-out failure", recLog(rec, err)...)
	}
}

func recLog(rec intent.Record, err error) []any {
	return []any{
		slog.String("tenant", rec.Tenant),
		slog.String("source", rec.Source),
		slog.String("id", rec.ID),
		slog.Any("error", err),
	}
}
