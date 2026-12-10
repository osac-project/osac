/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package servers

import (
	"context"
	"errors"
	"log/slog"

	"github.com/IBM/sarama"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("Audit consumer error classification", func() {
	It("classifies Kafka errors without exposing error details", func() {
		consumer := &auditConsumer{}
		Expect(consumer.errorType(sarama.ConsumerError{
			Topic: "osac.audit.tenant-a", Err: errors.New("private broker detail"),
		})).To(Equal("consumer"))
		Expect(consumer.errorType(errors.New("private database detail"))).To(Equal("other"))
		Expect(consumer.errorType(nil)).To(Equal("unknown"))
	})
})

var _ = Describe("Audit consumer message processing", func() {
	var processor *auditPartitionProcessor
	var processorCtx context.Context
	var txManager database.TxManager

	BeforeEach(func() {
		var err error
		txManager, err = database.NewTxManager().SetLogger(logger).SetPool(testPool).Build()
		Expect(err).ToNot(HaveOccurred())
		processorCtx = context.Background()
		processor = &auditPartitionProcessor{
			logger:      slog.Default(),
			txManager:   txManager,
			topicPrefix: "osac.audit.",
		}
	})

	It("persists the record in its own transaction when the topic owner matches", func() {
		recordDAO, err := dao.NewGenericDAO[*privatev1.AuditRecord]().
			SetLogger(logger).
			SetTableName("audit_records").
			SetTenancyLogic(auditTenancyLogic{}).
			Build()
		Expect(err).ToNot(HaveOccurred())
		processor.recordDAO = recordDAO

		record := auditTestRecord("event-1", "tenant-a")
		Expect(processor.process(processorCtx, auditTestMessage("osac.audit.tenant-a", record))).To(Succeed())

		var storedTenant string
		Expect(testPool.QueryRow(processorCtx, `select tenant from audit_records where id = $1`, "event-1").
			Scan(&storedTenant)).To(Succeed())
		Expect(storedTenant).To(Equal("tenant-a"))

		var storedName string
		Expect(testPool.QueryRow(processorCtx, `select name from audit_records where id = $1`, "event-1").
			Scan(&storedName)).To(Succeed())
		Expect(storedName).To(Equal("event-1"))
	})

	It("persists system-owned records from the system topic", func() {
		recordDAO, err := dao.NewGenericDAO[*privatev1.AuditRecord]().
			SetLogger(logger).
			SetTableName("audit_records").
			SetTenancyLogic(auditTenancyLogic{}).
			Build()
		Expect(err).ToNot(HaveOccurred())
		processor.recordDAO = recordDAO

		record := auditTestRecord("system-event", "system")
		Expect(processor.process(processorCtx, auditTestMessage("osac.audit.system", record))).To(Succeed())

		var storedTenant string
		err = testPool.QueryRow(processorCtx,
			`select tenant from audit_records where id = $1`, "system-event",
		).Scan(&storedTenant)
		Expect(err).ToNot(HaveOccurred())
		Expect(storedTenant).To(Equal("system"))
	})

	It("does not persist records when topic ownership disagrees with metadata", func() {
		recordDAO, err := dao.NewGenericDAO[*privatev1.AuditRecord]().
			SetLogger(logger).
			SetTableName("audit_records").
			SetTenancyLogic(auditTenancyLogic{}).
			Build()
		Expect(err).ToNot(HaveOccurred())
		processor.recordDAO = recordDAO

		record := auditTestRecord("event-2", "tenant-a")
		Expect(processor.process(processorCtx, auditTestMessage("osac.audit.tenant-b", record))).To(Succeed())
		var count int
		Expect(testPool.QueryRow(context.Background(), `select count(*) from audit_records where id = $1`, "event-2").
			Scan(&count)).To(Succeed())
		Expect(count).To(BeZero())
	})

	It("drops malformed and incomplete records without persisting them", func() {
		recordDAO, err := dao.NewGenericDAO[*privatev1.AuditRecord]().
			SetLogger(logger).
			SetTableName("audit_records").
			SetTenancyLogic(auditTenancyLogic{}).
			Build()
		Expect(err).ToNot(HaveOccurred())
		processor.recordDAO = recordDAO

		for _, message := range []*sarama.ConsumerMessage{
			{Topic: "osac.audit.tenant-a", Value: []byte("not protobuf")},
			auditTestMessage("osac.audit.tenant-a", &privatev1.AuditRecord{Id: proto.String("missing-metadata")}),
			auditTestMessage("osac.audit.tenant-a", auditTestRecord("", "tenant-a")),
			auditTestMessage("osac.audit.", auditTestRecord("missing-owner", "tenant-a")),
			auditTestMessage("osac.audit.tenant-a.nested", auditTestRecord("nested-owner", "tenant-a")),
		} {
			Expect(processor.process(processorCtx, message)).To(Succeed())
		}
		var count int
		Expect(testPool.QueryRow(context.Background(), `select count(*) from audit_records`).Scan(&count)).
			To(Succeed())
		Expect(count).To(BeZero())
	})

	It("handles duplicate IDs idempotently but propagates other persistence errors", func() {
		recordDAO, err := dao.NewGenericDAO[*privatev1.AuditRecord]().
			SetLogger(logger).
			SetTableName("audit_records").
			SetTenancyLogic(auditTenancyLogic{}).
			Build()
		Expect(err).ToNot(HaveOccurred())
		processor.recordDAO = recordDAO

		record := auditTestRecord("event-duplicate", "tenant-a")
		Expect(processor.process(processorCtx, auditTestMessage("osac.audit.tenant-a", record))).To(Succeed())

		Expect(processor.process(processorCtx, auditTestMessage("osac.audit.tenant-a", record))).To(Succeed())

		invalid := auditTestRecord("event-invalid-project", "tenant-a")
		invalid.GetMetadata().Project = "not a valid ltree!"
		err = processor.process(processorCtx, auditTestMessage("osac.audit.tenant-a", invalid))
		Expect(err).To(MatchError(ContainSubstring("failed to persist audit record")))
	})
})

var _ = Describe("Audit consumer tenancy policy", func() {
	It("allows explicit record tenants and has no DAO read visibility", func() {
		logic := auditTenancyLogic{}

		assignable, err := logic.DetermineAssignableTenants(context.Background())
		Expect(err).ToNot(HaveOccurred())
		Expect(assignable.Contains("tenant-a")).To(BeTrue())
		Expect(assignable.Contains("tenant-b")).To(BeTrue())

		defaultTenant, err := logic.DetermineDefaultTenant(context.Background())
		Expect(defaultTenant).To(BeEmpty())
		Expect(err).To(MatchError("audit records require an explicit owning tenant"))

		visibility, err := logic.DetermineVisibility(context.Background())
		Expect(err).ToNot(HaveOccurred())
		Expect(visibility.IsZero()).To(BeTrue())
	})
})

func auditTestRecord(id, tenant string) *privatev1.AuditRecord {
	return &privatev1.AuditRecord{
		Id: proto.String(id),
		Metadata: &privatev1.Metadata{
			Name:   id,
			Tenant: tenant,
		},
	}
}

func auditTestMessage(topic string, record *privatev1.AuditRecord) *sarama.ConsumerMessage {
	data, err := proto.Marshal(record)
	Expect(err).ToNot(HaveOccurred())
	return &sarama.ConsumerMessage{Topic: topic, Value: data}
}
