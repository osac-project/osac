/*
Copyright (c) 2026 Red Hat, Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in
compliance with the License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package fold

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/IBM/sarama"
	"github.com/go-logr/logr"
	"google.golang.org/protobuf/proto"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"

	"github.com/osac-project/osac-metering/internal/database"
	"github.com/osac-project/osac-metering/internal/metrics"
	"github.com/osac-project/osac-metering/internal/topics"
)

// BatchSize is how many events one fold transaction applies.
const BatchSize = 200

// PollWait is how long the fold waits for more events before it applies what it has.
const PollWait = 200 * time.Millisecond

// Fold reads a tenant's event topic and folds its events into history. It resumes from the
// tenant's stored event offset and never creates topics.
type Fold struct {
	store       *database.Store
	extractor   *FactExtractor
	consumer    sarama.Consumer
	logger      logr.Logger
	eventPrefix string
}

// New creates a fold on an open sarama consumer. eventPrefix is fulfillment's event-topic
// prefix; empty uses the default.
func New(store *database.Store, consumer sarama.Consumer, logger logr.Logger, eventPrefix string) (*Fold, error) {
	extractor, err := NewFactExtractor()
	if err != nil {
		return nil, err
	}
	return &Fold{
		store: store, extractor: extractor, consumer: consumer, logger: logger,
		eventPrefix: topics.ResolvePrefix(eventPrefix),
	}, nil
}

func (f *Fold) eventTopic(tenant string) string { return f.eventPrefix + tenant }

// RunTenant folds the tenant's events until the context ends. Each transaction takes the
// tenant's fold lock, writes the facts its events carry, and advances the event offset. Events
// of types metering does not track only advance the offset.
func (f *Fold) RunTenant(ctx context.Context, tenant string) error {
	topic := f.eventTopic(tenant)
	// Record the topic before reading the offset. A prefix change clears the offset
	// taken from the previous topic so this topic is read from the beginning.
	if err := f.store.NoteEventTopic(ctx, tenant, topic, topics.EventTopic("", tenant)); err != nil {
		return err
	}

	for {
		if ctx.Err() != nil {
			return nil
		}
		progress, err := f.store.GetTenantProgress(ctx, tenant)
		if err != nil {
			return err
		}
		// skippedFrom is the offset this fold meant to start from: the stored
		// one, or zero for a fold that has not consumed yet. Retention may
		// have deleted the records below it in either case — an out-of-range
		// consume falls back to the oldest retained record, and a fresh fold
		// starts there directly — and the first message reports the gap.
		skippedFrom := progress.EventOffset
		partition, err := f.consumer.ConsumePartition(topic, 0, startOffset(progress.EventOffset))
		if err != nil {
			if errors.Is(err, sarama.ErrOffsetOutOfRange) {
				partition, err = f.consumer.ConsumePartition(topic, 0, sarama.OffsetOldest)
			}
			if err != nil {
				return fmt.Errorf("consuming %s: %w", topic, err)
			}
		}
		err = f.drain(ctx, tenant, partition, skippedFrom)
		closeErr := partition.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return fmt.Errorf("closing consumer of %s: %w", topic, closeErr)
		}
	}
}

// drain applies events until the context ends. A partition consumer only ends with its
// context, so the fold reopens it when the stored offset moves, for example after another pod
// folded ahead. skippedFrom, when not negative, is the offset the fold meant to start from;
// the first message reports how much retention deleted below it, and the sentinel turns off
// after that one report.
func (f *Fold) drain(
	ctx context.Context, tenant string, partition sarama.PartitionConsumer, skippedFrom int64,
) error {
	batchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		<-batchCtx.Done()
		_ = partition.Close()
	}()

	for {
		var messages []*sarama.ConsumerMessage
	collect:
		for len(messages) < BatchSize {
			select {
			case <-ctx.Done():
				if len(messages) > 0 {
					return f.apply(ctx, tenant, messages)
				}
				return nil
			case message, ok := <-partition.Messages():
				if !ok {
					// Kafka closed the partition's stream, for example after an
					// offset-out-of-range error. Return what was collected so
					// RunTenant reopens the consumer instead of spinning on a
					// closed channel.
					if len(messages) > 0 {
						return f.apply(ctx, tenant, messages)
					}
					return nil
				}
				messages = append(messages, message)
			case <-time.After(PollWait):
				break collect
			}
		}
		if len(messages) == 0 {
			continue
		}
		if skippedFrom >= 0 {
			f.logSkipped(tenant, skippedFrom, messages[0].Offset)
			skippedFrom = -1
		}
		if err := f.apply(ctx, tenant, messages); err != nil {
			return err
		}
		// Reopen when the stored offset moved past what this partition consumer holds,
		// because another pod folded ahead of us.
		progress, err := f.store.GetTenantProgress(ctx, tenant)
		if err != nil {
			return err
		}
		if progress.EventOffset > messages[len(messages)-1].Offset+1 {
			return nil
		}
	}
}

// apply folds one batch of events in one transaction.
func (f *Fold) apply(ctx context.Context, tenant string, messages []*sarama.ConsumerMessage) error {
	tx, err := f.store.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := database.TakeTenantLock(ctx, tx, database.LockFold, tenant); err != nil {
		return err
	}
	// The billing id and billing state are properties of the tenant, read from the event
	// envelope, so their running values are tracked once for the batch, keyed by field. A
	// missing history row is not the same as an empty value: the first empty envelope still
	// writes one row.
	latest := map[string]string{}
	for _, field := range []string{database.BillingField, database.BillingStateField} {
		value, ok, err := database.LatestFactValue(
			ctx, tx, tenant, database.BillingResourceType, tenant, field,
		)
		if err != nil {
			return err
		}
		if ok {
			latest[field] = value
		}
	}
	for _, message := range messages {
		event := &privatev1.Event{}
		if err := proto.Unmarshal(message.Value, event); err != nil {
			// A record that is not an event can never become one. Skip it and move
			// on, like the publisher does with changes it cannot convert.
			if err := f.skipEvent(ctx, tx, tenant, metrics.SkipUndecodable, err, message); err != nil {
				return err
			}
			continue
		}
		tenantFacts, tenantErr := changedTenantFacts(event, tenant, latest)
		if tenantErr != nil {
			// A tenant change with no event time cannot be dated. Skip the record
			// loudly, as the fold does for every other undatable event, instead of
			// writing the resource facts and dropping the account.
			if err := f.skipEvent(ctx, tx, tenant, metrics.SkipMissingEventTime, tenantErr, message); err != nil {
				return err
			}
			continue
		}
		facts, err := f.extractor.Facts(tenant, event)
		if err != nil {
			reason, skip := skipReason(err)
			if !skip {
				return err
			}
			// The envelope still records the tenant's billing id and state on a payload
			// this tenant owns but cannot bill. A misrouted event belongs to another
			// tenant: writing it here would attribute this tenant's later heartbeats
			// to that account. A fatal extraction error returns above so this
			// transaction rolls back instead of advancing past it.
			if len(tenantFacts) > 0 && !errors.Is(err, ErrForeignTenant) {
				if err := database.InsertFacts(ctx, tx, tenant, tenantFacts, message.Offset+1, f.eventTopic(tenant)); err != nil {
					return err
				}
				rememberTenantFacts(latest, tenantFacts)
			}
			// Misrouted or undatable data: folding it would bill the wrong customer or
			// the wrong minutes, so skip it loudly and keep the fold moving.
			if err := f.skipEvent(ctx, tx, tenant, reason, err, message); err != nil {
				return err
			}
			continue
		}
		facts = append(facts, tenantFacts...)
		rememberTenantFacts(latest, tenantFacts)
		if len(facts) == 0 {
			if err := database.AdvanceEventOffset(ctx, tx, tenant, message.Offset+1, f.eventTopic(tenant)); err != nil {
				return err
			}
			continue
		}
		if err := database.InsertFacts(ctx, tx, tenant, facts, message.Offset+1, f.eventTopic(tenant)); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// changedTenantFacts reports the tenant facts to write for the envelope's billing id and
// billing state, each when it differs from its latest stored value. A change that has no
// event timestamp returns an error: the fold skips that record loudly.
func changedTenantFacts(
	event *privatev1.Event, tenant string, latest map[string]string,
) ([]database.Fact, error) {
	billing, billingChanged, billingErr := changedTenantFact(
		event, tenant, database.BillingField, event.GetExternalBillingId(), latest,
	)
	state, stateChanged, stateErr := changedTenantFact(
		event, tenant, database.BillingStateField, billingStateOf(event), latest,
	)
	var facts []database.Fact
	if billingChanged {
		facts = append(facts, billing)
	}
	if stateChanged {
		facts = append(facts, state)
	}
	return facts, errors.Join(billingErr, stateErr)
}

// changedTenantFact reports the history fact to write when the envelope value differs from
// the latest stored value of its field. The value is empty when unset. An empty value with no
// stored value is not a change.
func changedTenantFact(
	event *privatev1.Event, tenant, field, value string, latest map[string]string,
) (database.Fact, bool, error) {
	previous, hasLatest := latest[field]
	if hasLatest && previous == value {
		return database.Fact{}, false, nil
	}
	timestamp := event.GetTimestamp()
	if timestamp == nil || !timestamp.IsValid() || timestamp.AsTime().IsZero() {
		// The first empty envelope is recorded only when it has a time. An undated
		// event that carries no value, and has no stored value, is not a change.
		if !hasLatest && value == "" {
			return database.Fact{}, false, nil
		}
		return database.Fact{}, false, fmt.Errorf(
			"event %s changes %s but has no timestamp", event.GetId(), field,
		)
	}
	return database.Fact{
		ResourceType: database.BillingResourceType,
		ResourceID:   tenant,
		Field:        field,
		Since:        timestamp.AsTime().UTC().Truncate(time.Second),
		Value:        value,
	}, true, nil
}

// billingStateOf returns the envelope's billing state as history stores it: the enum name,
// or empty when unspecified.
func billingStateOf(event *privatev1.Event) string {
	state := event.GetBillingState()
	if state == privatev1.TenantBillingState_TENANT_BILLING_STATE_UNSPECIFIED {
		return ""
	}
	return state.String()
}

// rememberTenantFacts makes the facts a batch wrote its latest values.
func rememberTenantFacts(latest map[string]string, facts []database.Fact) {
	for _, fact := range facts {
		latest[fact.Field] = fact.Value
	}
}

// skipReason maps an extraction error the fold must skip loudly, not fail on, to its metric
// reason. Each is a record that can never be billed correctly: misrouted, unreadable, or
// undatable data whose offset must still advance.
func skipReason(err error) (string, bool) {
	switch {
	case errors.Is(err, ErrForeignTenant):
		return metrics.SkipForeignTenant, true
	case errors.Is(err, ErrUnknownPayload):
		return metrics.SkipUnknownPayload, true
	case errors.Is(err, ErrMissingResourceID):
		return metrics.SkipMissingResourceID, true
	case errors.Is(err, ErrMissingCreationTime):
		return metrics.SkipMissingCreationTime, true
	case errors.Is(err, ErrMissingDeletionTime):
		return metrics.SkipMissingDeletionTime, true
	}
	return "", false
}

// skipEvent drops one record the fold must not bill: an undecodable record, an event of
// another tenant, or an event whose facts cannot be read or dated. The skip stays loud in
// the log and the metrics, and the offset still advances, so the fold never stalls on the
// record.
func (f *Fold) skipEvent(
	ctx context.Context, tx database.Querier, tenant, reason string, err error,
	message *sarama.ConsumerMessage,
) error {
	f.logger.Error(err, "Skipping event",
		"tenant", tenant, "topic", message.Topic, "offset", message.Offset, "reason", reason)
	metrics.EventsSkipped(tenant, reason, 1)
	return database.AdvanceEventOffset(ctx, tx, tenant, message.Offset+1, f.eventTopic(tenant))
}

// startOffset maps a stored next offset to the offset a partition consumer starts at. A tenant
// the fold has never seen starts at offset 0.
func startOffset(stored int64) int64 {
	if stored <= 0 {
		return sarama.OffsetOldest
	}
	return stored
}

// logSkipped reports loudly that retention deleted the events between a stored offset and the
// oldest retained one. Those events are gone from history, so resources can under-bill; the
// operator must be able to find the gap.
func (f *Fold) logSkipped(tenant string, skippedFrom, oldest int64) {
	if oldest <= skippedFrom {
		return
	}
	f.logger.Error(nil,
		"Kafka retention deleted events before the stored offset; they are gone from history "+
			"and their usage cannot be billed",
		"tenant", tenant, "topic", f.eventTopic(tenant),
		"skippedFromOffset", skippedFrom, "oldestRetainedOffset", oldest,
		"skippedEvents", oldest-skippedFrom,
	)
	metrics.EventsSkipped(tenant, metrics.SkipRetention, oldest-skippedFrom)
}
