/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package servers

import (
	"fmt"
	"slices"

	"buf.build/go/protovalidate"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"k8s.io/utils/ptr"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("Private WorkloadClusters server", func() {
	It("allows a MaaS role alongside other workload types but rejects both MaaS roles", func() {
		validator, err := protovalidate.New()
		Expect(err).ToNot(HaveOccurred())
		base := privatev1.WorkloadClusterSpec_builder{
			SourceHub:     privatev1.HubLocalReference_builder{Id: "osac-hub"}.Build(),
			Secret:        privatev1.SecretLocalReference_builder{Id: "kubeconfig"}.Build(),
			MaasHubConfig: privatev1.MaasHubConfig_builder{Namespace: "ai-grid"}.Build(),
		}
		validHub := base
		validHub.ClusterTypes = []privatev1.ClusterType{
			privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB,
			privatev1.ClusterType_CLUSTER_TYPE_VMAAS,
		}
		Expect(validator.Validate(validHub.Build())).To(Succeed())
		validSpoke := privatev1.WorkloadClusterSpec_builder{
			SourceHub: privatev1.HubLocalReference_builder{Id: "osac-hub"}.Build(),
			ClusterTypes: []privatev1.ClusterType{
				privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE,
				privatev1.ClusterType_CLUSTER_TYPE_VMAAS,
			},
			MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
				MaasHub: privatev1.WorkloadClusterLocalReference_builder{Id: "hub"}.Build(),
				Role:    privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE,
			}.Build(),
		}
		Expect(validator.Validate(validSpoke.Build())).To(Succeed())

		invalidBoth := base
		invalidBoth.ClusterTypes = []privatev1.ClusterType{
			privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB,
			privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE,
		}
		invalidBoth.MaasSpokeConfig = privatev1.MaasSpokeConfig_builder{
			MaasHub: privatev1.WorkloadClusterLocalReference_builder{Id: "hub"}.Build(),
			Role:    privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE,
		}.Build()
		Expect(validator.Validate(invalidBoth.Build())).To(MatchError(ContainSubstring("cannot be both a MaaS Hub and a MaaS spoke")))

		invalidSpokeWithoutHub := privatev1.WorkloadClusterSpec_builder{
			SourceHub: privatev1.HubLocalReference_builder{Id: "osac-hub"}.Build(),
			ClusterTypes: []privatev1.ClusterType{
				privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE,
			},
			MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
				Role: privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE,
			}.Build(),
		}.Build()
		Expect(validator.Validate(invalidSpokeWithoutHub)).To(MatchError(ContainSubstring("must reference its MaaS Hub WorkloadCluster")))

		invalidSpokeWithOwnSecret := privatev1.WorkloadClusterSpec_builder{
			SourceHub:    privatev1.HubLocalReference_builder{Id: "osac-hub"}.Build(),
			Secret:       privatev1.SecretLocalReference_builder{Id: "spoke-secret"}.Build(),
			ClusterTypes: []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE},
			MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
				MaasHub: privatev1.WorkloadClusterLocalReference_builder{Id: "hub"}.Build(),
				Role:    privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE,
			}.Build(),
		}.Build()
		Expect(validator.Validate(invalidSpokeWithOwnSecret)).To(MatchError(ContainSubstring("Secret reference is required only for the MaaS Hub type")))
	})

	It("rejects MaaS configuration without its declared MaaS type", func() {
		hubs, err := NewPrivateHubsServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())
		sourceHub, err := hubs.Create(ctx, privatev1.HubsCreateRequest_builder{Object: privatev1.Hub_builder{
			Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("source-%s", uuid.NewString()[:8]), Tenant: auth.SharedTenant}.Build(),
			Spec:     privatev1.HubSpec_builder{Kubeconfig: []byte("source-hub-kubeconfig"), Namespace: "osac"}.Build(),
		}.Build()}.Build())
		Expect(err).ToNot(HaveOccurred())

		server, err := NewPrivateWorkloadClustersServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())
		_, err = server.Create(ctx, privatev1.WorkloadClustersCreateRequest_builder{Object: privatev1.WorkloadCluster_builder{
			Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("invalid-spoke-%s", uuid.NewString()[:8])}.Build(),
			Spec: privatev1.WorkloadClusterSpec_builder{
				SourceHub:    privatev1.HubLocalReference_builder{Id: sourceHub.GetObject().GetId()}.Build(),
				ClusterTypes: []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_VMAAS},
				MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
					MaasHub: privatev1.WorkloadClusterLocalReference_builder{Id: "maas-hub"}.Build(),
					Role:    privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE,
				}.Build(),
			}.Build(),
		}.Build()}.Build())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(status.Convert(err).Message()).To(ContainSubstring("maas_spoke_config is required exactly for the MaaS spoke type"))
	})

	DescribeTable("rejects an incomplete WorkloadCluster registration", func(object *privatev1.WorkloadCluster) {
		server, err := NewPrivateWorkloadClustersServer().SetLogger(logger).
			SetAttributionLogic(attribution).SetTenancyLogic(tenancy).Build()
		Expect(err).NotTo(HaveOccurred())
		_, err = server.Create(ctx, privatev1.WorkloadClustersCreateRequest_builder{Object: object}.Build())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
	},
		Entry("missing metadata", privatev1.WorkloadCluster_builder{Spec: &privatev1.WorkloadClusterSpec{}}.Build()),
		Entry("missing spec", privatev1.WorkloadCluster_builder{Metadata: privatev1.Metadata_builder{Name: "hub"}.Build()}.Build()),
	)

	It("identifies a spoke that references itself by name", func() {
		spoke := privatev1.WorkloadCluster_builder{
			Metadata: privatev1.Metadata_builder{Name: "site-a"}.Build(),
			Spec: privatev1.WorkloadClusterSpec_builder{MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
				MaasHub: privatev1.WorkloadClusterLocalReference_builder{Name: "site-a"}.Build(),
			}.Build()}.Build(),
		}.Build()
		err := (&PrivateWorkloadClustersServer{}).resolveMaaSHubReference(ctx, spoke)
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(status.Convert(err).Message()).To(ContainSubstring("cannot reference itself"))
	})

	It("preserves the registered kubeconfig in Vault when Secret deletion is rejected", func() {
		store := newMemorySecretStore()
		secrets, err := NewPrivateSecretsServer().SetLogger(logger).SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).SetSecretStore(store).Build()
		Expect(err).NotTo(HaveOccurred())
		credential, err := secrets.Create(ctx, privatev1.SecretsCreateRequest_builder{Object: privatev1.Secret_builder{
			Type:     privatev1.SecretType_SECRET_TYPE_KUBECONFIG,
			Metadata: privatev1.Metadata_builder{Name: "hub-credentials", Tenant: auth.SharedTenant}.Build(),
			Data:     map[string][]byte{"kubeconfig": []byte("test-kubeconfig")},
		}.Build()}.Build())
		Expect(err).NotTo(HaveOccurred())
		secret := credential.GetObject()
		registrations, err := dao.NewGenericDAO[*privatev1.WorkloadCluster]().SetLogger(logger).SetTenancyLogic(tenancy).Build()
		Expect(err).NotTo(HaveOccurred())
		_, err = registrations.Create().SetObject(privatev1.WorkloadCluster_builder{
			Metadata: privatev1.Metadata_builder{Name: "hub", Tenant: auth.SharedTenant}.Build(),
			Spec: privatev1.WorkloadClusterSpec_builder{
				Secret:        privatev1.SecretLocalReference_builder{Id: secret.GetId()}.Build(),
				ClusterTypes:  []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB},
				MaasHubConfig: privatev1.MaasHubConfig_builder{Namespace: "ai-grid"}.Build(),
			}.Build(),
		}.Build()).Do(ctx)
		Expect(err).NotTo(HaveOccurred())
		_, err = secrets.Delete(ctx, privatev1.SecretsDeleteRequest_builder{Id: secret.GetId()}.Build())
		Expect(status.Code(err)).To(Equal(codes.FailedPrecondition))
		metadata := secret.GetMetadata()
		Expect(store.Fetch(ctx, metadata.GetTenant(), metadata.GetProject(), metadata.GetName())).
			To(HaveKeyWithValue("kubeconfig", []byte("test-kubeconfig")))
	})

	It("returns PermissionDenied for WorkloadCluster deletion", func() {
		server, err := NewPrivateWorkloadClustersServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())
		_, err = server.Delete(ctx, privatev1.WorkloadClustersDeleteRequest_builder{Id: "workloadcluster-id"}.Build())
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
	})

	createMaaSHub := func() (*PrivateWorkloadClustersServer, *privatev1.WorkloadCluster) {
		hubs, err := NewPrivateHubsServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		hubResponse, err := hubs.Create(ctx, privatev1.HubsCreateRequest_builder{Object: privatev1.Hub_builder{
			Metadata: privatev1.Metadata_builder{
				Name: fmt.Sprintf("source-%s", uuid.NewString()[:8]), Tenant: auth.SharedTenant,
			}.Build(),
			Spec: privatev1.HubSpec_builder{Kubeconfig: []byte("osac-hub-kubeconfig"), Namespace: "osac"}.Build(),
		}.Build()}.Build())
		Expect(err).ToNot(HaveOccurred())

		secrets, err := dao.NewGenericDAO[*privatev1.Secret]().
			SetLogger(logger).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())
		secretResponse, err := secrets.Create().SetObject(privatev1.Secret_builder{
			Type: privatev1.SecretType_SECRET_TYPE_KUBECONFIG,
			Metadata: privatev1.Metadata_builder{
				Name: fmt.Sprintf("maas-kubeconfig-%s", uuid.NewString()[:8]), Tenant: auth.SharedTenant,
			}.Build(),
			Data: map[string][]byte{"kubeconfig": []byte("existing-acm-hub-kubeconfig")},
		}.Build()).Do(ctx)
		Expect(err).ToNot(HaveOccurred())

		server, err := NewPrivateWorkloadClustersServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		hubWorkloadCluster, err := server.Create(ctx, privatev1.WorkloadClustersCreateRequest_builder{
			Object: privatev1.WorkloadCluster_builder{
				Metadata: privatev1.Metadata_builder{
					Name: fmt.Sprintf("maas-hub-%s", uuid.NewString()[:8]),
				}.Build(),
				Spec: privatev1.WorkloadClusterSpec_builder{
					SourceHub:     privatev1.HubLocalReference_builder{Id: hubResponse.GetObject().GetId()}.Build(),
					Secret:        privatev1.SecretLocalReference_builder{Id: secretResponse.GetObject().GetId()}.Build(),
					ClusterTypes:  []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB},
					MaasHubConfig: privatev1.MaasHubConfig_builder{Namespace: "ai-grid"}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		return server, hubWorkloadCluster.GetObject()
	}

	expectPendingSpokeConditions := func(obj *privatev1.WorkloadCluster) {
		conditions := obj.GetStatus().GetConditions()
		names := make([]string, 0, len(conditions))
		for _, condition := range conditions {
			names = append(names, condition.GetType())
			Expect(condition.GetStatus()).To(Equal("Unknown"), condition.GetType())
		}
		Expect(names).To(ConsistOf("Available", "Unreachable", "CapabilityMissing", "LabelsReconciled"))
	}

	It("persists the discovery identity with the labels only for the observer", func() {
		server, hub := createMaaSHub()
		operatorCtx := auth.ContextWithSubject(ctx, &auth.Subject{User: "osac-operator"})
		operatorCtx = auth.ContextWithAuthenticationMethod(operatorCtx, "serviceaccount")
		spoke := privatev1.WorkloadCluster_builder{
			Metadata: privatev1.Metadata_builder{Name: "discovered-spoke", Tenant: auth.SharedTenant}.Build(),
			Spec: privatev1.WorkloadClusterSpec_builder{
				SourceHub:    hub.GetSpec().GetSourceHub(),
				ClusterTypes: []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE},
				MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
					MaasHub:              privatev1.WorkloadClusterLocalReference_builder{Id: hub.GetId()}.Build(),
					Role:                 privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE,
					AutoDiscovered:       true,
					ManagedClusterLabels: map[string]string{"location": "west"},
				}.Build(),
			}.Build(),
			Status: privatev1.WorkloadClusterStatus_builder{
				ManagedClusterIdentity: "original",
				Conditions:             []*privatev1.WorkloadClusterCondition{{Type: "Available", Status: "True"}},
			}.Build(),
		}.Build()
		request := privatev1.WorkloadClustersCreateRequest_builder{Object: spoke}.Build()
		_, err := server.Create(ctx, request)
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		spoke.GetStatus().SetManagedClusterIdentity("")
		_, err = server.Create(operatorCtx, request)
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		spoke.GetStatus().SetManagedClusterIdentity("original")
		created, err := server.Create(operatorCtx, request)
		Expect(err).ToNot(HaveOccurred())
		fetched, err := server.Get(ctx, privatev1.WorkloadClustersGetRequest_builder{Id: created.GetObject().GetId()}.Build())
		Expect(err).ToNot(HaveOccurred())
		obj := fetched.GetObject()
		Expect(obj.GetStatus().GetManagedClusterIdentity()).To(Equal("original"))
		Expect(obj.GetSpec().GetMaasSpokeConfig().GetManagedClusterLabels()).To(Equal(map[string]string{"location": "west"}))
		expectPendingSpokeConditions(obj)
		update := privatev1.WorkloadClustersUpdateRequest_builder{
			Object: obj, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.managed_cluster_identity"}},
		}.Build()
		obj.GetStatus().SetManagedClusterIdentity("replacement")
		_, err = server.Update(operatorCtx, update)
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		obj.GetStatus().SetManagedClusterIdentity("")
		updated, err := server.Update(operatorCtx, update)
		Expect(err).ToNot(HaveOccurred())
		Expect(updated.GetObject().GetStatus().GetManagedClusterIdentity()).To(Equal("original"))
	})

	It("manually imports a MaaS spoke by linking it to a MaaS Hub", func() {
		server, hub := createMaaSHub()
		source := hub.GetSpec().GetSourceHub()
		Expect(hub.GetMetadata().GetTenant()).To(Equal(auth.SharedTenant))

		spokeResponse, err := server.Create(ctx, privatev1.WorkloadClustersCreateRequest_builder{
			Object: privatev1.WorkloadCluster_builder{
				Metadata: privatev1.Metadata_builder{
					Name: fmt.Sprintf("manual-spoke-%s", uuid.NewString()[:8]), Tenant: auth.SharedTenant,
				}.Build(),
				Spec: privatev1.WorkloadClusterSpec_builder{
					SourceHub:    privatev1.HubLocalReference_builder{Id: source.GetId()}.Build(),
					ClusterTypes: []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE, privatev1.ClusterType_CLUSTER_TYPE_VMAAS},
					MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
						MaasHub:            privatev1.WorkloadClusterLocalReference_builder{Id: hub.GetId()}.Build(),
						Role:               privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE,
						ManagedClusterName: ptr.To("existing-managed-cluster"),
						ManagedClusterLabels: map[string]string{
							"ai-grid/enabled": "true",
							"location":        "west",
						},
					}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		expectPendingSpokeConditions(spokeResponse.GetObject())
		specEdit := proto.Clone(spokeResponse.GetObject()).(*privatev1.WorkloadCluster)
		specEdit.GetSpec().GetMaasSpokeConfig().SetRole(privatev1.AIGridRole_AI_GRID_ROLE_COMBINED)
		edited, err := server.Update(ctx, privatev1.WorkloadClustersUpdateRequest_builder{
			Object: specEdit, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.maas_spoke_config.role"}},
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(edited.GetObject().GetSpec().GetMaasSpokeConfig().GetRole()).To(Equal(privatev1.AIGridRole_AI_GRID_ROLE_COMBINED))
		Expect(edited.GetObject().GetStatus().GetManagedClusterIdentity()).To(BeEmpty())

		identityUpdate := proto.Clone(edited.GetObject()).(*privatev1.WorkloadCluster)
		identityUpdate.GetStatus().SetManagedClusterIdentity("acm-cluster-identity")
		for index, condition := range identityUpdate.GetStatus().GetConditions() {
			if condition.GetType() == "LabelsReconciled" {
				identityUpdate.GetStatus().Conditions[index] = privatev1.WorkloadClusterCondition_builder{
					Type: "LabelsReconciled", Status: "False", Reason: "LabelPatchForbidden",
					Message: "MaaS credentials are not authorized to patch ManagedCluster labels.",
				}.Build()
			}
		}
		identityRequest := privatev1.WorkloadClustersUpdateRequest_builder{
			Object: identityUpdate, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
				"status.managed_cluster_identity", "status.conditions",
			}},
		}.Build()
		_, err = server.Update(ctx, identityRequest)
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))

		operatorCtx := auth.ContextWithSubject(ctx, &auth.Subject{User: "osac-operator"})
		operatorCtx = auth.ContextWithAuthenticationMethod(operatorCtx, "serviceaccount")
		identityUpdated, err := server.Update(operatorCtx, identityRequest)
		Expect(err).ToNot(HaveOccurred())
		Expect(identityUpdated.GetObject().GetStatus().GetManagedClusterIdentity()).To(Equal("acm-cluster-identity"))
		for _, path := range []string{"status", "status.conditions"} {
			_, err = server.Update(ctx, privatev1.WorkloadClustersUpdateRequest_builder{
				Object: specEdit, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{path}},
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.PermissionDenied), path)
		}
		metadataEdit, err := server.Update(ctx, privatev1.WorkloadClustersUpdateRequest_builder{Object: specEdit}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(proto.Equal(metadataEdit.GetObject().GetStatus(), identityUpdated.GetObject().GetStatus())).To(BeTrue())
		specEdit.GetSpec().GetMaasSpokeConfig().SetRole(privatev1.AIGridRole_AI_GRID_ROLE_INGRESS)
		slices.Reverse(specEdit.GetSpec().GetClusterTypes())
		fullEdit, err := server.Update(ctx, privatev1.WorkloadClustersUpdateRequest_builder{Object: specEdit}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(fullEdit.GetObject().GetSpec().GetClusterTypes()).To(Equal(spokeResponse.GetObject().GetSpec().GetClusterTypes()))
		Expect(fullEdit.GetObject().GetSpec().GetMaasSpokeConfig().GetRole()).To(Equal(privatev1.AIGridRole_AI_GRID_ROLE_INGRESS))
		Expect(fullEdit.GetObject().GetStatus().GetManagedClusterIdentity()).To(Equal("acm-cluster-identity"))

		identityFetched, err := server.Get(ctx, privatev1.WorkloadClustersGetRequest_builder{
			Id: spokeResponse.GetObject().GetId(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(identityFetched.GetObject().GetStatus().GetManagedClusterIdentity()).To(Equal("acm-cluster-identity"))
		Expect(identityFetched.GetObject().GetStatus().GetConditions()).To(HaveLen(4))
		labelsReconciledFound := false
		for _, condition := range identityFetched.GetObject().GetStatus().GetConditions() {
			if condition.GetType() == "LabelsReconciled" {
				labelsReconciledFound = true
				Expect(condition.GetStatus()).To(Equal("Unknown"))
				Expect(condition.GetReason()).To(Equal("ObservationPending"))
			} else {
				Expect(condition.GetStatus()).To(Equal("Unknown"))
			}
		}
		Expect(labelsReconciledFound).To(BeTrue(), "persisted status must retain LabelsReconciled")
		spokeResponse = privatev1.WorkloadClustersCreateResponse_builder{Object: identityFetched.GetObject()}.Build()
		Expect(spokeResponse.GetObject().GetSpec().GetSecret()).To(BeNil(), "spokes use their selected MaaS Hub's credentials")
		Expect(spokeResponse.GetObject().GetSpec().GetSourceHub().GetId()).To(Equal(source.GetId()))
		Expect(spokeResponse.GetObject().GetSpec().GetMaasSpokeConfig().GetMaasHub().GetId()).To(Equal(hub.GetId()))
		Expect(spokeResponse.GetObject().GetSpec().GetMaasSpokeConfig().GetManagedClusterLabels()).To(Equal(map[string]string{
			"ai-grid/enabled": "true", "location": "west",
		}))
		roleUpdate := proto.Clone(spokeResponse.GetObject()).(*privatev1.WorkloadCluster)
		roleUpdate.GetSpec().SetSourceHub(privatev1.HubLocalReference_builder{Id: source.GetId()}.Build())
		roleUpdate.GetSpec().GetMaasSpokeConfig().SetMaasHub(
			privatev1.WorkloadClusterLocalReference_builder{Id: hub.GetId()}.Build(),
		)
		roleUpdate.GetSpec().GetMaasSpokeConfig().SetRole(privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE)
		roleUpdated, err := server.Update(ctx, privatev1.WorkloadClustersUpdateRequest_builder{Object: roleUpdate}.Build())
		Expect(err).ToNot(HaveOccurred(), "equivalent ID-only references must allow a role update")
		storedRole, err := server.Get(ctx, privatev1.WorkloadClustersGetRequest_builder{Id: roleUpdated.GetObject().GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(storedRole.GetObject().GetSpec().GetMaasSpokeConfig().GetRole()).To(
			Equal(privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE),
		)
		Expect(roleUpdated.GetObject().GetSpec().GetSourceHub().GetName()).To(Equal(source.GetName()))
		Expect(roleUpdated.GetObject().GetSpec().GetMaasSpokeConfig().GetMaasHub().GetName()).To(
			Equal(hub.GetMetadata().GetName()),
		)
		conflictingSourceHub := proto.Clone(roleUpdated.GetObject()).(*privatev1.WorkloadCluster)
		conflictingSourceHub.GetSpec().SetSourceHub(privatev1.HubLocalReference_builder{
			Id: source.GetId(), Name: "different-hub-name",
		}.Build())
		_, err = server.Update(ctx, privatev1.WorkloadClustersUpdateRequest_builder{Object: conflictingSourceHub}.Build())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		conflictingMaasHub := proto.Clone(roleUpdated.GetObject()).(*privatev1.WorkloadCluster)
		conflictingMaasHub.GetSpec().GetMaasSpokeConfig().SetMaasHub(privatev1.WorkloadClusterLocalReference_builder{
			Id: hub.GetId(), Name: "different-maas-hub-name",
		}.Build())
		_, err = server.Update(ctx, privatev1.WorkloadClustersUpdateRequest_builder{Object: conflictingMaasHub}.Build())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		observed := proto.CloneOf(roleUpdated.GetObject())
		for _, condition := range observed.GetStatus().GetConditions() {
			if condition.GetType() == "LabelsReconciled" {
				condition.Status, condition.Reason = "True", "LabelsApplied"
			}
		}
		_, err = server.Update(operatorCtx, privatev1.WorkloadClustersUpdateRequest_builder{
			Object: observed, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.conditions"}},
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		labelsUpdate := proto.CloneOf(roleUpdated.GetObject())
		labelsUpdate.GetSpec().GetMaasSpokeConfig().SetManagedClusterLabels(map[string]string{
			"ai-grid/enabled": "true", "ai-grid/site": "dc2", "location": "east",
		})
		labelsUpdated, err := server.Update(ctx, privatev1.WorkloadClustersUpdateRequest_builder{
			Object: labelsUpdate, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.maas_spoke_config.managed_cluster_labels"}},
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(labelsUpdated.GetObject().GetStatus().GetConditions()).To(ContainElement(SatisfyAll(
			HaveField("Type", "LabelsReconciled"), HaveField("Status", "Unknown"), HaveField("Reason", "ObservationPending"),
		)))
		Expect(labelsUpdated.GetObject().GetSpec().GetMaasSpokeConfig().GetManagedClusterLabels()).To(Equal(map[string]string{
			"ai-grid/enabled": "true", "ai-grid/site": "dc2", "location": "east",
		}))

		_, err = server.Update(operatorCtx, privatev1.WorkloadClustersUpdateRequest_builder{
			Object: observed, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.conditions"}},
		}.Build())
		Expect(status.Code(err)).To(Equal(codes.Aborted), "stale feedback must be rejected even without the optional lock")

		noChange, err := server.Update(operatorCtx, privatev1.WorkloadClustersUpdateRequest_builder{
			Object: privatev1.WorkloadCluster_builder{Id: observed.GetId()}.Build(), UpdateMask: &fieldmaskpb.FieldMask{},
		}.Build())
		Expect(err).NotTo(HaveOccurred(), "an empty mask does not submit conditions or require their version")
		Expect(proto.Equal(noChange.GetObject(), labelsUpdated.GetObject())).To(BeTrue())

		moved := proto.CloneOf(labelsUpdated.GetObject())
		moved.GetMetadata().SetProject("another-project")
		_, err = server.Update(ctx, privatev1.WorkloadClustersUpdateRequest_builder{
			Object: moved, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.project"}},
		}.Build())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		renamedExplicitSpoke := proto.Clone(labelsUpdated.GetObject()).(*privatev1.WorkloadCluster)
		renamedExplicitSpoke.GetMetadata().SetName("renamed-explicit-spoke")
		_, err = server.Update(ctx, privatev1.WorkloadClustersUpdateRequest_builder{Object: renamedExplicitSpoke}.Build())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument), "registration names are immutable even with an explicit ManagedCluster name")
		for _, invalid := range []map[string]string{
			{"vendor/owned": "x"},
			{"ai-grid/role": "ingress"},
			{"ai-grid/name": "has spaces"},
		} {
			Expect(validateMaaSManagedClusterLabels(privatev1.MaasSpokeConfig_builder{ManagedClusterLabels: invalid}.Build())).To(HaveOccurred())
		}

		changedDiscoveryMode := proto.Clone(labelsUpdated.GetObject()).(*privatev1.WorkloadCluster)
		changedDiscoveryMode.GetSpec().GetMaasSpokeConfig().SetAutoDiscovered(true)
		_, err = server.Update(ctx, privatev1.WorkloadClustersUpdateRequest_builder{
			Object:     changedDiscoveryMode,
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.maas_spoke_config.auto_discovered"}},
		}.Build())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		filter := fmt.Sprintf(
			`has(this.spec.maas_spoke_config) && this.spec.maas_spoke_config.maas_hub.id == %q`,
			hub.GetId(),
		)
		filtered, err := server.List(ctx, privatev1.WorkloadClustersListRequest_builder{Filter: &filter}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(filtered.GetItems()).To(HaveLen(1))
		Expect(filtered.GetItems()[0].GetId()).To(Equal(roleUpdated.GetObject().GetId()))

		getResponse, err := server.Get(ctx, privatev1.WorkloadClustersGetRequest_builder{Id: roleUpdated.GetObject().GetId()}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(proto.Equal(labelsUpdated.GetObject(), getResponse.GetObject())).To(BeTrue())

		duplicateByFallbackName := privatev1.WorkloadCluster_builder{
			Metadata: privatev1.Metadata_builder{Name: "existing-managed-cluster", Tenant: auth.SharedTenant}.Build(),
			Spec: privatev1.WorkloadClusterSpec_builder{
				SourceHub:    privatev1.HubLocalReference_builder{Id: source.GetId()}.Build(),
				ClusterTypes: []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE},
				MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
					MaasHub: privatev1.WorkloadClusterLocalReference_builder{Id: hub.GetId()}.Build(),
					Role:    privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE,
				}.Build(),
			}.Build(),
		}.Build()
		unusedName := proto.Clone(duplicateByFallbackName).(*privatev1.WorkloadCluster)
		unusedName.GetMetadata().SetName("unused-managed-cluster-name")
		createdWithUnusedName, err := server.Create(ctx, privatev1.WorkloadClustersCreateRequest_builder{Object: unusedName}.Build())
		Expect(err).ToNot(HaveOccurred(), "the same request should succeed with an unused effective ManagedCluster name")
		Expect(createdWithUnusedName.GetObject().GetSpec().GetMaasSpokeConfig().GetManagedClusterName()).To(BeEmpty())
		renamedFallbackSpoke := proto.Clone(createdWithUnusedName.GetObject()).(*privatev1.WorkloadCluster)
		renamedFallbackSpoke.GetMetadata().SetName("renamed-fallback-spoke")
		_, err = server.Update(ctx, privatev1.WorkloadClustersUpdateRequest_builder{Object: renamedFallbackSpoke}.Build())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument), "registration names are immutable when they supply the ManagedCluster name")

		_, err = server.Create(ctx, privatev1.WorkloadClustersCreateRequest_builder{Object: duplicateByFallbackName}.Build())
		Expect(status.Code(err)).To(Equal(codes.AlreadyExists), "effective ManagedCluster names must be unique within a MaaS Hub")
	})
})
