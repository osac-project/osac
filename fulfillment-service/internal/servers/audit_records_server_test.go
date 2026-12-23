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

	It("lists only records owned by the authorized tenant before filtering and paging", func() {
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
			Tenant:             "tenant-a",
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
			Tenant:             "tenant-a",
			TenantAdminTenants: []string{"tenant-a"},
		}), countRequest)
		Expect(err).ToNot(HaveOccurred())
		Expect(countResponse.GetTotal()).To(Equal(int32(2)))
		Expect(countResponse.GetItems()).To(BeEmpty())
	})

	DescribeTable("uses the authorized tenant or platform scope, not HomeTenant",
		func(subject *auth.Subject, expectedIDs []string, filteredTotal int) {
			seed("a-1", "tenant-a", "shared-request", "create")
			seed("b-1", "tenant-b", "shared-request", "create")
			seed("sys-1", "system", "shared-request", "create")
			seed("shared-1", "shared", "shared-request", "create")

			server, err := NewAuditRecordsServer().SetLogger(logger).Build()
			Expect(err).ToNot(HaveOccurred())
			callCtx := auth.ContextWithSubject(ctx, subject)
			response, err := server.List(callCtx, &publicv1.AuditRecordsListRequest{})
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetTotal()).To(Equal(int32(len(expectedIDs))))
			var ids []string
			for _, item := range response.GetItems() {
				ids = append(ids, item.GetId())
			}
			Expect(ids).To(ConsistOf(expectedIDs))

			count, err := server.List(callCtx, &publicv1.AuditRecordsListRequest{Limit: proto.Int32(0)})
			Expect(err).ToNot(HaveOccurred())
			Expect(count.GetTotal()).To(Equal(int32(len(expectedIDs))))
			Expect(count.GetItems()).To(BeEmpty())

			filtered, err := server.List(callCtx, &publicv1.AuditRecordsListRequest{
				Filter: proto.String(`this.metadata.tenant == 'tenant-b'`),
				Limit:  proto.Int32(0),
			})
			Expect(err).ToNot(HaveOccurred())
			Expect(filtered.GetTotal()).To(Equal(int32(filteredTotal)))
		},
		Entry("platform scope covers every record-owning tenant",
			&auth.Subject{User: "provider-admin", Tenant: "system", HomeTenant: "system", PlatformScoped: true},
			[]string{"a-1", "b-1", "sys-1", "shared-1"}, 1),
		Entry("tenant scope in system returns only system records",
			&auth.Subject{User: "provider-reader", Tenant: "system"},
			[]string{"sys-1"}, 0),
		Entry("a different HomeTenant does not narrow platform scope",
			&auth.Subject{User: "provider-admin", Tenant: "system", HomeTenant: "tenant-a", PlatformScoped: true},
			[]string{"a-1", "b-1", "sys-1", "shared-1"}, 1),
		Entry("the authorized Tenant takes precedence over HomeTenant",
			&auth.Subject{User: "audit-reader", Tenant: "tenant-a", HomeTenant: "tenant-b"},
			[]string{"a-1"}, 0),
		Entry("other tenant-admin assignments do not expand the authorized tenant",
			&auth.Subject{User: "tenant-admin", Tenant: "tenant-a", TenantAdminTenants: []string{"tenant-a", "tenant-b"}},
			[]string{"a-1"}, 0),
		Entry("a method-authorized caller does not need a particular built-in role",
			&auth.Subject{User: "custom-audit-reader", Tenant: "tenant-a"},
			[]string{"a-1"}, 0),
		Entry("platform scope does not require a known HomeTenant",
			&auth.Subject{User: "provider-admin", Tenant: "system", PlatformScoped: true},
			[]string{"a-1", "b-1", "sys-1", "shared-1"}, 1),
		Entry("HomeTenant and other grants alone do not confer audit visibility",
			&auth.Subject{User: "tenant-admin", HomeTenant: "tenant-a", TenantAdminTenants: []string{"tenant-a", "tenant-b"}},
			[]string{}, 0),
	)

	It("rejects invalid CEL and negative limits", func() {
		server, err := NewAuditRecordsServer().SetLogger(logger).Build()
		Expect(err).ToNot(HaveOccurred())
		base := auth.ContextWithSubject(ctx, &auth.Subject{
			User:               "tenant-admin",
			Tenant:             testTenant,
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

	It("returns no records without an authenticated tenant", func() {
		seed("sys-1", "system", "system-request", "create")
		server, err := NewAuditRecordsServer().SetLogger(logger).Build()
		Expect(err).ToNot(HaveOccurred())
		response, err := server.List(auth.ContextWithSubject(ctx, &auth.Subject{User: "ordinary-user"}),
			&publicv1.AuditRecordsListRequest{})
		Expect(err).ToNot(HaveOccurred())
		Expect(response.GetItems()).To(BeEmpty())
		Expect(response.GetTotal()).To(BeZero())
	})
})
