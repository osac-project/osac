/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
    "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/work"
)

const defaultNotificationOutboxBatch = 50

// notificationOutboxAnnouncement is the envelope an announcement-kind row
// carries: the master the copies belong to, and the scope the recipient
// resolver expands (tenant scope → the tenant's users; platform scope → all
// users).
type notificationOutboxAnnouncement struct {
	MasterID string `json:"master_id"`
	Scope    string `json:"scope"`
}

// notificationOutboxPayload is stored in notification_outbox.data.
type notificationOutboxPayload struct {
	// Kind is the CloudEvent kind. Empty means event, preserving rows written
	// before the field existed.
	Kind string `json:"kind,omitempty"`
	// LegacyRecipient is the single-recipient key rows written before the
	// field became a list carry. The reader folds it into Recipients; new
	// rows never set it.
	LegacyRecipient    string                          `json:"recipient,omitempty"`
	TypeName           string                          `json:"type_name"`
	Severity           string                          `json:"severity"`
	Title              string                          `json:"title"`
	Description        string                          `json:"description,omitempty"`
	Recipients         []string                        `json:"recipients,omitempty"`
	MatchSubscriptions bool                            `json:"match_subscriptions"`
	Details            map[string]string               `json:"details,omitempty"`
	Resource           *NotificationResource           `json:"resource,omitempty"`
	Announcement       *notificationOutboxAnnouncement `json:"announcement,omitempty"`
}

// enqueueNotificationOutbox inserts one row in the current request transaction.
func enqueueNotificationOutbox(ctx context.Context, tenant string, payload notificationOutboxPayload) error {
	if tenant == "" {
		return fmt.Errorf("tenant is required")
	}
	kind := payload.Kind
	if kind == "" {
		kind = notificationKindEvent
	}
	if _, ok := notificationProducerKinds[kind]; !ok {
		return fmt.Errorf("unsupported notification kind %q", kind)
	}
	// Persist the kind on every new row so the publisher never has to guess.
	payload.Kind = kind
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return err
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		insert into notification_outbox (tenant, data) values ($1, $2)
	`, tenant, data)
	return err
}

// NotificationOutboxPublisher drains notification_outbox to Kafka.
type NotificationOutboxPublisher struct {
	logger    *slog.Logger
	txManager database.TxManager
	publisher *NotificationPublisher
	batchSize int
	interval  time.Duration
	workLoop  *work.Loop
}

// NotificationOutboxPublisherBuilder builds a NotificationOutboxPublisher.
type NotificationOutboxPublisherBuilder struct {
	logger    *slog.Logger
	pool      *pgxpool.Pool
	publisher *NotificationPublisher
	batchSize int
	interval  time.Duration
}

// NewNotificationOutboxPublisher creates a builder.
func NewNotificationOutboxPublisher() *NotificationOutboxPublisherBuilder {
	return &NotificationOutboxPublisherBuilder{
		batchSize: defaultNotificationOutboxBatch,
		interval:  5 * time.Second,
	}
}

// SetLogger sets the logger.
func (b *NotificationOutboxPublisherBuilder) SetLogger(value *slog.Logger) *NotificationOutboxPublisherBuilder {
	b.logger = value
	return b
}

// SetDatabasePool sets the database pool.
func (b *NotificationOutboxPublisherBuilder) SetDatabasePool(value *pgxpool.Pool) *NotificationOutboxPublisherBuilder {
	b.pool = value
	return b
}

// SetNotificationPublisher sets the CloudEvent publisher.
func (b *NotificationOutboxPublisherBuilder) SetNotificationPublisher(
	value *NotificationPublisher) *NotificationOutboxPublisherBuilder {
	b.publisher = value
	return b
}

// SetBatchSize sets how many outbox rows to process per pass.
func (b *NotificationOutboxPublisherBuilder) SetBatchSize(value int) *NotificationOutboxPublisherBuilder {
	b.batchSize = value
	return b
}

// SetInterval sets the drain interval.
func (b *NotificationOutboxPublisherBuilder) SetInterval(value time.Duration) *NotificationOutboxPublisherBuilder {
	b.interval = value
	return b
}

// Build creates the publisher.
func (b *NotificationOutboxPublisherBuilder) Build() (*NotificationOutboxPublisher, error) {
	if b.logger == nil {
		return nil, fmt.Errorf("logger is mandatory")
	}
	if b.pool == nil {
		return nil, fmt.Errorf("database pool is mandatory")
	}
	if b.publisher == nil {
		return nil, fmt.Errorf("notification publisher is mandatory")
	}
	if b.batchSize <= 0 {
		return nil, fmt.Errorf("batch size must be positive")
	}
	if b.interval <= 0 {
		return nil, fmt.Errorf("interval must be positive")
	}
	txManager, err := database.NewTxManager().
		SetLogger(b.logger).
		SetPool(b.pool).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create notification outbox transaction manager: %w", err)
	}
	result := &NotificationOutboxPublisher{
		logger:    b.logger,
		txManager: txManager,
		publisher: b.publisher,
		batchSize: b.batchSize,
		interval:  b.interval,
	}
	loop, err := work.NewLoop().
		SetLogger(b.logger).
		SetName("notification-outbox-publisher").
		SetInterval(b.interval).
		SetWorkFunc(result.Drain).
		Build()
	if err != nil {
		return nil, err
	}
	result.workLoop = loop
	return result, nil
}

// Run drains the outbox until ctx is cancelled.
func (p *NotificationOutboxPublisher) Run(ctx context.Context) error {
	return p.workLoop.Run(ctx)
}

type notificationOutboxRow struct {
	id        uuid.UUID
	tenant    string
	data      []byte
	createdAt time.Time
}

// notificationOutboxKind extracts the kind for diagnostics. It returns an
// empty string when the payload is not valid JSON.
func (p *NotificationOutboxPublisher) notificationOutboxKind(data []byte) string {
	var header struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(data, &header); err != nil {
		return ""
	}
	return header.Kind
}

// Drain publishes up to batchSize outbox rows. The batch runs in a single
// transaction: a failure that makes its outcome unreliable aborts it, so the
// whole batch is retried with the next drain, while publish failures leave
// their row for retry and continue so other tenants in the batch still
// commit.
func (p *NotificationOutboxPublisher) Drain(ctx context.Context) error {
	var publishErr error
	err := p.txManager.Run(ctx, func(txCtx context.Context) error {
		var drainErr error
		drainErr, publishErr = p.drainBatch(txCtx)
		return drainErr
	})
	if err != nil {
		return err
	}
	return publishErr
}

// drainBatch processes one batch inside the transaction in the context. A
// hard failure is returned as drainErr and rolls the transaction back, so
// every row in the batch is retried with the next drain. A publish failure
// keeps its row and is returned in publishErr instead, so the batch still
// commits.
func (p *NotificationOutboxPublisher) drainBatch(ctx context.Context) (drainErr, publishErr error) {
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return err, nil
	}

	rows, err := tx.Query(ctx, `
		select id, tenant, data, created_at
		from notification_outbox
		order by created_at, id
		for update skip locked
		limit $1
	`, p.batchSize)
	if err != nil {
		return fmt.Errorf("fetch notification outbox: %w", err), nil
	}
	batch, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (notificationOutboxRow, error) {
		var out notificationOutboxRow
		scanErr := row.Scan(&out.id, &out.tenant, &out.data, &out.createdAt)
		return out, scanErr
	})
	if err != nil {
		return fmt.Errorf("scan notification outbox: %w", err), nil
	}

	for _, row := range batch {
		if err = ctx.Err(); err != nil {
			return fmt.Errorf("notification outbox drain aborted: %w", err), nil
		}
		event, legacyRecipients, convErr := notificationEventFromOutbox(row)
		if convErr != nil {
			// Invalid rows are poison. Enqueue-time validation prevents new
			// ones, but a bad row left by an older writer must not block the
			// queue: drop it and continue with the rest of the batch.
			p.logger.ErrorContext(ctx, "Invalid notification outbox row; dropping",
				slog.String("id", row.id.String()),
				slog.String("tenant", row.tenant),
				slog.String("kind", p.notificationOutboxKind(row.data)),
				slog.Any("error", convErr),
			)
			if err = p.deleteOutboxRow(ctx, tx, row.id); err != nil {
				return err, nil
			}
			continue
		}
		if len(legacyRecipients) > 0 {
			// Rows written by the previous writer carry the raw creator value,
			// often a user id rather than a login. Resolve it the way the
			// enqueue paths do, so the inbox row matches a real login. A
			// resolution failure is transient, not poison: abort the drain so
			// the row is retried with the next batch.
			for _, creator := range legacyRecipients {
				username, resolveErr := auth.ResolveUsername(ctx, creator)
				if resolveErr != nil {
					return fmt.Errorf("resolve recipient of notification outbox row %s: %w",
						row.id, resolveErr), nil
				}
				event.Recipients = append(event.Recipients, NotificationRecipient{Type: "user", ID: username})
			}
		}
		if pubErr := p.publisher.Publish(ctx, event); pubErr != nil {
			p.logger.ErrorContext(ctx, "Failed to publish notification outbox row; leaving for retry",
				slog.String("id", row.id.String()),
				slog.String("tenant", row.tenant),
				slog.Any("error", pubErr),
			)
			if publishErr == nil {
				publishErr = fmt.Errorf("publish notification outbox %s: %w", row.id, pubErr)
			}
			continue
		}
		if err = p.deleteOutboxRow(ctx, tx, row.id); err != nil {
			return err, nil
		}
	}
	return nil, publishErr
}

func (p *NotificationOutboxPublisher) deleteOutboxRow(ctx context.Context, tx database.Tx, id uuid.UUID) error {
	_, err := tx.Exec(ctx, `delete from notification_outbox where id = $1`, id)
	if err != nil {
		return fmt.Errorf("delete notification outbox %s: %w", id, err)
	}
	return nil
}

// notificationEventFromOutbox converts one outbox row into a publishable
// event. Rows written before the recipients rename carry a single `recipient`
// key; its value is returned separately so the drain can resolve it to a
// login username before publishing.
func notificationEventFromOutbox(row notificationOutboxRow) (event NotificationEvent, legacyRecipients []string, err error) {
	var body notificationOutboxPayload
	if err = json.Unmarshal(row.data, &body); err != nil {
		return NotificationEvent{}, nil, fmt.Errorf("unmarshal notification outbox data: %w", err)
	}
	if body.TypeName == "" || body.Title == "" {
		return NotificationEvent{}, nil, fmt.Errorf("type_name and title are required")
	}
	kind := body.Kind
	if kind == "" {
		// Rows written before the kind field existed are lifecycle events.
		kind = notificationKindEvent
	}
	if _, ok := notificationProducerKinds[kind]; !ok {
		return NotificationEvent{}, nil, fmt.Errorf("unsupported notification kind %q", kind)
	}
	if kind == notificationKindAnnouncement && body.MatchSubscriptions {
		return NotificationEvent{}, nil, fmt.Errorf(
			"notification outbox row %s requests subscription matching for an announcement", row.id)
	}
	if kind == notificationKindAnnouncement {
		if body.Announcement == nil || body.Announcement.MasterID == "" || body.Announcement.Scope == "" {
			return NotificationEvent{}, nil, fmt.Errorf(
				"notification outbox row %s carries no announcement envelope", row.id)
		}
	} else if body.Announcement != nil {
		return NotificationEvent{}, nil, fmt.Errorf(
			"notification outbox row %s carries an announcement envelope for kind %q", row.id, kind)
	}
	// Rows written by the previous writer carry the recipient in a single
	// legacy string key instead of the recipients list.
	if body.LegacyRecipient != "" {
		if len(body.Recipients) > 0 {
			return NotificationEvent{}, nil, fmt.Errorf(
				"notification outbox row %s carries both recipient and recipients", row.id)
		}
		legacyRecipients = append(legacyRecipients, body.LegacyRecipient)
	}
	event = NotificationEvent{
		ID:                 row.id.String(),
		Tenant:             row.tenant,
		Kind:               kind,
		TypeName:           body.TypeName,
		Severity:           body.Severity,
		Time:               row.createdAt,
		MatchSubscriptions: body.MatchSubscriptions,
		Title:              body.Title,
		Description:        body.Description,
		Details:            body.Details,
		Resource:           body.Resource,
		Announcement:       body.Announcement,
	}
	for _, id := range body.Recipients {
		event.Recipients = append(event.Recipients, NotificationRecipient{Type: "user", ID: id})
	}
	return event, legacyRecipients, nil
}
