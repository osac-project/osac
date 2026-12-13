/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
    "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package intent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/osac-project/osac/osac-notifications/internal/cevent"
)

const (
	// StatusPending means inbox fan-out has not completed.
	StatusPending = "pending"
	// StatusCompleted means inbox fan-out completed successfully.
	StatusCompleted = "completed"
	// StatusFailed means fan-out permanently failed.
	StatusFailed = "failed"
)

// Querier is the subset of pgx pool/tx used by the intent store.
type Querier interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Result of AcceptIntent.
type Result int

const (
	// Created means a new pending intent row was inserted; fan-out is needed.
	Created Result = iota
	// Pending means the intent already existed and is still pending; fan-out is needed.
	Pending
	// Completed means the intent already existed and fan-out previously finished; skip fan-out.
	Completed
	// Failed means the intent already existed and fan-out permanently failed; skip fan-out.
	Failed
)

// Record is a durable intent row used by the drain loop.
type Record struct {
	Tenant   string
	Source   string
	ID       string
	Kind     string
	Type     string
	Severity string
	Topic    string
	Payload  []byte
	Attempts int
}

// ToAccepted rebuilds an Accepted event from stored columns + payload for fan-out.
// It does not re-run grant validation (that already passed when the intent was written).
func (r Record) ToAccepted() (*cevent.Accepted, error) {
	event, err := cevent.Parse(r.Payload)
	if err != nil {
		return nil, err
	}
	var data cevent.Data
	if len(event.Data()) > 0 {
		if err := json.Unmarshal(event.Data(), &data); err != nil {
			return nil, fmt.Errorf("unmarshal data: %w", err)
		}
	}
	matchSubs := true
	if raw, ok := event.Extensions()["osacmatchsubscriptions"]; ok {
		switch v := raw.(type) {
		case bool:
			matchSubs = v
		case string:
			matchSubs = v == "true" || v == "1"
		}
	}
	return &cevent.Accepted{
		Event:     event,
		Tenant:    r.Tenant,
		Source:    r.Source,
		ID:        r.ID,
		Kind:      r.Kind,
		Type:      r.Type,
		Severity:  r.Severity,
		Topic:     r.Topic,
		MatchSubs: matchSubs,
		Data:      data,
		Payload:   append(json.RawMessage(nil), r.Payload...),
	}, nil
}

// Intents is the outbox API used by ingest, drain, and webhook delivery.
type Intents interface {
	AcceptIntent(ctx context.Context, accepted *cevent.Accepted) (Result, error)
	Get(ctx context.Context, tenant, source, id string) (Record, bool, error)
	MarkStatus(ctx context.Context, tenant, source, id, status string) error
	RecordAttempt(ctx context.Context, tenant, source, id string) (int, error)
	ListPending(ctx context.Context, limit int) ([]Record, error)
	ClaimPending(ctx context.Context, limit int, fn func(ctx context.Context, store Intents, recs []Record) error) error
}

// Store writes durable accept intents.
type Store struct {
	db    Querier
	begin func(context.Context) (pgx.Tx, error)
}

// NewStore creates an intent store backed by a pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{db: pool, begin: pool.Begin}
}

// AcceptIntent inserts a pending intent. On conflict, returns the existing row status
// as Pending, Completed, or Failed.
func (s *Store) AcceptIntent(ctx context.Context, accepted *cevent.Accepted) (Result, error) {
	if s == nil || s.db == nil {
		return 0, fmt.Errorf("intent store is not configured")
	}
	tag, err := s.db.Exec(ctx, `
		insert into notification_intent
			(tenant, source, id, kind, type, severity, topic, payload, status)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		on conflict (tenant, source, id) do nothing
	`, accepted.Tenant, accepted.Source, accepted.ID, accepted.Kind, accepted.Type,
		accepted.Severity, accepted.Topic, accepted.Payload, StatusPending)
	if err != nil {
		return 0, fmt.Errorf("insert notification_intent: %w", err)
	}
	if tag.RowsAffected() == 1 {
		return Created, nil
	}

	var status string
	err = s.db.QueryRow(ctx, `
		select status from notification_intent
		where tenant = $1 and source = $2 and id = $3
	`, accepted.Tenant, accepted.Source, accepted.ID).Scan(&status)
	if err != nil {
		return 0, fmt.Errorf("load notification_intent status: %w", err)
	}
	switch status {
	case StatusCompleted:
		return Completed, nil
	case StatusFailed:
		return Failed, nil
	case StatusPending:
		return Pending, nil
	default:
		return 0, fmt.Errorf("unknown notification_intent status %q", status)
	}
}

// Get returns one intent by CloudEvent identity.
func (s *Store) Get(ctx context.Context, tenant, source, id string) (Record, bool, error) {
	if s == nil || s.db == nil {
		return Record{}, false, fmt.Errorf("intent store is not configured")
	}
	var rec Record
	err := s.db.QueryRow(ctx, `
		select tenant, source, id, kind, type, severity, topic, payload, attempts
		from notification_intent
		where tenant = $1 and source = $2 and id = $3
	`, tenant, source, id).Scan(
		&rec.Tenant, &rec.Source, &rec.ID, &rec.Kind, &rec.Type, &rec.Severity, &rec.Topic, &rec.Payload,
		&rec.Attempts,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Record{}, false, nil
		}
		return Record{}, false, fmt.Errorf("get notification_intent: %w", err)
	}
	return rec, true, nil
}

// MarkStatus updates a pending intent to completed or failed.
func (s *Store) MarkStatus(ctx context.Context, tenant, source, id, status string) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("intent store is not configured")
	}
	tag, err := s.db.Exec(ctx, `
		update notification_intent
		set status = $4
		where tenant = $1 and source = $2 and id = $3 and status = $5
	`, tenant, source, id, status, StatusPending)
	if err != nil {
		return fmt.Errorf("mark notification_intent %s: %w", status, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("notification_intent %s/%s/%s: %w", tenant, source, id, ErrNotPending)
	}
	return nil
}

// RecordAttempt increments attempts for a pending intent and returns the new value.
func (s *Store) RecordAttempt(ctx context.Context, tenant, source, id string) (int, error) {
	if s == nil || s.db == nil {
		return 0, fmt.Errorf("intent store is not configured")
	}
	var attempts int
	err := s.db.QueryRow(ctx, `
		update notification_intent
		set attempts = attempts + 1
		where tenant = $1 and source = $2 and id = $3 and status = $4
		returning attempts
	`, tenant, source, id, StatusPending).Scan(&attempts)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, fmt.Errorf("notification_intent %s/%s/%s: %w", tenant, source, id, ErrNotPending)
		}
		return 0, fmt.Errorf("record notification_intent attempt: %w", err)
	}
	return attempts, nil
}

// ListPending returns the oldest pending intents up to limit.
func (s *Store) ListPending(ctx context.Context, limit int) ([]Record, error) {
	return s.listPending(ctx, limit, false)
}

// ClaimPending locks a pending batch briefly, then runs fn after commit so
// fan-out does not hold row locks.
func (s *Store) ClaimPending(ctx context.Context, limit int, fn func(context.Context, Intents, []Record) error) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("intent store is not configured")
	}
	if fn == nil {
		return fmt.Errorf("claim callback is required")
	}
	if s.begin == nil {
		recs, err := s.listPending(ctx, limit, false)
		if err != nil {
			return err
		}
		return fn(ctx, s, recs)
	}

	tx, err := s.begin(ctx)
	if err != nil {
		return fmt.Errorf("begin notification_intent claim: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(ctx)
		}
	}()

	txStore := &Store{db: tx}
	recs, err := txStore.listPending(ctx, limit, true)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit notification_intent claim: %w", err)
	}
	committed = true
	return fn(ctx, s, recs)
}

func (s *Store) listPending(ctx context.Context, limit int, forUpdate bool) ([]Record, error) {
	if limit <= 0 {
		limit = 100
	}
	query := `
		select tenant, source, id, kind, type, severity, topic, payload, attempts
		from notification_intent
		where status = $1
		order by creation_timestamp
		limit $2
	`
	if forUpdate {
		query = `
			select tenant, source, id, kind, type, severity, topic, payload, attempts
			from notification_intent
			where status = $1
			order by creation_timestamp
			for update skip locked
			limit $2
		`
	}
	rows, err := s.db.Query(ctx, query, StatusPending, limit)
	if err != nil {
		return nil, fmt.Errorf("list pending notification_intent: %w", err)
	}
	defer rows.Close()

	out := make([]Record, 0, limit)
	for rows.Next() {
		var rec Record
		if err := rows.Scan(
			&rec.Tenant, &rec.Source, &rec.ID, &rec.Kind, &rec.Type, &rec.Severity, &rec.Topic, &rec.Payload,
			&rec.Attempts,
		); err != nil {
			return nil, fmt.Errorf("scan notification_intent: %w", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// ErrNotFound is returned when Get finds no matching intent row.
var ErrNotFound = errors.New("notification_intent not found")

// ErrNotPending is returned when MarkStatus finds no matching pending row.
var ErrNotPending = errors.New("notification_intent is not pending")
