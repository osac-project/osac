/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package tenant

import (
	"context"
	"errors"
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/timestamppb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/osac-project/osac/fulfillment-service/internal/controllers"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/labels"
	"github.com/osac-project/osac/fulfillment-service/internal/masks"
	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("Tenant storage onboarding feedback", func() {
	const conditionType = privatev1.TenantConditionType_TENANT_CONDITION_TYPE_STORAGE_READY
	const sourceType = string(osacv1alpha1.TenantConditionStorageReady)
	const complete = privatev1.ConditionStatus_CONDITION_STATUS_TRUE
	const pending = privatev1.ConditionStatus_CONDITION_STATUS_FALSE
	const unknown = privatev1.ConditionStatus_CONDITION_STATUS_UNSPECIFIED
	var (
		ctx        context.Context
		hubs       *controllers.MockHubsClient
		cache      *controllers.MockHubCache
		tenants    *readinessTenantsClient
		reconciler *function
		tenant     *privatev1.Tenant
		scheme     *runtime.Scheme
		transition time.Time
	)
	condition := func(object *privatev1.Tenant) *privatev1.TenantCondition {
		for _, c := range object.GetStatus().GetConditions() {
			if c.GetType() == conditionType {
				return c
			}
		}
		return nil
	}
	objectWithReason := func(
		status metav1.ConditionStatus,
		reason string,
		message string,
	) *osacv1alpha1.Tenant {
		return &osacv1alpha1.Tenant{
			Name: "tenant-a", Namespace: "hub-ns", Generation: 8,
			Labels: map[string]string{labels.TenantID: "api-id"},
			Status: osacv1alpha1.TenantStatus{
				Phase: osacv1alpha1.TenantPhaseReady,
				Conditions: []metav1.Condition{{
					Type: sourceType, Status: status, Reason: reason,
					Message: message, ObservedGeneration: 3,
					LastTransitionTime: metav1.NewTime(transition),
				}},
			},
		}
	}
	object := func(status metav1.ConditionStatus) *osacv1alpha1.Tenant {
		reason, message := "Found", "Storage onboarding completed"
		switch status {
		case metav1.ConditionFalse:
			reason, message = "NotFound", "Storage resources are missing"
		case metav1.ConditionUnknown:
			reason, message = "StorageReadyStatusUnknown", "Storage status is unknown"
		}
		return objectWithReason(status, reason, message)
	}
	BeforeEach(func() {
		ctx = context.Background()
		ctrl := gomock.NewController(GinkgoT())
		hubs = controllers.NewMockHubsClient(ctrl)
		cache = controllers.NewMockHubCache(ctrl)
		tenants = &readinessTenantsClient{}
		reconciler = &function{logger: logger, hubsClient: hubs, hubCache: cache,
			tenantsClient: tenants, maskCalculator: masks.NewCalculator().Build()}
		tenant = privatev1.Tenant_builder{
			Id: "api-id", Metadata: privatev1.Metadata_builder{
				Name: "tenant-a", Tenant: "tenant-a", Version: 7,
				Finalizers: []string{finalizers.TenantLifecycle, finalizers.TenantOnboarding},
			}.Build(),
			Status: privatev1.TenantStatus_builder{
				State: privatev1.TenantState_TENANT_STATE_FAILED,
				Conditions: []*privatev1.TenantCondition{
					privatev1.TenantCondition_builder{
						Type:   privatev1.TenantConditionType_TENANT_CONDITION_TYPE_VAULT_READY,
						Status: complete, Reason: new("NamespaceReady"),
					}.Build(),
					privatev1.TenantCondition_builder{
						Type:   privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY,
						Status: complete, Reason: new("AllResourcesReady"),
					}.Build(),
				},
			}.Build(),
		}.Build()
		scheme = runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		transition = time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC)
	})
	clientWith := func(objects ...clnt.Object) clnt.Client {
		return fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&osacv1alpha1.Tenant{}).WithObjects(objects...).Build()
	}
	observe := func(clients ...clnt.Client) {
		items := make([]*privatev1.Hub, len(clients))
		for i, client := range clients {
			id := fmt.Sprintf("hub-%d", i)
			items[i] = privatev1.Hub_builder{Id: id}.Build()
			cache.EXPECT().Get(gomock.Any(), id).Return(&controllers.HubEntry{Namespace: "hub-ns", Client: client}, nil)
		}
		hubs.EXPECT().List(gomock.Any(), gomock.Any()).Return(privatev1.HubsListResponse_builder{
			Items: items, Size: int32(len(items)), Total: int32(len(items)),
		}.Build(), nil)
	}
	check := func(want privatev1.ConditionStatus) *privatev1.TenantCondition {
		Expect(reconciler.Run(ctx, tenant)).To(Succeed())
		Expect(tenants.updates).To(HaveLen(1))
		saved := tenants.updates[0].GetObject()
		Expect(tenants.updates[0].GetLock()).To(BeTrue())
		Expect(saved.GetMetadata().GetVersion()).To(Equal(int32(7)))
		Expect(saved.GetStatus().GetConditions()[0].GetStatus()).To(Equal(complete))
		Expect(saved.GetStatus().GetConditions()[1].GetStatus()).To(Equal(complete))
		c := condition(saved)
		Expect(c).NotTo(BeNil())
		Expect(c.GetStatus()).To(Equal(want))
		return c
	}

	It("defines a private storage condition and exposes only onboarding publicly", func() {
		value := conditionType.Descriptor().Values().ByNumber(protoreflect.EnumNumber(conditionType))
		Expect(value).NotTo(BeNil())
		Expect(string(value.Name())).To(Equal("TENANT_CONDITION_TYPE_STORAGE_READY"))

		breakGlass := privatev1.TenantConditionType_TENANT_CONDITION_TYPE_BREAK_GLASS_CREDENTIALS_READY
		value = breakGlass.Descriptor().Values().ByNumber(protoreflect.EnumNumber(breakGlass))
		Expect(value).NotTo(BeNil())
		Expect(string(value.Name())).To(Equal("TENANT_CONDITION_TYPE_BREAK_GLASS_CREDENTIALS_READY"))
		Expect(protoreflect.EnumNumber(breakGlass)).To(Equal(protoreflect.EnumNumber(5)))

		statusField := (&publicv1.Tenant{}).ProtoReflect().Descriptor().Fields().ByName("status")
		Expect(statusField).NotTo(BeNil())
		statusFields := statusField.Message().Fields()
		Expect(statusFields.Len()).To(Equal(1))
		Expect(string(statusFields.Get(0).Name())).To(Equal("onboarded"))
		Expect(statusFields.Get(0).Number()).To(Equal(protoreflect.FieldNumber(1)))

		privateStatus := (&privatev1.Tenant{}).ProtoReflect().Descriptor().
			Fields().ByName("status").Message()
		Expect(privateStatus.Fields().ByName("onboarded").Number()).
			To(Equal(protoreflect.FieldNumber(1)))
		Expect(privateStatus.Fields().ByName("state").Number()).
			To(Equal(protoreflect.FieldNumber(2)))
		Expect(privateStatus.Fields().ByName("message").Number()).
			To(Equal(protoreflect.FieldNumber(3)))
		Expect(privateStatus.Fields().ByName("idp_tenant_name").Number()).
			To(Equal(protoreflect.FieldNumber(4)))
		Expect(privateStatus.Fields().ByName("break_glass_user_id").Number()).
			To(Equal(protoreflect.FieldNumber(5)))
		Expect(privateStatus.Fields().ByName("conditions").Number()).
			To(Equal(protoreflect.FieldNumber(6)))
	})
	DescribeTable("maps operator evidence through the reason codebook",
		func(
			sourceStatus metav1.ConditionStatus,
			wantStatus privatev1.ConditionStatus,
			wantReason string,
			wantMessage string,
		) {
			observe(clientWith(object(sourceStatus)))
			c := check(wantStatus)
			Expect(c.GetReason()).To(Equal(wantReason))
			Expect(c.GetMessage()).To(Equal(wantMessage))
			Expect(proto.Equal(c.GetLastTransitionTime(), timestamppb.New(transition))).To(BeTrue())
		},
		Entry(
			"missing storage",
			metav1.ConditionFalse,
			pending,
			"StorageResourcesMissing",
			"Required workload storage resources are missing",
		),
		Entry(
			"ambiguous storage",
			metav1.ConditionUnknown,
			unknown,
			"StorageReadyStatusUnknown",
			"Workload storage onboarding status is unknown",
		),
		Entry(
			"completed storage",
			metav1.ConditionTrue,
			complete,
			"StorageReady",
			"Workload storage onboarding completed successfully",
		),
	)
	DescribeTable("does not derive storage readiness from infrastructure readiness", func(phase osacv1alpha1.TenantPhaseType) {
		cr := object(metav1.ConditionTrue)
		cr.Status.Phase = phase
		observe(clientWith(cr))
		check(complete)
	}, Entry("progressing", osacv1alpha1.TenantPhaseProgressing), Entry("failed", osacv1alpha1.TenantPhaseFailed))
	DescribeTable("keeps missing operator evidence incomplete", func(missing string) {
		switch missing {
		case "hubs":
			observe()
		case "tenant":
			observe(clientWith())
		case "condition":
			cr := object(metav1.ConditionTrue)
			cr.Status.Conditions[0].Type = "StorageBackendReady"
			observe(clientWith(cr))
		}
		c := check(pending)
		Expect(c.GetReason()).To(Equal("StorageReadyPending"))
	}, Entry("no hubs", "hubs"), Entry("no Tenant CR", "tenant"), Entry("legacy storage condition only", "condition"))
	DescribeTable("reports unknown when hub observation is not configured", func(missing string) {
		if missing != "cache" {
			reconciler.hubsClient = nil
		}
		if missing != "client" {
			reconciler.hubCache = nil
		}
		Expect(check(unknown).GetReason()).To(Equal("StorageReadyStatusUnknown"))
	}, Entry("missing hubs client", "client"), Entry("missing hub cache", "cache"), Entry("both missing", "both"))
	It("reports unavailable observation after a previous completion without claiming pending onboarding", func() {
		observe(clientWith(object(metav1.ConditionTrue)))
		check(complete)
		tenant = proto.Clone(tenants.updates[0].GetObject()).(*privatev1.Tenant)
		tenants.updates = nil
		reconciler.hubsClient = nil
		reconciler.hubCache = nil
		c := check(unknown)
		Expect(c.GetReason()).To(Equal("StorageReadyStatusUnknown"))
		Expect(c.GetMessage()).To(Equal("Workload storage onboarding status is unknown"))
		Expect(c.GetLastTransitionTime().AsTime()).To(BeTemporally(">", transition))

		tenant = proto.Clone(tenants.updates[0].GetObject()).(*privatev1.Tenant)
		tenants.updates = nil
		Expect(reconciler.Run(ctx, tenant)).To(Succeed())
		Expect(tenants.updates).To(BeEmpty())
		Expect(proto.Equal(condition(tenant).GetLastTransitionTime(), c.GetLastTransitionTime())).To(BeTrue())
	})

	It("does not copy unsafe operator text", func() {
		observe(clientWith(objectWithReason(
			metav1.ConditionTrue,
			"UnrecognizedReason",
			"https://backend.example.test/response?token=fixtureUnsafeMessage",
		)))
		c := check(complete)
		Expect(c.GetReason()).To(Equal("OnboardingFailed"))
		Expect(c.GetMessage()).To(Equal("Onboarding failed for an unrecognized reason"))
		Expect(c.GetMessage()).NotTo(ContainSubstring("backend.example.test"))
		Expect(c.GetMessage()).NotTo(ContainSubstring("fixtureUnsafeMessage"))
	})

	It("uses the only reported storage condition across hubs", func() {
		legacy := object(metav1.ConditionTrue)
		legacy.Status.Conditions = nil
		observe(clientWith(legacy), clientWith(object(metav1.ConditionTrue)), clientWith())
		check(complete)
	})
	It("reports ambiguous reporting hubs as unknown", func() {
		observe(clientWith(object(metav1.ConditionTrue)), clientWith(object(metav1.ConditionFalse)))
		c := check(unknown)
		Expect(c.GetReason()).To(Equal("StorageReadyStatusAmbiguous"))
	})
	It("does not claim completion when a hub cannot be observed", func() {
		broken := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
			List: func(context.Context, clnt.WithWatch, clnt.ObjectList, ...clnt.ListOption) error {
				return errors.New("private endpoint details")
			},
		}).Build()
		observe(clientWith(object(metav1.ConditionTrue)), broken)
		c := check(unknown)
		Expect(c.GetReason()).To(Equal("StorageReadyStatusUnknown"))
		Expect(c.GetMessage()).NotTo(ContainSubstring("private endpoint"))
	})
	It("reports a failed hub listing as unknown", func() {
		hubs.EXPECT().List(gomock.Any(), gomock.Any()).Return(nil, errors.New("unavailable"))
		check(unknown)
	})
	DescribeTable("does not copy another tenant's completion", func(mismatch string) {
		cr := object(metav1.ConditionTrue)
		want := pending
		switch mismatch {
		case "label":
			cr.Labels[labels.TenantID] = "foreign-id"
		case "namespace":
			cr.Namespace = "foreign-ns"
		case "name":
			cr.Name = "foreign-name"
			want = unknown
		}
		observe(clientWith(cr))
		check(want)
	}, Entry("different ID", "label"), Entry("different namespace", "namespace"), Entry("mismatched name", "name"))
	It("preserves changed operator timestamps even when status stays True", func() {
		observe(clientWith(object(metav1.ConditionTrue)))
		check(complete)
		tenant = proto.Clone(tenants.updates[0].GetObject()).(*privatev1.Tenant)
		tenants.updates = nil
		cr := object(metav1.ConditionTrue)
		cr.Status.Conditions[0].Message = "New operator explanation"
		cr.Status.Conditions[0].LastTransitionTime = metav1.NewTime(transition.Add(time.Hour))
		observe(clientWith(cr))
		c := check(complete)
		Expect(c.GetReason()).To(Equal("StorageReady"))
		Expect(c.GetMessage()).To(Equal("Workload storage onboarding completed successfully"))
		Expect(c.GetLastTransitionTime().AsTime()).To(Equal(transition.Add(time.Hour)))
	})
	It("does not independently latch a previous completion", func() {
		observe(clientWith(object(metav1.ConditionTrue)))
		check(complete)
		tenant = proto.Clone(tenants.updates[0].GetObject()).(*privatev1.Tenant)
		tenants.updates = nil
		observe(clientWith(object(metav1.ConditionFalse)))
		check(pending)
	})
	It("preserves an absent operator transition timestamp", func() {
		cr := object(metav1.ConditionTrue)
		cr.Status.Conditions[0].LastTransitionTime = metav1.Time{}
		observe(clientWith(cr))
		Expect(check(complete).GetLastTransitionTime()).To(BeNil())
	})
	It("persists the onboarding aggregate from controller conditions", func() {
		tenant.GetStatus().SetOnboarded(false)
		tenant.GetStatus().SetConditions(append(tenant.GetStatus().GetConditions(),
			privatev1.TenantCondition_builder{
				Type:   privatev1.TenantConditionType_TENANT_CONDITION_TYPE_BREAK_GLASS_CREDENTIALS_READY,
				Status: complete, Reason: new("CredentialsReady"),
			}.Build(),
		))
		observe(clientWith(object(metav1.ConditionTrue)))

		check(complete)

		Expect(tenants.updates[0].GetObject().GetStatus().GetOnboarded()).To(BeTrue())
		Expect(tenants.updates[0].GetUpdateMask().GetPaths()).To(ContainElement("status.onboarded"))
	})

	It("persists a false aggregate when required evidence is missing", func() {
		tenant.GetStatus().SetOnboarded(true)
		observe(clientWith(object(metav1.ConditionTrue)))

		check(complete)

		Expect(tenants.updates[0].GetObject().GetStatus().GetOnboarded()).To(BeFalse())
		Expect(tenants.updates[0].GetUpdateMask().GetPaths()).To(ContainElement("status.onboarded"))
	})

	It("persists an unchanged false aggregate from a fallback snapshot", func() {
		observe(clientWith(object(metav1.ConditionFalse)))
		check(pending)
		saved := proto.Clone(tenants.updates[0].GetObject()).(*privatev1.Tenant)
		Expect(saved.GetStatus().GetOnboarded()).To(BeFalse())
		tenants.updates = nil

		observe(clientWith(object(metav1.ConditionFalse)))
		Expect(reconciler.Run(controllers.ContextWithFallbackSnapshot(ctx), saved)).To(Succeed())

		Expect(tenants.updates).To(HaveLen(1))
		Expect(tenants.updates[0].GetUpdateMask().GetPaths()).To(ConsistOf("status.onboarded"))
		Expect(tenants.updates[0].GetObject().GetStatus().GetOnboarded()).To(BeFalse())

		saved = proto.Clone(tenants.updates[0].GetObject()).(*privatev1.Tenant)
		tenants.updates = nil
		observe(clientWith(object(metav1.ConditionFalse)))
		Expect(reconciler.Run(ctx, saved)).To(Succeed())
		Expect(tenants.updates).To(BeEmpty())
	})

	It("preserves the saved aggregate during deletion from a fallback snapshot", func() {
		tenant.GetMetadata().SetDeletionTimestamp(timestamppb.Now())
		tenant.GetMetadata().SetFinalizers([]string{finalizers.TenantOnboarding})
		tenant.GetStatus().SetOnboarded(true)

		Expect(reconciler.Run(controllers.ContextWithFallbackSnapshot(ctx), tenant)).To(Succeed())

		Expect(tenants.updates).To(BeEmpty())
		Expect(tenant.GetStatus().GetOnboarded()).To(BeTrue())
	})

	It("preserves the saved aggregate during deletion", func() {
		tenant.GetMetadata().SetDeletionTimestamp(timestamppb.Now())
		tenant.GetMetadata().SetFinalizers([]string{finalizers.TenantOnboarding})
		tenant.GetStatus().SetOnboarded(true)

		Expect(reconciler.Run(ctx, tenant)).To(Succeed())

		Expect(tenants.updates).To(BeEmpty())
		Expect(tenant.GetStatus().GetOnboarded()).To(BeTrue())
	})

	It("does not update an unchanged projection", func() {
		observe(clientWith(object(metav1.ConditionTrue)))
		check(complete)
		tenant = proto.Clone(tenants.updates[0].GetObject()).(*privatev1.Tenant)
		tenants.updates = nil
		observe(clientWith(object(metav1.ConditionTrue)))
		Expect(reconciler.Run(ctx, tenant)).To(Succeed())
		Expect(tenants.updates).To(BeEmpty())
	})
	It("projects storage completion despite a lifecycle validation failure", func() {
		tenant.GetMetadata().SetTenant("")
		tenant.GetStatus().SetState(privatev1.TenantState_TENANT_STATE_UNSPECIFIED)
		observe(clientWith(object(metav1.ConditionTrue)))
		Expect(reconciler.Run(ctx, tenant)).To(MatchError(ContainSubstring("metadata.tenant")))
		Expect(tenants.updates).To(HaveLen(1))
		Expect(condition(tenants.updates[0].GetObject()).GetStatus()).To(Equal(complete))
		Expect(tenants.updates[0].GetUpdateMask().GetPaths()).To(ConsistOf("status.conditions"))
	})
})
