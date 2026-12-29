/*
Copyright (c) 2026 Red Hat, Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in
compliance with the License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package database_test

import (
	"context"

	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/osac-project/osac-metering/internal/database"
)

func TestStoreFactsAndProgressAreIdempotent(t *testing.T) {
	ctx := context.Background()
	_, pool := startDatabase(t)

	store := database.NewStore(pool)

	if err := store.EnsureProgress(ctx, "acme"); err != nil {
		t.Fatalf("ensure progress: %v", err)
	}

	base := time.Date(2026, 10, 5, 10, 0, 0, 0, time.UTC)
	facts := []database.Fact{
		{ResourceType: "ComputeInstance", ResourceID: "vm-7", Field: "created",
			Since: base, Value: "true"},
		{ResourceType: "ComputeInstance", ResourceID: "vm-7", Field: "status.state",
			Since: base, Value: "STARTING"},
		{ResourceType: "ComputeInstance", ResourceID: "vm-7", Field: "status.state",
			Since: base.Add(40 * time.Second), Value: "RUNNING"},
	}

	write := func(offset int64) {
		t.Helper()
		tx, err := store.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err := database.InsertFacts(ctx, tx, "acme", facts, offset, ""); err != nil {
			t.Fatalf("insert facts: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit: %v", err)
		}
	}

	write(4)
	write(4)
	write(5)

	got, err := database.ResourceFacts(ctx, pool, "acme", "ComputeInstance", "vm-7")
	if err != nil {
		t.Fatalf("read facts: %v", err)
	}
	if len(got) != len(facts) {
		t.Fatalf("expected %d facts after rewrites, got %d", len(facts), len(got))
	}

	progress, err := database.GetProgress(ctx, pool, "acme")
	if err != nil {
		t.Fatalf("read progress: %v", err)
	}
	if progress.EventOffset != 5 {
		t.Errorf("expected event offset 5, got %d", progress.EventOffset)
	}
}

// TestInsertFactsLastValueWithinOneSecondWins pins the whole-second collapse: two
// changes of one field whose times truncate to the same second are one history row,
// carrying the value the log applied last.
func TestInsertFactsLastValueWithinOneSecondWins(t *testing.T) {
	ctx := context.Background()
	_, pool := startDatabase(t)

	store := database.NewStore(pool)

	if err := store.EnsureProgress(ctx, "acme"); err != nil {
		t.Fatalf("ensure progress: %v", err)
	}

	base := time.Date(2026, 10, 5, 10, 0, 0, 0, time.UTC)
	first := []database.Fact{
		{ResourceType: "ComputeInstance", ResourceID: "vm-7", Field: "created",
			Since: base, Value: "true"},
		{ResourceType: "ComputeInstance", ResourceID: "vm-7", Field: "status.state",
			Since: base, Value: "STARTING"},
	}
	second := []database.Fact{
		{ResourceType: "ComputeInstance", ResourceID: "vm-7", Field: "status.state",
			Since: base, Value: "RUNNING"},
	}

	for i, facts := range [][]database.Fact{first, second} {
		tx, err := store.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		if err := database.InsertFacts(ctx, tx, "acme", facts, int64(i+1), ""); err != nil {
			t.Fatalf("insert facts %d: %v", i+1, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit: %v", err)
		}
	}

	got, err := database.ResourceFacts(ctx, pool, "acme", "ComputeInstance", "vm-7")
	if err != nil {
		t.Fatalf("read facts: %v", err)
	}
	// The fold truncates fact times to whole seconds, so two changes of one
	// field within a second arrive with the same since: the row carries the
	// value the log applied last.
	want := []database.Fact{
		{ResourceType: "ComputeInstance", ResourceID: "vm-7", Field: "created",
			Since: base, Value: "true"},
		{ResourceType: "ComputeInstance", ResourceID: "vm-7", Field: "status.state",
			Since: base, Value: "RUNNING"},
	}
	if len(got) != len(want) {
		t.Fatalf("expected %d facts, got %+v", len(want), got)
	}
	for i := range want {
		if got[i].Field != want[i].Field || got[i].Value != want[i].Value ||
			!got[i].Since.Equal(want[i].Since) {
			t.Fatalf("fact %d: expected %+v, got %+v", i, want[i], got[i])
		}
	}
}

// TestInsertFactsRepeatedKeyInOneCallKeepsLastValue checks that one event listing the same
// history key twice still writes. The single insert keeps the last value, and the offset moves.
func TestInsertFactsRepeatedKeyInOneCallKeepsLastValue(t *testing.T) {
	ctx := context.Background()
	_, pool := startDatabase(t)
	store := database.NewStore(pool)
	if err := store.EnsureProgress(ctx, "acme"); err != nil {
		t.Fatalf("ensure progress: %v", err)
	}

	base := time.Date(2026, 10, 5, 10, 0, 0, 0, time.UTC)
	facts := []database.Fact{
		{ResourceType: "ComputeInstance", ResourceID: "vm-7", Field: "spec.template",
			Since: base, Value: "first"},
		{ResourceType: "ComputeInstance", ResourceID: "vm-7", Field: "status.state",
			Since: base, Value: "PROGRESSING"},
		{ResourceType: "ComputeInstance", ResourceID: "vm-7", Field: "spec.template",
			Since: base.In(time.FixedZone("UTC+2", 2*60*60)), Value: "kept"},
	}
	tx, err := store.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := database.InsertFacts(ctx, tx, "acme", facts, 4, ""); err != nil {
		t.Fatalf("insert facts: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	got, err := database.ResourceFacts(ctx, pool, "acme", "ComputeInstance", "vm-7")
	if err != nil {
		t.Fatalf("read facts: %v", err)
	}
	want := []database.Fact{
		{ResourceType: "ComputeInstance", ResourceID: "vm-7", Field: "spec.template",
			Since: base, Value: "kept"},
		{ResourceType: "ComputeInstance", ResourceID: "vm-7", Field: "status.state",
			Since: base, Value: "PROGRESSING"},
	}
	if len(got) != len(want) {
		t.Fatalf("expected %d facts, got %+v", len(want), got)
	}
	for i := range want {
		if got[i].Field != want[i].Field || got[i].Value != want[i].Value ||
			!got[i].Since.Equal(want[i].Since) {
			t.Fatalf("fact %d: expected %+v, got %+v", i, want[i], got[i])
		}
	}
	progress, err := database.GetProgress(ctx, pool, "acme")
	if err != nil {
		t.Fatalf("read progress: %v", err)
	}
	if progress.EventOffset != 4 {
		t.Fatalf("event offset = %d, want 4", progress.EventOffset)
	}
}

// TestLatestFactValuePrefersLaterEventOffset pins current billing identity to Kafka
// order. An older event published later has a smaller since and a larger offset; the
// query must return that later offset, not the later timestamp.
func TestLatestFactValuePrefersLaterEventOffset(t *testing.T) {
	ctx := context.Background()
	_, pool := startDatabase(t)
	store := database.NewStore(pool)
	const tenant = "acme"
	if err := store.EnsureProgress(ctx, tenant); err != nil {
		t.Fatalf("ensure progress: %v", err)
	}

	earlier := time.Date(2026, 10, 5, 10, 0, 0, 0, time.UTC)
	later := earlier.Add(time.Minute)
	write := func(since time.Time, value string, offset int64) {
		t.Helper()
		tx, err := store.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		facts := []database.Fact{{
			ResourceType: database.BillingResourceType,
			ResourceID:   tenant,
			Field:        database.BillingField,
			Since:        since,
			Value:        value,
		}}
		if err := database.InsertFacts(ctx, tx, tenant, facts, offset, ""); err != nil {
			t.Fatalf("insert facts: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit: %v", err)
		}
	}
	write(later, "acct-2", 10)
	write(earlier, "acct-1", 11)

	value, ok, err := database.LatestFactValue(
		ctx, pool, tenant, database.BillingResourceType, tenant, database.BillingField,
	)
	if err != nil {
		t.Fatalf("latest fact: %v", err)
	}
	if !ok {
		t.Fatal("expected a billing fact")
	}
	if value != "acct-1" {
		t.Fatalf("latest billing id = %q, want acct-1", value)
	}
}

// TestLatestFactValuesReadsLatestPerField reads several fields in one statement: each
// value is the latest in log order and an unrequested field is absent.
func TestLatestFactValuesReadsLatestPerField(t *testing.T) {
	ctx := context.Background()
	_, pool := startDatabase(t)
	store := database.NewStore(pool)
	const tenant = "acme"
	if err := store.EnsureProgress(ctx, tenant); err != nil {
		t.Fatalf("ensure progress: %v", err)
	}

	since := time.Date(2026, 10, 5, 10, 0, 0, 0, time.UTC)
	write := func(offset int64, fields ...database.Fact) {
		t.Helper()
		tx, err := store.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		if err := database.InsertFacts(ctx, tx, tenant, fields, offset, ""); err != nil {
			t.Fatalf("insert facts: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit: %v", err)
		}
	}
	write(1,
		database.Fact{
			ResourceType: database.BillingResourceType, ResourceID: tenant,
			Field: database.BillingField, Since: since, Value: "acct-1",
		},
		database.Fact{
			ResourceType: database.BillingResourceType, ResourceID: tenant,
			Field: database.BillingStateField, Since: since, Value: "TENANT_BILLING_STATE_CONNECTED",
		},
	)
	write(2, database.Fact{
		ResourceType: database.BillingResourceType, ResourceID: tenant,
		Field: database.BillingField, Since: since, Value: "acct-2",
	})

	values, err := database.LatestFactValues(
		ctx, pool, tenant, database.BillingResourceType, tenant,
		database.BillingField, database.BillingStateField,
	)
	if err != nil {
		t.Fatalf("latest facts: %v", err)
	}
	if values[database.BillingField] != "acct-2" {
		t.Fatalf("billing id = %q, want acct-2", values[database.BillingField])
	}
	if values[database.BillingStateField] != "TENANT_BILLING_STATE_CONNECTED" {
		t.Fatalf("billing state = %q, want connected", values[database.BillingStateField])
	}
	if _, ok := values["unrequested"]; ok {
		t.Fatal("unrequested field returned")
	}
}

// TestStoreLastRoundTime pins the query startup uses as the billing position: the
// latest round any tenant completed, and the zero time when no tenant has rounded.
func TestStoreLastRoundTime(t *testing.T) {
	ctx := context.Background()
	_, pool := startDatabase(t)

	store := database.NewStore(pool)

	lastRound, err := store.LastRoundTime(ctx)
	if err != nil {
		t.Fatalf("reading the last round time: %v", err)
	}
	if !lastRound.IsZero() {
		t.Fatalf("expected the zero time with no progress rows, got %s", lastRound)
	}

	// A tenant that never rounded does not count.
	if err := store.EnsureProgress(ctx, "acme"); err != nil {
		t.Fatalf("ensure progress: %v", err)
	}
	lastRound, err = store.LastRoundTime(ctx)
	if err != nil {
		t.Fatalf("reading the last round time: %v", err)
	}
	if !lastRound.IsZero() {
		t.Fatalf("expected the zero time with no round recorded, got %s", lastRound)
	}

	// The maximum across tenants wins.
	earlier := time.Date(2026, 10, 5, 10, 0, 0, 0, time.UTC)
	later := earlier.Add(time.Hour)
	if err := store.EnsureProgress(ctx, "globex"); err != nil {
		t.Fatalf("ensure progress: %v", err)
	}
	tx, err := store.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := database.SetLastRound(ctx, tx, "acme", earlier, 4, ""); err != nil {
		t.Fatalf("setting acme's last round: %v", err)
	}
	if err := database.SetLastRound(ctx, tx, "globex", later, 7, ""); err != nil {
		t.Fatalf("setting globex's last round: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	lastRound, err = store.LastRoundTime(ctx)
	if err != nil {
		t.Fatalf("reading the last round time: %v", err)
	}
	if !lastRound.Equal(later) {
		t.Fatalf("expected the latest round %s, got %s", later, lastRound)
	}
}

func TestStoreLedgerReplaceAndScan(t *testing.T) {
	ctx := context.Background()
	_, pool := startDatabase(t)

	store := database.NewStore(pool)

	if err := store.EnsureProgress(ctx, "acme"); err != nil {
		t.Fatalf("ensure progress: %v", err)
	}

	round1 := time.Date(2026, 10, 5, 10, 1, 0, 0, time.UTC)
	round2 := round1.Add(time.Minute)
	key := database.LedgerKey{
		ResourceType: "ComputeInstance", ResourceID: "vm-7",
		Meter: "compute", Component: "compute", Dimensions: `{"tenant":"acme"}`,
	}
	pieces := []database.LedgerPiece{
		{Key: key, StartTime: round1, EndTime: round2, QuantityMicro: 60_000_000},
	}
	tx, err := store.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := database.SyncLedger(ctx, tx, "acme", key, pieces, time.Time{}); err != nil {
		t.Fatalf("replace ledger: %v", err)
	}
	if err := database.SyncLedger(ctx, tx, "acme", key, pieces, time.Time{}); err != nil {
		t.Fatalf("replace ledger again: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	all, err := database.LedgerPiecesWhere(ctx, pool, "acme", "")
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	if len(all) != 1 || all[0].QuantityMicro != 60_000_000 {
		t.Fatalf("expected one piece of 60s, got %+v", all)
	}

	ending, err := database.LedgerPiecesWhere(
		ctx, pool, "acme", "end_time = $2", round2,
	)
	if err != nil {
		t.Fatalf("scan ledger by end time: %v", err)
	}
	if len(ending) != 1 {
		t.Fatalf("expected one piece ending at the round, got %d", len(ending))
	}
}

func TestStoreOutboxRoundTrip(t *testing.T) {
	ctx := context.Background()
	_, pool := startDatabase(t)

	store := database.NewStore(pool)

	if err := store.EnsureProgress(ctx, "acme"); err != nil {
		t.Fatalf("ensure progress: %v", err)
	}

	round := time.Date(2026, 10, 5, 10, 2, 0, 0, time.UTC)
	rows := []database.OutboxRow{
		{ID: "id-1", Payload: []byte(`{"a":1}`), RoundTime: round},
		{ID: "id-2", Payload: []byte(`{"a":2}`), RoundTime: round},
	}
	tx, err := store.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := database.EnqueueHeartbeats(ctx, tx, "acme", rows); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if err := database.EnqueueHeartbeats(ctx, tx, "acme", rows); err != nil {
		t.Fatalf("enqueue duplicates: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	got, err := database.NextOutbox(ctx, pool, "acme", 10)
	if err != nil {
		t.Fatalf("read outbox: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 outbox rows, got %d", len(got))
	}
	if got[0].ID != "id-1" || got[1].ID != "id-2" {
		t.Fatalf("outbox rows out of order: %+v", got)
	}

	if err := database.DeleteOutbox(ctx, pool, "acme", []int64{got[0].Seq, got[1].Seq}); err != nil {
		t.Fatalf("delete outbox: %v", err)
	}
	if got, err := database.NextOutbox(ctx, pool, "acme", 10); err != nil {
		t.Fatalf("read outbox: %v", err)
	} else if len(got) != 0 {
		t.Fatalf("expected empty outbox, got %d rows", len(got))
	}
}

// TestDeleteTenantRowsRollsBackOnFailure pins the all-or-nothing contract: a
// delete that fails part-way must leave the tenant's rows in every table,
// because a tenant with rows in some tables and none in the others has half a
// history and half a ledger.
func TestDeleteTenantRowsRollsBackOnFailure(t *testing.T) {
	ctx := context.Background()
	_, pool := startDatabase(t)

	store := database.NewStore(pool)

	if err := store.EnsureProgress(ctx, "acme"); err != nil {
		t.Fatalf("ensure progress: %v", err)
	}

	base := time.Date(2026, 10, 5, 10, 0, 0, 0, time.UTC)
	tx, err := store.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	facts := []database.Fact{
		{ResourceType: "ComputeInstance", ResourceID: "vm-7", Field: "status.state",
			Since: base, Value: "RUNNING"},
	}
	if err := database.InsertFacts(ctx, tx, "acme", facts, 10, ""); err != nil {
		t.Fatalf("insert facts: %v", err)
	}
	key := database.LedgerKey{
		ResourceType: "ComputeInstance", ResourceID: "vm-7",
		Meter: "compute", Component: "compute", Dimensions: `{"tenant":"acme"}`,
	}
	if err := database.SyncLedger(ctx, tx, "acme", key, []database.LedgerPiece{
		{Key: key, StartTime: base, EndTime: base.Add(time.Minute), QuantityMicro: 60_000_000},
	}, time.Time{}); err != nil {
		t.Fatalf("replace ledger: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	// Fail the second delete (ledger) with a trigger; the first (history)
	// must roll back with it.
	if _, err := pool.Exec(ctx, `CREATE FUNCTION fail_ledger_delete() RETURNS trigger AS $$
BEGIN
	RAISE EXCEPTION 'ledger delete forced to fail';
END $$ LANGUAGE plpgsql`); err != nil {
		t.Fatalf("creating failure function: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`CREATE TRIGGER fail_ledger_delete BEFORE DELETE ON ledger FOR EACH STATEMENT EXECUTE FUNCTION fail_ledger_delete()`,
	); err != nil {
		t.Fatalf("creating failure trigger: %v", err)
	}

	if err := store.DeleteTenantRows(ctx, "acme"); err == nil {
		t.Fatal("deleting tenant rows must fail when a delete fails")
	}

	got, err := database.ResourceFacts(ctx, pool, "acme", "ComputeInstance", "vm-7")
	if err != nil {
		t.Fatalf("reading history after the failed delete: %v", err)
	}
	if len(got) != len(facts) {
		t.Fatalf(
			"the first delete must roll back with the failed second one: expected %d history rows, got %d",
			len(facts), len(got),
		)
	}
}

func TestStoreResourcesWithNewFacts(t *testing.T) {
	ctx := context.Background()
	_, pool := startDatabase(t)

	store := database.NewStore(pool)

	if err := store.EnsureProgress(ctx, "acme"); err != nil {
		t.Fatalf("ensure progress: %v", err)
	}

	base := time.Date(2026, 10, 5, 10, 0, 0, 0, time.UTC)
	tx, err := store.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	err = database.InsertFacts(ctx, tx, "acme", []database.Fact{
		{ResourceType: "ComputeInstance", ResourceID: "vm-7", Field: "status.state",
			Since: base, Value: "RUNNING"},
	}, 10, "")
	if err != nil {
		t.Fatalf("insert facts: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	resources, err := database.ResourcesWithNewFacts(
		ctx, pool, "acme", 0, 9, base.Add(-time.Hour),
	)
	if err != nil {
		t.Fatalf("scan new facts: %v", err)
	}
	if len(resources) != 1 || resources[0].ResourceID != "vm-7" {
		t.Fatalf("expected vm-7 to have new facts, got %+v", resources)
	}

	// The bounds are inclusive: a fact written at exactly the last round's event
	// offset, or dated exactly at its time, opens a span inside the next window, so
	// the scan must still select it.
	resources, err = database.ResourcesWithNewFacts(
		ctx, pool, "acme", 0, 10, base.Add(time.Hour),
	)
	if err != nil {
		t.Fatalf("scan new facts: %v", err)
	}
	if len(resources) != 1 || resources[0].ResourceID != "vm-7" {
		t.Fatalf("expected vm-7 with a fact at the offset boundary, got %+v", resources)
	}
	resources, err = database.ResourcesWithNewFacts(
		ctx, pool, "acme", 0, 11, base,
	)
	if err != nil {
		t.Fatalf("scan new facts: %v", err)
	}
	if len(resources) != 1 || resources[0].ResourceID != "vm-7" {
		t.Fatalf("expected vm-7 with a fact at the time boundary, got %+v", resources)
	}
	resources, err = database.ResourcesWithNewFacts(
		ctx, pool, "acme", 0, 11, base.Add(time.Hour),
	)
	if err != nil {
		t.Fatalf("scan new facts: %v", err)
	}
	if len(resources) != 0 {
		t.Fatalf("expected no resources with new facts, got %+v", resources)
	}

	// After a prefix change the old fact keeps its high offset on the previous
	// generation. The new generation's cursor starts at zero, so that offset must
	// not select the resource again. A fact dated at the time bound still does.
	if err := store.NoteEventTopic(ctx, "acme", "custom.events.acme", "osac.events.acme"); err != nil {
		t.Fatalf("change topic: %v", err)
	}
	resources, err = database.ResourcesWithNewFacts(
		ctx, pool, "acme", 1, 0, base.Add(time.Hour),
	)
	if err != nil {
		t.Fatalf("scan after the topic change: %v", err)
	}
	if len(resources) != 0 {
		t.Fatalf("an old-topic offset must not select the resource, got %+v", resources)
	}
	resources, err = database.ResourcesWithNewFacts(
		ctx, pool, "acme", 1, 0, base,
	)
	if err != nil {
		t.Fatalf("scan the time bound after the topic change: %v", err)
	}
	if len(resources) != 1 || resources[0].ResourceID != "vm-7" {
		t.Fatalf("the time bound must still select vm-7, got %+v", resources)
	}
}

func TestNoteEventTopicResetsOffsetWhenTheTopicChanges(t *testing.T) {
	ctx := context.Background()
	_, pool := startDatabase(t)
	store := database.NewStore(pool)

	if err := store.EnsureProgress(ctx, "acme"); err != nil {
		t.Fatalf("ensure progress: %v", err)
	}
	if err := store.EnsureProgress(ctx, "globex"); err != nil {
		t.Fatalf("ensure progress: %v", err)
	}
	tx, err := store.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	for _, tenant := range []string{"acme", "globex"} {
		if err := database.AdvanceEventOffset(ctx, tx, tenant, 12, ""); err != nil {
			t.Fatalf("advance event offset: %v", err)
		}
		if err := database.AdvanceHeartbeatOffset(ctx, tx, tenant, 7); err != nil {
			t.Fatalf("advance heartbeat offset: %v", err)
		}
		if err := database.SetLastRound(ctx, tx, tenant, time.Date(2026, 10, 5, 10, 4, 0, 0, time.UTC), 12, ""); err != nil {
			t.Fatalf("set last round: %v", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	if err := store.NoteEventTopic(ctx, "acme", "osac.events.acme", "osac.events.acme"); err != nil {
		t.Fatalf("stamp topic: %v", err)
	}
	stamped, err := store.GetTenantProgress(ctx, "acme")
	if err != nil {
		t.Fatalf("read stamped progress: %v", err)
	}
	if stamped.EventTopic != "osac.events.acme" || stamped.EventOffset != 12 || stamped.LastRoundEventOffset != 12 || stamped.HeartbeatOffset != 7 || stamped.TopicGeneration != 0 {
		t.Fatalf("stamping the legacy topic must keep offsets, got %+v", stamped)
	}

	if err := store.NoteEventTopic(ctx, "acme", "osac.events.acme", "osac.events.acme"); err != nil {
		t.Fatalf("restamp topic: %v", err)
	}
	same, err := store.GetTenantProgress(ctx, "acme")
	if err != nil {
		t.Fatalf("read restamped progress: %v", err)
	}
	if same.EventOffset != 12 || same.EventTopic != "osac.events.acme" || same.TopicGeneration != 0 {
		t.Fatalf("the same topic must keep the offset, got %+v", same)
	}

	if err := store.NoteEventTopic(ctx, "acme", "custom.events.acme", "osac.events.acme"); err != nil {
		t.Fatalf("change topic: %v", err)
	}
	changed, err := store.GetTenantProgress(ctx, "acme")
	if err != nil {
		t.Fatalf("read changed progress: %v", err)
	}
	if changed.EventTopic != "custom.events.acme" || changed.EventOffset != 0 || changed.LastRoundEventOffset != 0 || changed.HeartbeatOffset != 7 || changed.TopicGeneration != 1 {
		t.Fatalf("a new topic must rewind event offsets and keep the heartbeat offset, got %+v", changed)
	}

	// globex still has an empty topic, the shape of a database upgraded onto a new prefix.
	if err := store.NoteEventTopic(ctx, "globex", "custom.events.globex", "osac.events.globex"); err != nil {
		t.Fatalf("stamp upgraded topic: %v", err)
	}
	upgraded, err := store.GetTenantProgress(ctx, "globex")
	if err != nil {
		t.Fatalf("read upgraded progress: %v", err)
	}
	if upgraded.EventTopic != "custom.events.globex" || upgraded.EventOffset != 0 || upgraded.LastRoundEventOffset != 0 || upgraded.HeartbeatOffset != 7 || upgraded.TopicGeneration != 1 {
		t.Fatalf("an unrecorded topic on a new prefix must rewind event offsets and keep the heartbeat offset, got %+v", upgraded)
	}
}

func TestLatestFactValuePrefersTheNewTopicGeneration(t *testing.T) {
	ctx := context.Background()
	_, pool := startDatabase(t)
	store := database.NewStore(pool)
	if err := store.EnsureProgress(ctx, "acme"); err != nil {
		t.Fatalf("ensure progress: %v", err)
	}
	base := time.Date(2026, 10, 5, 10, 0, 0, 0, time.UTC)
	write := func(value string, since time.Time, offset int64, topic string) {
		t.Helper()
		tx, err := store.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		err = database.InsertFacts(ctx, tx, "acme", []database.Fact{{
			ResourceType: database.BillingResourceType,
			ResourceID:   "acme",
			Field:        database.BillingField,
			Since:        since,
			Value:        value,
		}}, offset, topic)
		if err != nil {
			t.Fatalf("insert %s: %v", value, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit %s: %v", value, err)
		}
	}
	latest := func() string {
		t.Helper()
		value, ok, err := database.LatestFactValue(
			ctx, pool, "acme", database.BillingResourceType, "acme", database.BillingField,
		)
		if err != nil {
			t.Fatalf("latest billing id: %v", err)
		}
		if !ok {
			t.Fatal("billing id missing")
		}
		return value
	}

	write("acct-old", base, 12, "")
	write("acct-high", base.Add(-time.Hour), 50, "")
	if got := latest(); got != "acct-high" {
		t.Fatalf("billing id = %s, want acct-high", got)
	}
	if err := store.NoteEventTopic(ctx, "acme", "custom.events.acme", "osac.events.acme"); err != nil {
		t.Fatalf("change topic: %v", err)
	}
	// Rewriting the high-offset key on the new topic, at a lower offset, beats the
	// old-generation row that is still at offset 12.
	write("acct-rewritten", base.Add(-time.Hour), 1, "custom.events.acme")
	if got := latest(); got != "acct-rewritten" {
		t.Fatalf("billing id = %s, want acct-rewritten", got)
	}
	// A new key on the new topic sorts ahead of the remaining old-topic row.
	write("acct-new", base.Add(time.Minute), 1, "custom.events.acme")
	if got := latest(); got != "acct-new" {
		t.Fatalf("billing id = %s, want acct-new", got)
	}
}

func TestStaleTopicWriteLeavesHistoryAndProgress(t *testing.T) {
	ctx := context.Background()
	_, pool := startDatabase(t)
	store := database.NewStore(pool)
	if err := store.EnsureProgress(ctx, "acme"); err != nil {
		t.Fatalf("ensure progress: %v", err)
	}
	base := time.Date(2026, 10, 5, 10, 0, 0, 0, time.UTC)
	tx, err := store.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := database.InsertFacts(ctx, tx, "acme", []database.Fact{{
		ResourceType: "ComputeInstance", ResourceID: "vm-7", Field: "status.state",
		Since: base, Value: "RUNNING",
	}}, 4, ""); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if err := store.NoteEventTopic(ctx, "acme", "custom.events.acme", "osac.events.acme"); err != nil {
		t.Fatalf("change topic: %v", err)
	}

	tx, err = store.Begin(ctx)
	if err != nil {
		t.Fatalf("begin stale write: %v", err)
	}
	err = database.InsertFacts(ctx, tx, "acme", []database.Fact{{
		ResourceType: "ComputeInstance", ResourceID: "vm-7", Field: "status.state",
		Since: base.Add(time.Minute), Value: "STOPPED",
	}}, 80, "osac.events.acme")
	if err == nil {
		t.Fatal("a write for the previous topic must fail")
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("rollback stale write: %v", err)
	}
	if err := database.AdvanceEventOffset(ctx, pool, "acme", 80, "osac.events.acme"); err == nil {
		t.Fatal("an offset advance for the previous topic must fail")
	}
	if err := database.SetLastRound(ctx, pool, "acme", base, 80, "osac.events.acme"); err == nil {
		t.Fatal("a round cursor advance for the previous topic must fail")
	}

	progress, err := database.GetProgress(ctx, pool, "acme")
	if err != nil {
		t.Fatalf("progress: %v", err)
	}
	if progress.EventOffset != 0 || progress.LastRoundEventOffset != 0 || progress.TopicGeneration != 1 || progress.EventTopic != "custom.events.acme" {
		t.Fatalf("stale writes changed progress: %+v", progress)
	}
	facts, err := database.ResourceFacts(ctx, pool, "acme", "ComputeInstance", "vm-7")
	if err != nil {
		t.Fatalf("facts: %v", err)
	}
	if len(facts) != 1 || facts[0].Value != "RUNNING" {
		t.Fatalf("stale write changed history: %+v", facts)
	}
}

func startDatabase(t *testing.T) (*database.Container, *pgxpool.Pool) {
	t.Helper()
	container, err := database.NewContainer(logr.Discard())
	if err != nil {
		t.Fatalf("creating database container: %v", err)
	}
	ctx := context.Background()
	t.Cleanup(func() {
		if err := container.Stop(ctx); err != nil {
			t.Errorf("stopping database container: %v", err)
		}
	})
	if err := container.Start(ctx); err != nil {
		t.Fatalf("starting database container: %v", err)
	}
	instance := container.NewInstance()
	pool, err := instance.Pool(ctx)
	if err != nil {
		t.Fatalf("creating pool: %v", err)
	}
	return container, pool
}
