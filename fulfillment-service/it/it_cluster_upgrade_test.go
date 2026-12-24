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
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/labels"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	"github.com/osac-project/osac/osac-operator/api/hypershift"
	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("Cluster upgrade", Label("area:caas"), func() {
	const pollRequestTimeout = 5 * time.Second

	var (
		ctx                  context.Context
		bmitName             string
		bmitID               string
		clustersClient       publicv1.ClustersClient
		privateClusters      privatev1.ClustersClient
		clusterVersions      privatev1.ClusterVersionsClient
		templatesClient      privatev1.ClusterTemplatesClient
		templateID           string
		targetVersionName    string
		targetSemver         string
		targetImage          string
		defaultImage         string
		defaultVersionName   string
		defaultVersionSemver string
		network              resourceNetworkFixture
	)

	BeforeEach(func() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 15*time.Minute)
		DeferCleanup(cancel)
		// Pin explicit ready networking so upgrade Creates survive tenant
		// default readiness flipping to False between setup and Create
		// (OSAC-7261 / same pattern as OSAC-7224 Version suite).
		network = createNetworkFixture(ctx, usersGroup, "")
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
		deferResourceFixtureDeletion(func(ctx context.Context) error {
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
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_, err := templatesClient.Delete(cleanupCtx, privatev1.ClusterTemplatesDeleteRequest_builder{Id: templateID}.Build())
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
		diskImage := createDiskImageFixture(ctx, "shared", resourceFixtureName())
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
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_, err := clusterVersions.Delete(cleanupCtx, privatev1.ClusterVersionsDeleteRequest_builder{
				Id: targetVersion.GetObject().GetId(),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
		})

	})

	createClusterAtVersion := func(nodeSets map[string]*publicv1.ClusterNodeSet,
		version *publicv1.ClusterVersionReference) *publicv1.Cluster {
		created, err := clustersClient.Create(ctx, publicv1.ClustersCreateRequest_builder{
			Object: publicv1.Cluster_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("upgrade-cluster-%s", uuid.New()[24:32]),
				}.Build(),
				Spec: publicv1.ClusterSpec_builder{
					Template:          publicv1.ClusterTemplateReference_builder{Id: templateID, Tenant: "shared"}.Build(),
					NetworkAttachment: network.clusterAttachment(),
					NodeSets:          nodeSets,
					Version:           version,
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		cluster := created.GetObject()
		Expect(cluster.GetSpec().GetNetworkAttachment().GetSubnet().GetId()).To(Equal(network.subnetID))
		deferClusterDeletion(cluster.GetId(), tool.ExternalView().UserConn())
		return cluster
	}

	createCluster := func(nodeSets map[string]*publicv1.ClusterNodeSet) *publicv1.Cluster {
		return createClusterAtVersion(nodeSets, nil)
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

	getPrivateCluster := func(ctx context.Context, cluster *publicv1.Cluster) (*privatev1.Cluster, error) {
		getCtx, cancel := context.WithTimeout(ctx, pollRequestTimeout)
		defer cancel()
		response, err := privateClusters.Get(getCtx, privatev1.ClustersGetRequest_builder{Id: cluster.GetId()}.Build())
		if err != nil {
			return nil, err
		}
		return response.GetObject(), nil
	}

	mustGetPrivateCluster := func(ctx context.Context, cluster *publicv1.Cluster) *privatev1.Cluster {
		object, err := getPrivateCluster(ctx, cluster)
		Expect(err).NotTo(HaveOccurred())
		return object
	}

	reportUpgradeReadiness := func(ctx context.Context, cluster *publicv1.Cluster,
		state privatev1.ClusterState, version string) *privatev1.Cluster {
		current := mustGetPrivateCluster(ctx, cluster)
		if current.GetStatus().GetStateTransitionTime() == nil ||
			current.GetStatus().GetState() != state {
			current.GetStatus().SetStateTransitionTime(timestamppb.New(time.Now().Add(time.Second)))
		}
		current.GetStatus().SetState(state)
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
		current.GetStatus().SetObservedVersion(version)
		for name, status := range current.GetStatus().GetNodeSets() {
			status.SetObservedVersion(version)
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

	openUpgradeAdmissibility := func(ctx context.Context, cluster *publicv1.Cluster) *privatev1.Cluster {
		return reportUpgradeReadiness(ctx, cluster, privatev1.ClusterState_CLUSTER_STATE_PROGRESSING, defaultVersionSemver)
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

	findUpgradeAdmissibleCondition := func(object *privatev1.Cluster) *privatev1.ClusterCondition {
		for _, condition := range object.GetStatus().GetConditions() {
			if condition.GetType() == privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_UPGRADE_ADMISSIBLE {
				return condition
			}
		}
		return nil
	}

	It("edits a cluster version reference atomically through the CLI", Label("cli"), func() {
		home, err := tool.NewCLIHomeDir()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(os.RemoveAll(home)).To(Succeed()) })
		_, stderr, code := tool.LoginCLI(ctx, home, userUsername, usersPassword)
		Expect(code).To(Equal(0), stderr)

		editor := filepath.Join(home, "editor.py")
		editorScript := "#!/usr/bin/env python3\n" +
			"import json, os, sys\n" +
			"with open(sys.argv[1], encoding='utf-8') as f:\n" +
			"    cluster = json.load(f)\n" +
			"mode = os.environ['OSAC_EDIT_MODE']\n" +
			"if mode == 'version':\n" +
			"    cluster['spec']['version'] = {'name': os.environ['OSAC_EDIT_VERSION'], 'shared': True}\n" +
			"elif mode == 'label':\n" +
			"    cluster.setdefault('metadata', {}).setdefault('labels', {})['it-edit-mask'] = 'changed'\n" +
			"else:\n" +
			"    raise SystemExit('unknown edit mode')\n" +
			"with open(sys.argv[1], 'w', encoding='utf-8') as f:\n" +
			"    json.dump(cluster, f)\n"
		Expect(os.WriteFile(editor, []byte(editorScript), 0700)).To(Succeed())

		cluster := createCluster(twoNodeSets())
		_ = waitForClusterOrder(cluster)
		openUpgradeAdmissibility(ctx, cluster)

		_, stderr, code = tool.RunCLIWithEnv(ctx, home,
			[]string{"EDITOR=" + editor, "OSAC_EDIT_MODE=version", "OSAC_EDIT_VERSION=" + targetVersionName},
			"edit", "-o", "json", "cluster", cluster.GetId())
		Expect(code).To(Equal(0), stderr)
		updated, err := clustersClient.Get(ctx, publicv1.ClustersGetRequest_builder{Id: cluster.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(updated.GetObject().GetSpec().GetVersion().GetName()).To(Equal(targetVersionName))

		_, stderr, code = tool.RunCLIWithEnv(ctx, home,
			[]string{"EDITOR=" + editor, "OSAC_EDIT_MODE=label"},
			"edit", "-o", "json", "cluster", cluster.GetId())
		Expect(code).To(Equal(0), stderr)
		updated, err = clustersClient.Get(ctx, publicv1.ClustersGetRequest_builder{Id: cluster.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(updated.GetObject().GetMetadata().GetLabels()).To(HaveKeyWithValue("it-edit-mask", "changed"))
		Expect(updated.GetObject().GetSpec().GetVersion().GetName()).To(Equal(targetVersionName))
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

		stored := mustGetPrivateCluster(ctx, cluster)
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

	It("uses current Hub payload evidence to reject an alias or release lagging workers", func() {
		payload := "registry.example.test/ocp/release@sha256:" + strings.Repeat("a", 64)
		semver := nextCVVersion()
		diskImage := createDiskImageFixture(ctx, "shared", resourceFixtureName())
		addVersion := func(version string) string {
			GinkgoHelper()
			name := resourceFixtureName()
			reply, err := clusterVersions.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
				Object: privatev1.ClusterVersion_builder{
					Metadata: privatev1.Metadata_builder{Name: name, Tenant: "shared"}.Build(),
					Spec: privatev1.ClusterVersionSpec_builder{
						Version: version, Image: payload,
						DiskImage: privatev1.DiskImageReference_builder{Id: diskImage.GetId(), Tenant: "shared"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			deferResourceFixtureDeletion(func(ctx context.Context) error {
				_, err := clusterVersions.Delete(ctx, privatev1.ClusterVersionsDeleteRequest_builder{
					Id: reply.GetObject().GetId(),
				}.Build())
				return err
			}, nil)
			return name
		}
		source, target := addVersion(semver+"-rhcos"), addVersion(semver)
		cluster := createClusterAtVersion(twoNodeSets(),
			publicv1.ClusterVersionReference_builder{Name: source, Shared: true}.Build())
		order := waitForClusterOrder(cluster)
		kube := tool.KubeClient()
		workerNamespace := resourceFixtureName()
		controlPlaneName := "cluster"
		controlPlaneNamespace := workerNamespace + "-" + controlPlaneName
		for _, namespace := range []string{workerNamespace, controlPlaneNamespace} {
			object := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}
			Expect(kube.Create(ctx, object)).To(Succeed())
			DeferCleanup(func(ctx SpecContext) { Expect(kube.Delete(ctx, object)).To(Succeed()) })
		}
		order.SetClusterReferenceNamespace(workerNamespace)
		order.SetClusterReferenceHostedClusterName(controlPlaneName)
		Expect(kube.Status().Update(ctx, order)).To(Succeed())

		// The service-only phase omits the operator. Install the same namespaced
		// bindings it would create using the roles that the Hub chart installed.
		bind := func(namespace, role, resource, verb string) {
			GinkgoHelper()
			binding := &rbacv1.RoleBinding{
				ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "hub-upgrade-" + role},
				Subjects: []rbacv1.Subject{{
					Kind: "ServiceAccount", Name: "hub-access", Namespace: order.Namespace,
				}},
				RoleRef: rbacv1.RoleRef{
					APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: order.Namespace + "-hub-upgrade-" + role,
				},
			}
			Expect(kube.Create(ctx, binding)).To(Succeed())
			for _, scope := range []string{namespace, order.Namespace, ""} {
				review := &authorizationv1.SubjectAccessReview{
					Spec: authorizationv1.SubjectAccessReviewSpec{
						User: "system:serviceaccount:" + order.Namespace + ":hub-access",
						ResourceAttributes: &authorizationv1.ResourceAttributes{
							Namespace: scope, Group: "hypershift.openshift.io", Resource: resource, Verb: verb,
						},
					},
				}
				Eventually(func(g Gomega) {
					copy := review.DeepCopy()
					g.Expect(kube.Create(ctx, copy)).To(Succeed())
					g.Expect(copy.Status.Allowed).To(Equal(scope == namespace))
				}, pollRequestTimeout, 200*time.Millisecond).Should(Succeed())
			}
		}
		bind(workerNamespace, "node-pools", "nodepools", "list")
		bind(controlPlaneNamespace, "control-plane", "hostedcontrolplanes", "get")

		newResource := func(kind, namespace, name string, spec map[string]any) *unstructured.Unstructured {
			object := &unstructured.Unstructured{Object: map[string]any{"spec": spec}}
			object.SetAPIVersion("hypershift.openshift.io/v1beta1")
			object.SetKind(kind)
			object.SetNamespace(namespace)
			object.SetName(name)
			object.SetLabels(map[string]string{hypershift.ClusterOrderNameLabel: order.Name})
			return object
		}
		conditions := func(object *unstructured.Unstructured, statuses map[string]string) []any {
			result := make([]any, 0, len(statuses))
			for kind, status := range statuses {
				result = append(result, map[string]any{
					"type": kind, "status": status, "observedGeneration": object.GetGeneration(), "reason": "AsExpected",
				})
			}
			return result
		}
		setStatus := func(resource *unstructured.Unstructured, status map[string]any) {
			GinkgoHelper()
			Expect(unstructured.SetNestedMap(resource.Object, status, "status")).To(Succeed())
			Expect(kube.Status().Update(ctx, resource)).To(Succeed())
		}
		hosted := newResource("HostedCluster", workerNamespace, controlPlaneName,
			map[string]any{"release": map[string]any{"image": payload}})
		Expect(kube.Create(ctx, hosted)).To(Succeed())
		setStatus(hosted, map[string]any{"conditions": conditions(hosted, map[string]string{
			"Available": "True", "Degraded": "False", "ClusterVersionSucceeding": "True", "ClusterVersionProgressing": "False",
		})})

		control := newResource("HostedControlPlane", controlPlaneNamespace, controlPlaneName,
			map[string]any{"releaseImage": payload})
		control.SetAnnotations(map[string]string{"hypershift.openshift.io/cluster": workerNamespace + "/" + controlPlaneName})
		Expect(kube.Create(ctx, control)).To(Succeed())
		history := map[string]any{
			"observedGeneration": control.GetGeneration(),
			"desired":            map[string]any{"version": semver, "image": payload},
			"history":            []any{map[string]any{"version": semver, "image": payload, "state": "Completed"}},
		}
		setStatus(control, map[string]any{"controlPlaneVersion": history, "versionStatus": history})

		poolStatus := func(pool *unstructured.Unstructured, version string) {
			GinkgoHelper()
			setStatus(pool, map[string]any{
				"version": version, "replicas": int64(1),
				"conditions": conditions(pool, map[string]string{
					"UpdatingVersion": "False", "UpdatingConfig": "False",
					"ValidReleaseImage": "True", "AllMachinesReady": "True", "Ready": "True",
				}),
			})
		}
		pools := make(map[string]*unstructured.Unstructured)
		for _, name := range []string{"compute", "gpu"} {
			pool := newResource("NodePool", workerNamespace, name, map[string]any{
				"clusterName": controlPlaneName, "release": map[string]any{"image": payload},
			})
			pool.SetLabels(map[string]string{hypershift.ClusterOrderNameLabel: order.Name, hypershift.NodeSetLabel: name})
			Expect(kube.Create(ctx, pool)).To(Succeed())
			poolStatus(pool, semver)
			pools[name] = pool
		}
		publishAppliedReleases := func(computeDigest string) {
			GinkgoHelper()
			Eventually(func(g Gomega) {
				observed := &osacv1alpha1.ClusterOrder{}
				g.Expect(kube.Get(ctx, crclient.ObjectKeyFromObject(order), observed)).To(Succeed())
				observed.Status.NodeRequests = nil
				for _, name := range []string{"compute", "gpu"} {
					pool := pools[name]
					digest := hypershift.ReleaseDigest(payload)
					if name == "compute" {
						digest = computeDigest
					}
					observed.Status.NodeRequests = append(observed.Status.NodeRequests, osacv1alpha1.NodeRequestStatus{
						NodeSet: name, NumberOfNodes: 1,
						BareMetal: &osacv1alpha1.BareMetalNodeSpec{InstanceType: bmitName},
						AppliedRelease: &osacv1alpha1.NodePoolReleaseObservation{
							NodePoolUID: string(pool.GetUID()), ResourceVersion: pool.GetResourceVersion(), Digest: digest,
						},
					})
				}
				g.Expect(kube.Status().Update(ctx, observed)).To(Succeed())
			}, pollRequestTimeout, 200*time.Millisecond).Should(Succeed())
		}
		publishAppliedReleases(hypershift.ReleaseDigest(payload))

		ready := reportUpgradeReadiness(ctx, cluster, privatev1.ClusterState_CLUSTER_STATE_READY, semver)
		_, err := updateClusterVersion(ctx, clustersClient, cluster, target, false, 0)
		Expect(grpcstatus.Code(err)).To(Equal(codes.FailedPrecondition), err)
		Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("already running the target release"))
		unchanged := mustGetPrivateCluster(ctx, cluster)
		Expect(unchanged.GetSpec().GetVersion().GetId()).To(Equal(ready.GetSpec().GetVersion().GetId()))
		Expect(unchanged.GetStatus().GetVersionTransitionTime()).To(BeNil())
		Expect(unchanged.GetStatus().GetUpgradeAttemptId()).To(BeEmpty())
		Expect(unchanged.GetStatus().GetUpgradeHistory()).To(BeEmpty())

		// A digest-only change can leave spec and status.version matching the
		// target even though HyperShift has kept the previous worker payload.
		publishAppliedReleases("@sha256:" + strings.Repeat("b", 64))

		_, err = updateClusterVersion(ctx, clustersClient, cluster, target, false, 0)
		Expect(err).NotTo(HaveOccurred())
		accepted := mustGetPrivateCluster(ctx, cluster).GetStatus()
		Expect(accepted.GetUpgradeAttemptId()).NotTo(BeEmpty())
		Expect(accepted.GetActiveUpgradeAttempt().GetControlPlane().GetState()).
			To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED))
		Expect(accepted.GetActiveUpgradeAttempt().GetNodeSetsScheduledTime()).NotTo(BeNil())
		waitForNodeSetImages(order, payload, "compute", "gpu")
		Eventually(func(g Gomega) {
			projected := &osacv1alpha1.ClusterOrder{}
			pollCtx, cancel := context.WithTimeout(ctx, pollRequestTimeout)
			defer cancel()
			g.Expect(kube.Get(pollCtx, crclient.ObjectKeyFromObject(order), projected)).To(Succeed())
			g.Expect(projected.Annotations[osacv1alpha1.UpgradeAttemptIDAnnotation]).To(Equal(accepted.GetUpgradeAttemptId()))
		}, time.Minute, time.Second).Should(Succeed())
		poolStatus(pools["compute"], semver)
		publishAppliedReleases(hypershift.ReleaseDigest(payload))

		succeeded := privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED
		applyNodeSetState(cluster, "compute", succeeded, privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING)
		applyNodeSetState(cluster, "gpu", succeeded, succeeded)
		finished := mustGetPrivateCluster(ctx, cluster).GetStatus()
		Expect(finished.GetActiveUpgradeAttempt()).To(BeNil())
		Expect(finished.GetUpgradeHistory()[0].GetAttemptId()).To(Equal(accepted.GetUpgradeAttemptId()))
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

		stored := mustGetPrivateCluster(ctx, cluster)
		Expect(stored.GetStatus().GetNodeSets()).To(HaveKey("gpu"))
		gate := findUpgradeAdmissibleCondition(stored)
		Expect(gate).NotTo(BeNil())
		Expect(gate.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		active := stored.GetStatus().GetActiveUpgradeAttempt()
		Expect(active).NotTo(BeNil())
		Expect(active.GetNodeSets()).To(HaveLen(1))

		applyNodeSetState(cluster, "compute",
			privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED,
			privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)

		observed := mustGetPrivateCluster(ctx, cluster)
		Expect(observed.GetStatus().GetNodeSets()).To(HaveKey("gpu"))
		gate = findUpgradeAdmissibleCondition(observed)
		Expect(gate).NotTo(BeNil())
		Expect(gate.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		delete(observed.GetStatus().GetNodeSets(), "gpu")
		observed.GetStatus().GetNodeSets()["compute"].SetObservedVersion(targetSemver)
		observeCtx, cancelObserve := context.WithTimeout(ctx, 30*time.Second)
		defer cancelObserve()
		_, err = privateClusters.Update(observeCtx, privatev1.ClustersUpdateRequest_builder{
			Object:     observed,
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.node_sets"}},
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		_, err = privateClusters.Signal(observeCtx, privatev1.ClustersSignalRequest_builder{Id: cluster.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())

		Eventually(func(g Gomega) {
			finished, err := getPrivateCluster(ctx, cluster)
			g.Expect(err).NotTo(HaveOccurred())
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
		stored := mustGetPrivateCluster(ctx, cluster)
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
			object, err := getPrivateCluster(ctx, cluster)
			g.Expect(err).NotTo(HaveOccurred())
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
		stored := mustGetPrivateCluster(ctx, cluster)
		active := stored.GetStatus().GetActiveUpgradeAttempt()
		Expect(active.GetControlPlane().GetState()).To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
		Expect(active.GetNodeSetsScheduledTime()).To(BeNil())
		for _, name := range []string{"compute", "gpu"} {
			Expect(stored.GetStatus().GetNodeSets()[name].GetVersion().GetName()).To(Equal(defaultVersionName), name)
		}
	})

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

		partial := mustGetPrivateCluster(ctx, cluster)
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

		finished := mustGetPrivateCluster(ctx, cluster)
		Expect(finished.GetStatus().GetActiveUpgradeAttempt()).To(BeNil())
		Expect(finished.GetStatus().GetUpgradeHistory()[0].GetState()).
			To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED))
		gate = findUpgradeAdmissibleCondition(finished)
		Expect(gate.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
		Expect(finished.GetStatus().GetNodeSets()["gpu"].GetObservedVersion()).To(Equal(targetSemver))
		Expect(finished.GetStatus().GetNodeSets()["compute"].GetObservedVersion()).To(Equal(targetSemver))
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

		stored := mustGetPrivateCluster(ctx, cluster)
		Expect(stored.GetStatus().GetActiveUpgradeAttempt()).NotTo(BeNil())
		gate := findUpgradeAdmissibleCondition(stored)
		Expect(gate.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
	})
})
