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
	"strings"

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
			MaasHubConfig: privatev1.MaasHubConfig_builder{}.Build(),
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
				ManagedCluster: privatev1.MaasManagedClusterConfig_builder{Labels: map[string]string{
					"ai-grid/role": "inference",
				}}.Build(),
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
			ManagedCluster: privatev1.MaasManagedClusterConfig_builder{Labels: map[string]string{
				"ai-grid/role": "inference",
			}}.Build(),
		}.Build()
		Expect(validator.Validate(invalidBoth.Build())).To(MatchError(ContainSubstring("cannot be both a MaaS Hub and a MaaS spoke")))

		invalidSpokeWithoutHub := privatev1.WorkloadClusterSpec_builder{
			SourceHub: privatev1.HubLocalReference_builder{Id: "osac-hub"}.Build(),
			ClusterTypes: []privatev1.ClusterType{
				privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE,
			},
			MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
				ManagedCluster: privatev1.MaasManagedClusterConfig_builder{Labels: map[string]string{
					"ai-grid/role": "inference",
				}}.Build(),
			}.Build(),
		}.Build()
		Expect(validator.Validate(invalidSpokeWithoutHub)).To(MatchError(ContainSubstring("must reference its MaaS Hub WorkloadCluster")))

		invalidSpokeWithOwnSecret := privatev1.WorkloadClusterSpec_builder{
			SourceHub:    privatev1.HubLocalReference_builder{Id: "osac-hub"}.Build(),
			Secret:       privatev1.SecretLocalReference_builder{Id: "spoke-secret"}.Build(),
			ClusterTypes: []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE},
			MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
				MaasHub: privatev1.WorkloadClusterLocalReference_builder{Id: "hub"}.Build(),
				ManagedCluster: privatev1.MaasManagedClusterConfig_builder{Labels: map[string]string{
					"ai-grid/role": "inference",
				}}.Build(),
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
					ManagedCluster: privatev1.MaasManagedClusterConfig_builder{Labels: map[string]string{
						"ai-grid/role": "inference",
					}}.Build(),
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
				MaasHubConfig: privatev1.MaasHubConfig_builder{}.Build(),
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
					MaasHubConfig: privatev1.MaasHubConfig_builder{}.Build(),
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
		Expect(names).To(ConsistOf("Available", "Unreachable", "CapabilityMissing", "LabelsReconciled", "ManagedClusterReconciled"))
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
					MaasHub:        privatev1.WorkloadClusterLocalReference_builder{Id: hub.GetId()}.Build(),
					AutoDiscovered: true,
					ManagedCluster: privatev1.MaasManagedClusterConfig_builder{Labels: map[string]string{
						"ai-grid/role": "inference", "location": "west",
					}}.Build(),
				}.Build(),
			}.Build(),
			Status: privatev1.WorkloadClusterStatus_builder{
				MaasSpokeStatus: privatev1.MaasSpokeStatus_builder{ManagedCluster: privatev1.MaasManagedClusterStatus_builder{
					Identity: "original",
				}.Build()}.Build(),
				Conditions: []*privatev1.WorkloadClusterCondition{{Type: "Available", Status: "True"}},
			}.Build(),
		}.Build()
		request := privatev1.WorkloadClustersCreateRequest_builder{Object: spoke}.Build()
		_, err := server.Create(ctx, request)
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		setWorkloadClusterManagedClusterIdentity(spoke.GetStatus(), "")
		_, err = server.Create(operatorCtx, request)
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		setWorkloadClusterManagedClusterIdentity(spoke.GetStatus(), "original")
		created, err := server.Create(operatorCtx, request)
		Expect(err).ToNot(HaveOccurred())
		fetched, err := server.Get(ctx, privatev1.WorkloadClustersGetRequest_builder{Id: created.GetObject().GetId()}.Build())
		Expect(err).ToNot(HaveOccurred())
		obj := fetched.GetObject()
		Expect(workloadClusterManagedClusterIdentity(obj.GetStatus())).To(Equal("original"))
		Expect(obj.GetSpec().GetMaasSpokeConfig().GetManagedCluster().GetLabels()).To(Equal(map[string]string{
			"ai-grid/role": "inference", "location": "west",
		}))
		expectPendingSpokeConditions(obj)
		update := privatev1.WorkloadClustersUpdateRequest_builder{
			Object: obj, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.maas_spoke_status.managed_cluster.identity"}},
		}.Build()
		setWorkloadClusterManagedClusterIdentity(obj.GetStatus(), "replacement")
		_, err = server.Update(operatorCtx, update)
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		setWorkloadClusterManagedClusterIdentity(obj.GetStatus(), "")
		updated, err := server.Update(operatorCtx, update)
		Expect(err).ToNot(HaveOccurred())
		Expect(workloadClusterManagedClusterIdentity(updated.GetObject().GetStatus())).To(Equal("original"))
	})

	It("stores catalog observations reported by the observer with a locked update", func() {
		server, hub := createMaaSHub()
		operatorCtx := auth.ContextWithSubject(ctx, &auth.Subject{User: "osac-operator"})
		operatorCtx = auth.ContextWithAuthenticationMethod(operatorCtx, "serviceaccount")
		report := func(version int32) *privatev1.WorkloadClustersUpdateRequest {
			return privatev1.WorkloadClustersUpdateRequest_builder{
				Object: privatev1.WorkloadCluster_builder{
					Id:       hub.GetId(),
					Metadata: privatev1.Metadata_builder{Version: version}.Build(),
					Status: privatev1.WorkloadClusterStatus_builder{
						CatalogApplications: privatev1.CatalogApplicationsObservation_builder{
							Applications: []*privatev1.CatalogApplicationObservation{
								privatev1.CatalogApplicationObservation_builder{
									Name:           "models-site-a",
									OperationPhase: privatev1.CatalogOperationPhase_CATALOG_OPERATION_PHASE_SUCCEEDED,
									Resources: []*privatev1.CatalogResourceObservation{
										privatev1.CatalogResourceObservation_builder{
											Kind:         "LLMInferenceService",
											Name:         "granite-3b",
											SyncStatus:   privatev1.CatalogSyncStatus_CATALOG_SYNC_STATUS_SYNCED,
											HealthStatus: privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_HEALTHY,
										}.Build(),
									},
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.catalog_applications"}},
				Lock:       true,
			}.Build()
		}
		version := hub.GetMetadata().GetVersion()

		_, err := server.Update(ctx, report(version))
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		_, err = server.Update(operatorCtx, report(version+1))
		Expect(status.Code(err)).To(Equal(codes.Aborted))

		updated, err := server.Update(operatorCtx, report(version))
		Expect(err).ToNot(HaveOccurred())
		applications := updated.GetObject().GetStatus().GetCatalogApplications().GetApplications()
		Expect(applications).To(HaveLen(1))
		Expect(applications[0].GetResources()[0].GetHealthStatus()).To(
			Equal(privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_HEALTHY))
		Expect(proto.Equal(updated.GetObject().GetSpec(), hub.GetSpec())).To(BeTrue(),
			"a status report must not change the spec")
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
						MaasHub: privatev1.WorkloadClusterLocalReference_builder{Id: hub.GetId()}.Build(),
						ManagedCluster: privatev1.MaasManagedClusterConfig_builder{
							Name: ptr.To("existing-managed-cluster"),
							Labels: map[string]string{
								"ai-grid/enabled": "true",
								"ai-grid/role":    "inference",
								"location":        "west",
							},
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		expectPendingSpokeConditions(spokeResponse.GetObject())
		specEdit := proto.Clone(spokeResponse.GetObject()).(*privatev1.WorkloadCluster)
		specEdit.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetLabels(map[string]string{
			"ai-grid/enabled": "true", "ai-grid/role": "combined", "location": "west",
		})
		edited, err := server.Update(ctx, privatev1.WorkloadClustersUpdateRequest_builder{
			Object: specEdit, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.maas_spoke_config.managed_cluster.labels"}},
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(edited.GetObject().GetSpec().GetMaasSpokeConfig().GetManagedCluster().GetLabels()["ai-grid/role"]).To(Equal("combined"))
		Expect(workloadClusterManagedClusterIdentity(edited.GetObject().GetStatus())).To(BeEmpty())

		identityUpdate := proto.Clone(edited.GetObject()).(*privatev1.WorkloadCluster)
		setWorkloadClusterManagedClusterIdentity(identityUpdate.GetStatus(), "acm-cluster-identity")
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
				"status.maas_spoke_status.managed_cluster.identity", "status.conditions",
			}},
		}.Build()
		_, err = server.Update(ctx, identityRequest)
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))

		operatorCtx := auth.ContextWithSubject(ctx, &auth.Subject{User: "osac-operator"})
		operatorCtx = auth.ContextWithAuthenticationMethod(operatorCtx, "serviceaccount")
		identityUpdated, err := server.Update(operatorCtx, identityRequest)
		Expect(err).ToNot(HaveOccurred())
		Expect(workloadClusterManagedClusterIdentity(identityUpdated.GetObject().GetStatus())).To(Equal("acm-cluster-identity"))
		for _, path := range []string{"status", "status.conditions"} {
			_, err = server.Update(ctx, privatev1.WorkloadClustersUpdateRequest_builder{
				Object: specEdit, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{path}},
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.PermissionDenied), path)
		}
		metadataEdit, err := server.Update(ctx, privatev1.WorkloadClustersUpdateRequest_builder{Object: specEdit}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(proto.Equal(metadataEdit.GetObject().GetStatus(), identityUpdated.GetObject().GetStatus())).To(BeTrue())
		specEdit.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetLabels(map[string]string{
			"ai-grid/enabled": "true", "ai-grid/role": "ingress", "location": "west",
		})
		slices.Reverse(specEdit.GetSpec().GetClusterTypes())
		fullEdit, err := server.Update(ctx, privatev1.WorkloadClustersUpdateRequest_builder{Object: specEdit}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(fullEdit.GetObject().GetSpec().GetClusterTypes()).To(Equal(spokeResponse.GetObject().GetSpec().GetClusterTypes()))
		Expect(fullEdit.GetObject().GetSpec().GetMaasSpokeConfig().GetManagedCluster().GetLabels()["ai-grid/role"]).To(Equal("ingress"))
		Expect(workloadClusterManagedClusterIdentity(fullEdit.GetObject().GetStatus())).To(Equal("acm-cluster-identity"))

		identityFetched, err := server.Get(ctx, privatev1.WorkloadClustersGetRequest_builder{
			Id: spokeResponse.GetObject().GetId(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(workloadClusterManagedClusterIdentity(identityFetched.GetObject().GetStatus())).To(Equal("acm-cluster-identity"))
		Expect(identityFetched.GetObject().GetStatus().GetConditions()).To(HaveLen(5))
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
		Expect(spokeResponse.GetObject().GetSpec().GetMaasSpokeConfig().GetManagedCluster().GetLabels()).To(Equal(map[string]string{
			"ai-grid/enabled": "true", "ai-grid/role": "ingress", "location": "west",
		}))
		roleUpdate := proto.Clone(spokeResponse.GetObject()).(*privatev1.WorkloadCluster)
		roleUpdate.GetSpec().SetSourceHub(privatev1.HubLocalReference_builder{Id: source.GetId()}.Build())
		roleUpdate.GetSpec().GetMaasSpokeConfig().SetMaasHub(
			privatev1.WorkloadClusterLocalReference_builder{Id: hub.GetId()}.Build(),
		)
		roleUpdate.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetLabels(map[string]string{
			"ai-grid/enabled": "true", "ai-grid/role": "inference", "location": "west",
		})
		roleUpdated, err := server.Update(ctx, privatev1.WorkloadClustersUpdateRequest_builder{Object: roleUpdate}.Build())
		Expect(err).ToNot(HaveOccurred(), "equivalent ID-only references must allow a role update")
		storedRole, err := server.Get(ctx, privatev1.WorkloadClustersGetRequest_builder{Id: roleUpdated.GetObject().GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(storedRole.GetObject().GetSpec().GetMaasSpokeConfig().GetManagedCluster().GetLabels()["ai-grid/role"]).To(Equal("inference"))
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
		labelsUpdate.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetLabels(map[string]string{
			"ai-grid/enabled": "true", "ai-grid/site": "dc2", "location": "east",
		})
		labelsUpdate.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetAnnotations(map[string]string{
			"ai-grid/site-name": "Data Center 2", "ai-grid/latitude": "40.7", "ai-grid/longitude": "-74.0",
		})
		labelsUpdate.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetHubAcceptsClient(false)
		labelsUpdated, err := server.Update(ctx, privatev1.WorkloadClustersUpdateRequest_builder{
			Object: labelsUpdate, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
				"spec.maas_spoke_config.managed_cluster.labels",
				"spec.maas_spoke_config.managed_cluster.annotations",
				"spec.maas_spoke_config.managed_cluster.hub_accepts_client",
			}},
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(labelsUpdated.GetObject().GetStatus().GetConditions()).To(ContainElement(SatisfyAll(
			HaveField("Type", "LabelsReconciled"), HaveField("Status", "Unknown"), HaveField("Reason", "ObservationPending"),
		)))
		Expect(labelsUpdated.GetObject().GetSpec().GetMaasSpokeConfig().GetManagedCluster().GetLabels()).To(Equal(map[string]string{
			"ai-grid/enabled": "true", "ai-grid/site": "dc2", "location": "east",
		}))
		Expect(labelsUpdated.GetObject().GetSpec().GetMaasSpokeConfig().GetManagedCluster().GetAnnotations()).To(Equal(map[string]string{
			"ai-grid/site-name": "Data Center 2", "ai-grid/latitude": "40.7", "ai-grid/longitude": "-74.0",
		}))
		Expect(labelsUpdated.GetObject().GetSpec().GetMaasSpokeConfig().GetManagedCluster().HasHubAcceptsClient()).To(BeTrue())
		Expect(labelsUpdated.GetObject().GetSpec().GetMaasSpokeConfig().GetManagedCluster().GetHubAcceptsClient()).To(BeFalse())
		Expect(labelsUpdated.GetObject().GetStatus().GetConditions()).To(ContainElement(SatisfyAll(
			HaveField("Type", "ManagedClusterReconciled"), HaveField("Status", "Unknown"), HaveField("Reason", "ObservationPending"),
		)))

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
			{"ai-grid/role": "admin"},
			{"ai-grid/name": "has spaces"},
		} {
			Expect(validateMaaSManagedClusterLabels(privatev1.MaasSpokeConfig_builder{
				ManagedCluster: privatev1.MaasManagedClusterConfig_builder{Labels: invalid}.Build(),
			}.Build())).To(HaveOccurred())
		}
		for _, invalid := range []map[string]string{
			{"vendor/owned": "x"},
			{"ai-grid/invalid key": "x"},
			{"ai-grid/latitude": "north"},
			{"ai-grid/latitude": "1e1"},
			{"ai-grid/longitude": "181"},
		} {
			Expect(validateMaaSManagedClusterAnnotations(privatev1.MaasSpokeConfig_builder{
				ManagedCluster: privatev1.MaasManagedClusterConfig_builder{Annotations: invalid}.Build(),
			}.Build())).To(HaveOccurred())
		}
		largeAnnotationsErr := validateMaaSManagedClusterAnnotations(privatev1.MaasSpokeConfig_builder{
			ManagedCluster: privatev1.MaasManagedClusterConfig_builder{Annotations: map[string]string{
				"ai-grid/metadata": strings.Repeat("x", 256*1024),
			}}.Build(),
		}.Build())
		Expect(status.Code(largeAnnotationsErr)).To(Equal(codes.InvalidArgument))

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
					ManagedCluster: privatev1.MaasManagedClusterConfig_builder{Labels: map[string]string{
						"ai-grid/role": "inference",
					}}.Build(),
				}.Build(),
			}.Build(),
		}.Build()
		unusedName := proto.Clone(duplicateByFallbackName).(*privatev1.WorkloadCluster)
		unusedName.GetMetadata().SetName("unused-managed-cluster-name")
		createdWithUnusedName, err := server.Create(ctx, privatev1.WorkloadClustersCreateRequest_builder{Object: unusedName}.Build())
		Expect(err).ToNot(HaveOccurred(), "the same request should succeed with an unused effective ManagedCluster name")
		Expect(createdWithUnusedName.GetObject().GetSpec().GetMaasSpokeConfig().GetManagedCluster().GetName()).To(BeEmpty())
		renamedFallbackSpoke := proto.Clone(createdWithUnusedName.GetObject()).(*privatev1.WorkloadCluster)
		renamedFallbackSpoke.GetMetadata().SetName("renamed-fallback-spoke")
		_, err = server.Update(ctx, privatev1.WorkloadClustersUpdateRequest_builder{Object: renamedFallbackSpoke}.Build())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument), "registration names are immutable when they supply the ManagedCluster name")

		_, err = server.Create(ctx, privatev1.WorkloadClustersCreateRequest_builder{Object: duplicateByFallbackName}.Build())
		Expect(status.Code(err)).To(Equal(codes.AlreadyExists), "effective ManagedCluster names must be unique within a MaaS Hub")
	})

	It("persists the registration-name default for manual pre-identity acceptance", func() {
		server, hub := createMaaSHub()
		source := hub.GetSpec().GetSourceHub()
		createSpoke := func(name string, accepted bool) *privatev1.WorkloadClustersCreateResponse {
			managed := privatev1.MaasManagedClusterConfig_builder{}.Build()
			if accepted {
				managed.SetHubAcceptsClient(true)
			}
			response, err := server.Create(ctx, privatev1.WorkloadClustersCreateRequest_builder{
				Object: privatev1.WorkloadCluster_builder{
					Metadata: privatev1.Metadata_builder{Name: name, Tenant: auth.SharedTenant}.Build(),
					Spec: privatev1.WorkloadClusterSpec_builder{
						SourceHub:    privatev1.HubLocalReference_builder{Id: source.GetId()}.Build(),
						ClusterTypes: []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE},
						MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
							MaasHub:        privatev1.WorkloadClusterLocalReference_builder{Id: hub.GetId()}.Build(),
							ManagedCluster: managed,
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			return response
		}

		createdName := fmt.Sprintf("manual-preaccepted-%s", uuid.NewString()[:8])
		created := createSpoke(createdName, true)
		Expect(created.GetObject().GetSpec().GetMaasSpokeConfig().GetManagedCluster().GetName()).To(Equal(createdName))
		Expect(created.GetObject().GetSpec().GetMaasSpokeConfig().GetManagedCluster().GetHubAcceptsClient()).To(BeTrue())

		updatedName := fmt.Sprintf("manual-update-%s", uuid.NewString()[:8])
		createdForUpdate := createSpoke(updatedName, false)
		update := proto.Clone(createdForUpdate.GetObject()).(*privatev1.WorkloadCluster)
		update.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetHubAcceptsClient(true)
		updated, err := server.Update(ctx, privatev1.WorkloadClustersUpdateRequest_builder{Object: update}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(updated.GetObject().GetSpec().GetMaasSpokeConfig().GetManagedCluster().GetName()).To(Equal(updatedName))
		Expect(updated.GetObject().GetSpec().GetMaasSpokeConfig().GetManagedCluster().GetHubAcceptsClient()).To(BeTrue())
	})
})
