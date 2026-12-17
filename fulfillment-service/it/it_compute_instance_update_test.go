/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package it

import (
	"context"
	"slices"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	"k8s.io/client-go/util/retry"
)

const computeInstanceTestFinalizer = "integration-test"

// updateComputeInstanceTestStatus keeps the full-status mask exercise safe when
// a controller writes another status field between Get and Update.
func updateComputeInstanceTestStatus(
	ctx context.Context, client privatev1.ComputeInstancesClient, id, mask, address string,
) error {
	return retry.OnError(retry.DefaultBackoff, func(err error) bool {
		return status.Code(err) == codes.Aborted
	}, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		response, err := client.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: id}.Build())
		if err != nil {
			return err
		}
		candidate := response.GetObject()
		if !candidate.HasStatus() {
			candidate.SetStatus(&privatev1.ComputeInstanceStatus{})
		}
		candidate.GetStatus().SetInterfaces([]*privatev1.ComputeInstanceInterfaceStatus{
			privatev1.ComputeInstanceInterfaceStatus_builder{Name: "default", IpAddress: address}.Build(),
		})
		_, err = client.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
			Object: candidate, UpdateMask: catalogItemUpdateMask(mask), Lock: true,
		}.Build())
		return err
	})
}

func setComputeInstanceTestFinalizer(ctx context.Context, client privatev1.ComputeInstancesClient, id string, add bool) {
	GinkgoHelper()
	timeout := 10 * time.Second
	if !add {
		timeout = 2 * time.Minute
	}
	Eventually(func(g Gomega) bool {
		response, err := client.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: id}.Build())
		if !add && status.Code(err) == codes.NotFound {
			return true
		}
		g.Expect(err).NotTo(HaveOccurred())
		object := response.GetObject()
		values := slices.DeleteFunc(object.GetMetadata().GetFinalizers(), func(value string) bool { return value == computeInstanceTestFinalizer })
		if add {
			values = append(values, computeInstanceTestFinalizer)
		}
		object.GetMetadata().SetFinalizers(values)
		_, err = client.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{Object: object, UpdateMask: catalogItemUpdateMask("metadata.finalizers"), Lock: true}.Build())
		g.Expect(err).NotTo(HaveOccurred())
		if add {
			return true
		}
		_, err = client.Signal(ctx, privatev1.ComputeInstancesSignalRequest_builder{Id: id}.Build())
		if status.Code(err) == codes.NotFound {
			return true
		}
		g.Expect(err).NotTo(HaveOccurred())
		return false
	}, timeout, 100*time.Millisecond).Should(BeTrue())
}

var _ = Describe("Compute instance updates", Label("compute-updates", "area:vmaas"), func() {
	It("keeps provisioning failure feedback readable only to its tenant and output-only", func(ctx context.Context) {
		template := createCatalogItemComputeInstanceProvisioningTemplateFixture(ctx, nil)
		tenant, _ := createCatalogItemTenantAdminFixture(ctx)
		conn := createCatalogItemMemberFixture(ctx, tenant)
		network := createNetworkFixture(ctx, tenant, "")
		instance, err := createComputeInstanceFixture(ctx, conn, publicv1.ComputeInstanceSpec_builder{
			Template:           publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
			NetworkAttachments: []*publicv1.ComputeNetworkAttachment{network.computeInstanceAttachment()},
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		id := instance.GetId()
		publicClient := publicv1.NewComputeInstancesClient(conn)
		privateClient := privatev1.NewComputeInstancesClient(tool.InternalView().AdminConn())
		filter := "this.id == '" + id + "'"

		By("waiting for the controller to initialize the observed state")
		// Public status preservation checks need a baseline after the controller
		// has applied its initial state and transition time.
		Eventually(func(g Gomega) {
			got, getErr := publicClient.Get(ctx, publicv1.ComputeInstancesGetRequest_builder{Id: id}.Build())
			g.Expect(getErr).NotTo(HaveOccurred())
			g.Expect(got.GetObject().GetStatus().GetState()).To(Equal(publicv1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING))
			g.Expect(got.GetObject().GetStatus().GetStateTransitionTime()).NotTo(BeNil())
		}, 2*time.Minute, 100*time.Millisecond).Should(Succeed())

		writeFailure := func(failure *privatev1.ComputeInstanceProvisioningFailure) {
			GinkgoHelper()
			Expect(retry.OnError(retry.DefaultBackoff, func(err error) bool {
				return status.Code(err) == codes.Aborted
			}, func() error {
				stored, getErr := privateClient.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: id}.Build())
				if getErr != nil {
					return getErr
				}
				object := stored.GetObject()
				if !object.HasStatus() {
					object.SetStatus(&privatev1.ComputeInstanceStatus{})
				}
				if failure == nil {
					object.GetStatus().ClearLastProvisioningFailure()
				} else {
					object.GetStatus().SetLastProvisioningFailure(failure)
				}
				_, updateErr := privateClient.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
					Object: object, UpdateMask: catalogItemUpdateMask("status.last_provisioning_failure"), Lock: true,
				}.Build())
				return updateErr
			})).To(Succeed())
		}
		forged := publicv1.ComputeInstanceProvisioningFailure_builder{
			Reason:  publicv1.ComputeInstanceProvisioningFailureReason_COMPUTE_INSTANCE_PROVISIONING_FAILURE_REASON_PROVIDER_REPORTED,
			Message: "Provisioning failed.", Attempt: 99, ObservedAt: timestamppb.Now(),
		}.Build()
		rejectPublicWrite := func(failure *publicv1.ComputeInstanceProvisioningFailure) {
			GinkgoHelper()
			before, getErr := privateClient.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: id}.Build())
			Expect(getErr).NotTo(HaveOccurred())
			_, updateErr := publicClient.Update(ctx, publicv1.ComputeInstancesUpdateRequest_builder{
				Object:     publicv1.ComputeInstance_builder{Id: id, Status: publicv1.ComputeInstanceStatus_builder{LastProvisioningFailure: failure}.Build()}.Build(),
				UpdateMask: catalogItemUpdateMask("status.last_provisioning_failure"),
			}.Build())
			Expect(status.Code(updateErr)).To(Equal(codes.InvalidArgument))
			after, getErr := privateClient.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: id}.Build())
			Expect(getErr).NotTo(HaveOccurred())
			actual, expected := after.GetObject().GetStatus(), before.GetObject().GetStatus()
			Expect(proto.Equal(actual.GetLastProvisioningFailure(), expected.GetLastProvisioningFailure())).To(BeTrue())
			Expect(actual.GetState()).To(Equal(expected.GetState()))
			Expect(proto.Equal(actual.GetStateTransitionTime(), expected.GetStateTransitionTime())).To(BeTrue())
			Expect(proto.Equal(actual.GetInstanceType(), expected.GetInstanceType())).To(BeTrue())
			Expect(proto.Equal(actual.GetInstanceTypeTransitionTime(), expected.GetInstanceTypeTransitionTime())).To(BeTrue())
		}

		By("rejecting a public attempt to set absent observed status")
		Expect(instance.GetStatus().HasLastProvisioningFailure()).To(BeFalse())
		rejectPublicWrite(forged)
		observed := timestamppb.New(time.Now().Truncate(time.Second))
		for _, attempt := range []int32{1, 2} {
			By("persisting and projecting the latest private failure")
			writeFailure(privatev1.ComputeInstanceProvisioningFailure_builder{
				Reason:  privatev1.ComputeInstanceProvisioningFailureReason_COMPUTE_INSTANCE_PROVISIONING_FAILURE_REASON_TIMED_OUT,
				Message: "The provisioning attempt timed out.", Attempt: attempt, ObservedAt: observed,
			}.Build())
			got, getErr := publicClient.Get(ctx, publicv1.ComputeInstancesGetRequest_builder{Id: id}.Build())
			Expect(getErr).NotTo(HaveOccurred())
			listed, listErr := publicClient.List(ctx, publicv1.ComputeInstancesListRequest_builder{Filter: &filter}.Build())
			Expect(listErr).NotTo(HaveOccurred())
			Expect(listed.GetItems()).To(HaveLen(1))
			for _, object := range []*publicv1.ComputeInstance{got.GetObject(), listed.GetItems()[0]} {
				Expect(object.GetStatus().HasLastProvisioningFailure()).To(BeTrue())
				failure := object.GetStatus().GetLastProvisioningFailure()
				Expect(failure.GetReason()).To(Equal(publicv1.ComputeInstanceProvisioningFailureReason_COMPUTE_INSTANCE_PROVISIONING_FAILURE_REASON_TIMED_OUT))
				Expect(failure.GetMessage()).To(Equal("The provisioning attempt timed out."))
				Expect(failure.GetAttempt()).To(Equal(attempt))
				Expect(proto.Equal(failure.GetObservedAt(), observed)).To(BeTrue())
			}
			rejectPublicWrite(forged)
			rejectPublicWrite(nil)

			By("ignoring observed status echoed in a writable maskless update")
			object := got.GetObject()
			originalStatus := proto.Clone(object.GetStatus()).(*publicv1.ComputeInstanceStatus)
			object.GetStatus().SetLastProvisioningFailure(forged)
			object.GetMetadata().SetLabels(map[string]string{"failure-status-test": "preserved"})
			updated, updateErr := publicClient.Update(ctx, publicv1.ComputeInstancesUpdateRequest_builder{Object: object}.Build())
			Expect(updateErr).NotTo(HaveOccurred())
			// Disk registration may advance other observed status concurrently.
			actual := updated.GetObject().GetStatus()
			Expect(proto.Equal(actual.GetLastProvisioningFailure(), originalStatus.GetLastProvisioningFailure())).To(BeTrue())
			Expect(actual.GetState()).To(Equal(originalStatus.GetState()))
			Expect(proto.Equal(actual.GetStateTransitionTime(), originalStatus.GetStateTransitionTime())).To(BeTrue())
			Expect(proto.Equal(actual.GetInstanceType(), originalStatus.GetInstanceType())).To(BeTrue())
			Expect(proto.Equal(actual.GetInstanceTypeTransitionTime(), originalStatus.GetInstanceTypeTransitionTime())).To(BeTrue())
			Expect(updated.GetObject().GetMetadata().GetLabels()).To(HaveKeyWithValue("failure-status-test", "preserved"))
		}

		By("projecting retry progress alongside the latest failure")
		Eventually(func(g Gomega) {
			stored, getErr := privateClient.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: id}.Build())
			g.Expect(getErr).NotTo(HaveOccurred())
			object := stored.GetObject()
			object.GetStatus().SetConditions([]*privatev1.ComputeInstanceCondition{
				privatev1.ComputeInstanceCondition_builder{
					Type:   privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED,
					Status: privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
					Reason: proto.String("RetryScheduled"), Message: proto.String("A provisioning attempt failed; another attempt is scheduled."),
				}.Build(),
			})
			_, updateErr := privateClient.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
				Object: object, UpdateMask: catalogItemUpdateMask("status.conditions"), Lock: true,
			}.Build())
			g.Expect(updateErr).NotTo(HaveOccurred())
			got, getErr := publicClient.Get(ctx, publicv1.ComputeInstancesGetRequest_builder{Id: id}.Build())
			g.Expect(getErr).NotTo(HaveOccurred())
			listed, listErr := publicClient.List(ctx, publicv1.ComputeInstancesListRequest_builder{Filter: &filter}.Build())
			g.Expect(listErr).NotTo(HaveOccurred())
			g.Expect(listed.GetItems()).To(HaveLen(1))
			for _, current := range []*publicv1.ComputeInstance{got.GetObject(), listed.GetItems()[0]} {
				g.Expect(current.GetStatus().HasLastProvisioningFailure()).To(BeTrue())
				g.Expect(current.GetStatus().GetConditions()).To(ContainElement(Satisfy(func(condition *publicv1.ComputeInstanceCondition) bool {
					return condition.GetType() == publicv1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED &&
						condition.GetStatus() == publicv1.ConditionStatus_CONDITION_STATUS_FALSE && condition.GetReason() == "RetryScheduled"
				})))
			}
		}, 10*time.Second, 100*time.Millisecond).Should(Succeed())

		By("hiding the instance and its diagnostics from an unrelated tenant")
		outsider := publicv1.NewComputeInstancesClient(tool.ExternalView().UserConn())
		_, err = outsider.Get(ctx, publicv1.ComputeInstancesGetRequest_builder{Id: id}.Build())
		Expect(status.Code(err)).To(Equal(codes.NotFound))
		hidden, err := outsider.List(ctx, publicv1.ComputeInstancesListRequest_builder{Filter: &filter}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(hidden.GetItems()).To(BeEmpty())

		By("removing the optional failure through trusted feedback")
		writeFailure(nil)
		got, err := publicClient.Get(ctx, publicv1.ComputeInstancesGetRequest_builder{Id: id}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(got.GetObject().GetStatus().HasLastProvisioningFailure()).To(BeFalse())
		listed, err := publicClient.List(ctx, publicv1.ComputeInstancesListRequest_builder{Filter: &filter}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(listed.GetItems()).To(HaveLen(1))
		Expect(listed.GetItems()[0].GetStatus().HasLastProvisioningFailure()).To(BeFalse())
	})

	It("persists deletion feedback after a referenced Secret disappears", func(ctx context.Context) {
		templateID := createCatalogItemComputeInstanceProvisioningTemplateFixture(ctx, nil)
		network := createNetworkFixture(ctx, usersGroup, "")
		secretID := createCatalogItemUserDataSecretFixture(ctx, usersGroup)
		instance, err := createComputeInstanceFixture(ctx, tool.ExternalView().UserConn(), publicv1.ComputeInstanceSpec_builder{
			Template:           publicv1.ComputeInstanceTemplateReference_builder{Id: templateID, Tenant: "shared"}.Build(),
			NetworkAttachments: []*publicv1.ComputeNetworkAttachment{network.computeInstanceAttachment()},
			UserDataSource: publicv1.UserDataSource_builder{
				Secret: publicv1.SecretLocalReference_builder{Id: secretID}.Build(),
			}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())

		client := privatev1.NewComputeInstancesClient(tool.InternalView().AdminConn())
		By("waiting for the reconciler to persist its finalizer")
		// The initial controller update can overwrite a concurrently added test finalizer.
		Eventually(func(g Gomega) {
			response, err := client.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: instance.GetId()}.Build())
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(response.GetObject().GetMetadata().GetFinalizers()).To(ContainElement(finalizers.Controller))
		}, time.Minute, 100*time.Millisecond).Should(Succeed())

		setComputeInstanceTestFinalizer(ctx, client, instance.GetId(), true)
		DeferCleanup(func(ctx context.Context) {
			setComputeInstanceTestFinalizer(ctx, client, instance.GetId(), false)
		})
		beforeDeletion, err := client.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: instance.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(beforeDeletion.GetObject().GetMetadata().GetFinalizers()).To(ContainElement(computeInstanceTestFinalizer))

		_, err = client.Delete(ctx, privatev1.ComputeInstancesDeleteRequest_builder{Id: instance.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
		stored, err := client.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: instance.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(stored.GetObject().GetMetadata().HasDeletionTimestamp()).To(BeTrue())
		Expect(stored.GetObject().GetMetadata().GetFinalizers()).To(ContainElement(computeInstanceTestFinalizer))
		Expect(stored.GetObject().GetSpec().GetUserDataSource().GetSecret().GetId()).To(Equal(secretID))

		secrets := privatev1.NewSecretsClient(tool.InternalView().AdminConn())
		_, err = secrets.Delete(ctx, privatev1.SecretsDeleteRequest_builder{Id: secretID}.Build())
		Expect(err).NotTo(HaveOccurred())
		Eventually(func() codes.Code {
			_, getErr := secrets.Get(ctx, privatev1.SecretsGetRequest_builder{Id: secretID}.Build())
			return status.Code(getErr)
		}, 10*time.Second, 100*time.Millisecond).Should(Equal(codes.NotFound))

		for _, update := range []struct{ mask, address string }{
			{mask: "status", address: "192.0.2.42"},
			{mask: "status.interfaces", address: "192.0.2.43"},
		} {
			By("writing private status feedback with mask " + update.mask)
			err = updateComputeInstanceTestStatus(ctx, client, instance.GetId(), update.mask, update.address)
			Expect(err).NotTo(HaveOccurred())
			stored, err = client.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: instance.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			interfaces := stored.GetObject().GetStatus().GetInterfaces()
			Expect(interfaces).To(HaveLen(1))
			Expect(interfaces[0].GetIpAddress()).To(Equal(update.address))
			Expect(stored.GetObject().GetSpec().GetUserDataSource().GetSecret().GetId()).To(Equal(secretID))
		}

		for _, paths := range [][]string{{"spec.run_strategy"}, {"status.interfaces", "spec.run_strategy"}, {}} {
			candidate := proto.Clone(stored.GetObject()).(*privatev1.ComputeInstance)
			_, err = client.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
				Object: candidate, UpdateMask: catalogItemUpdateMask(paths...),
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument), "mask %v: %v", paths, err)
			Expect(err.Error()).To(ContainSubstring("object.spec.user_data_source.secret"))
		}
	})

	It("rejects public updates that change network attachments", func(ctx context.Context) {
		network := createNetworkFixture(ctx, usersGroup, "")
		template := createCatalogItemComputeInstanceProvisioningTemplateFixture(ctx, nil)
		instance, err := createComputeInstanceFixture(ctx, tool.ExternalView().UserConn(), publicv1.ComputeInstanceSpec_builder{
			Template:           publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
			NetworkAttachments: []*publicv1.ComputeNetworkAttachment{network.computeInstanceAttachment()},
		}.Build())
		Expect(err).NotTo(HaveOccurred())

		client := publicv1.NewComputeInstancesClient(tool.ExternalView().UserConn())
		originalAttachment := proto.Clone(instance.GetSpec().GetNetworkAttachments()[0]).(*publicv1.ComputeNetworkAttachment)
		changed := proto.Clone(originalAttachment).(*publicv1.ComputeNetworkAttachment)
		changed.SetSecurityGroups(nil)
		candidate := proto.Clone(instance).(*publicv1.ComputeInstance)
		candidate.GetSpec().SetNetworkAttachments([]*publicv1.ComputeNetworkAttachment{changed})
		mask := catalogItemUpdateMask("spec.network_attachments")

		_, err = client.Update(ctx, publicv1.ComputeInstancesUpdateRequest_builder{Object: candidate, UpdateMask: mask}.Build())
		expectCatalogItemStatusCode(err, codes.InvalidArgument)

		persisted, err := client.Get(ctx, publicv1.ComputeInstancesGetRequest_builder{Id: instance.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(proto.Equal(persisted.GetObject().GetSpec().GetNetworkAttachments()[0], originalAttachment)).To(BeTrue())

		_, err = client.Update(ctx, publicv1.ComputeInstancesUpdateRequest_builder{
			Object:     persisted.GetObject(),
			UpdateMask: mask,
		}.Build())
		Expect(err).NotTo(HaveOccurred())
	})

	It("withdraws a pending restart on Stop and does not replay it on Start", func(ctx context.Context) {
		template := createCatalogItemComputeInstanceProvisioningTemplateFixture(ctx, nil)
		network := createNetworkFixture(ctx, usersGroup, "")
		conn := tool.ExternalView().UserConn()
		instance, err := createComputeInstanceFixture(ctx, conn, publicv1.ComputeInstanceSpec_builder{
			Template:           publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
			NetworkAttachments: []*publicv1.ComputeNetworkAttachment{network.computeInstanceAttachment()},
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(instance.GetSpec().GetRunStrategy()).To(Equal(publicv1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS))

		client := publicv1.NewComputeInstancesClient(conn)

		By("requesting a restart while ALWAYS is stored")
		restart := timestamppb.New(time.Now().Truncate(time.Second))
		requested, err := client.Update(ctx, publicv1.ComputeInstancesUpdateRequest_builder{
			Object: publicv1.ComputeInstance_builder{
				Id: instance.GetId(),
				Spec: publicv1.ComputeInstanceSpec_builder{
					RestartRequestedAt: restart,
				}.Build(),
			}.Build(),
			UpdateMask: catalogItemUpdateMask("spec.restart_requested_at"),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(requested.GetObject().GetSpec().GetRestartRequestedAt().AsTime()).To(Equal(restart.AsTime()))

		By("updating run_strategy from ALWAYS to HALTED")
		updateResponse, err := client.Update(ctx, publicv1.ComputeInstancesUpdateRequest_builder{
			Object: publicv1.ComputeInstance_builder{
				Id:   instance.GetId(),
				Spec: publicv1.ComputeInstanceSpec_builder{RunStrategy: new(publicv1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_HALTED)}.Build(),
			}.Build(),
			UpdateMask: catalogItemUpdateMask("spec.run_strategy"),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(updateResponse.GetObject().GetSpec().GetRunStrategy()).To(Equal(publicv1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_HALTED))

		persisted, err := client.Get(ctx, publicv1.ComputeInstancesGetRequest_builder{Id: instance.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(persisted.GetObject().GetSpec().GetRunStrategy()).To(Equal(publicv1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_HALTED))
		Expect(persisted.GetObject().GetSpec().GetRestartRequestedAt()).To(BeNil())
		Expect(persisted.GetObject().GetStatus().GetLastRestartedAt()).To(BeNil())

		By("updating run_strategy back to ALWAYS")
		updateResponse, err = client.Update(ctx, publicv1.ComputeInstancesUpdateRequest_builder{
			Object: publicv1.ComputeInstance_builder{
				Id:   instance.GetId(),
				Spec: publicv1.ComputeInstanceSpec_builder{RunStrategy: new(publicv1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS)}.Build(),
			}.Build(),
			UpdateMask: catalogItemUpdateMask("spec.run_strategy"),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(updateResponse.GetObject().GetSpec().GetRunStrategy()).To(Equal(publicv1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS))

		persisted, err = client.Get(ctx, publicv1.ComputeInstancesGetRequest_builder{Id: instance.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(persisted.GetObject().GetSpec().GetRunStrategy()).To(Equal(publicv1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS))
		Expect(persisted.GetObject().GetSpec().GetRestartRequestedAt()).To(BeNil())
	})

	It("allows instance_type updates through the public API", func(ctx context.Context) {
		firstInstanceType := createComputeInstanceTypeFixture(ctx)
		secondInstanceType := createComputeInstanceTypeFixture(ctx)
		template := createCatalogItemComputeInstanceProvisioningTemplateFixture(ctx, nil)
		network := createNetworkFixture(ctx, usersGroup, "")
		conn := tool.ExternalView().UserConn()
		instance, err := createComputeInstanceFixture(ctx, conn, publicv1.ComputeInstanceSpec_builder{
			Template:           publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
			InstanceType:       publicv1.InstanceTypeReference_builder{Id: firstInstanceType, Tenant: "shared"}.Build(),
			NetworkAttachments: []*publicv1.ComputeNetworkAttachment{network.computeInstanceAttachment()},
		}.Build())
		Expect(err).NotTo(HaveOccurred())

		client := publicv1.NewComputeInstancesClient(conn)

		By("updating instance_type to the second type")
		candidate := proto.Clone(instance).(*publicv1.ComputeInstance)
		candidate.GetSpec().SetInstanceType(publicv1.InstanceTypeReference_builder{Id: secondInstanceType, Tenant: "shared"}.Build())
		updateResponse, err := client.Update(ctx, publicv1.ComputeInstancesUpdateRequest_builder{
			Object:     candidate,
			UpdateMask: catalogItemUpdateMask("spec.instance_type"),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(updateResponse.GetObject().GetSpec().GetInstanceType().GetId()).To(Equal(secondInstanceType))

		persisted, err := client.Get(ctx, publicv1.ComputeInstancesGetRequest_builder{Id: instance.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(persisted.GetObject().GetSpec().GetInstanceType().GetId()).To(Equal(secondInstanceType))
	})

	DescribeTable("validates networking against persisted deletion state", func(ctx context.Context, deleteFirst, maskDeletionTimestamp bool) {
		network := createNetworkFixture(ctx, usersGroup, "")
		template := createCatalogItemComputeInstanceProvisioningTemplateFixture(ctx, nil)
		resource, err := createComputeInstanceFixture(ctx, tool.ExternalView().UserConn(), publicv1.ComputeInstanceSpec_builder{
			Template:           publicv1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: "shared"}.Build(),
			NetworkAttachments: []*publicv1.ComputeNetworkAttachment{network.computeInstanceAttachment()},
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		client := privatev1.NewComputeInstancesClient(tool.InternalView().AdminConn())
		if deleteFirst {
			By("waiting for the reconciler to persist its finalizer")
			Eventually(func(g Gomega) {
				response, err := client.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: resource.GetId()}.Build())
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(response.GetObject().GetMetadata().GetFinalizers()).To(ContainElement(finalizers.Controller))
			}, time.Minute, 100*time.Millisecond).Should(Succeed())

			setComputeInstanceTestFinalizer(ctx, client, resource.GetId(), true)
			DeferCleanup(func(ctx context.Context) { setComputeInstanceTestFinalizer(ctx, client, resource.GetId(), false) })
			beforeDeletion, err := client.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: resource.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(beforeDeletion.GetObject().GetMetadata().GetFinalizers()).To(ContainElement(computeInstanceTestFinalizer))

			By("starting deletion through the API while a test finalizer holds the resource")
			_, err = client.Delete(ctx, privatev1.ComputeInstancesDeleteRequest_builder{Id: resource.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
		}
		stored, err := client.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: resource.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(stored.GetObject().GetMetadata().HasDeletionTimestamp()).To(Equal(deleteFirst))
		if deleteFirst {
			Expect(stored.GetObject().GetMetadata().GetFinalizers()).To(ContainElement(computeInstanceTestFinalizer))
		}
		setCatalogItemSubnetFixtureState(ctx, network.subnetID, privatev1.SubnetState_SUBNET_STATE_PENDING)
		DeferCleanup(func(ctx context.Context) {
			setCatalogItemSubnetFixtureState(ctx, network.subnetID, privatev1.SubnetState_SUBNET_STATE_READY)
		})
		originalAttachment := proto.Clone(stored.GetObject().GetSpec().GetNetworkAttachments()[0]).(*privatev1.ComputeNetworkAttachment)
		candidate := proto.Clone(stored.GetObject()).(*privatev1.ComputeInstance)
		if deleteFirst {
			candidate.GetSpec().GetNetworkAttachments()[0].SetSecurityGroups(nil)
		}
		if !deleteFirst {
			By("supplying a deletion timestamp on a resource that is still live")
			candidate.GetMetadata().SetDeletionTimestamp(timestamppb.Now())
		}
		mask := catalogItemUpdateMask("spec.network_attachments")
		if maskDeletionTimestamp {
			mask.Paths = append(mask.Paths, "metadata.deletion_timestamp")
		}
		_, err = client.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{Object: candidate, UpdateMask: mask}.Build())
		if deleteFirst {
			expectCatalogItemStatusCode(err, codes.InvalidArgument)
		} else {
			expectCatalogItemStatusCode(err, codes.FailedPrecondition)
		}
		persisted, err := client.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: resource.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(persisted.GetObject().GetMetadata().HasDeletionTimestamp()).To(Equal(deleteFirst))
		Expect(proto.Equal(persisted.GetObject().GetSpec().GetNetworkAttachments()[0], originalAttachment)).To(BeTrue())
		if deleteFirst {
			_, err = client.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
				Object:     persisted.GetObject(),
				UpdateMask: catalogItemUpdateMask("spec.network_attachments"),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
		}
	},
		Entry("live resource: an unmasked deletion timestamp cannot bypass readiness", false, false),
		Entry("live resource: a masked deletion timestamp cannot bypass readiness", false, true),
		Entry("deleting resource: rejects security-group changes while the subnet is pending", true, false),
	)
})
