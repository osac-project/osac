/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package audit

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/IBM/sarama"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const testAuditTopicPrefix = "osac.audit."

type fakeAuditProducer struct {
	mu       sync.Mutex
	messages []*sarama.ProducerMessage
	sendErrs []error
	entered  chan struct{}
	release  chan struct{}
}

func (p *fakeAuditProducer) SendMessageContext(
	ctx context.Context, message *sarama.ProducerMessage,
) (int32, int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	if p.entered != nil {
		select {
		case p.entered <- struct{}{}:
		default:
		}
		select {
		case <-p.release:
		case <-ctx.Done():
			return 0, 0, ctx.Err()
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.messages = append(p.messages, message)
	var err error
	if len(p.sendErrs) > 0 {
		err = p.sendErrs[0]
		p.sendErrs = p.sendErrs[1:]
	}
	return 0, int64(len(p.messages) - 1), err
}

func (p *fakeAuditProducer) SendMessage(*sarama.ProducerMessage) (int32, int64, error) {
	return 0, 0, errors.New("context-free send is not supported by audit publisher")
}

func (p *fakeAuditProducer) SendMessages([]*sarama.ProducerMessage) error {
	return errors.New("context-free send is not supported by audit publisher")
}

type fakeAuditAdmin struct {
	mu        sync.Mutex
	topics    []string
	closed    bool
	createErr error
}

func (a *fakeAuditAdmin) CreateTopic(topic string, _ *sarama.TopicDetail, _ bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.topics = append(a.topics, topic)
	return a.createErr
}

func (a *fakeAuditAdmin) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed = true
	return nil
}

func buildTestPublisher(t *testing.T, producer *fakeAuditProducer, admin *fakeAuditAdmin,
	queueCapacity, retryCount int) *AsyncPublisher {
	t.Helper()
	publisher, err := NewPublisher().
		SetLogger(slog.New(slog.NewTextHandler(discardWriter{}, nil))).
		SetProducer(producer).
		SetAdmin(admin).
		SetTopicPrefix(testAuditTopicPrefix).
		SetQueueCapacity(queueCapacity).
		SetRetryCount(retryCount).
		SetRetryDelay(time.Millisecond).
		SetRetryCap(time.Millisecond).
		SetDrainTimeout(time.Second).
		Build()
	require.NoError(t, err)
	return publisher
}

func TestPublisherEnqueueIsBoundedAndDrains(t *testing.T) {
	producer := &fakeAuditProducer{}
	admin := &fakeAuditAdmin{}
	publisher := buildTestPublisher(t, producer, admin, 1, 0)

	record := testAuditRecord("tenant-a")
	require.True(t, publisher.Enqueue(record))
	require.NoError(t, publisher.Close())

	require.Len(t, producer.messages, 1)
	require.Equal(t, testAuditTopicPrefix+"tenant-a", producer.messages[0].Topic)
	require.Equal(t, record.GetId(), string(producer.messages[0].Key.(sarama.StringEncoder)))
	var decoded privatev1.AuditRecord
	value, err := producer.messages[0].Value.Encode()
	require.NoError(t, err)
	require.NoError(t, proto.Unmarshal(value, &decoded))
	require.True(t, proto.Equal(record, &decoded))
	require.Equal(t, []string{testAuditTopicPrefix + "tenant-a"}, admin.topics)
}

func TestPublisherEnsureTopicReturnsContextError(t *testing.T) {
	admin := &fakeAuditAdmin{}
	publisher := buildTestPublisher(t, &fakeAuditProducer{}, admin, 1, 0)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := publisher.ensureTopic(ctx, testAuditTopicPrefix+"tenant-canceled")
	require.ErrorIs(t, err, context.Canceled)
	require.Empty(t, admin.topics)
	require.NoError(t, publisher.Close())
}

func TestPublisherRetriesFailedSend(t *testing.T) {
	producer := &fakeAuditProducer{sendErrs: []error{errors.New("transient"), nil}}
	admin := &fakeAuditAdmin{}
	publisher := buildTestPublisher(t, producer, admin, 2, 1)
	require.True(t, publisher.Enqueue(testAuditRecord("tenant-b")))
	require.NoError(t, publisher.Close())
	require.Len(t, producer.messages, 2)
}

func TestPublisherCountsOnlyFinalDeliveryFailures(t *testing.T) {
	producer := &fakeAuditProducer{sendErrs: []error{errors.New("transient"), errors.New("failed")}}
	publisher := buildTestPublisher(t, producer, &fakeAuditAdmin{}, 1, 1)
	require.True(t, publisher.Enqueue(testAuditRecord("tenant-a")))
	require.NoError(t, publisher.Close())
	require.Len(t, producer.messages, 2)
	require.Equal(t, 1.0, testutil.ToFloat64(publisher.dropped))
}

func TestPublisherQueueDropsWhenFull(t *testing.T) {
	producer := &fakeAuditProducer{entered: make(chan struct{}, 1), release: make(chan struct{})}
	admin := &fakeAuditAdmin{}
	publisher := buildTestPublisher(t, producer, admin, 1, 0)
	require.True(t, publisher.Enqueue(testAuditRecord("tenant-full")))
	require.Eventually(t, func() bool {
		select {
		case <-producer.entered:
			return true
		default:
			return false
		}
	}, time.Second, time.Millisecond)
	require.True(t, publisher.Enqueue(testAuditRecord("tenant-full")))
	require.False(t, publisher.Enqueue(testAuditRecord("tenant-full")))
	require.Equal(t, 1.0, testutil.ToFloat64(publisher.dropped))
	close(producer.release)
	require.NoError(t, publisher.Close())
	require.Len(t, producer.messages, 2)
}

func testAuditRecord(tenant string) *privatev1.AuditRecord {
	return &privatev1.AuditRecord{
		Id:        proto.String("event-1"),
		Metadata:  &privatev1.Metadata{Name: "event-1", Tenant: tenant},
		RequestId: "request-1",
		Action:    "/osac.public.v1.Clusters/Create",
		Outcome:   "OK",
	}
}

type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }
