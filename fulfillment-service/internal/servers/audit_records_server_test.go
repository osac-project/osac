/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package servers

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("AuditRecordsServer", func() {
	It("lists only records owned by authorized tenant admins before filtering and paging", func() {
		seed := func(id, owner, requestID, action string) {
			record := &privatev1.AuditRecord{}
			record.SetId(id)
			record.SetRequestId(requestID)
			record.SetEventTimestamp(timestamppb.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)))
			record.SetAction(action)
			data, err := protojson.Marshal(record)
			Expect(err).ToNot(HaveOccurred())
			_, err = suiteTx.Exec(ctx, `insert into audit_records
				(id, name, tenant, deletion_timestamp, project, labels, annotations, data)
				values ($1, $1, $2, 'epoch'::timestamptz, ''::ltree, '{}'::jsonb, '{}'::jsonb, $3::jsonb)`,
				id, owner, data,
			)
			Expect(err).ToNot(HaveOccurred())
		}

		seed("a-1", "tenant-a", "shared-request", "create")
		seed("a-2", "tenant-a", "request-a2", "delete")
		seed("a-3", "tenant-a", "shared-request", "create")
		seed("b-1", "tenant-b", "shared-request", "create")
		seed("sys-1", "system", "system-request", "create")
		seed("shared-1", "shared", "shared-request", "create")

		server, err := NewAuditRecordsServer().SetLogger(logger).Build()
		Expect(err).ToNot(HaveOccurred())
		request := &publicv1.AuditRecordsListRequest{}
		request.SetFilter(`this.action == 'create'`)
		request.SetLimit(1)
		ctxA := auth.ContextWithSubject(ctx, &auth.Subject{
			User:               "tenant-admin",
			TenantAdminTenants: []string{"tenant-a"},
		})
		response, err := server.List(ctxA, request)
		Expect(err).ToNot(HaveOccurred())
		Expect(response.GetTotal()).To(Equal(int32(2)))
		Expect(response.GetSize()).To(Equal(int32(1)))
		Expect(response.GetItems()).To(HaveLen(1))
		Expect(response.GetItems()[0].GetId()).To(Equal("a-1"))
		Expect(response.GetItems()[0].GetMetadata().GetTenant()).To(Equal("tenant-a"))
		Expect(response.GetItems()[0].GetMetadata().GetDeletionTimestamp()).To(BeNil())

		offsetRequest := &publicv1.AuditRecordsListRequest{}
		offsetRequest.SetOffset(1)
		offsetResponse, err := server.List(ctxA, offsetRequest)
		Expect(err).ToNot(HaveOccurred())
		Expect(offsetResponse.GetTotal()).To(Equal(int32(3)))
		Expect(offsetResponse.GetItems()).To(HaveLen(2))
		Expect(offsetResponse.GetItems()[0].GetId()).To(Equal("a-2"))

		countRequest := &publicv1.AuditRecordsListRequest{}
		countRequest.SetFilter(`this.action == 'create'`)
		countRequest.SetLimit(0)
		countRequest.SetOffset(0)
		countResponse, err := server.List(auth.ContextWithSubject(ctx, &auth.Subject{
			User:               "tenant-admin",
			TenantAdminTenants: []string{"tenant-a"},
		}), countRequest)
		Expect(err).ToNot(HaveOccurred())
		Expect(countResponse.GetTotal()).To(Equal(int32(2)))
		Expect(countResponse.GetItems()).To(BeEmpty())

		platformResponse, err := server.List(auth.ContextWithSubject(ctx, &auth.Subject{
			User:           "provider-admin",
			PlatformScoped: true,
		}), &publicv1.AuditRecordsListRequest{Limit: proto.Int32(0)})
		Expect(err).ToNot(HaveOccurred())
		Expect(platformResponse.GetTotal()).To(Equal(int32(6)))

	})

	It("rejects invalid CEL and negative limits", func() {
		server, err := NewAuditRecordsServer().SetLogger(logger).Build()
		Expect(err).ToNot(HaveOccurred())
		base := auth.ContextWithSubject(ctx, &auth.Subject{
			User:               "tenant-admin",
			TenantAdminTenants: []string{testTenant},
		})
		request := &publicv1.AuditRecordsListRequest{}
		request.SetFilter(`this.not_a_record_field == 'x'`)
		_, err = server.List(base, request)
		Expect(err).To(HaveOccurred())

		request = &publicv1.AuditRecordsListRequest{}
		request.SetLimit(-1)
		_, err = server.List(base, request)
		Expect(err).To(HaveOccurred())
	})

	It("exposes only List on the public AuditRecords service", func() {
		service := (&publicv1.AuditRecords_ServiceDesc).ServiceName
		Expect(service).To(Equal("osac.public.v1.AuditRecords"))
		Expect(publicv1.AuditRecords_ServiceDesc.Methods).To(HaveLen(1))
		Expect(publicv1.AuditRecords_ServiceDesc.Methods[0].MethodName).To(Equal("List"))
	})

	It("returns no records for an authenticated subject without a tenant-admin assignment", func() {
		server, err := NewAuditRecordsServer().SetLogger(logger).Build()
		Expect(err).ToNot(HaveOccurred())
		response, err := server.List(auth.ContextWithSubject(ctx, &auth.Subject{User: "ordinary-user"}),
			&publicv1.AuditRecordsListRequest{})
		Expect(err).ToNot(HaveOccurred())
		Expect(response.GetItems()).To(BeEmpty())
		Expect(response.GetTotal()).To(BeZero())
	})
})
