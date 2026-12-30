/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package ingest_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/jackc/pgx/v5/pgconn"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/osac-project/osac/osac-notifications/internal/cevent"
	"github.com/osac-project/osac/osac-notifications/internal/dlq"
	"github.com/osac-project/osac/osac-notifications/internal/fanout"
	"github.com/osac-project/osac/osac-notifications/internal/grant"
	"github.com/osac-project/osac/osac-notifications/internal/ingest"
	"github.com/osac-project/osac/osac-notifications/internal/intent"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// acceptErrStore returns a fixed AcceptIntent error; other Intents methods use TestStore.
type acceptErrStore struct {
	*intent.TestStore
	err error
}

func (s *acceptErrStore) AcceptIntent(context.Context, *cevent.Accepted) (intent.Result, error) {
	return 0, s.err
}

type fakeClient struct {
	n          int
	err        error
	recipients []string
	failTimes  int
}

func (f *fakeClient) Create(_ context.Context, req *privatev1.NotificationsCreateRequest,
	_ ...grpc.CallOption) (*privatev1.NotificationsCreateResponse, error) {
	f.n++
	if req != nil && req.GetObject() != nil && req.GetObject().GetSpec() != nil {
		f.recipients = append(f.recipients, req.GetObject().GetSpec().GetRecipientId())
	}
	if f.failTimes > 0 {
		f.failTimes--
		if f.err != nil {
			return nil, f.err
		}
		return nil, errors.New("unavailable")
	}
	if f.err != nil {
		return nil, f.err
	}
	return &privatev1.NotificationsCreateResponse{}, nil
}

type recordingDLQ struct {
	mu    sync.Mutex
	calls []string
	err   error
}

func (r *recordingDLQ) Publish(_ context.Context, tenant string, _ []byte, reason string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return r.err
	}
	r.calls = append(r.calls, tenant+":"+reason)
	return nil
}

func (r *recordingDLQ) len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

func bodyWithRecipient(recipientID string) []byte {
	b, err := json.Marshal(map[string]any{
		"specversion":     "1.0",
		"id":              "evt-1",
		"source":          "osac-fulfillment",
		"type":            "osac.notification.event.resource_created",
		"time":            "2026-11-07T18:05:00Z",
		"datacontenttype": "application/json",
		"osactenant":      "acme",
		"kind":            "event",
		"severity":        "info",
		"data": map[string]any{
			"title": "Ready",
			"recipients": []map[string]any{
				{"type": "user", "id": recipientID},
			},
		},
	})
	Expect(err).ToNot(HaveOccurred())
	return b
}

func body() []byte {
	return bodyWithRecipient("u1")
}

func newPipeline(store intent.Intents, client *fakeClient, deadLetter dlq.Publisher) *ingest.Ingest {
	inbox := fanout.NewInbox(slog.Default(), client)
	pipeline, err := ingest.New().
		SetLogger(slog.Default()).
		SetGrants(grant.DefaultMap).
		SetIntents(store).
		SetProcessor(fanout.NewProcessor(slog.Default(), inbox, deadLetter)).
		SetDeadLetter(deadLetter).
		SetTopicPrefix(cevent.DefaultTopicPrefix).
		Build()
	Expect(err).ToNot(HaveOccurred())
	return pipeline
}

var _ = Describe("Ingest", func() {
	It("accepts valid events, fans out, and marks intent done", func() {
		store := intent.NewTestStore()
		client := &fakeClient{}
		pipeline := newPipeline(store, client, dlq.Nop{})
		outcome, err := pipeline.Handle(context.Background(), "osac.notifications.acme", body())
		Expect(err).ToNot(HaveOccurred())
		Expect(outcome).To(Equal(ingest.Accepted))
		Expect(client.n).To(Equal(1))
		Expect(store.StatusOf("acme", "osac-fulfillment", "evt-1")).To(Equal(intent.StatusCompleted))
	})

	It("still accepts when eager fan-out fails transiently so Kafka can commit", func() {
		store := intent.NewTestStore()
		client := &fakeClient{err: errors.New("unavailable")}
		pipeline := newPipeline(store, client, dlq.Nop{})
		outcome, err := pipeline.Handle(context.Background(), "osac.notifications.acme", body())
		Expect(err).ToNot(HaveOccurred())
		Expect(outcome).To(Equal(ingest.Accepted))
		Expect(store.StatusOf("acme", "osac-fulfillment", "evt-1")).To(Equal(intent.StatusPending))
	})

	It("DLQs and marks failed on permanent fan-out errors", func() {
		store := intent.NewTestStore()
		client := &fakeClient{err: grpcstatus.Error(grpccodes.InvalidArgument, "bad name")}
		dead := &recordingDLQ{}
		pipeline := newPipeline(store, client, dead)
		outcome, err := pipeline.Handle(context.Background(), "osac.notifications.acme", body())
		Expect(err).ToNot(HaveOccurred())
		Expect(outcome).To(Equal(ingest.Accepted))
		Expect(store.StatusOf("acme", "osac-fulfillment", "evt-1")).To(Equal(intent.StatusFailed))
		Expect(dead.len()).To(Equal(1))
	})

	It("skips fan-out when intent is already done", func() {
		store := intent.NewTestStore()
		client := &fakeClient{}
		pipeline := newPipeline(store, client, dlq.Nop{})
		_, err := pipeline.Handle(context.Background(), "osac.notifications.acme", body())
		Expect(err).ToNot(HaveOccurred())
		client.n = 0
		outcome, err := pipeline.Handle(context.Background(), "osac.notifications.acme", body())
		Expect(err).ToNot(HaveOccurred())
		Expect(outcome).To(Equal(ingest.Accepted))
		Expect(client.n).To(BeZero())
	})

	It("rejects invalid events to DLQ without creating an intent", func() {
		store := intent.NewTestStore()
		client := &fakeClient{}
		dead := &recordingDLQ{}
		pipeline := newPipeline(store, client, dead)
		bad, err := json.Marshal(map[string]any{
			"specversion": "1.0",
			"id":          "evt-1",
			"source":      "osac-fulfillment",
			"type":        "osac.notification.announcement.x",
			"time":        "2026-11-07T18:05:00Z",
			"osactenant":  "acme",
			"kind":        "announcement",
			"severity":    "info",
			"data":        map[string]any{"title": "x"},
		})
		Expect(err).ToNot(HaveOccurred())
		outcome, err := pipeline.Handle(context.Background(), "osac.notifications.acme", bad)
		Expect(err).ToNot(HaveOccurred())
		Expect(outcome).To(Equal(ingest.Rejected))
		Expect(client.n).To(BeZero())
		Expect(store.StatusOf("acme", "osac-fulfillment", "evt-1")).To(BeEmpty())
		Expect(dead.len()).To(Equal(1))
	})

	It("fails to DLQ after exhausting transient fan-out attempts", func() {
		store := intent.NewTestStore()
		client := &fakeClient{err: errors.New("unavailable")}
		dead := &recordingDLQ{}
		pipeline := newPipeline(store, client, dead)
		for range fanout.MaxFanOutAttempts {
			outcome, err := pipeline.Handle(context.Background(), "osac.notifications.acme", body())
			Expect(err).ToNot(HaveOccurred())
			Expect(outcome).To(Equal(ingest.Accepted))
		}
		Expect(store.StatusOf("acme", "osac-fulfillment", "evt-1")).To(Equal(intent.StatusFailed))
		Expect(dead.len()).To(Equal(1))
	})

	It("rejects even when validation DLQ publish fails", func() {
		store := intent.NewTestStore()
		client := &fakeClient{}
		dead := &recordingDLQ{err: errors.New("dlq topic missing")}
		pipeline := newPipeline(store, client, dead)
		bad, err := json.Marshal(map[string]any{
			"specversion": "1.0",
			"id":          "evt-1",
			"source":      "osac-fulfillment",
			"type":        "osac.notification.announcement.x",
			"time":        "2026-11-07T18:05:00Z",
			"osactenant":  "acme",
			"kind":        "announcement",
			"severity":    "info",
			"data":        map[string]any{"title": "x"},
		})
		Expect(err).ToNot(HaveOccurred())
		outcome, err := pipeline.Handle(context.Background(), "osac.notifications.acme", bad)
		Expect(err).ToNot(HaveOccurred())
		Expect(outcome).To(Equal(ingest.Rejected))
		Expect(client.n).To(BeZero())
	})

	It("DLQs permanent Postgres data exceptions from AcceptIntent", func() {
		pgErr := &pgconn.PgError{Code: "22003", Message: "numeric value out of range"}
		store := &acceptErrStore{TestStore: intent.NewTestStore(), err: fmt.Errorf("insert notification_intent: %w", pgErr)}
		client := &fakeClient{}
		dead := &recordingDLQ{}
		pipeline := newPipeline(store, client, dead)
		outcome, err := pipeline.Handle(context.Background(), "osac.notifications.acme", body())
		Expect(err).ToNot(HaveOccurred())
		Expect(outcome).To(Equal(ingest.Rejected))
		Expect(client.n).To(BeZero())
		Expect(dead.len()).To(Equal(1))
	})

	It("DLQs oversized-index Postgres errors from AcceptIntent", func() {
		pgErr := &pgconn.PgError{Code: "54000", Message: "index row requires 3000 bytes, maximum size is 2712"}
		store := &acceptErrStore{TestStore: intent.NewTestStore(), err: fmt.Errorf("insert notification_intent: %w", pgErr)}
		client := &fakeClient{}
		dead := &recordingDLQ{}
		pipeline := newPipeline(store, client, dead)
		outcome, err := pipeline.Handle(context.Background(), "osac.notifications.acme", body())
		Expect(err).ToNot(HaveOccurred())
		Expect(outcome).To(Equal(ingest.Rejected))
		Expect(dead.len()).To(Equal(1))
	})
})
