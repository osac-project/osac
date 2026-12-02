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
	"fmt"
	"time"

	semver "github.com/Masterminds/semver/v3"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/labels"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("Cluster upgrade", func() {
	const pollRequestTimeout = 5 * time.Second

	var (
		ctx                     context.Context
		bmitName                string
		bmitID                  string
		clustersClient          publicv1.ClustersClient
		privateClusters         privatev1.ClustersClient
		clusterVersions         privatev1.ClusterVersionsClient
		templatesClient         privatev1.ClusterTemplatesClient
		templateID              string
		targetVersionName       string
		targetSemver            string
		targetImage             string
		secondTargetVersionName string
		secondTargetSemver      string
		secondTargetImage       string
		targetDiskImage         *privatev1.DiskImage
		defaultImage            string
		defaultVersionName      string
		defaultVersionSemver    string
	)

	BeforeEach(func() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 15*time.Minute)
		DeferCleanup(cancel)
		ensureTenantDefaultNetworkingFixture(ctx, usersGroup, "")
		clustersClient = publicv1.NewClustersClient(tool.ExternalView().UserConn())
		privateClusters = privatev1.NewClustersClient(tool.InternalView().AdminConn())
		clusterVersions = privatev1.NewClusterVersionsClient(tool.InternalView().AdminConn())
		templatesClient = privatev1.NewClusterTemplatesClient(tool.InternalView().AdminConn())

		bmitName = fmt.Sprintf("test-bmit-%s", uuid.New()[24:32])
		instanceTypes := privatev1.NewBareMetalInstanceTypesClient(tool.InternalView().AdminConn())
		bmitResponse, err := instanceTypes.Create(ctx, privatev1.BareMetalInstanceTypesCreateRequest_builder{
			Object: privatev1.BareMetalInstanceType_builder{
				Metadata: privatev1.Metadata_builder{Name: bmitName}.Build(),
				Spec: privatev1.BareMetalInstanceTypeSpec_builder{
					HostLabelSelector: privatev1.BareMetalLabelSelector_builder{
						MatchLabels: map[string]string{"hardware.profile": "compute"},
					}.Build(),
					Hardware: privatev1.BareMetalHardwareSpec_builder{
						Cpu:    privatev1.BareMetalCPUSpec_builder{Cores: 32, Architecture: "amd64", ThreadsPerCore: 2}.Build(),
						Memory: privatev1.BareMetalMemorySpec_builder{TotalGb: 128}.Build(),
						NetworkPorts: []*privatev1.BareMetalNetworkPortSpec{
							privatev1.BareMetalNetworkPortSpec_builder{
								Name: "eth0", Role: "fabric", Type: "Ethernet", Speed: "10Gbps",
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		bmitID = bmitResponse.GetObject().GetId()
		deferCatalogItemFixtureDeletion(func(ctx context.Context) error {
			_, err := instanceTypes.Delete(ctx, privatev1.BareMetalInstanceTypesDeleteRequest_builder{
				Id: bmitID,
			}.Build())
			return err
		}, nil)

		templateID = newTemplateID("upgrade_template")
		_, err = templatesClient.Create(ctx, privatev1.ClusterTemplatesCreateRequest_builder{
			Object: privatev1.ClusterTemplate_builder{
				Id:          templateID,
				Title:       "Upgrade template",
				Description: "Upgrade template.",
				Metadata:    privatev1.Metadata_builder{Name: fmt.Sprintf("upgrade-tmpl-%s", uuid.New()[24:32])}.Build(),
			}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() {
			_, err := templatesClient.Delete(ctx, privatev1.ClusterTemplatesDeleteRequest_builder{Id: templateID}.Build())
			Expect(err).NotTo(HaveOccurred())
		})

		defaults, err := clusterVersions.List(ctx, privatev1.ClusterVersionsListRequest_builder{
			Filter: new(`this.spec.is_default == true`),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(defaults.GetItems()).To(HaveLen(1))
		defaultVersion := defaults.GetItems()[0]
		defaultVersionName = defaultVersion.GetMetadata().GetName()
		defaultVersionSemver = defaultVersion.GetSpec().GetVersion()
		defaultImage = defaultVersion.GetSpec().GetImage()

		targetSemver = nextCVVersion()
		Expect(targetSemver).NotTo(Equal(defaultVersionSemver))
		targetVersionName = fmt.Sprintf("upgrade-cv-%d-%s", cvVersionCounter.Add(1), uuid.New()[24:32])
		targetImage = fmt.Sprintf("quay.io/openshift-release-dev/ocp-release:%s-multi", targetSemver)
		diskImage := createCatalogItemDiskImageFixture(ctx, "shared", catalogItemFixtureName())
		targetDiskImage = diskImage
		targetVersion, err := clusterVersions.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
			Object: privatev1.ClusterVersion_builder{
				Metadata: privatev1.Metadata_builder{Name: targetVersionName, Tenant: "shared"}.Build(),
				Spec: privatev1.ClusterVersionSpec_builder{
					Version:   targetSemver,
					Image:     targetImage,
					DiskImage: privatev1.DiskImageReference_builder{Id: diskImage.GetId(), Tenant: "shared"}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() {
			_, err := clusterVersions.Delete(ctx, privatev1.ClusterVersionsDeleteRequest_builder{
				Id: targetVersion.GetObject().GetId(),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
		})

	})

	createSecondTargetVersion := func() {
		secondTargetSemver = nextCVVersion()
		Expect(secondTargetSemver).NotTo(Equal(defaultVersionSemver))
		secondTargetVersionName = fmt.Sprintf("upgrade-cv-2-%d-%s", cvVersionCounter.Add(1), uuid.New()[24:32])
		secondTargetImage = fmt.Sprintf("quay.io/openshift-release-dev/ocp-release:%s-multi", secondTargetSemver)
		secondTargetVersion, err := clusterVersions.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
			Object: privatev1.ClusterVersion_builder{
				Metadata: privatev1.Metadata_builder{Name: secondTargetVersionName, Tenant: "shared"}.Build(),
				Spec: privatev1.ClusterVersionSpec_builder{
					Version:   secondTargetSemver,
					Image:     secondTargetImage,
					DiskImage: privatev1.DiskImageReference_builder{Id: targetDiskImage.GetId()}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() {
			_, err := clusterVersions.Delete(ctx, privatev1.ClusterVersionsDeleteRequest_builder{
				Id: secondTargetVersion.GetObject().GetId(),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
		})
	}

	createCluster := func(nodeSets map[string]*publicv1.ClusterNodeSet) *publicv1.Cluster {
		created, err := clustersClient.Create(ctx, publicv1.ClustersCreateRequest_builder{
			Object: publicv1.Cluster_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("upgrade-cluster-%s", uuid.New()[24:32]),
				}.Build(),
				Spec: publicv1.ClusterSpec_builder{
					Template: publicv1.ClusterTemplateReference_builder{Id: templateID, Tenant: "shared"}.Build(),
					NodeSets: nodeSets,
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		cluster := created.GetObject()
		deferClusterDeletion(cluster.GetId(), tool.ExternalView().UserConn())
		return cluster
	}

	twoNodeSets := func() map[string]*publicv1.ClusterNodeSet {
		return map[string]*publicv1.ClusterNodeSet{
			"compute": publicv1.ClusterNodeSet_builder{
				Size: proto.Int32(1),
				BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{
					Id: bmitID, Tenant: "shared",
				}.Build()}.Build(),
			}.Build(),
			"gpu": publicv1.ClusterNodeSet_builder{
				Size: proto.Int32(1),
				BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{
					Id: bmitID, Tenant: "shared",
				}.Build()}.Build(),
			}.Build(),
		}
	}

	waitForClusterOrder := func(cluster *publicv1.Cluster) *osacv1alpha1.ClusterOrder {
		kubeClient := tool.KubeClient()
		orders := &osacv1alpha1.ClusterOrderList{}
		var order *osacv1alpha1.ClusterOrder
		Eventually(func(g Gomega) {
			pollCtx, cancel := context.WithTimeout(ctx, pollRequestTimeout)
			defer cancel()
			err := kubeClient.List(pollCtx, orders, crclient.MatchingLabels{labels.ClusterOrderUuid: cluster.GetId()})
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(orders.Items).To(HaveLen(1))
			order = &orders.Items[0]
		}, time.Minute, time.Second).Should(Succeed())
		return order
	}

	getPrivateCluster := func(ctx context.Context, cluster *publicv1.Cluster) *privatev1.Cluster {
		getCtx, cancel := context.WithTimeout(ctx, pollRequestTimeout)
		defer cancel()
		response, err := privateClusters.Get(getCtx, privatev1.ClustersGetRequest_builder{Id: cluster.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
		return response.GetObject()
	}

	openUpgradeAdmissibility := func(ctx context.Context, cluster *publicv1.Cluster) *privatev1.Cluster {
		current := getPrivateCluster(ctx, cluster)
		if current.GetStatus().GetStateTransitionTime() == nil ||
			current.GetStatus().GetState() != privatev1.ClusterState_CLUSTER_STATE_PROGRESSING {
			current.GetStatus().SetStateTransitionTime(timestamppb.New(time.Now().Add(time.Second)))
		}
		current.GetStatus().SetState(privatev1.ClusterState_CLUSTER_STATE_PROGRESSING)
		conditions := make([]*privatev1.ClusterCondition, 0, len(current.GetStatus().GetConditions())+2)
		for _, condition := range current.GetStatus().GetConditions() {
			if condition.GetType() != privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_CONTROL_PLANE_AVAILABLE &&
				condition.GetType() != privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_WORKERS_READY {
				conditions = append(conditions, condition)
			}
		}
		conditions = append(conditions,
			privatev1.ClusterCondition_builder{
				Type:   privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_CONTROL_PLANE_AVAILABLE,
				Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
			}.Build(),
			privatev1.ClusterCondition_builder{
				Type:   privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_WORKERS_READY,
				Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
			}.Build())
		current.GetStatus().SetConditions(conditions)
		current.GetStatus().SetObservedVersion(defaultVersionSemver)
		for name, status := range current.GetStatus().GetNodeSets() {
			status.SetObservedVersion(defaultVersionSemver)
			if nodeSet := current.GetSpec().GetNodeSets()[name]; nodeSet != nil {
				status.SetSize(nodeSet.GetSize())
			}
		}
		openCtx, cancel := context.WithTimeout(ctx, 3*pollRequestTimeout)
		defer cancel()
		response, err := privateClusters.Update(openCtx, privatev1.ClustersUpdateRequest_builder{
			Object: current,
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
				"status.state", "status.state_transition_time", "status.conditions",
				"status.observed_version", "status.node_sets",
			}},
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		return response.GetObject()
	}

	getPublicCluster := func(ctx context.Context, cluster *publicv1.Cluster) (*publicv1.Cluster, error) {
		getCtx, cancel := context.WithTimeout(ctx, pollRequestTimeout)
		defer cancel()
		response, err := clustersClient.Get(getCtx, publicv1.ClustersGetRequest_builder{Id: cluster.GetId()}.Build())
		if err != nil {
			return nil, err
		}
		return response.GetObject(), nil
	}

	updateClusterVersion := func(ctx context.Context, client publicv1.ClustersClient, cluster *publicv1.Cluster,
		versionName string, lock bool, metadataVersion int32) (*publicv1.ClustersUpdateResponse, error) {
		updateCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		return client.Update(updateCtx, publicv1.ClustersUpdateRequest_builder{
			Object: publicv1.Cluster_builder{
				Id:       cluster.GetId(),
				Metadata: publicv1.Metadata_builder{Version: metadataVersion}.Build(),
				Spec: publicv1.ClusterSpec_builder{
					Version: publicv1.ClusterVersionReference_builder{Name: versionName, Shared: true}.Build(),
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.version"}},
			Lock:       lock,
		}.Build())
	}

	updateTargetVersion := func(cluster *publicv1.Cluster) {
		_, err := clustersClient.Update(ctx, publicv1.ClustersUpdateRequest_builder{
			Object: publicv1.Cluster_builder{
				Id: cluster.GetId(),
				Spec: publicv1.ClusterSpec_builder{
					Version: publicv1.ClusterVersionReference_builder{Name: targetVersionName, Shared: true}.Build(),
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.version"}},
		}.Build())
		Expect(err).NotTo(HaveOccurred())
	}

	nodeRequestImage := func(order *osacv1alpha1.ClusterOrder, nodeSet string) string {
		for _, request := range order.Spec.NodeRequests {
			if request.NodeSet == nodeSet {
				return request.ReleaseImage
			}
		}
		return ""
	}

	waitForOrderReleaseImage := func(order *osacv1alpha1.ClusterOrder, image string) {
		kubeClient := tool.KubeClient()
		Eventually(func(g Gomega) {
			pollCtx, cancel := context.WithTimeout(ctx, pollRequestTimeout)
			defer cancel()
			updated := &osacv1alpha1.ClusterOrder{}
			g.Expect(kubeClient.Get(pollCtx, crclient.ObjectKeyFromObject(order), updated)).To(Succeed())
			g.Expect(updated.Spec.ReleaseImage).To(Equal(image))
		}, time.Minute, time.Second).Should(Succeed())
	}

	applyControlPlaneState := func(cluster *publicv1.Cluster,
		componentState, aggregateState privatev1.ClusterUpgradeState) {
		feedbackCtx, cancel := context.WithTimeout(ctx, 3*pollRequestTimeout)
		defer cancel()
		privateCluster, err := privateClusters.Get(feedbackCtx, privatev1.ClustersGetRequest_builder{Id: cluster.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
		stored := privateCluster.GetObject()
		active := stored.GetStatus().GetActiveUpgradeAttempt()
		Expect(active).NotTo(BeNil())
		controlPlane := active.GetControlPlane()
		Expect(controlPlane).NotTo(BeNil())
		if aggregateState == privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_TIMED_OUT {
			controlPlane.SetTimeoutTime(timestamppb.New(
				controlPlane.GetStateTransitionTime().AsTime().Add(time.Second)))
			controlPlane.SetMessage("Control plane upgrade progress was not observed")
		} else {
			controlPlane.SetState(componentState)
			controlPlane.SetStateTransitionTime(timestamppb.New(
				controlPlane.GetStateTransitionTime().AsTime().Add(time.Second)))
		}
		Expect(stored.GetStatus().GetUpgradeHistory()).To(HaveLen(1))
		entry := stored.GetStatus().GetUpgradeHistory()[0]
		Expect(entry.GetAttemptId()).To(Equal(stored.GetStatus().GetUpgradeAttemptId()))
		response, err := privateClusters.Update(feedbackCtx, privatev1.ClustersUpdateRequest_builder{
			Object: stored,
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
				"status.active_upgrade_attempt", "status.upgrade_attempt_id",
			}},
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(response.GetObject().GetStatus().GetUpgradeHistory()[0].GetState()).To(Equal(aggregateState))
		_, err = privateClusters.Signal(feedbackCtx, privatev1.ClustersSignalRequest_builder{Id: cluster.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
	}

	applyNodeSetState := func(cluster *publicv1.Cluster, nodeSetID string,
		componentState privatev1.ClusterUpgradeState, aggregateState privatev1.ClusterUpgradeState) {
		feedbackCtx, cancel := context.WithTimeout(ctx, 3*pollRequestTimeout)
		defer cancel()
		privateCluster, err := privateClusters.Get(feedbackCtx, privatev1.ClustersGetRequest_builder{Id: cluster.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
		stored := privateCluster.GetObject()
		active := stored.GetStatus().GetActiveUpgradeAttempt()
		Expect(active).NotTo(BeNil())
		var selected *privatev1.ClusterUpgradeNodeSetState
		for _, nodeSet := range active.GetNodeSets() {
			if nodeSet.GetNodeSetId() == nodeSetID {
				selected = nodeSet
				break
			}
		}
		Expect(selected).NotTo(BeNil())
		if componentState == privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_TIMED_OUT {
			selected.SetTimeoutTime(timestamppb.New(selected.GetStateTransitionTime().AsTime().Add(time.Second)))
			selected.SetMessage("NodePool upgrade progress was not observed")
		} else {
			selected.SetState(componentState)
			selected.SetMessage("")
			selected.SetStateTransitionTime(timestamppb.New(selected.GetStateTransitionTime().AsTime().Add(time.Second)))
		}
		response, err := privateClusters.Update(feedbackCtx, privatev1.ClustersUpdateRequest_builder{
			Object: stored,
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
				"status.active_upgrade_attempt", "status.upgrade_attempt_id",
			}},
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(response.GetObject().GetStatus().GetUpgradeHistory()[0].GetState()).To(Equal(aggregateState))
		_, err = privateClusters.Signal(feedbackCtx, privatev1.ClustersSignalRequest_builder{Id: cluster.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
	}

	waitForNodeSetImages := func(order *osacv1alpha1.ClusterOrder, image string, names ...string) {
		kubeClient := tool.KubeClient()
		Eventually(func(g Gomega) {
			pollCtx, cancel := context.WithTimeout(ctx, pollRequestTimeout)
			defer cancel()
			updated := &osacv1alpha1.ClusterOrder{}
			g.Expect(kubeClient.Get(pollCtx, crclient.ObjectKeyFromObject(order), updated)).To(Succeed())
			for _, name := range names {
				g.Expect(nodeRequestImage(updated, name)).To(Equal(image), name)
			}
		}, time.Minute, time.Second).Should(Succeed())
	}

	findClusterCondition := func(object *privatev1.Cluster,
		conditionType privatev1.ClusterConditionType) *privatev1.ClusterCondition {
		for _, condition := range object.GetStatus().GetConditions() {
			if condition.GetType() == conditionType {
				return condition
			}
		}
		return nil
	}

	findUpgradeAdmissibleCondition := func(object *privatev1.Cluster) *privatev1.ClusterCondition {
		for _, condition := range object.GetStatus().GetConditions() {
			if condition.GetType() == privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_UPGRADE_ADMISSIBLE {
				return condition
			}
		}
		return nil
	}

	It("opens the upgrade gate when the cluster is ready", func() {
		cluster := createCluster(twoNodeSets())
		order := waitForClusterOrder(cluster)
		current := getPrivateCluster(ctx, cluster)
		closed := findUpgradeAdmissibleCondition(current)
		Expect(closed).NotTo(BeNil())
		Expect(closed.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))

		order.Status.Phase = osacv1alpha1.ClusterOrderPhaseReady
		Expect(tool.KubeClient().Status().Update(ctx, order)).To(Succeed())
		previousState := current.GetStatus().GetState()
		current.GetStatus().SetState(privatev1.ClusterState_CLUSTER_STATE_READY)
		if current.GetStatus().GetStateTransitionTime() == nil || previousState != privatev1.ClusterState_CLUSTER_STATE_READY {
			current.GetStatus().SetStateTransitionTime(timestamppb.New(time.Now().Add(time.Second)))
		}
		conditions := make([]*privatev1.ClusterCondition, 0, len(current.GetStatus().GetConditions())+2)
		for _, condition := range current.GetStatus().GetConditions() {
			if condition.GetType() != privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_CONTROL_PLANE_AVAILABLE &&
				condition.GetType() != privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_WORKERS_READY {
				conditions = append(conditions, condition)
			}
		}
		conditions = append(conditions,
			privatev1.ClusterCondition_builder{
				Type:               privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_CONTROL_PLANE_AVAILABLE,
				Status:             privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
				LastTransitionTime: timestamppb.New(time.Now().Add(time.Second)),
			}.Build(),
			privatev1.ClusterCondition_builder{
				Type:               privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_WORKERS_READY,
				Status:             privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
				LastTransitionTime: timestamppb.New(time.Now().Add(time.Second)),
			}.Build())
		current.GetStatus().SetConditions(conditions)
		current.GetStatus().SetObservedVersion(defaultVersionSemver)
		for name, status := range current.GetStatus().GetNodeSets() {
			status.SetObservedVersion(defaultVersionSemver)
			if nodeSet := current.GetSpec().GetNodeSets()[name]; nodeSet != nil {
				status.SetSize(nodeSet.GetSize())
			}
		}

		response, err := privateClusters.Update(ctx, privatev1.ClustersUpdateRequest_builder{
			Object: current,
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
				"status.state", "status.state_transition_time", "status.conditions",
				"status.observed_version", "status.node_sets",
			}},
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		updated := response.GetObject()

		gate := findUpgradeAdmissibleCondition(updated)
		Expect(gate).NotTo(BeNil())
		Expect(gate.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
		Expect(gate.GetReason()).To(Equal("Admissible"))
		Expect(findClusterCondition(updated,
			privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_CONTROL_PLANE_AVAILABLE).GetStatus()).
			To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
		Expect(findClusterCondition(updated,
			privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_WORKERS_READY).GetStatus()).
			To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
		Expect(updated.GetStatus().GetState()).To(Equal(privatev1.ClusterState_CLUSTER_STATE_READY))
		Expect(updated.GetStatus().GetUpgradeHistory()).To(BeEmpty())
		Expect(updated.GetStatus().GetActiveUpgradeAttempt()).To(BeNil())
		Expect(order.Status.Phase).To(Equal(osacv1alpha1.ClusterOrderPhaseReady))
	})

	It("creates one aggregate attempt and suppresses node-set projection while the control plane is pending", func() {
		cluster := createCluster(twoNodeSets())
		order := waitForClusterOrder(cluster)
		openUpgradeAdmissibility(ctx, cluster)
		updateTargetVersion(cluster)

		waitForOrderReleaseImage(order, targetImage)
		waitForNodeSetImages(order, defaultImage, "compute", "gpu")
		kubeClient := tool.KubeClient()
		Consistently(func(g Gomega) {
			pollCtx, cancel := context.WithTimeout(ctx, pollRequestTimeout)
			defer cancel()
			updated := &osacv1alpha1.ClusterOrder{}
			g.Expect(kubeClient.Get(pollCtx, crclient.ObjectKeyFromObject(order), updated)).To(Succeed())
			g.Expect(nodeRequestImage(updated, "compute")).To(Equal(defaultImage))
			g.Expect(nodeRequestImage(updated, "gpu")).To(Equal(defaultImage))
		}, 5*time.Second, time.Second).Should(Succeed())

		stored := getPrivateCluster(ctx, cluster)
		Expect(stored.GetStatus().GetUpgradeAttemptId()).NotTo(BeEmpty())
		Expect(stored.GetStatus().GetUpgradeHistory()).To(HaveLen(1))
		entry := stored.GetStatus().GetUpgradeHistory()[0]
		Expect(entry.GetAttemptId()).To(Equal(stored.GetStatus().GetUpgradeAttemptId()))
		Expect(entry.GetState()).To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
		active := stored.GetStatus().GetActiveUpgradeAttempt()
		Expect(active).NotTo(BeNil())
		Expect(active.GetControlPlane().GetState()).To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
		Expect(active.GetNodeSets()).To(HaveLen(2))
		for _, nodeSet := range active.GetNodeSets() {
			Expect(nodeSet.GetState()).To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
		}
		Expect(active.GetNodeSetsScheduledTime()).To(BeNil())
		for _, name := range []string{"compute", "gpu"} {
			Expect(stored.GetStatus().GetNodeSets()[name].GetVersion().GetName()).To(Equal(defaultVersionName), name)
		}
	})

	It("admits a combined version and node-set update from the pre-edit gate", func() {
		cluster := createCluster(twoNodeSets())
		waitForClusterOrder(cluster)
		openUpgradeAdmissibility(ctx, cluster)

		current, err := getPublicCluster(ctx, cluster)
		Expect(err).NotTo(HaveOccurred())
		current.GetSpec().SetVersion(publicv1.ClusterVersionReference_builder{Name: targetVersionName, Shared: true}.Build())
		nodeSets := make(map[string]*publicv1.ClusterNodeSet, len(current.GetSpec().GetNodeSets())+1)
		for name, nodeSet := range current.GetSpec().GetNodeSets() {
			nodeSets[name] = proto.Clone(nodeSet).(*publicv1.ClusterNodeSet)
		}
		nodeSets["storage"] = publicv1.ClusterNodeSet_builder{
			Size:      proto.Int32(1),
			BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: bmitID, Shared: true}.Build()}.Build(),
		}.Build()
		current.GetSpec().SetNodeSets(nodeSets)

		updateCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		_, err = clustersClient.Update(updateCtx, publicv1.ClustersUpdateRequest_builder{
			Object: current,
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
				"spec.version", "spec.node_sets",
			}},
		}.Build())
		Expect(err).NotTo(HaveOccurred())

		stored := getPrivateCluster(ctx, cluster)
		Expect(stored.GetStatus().GetActiveUpgradeAttempt()).NotTo(BeNil())
		gate := findUpgradeAdmissibleCondition(stored)
		Expect(gate).NotTo(BeNil())
		Expect(gate.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		storage := stored.GetStatus().GetNodeSets()["storage"]
		Expect(storage).NotTo(BeNil())
		Expect(storage.GetObservedVersion()).To(BeEmpty())

		createSecondTargetVersion()
		_, err = updateClusterVersion(ctx, clustersClient, cluster, secondTargetVersionName, false, 0)
		Expect(err).To(HaveOccurred())
		Expect(grpcstatus.Code(err)).To(Equal(codes.FailedPrecondition))
		Expect(err.Error()).To(ContainSubstring("An upgrade attempt is already active."))
	})

	It("observes a NodeSet removal before reopening the gate during an active upgrade", func() {
		cluster := createCluster(twoNodeSets())
		order := waitForClusterOrder(cluster)
		openUpgradeAdmissibility(ctx, cluster)
		updateTargetVersion(cluster)
		waitForOrderReleaseImage(order, targetImage)

		applyControlPlaneState(cluster,
			privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED,
			privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING)
		applyNodeSetState(cluster, "compute",
			privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED,
			privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING)

		current, err := getPublicCluster(ctx, cluster)
		Expect(err).NotTo(HaveOccurred())
		delete(current.GetSpec().GetNodeSets(), "gpu")
		updateCtx, cancelUpdate := context.WithTimeout(ctx, 30*time.Second)
		defer cancelUpdate()
		_, err = clustersClient.Update(updateCtx, publicv1.ClustersUpdateRequest_builder{
			Object:     current,
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.node_sets"}},
		}.Build())
		Expect(err).NotTo(HaveOccurred())

		stored := getPrivateCluster(ctx, cluster)
		Expect(stored.GetStatus().GetNodeSets()).To(HaveKey("gpu"))
		gate := findUpgradeAdmissibleCondition(stored)
		Expect(gate).NotTo(BeNil())
		Expect(gate.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))

		observed := proto.Clone(stored).(*privatev1.Cluster)
		delete(observed.GetStatus().GetNodeSets(), "gpu")
		observed.GetStatus().GetNodeSets()["compute"].SetObservedVersion(targetSemver)
		active := observed.GetStatus().GetActiveUpgradeAttempt()
		Expect(active).NotTo(BeNil())
		for _, nodeSet := range active.GetNodeSets() {
			if nodeSet.GetNodeSetId() != "compute" {
				continue
			}
			nodeSet.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
			nodeSet.SetStateTransitionTime(timestamppb.New(
				time.Now().Add(-time.Second).Truncate(time.Second)))
		}
		observeCtx, cancelObserve := context.WithTimeout(ctx, 30*time.Second)
		defer cancelObserve()
		_, err = privateClusters.Update(observeCtx, privatev1.ClustersUpdateRequest_builder{
			Object: observed,
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
				"status.node_sets", "status.active_upgrade_attempt", "status.upgrade_history",
			}},
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		_, err = privateClusters.Signal(observeCtx, privatev1.ClustersSignalRequest_builder{Id: cluster.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())

		Eventually(func(g Gomega) {
			finished := getPrivateCluster(ctx, cluster)
			gate := findUpgradeAdmissibleCondition(finished)
			g.Expect(gate).NotTo(BeNil())
			g.Expect(gate.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
			g.Expect(finished.GetStatus().GetActiveUpgradeAttempt()).To(BeNil())
			g.Expect(finished.GetStatus().GetUpgradeHistory()[0].GetState()).
				To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED))
			g.Expect(finished.GetStatus().GetNodeSets()).NotTo(HaveKey("gpu"))
		}, time.Minute, time.Second).Should(Succeed())
	})

	It("schedules node sets after attempt-attributed control-plane success", func() {
		cluster := createCluster(twoNodeSets())
		order := waitForClusterOrder(cluster)
		openUpgradeAdmissibility(ctx, cluster)
		updateTargetVersion(cluster)
		waitForOrderReleaseImage(order, targetImage)

		applyControlPlaneState(cluster,
			privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED,
			privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING)

		waitForNodeSetImages(order, targetImage, "compute", "gpu")
		stored := getPrivateCluster(ctx, cluster)
		Expect(stored.GetStatus().GetUpgradeHistory()).To(HaveLen(1))
		Expect(stored.GetStatus().GetUpgradeHistory()[0].GetState()).
			To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING))
		active := stored.GetStatus().GetActiveUpgradeAttempt()
		Expect(active.GetControlPlane().GetState()).To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED))
		Expect(active.GetNodeSetsScheduledTime()).NotTo(BeNil())
		for _, name := range []string{"compute", "gpu"} {
			Expect(stored.GetStatus().GetNodeSets()[name].GetVersion().GetName()).To(Equal(targetVersionName), name)
		}
	})

	It("does not schedule node sets from an observed-version-only update", func() {
		cluster := createCluster(twoNodeSets())
		order := waitForClusterOrder(cluster)
		openUpgradeAdmissibility(ctx, cluster)
		updateTargetVersion(cluster)
		waitForOrderReleaseImage(order, targetImage)

		feedbackCtx, cancel := context.WithTimeout(ctx, 3*pollRequestTimeout)
		defer cancel()
		current, err := privateClusters.Get(feedbackCtx, privatev1.ClustersGetRequest_builder{Id: cluster.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(current.GetObject().GetStatus().GetObservedVersion()).To(Equal(defaultVersionSemver))
		current.GetObject().GetStatus().SetObservedVersion(targetSemver)
		response, err := privateClusters.Update(feedbackCtx, privatev1.ClustersUpdateRequest_builder{
			Object:     current.GetObject(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.observed_version"}},
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(response.GetObject().GetStatus().GetObservedVersion()).To(Equal(targetSemver))
		_, err = privateClusters.Signal(feedbackCtx, privatev1.ClustersSignalRequest_builder{Id: cluster.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())

		waitForNodeSetImages(order, defaultImage, "compute", "gpu")
		kubeClient := tool.KubeClient()
		Consistently(func(g Gomega) {
			object := getPrivateCluster(ctx, cluster)
			active := object.GetStatus().GetActiveUpgradeAttempt()
			g.Expect(active.GetControlPlane().GetState()).To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
			g.Expect(active.GetNodeSetsScheduledTime()).To(BeNil())
			pollCtx, cancel := context.WithTimeout(ctx, pollRequestTimeout)
			defer cancel()
			updated := &osacv1alpha1.ClusterOrder{}
			g.Expect(kubeClient.Get(pollCtx, crclient.ObjectKeyFromObject(order), updated)).To(Succeed())
			g.Expect(nodeRequestImage(updated, "compute")).To(Equal(defaultImage))
			g.Expect(nodeRequestImage(updated, "gpu")).To(Equal(defaultImage))
		}, 5*time.Second, time.Second).Should(Succeed())
		stored := getPrivateCluster(ctx, cluster)
		active := stored.GetStatus().GetActiveUpgradeAttempt()
		Expect(active.GetControlPlane().GetState()).To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
		Expect(active.GetNodeSetsScheduledTime()).To(BeNil())
		for _, name := range []string{"compute", "gpu"} {
			Expect(stored.GetStatus().GetNodeSets()[name].GetVersion().GetName()).To(Equal(defaultVersionName), name)
		}
	})

	It("accepts an exact repeat as a no-op and rejects an over-skew target", func() {
		cluster := createCluster(twoNodeSets())
		order := waitForClusterOrder(cluster)
		openUpgradeAdmissibility(ctx, cluster)
		before := getPrivateCluster(ctx, cluster)

		_, err := clustersClient.Update(ctx, publicv1.ClustersUpdateRequest_builder{
			Object: publicv1.Cluster_builder{
				Id: cluster.GetId(),
				Spec: publicv1.ClusterSpec_builder{
					Version: publicv1.ClusterVersionReference_builder{Name: defaultVersionName, Shared: true}.Build(),
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.version"}},
		}.Build())
		Expect(err).NotTo(HaveOccurred())

		rejectTarget := func(name, message string) {
			_, err := clustersClient.Update(ctx, publicv1.ClustersUpdateRequest_builder{
				Object: publicv1.Cluster_builder{
					Id: cluster.GetId(),
					Spec: publicv1.ClusterSpec_builder{
						Version: publicv1.ClusterVersionReference_builder{Name: name, Shared: true}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.version"}},
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(codes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring(message))
		}

		parsedDefault, err := semver.StrictNewVersion(defaultVersionSemver)
		Expect(err).NotTo(HaveOccurred())
		skewSemver := fmt.Sprintf("%d.%d.%d",
			parsedDefault.Major(), parsedDefault.Minor()+4, cvVersionCounter.Add(1))
		skewVersionName := fmt.Sprintf("skew-cv-%s", uuid.New()[24:32])
		skewImage := fmt.Sprintf("quay.io/openshift-release-dev/ocp-release:%s-multi", skewSemver)
		skewDiskImage := createCatalogItemDiskImageFixture(ctx, "shared", catalogItemFixtureName())
		skewVersion, err := clusterVersions.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
			Object: privatev1.ClusterVersion_builder{
				Metadata: privatev1.Metadata_builder{Name: skewVersionName, Tenant: "shared"}.Build(),
				Spec: privatev1.ClusterVersionSpec_builder{
					Version:   skewSemver,
					Image:     skewImage,
					DiskImage: privatev1.DiskImageReference_builder{Id: skewDiskImage.GetId()}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() {
			_, err := clusterVersions.Delete(ctx, privatev1.ClusterVersionsDeleteRequest_builder{
				Id: skewVersion.GetObject().GetId(),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
		})

		rejectTarget(skewVersionName, "more than 3 minor versions newer")

		after := getPrivateCluster(ctx, cluster)
		Expect(proto.Equal(after.GetSpec(), before.GetSpec())).To(BeTrue())
		Expect(after.GetStatus().GetUpgradeAttemptId()).To(Equal(before.GetStatus().GetUpgradeAttemptId()))
		Expect(proto.Equal(after.GetStatus().GetActiveUpgradeAttempt(),
			before.GetStatus().GetActiveUpgradeAttempt())).To(BeTrue())
		Expect(after.GetStatus().GetUpgradeHistory()).To(HaveLen(len(before.GetStatus().GetUpgradeHistory())))
		for i, entry := range before.GetStatus().GetUpgradeHistory() {
			Expect(proto.Equal(after.GetStatus().GetUpgradeHistory()[i], entry)).To(BeTrue())
		}

		kubeClient := tool.KubeClient()
		Consistently(func(g Gomega) {
			pollCtx, cancel := context.WithTimeout(ctx, pollRequestTimeout)
			defer cancel()
			updated := &osacv1alpha1.ClusterOrder{}
			g.Expect(kubeClient.Get(pollCtx, crclient.ObjectKeyFromObject(order), updated)).To(Succeed())
			g.Expect(updated.Spec.ReleaseImage).To(Equal(defaultImage))
			g.Expect(nodeRequestImage(updated, "compute")).To(Equal(defaultImage))
			g.Expect(nodeRequestImage(updated, "gpu")).To(Equal(defaultImage))
		}, 5*time.Second, time.Second).Should(Succeed())
	})

	It("keeps timeout feedback active and recoverable through the aggregate history", func() {
		cluster := createCluster(twoNodeSets())
		order := waitForClusterOrder(cluster)
		openUpgradeAdmissibility(ctx, cluster)
		updateTargetVersion(cluster)
		waitForOrderReleaseImage(order, targetImage)

		applyControlPlaneState(cluster,
			privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING,
			privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_TIMED_OUT)

		timedOut := getPrivateCluster(ctx, cluster)
		Expect(timedOut.GetStatus().GetUpgradeHistory()[0].GetState()).
			To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_TIMED_OUT))
		active := timedOut.GetStatus().GetActiveUpgradeAttempt()
		Expect(active).NotTo(BeNil())
		Expect(active.GetControlPlane().GetState()).To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
		Expect(active.GetControlPlane().GetTimeoutTime()).NotTo(BeNil())
		Expect(active.GetNodeSetsScheduledTime()).To(BeNil())

		applyControlPlaneState(cluster,
			privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED,
			privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING)

		waitForNodeSetImages(order, targetImage, "compute", "gpu")
		recovered := getPrivateCluster(ctx, cluster)
		Expect(recovered.GetStatus().GetUpgradeHistory()).To(HaveLen(1))
		Expect(recovered.GetStatus().GetUpgradeHistory()[0].GetState()).
			To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING))
		recoveredActive := recovered.GetStatus().GetActiveUpgradeAttempt()
		Expect(recoveredActive.GetControlPlane().GetState()).To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED))
		Expect(recoveredActive.GetControlPlane().GetTimeoutTime()).To(BeNil())
		Expect(recoveredActive.GetNodeSetsScheduledTime()).NotTo(BeNil())
	})

	It("admits one request and rejects a later request while an attempt is active", func() {
		createSecondTargetVersion()
		cluster := createCluster(twoNodeSets())
		openUpgradeAdmissibility(ctx, cluster)

		winner, err := updateClusterVersion(ctx, clustersClient, cluster, targetVersionName, false, 0)
		Expect(err).NotTo(HaveOccurred())
		_, err = updateClusterVersion(ctx, clustersClient, cluster, secondTargetVersionName, false, 0)
		Expect(grpcstatus.Code(err)).To(Equal(codes.FailedPrecondition))

		stored := getPrivateCluster(ctx, cluster)
		Expect(stored.GetStatus().GetUpgradeAttemptId()).NotTo(BeEmpty())
		Expect(stored.GetStatus().GetActiveUpgradeAttempt()).NotTo(BeNil())
		Expect(stored.GetStatus().GetUpgradeHistory()).To(HaveLen(1))
		Expect(stored.GetSpec().GetVersion().GetName()).
			To(Equal(winner.GetObject().GetSpec().GetVersion().GetName()))
		Expect(stored.GetStatus().GetUpgradeHistory()[0].GetTargetVersion()).
			To(Equal(winner.GetObject().GetStatus().GetUpgradeHistory()[0].GetTargetVersion()))
		gate := findUpgradeAdmissibleCondition(stored)
		Expect(gate.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
	})

	DescribeTable("rejects a stale locked client before the active attempt", func(secondTarget bool) {
		if secondTarget {
			createSecondTargetVersion()
		}
		cluster := createCluster(twoNodeSets())
		openUpgradeAdmissibility(ctx, cluster)
		current, err := getPublicCluster(ctx, cluster)
		Expect(err).NotTo(HaveOccurred())
		staleVersion := current.GetMetadata().GetVersion()

		_, err = updateClusterVersion(ctx, clustersClient, cluster, targetVersionName, false, 0)
		Expect(err).NotTo(HaveOccurred())

		selectedTarget := targetVersionName
		if secondTarget {
			selectedTarget = secondTargetVersionName
		}
		_, err = updateClusterVersion(ctx, clustersClient, cluster, selectedTarget, true, staleVersion)
		Expect(grpcstatus.Code(err)).To(Equal(codes.Aborted))

		Eventually(func(g Gomega) {
			refetched, err := getPublicCluster(ctx, cluster)
			g.Expect(err).NotTo(HaveOccurred())
			_, err = updateClusterVersion(ctx, clustersClient, cluster, selectedTarget,
				true, refetched.GetMetadata().GetVersion())
			g.Expect(grpcstatus.Code(err)).To(Equal(codes.FailedPrecondition))
		}, "10s", "100ms").Should(Succeed())

		stored := getPrivateCluster(ctx, cluster)
		Expect(stored.GetSpec().GetVersion().GetName()).To(Equal(targetVersionName))
		Expect(stored.GetStatus().GetActiveUpgradeAttempt()).NotTo(BeNil())
		gate := findUpgradeAdmissibleCondition(stored)
		Expect(gate.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
	},
		Entry("same target", false),
		Entry("different target", true),
	)

	It("keeps the gate closed until both node pools finish", func() {
		cluster := createCluster(twoNodeSets())
		order := waitForClusterOrder(cluster)
		openUpgradeAdmissibility(ctx, cluster)
		_, err := updateClusterVersion(ctx, clustersClient, cluster, targetVersionName, false, 0)
		Expect(err).NotTo(HaveOccurred())
		waitForOrderReleaseImage(order, targetImage)

		applyControlPlaneState(cluster,
			privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED,
			privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING)
		applyNodeSetState(cluster, "compute",
			privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED,
			privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING)

		partial := getPrivateCluster(ctx, cluster)
		Expect(partial.GetStatus().GetUpgradeHistory()[0].GetState()).
			To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING))
		active := partial.GetStatus().GetActiveUpgradeAttempt()
		Expect(active).NotTo(BeNil())
		gate := findUpgradeAdmissibleCondition(partial)
		Expect(gate.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		states := make(map[string]privatev1.ClusterUpgradeState)
		for _, nodeSet := range active.GetNodeSets() {
			states[nodeSet.GetNodeSetId()] = nodeSet.GetState()
		}
		Expect(states).To(Equal(map[string]privatev1.ClusterUpgradeState{
			"compute": privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED,
			"gpu":     privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING,
		}))

		applyNodeSetState(cluster, "gpu",
			privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED,
			privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)

		finished := getPrivateCluster(ctx, cluster)
		Expect(finished.GetStatus().GetActiveUpgradeAttempt()).To(BeNil())
		Expect(finished.GetStatus().GetUpgradeHistory()[0].GetState()).
			To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED))
		gate = findUpgradeAdmissibleCondition(finished)
		Expect(gate.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
		Expect(finished.GetStatus().GetNodeSets()["gpu"].GetObservedVersion()).To(Equal(targetSemver))
		Expect(finished.GetStatus().GetNodeSets()["compute"].GetObservedVersion()).To(Equal(targetSemver))
	})

	It("keeps the gate closed until both node pools finish in reverse order", func() {
		cluster := createCluster(twoNodeSets())
		order := waitForClusterOrder(cluster)
		openUpgradeAdmissibility(ctx, cluster)
		_, err := updateClusterVersion(ctx, clustersClient, cluster, targetVersionName, false, 0)
		Expect(err).NotTo(HaveOccurred())
		waitForOrderReleaseImage(order, targetImage)

		applyControlPlaneState(cluster,
			privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED,
			privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING)
		applyNodeSetState(cluster, "gpu",
			privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED,
			privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING)

		partial := getPrivateCluster(ctx, cluster)
		active := partial.GetStatus().GetActiveUpgradeAttempt()
		Expect(active).NotTo(BeNil())
		gate := findUpgradeAdmissibleCondition(partial)
		Expect(gate.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		states := make(map[string]privatev1.ClusterUpgradeState)
		for _, nodeSet := range active.GetNodeSets() {
			states[nodeSet.GetNodeSetId()] = nodeSet.GetState()
		}
		Expect(states).To(Equal(map[string]privatev1.ClusterUpgradeState{
			"compute": privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING,
			"gpu":     privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED,
		}))

		applyNodeSetState(cluster, "compute",
			privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED,
			privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)

		finished := getPrivateCluster(ctx, cluster)
		Expect(finished.GetStatus().GetActiveUpgradeAttempt()).To(BeNil())
		Expect(finished.GetStatus().GetUpgradeHistory()[0].GetState()).
			To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED))
		gate = findUpgradeAdmissibleCondition(finished)
		Expect(gate.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
		Expect(finished.GetStatus().GetNodeSets()["compute"].GetObservedVersion()).To(Equal(targetSemver))
		Expect(finished.GetStatus().GetNodeSets()["gpu"].GetObservedVersion()).To(Equal(targetSemver))
	})

	It("ignores stale feedback after a later attempt starts", func() {
		createSecondTargetVersion()
		cluster := createCluster(twoNodeSets())
		order := waitForClusterOrder(cluster)
		openUpgradeAdmissibility(ctx, cluster)
		_, err := updateClusterVersion(ctx, clustersClient, cluster, targetVersionName, false, 0)
		Expect(err).NotTo(HaveOccurred())
		waitForOrderReleaseImage(order, targetImage)
		applyControlPlaneState(cluster,
			privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED,
			privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING)
		applyNodeSetState(cluster, "compute",
			privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED,
			privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING)
		applyNodeSetState(cluster, "gpu",
			privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED,
			privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
		firstAttempt := getPrivateCluster(ctx, cluster)
		firstAttemptID := firstAttempt.GetStatus().GetUpgradeAttemptId()
		Expect(firstAttemptID).NotTo(BeEmpty())
		Expect(firstAttempt.GetStatus().GetActiveUpgradeAttempt()).To(BeNil())

		_, err = updateClusterVersion(ctx, clustersClient, cluster, secondTargetVersionName, false, 0)
		Expect(err).NotTo(HaveOccurred())
		secondAttempt := getPrivateCluster(ctx, cluster)
		secondAttemptID := secondAttempt.GetStatus().GetUpgradeAttemptId()
		Expect(secondAttemptID).NotTo(BeEmpty())
		Expect(secondAttemptID).NotTo(Equal(firstAttemptID))
		Expect(secondAttempt.GetStatus().GetActiveUpgradeAttempt()).NotTo(BeNil())

		stale := getPrivateCluster(ctx, cluster)
		stale.GetStatus().SetUpgradeAttemptId(firstAttemptID)
		active := stale.GetStatus().GetActiveUpgradeAttempt()
		active.GetControlPlane().SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
		active.GetControlPlane().SetStateTransitionTime(timestamppb.New(
			active.GetControlPlane().GetStateTransitionTime().AsTime().Add(time.Second)))
		feedback := privatev1.ClustersUpdateRequest_builder{
			Object: stale,
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
				"status.active_upgrade_attempt", "status.upgrade_attempt_id",
			}},
		}.Build()
		feedbackCtx, cancelFeedback := context.WithTimeout(ctx, 3*pollRequestTimeout)
		defer cancelFeedback()
		_, err = privateClusters.Update(feedbackCtx, feedback)
		Expect(err).NotTo(HaveOccurred())
		_, err = privateClusters.Signal(feedbackCtx, privatev1.ClustersSignalRequest_builder{Id: cluster.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())

		afterStale := getPrivateCluster(ctx, cluster)
		Expect(afterStale.GetStatus().GetUpgradeAttemptId()).To(Equal(secondAttemptID))
		Expect(afterStale.GetStatus().GetActiveUpgradeAttempt()).NotTo(BeNil())
		Expect(afterStale.GetStatus().GetActiveUpgradeAttempt().GetControlPlane().GetState()).
			To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
		for _, nodeSet := range afterStale.GetStatus().GetActiveUpgradeAttempt().GetNodeSets() {
			Expect(nodeSet.GetState()).To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING), nodeSet.GetNodeSetId())
		}

		stale.GetStatus().SetUpgradeAttemptId(secondAttemptID)
		_, err = privateClusters.Update(feedbackCtx, feedback)
		Expect(err).NotTo(HaveOccurred())
		_, err = privateClusters.Signal(feedbackCtx, privatev1.ClustersSignalRequest_builder{Id: cluster.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
		afterCurrent := getPrivateCluster(ctx, cluster)
		Expect(afterCurrent.GetStatus().GetUpgradeAttemptId()).To(Equal(secondAttemptID))
		Expect(afterCurrent.GetStatus().GetActiveUpgradeAttempt()).NotTo(BeNil())
		Expect(afterCurrent.GetStatus().GetActiveUpgradeAttempt().GetControlPlane().GetState()).
			To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED))
		for _, nodeSet := range afterCurrent.GetStatus().GetActiveUpgradeAttempt().GetNodeSets() {
			Expect(nodeSet.GetState()).To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING), nodeSet.GetNodeSetId())
		}
		Expect(afterCurrent.GetStatus().GetUpgradeHistory()).To(HaveLen(2))
		Expect(afterCurrent.GetStatus().GetUpgradeHistory()[0].GetAttemptId()).To(Equal(secondAttemptID))
		Expect(afterCurrent.GetStatus().GetUpgradeHistory()[0].GetState()).
			To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING))
		Expect(afterCurrent.GetStatus().GetUpgradeHistory()[1].GetAttemptId()).To(Equal(firstAttemptID))
		Expect(afterCurrent.GetStatus().GetUpgradeHistory()[1].GetState()).
			To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED))
		gate := findUpgradeAdmissibleCondition(afterCurrent)
		Expect(gate.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
	})

	It("allows a same-tenant user and rejects a cross-tenant user", func() {
		cluster := createCluster(twoNodeSets())
		openUpgradeAdmissibility(ctx, cluster)

		tenants := privatev1.NewTenantsClient(tool.InternalView().AdminConn())
		_, err := tenants.Create(ctx, privatev1.TenantsCreateRequest_builder{
			Object: privatev1.Tenant_builder{
				Metadata: privatev1.Metadata_builder{Name: "b"}.Build(),
			}.Build(),
		}.Build())
		if grpcstatus.Code(err) == codes.AlreadyExists {
			err = nil
		}
		Expect(err).NotTo(HaveOccurred())
		ensureTenantDefaultNetworkingFixture(ctx, "b", "")

		carolToken, err := tool.makeKubernetesTokenSource(ctx, "carol", "b")
		Expect(err).NotTo(HaveOccurred())
		carolConn, err := tool.makeGrpcConn(externalServiceAddr, carolToken)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(carolConn.Close)
		carolClient := publicv1.NewClustersClient(carolConn)

		carolCreated, err := carolClient.Create(ctx, publicv1.ClustersCreateRequest_builder{
			Object: publicv1.Cluster_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("upgrade-cluster-%s", uuid.New()[24:32]),
				}.Build(),
				Spec: publicv1.ClusterSpec_builder{
					Template: publicv1.ClusterTemplateReference_builder{Id: templateID}.Build(),
					NodeSets: twoNodeSets(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		carolCluster := carolCreated.GetObject()
		deferClusterDeletion(carolCluster.GetId(), carolConn)
		openUpgradeAdmissibility(ctx, carolCluster)
		_, err = updateClusterVersion(ctx, carolClient, carolCluster, targetVersionName, false, 0)
		Expect(err).NotTo(HaveOccurred())

		_, err = updateClusterVersion(ctx, carolClient, cluster, targetVersionName, false, 0)
		Expect(grpcstatus.Code(err)).To(Equal(codes.Unknown))
		Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring(cluster.GetId()))
		Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("not found"))

		_, err = updateClusterVersion(ctx, clustersClient, cluster, targetVersionName, false, 0)
		Expect(err).NotTo(HaveOccurred())

		stored := getPrivateCluster(ctx, cluster)
		Expect(stored.GetStatus().GetActiveUpgradeAttempt()).NotTo(BeNil())
		gate := findUpgradeAdmissibleCondition(stored)
		Expect(gate.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
	})
})
