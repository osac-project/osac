/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package it

import (
	"context"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("Tenant onboarding status", func() {
	var (
		ctx            context.Context
		publicClient   publicv1.TenantsClient
		privateClient  privatev1.TenantsClient
		projectsClient privatev1.ProjectsClient
	)

	BeforeEach(func() {
		ctx = context.Background()
		publicClient = publicv1.NewTenantsClient(tool.ExternalView().AdminConn())
		privateClient = privatev1.NewTenantsClient(tool.InternalView().AdminConn())
		projectsClient = privatev1.NewProjectsClient(tool.InternalView().AdminConn())
	})

	It("Computes onboarding status from persisted conditions", func() {
		name := fmt.Sprintf("onboarding-%s", uuid.New())

		privateCreate, err := privateClient.Create(ctx, privatev1.TenantsCreateRequest_builder{
			Object: privatev1.Tenant_builder{
				Metadata: &privatev1.Metadata{Name: name},
				Status: privatev1.TenantStatus_builder{
					Onboarded:     false,
					State:         privatev1.TenantState_TENANT_STATE_SYNCED,
					IdpTenantName: name,
					Conditions: []*privatev1.TenantCondition{
						privatev1.TenantCondition_builder{
							Type:   privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY,
							Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
						}.Build(),
						privatev1.TenantCondition_builder{
							Type:   privatev1.TenantConditionType_TENANT_CONDITION_TYPE_STORAGE_READY,
							Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
						}.Build(),
						privatev1.TenantCondition_builder{
							Type:   privatev1.TenantConditionType_TENANT_CONDITION_TYPE_VAULT_READY,
							Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
						}.Build(),
						privatev1.TenantCondition_builder{
							Type:   privatev1.TenantConditionType_TENANT_CONDITION_TYPE_BREAK_GLASS_CREDENTIALS_READY,
							Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
						}.Build(),
					},
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		id := privateCreate.GetObject().GetId()

		DeferCleanup(func(cleanupCtx context.Context) {
			deleteTenant(cleanupCtx, privateClient, projectsClient, id, name)
		})

		publicGet, err := publicClient.Get(ctx, publicv1.TenantsGetRequest_builder{Id: id}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(publicGet.GetObject().GetStatus().GetOnboarded()).To(BeTrue())

		privateGet, err := privateClient.Get(ctx, privatev1.TenantsGetRequest_builder{Id: id}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(privateGet.GetObject().GetStatus().GetOnboarded()).To(BeTrue())
		Expect(privateGet.GetObject().GetStatus().GetState()).To(Equal(privatev1.TenantState_TENANT_STATE_SYNCED))
		defaultNetworking := findTenantCondition(
			privateGet.GetObject().GetStatus().GetConditions(),
			privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY,
		)
		Expect(defaultNetworking).NotTo(BeNil())
		Expect(defaultNetworking.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
	})

	It("Prevents persisted onboarding status writes", func() {
		name := fmt.Sprintf("onboarding-write-%s", uuid.New())

		publicCreate, err := publicClient.Create(ctx, publicv1.TenantsCreateRequest_builder{
			Object: publicv1.Tenant_builder{
				Metadata: &publicv1.Metadata{Name: name},
				Status:   publicv1.TenantStatus_builder{Onboarded: true}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(publicCreate.GetObject().HasStatus()).To(BeFalse())
		Expect(publicCreate.GetObject().GetStatus().GetOnboarded()).To(BeFalse())
		id := publicCreate.GetObject().GetId()

		DeferCleanup(func(cleanupCtx context.Context) {
			deleteTenant(cleanupCtx, privateClient, projectsClient, id, name)
		})

		privateUpdate, err := privateClient.Update(ctx, privatev1.TenantsUpdateRequest_builder{
			Object: privatev1.Tenant_builder{
				Id:     id,
				Status: privatev1.TenantStatus_builder{Onboarded: true}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.onboarded"}},
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(privateUpdate.GetObject().GetStatus().GetOnboarded()).To(BeFalse())

		publicRestore, err := publicClient.Update(ctx, publicv1.TenantsUpdateRequest_builder{
			Object: publicv1.Tenant_builder{
				Id: id,
				Metadata: &publicv1.Metadata{
					Name:   name,
					Labels: map[string]string{"public": "true"},
				},
				Status: publicv1.TenantStatus_builder{Onboarded: false}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels"}},
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(publicRestore.GetObject().GetMetadata().GetLabels()).
			To(HaveKeyWithValue("public", "true"))
		Expect(publicRestore.GetObject().GetStatus().GetOnboarded()).To(BeFalse())

		_, err = publicClient.Update(ctx, publicv1.TenantsUpdateRequest_builder{
			Object: publicv1.Tenant_builder{
				Id:       id,
				Metadata: &publicv1.Metadata{Name: name},
				Status:   publicv1.TenantStatus_builder{}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.onboarded"}},
		}.Build())
		Expect(err).To(HaveOccurred())
		status, ok := grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
		Expect(status.Message()).To(ContainSubstring("OUTPUT_ONLY"))
	})
})
