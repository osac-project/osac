/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/osac-project/osac/osac-operator/api/hypershift"
	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/labels"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/scheme"
	"github.com/osac-project/osac/fulfillment-service/internal/references"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// publicClustersOutMapper creates the private to public cluster mapper used by ad-hoc public
// cluster server constructions in these tests.
func publicClustersOutMapper() *GenericMapper[*privatev1.Cluster, *publicv1.Cluster] {
	GinkgoHelper()
	mapper, err := NewGenericMapper[*privatev1.Cluster, *publicv1.Cluster]().
		SetLogger(logger).
		SetStrict(false).
		Build()
	Expect(err).ToNot(HaveOccurred())
	return mapper
}

func seedClusterVersion(ctx context.Context, cv *privatev1.ClusterVersion) {
	GinkgoHelper()
	cv = proto.Clone(cv).(*privatev1.ClusterVersion)
	if refKey(cv.GetSpec().GetDiskImage()) == "" {
		cv.GetSpec().SetDiskImage(privatev1.DiskImageReference_builder{Id: "test-disk-image-id"}.Build())
	}
	seedClusterVersionObject(ctx, cv)
}

func seedClusterVersionWithoutDiskImage(ctx context.Context, cv *privatev1.ClusterVersion) {
	GinkgoHelper()
	cv = proto.Clone(cv).(*privatev1.ClusterVersion)
	cv.GetSpec().SetDiskImage(nil)
	seedClusterVersionObject(ctx, cv)
}

func seedClusterVersionObject(ctx context.Context, cv *privatev1.ClusterVersion) {
	GinkgoHelper()
	cvDao, err := dao.NewGenericDAO[*privatev1.ClusterVersion]().
		SetLogger(logger).
		SetTenancyLogic(tenancy).
		Build()
	Expect(err).ToNot(HaveOccurred())
	_, err = cvDao.Create().SetObject(cv).Do(ctx)
	Expect(err).ToNot(HaveOccurred())
}

func seedClusterObservedVersion(ctx context.Context, cluster *privatev1.Cluster, version string) *privatev1.Cluster {
	GinkgoHelper()
	clustersDao, err := dao.NewGenericDAO[*privatev1.Cluster]().
		SetLogger(logger).
		SetTenancyLogic(tenancy).
		Build()
	Expect(err).ToNot(HaveOccurred())
	stored := proto.Clone(cluster).(*privatev1.Cluster)
	stored.GetStatus().SetObservedVersion(version)
	_, err = clustersDao.Update().SetObject(stored).Do(ctx)
	Expect(err).ToNot(HaveOccurred())
	return stored
}

func openClusterUpgradeGate(ctx context.Context, clustersServer privatev1.ClustersServer,
	cluster *privatev1.Cluster) *privatev1.Cluster {
	GinkgoHelper()
	candidate := proto.Clone(cluster).(*privatev1.Cluster)
	controlPlane := candidate.GetStatus().GetObservedVersion()
	Expect(controlPlane).NotTo(BeEmpty())
	candidate.GetStatus().SetState(privatev1.ClusterState_CLUSTER_STATE_READY)
	candidate.GetStatus().SetStateTransitionTime(timestamppb.New(time.Now().Add(time.Second)))
	conditions := make([]*privatev1.ClusterCondition, 0, len(candidate.GetStatus().GetConditions())+2)
	for _, condition := range candidate.GetStatus().GetConditions() {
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
	candidate.GetStatus().SetConditions(conditions)
	for name, status := range candidate.GetStatus().GetNodeSets() {
		if status.GetObservedVersion() == "" {
			status.SetObservedVersion(controlPlane)
		}
		if nodeSet := candidate.GetSpec().GetNodeSets()[name]; nodeSet != nil {
			status.SetSize(nodeSet.GetSize())
		}
	}
	response, err := clustersServer.Update(ctx, privatev1.ClustersUpdateRequest_builder{
		Object: candidate,
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
			"status.state", "status.state_transition_time", "status.conditions",
			"status.observed_version", "status.node_sets",
		}},
	}.Build())
	Expect(err).ToNot(HaveOccurred())
	return response.GetObject()
}

func seedAddOnOperator(ctx context.Context, id, name string, published bool) {
	GinkgoHelper()
	seedAddOnOperatorObject(ctx, newTestAddOnOperator(id, name, published))
}

func newTestAddOnOperator(id, name string, published bool) *privatev1.AddOnOperator {
	return privatev1.AddOnOperator_builder{
		Id: id,
		Metadata: privatev1.Metadata_builder{
			Name:   name,
			Tenant: auth.SharedTenant,
		}.Build(),
		Title:     name,
		Published: proto.Bool(published),
	}.Build()
}

func seedAddOnOperatorObject(ctx context.Context, object *privatev1.AddOnOperator) {
	GinkgoHelper()
	operatorDao, err := dao.NewGenericDAO[*privatev1.AddOnOperator]().
		SetLogger(logger).
		SetTenancyLogic(tenancy).
		Build()
	Expect(err).ToNot(HaveOccurred())
	_, err = operatorDao.Create().SetObject(object).Do(ctx)
	Expect(err).ToNot(HaveOccurred())
}

// seedSingleIngressSubnet creates a READY Subnet on the tenant default
// VirtualNetwork whose load-balancer VIP range has exactly one eligible guest
// ingress address, 10.0.20.14: the range's other address, 10.0.20.15, is the
// Subnet broadcast address.
func seedSingleIngressSubnet(ctx context.Context, id string) {
	GinkgoHelper()
	subnetsDao, err := dao.NewGenericDAO[*privatev1.Subnet]().
		SetLogger(logger).
		SetTenancyLogic(tenancy).
		Build()
	Expect(err).ToNot(HaveOccurred())
	_, err = subnetsDao.Create().SetObject(privatev1.Subnet_builder{
		Id: id,
		Metadata: privatev1.Metadata_builder{
			Name:   id,
			Tenant: testTenant,
		}.Build(),
		Spec: privatev1.SubnetSpec_builder{
			VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "test-vnet"}.Build(),
			Ipv4Cidr:       proto.String("10.0.20.0/28"),
		}.Build(),
		Status: privatev1.SubnetStatus_builder{
			State: privatev1.SubnetState_SUBNET_STATE_READY,
			Hub:   "network-hub-a",
			Ipam: privatev1.SubnetIPAM_builder{
				GatewayIpv4:       "10.0.20.1",
				OverlayIpv4Cidrs:  []string{"10.0.20.0/29"},
				PhysicalIpv4Cidrs: []string{"10.0.20.8/30"},
				LbVipIpv4Cidrs:    []string{"10.0.20.14/31"},
			}.Build(),
		}.Build(),
	}.Build()).Do(ctx)
	Expect(err).ToNot(HaveOccurred())
}

type clusterCreator interface {
	Create(context.Context, *privatev1.ClustersCreateRequest) (*privatev1.ClustersCreateResponse, error)
}

func createClusterWithAddOnOperators(ctx context.Context, server clusterCreator,
	operators []*privatev1.AddOnOperatorReference) (*privatev1.Cluster, error) {
	response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
		Object: privatev1.Cluster_builder{
			Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.New()[24:32])}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				Template:       privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
				AddOnOperators: privatev1.AddOnOperatorReferenceList_builder{Items: operators}.Build(),
			}.Build(),
		}.Build(),
	}.Build())
	if err != nil {
		return nil, err
	}
	return response.GetObject(), nil
}

func expectAddOnOperatorFieldViolation(err error, field string) {
	GinkgoHelper()
	status, ok := grpcstatus.FromError(err)
	Expect(ok).To(BeTrue())
	Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
	for _, detail := range status.Details() {
		badRequest, ok := detail.(*errdetails.BadRequest)
		if !ok {
			continue
		}
		for _, violation := range badRequest.GetFieldViolations() {
			if violation.GetField() == field {
				return
			}
		}
	}
	Fail(fmt.Sprintf("expected a field violation for %q, got %q", field, status.Message()))
}

func expectAddOnOperatorIDs[R interface{ GetId() string }](operators []R, wantIDs []string) {
	GinkgoHelper()
	ids := make([]string, 0, len(operators))
	for _, operator := range operators {
		ids = append(ids, operator.GetId())
	}
	Expect(ids).To(ConsistOf(wantIDs))
}

func seedCaaSTestBareMetalInstanceType(
	ctx context.Context, id, name, tenant string, ports []*privatev1.BareMetalNetworkPortSpec,
) {
	GinkgoHelper()
	bmitDao, err := dao.NewGenericDAO[*privatev1.BareMetalInstanceType]().
		SetLogger(logger).
		SetTenancyLogic(tenancy).
		Build()
	Expect(err).ToNot(HaveOccurred())
	_, err = bmitDao.Create().SetObject(privatev1.BareMetalInstanceType_builder{
		Id: id,
		Metadata: privatev1.Metadata_builder{
			Name:   name,
			Tenant: tenant,
		}.Build(),
		Spec: privatev1.BareMetalInstanceTypeSpec_builder{
			Hardware: privatev1.BareMetalHardwareSpec_builder{NetworkPorts: ports}.Build(),
		}.Build(),
	}.Build()).Do(ctx)
	Expect(err).ToNot(HaveOccurred())
}

func newCaaSNodeSetCreateRequest(
	name string,
	nodeSets map[string]*privatev1.ClusterNodeSet,
	attachment *privatev1.ClusterNetworkAttachment,
) *privatev1.ClustersCreateRequest {
	return privatev1.ClustersCreateRequest_builder{
		Object: privatev1.Cluster_builder{
			Metadata: privatev1.Metadata_builder{Name: name}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				Template:          privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
				NodeSets:          nodeSets,
				NetworkAttachment: attachment,
			}.Build(),
			Status: privatev1.ClusterStatus_builder{Hub: "my-hub-id"}.Build(),
		}.Build(),
	}.Build()
}

// clusterCreationFixture supplies explicit Cluster NodeSets for tests of unrelated
// fields that previously depended on template-supplied hardware. It also runs the
// reference interceptor for NodeSets, as a gRPC request would before reaching the handler.
type clusterCreationFixture struct{ *PrivateClustersServer }

func (s *clusterCreationFixture) Create(ctx context.Context, request *privatev1.ClustersCreateRequest) (*privatev1.ClustersCreateResponse, error) {
	request = proto.Clone(request).(*privatev1.ClustersCreateRequest)
	if spec := request.GetObject().GetSpec(); spec != nil && spec.GetTemplate() != nil &&
		spec.GetNodeSets() == nil && spec.GetTemplate().GetId() != "no-bmit-template-id" {
		spec = request.GetObject().GetSpec()
		nodeSets := map[string]*privatev1.ClusterNodeSet{
			"compute": privatev1.ClusterNodeSet_builder{
				Size: proto.Int32(3), BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-bmit-id", Shared: true}.Build()}.Build(),
			}.Build(),
		}
		if spec.GetTemplate().GetId() == "my-template-id" || spec.GetTemplate().GetName() == "my-template-name" {
			nodeSets["gpu"] = privatev1.ClusterNodeSet_builder{
				Size: proto.Int32(1), BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-gpu-bmit-id", Shared: true}.Build()}.Build(),
			}.Build()
		}
		spec.SetNodeSets(nodeSets)
	}
	if err := s.resolveNodeSetReferences(ctx, request.GetObject().GetSpec().GetNodeSets()); err != nil {
		return nil, err
	}
	return s.PrivateClustersServer.Create(ctx, request)
}

func (s *clusterCreationFixture) Update(ctx context.Context, request *privatev1.ClustersUpdateRequest) (*privatev1.ClustersUpdateResponse, error) {
	request = proto.Clone(request).(*privatev1.ClustersUpdateRequest)
	if err := s.resolveNodeSetReferences(ctx, request.GetObject().GetSpec().GetNodeSets()); err != nil {
		return nil, err
	}
	return s.PrivateClustersServer.Update(ctx, request)
}

func (s *clusterCreationFixture) resolveNodeSetReferences(ctx context.Context, nodeSets map[string]*privatev1.ClusterNodeSet) error {
	request := privatev1.ClustersCreateRequest_builder{
		Object: privatev1.Cluster_builder{
			Spec: privatev1.ClusterSpec_builder{NodeSets: nodeSets}.Build(),
		}.Build(),
	}.Build()
	return resolveClusterNodeSetReferencesForTest(ctx, request, privatev1.Clusters_Create_FullMethodName)
}

// resolveClusterNodeSetReferencesForTest runs the real interceptor on a request
// containing only NodeSets. Other references remain under their existing handler
// tests, and Catalog Item defaults are applied later by the handler.
func resolveClusterNodeSetReferencesForTest(ctx context.Context, request proto.Message, method string) error {
	validator, err := references.NewReferenceValidator().SetLogger(logger).Build()
	if err != nil {
		return err
	}
	bmitDao, err := dao.NewGenericDAO[*privatev1.BareMetalInstanceType]().
		SetLogger(logger).SetTenancyLogic(tenancy).Build()
	if err != nil {
		return err
	}
	references.RegisterDAOLookup(validator, "osac.private.v1.BareMetalInstanceTypeReference", bmitDao)
	references.RegisterDAOLookup(validator, "osac.public.v1.BareMetalInstanceTypeReference", bmitDao)
	instanceTypesDao, err := dao.NewGenericDAO[*privatev1.InstanceType]().
		SetLogger(logger).SetTenancyLogic(tenancy).Build()
	if err != nil {
		return err
	}
	references.RegisterDAOLookup(validator, "osac.private.v1.InstanceTypeReference", instanceTypesDao)
	references.RegisterDAOLookup(validator, "osac.public.v1.InstanceTypeReference", instanceTypesDao)
	clusterVersionsDao, err := dao.NewGenericDAO[*privatev1.ClusterVersion]().
		SetLogger(logger).SetTenancyLogic(tenancy).Build()
	if err != nil {
		return err
	}
	references.RegisterDAOLookup(validator, "osac.private.v1.ClusterVersionReference", clusterVersionsDao)
	references.RegisterDAOLookup(validator, "osac.public.v1.ClusterVersionReference", clusterVersionsDao)
	_, err = validator.UnaryServer(ctx, request,
		&grpc.UnaryServerInfo{FullMethod: method},
		func(context.Context, any) (any, error) { return nil, nil })
	return err
}

var _ = Describe("Private clusters server", func() {
	Describe("node-set validation", func() {
		It("rejects a cluster without an effective node-set map", func() {
			cluster := privatev1.Cluster_builder{Spec: privatev1.ClusterSpec_builder{}.Build()}.Build()
			err := (&PrivateClustersServer{}).resolveClusterNodeSets(ctx, cluster)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(err).To(MatchError(ContainSubstring("at least one node set")))
		})

		It("validates the resolved node-set map", func() {
			size := int32(2)
			valid := map[string]*privatev1.ClusterNodeSet{
				"workers": privatev1.ClusterNodeSet_builder{
					Size:      &size,
					BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "worker"}.Build()}.Build(),
				}.Build(),
			}
			Expect(validateClusterNodeSetMap(valid)).To(Succeed())
			Expect(validateClusterNodeSetMap(map[string]*privatev1.ClusterNodeSet{
				"workers": privatev1.ClusterNodeSet_builder{Size: &size}.Build(),
			})).To(MatchError("worker configuration for node set 'workers' is required"))
			Expect(validateClusterNodeSetMap(map[string]*privatev1.ClusterNodeSet{
				"workers": nil,
			})).To(MatchError("node set 'workers' must not be null"))

			zero := int32(0)
			Expect(validateClusterNodeSetMap(map[string]*privatev1.ClusterNodeSet{
				"workers": privatev1.ClusterNodeSet_builder{Size: &zero}.Build(),
			})).To(MatchError("size for node set 'workers' should be greater than zero, but it is 0"))
		})

		DescribeTable("accepts valid DNS label node-set names",
			func(name string) {
				size := int32(2)
				Expect(validateClusterNodeSetMap(map[string]*privatev1.ClusterNodeSet{
					name: privatev1.ClusterNodeSet_builder{
						Size:      &size,
						BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "worker"}.Build()}.Build(),
					}.Build(),
				})).To(Succeed())
			},
			Entry("simple name", "workers"),
			Entry("hyphenated name", "my-workers"),
			Entry("single character", "a"),
			Entry("name with digits", "worker1"),
		)

		DescribeTable("rejects invalid node-set names",
			func(name string) {
				size := int32(2)
				Expect(validateClusterNodeSetMap(map[string]*privatev1.ClusterNodeSet{
					name: privatev1.ClusterNodeSet_builder{
						Size:      &size,
						BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "worker"}.Build()}.Build(),
					}.Build(),
				})).To(MatchError(ContainSubstring("node set name '" + name + "' is not a valid DNS label")))
			},
			Entry("uppercase", "WORKERS"),
			Entry("leading hyphen", "-workers"),
			Entry("trailing hyphen", "workers-"),
			Entry("underscore", "my_workers"),
			Entry("empty string", ""),
			Entry("exceeds 63 characters", "a234567890123456789012345678901234567890123456789012345678901234"),
		)

	})

	Describe("Creation", func() {
		It("Can be built if all the required parameters are set", func() {
			server, err := NewPrivateClustersServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(server).ToNot(BeNil())
		})

		It("Fails if logger is not set", func() {
			server, err := NewPrivateClustersServer().
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(MatchError("logger is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if attribution logic is not set", func() {
			server, err := NewPrivateClustersServer().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(MatchError("attribution logic is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if tenancy logic is not set", func() {
			server, err := NewPrivateClustersServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				Build()
			Expect(err).To(MatchError("tenancy logic is mandatory"))
			Expect(server).To(BeNil())
		})

	})

	Describe("Behaviour", func() {
		var server *clusterCreationFixture

		BeforeEach(func() {
			var err error

			// Create the server:
			privateServer, buildErr := NewPrivateClustersServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(buildErr).ToNot(HaveOccurred())
			server = &clusterCreationFixture{PrivateClustersServer: privateServer}

			// Create a default cluster version for version resolution:
			seedClusterVersion(ctx, privatev1.ClusterVersion_builder{
				Id: "cv-default",
				Metadata: privatev1.Metadata_builder{
					Name:   "4-17-0",
					Tenant: testTenant,
				}.Build(),
				Spec: privatev1.ClusterVersionSpec_builder{
					Image:     "quay.io/openshift-release-dev/ocp-release:4.17.0-multi",
					Enabled:   proto.Bool(true),
					IsDefault: proto.Bool(true),
					Version:   "4.17.0",
					State:     privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_ACTIVE,
				}.Build(),
			}.Build())

			// Create the bare metal instance types DAO:
			bmitDao, err := dao.NewGenericDAO[*privatev1.BareMetalInstanceType]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// Create the templates DAO:
			templatesDao, err := dao.NewGenericDAO[*privatev1.ClusterTemplate]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// Create the bare metal instance types (platform-scoped, with a fabric network port
			// so network attachment specs can resolve a fabric interface):
			fabricPort := privatev1.BareMetalNetworkPortSpec_builder{
				Name: "data-0", Role: "fabric", Type: "Ethernet", Speed: "100Gbps",
			}.Build()
			_, err = bmitDao.Create().
				SetObject(
					privatev1.BareMetalInstanceType_builder{
						Id: "acme-bmit-id",
						Metadata: privatev1.Metadata_builder{
							Name:   "acme-bmit-name",
							Tenant: auth.SharedTenant,
						}.Build(),
						Spec: privatev1.BareMetalInstanceTypeSpec_builder{
							Hardware: privatev1.BareMetalHardwareSpec_builder{
								NetworkPorts: []*privatev1.BareMetalNetworkPortSpec{fabricPort},
							}.Build(),
						}.Build(),
					}.Build(),
				).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			_, err = bmitDao.Create().
				SetObject(
					privatev1.BareMetalInstanceType_builder{
						Id: "acme-gpu-bmit-id",
						Metadata: privatev1.Metadata_builder{
							Name:   "acme-gpu-name",
							Tenant: auth.SharedTenant,
						}.Build(),
						Spec: privatev1.BareMetalInstanceTypeSpec_builder{
							Hardware: privatev1.BareMetalHardwareSpec_builder{
								NetworkPorts: []*privatev1.BareMetalNetworkPortSpec{fabricPort},
							}.Build(),
						}.Build(),
					}.Build(),
				).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			// Create a usable template:
			_, err = templatesDao.Create().
				SetObject(
					privatev1.ClusterTemplate_builder{
						Id: "my-template-id",
						Metadata: privatev1.Metadata_builder{
							Name:   "my-template-name",
							Tenant: testTenant,
						}.Build(),
						Title:       "My template",
						Description: "My template",
					}.Build(),
				).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			for _, template := range []struct {
				id           string
				capabilities map[string]bool
			}{
				{
					id: "osac.templates.ocp_small",
					capabilities: map[string]bool{
						supportsAutomaticCAASEndpointsCapability: true,
					},
				},
				{
					id: "osac.templates.ocp_4_20_ai_maas",
					capabilities: map[string]bool{
						supportsAutomaticCAASEndpointsCapability: true,
					},
				},
				{id: "osac.templates.ocp_ci_small"},
				{
					id: "acme.templates.caas-capable",
					capabilities: map[string]bool{
						supportsAutomaticCAASEndpointsCapability: true,
					},
				},
			} {
				_, err = templatesDao.Create().SetObject(privatev1.ClusterTemplate_builder{
					Id: template.id,
					Metadata: privatev1.Metadata_builder{
						Name:   template.id,
						Tenant: auth.SharedTenant,
					}.Build(),
					Title:        template.id,
					Description:  template.id,
					Capabilities: template.capabilities,
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
			}

			// Create a second template for missing-node-set cases:
			_, err = templatesDao.Create().
				SetObject(
					privatev1.ClusterTemplate_builder{
						Id: "no-bmit-template-id",
						Metadata: privatev1.Metadata_builder{
							Name:   "no-bmit-template-name",
							Tenant: testTenant,
						}.Build(),
						Title:       "No BMI template",
						Description: "Template without hardware selections",
					}.Build(),
				).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			// Create ready networking resources for network attachment tests:
			networkClassesDao, err := dao.NewGenericDAO[*privatev1.NetworkClass]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = networkClassesDao.Create().SetObject(privatev1.NetworkClass_builder{
				Id: "test-network-class",
				Metadata: privatev1.Metadata_builder{
					Name:   "test-network-class",
					Tenant: testTenant,
				}.Build(),
				Status: privatev1.NetworkClassStatus_builder{
					State: privatev1.NetworkClassState_NETWORK_CLASS_STATE_READY,
					Hub:   "network-hub-a",
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			vnDao, err := dao.NewGenericDAO[*privatev1.VirtualNetwork]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = vnDao.Create().SetObject(privatev1.VirtualNetwork_builder{
				Id: "test-vnet",
				Metadata: privatev1.Metadata_builder{
					Name:   "test-vnet",
					Tenant: testTenant,
					Labels: map[string]string{defaultLabel: "true"},
				}.Build(),
				Spec: privatev1.VirtualNetworkSpec_builder{}.Build(),
				Status: privatev1.VirtualNetworkStatus_builder{
					State: privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_READY,
					Hub:   "network-hub-a",
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			_, err = server.natGatewaysDao.Create().SetObject(privatev1.NATGateway_builder{
				Id: "test-nat-gateway",
				Metadata: privatev1.Metadata_builder{
					Name: "test-nat-gateway", Tenant: testTenant,
					Annotations: map[string]string{"osac.openshift.io/owner-reference": "test-vnet"},
				}.Build(),
				Spec: privatev1.NATGatewaySpec_builder{
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "test-vnet"}.Build(),
				}.Build(),
				Status: privatev1.NATGatewayStatus_builder{
					State: privatev1.NATGatewayState_NAT_GATEWAY_STATE_READY,
					Hub:   "network-hub-a",
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			subnetsDao, err := dao.NewGenericDAO[*privatev1.Subnet]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			for _, subnetID := range []string{"subnet-1", "subnet-2"} {
				_, err = subnetsDao.Create().SetObject(privatev1.Subnet_builder{
					Id: subnetID,
					Metadata: privatev1.Metadata_builder{
						Name:   subnetID,
						Tenant: testTenant,
					}.Build(),
					Spec: privatev1.SubnetSpec_builder{
						VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "test-vnet"}.Build(),
						Ipv4Cidr:       new("10.0.0.0/24"),
					}.Build(),
					Status: privatev1.SubnetStatus_builder{
						State: privatev1.SubnetState_SUBNET_STATE_READY,
						Hub:   "network-hub-a",
					}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
			}

			sgDao, err := dao.NewGenericDAO[*privatev1.SecurityGroup]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = sgDao.Create().SetObject(privatev1.SecurityGroup_builder{
				Id: "default-sg",
				Metadata: privatev1.Metadata_builder{
					Name:   "default-sg",
					Tenant: testTenant,
				}.Build(),
				Spec: privatev1.SecurityGroupSpec_builder{
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "test-vnet"}.Build(),
				}.Build(),
				Status: privatev1.SecurityGroupStatus_builder{
					State: privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY,
					Hub:   "network-hub-a",
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			_, err = sgDao.Create().SetObject(privatev1.SecurityGroup_builder{
				Id: "sg-2",
				Metadata: privatev1.Metadata_builder{
					Name:   "sg-2",
					Tenant: testTenant,
				}.Build(),
				Spec: privatev1.SecurityGroupSpec_builder{
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "test-vnet"}.Build(),
				}.Build(),
				Status: privatev1.SecurityGroupStatus_builder{
					State: privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY,
					Hub:   "network-hub-a",
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			_, err = sgDao.Create().SetObject(privatev1.SecurityGroup_builder{
				Id: "sg-3",
				Metadata: privatev1.Metadata_builder{
					Name:   "sg-3",
					Tenant: testTenant,
				}.Build(),
				Spec: privatev1.SecurityGroupSpec_builder{
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "test-vnet"}.Build(),
				}.Build(),
				Status: privatev1.SecurityGroupStatus_builder{
					State: privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY,
					Hub:   "network-hub-a",
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			// Tenant-default networking used when Create omits/partially specifies network_attachment.
			_, err = subnetsDao.Create().SetObject(privatev1.Subnet_builder{
				Id: "tenant-default-subnet",
				Metadata: privatev1.Metadata_builder{
					Name:   defaultSubnetName,
					Tenant: testTenant,
					Labels: map[string]string{defaultLabel: "true"},
				}.Build(),
				Spec: privatev1.SubnetSpec_builder{
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "test-vnet"}.Build(),
					Ipv4Cidr:       new("10.0.10.0/24"),
				}.Build(),
				Status: privatev1.SubnetStatus_builder{
					State: privatev1.SubnetState_SUBNET_STATE_READY,
					Hub:   "network-hub-a",
					Ipam: privatev1.SubnetIPAM_builder{
						GatewayIpv4:       "10.0.10.1",
						OverlayIpv4Cidrs:  []string{"10.0.10.0/25"},
						PhysicalIpv4Cidrs: []string{"10.0.10.128/26"},
						LbVipIpv4Cidrs:    []string{"10.0.10.192/26"},
					}.Build(),
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			_, err = sgDao.Create().SetObject(privatev1.SecurityGroup_builder{
				Id: "tenant-default-sg",
				Metadata: privatev1.Metadata_builder{
					Name:   "default",
					Tenant: testTenant,
					Labels: map[string]string{defaultLabel: "true"},
				}.Build(),
				Spec: privatev1.SecurityGroupSpec_builder{
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "test-vnet"}.Build(),
				}.Build(),
				Status: privatev1.SecurityGroupStatus_builder{
					State: privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY,
					Hub:   "network-hub-a",
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			markDefaultNetworkingReady(testTenant)
			// Create numbered templates for list tests:
			for i := range 10 {
				_, err = templatesDao.Create().
					SetObject(
						privatev1.ClusterTemplate_builder{
							Id:          fmt.Sprintf("my-template-id-%d", i),
							Title:       fmt.Sprintf("My template %d", i),
							Description: fmt.Sprintf("My template %d", i),
							Metadata: privatev1.Metadata_builder{
								Name:   fmt.Sprintf("my-template-name-%d", i),
								Tenant: testTenant,
							}.Build(),
						}.Build(),
					).
					Do(ctx)
				Expect(err).ToNot(HaveOccurred())
			}

			seedAddOnOperator(ctx, "operator-1", "operator-one", true)
			seedAddOnOperator(ctx, "operator-2", "operator-two", true)
		})

		Describe("virtual-machine workers", func() {
			BeforeEach(func() {
				for _, name := range []string{"vm-small", "vm-large"} {
					_, err := server.instanceTypesDao.Create().SetObject(privatev1.InstanceType_builder{
						Id:       name,
						Metadata: privatev1.Metadata_builder{Name: name, Tenant: auth.SharedTenant}.Build(),
						Spec:     privatev1.InstanceTypeSpec_builder{Vcpus: 2, MemoryGib: 4}.Build(),
					}.Build()).Do(ctx)
					Expect(err).ToNot(HaveOccurred())
				}
			})

			virtualMachineNodeSet := func() *privatev1.ClusterNodeSet {
				return privatev1.ClusterNodeSet_builder{
					Size: proto.Int32(3),
					VirtualMachine: privatev1.ClusterVirtualMachineWorkers_builder{
						InstanceType: privatev1.InstanceTypeReference_builder{Name: "vm-small", Shared: true}.Build(),
					}.Build(),
				}.Build()
			}
			bareMetalNodeSet := func() *privatev1.ClusterNodeSet {
				return privatev1.ClusterNodeSet_builder{
					Size: proto.Int32(3),
					BareMetal: privatev1.ClusterBareMetalWorkers_builder{
						InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-bmit-id", Shared: true}.Build(),
					}.Build(),
				}.Build()
			}

			It("resolves, stores and returns virtual-machine configuration with automatic ExternalIPs and without worker quota", func() {
				insertQuotaLimit(testTenant, "", "compute.vcpus", 0)
				insertQuotaLimit(testTenant, "", "compute.memory_gib", 0)
				insertQuotaLimit(testTenant, "", "bare_metal.instances.acme-bmit-name", 0)
				insertQuotaLimit(testTenant, "", "network.external_ips", 2)
				server.settings.ProvisioningEnabled = true
				_, err := server.externalIPPoolDao.Create().SetObject(privatev1.ExternalIPPool_builder{
					Metadata: privatev1.Metadata_builder{Tenant: auth.SharedTenant}.Build(),
					Spec: privatev1.ExternalIPPoolSpec_builder{
						Cidrs: []string{"192.0.2.0/24"}, IpFamily: privatev1.IPFamily_IP_FAMILY_IPV4,
					}.Build(),
					Status: privatev1.ExternalIPPoolStatus_builder{
						State: privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_READY,
						Total: 5, Available: 5,
					}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				request := newCaaSNodeSetCreateRequest("compute-storage", map[string]*privatev1.ClusterNodeSet{
					"workers": virtualMachineNodeSet(),
				}, nil)
				request.GetObject().GetSpec().SetTemplate(privatev1.ClusterTemplateReference_builder{Id: "osac.templates.ocp_small"}.Build())
				response, err := server.Create(ctx, request)
				Expect(err).ToNot(HaveOccurred())
				object := response.GetObject()
				node := object.GetSpec().GetNodeSets()["workers"]
				Expect(node.HasVirtualMachine()).To(BeTrue())
				Expect(node.HasBareMetal()).To(BeFalse())
				Expect(node.GetVirtualMachine().GetInstanceType().GetId()).To(Equal("vm-small"))
				Expect(node.GetVirtualMachine().GetInstanceType().GetShared()).To(BeTrue())
				Expect(object.GetSpec().GetAutoExternalIpAttachment()).To(BeTrue())
				// Cluster Create installs the controller finalizer so a Cluster
				// deleted before its first reconcile still gets its automatic
				// SecurityGroup and ingress freed.
				Expect(object.GetMetadata().GetFinalizers()).To(ContainElement(finalizers.Controller))
				stored, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: object.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(proto.Equal(stored.GetObject().GetSpec(), object.GetSpec())).To(BeTrue())
				filter := fmt.Sprintf("this.metadata.labels['%s'] == '%s'", autoCreatedForLabel, object.GetId())
				ips, err := server.externalIPDao.List().SetFilter(filter).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				Expect(ips.GetItems()).To(HaveLen(2))
				endpoints := []string{}
				for _, ip := range ips.GetItems() {
					endpoints = append(endpoints, ip.GetMetadata().GetLabels()[autoCreatedEndpointLabel])
				}
				Expect(endpoints).To(ConsistOf("api", "ingress"))
				attachments, err := server.externalIPAttachmentDao.List().Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				Expect(attachments.GetItems()).To(BeEmpty())

				parts, err := loadSharedEnforcerParts()
				Expect(err).ToNot(HaveOccurred())
				usage, err := parts.counter.Count(ctx, testTenant)
				Expect(err).ToNot(HaveOccurred())
				Expect(usage[""]["network.external_ips"]).To(Equal(int64(2)))

				_, err = server.Delete(ctx, privatev1.ClustersDeleteRequest_builder{Id: object.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				ips, err = server.externalIPDao.List().SetFilter(filter).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				Expect(ips.GetItems()).To(BeEmpty())
				// The controller finalizer installed at create keeps the Cluster
				// record until the controller has freed its automatic
				// SecurityGroup, so its two-endpoint ask still counts here.
				usage, err = parts.counter.Count(ctx, testTenant)
				Expect(err).ToNot(HaveOccurred())
				Expect(usage[""]["network.external_ips"]).To(Equal(int64(2)))

				// Release the finalizer as the controller does after cleanup; the
				// record archives and its ExternalIP ask stops counting.
				clustersDao, err := dao.NewGenericDAO[*privatev1.Cluster]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				storedCluster, err := clustersDao.Get().SetId(object.GetId()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				storedCluster.GetObject().GetMetadata().SetFinalizers(nil)
				_, err = clustersDao.Update().SetObject(storedCluster.GetObject()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				usage, err = parts.counter.Count(ctx, testTenant)
				Expect(err).ToNot(HaveOccurred())
				Expect(usage[""]["network.external_ips"]).To(BeZero())
			})

			DescribeTable("applies virtual-machine catalog policies before validating the complete cluster", func(editable, mixed bool) {
				catalogs, err := NewPrivateClusterCatalogItemsServer().
					SetLogger(logger).SetAttributionLogic(attribution).SetTenancyLogic(tenancy).Build()
				Expect(err).ToNot(HaveOccurred())
				nodes := map[string]*privatev1.ClusterCatalogNodeSet{
					"workers": privatev1.ClusterCatalogNodeSet_builder{Size: 3, VirtualMachine: virtualMachineNodeSet().GetVirtualMachine()}.Build(),
				}
				if mixed {
					nodes["metal"] = privatev1.ClusterCatalogNodeSet_builder{Size: 1, BareMetal: bareMetalNodeSet().GetBareMetal()}.Build()
				}
				nodeMap := privatev1.ClusterNodeSetMap_builder{Items: nodes}.Build()
				policy := &privatev1.ClusterNodeSetMapPolicy{}
				if editable {
					policy.SetEditable(privatev1.EditableClusterNodeSetMap_builder{DefaultValue: nodeMap}.Build())
				} else {
					policy.SetLocked(nodeMap)
				}
				item, err := catalogs.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
					Object: privatev1.ClusterCatalogItem_builder{
						Metadata: privatev1.Metadata_builder{Name: "compute-offering", Tenant: testTenant}.Build(),
						Title:    "Virtual-machine workers", Published: true,
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
						Fields:   privatev1.ClusterCatalogItemFields_builder{NodeSets: policy}.Build(),
					}.Build(),
				}.Build())
				if mixed {
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
					Expect(err).To(MatchError(ContainSubstring("fields.node_sets")))
					Expect(err).To(MatchError(ContainSubstring("mixed bare-metal and virtual-machine node sets are not supported")))
					return
				}
				Expect(err).ToNot(HaveOccurred())
				request := newCaaSNodeSetCreateRequest("compute-from-catalog", nil, nil)
				request.GetObject().GetSpec().SetTemplate(nil)
				request.GetObject().GetSpec().SetCatalogItem(privatev1.ClusterCatalogItemReference_builder{Id: item.GetObject().GetId()}.Build())
				response, err := server.Create(ctx, request)
				Expect(err).ToNot(HaveOccurred())
				ref := response.GetObject().GetSpec().GetNodeSets()["workers"].GetVirtualMachine().GetInstanceType()
				Expect(ref.GetId()).To(Equal("vm-small"))
				Expect(ref.GetName()).To(Equal("vm-small"))
				Expect(ref.GetShared()).To(BeTrue())
			},
				Entry("locked virtual-machine workers", false, false),
				Entry("editable virtual-machine defaults", true, false),
				Entry("mixed catalog defaults", true, true),
			)

			It("rejects a virtual-machine instance type that is being deleted", func() {
				instanceType, err := server.instanceTypesDao.Get().SetId("vm-small").Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				instanceType.GetObject().GetMetadata().SetFinalizers([]string{"test-hold"})
				_, err = server.instanceTypesDao.Update().SetObject(instanceType.GetObject()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				_, err = server.instanceTypesDao.Delete().SetId("vm-small").Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				_, err = server.Create(ctx, newCaaSNodeSetCreateRequest("deleted-compute-type", map[string]*privatev1.ClusterNodeSet{
					"workers": virtualMachineNodeSet(),
				}, nil))
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(err).To(MatchError(ContainSubstring("has been deleted")))
			})

			It("retains cluster-level quota enforcement", func() {
				insertQuotaLimit(testTenant, "", "caas.control_planes", 0)
				_, err := server.Create(ctx, newCaaSNodeSetCreateRequest("compute-quota", map[string]*privatev1.ClusterNodeSet{
					"workers": virtualMachineNodeSet(),
				}, nil))
				reason, failure := quotaFailure(err)
				Expect(reason).To(Equal("QUOTA_EXCEEDED"))
				Expect(failure.GetDimension()).To(Equal("caas.control_planes"))
			})

			DescribeTable("rejects invalid virtual-machine references through the existing interceptor", func(ref *privatev1.InstanceTypeReference) {
				node := virtualMachineNodeSet()
				node.GetVirtualMachine().SetInstanceType(proto.Clone(ref).(*privatev1.InstanceTypeReference))
				_, err := server.Create(ctx, newCaaSNodeSetCreateRequest("invalid-compute", map[string]*privatev1.ClusterNodeSet{
					"workers": node,
				}, nil))
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			},
				Entry("empty reference", &privatev1.InstanceTypeReference{}),
				Entry("missing type", privatev1.InstanceTypeReference_builder{Name: "missing", Shared: true}.Build()),
				Entry("mismatched tenant", privatev1.InstanceTypeReference_builder{Id: "vm-small", Tenant: "other-tenant"}.Build()),
			)

			It("preserves virtual-machine configuration on size-only updates", func() {
				created, err := server.Create(ctx, newCaaSNodeSetCreateRequest("compute-scale", map[string]*privatev1.ClusterNodeSet{
					"workers": virtualMachineNodeSet(),
				}, nil))
				Expect(err).ToNot(HaveOccurred())
				updated, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: created.GetObject().GetId(),
						Spec: privatev1.ClusterSpec_builder{NodeSets: map[string]*privatev1.ClusterNodeSet{
							"workers": privatev1.ClusterNodeSet_builder{Size: proto.Int32(5)}.Build(),
						}}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.node_sets.workers.size"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				node := updated.GetObject().GetSpec().GetNodeSets()["workers"]
				Expect(node.GetSize()).To(Equal(int32(5)))
				Expect(proto.Equal(node.GetVirtualMachine(), created.GetObject().GetSpec().GetNodeSets()["workers"].GetVirtualMachine())).To(BeTrue())
			})

			It("rejects removing every node set with a full-object update", func() {
				created, err := server.Create(ctx, newCaaSNodeSetCreateRequest("compute-empty-update", map[string]*privatev1.ClusterNodeSet{
					"workers": virtualMachineNodeSet(),
				}, nil))
				Expect(err).ToNot(HaveOccurred())
				object := proto.Clone(created.GetObject()).(*privatev1.Cluster)
				object.GetSpec().SetNodeSets(nil)
				_, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{Object: object}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(err).To(MatchError(ContainSubstring("at least one node set")))
			})

			It("rejects changing the instance type of a retained virtual-machine node set", func() {
				created, err := server.Create(ctx, newCaaSNodeSetCreateRequest("compute-immutable", map[string]*privatev1.ClusterNodeSet{
					"workers": virtualMachineNodeSet(),
				}, nil))
				Expect(err).ToNot(HaveOccurred())
				object := proto.Clone(created.GetObject()).(*privatev1.Cluster)
				object.GetSpec().GetNodeSets()["workers"].GetVirtualMachine().SetInstanceType(privatev1.InstanceTypeReference_builder{Name: "vm-large", Shared: true}.Build())
				_, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{Object: object}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(err).To(MatchError(ContainSubstring("instance_type is immutable")))
			})

			DescribeTable("rejects changing the cluster worker kind", func(toVirtualMachine, fullObject bool, nodeSetName string) {
				initial, replacement := virtualMachineNodeSet(), bareMetalNodeSet()
				if toVirtualMachine {
					initial, replacement = replacement, initial
				}
				created, err := server.Create(ctx, newCaaSNodeSetCreateRequest("worker-kind-immutable", map[string]*privatev1.ClusterNodeSet{
					"original": initial,
				}, nil))
				Expect(err).ToNot(HaveOccurred())
				object := proto.Clone(created.GetObject()).(*privatev1.Cluster)
				object.GetSpec().SetNodeSets(map[string]*privatev1.ClusterNodeSet{nodeSetName: replacement})
				request := privatev1.ClustersUpdateRequest_builder{Object: object}.Build()
				if !fullObject {
					request.SetUpdateMask(&fieldmaskpb.FieldMask{Paths: []string{"spec.node_sets"}})
				}
				_, err = server.Update(ctx, request)
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(err).To(MatchError(ContainSubstring("worker kind is immutable")))
			},
				Entry("bare-metal to virtual-machine with a map mask", true, false, "replacement"),
				Entry("virtual-machine to bare-metal with a map mask", false, false, "replacement"),
				Entry("bare-metal to virtual-machine with a full object", true, true, "replacement"),
				Entry("virtual-machine to bare-metal with a full object", false, true, "replacement"),
				Entry("retained bare-metal node set to virtual-machine with a map mask", true, false, "original"),
				Entry("retained virtual-machine node set to bare-metal with a map mask", false, false, "original"),
				Entry("retained bare-metal node set to virtual-machine with a full object", true, true, "original"),
				Entry("retained virtual-machine node set to bare-metal with a full object", false, true, "original"),
			)

			It("rejects mixed workers on create and on the merged update candidate", func() {
				nodeSets := map[string]*privatev1.ClusterNodeSet{"workers": virtualMachineNodeSet(), "metal": bareMetalNodeSet()}
				_, err := server.Create(ctx, newCaaSNodeSetCreateRequest("mixed-create", nodeSets, nil))
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(err).To(MatchError(ContainSubstring("mixed bare-metal and virtual-machine node sets are not supported")))
				created, err := server.Create(ctx, newCaaSNodeSetCreateRequest("mixed-update", map[string]*privatev1.ClusterNodeSet{
					"workers": virtualMachineNodeSet(),
				}, nil))
				Expect(err).ToNot(HaveOccurred())
				_, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{Id: created.GetObject().GetId(),
						Spec: privatev1.ClusterSpec_builder{NodeSets: nodeSets}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.node_sets"}},
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(err).To(MatchError(ContainSubstring("mixed bare-metal and virtual-machine node sets are not supported")))
				stored, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: created.GetObject().GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(stored.GetObject().GetSpec().GetNodeSets()).To(HaveLen(1))
			})
		})

		Describe("Tenant placement", func() {
			var tenantServer *PrivateClustersServer

			BeforeEach(func() {
				// Model an administrator explicitly: unlike the suite double, its
				// default tenant is shared, not testTenant.
				ctx = auth.ContextWithSubject(ctx, &auth.Subject{User: "admin", Tenants: auth.AllTenants})
				adminTenancy, err := auth.NewDefaultTenancyLogic().SetLogger(logger).Build()
				Expect(err).ToNot(HaveOccurred())
				tenantServer, err = NewPrivateClustersServer().
					SetLogger(logger).SetAttributionLogic(attribution).SetTenancyLogic(adminTenancy).Build()
				Expect(err).ToNot(HaveOccurred())

				_, err = tenantServer.templatesDao.Create().SetObject(privatev1.ClusterTemplate_builder{
					Metadata: privatev1.Metadata_builder{Name: "shared-template", Tenant: auth.SharedTenant}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				seedClusterVersion(ctx, privatev1.ClusterVersion_builder{
					Id:       "shared-version-id",
					Metadata: privatev1.Metadata_builder{Name: "shared-version", Tenant: auth.SharedTenant}.Build(),
					Spec: privatev1.ClusterVersionSpec_builder{
						Version: "4.18.0", Image: "quay.io/openshift-release-dev/ocp-release:4.18.0-multi",
						Enabled: proto.Bool(true), State: privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_ACTIVE,
					}.Build(),
				}.Build())
				_, err = tenantServer.catalogItemsDao.Create().SetObject(privatev1.ClusterCatalogItem_builder{
					Metadata:  privatev1.Metadata_builder{Name: "shared-offering", Tenant: auth.SharedTenant}.Build(),
					Published: true,
					Template:  privatev1.ClusterTemplateReference_builder{Name: "shared-template", Shared: true}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
			})

			newRequest := func(tenant string, catalog bool) *privatev1.ClustersCreateRequest {
				request := newCaaSNodeSetCreateRequest(fmt.Sprintf("tenant-placement-%s", uuid.New()[24:32]),
					map[string]*privatev1.ClusterNodeSet{
						"workers": privatev1.ClusterNodeSet_builder{
							Size: proto.Int32(1),
							BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{
								Id: "acme-bmit-id", Name: "acme-bmit-name", Shared: true,
							}.Build()}.Build(),
						}.Build(),
					}, nil)
				request.GetObject().GetMetadata().SetTenant(tenant)
				spec := request.GetObject().GetSpec()
				spec.SetVersion(privatev1.ClusterVersionReference_builder{Id: "shared-version-id", Shared: true}.Build())
				if catalog {
					spec.ClearTemplate()
					spec.SetCatalogItem(privatev1.ClusterCatalogItemReference_builder{Name: "shared-offering", Shared: true}.Build())
				} else {
					spec.SetTemplate(privatev1.ClusterTemplateReference_builder{Name: "shared-template", Shared: true}.Build())
				}
				return request
			}

			DescribeTable("rejects reserved tenant creation without persistence or request mutation",
				func(tenant string, catalog bool) {
					request := newRequest(tenant, catalog)
					original := proto.Clone(request)
					response, err := tenantServer.Create(ctx, request)
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.PermissionDenied))
					reserved := tenant
					if reserved == "" {
						reserved = auth.SharedTenant
					}
					Expect(grpcstatus.Convert(err).Message()).To(Equal(fmt.Sprintf("objects cannot be placed in the '%s' tenant", reserved)))
					Expect(response).To(BeNil())
					Expect(proto.Equal(request, original)).To(BeTrue())

					stored, err := tenantServer.generic.dao.List().
						SetFilter(fmt.Sprintf("this.metadata.name == %q", request.GetObject().GetMetadata().GetName())).Do(ctx)
					Expect(err).ToNot(HaveOccurred())
					Expect(stored.GetTotal()).To(BeZero())
					ips, err := tenantServer.externalIPDao.List().Do(ctx)
					Expect(err).ToNot(HaveOccurred())
					Expect(ips.GetTotal()).To(BeZero())
					attachments, err := tenantServer.externalIPAttachmentDao.List().Do(ctx)
					Expect(err).ToNot(HaveOccurred())
					Expect(attachments.GetTotal()).To(BeZero())
					workersDAO, err := dao.NewGenericDAO[*privatev1.BareMetalInstance]().
						SetLogger(logger).SetTenancyLogic(tenancy).Build()
					Expect(err).ToNot(HaveOccurred())
					workers, err := workersDAO.List().Do(ctx)
					Expect(err).ToNot(HaveOccurred())
					Expect(workers.GetTotal()).To(BeZero())
				},
				Entry("explicit shared tenant with a template", auth.SharedTenant, false),
				Entry("explicit shared tenant with a catalog item", auth.SharedTenant, true),
				Entry("admin default shared tenant with a template", "", false),
				Entry("admin default shared tenant with a catalog item", "", true),
				Entry("system tenant", auth.SystemTenant, false),
			)

			DescribeTable("creates a tenant-owned cluster from shared catalog resources",
				func(catalog bool) {
					request := newRequest(testTenant, catalog)
					original := proto.Clone(request)
					response, err := tenantServer.Create(ctx, request)
					Expect(err).ToNot(HaveOccurred())
					Expect(response.GetObject().GetMetadata().GetTenant()).To(Equal(testTenant))
					Expect(response.GetObject().GetSpec().GetTemplate().GetName()).To(Equal("shared-template"))
					Expect(response.GetObject().GetSpec().GetVersion().GetId()).To(Equal("shared-version-id"))
					Expect(proto.Equal(request, original)).To(BeTrue())
					stored, err := tenantServer.Get(ctx, privatev1.ClustersGetRequest_builder{Id: response.GetObject().GetId()}.Build())
					Expect(err).ToNot(HaveOccurred())
					Expect(stored.GetObject().GetMetadata().GetTenant()).To(Equal(testTenant))
				},
				Entry("direct template", false),
				Entry("catalog item", true),
			)

			It("rejects moving a cluster into shared without changing the stored tenant", func() {
				created, err := tenantServer.Create(ctx, newRequest(testTenant, false))
				Expect(err).ToNot(HaveOccurred())
				object := created.GetObject()
				request := privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: object.GetId(), Metadata: privatev1.Metadata_builder{Tenant: auth.SharedTenant}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.tenant"}},
				}.Build()
				original := proto.Clone(request)
				response, err := tenantServer.Update(ctx, request)
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.PermissionDenied))
				Expect(grpcstatus.Convert(err).Message()).To(Equal("objects cannot be placed in the 'shared' tenant"))
				Expect(response).To(BeNil())
				Expect(proto.Equal(request, original)).To(BeTrue())
				stored, err := tenantServer.Get(ctx, privatev1.ClustersGetRequest_builder{Id: object.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(proto.Equal(stored.GetObject(), object)).To(BeTrue())
			})

			It("allows reading, status feedback and deletion of a legacy shared cluster", func() {
				// Bypass Create to model data persisted before shared placement was rejected.
				created, err := tenantServer.generic.dao.Create().SetObject(newRequest(auth.SharedTenant, false).GetObject()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				id := created.GetObject().GetId()
				stored, err := tenantServer.Get(ctx, privatev1.ClustersGetRequest_builder{Id: id}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(stored.GetObject().GetMetadata().GetTenant()).To(Equal(auth.SharedTenant))
				updated, err := tenantServer.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: id,
						Status: privatev1.ClusterStatus_builder{
							State:               privatev1.ClusterState_CLUSTER_STATE_READY,
							StateTransitionTime: timestamppb.New(time.Now().Truncate(time.Second)),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.state", "status.state_transition_time"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(updated.GetObject().GetMetadata().GetTenant()).To(Equal(auth.SharedTenant))
				stored, err = tenantServer.Get(ctx, privatev1.ClustersGetRequest_builder{Id: id}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(stored.GetObject().GetStatus().GetState()).To(Equal(privatev1.ClusterState_CLUSTER_STATE_READY))
				_, err = tenantServer.Delete(ctx, privatev1.ClustersDeleteRequest_builder{Id: id}.Build())
				Expect(err).ToNot(HaveOccurred())
				_, err = tenantServer.Get(ctx, privatev1.ClustersGetRequest_builder{Id: id}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
			})
		})

		It("Creates object", func() {
			response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
					}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					}.Build(),
					Status: privatev1.ClusterStatus_builder{
						Hub: "my-hub-id",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response).ToNot(BeNil())
			object := response.GetObject()
			Expect(object).ToNot(BeNil())
			Expect(object.GetId()).ToNot(BeEmpty())
			Expect(object.GetStatus().GetObservedVersion()).To(BeEmpty())
			Expect(object.GetStatus().GetNodeSets()["compute"].GetObservedVersion()).To(BeEmpty())
			Expect(object.GetStatus().GetNodeSets()["gpu"].GetObservedVersion()).To(BeEmpty())

			var upgradeGate *privatev1.ClusterCondition
			for _, condition := range object.GetStatus().GetConditions() {
				if condition.GetType() == privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_UPGRADE_ADMISSIBLE {
					upgradeGate = condition
				}
			}
			Expect(upgradeGate).ToNot(BeNil())
			Expect(upgradeGate.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
			Expect(upgradeGate.GetReason()).To(Equal("AwaitingReadiness"))
			Expect(upgradeGate.GetMessage()).To(Equal("Observed control-plane and node-pool versions are not yet established."))
			Expect(upgradeGate.GetLastTransitionTime()).ToNot(BeNil())

			// Verify that the node sets inherited from the template carry the canonicalized
			// bare metal instance type references:
			nodeSets := object.GetSpec().GetNodeSets()
			Expect(nodeSets).To(HaveLen(2))
			Expect(nodeSets["compute"].GetBareMetal().GetInstanceType().GetId()).To(Equal("acme-bmit-id"))
			Expect(nodeSets["compute"].GetBareMetal().GetInstanceType().GetName()).To(Equal("acme-bmit-name"))
			Expect(nodeSets["compute"].GetSize()).To(BeNumerically("==", 3))
			Expect(nodeSets["gpu"].GetBareMetal().GetInstanceType().GetId()).To(Equal("acme-gpu-bmit-id"))
			Expect(nodeSets["gpu"].GetBareMetal().GetInstanceType().GetName()).To(Equal("acme-gpu-name"))
			Expect(nodeSets["gpu"].GetSize()).To(BeNumerically("==", 1))
		})

		It("rejects an IPv6-only pool for automatic ExternalIP allocation", func() {
			_, err := server.externalIPPoolDao.Create().SetObject(
				privatev1.ExternalIPPool_builder{
					Id: "ipv6-auto-pool",
					Metadata: privatev1.Metadata_builder{
						Tenant: testTenant,
					}.Build(),
					Spec: privatev1.ExternalIPPoolSpec_builder{
						IpFamily: privatev1.IPFamily_IP_FAMILY_IPV6,
					}.Build(),
					Status: privatev1.ExternalIPPoolStatus_builder{
						State:     privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_READY,
						Available: 2,
					}.Build(),
				}.Build(),
			).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			err = server.autoProvisionExternalIPs(ctx, privatev1.Cluster_builder{
				Id: "cluster-ipv6-only",
				Metadata: privatev1.Metadata_builder{
					Tenant: testTenant,
				}.Build(),
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
			Expect(err.Error()).To(ContainSubstring("no available capacity in any READY pool for IPv4"))
		})

		It("rejects a cluster whose subnet and security group are assigned to different Hubs", func() {
			virtualNetworksDao, err := dao.NewGenericDAO[*privatev1.VirtualNetwork]().
				SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			virtualNetwork, err := virtualNetworksDao.Create().SetObject(privatev1.VirtualNetwork_builder{
				Metadata: privatev1.Metadata_builder{Name: "hub-compat-vn", Tenant: testTenant}.Build(),
				Spec:     privatev1.VirtualNetworkSpec_builder{}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			subnetsDao, err := dao.NewGenericDAO[*privatev1.Subnet]().SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			subnet, err := subnetsDao.Create().SetObject(privatev1.Subnet_builder{
				Metadata: privatev1.Metadata_builder{Name: "hub-compat-subnet", Tenant: testTenant}.Build(),
				Spec: privatev1.SubnetSpec_builder{
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: virtualNetwork.GetObject().GetId()}.Build(),
				}.Build(),
				Status: privatev1.SubnetStatus_builder{State: privatev1.SubnetState_SUBNET_STATE_READY, Hub: "network-hub-a"}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			securityGroupsDao, err := dao.NewGenericDAO[*privatev1.SecurityGroup]().SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			group, err := securityGroupsDao.Create().SetObject(privatev1.SecurityGroup_builder{
				Metadata: privatev1.Metadata_builder{Name: "hub-compat-sg", Tenant: testTenant}.Build(),
				Spec: privatev1.SecurityGroupSpec_builder{
					VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: virtualNetwork.GetObject().GetId()}.Build(),
				}.Build(),
				Status: privatev1.SecurityGroupStatus_builder{State: privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY, Hub: "network-hub-b"}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			name := fmt.Sprintf("test-%s", uuid.New()[24:32])
			response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{Name: name}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
						NetworkAttachment: privatev1.ClusterNetworkAttachment_builder{
							Subnet:         privatev1.SubnetLocalReference_builder{Id: subnet.GetObject().GetId()}.Build(),
							SecurityGroups: []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: group.GetObject().GetId()}.Build()},
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(response).To(BeNil())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
			Expect(err.Error()).To(ContainSubstring("different Hub than the canonical networking Hub"))
			Expect(err.Error()).ToNot(ContainSubstring("network-hub-a"))
			Expect(err.Error()).ToNot(ContainSubstring("network-hub-b"))

			clustersDao, err := dao.NewGenericDAO[*privatev1.Cluster]().SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			stored, err := clustersDao.List().SetFilter(fmt.Sprintf("this.metadata.name == %q", name)).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(stored.GetItems()).To(BeEmpty())
		})

		It("skips automatic ExternalIPs and pool reservations when provider networking is disabled", func() {
			server.settings.ProvisioningEnabled = false

			poolID := "disabled-auto-eip-pool"
			_, err := server.externalIPPoolDao.Create().SetObject(privatev1.ExternalIPPool_builder{
				Id:       poolID,
				Metadata: privatev1.Metadata_builder{Name: poolID, Tenant: auth.SharedTenant}.Build(),
				Spec: privatev1.ExternalIPPoolSpec_builder{
					IpFamily: privatev1.IPFamily_IP_FAMILY_IPV4,
				}.Build(),
				Status: privatev1.ExternalIPPoolStatus_builder{
					State:     privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_READY,
					Total:     5,
					Available: 5,
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			createWithoutExternalIPs := func(name string) {
				response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: name}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template:                 privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
							AutoExternalIpAttachment: proto.Bool(true),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response).ToNot(BeNil())

				clusterID := response.GetObject().GetId()
				eips, err := server.externalIPDao.List().
					SetFilter(fmt.Sprintf("this.metadata.labels['%s'] == '%s'", autoCreatedForLabel, clusterID)).
					Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				Expect(eips.GetItems()).To(BeEmpty())
			}

			poolResponse, err := server.externalIPPoolDao.Get().SetId(poolID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			available := poolResponse.GetObject().GetStatus().GetAvailable()
			allocated := poolResponse.GetObject().GetStatus().GetAllocated()

			createWithoutExternalIPs(fmt.Sprintf("disabled-auto-eip-%s", uuid.New()[24:32]))
			poolResponse, err = server.externalIPPoolDao.Get().SetId(poolID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(poolResponse.GetObject().GetStatus().GetAvailable()).To(Equal(available))
			Expect(poolResponse.GetObject().GetStatus().GetAllocated()).To(Equal(allocated))

			// No READY pool is available, but the cluster request still succeeds.
			pool := poolResponse.GetObject()
			pool.GetStatus().SetState(privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_PENDING)
			_, err = server.externalIPPoolDao.Update().SetObject(pool).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			createWithoutExternalIPs(fmt.Sprintf("disabled-auto-eip-%s", uuid.New()[24:32]))
			poolResponse, err = server.externalIPPoolDao.Get().SetId(poolID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(poolResponse.GetObject().GetStatus().GetAvailable()).To(Equal(available))
			Expect(poolResponse.GetObject().GetStatus().GetAllocated()).To(Equal(allocated))
		})

		It("rejects false automatic endpoint requests for templates that require CaaS endpoints", func() {
			name := fmt.Sprintf("disabled-endpoints-%s", uuid.New()[24:32])
			response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{Name: name}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template:                 privatev1.ClusterTemplateReference_builder{Id: "acme.templates.caas-capable"}.Build(),
						AutoExternalIpAttachment: proto.Bool(false),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(response).To(BeNil())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(err.Error()).To(ContainSubstring("spec.auto_external_ip_attachment must be omitted or true"))

			clustersDao, err := dao.NewGenericDAO[*privatev1.Cluster]().SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			stored, err := clustersDao.List().SetFilter(fmt.Sprintf("this.metadata.name == %q", name)).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(stored.GetItems()).To(BeEmpty())
		})

		It("creates automatic ExternalIPs when a template declares CaaS endpoint support", func() {
			poolDao, err := dao.NewGenericDAO[*privatev1.ExternalIPPool]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			createdPool, err := poolDao.Create().SetObject(privatev1.ExternalIPPool_builder{
				Metadata: privatev1.Metadata_builder{Tenant: auth.SharedTenant}.Build(),
				Spec: privatev1.ExternalIPPoolSpec_builder{
					Cidrs:    []string{"192.0.2.0/24"},
					IpFamily: privatev1.IPFamily_IP_FAMILY_IPV4,
				}.Build(),
				Status: privatev1.ExternalIPPoolStatus_builder{
					State:     privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_READY,
					Total:     5,
					Available: 5,
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			poolID := createdPool.GetObject().GetId()
			actorContext := auth.ContextWithAuthenticationMethod(
				auth.ContextWithSubject(ctx, &auth.Subject{User: "cluster-auto-ip-actor", Tenant: testTenant}),
				"serviceaccount",
			)

			response, err := server.Create(actorContext, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("deferred-%s", uuid.New()[24:32])}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "acme.templates.caas-capable"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			clusterID := response.GetObject().GetId()
			Expect(response.GetObject().GetSpec().GetAutoExternalIpAttachment()).To(BeTrue())
			Expect(response.GetObject().GetSpec().GetSupportsAutomaticCaasEndpoints()).To(BeTrue())
			Expect(response.GetObject().GetSpec().GetIngressAllocatedAddress()).To(Equal("10.0.10.192"))

			second, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{Object: privatev1.Cluster_builder{
				Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("deferred-second-%s", uuid.New()[24:32])}.Build(),
				Spec: privatev1.ClusterSpec_builder{
					Template: privatev1.ClusterTemplateReference_builder{Id: "acme.templates.caas-capable"}.Build(),
				}.Build(),
			}.Build()}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(second.GetObject().GetSpec().GetIngressAllocatedAddress()).To(Equal("10.0.10.193"),
				"guest ingress allocation was reused within the Subnet")

			autoGroups, err := server.securityGroupsDao.List().SetFilter(fmt.Sprintf(
				"this.metadata.labels['%s'] == '%s' && this.metadata.labels['%s'] == '%s'",
				autoCreatedForLabel, clusterID, autoCreatedKindLabel, "cluster",
			)).Do(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(autoGroups.GetItems()).To(HaveLen(1))
			Expect(autoGroups.GetItems()[0].GetMetadata().GetCreator()).To(Equal(systemCreator))

			eipDao, err := dao.NewGenericDAO[*privatev1.ExternalIP]().SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			filter := fmt.Sprintf("this.metadata.labels['%s'] == '%s'", autoCreatedForLabel, clusterID)
			eipList, err := eipDao.List().SetFilter(filter).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(eipList.GetItems()).To(HaveLen(2))
			endpoints := map[string]bool{}
			for _, eip := range eipList.GetItems() {
				Expect(eip.GetMetadata().GetLabels()[autoCreatedLabel]).To(Equal("true"))
				Expect(eip.GetMetadata().GetLabels()[autoCreatedKindLabel]).To(Equal("cluster"))
				Expect(eip.GetMetadata().GetAnnotations()[ownerReferenceAnnotation]).To(Equal(clusterID))
				Expect(eip.GetSpec().GetPool().GetTenant()).To(Equal(auth.SharedTenant))
				endpoints[eip.GetMetadata().GetLabels()[autoCreatedEndpointLabel]] = true
				actors := queryChangeActors(ctx, "external_ips", "INSERT", eip.GetId())
				Expect(actors).To(HaveLen(1))
				Expect(actors[0]).To(MatchJSON(
					`{"service_account":{"name":"cluster-auto-ip-actor","tenant":"test-tenant"}}`,
				))
			}
			poolActors := queryChangeActors(ctx, "external_ip_pools", "UPDATE", poolID)
			Expect(poolActors).To(HaveLen(2))
			Expect(poolActors[0]).To(MatchJSON(
				`{"service_account":{"name":"cluster-auto-ip-actor","tenant":"test-tenant"}}`,
			))
			Expect(poolActors[1]).To(BeNil(), "the following cluster request has no resolvable actor")
			Expect(endpoints).To(HaveKey("api"))
			Expect(endpoints).To(HaveKey("ingress"))

			eiaDao, err := dao.NewGenericDAO[*privatev1.ExternalIPAttachment]().SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			eiaList, err := eiaDao.List().SetFilter(filter).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(eiaList.GetItems()).To(BeEmpty())

			_, err = server.Delete(ctx, privatev1.ClustersDeleteRequest_builder{Id: clusterID}.Build())
			Expect(err).ToNot(HaveOccurred())
			eipList, err = eipDao.List().SetFilter(filter).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(eipList.GetItems()).To(BeEmpty())
			_, err = server.Delete(ctx, privatev1.ClustersDeleteRequest_builder{Id: second.GetObject().GetId()}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		// newCaasClusterRequest builds a create request for a CaaS-capable
		// template. A non-empty subnetID attaches the Cluster to that Subnet;
		// otherwise the create uses the tenant default networking.
		newCaasClusterRequest := func(name, id, subnetID string) *privatev1.ClustersCreateRequest {
			spec := privatev1.ClusterSpec_builder{
				Template: privatev1.ClusterTemplateReference_builder{Id: "acme.templates.caas-capable"}.Build(),
			}
			if subnetID != "" {
				spec.NetworkAttachment = privatev1.ClusterNetworkAttachment_builder{
					Subnet: privatev1.SubnetLocalReference_builder{Id: subnetID}.Build(),
				}.Build()
			}
			return privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Id:       id,
					Metadata: privatev1.Metadata_builder{Name: name}.Build(),
					Spec:     spec.Build(),
				}.Build(),
			}.Build()
		}

		It("allocates distinct guest ingress addresses for concurrent creates", func() {
			seedExternalIPPool("192.0.2.0/24", 5)

			// Every concurrent create needs its own transaction, so commit the
			// spec's fixtures and stop using the suite transaction.
			Expect(suiteTx.End(ctx)).To(Succeed())
			suiteTx = nil

			type ingressCreateResult struct {
				address string
				err     error
			}
			results := make(chan ingressCreateResult, 2)
			var group sync.WaitGroup
			for index := range 2 {
				group.Add(1)
				go func(index int) {
					defer group.Done()
					defer GinkgoRecover()
					callCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					defer cancel()
					callCtx = jwtSubjectContext(callCtx, &auth.Subject{User: "test-user"})
					tx, txErr := tm.Begin(callCtx)
					if txErr != nil {
						results <- ingressCreateResult{err: txErr}
						return
					}
					txOpen := true
					defer func() {
						if txOpen {
							_ = tx.End(context.Background())
						}
					}()
					callCtx = database.TxManagerIntoContext(database.TxIntoContext(callCtx, tx), tm)
					response, createErr := server.Create(callCtx, newCaasClusterRequest(
						fmt.Sprintf("concurrent-ingress-%d-%s", index, uuid.New()[24:32]), "", ""))
					endErr := tx.End(callCtx)
					txOpen = false
					if createErr == nil {
						createErr = endErr
					}
					result := ingressCreateResult{err: createErr}
					if response != nil {
						result.address = response.GetObject().GetSpec().GetIngressAllocatedAddress()
					}
					results <- result
				}(index)
			}
			group.Wait()
			close(results)
			var addresses []string
			for result := range results {
				Expect(result.err).ToNot(HaveOccurred())
				addresses = append(addresses, result.address)
			}
			Expect(addresses).To(ConsistOf("10.0.10.192", "10.0.10.193"),
				"concurrent creates shared a guest ingress address")
		})

		It("rejects a create when the Subnet's guest ingress range is exhausted and persists nothing", func() {
			seedExternalIPPool("192.0.2.0/24", 5)
			seedSingleIngressSubnet(ctx, "single-ingress-subnet")

			first, err := server.Create(ctx, newCaasClusterRequest(
				fmt.Sprintf("exhaustion-first-%s", uuid.New()[24:32]), "", "single-ingress-subnet"))
			Expect(err).ToNot(HaveOccurred())
			Expect(first.GetObject().GetSpec().GetIngressAllocatedAddress()).To(Equal("10.0.20.14"))

			failedID := uuid.New()
			failedName := fmt.Sprintf("exhaustion-second-%s", uuid.New()[24:32])
			second, err := server.Create(ctx, newCaasClusterRequest(failedName, failedID, "single-ingress-subnet"))
			Expect(second).To(BeNil())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
			Expect(err.Error()).To(ContainSubstring(
				"no eligible guest ingress address remains in Subnet 'single-ingress-subnet'"))

			clustersDao, err := dao.NewGenericDAO[*privatev1.Cluster]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			stored, err := clustersDao.List().
				SetFilter(fmt.Sprintf("this.metadata.name == %q", failedName)).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(stored.GetItems()).To(BeEmpty())

			groups, err := server.securityGroupsDao.List().
				SetFilter(fmt.Sprintf("this.metadata.labels['%s'] == '%s'", autoCreatedForLabel, failedID)).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(groups.GetItems()).To(BeEmpty())

			eips, err := server.externalIPDao.List().
				SetFilter(fmt.Sprintf("this.metadata.labels['%s'] == '%s'", autoCreatedForLabel, failedID)).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(eips.GetItems()).To(BeEmpty())
		})

		It("reuses the committed ingress address when a create with a caller-supplied ID is retried after a lost acknowledgment", func() {
			seedExternalIPPool("192.0.2.0/24", 5)
			clusterID := uuid.New()
			request := newCaasClusterRequest(fmt.Sprintf("lost-ack-%s", uuid.New()[24:32]), clusterID, "")

			first, err := server.Create(ctx, request)
			Expect(err).ToNot(HaveOccurred())
			Expect(first.GetObject().GetSpec().GetIngressAllocatedAddress()).To(Equal("10.0.10.192"))
			Expect(suiteTx.End(ctx)).To(Succeed())
			suiteTx = nil

			// The caller lost the response and retries the same request. Recovery
			// depends on a stable caller-supplied ID: Create generates a fresh ID
			// when the request omits one, so replaying an ID-less request is a new
			// allocation and cannot be matched to the committed Cluster. With the
			// same ID, the retry is refused as a duplicate, the committed Cluster
			// is read back with the same address, and no second address is
			// consumed.
			callCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			callCtx = jwtSubjectContext(callCtx, &auth.Subject{User: "test-user"})

			retryTx, err := tm.Begin(callCtx)
			Expect(err).ToNot(HaveOccurred())
			retryOpen := true
			DeferCleanup(func() {
				if retryOpen {
					_ = retryTx.End(context.Background())
				}
			})
			retryCtx := database.TxManagerIntoContext(database.TxIntoContext(callCtx, retryTx), tm)
			_, err = server.Create(retryCtx, request)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.AlreadyExists))
			Expect(retryTx.End(retryCtx)).To(Succeed())
			retryOpen = false

			readTx, err := tm.Begin(callCtx)
			Expect(err).ToNot(HaveOccurred())
			readOpen := true
			DeferCleanup(func() {
				if readOpen {
					_ = readTx.End(context.Background())
				}
			})
			readCtx := database.TxManagerIntoContext(database.TxIntoContext(callCtx, readTx), tm)
			stored, err := server.Get(readCtx, privatev1.ClustersGetRequest_builder{Id: clusterID}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(stored.GetObject().GetSpec().GetIngressAllocatedAddress()).To(Equal("10.0.10.192"))

			other, err := server.Create(readCtx, newCaasClusterRequest(
				fmt.Sprintf("lost-ack-other-%s", uuid.New()[24:32]), "", ""))
			Expect(err).ToNot(HaveOccurred())
			Expect(other.GetObject().GetSpec().GetIngressAllocatedAddress()).To(Equal("10.0.10.193"))
			Expect(readTx.End(readCtx)).To(Succeed())
			readOpen = false
		})

		It("returns AlreadyExists for a retried create that used the last ingress address", func() {
			seedExternalIPPool("192.0.2.0/24", 5)
			seedSingleIngressSubnet(ctx, "retry-last-ingress-subnet")
			clusterID := uuid.New()
			name := fmt.Sprintf("last-ingress-%s", uuid.New()[24:32])

			first, err := server.Create(ctx, newCaasClusterRequest(name, clusterID, "retry-last-ingress-subnet"))
			Expect(err).ToNot(HaveOccurred())
			Expect(first.GetObject().GetSpec().GetIngressAllocatedAddress()).To(Equal("10.0.20.14"))

			// The caller lost the response and retries. The Subnet has no ingress
			// address left, so the retry must be refused as a duplicate before the
			// candidate preparation allocates an address or a SecurityGroup.
			retried, err := server.Create(ctx, newCaasClusterRequest(name, clusterID, "retry-last-ingress-subnet"))
			Expect(retried).To(BeNil())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.AlreadyExists))
			Expect(err.Error()).To(ContainSubstring(clusterID))

			groups, err := server.securityGroupsDao.List().
				SetFilter(fmt.Sprintf("this.metadata.labels['%s'] == '%s'", autoCreatedForLabel, clusterID)).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(groups.GetItems()).To(HaveLen(1))
		})

		It("returns AlreadyExists for an ID-less retry that used the last ingress address", func() {
			seedExternalIPPool("192.0.2.0/24", 5)
			seedSingleIngressSubnet(ctx, "idless-retry-subnet")
			name := fmt.Sprintf("idless-retry-%s", uuid.New()[24:32])

			first, err := server.Create(ctx, newCaasClusterRequest(name, "", "idless-retry-subnet"))
			Expect(err).ToNot(HaveOccurred())
			Expect(first.GetObject().GetSpec().GetIngressAllocatedAddress()).To(Equal("10.0.20.14"))

			// The retry carries no identifier, so the server assigns a fresh one
			// and the identifier check cannot match it. The tenant, project and
			// name must report the duplicate instead of the exhausted Subnet.
			retried, err := server.Create(ctx, newCaasClusterRequest(name, "", "idless-retry-subnet"))
			Expect(retried).To(BeNil())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.AlreadyExists))
			Expect(err.Error()).To(ContainSubstring(name))
		})

		It("re-checks for a committed duplicate after taking the guest ingress allocation lock", func() {
			seedExternalIPPool("192.0.2.0/24", 5)
			seedSingleIngressSubnet(ctx, "lock-recheck-subnet")
			clusterID := uuid.New()
			name := fmt.Sprintf("lock-recheck-%s", uuid.New()[24:32])

			first, err := server.Create(ctx, newCaasClusterRequest(name, clusterID, "lock-recheck-subnet"))
			Expect(err).ToNot(HaveOccurred())
			Expect(first.GetObject().GetSpec().GetIngressAllocatedAddress()).To(Equal("10.0.20.14"))

			// Reproduce a retry whose duplicate check ran before the first create
			// committed: it reaches the locked allocation with the same
			// caller-supplied ID. The Subnet has no ingress address left, so only
			// the locked check can report the duplicate instead of exhaustion.
			candidate := privatev1.Cluster_builder{
				Id:       clusterID,
				Metadata: privatev1.Metadata_builder{Name: name, Tenant: testTenant}.Build(),
				Spec: privatev1.ClusterSpec_builder{
					SupportsAutomaticCaasEndpoints: true,
					NetworkAttachment: privatev1.ClusterNetworkAttachment_builder{
						Subnet: privatev1.SubnetLocalReference_builder{Id: "lock-recheck-subnet"}.Build(),
					}.Build(),
				}.Build(),
			}.Build()
			err = server.prepareAutomaticClusterNetworking(ctx, candidate)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.AlreadyExists))
			Expect(err.Error()).To(ContainSubstring(clusterID))
		})

		It("holds the guest ingress address until the Cluster record is gone, then reuses it", func() {
			seedExternalIPPool("192.0.2.0/24", 5)
			seedSingleIngressSubnet(ctx, "release-ingress-subnet")

			first, err := server.Create(ctx, newCaasClusterRequest(
				fmt.Sprintf("release-first-%s", uuid.New()[24:32]), "", "release-ingress-subnet"))
			Expect(err).ToNot(HaveOccurred())
			Expect(first.GetObject().GetSpec().GetIngressAllocatedAddress()).To(Equal("10.0.20.14"))
			clusterID := first.GetObject().GetId()

			_, err = server.Delete(ctx, privatev1.ClustersDeleteRequest_builder{Id: clusterID}.Build())
			Expect(err).ToNot(HaveOccurred())

			// The Cluster record still exists with its finalizer, so its
			// address stays claimed.
			blockedName := fmt.Sprintf("release-blocked-%s", uuid.New()[24:32])
			blocked, err := server.Create(ctx, newCaasClusterRequest(blockedName, "", "release-ingress-subnet"))
			Expect(blocked).To(BeNil())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))

			// Removing the last finalizer removes the record; only then is the
			// address free for another Cluster.
			clustersDao, err := dao.NewGenericDAO[*privatev1.Cluster]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			stored, err := clustersDao.Get().SetId(clusterID).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			stored.GetObject().GetMetadata().SetFinalizers(nil)
			_, err = clustersDao.Update().SetObject(stored.GetObject()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			reused, err := server.Create(ctx, newCaasClusterRequest(
				fmt.Sprintf("release-reused-%s", uuid.New()[24:32]), "", "release-ingress-subnet"))
			Expect(err).ToNot(HaveOccurred())
			Expect(reused.GetObject().GetSpec().GetIngressAllocatedAddress()).To(Equal("10.0.20.14"))

			blockedStored, err := clustersDao.List().
				SetFilter(fmt.Sprintf("this.metadata.name == %q", blockedName)).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(blockedStored.GetItems()).To(BeEmpty())
		})

		It("refuses a cluster whose two automatic ExternalIPs exceed the external-IP limit and writes nothing", func() {
			// A tenant override below the two addresses a cluster with automatic endpoints
			// creates, so the create's full effect, the cluster and its two addresses,
			// cannot fit:
			insertQuotaLimit(testTenant, "", "network.external_ips", 1)

			poolDao, err := dao.NewGenericDAO[*privatev1.ExternalIPPool]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			pool, err := poolDao.Create().SetObject(privatev1.ExternalIPPool_builder{
				Id:       "quota-auto-eip-pool",
				Metadata: privatev1.Metadata_builder{Name: "quota-auto-eip-pool", Tenant: auth.SharedTenant}.Build(),
				Spec: privatev1.ExternalIPPoolSpec_builder{
					Cidrs: []string{"192.0.2.0/24"}, IpFamily: privatev1.IPFamily_IP_FAMILY_IPV4,
				}.Build(),
				Status: privatev1.ExternalIPPoolStatus_builder{
					State:     privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_READY,
					Total:     5,
					Available: 5,
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			name := fmt.Sprintf("quota-eip-%s", uuid.New()[24:32])
			response, createErr := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{Name: name}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "acme.templates.caas-capable"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(response).To(BeNil())
			_, failure := quotaFailure(createErr)
			Expect(failure.GetScope()).To(Equal(publicv1.QuotaScope_QUOTA_SCOPE_TENANT))
			Expect(failure.GetDimension()).To(Equal("network.external_ips"))
			Expect(failure.GetLimit()).To(Equal(int64(1)))
			Expect(failure.GetUsage()).To(Equal(int64(0)))

			// The refusal wrote nothing: no cluster, no automatic address, and the pool
			// kept its capacity:
			clustersDao, err := dao.NewGenericDAO[*privatev1.Cluster]().SetLogger(logger).SetTenancyLogic(tenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			stored, err := clustersDao.List().SetFilter(fmt.Sprintf("this.metadata.name == %q", name)).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(stored.GetItems()).To(BeEmpty())
			eips, err := server.externalIPDao.List().SetFilter(
				fmt.Sprintf("this.metadata.labels['%s'] == 'true'", autoCreatedLabel)).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(eips.GetItems()).To(BeEmpty())
			after, err := poolDao.Get().SetId(pool.GetObject().GetId()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(after.GetObject().GetStatus().GetAvailable()).To(Equal(int64(5)))
			Expect(after.GetObject().GetStatus().GetAllocated()).To(Equal(int64(0)))
		})

		It("creates a cluster whose two automatic ExternalIPs exactly fit the external-IP limit", func() {
			// The limit covers exactly the two addresses this create writes. The automatic
			// addresses must count once, through their own rows, so the create fits. If the
			// addresses counted twice, once through their rows and once through the cluster's
			// unconverted ask, this create would be refused at usage 4:
			insertQuotaLimit(testTenant, "", "network.external_ips", 2)

			poolDao, err := dao.NewGenericDAO[*privatev1.ExternalIPPool]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = poolDao.Create().SetObject(privatev1.ExternalIPPool_builder{
				Id:       "quota-auto-eip-fit-pool",
				Metadata: privatev1.Metadata_builder{Name: "quota-auto-eip-fit-pool", Tenant: auth.SharedTenant}.Build(),
				Spec: privatev1.ExternalIPPoolSpec_builder{
					Cidrs: []string{"192.0.2.0/24"}, IpFamily: privatev1.IPFamily_IP_FAMILY_IPV4,
				}.Build(),
				Status: privatev1.ExternalIPPoolStatus_builder{
					State:     privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_READY,
					Total:     5,
					Available: 5,
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			response, createErr := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{Name: "quota-eip-fits"}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "acme.templates.caas-capable"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(createErr).ToNot(HaveOccurred())
			Expect(response.GetObject().GetSpec().GetAutoExternalIpAttachment()).To(BeTrue())

			// A second such cluster no longer fits, and the refusal reports the two
			// addresses the tenant really holds, not four:
			_, secondErr := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{Name: "quota-eip-fits-2"}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "acme.templates.caas-capable"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			_, failure := quotaFailure(secondErr)
			Expect(failure.GetDimension()).To(Equal("network.external_ips"))
			Expect(failure.GetUsage()).To(Equal(int64(2)))
			Expect(failure.GetAdded()).To(Equal(int64(2)))
		})

		It("counts a named project's automatic ExternalIPs under that project", func() {
			projectsDao, err := dao.NewGenericDAO[*privatev1.Project]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = projectsDao.Create().SetObject(privatev1.Project_builder{
				Metadata: privatev1.Metadata_builder{Name: "team", Tenant: testTenant}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			poolDao, err := dao.NewGenericDAO[*privatev1.ExternalIPPool]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = poolDao.Create().SetObject(privatev1.ExternalIPPool_builder{
				Id:       "quota-auto-eip-project-pool",
				Metadata: privatev1.Metadata_builder{Name: "quota-auto-eip-project-pool", Tenant: auth.SharedTenant}.Build(),
				Spec: privatev1.ExternalIPPoolSpec_builder{
					Cidrs: []string{"192.0.2.0/24"}, IpFamily: privatev1.IPFamily_IP_FAMILY_IPV4,
				}.Build(),
				Status: privatev1.ExternalIPPoolStatus_builder{
					State:     privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_READY,
					Total:     5,
					Available: 5,
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			response, createErr := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "quota-eip-project", Tenant: testTenant, Project: "team",
					}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "acme.templates.caas-capable"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(createErr).ToNot(HaveOccurred())
			Expect(response.GetObject().GetSpec().GetAutoExternalIpAttachment()).To(BeTrue())

			usageServer, err := NewQuotaUsageServer().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			usage, err := usageServer.Get(ctx, publicv1.QuotaUsageGetRequest_builder{
				Tenant: testTenant,
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			findProject := func(name string) *publicv1.QuotaUsageProject {
				for _, project := range usage.GetReport().GetProjects() {
					if project.GetProject() == name {
						return project
					}
				}
				return nil
			}
			findDimension := func(
				project *publicv1.QuotaUsageProject, name string,
			) *publicv1.QuotaUsageDimension {
				for _, dimension := range project.GetDimensions() {
					if dimension.GetDimension() == name {
						return dimension
					}
				}
				return nil
			}

			// The two automatic addresses count in the cluster's project, so the
			// project's external-IP limit binds them:
			team := findProject("team")
			Expect(team).ToNot(BeNil())
			teamAddresses := findDimension(team, "network.external_ips")
			Expect(teamAddresses).ToNot(BeNil())
			Expect(teamAddresses.GetUsage()).To(Equal(int64(2)))

			// The default project holds none of them:
			defaultProject := findProject("")
			Expect(defaultProject).ToNot(BeNil())
			Expect(findDimension(defaultProject, "network.external_ips")).To(BeNil())
		})

		It("keeps automatic ExternalIPs while an attachment finalizer holds public deletion", func() {
			poolDao, err := dao.NewGenericDAO[*privatev1.ExternalIPPool]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).NotTo(HaveOccurred())
			_, err = poolDao.Create().SetObject(privatev1.ExternalIPPool_builder{
				Metadata: privatev1.Metadata_builder{Tenant: auth.SharedTenant}.Build(),
				Spec: privatev1.ExternalIPPoolSpec_builder{
					Cidrs: []string{"198.51.100.0/24"}, IpFamily: privatev1.IPFamily_IP_FAMILY_IPV4,
				}.Build(),
				Status: privatev1.ExternalIPPoolStatus_builder{
					State: privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_READY, Total: 5, Available: 5,
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).NotTo(HaveOccurred())

			created, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{Object: privatev1.Cluster_builder{
				Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("dns-hold-%s", uuid.New()[24:32])}.Build(),
				Spec: privatev1.ClusterSpec_builder{
					Template: privatev1.ClusterTemplateReference_builder{Id: "osac.templates.ocp_small"}.Build(),
				}.Build(),
			}.Build()}.Build())
			Expect(err).NotTo(HaveOccurred())
			clusterID := created.GetObject().GetId()
			eipFilter := fmt.Sprintf("this.metadata.labels['%s'] == '%s'", autoCreatedForLabel, clusterID)
			eips, err := server.externalIPDao.List().SetFilter(eipFilter).Do(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(eips.GetItems()).To(HaveLen(2))
			var apiEIP *privatev1.ExternalIP
			for _, item := range eips.GetItems() {
				if item.GetMetadata().GetLabels()[autoCreatedEndpointLabel] == "api" {
					apiEIP = item
				}
			}
			Expect(apiEIP).NotTo(BeNil())

			attachment, err := server.externalIPAttachmentDao.Create().SetObject(privatev1.ExternalIPAttachment_builder{
				Metadata: privatev1.Metadata_builder{
					Name:    fmt.Sprintf("dns-hold-%s", uuid.New()[24:32]),
					Tenant:  created.GetObject().GetMetadata().GetTenant(),
					Creator: systemCreator,
					Labels: map[string]string{
						autoCreatedLabel:         "true",
						autoCreatedForLabel:      clusterID,
						autoCreatedEndpointLabel: "api",
					},
					Finalizers: []string{finalizers.Controller},
				}.Build(),
				Spec: privatev1.ExternalIPAttachmentSpec_builder{
					ExternalIp:     privatev1.ExternalIPLocalReference_builder{Id: apiEIP.GetId()}.Build(),
					Cluster:        privatev1.ClusterLocalReference_builder{Id: clusterID}.Build(),
					TargetEndpoint: privatev1.ExternalIPAttachmentEndpoint_EXTERNAL_IP_ATTACHMENT_ENDPOINT_API,
				}.Build(),
				Status: privatev1.ExternalIPAttachmentStatus_builder{
					State: privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_PENDING,
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).NotTo(HaveOccurred())

			publicServer := &ClustersServer{private: server, logger: logger, outMapper: publicClustersOutMapper()}
			actorContext := auth.ContextWithAuthenticationMethod(
				auth.ContextWithSubject(ctx, &auth.Subject{User: "cluster-eip-cleanup-actor", Tenant: testTenant}),
				"serviceaccount",
			)
			_, err = publicServer.Delete(actorContext, publicv1.ClustersDeleteRequest_builder{Id: clusterID}.Build())
			Expect(err).NotTo(HaveOccurred())
			attachmentActors := queryChangeActors(ctx, "external_ip_attachments", "UPDATE", attachment.GetObject().GetId())
			Expect(attachmentActors).ToNot(BeEmpty())
			for _, actor := range attachmentActors {
				Expect(actor).To(MatchJSON(
					`{"service_account":{"name":"cluster-eip-cleanup-actor","tenant":"test-tenant"}}`,
				))
			}

			storedAttachment, err := server.externalIPAttachmentDao.Get().SetId(attachment.GetObject().GetId()).Do(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(storedAttachment.GetObject().GetMetadata().HasDeletionTimestamp()).To(BeTrue())
			Expect(storedAttachment.GetObject().GetMetadata().GetFinalizers()).To(ContainElement(
				finalizers.Controller))

			storedIP, err := server.externalIPDao.Get().SetId(apiEIP.GetId()).Do(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(storedIP.GetObject().GetMetadata().HasDeletionTimestamp()).To(BeFalse(),
				"the attached IP remains allocated while its attachment finalizer is present")
		})

		It("leaves the CI template automatic-access setting unchanged", func() {
			response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("ci-%s", uuid.New()[24:32])}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "osac.templates.ocp_ci_small"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetSpec().GetAutoExternalIpAttachment()).To(BeFalse())
		})

		It("Preserves direct add-on operators through create and get", func() {
			operators := []*privatev1.AddOnOperatorReference{
				privatev1.AddOnOperatorReference_builder{Id: "operator-1", Name: "operator-one"}.Build(),
				privatev1.AddOnOperatorReference_builder{Id: "operator-2", Name: "operator-two"}.Build(),
			}

			createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.New()[24:32])}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template:       privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
						AddOnOperators: privatev1.AddOnOperatorReferenceList_builder{Items: operators}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			getResponse, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{
				Id: createResponse.GetObject().GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			storedOperators := getResponse.GetObject().GetSpec().GetAddOnOperators().GetItems()
			Expect(storedOperators).To(HaveLen(len(operators)))
			for i, operator := range operators {
				Expect(storedOperators[i].GetId()).To(Equal(operator.GetId()))
				Expect(storedOperators[i].GetName()).To(Equal(operator.GetName()))
				Expect(storedOperators[i].GetShared()).To(BeTrue())
				Expect(storedOperators[i].GetProject()).To(BeEmpty())
			}
		})

		It("resolves a name-only add-on operator reference during create", func() {
			createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.New()[24:32])}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
						AddOnOperators: privatev1.AddOnOperatorReferenceList_builder{
							Items: []*privatev1.AddOnOperatorReference{
								privatev1.AddOnOperatorReference_builder{Name: "operator-one"}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			operator := createResponse.GetObject().GetSpec().GetAddOnOperators().GetItems()[0]
			Expect(operator.GetId()).To(Equal("operator-1"))
			Expect(operator.GetName()).To(Equal("operator-one"))
		})

		It("resolves transitive dependencies and deduplicates shared dependencies", func() {
			dependency := newTestAddOnOperator("operator-dependency", "operator-dependency", true)
			seedAddOnOperatorObject(ctx, dependency)

			first := newTestAddOnOperator("operator-first", "operator-first", true)
			first.SetDependencies([]*privatev1.AddOnOperatorLocalReference{
				privatev1.AddOnOperatorLocalReference_builder{Id: dependency.GetId()}.Build(),
			})
			seedAddOnOperatorObject(ctx, first)

			second := newTestAddOnOperator("operator-second", "operator-second", true)
			second.SetDependencies([]*privatev1.AddOnOperatorLocalReference{
				privatev1.AddOnOperatorLocalReference_builder{Id: dependency.GetId()}.Build(),
			})
			seedAddOnOperatorObject(ctx, second)

			object, err := createClusterWithAddOnOperators(ctx, server, []*privatev1.AddOnOperatorReference{
				privatev1.AddOnOperatorReference_builder{Id: first.GetId()}.Build(),
				privatev1.AddOnOperatorReference_builder{Id: second.GetId()}.Build(),
			})
			Expect(err).ToNot(HaveOccurred())

			ids := make([]string, 0, len(object.GetSpec().GetAddOnOperators().GetItems()))
			for _, operator := range object.GetSpec().GetAddOnOperators().GetItems() {
				ids = append(ids, operator.GetId())
			}
			Expect(ids).To(ConsistOf(first.GetId(), second.GetId(), dependency.GetId()))
		})

		It("rejects cluster creation when the expanded dependency closure exceeds the operator limit", func() {
			dependency := newTestAddOnOperator("operator-expansion-limit-dependency", "operator-expansion-limit-dependency", true)
			dependencyIDs := make([]string, 0, maxClusterAddOnOperators-1)
			for i := range maxClusterAddOnOperators - 1 {
				dependencyID := fmt.Sprintf("operator-expansion-limit-leaf-%d", i)
				seedAddOnOperatorObject(ctx, newTestAddOnOperator(dependencyID, dependencyID, true))
				dependencyIDs = append(dependencyIDs, dependencyID)
			}
			seedAddOnOperatorObject(ctx, dependency)

			root := newTestAddOnOperator("operator-expansion-limit-root", "operator-expansion-limit-root", true)
			root.SetDependencies([]*privatev1.AddOnOperatorLocalReference{
				privatev1.AddOnOperatorLocalReference_builder{Id: dependency.GetId()}.Build(),
			})
			seedAddOnOperatorObject(ctx, root)

			operatorServer, err := NewPrivateAddOnOperatorsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			dependencies := make([]*privatev1.AddOnOperatorLocalReference, 0, len(dependencyIDs))
			for _, dependencyID := range dependencyIDs {
				dependencies = append(dependencies,
					privatev1.AddOnOperatorLocalReference_builder{Id: dependencyID}.Build())
			}
			_, err = operatorServer.Update(ctx, privatev1.AddOnOperatorsUpdateRequest_builder{
				Object: privatev1.AddOnOperator_builder{
					Id:           dependency.GetId(),
					Dependencies: dependencies,
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"dependencies"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			_, err = createClusterWithAddOnOperators(ctx, server, []*privatev1.AddOnOperatorReference{
				privatev1.AddOnOperatorReference_builder{Id: root.GetId()}.Build(),
			})
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("maximum of 32 operators"))
		})

		It("allows requested roots that overlap the dependency closure", func() {
			rootIDs := make([]string, 0, maxClusterAddOnOperators)
			for i := range maxClusterAddOnOperators {
				operatorID := fmt.Sprintf("operator-overlapping-root-%d", i)
				rootIDs = append(rootIDs, operatorID)
			}
			for i, operatorID := range rootIDs {
				operator := newTestAddOnOperator(operatorID, operatorID, true)
				if i == 0 {
					operator.SetDependencies([]*privatev1.AddOnOperatorLocalReference{
						privatev1.AddOnOperatorLocalReference_builder{Id: rootIDs[1]}.Build(),
					})
				}
				seedAddOnOperatorObject(ctx, operator)
			}

			object, err := createClusterWithAddOnOperators(ctx, server, func() []*privatev1.AddOnOperatorReference {
				refs := make([]*privatev1.AddOnOperatorReference, 0, len(rootIDs))
				for _, rootID := range rootIDs {
					refs = append(refs, privatev1.AddOnOperatorReference_builder{Id: rootID}.Build())
				}
				return refs
			}())
			Expect(err).ToNot(HaveOccurred())
			resolvedIDs := make([]string, 0, len(object.GetSpec().GetAddOnOperators().GetItems()))
			for _, operator := range object.GetSpec().GetAddOnOperators().GetItems() {
				resolvedIDs = append(resolvedIDs, operator.GetId())
			}
			Expect(resolvedIDs).To(ConsistOf(rootIDs))
		})

		It("keeps existing cluster snapshots when dependency edges change", func() {
			first := newTestAddOnOperator("operator-snapshot-first", "operator-snapshot-first", true)
			second := newTestAddOnOperator("operator-snapshot-second", "operator-snapshot-second", true)
			root := newTestAddOnOperator("operator-snapshot-root", "operator-snapshot-root", true)
			root.SetDependencies([]*privatev1.AddOnOperatorLocalReference{
				privatev1.AddOnOperatorLocalReference_builder{Id: first.GetId()}.Build(),
			})
			seedAddOnOperatorObject(ctx, first)
			seedAddOnOperatorObject(ctx, second)
			seedAddOnOperatorObject(ctx, root)

			firstCluster, err := createClusterWithAddOnOperators(ctx, server, []*privatev1.AddOnOperatorReference{
				privatev1.AddOnOperatorReference_builder{Id: root.GetId()}.Build(),
			})
			Expect(err).ToNot(HaveOccurred())

			operatorServer, err := NewPrivateAddOnOperatorsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = operatorServer.Update(ctx, privatev1.AddOnOperatorsUpdateRequest_builder{
				Object: privatev1.AddOnOperator_builder{
					Id: root.GetId(),
					Dependencies: []*privatev1.AddOnOperatorLocalReference{
						privatev1.AddOnOperatorLocalReference_builder{Id: second.GetId()}.Build(),
					},
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"dependencies"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			secondCluster, err := createClusterWithAddOnOperators(ctx, server, []*privatev1.AddOnOperatorReference{
				privatev1.AddOnOperatorReference_builder{Id: root.GetId()}.Build(),
			})
			Expect(err).ToNot(HaveOccurred())

			firstIDs := make([]string, 0, len(firstCluster.GetSpec().GetAddOnOperators().GetItems()))
			for _, operator := range firstCluster.GetSpec().GetAddOnOperators().GetItems() {
				firstIDs = append(firstIDs, operator.GetId())
			}
			secondIDs := make([]string, 0, len(secondCluster.GetSpec().GetAddOnOperators().GetItems()))
			for _, operator := range secondCluster.GetSpec().GetAddOnOperators().GetItems() {
				secondIDs = append(secondIDs, operator.GetId())
			}
			Expect(firstIDs).To(ConsistOf(root.GetId(), first.GetId()))
			Expect(secondIDs).To(ConsistOf(root.GetId(), second.GetId()))
		})

		It("rejects circular dependencies", func() {
			first := newTestAddOnOperator("operator-cycle-a", "operator-cycle-a", true)
			first.SetDependencies([]*privatev1.AddOnOperatorLocalReference{
				privatev1.AddOnOperatorLocalReference_builder{Id: "operator-cycle-b"}.Build(),
			})
			second := newTestAddOnOperator("operator-cycle-b", "operator-cycle-b", true)
			second.SetDependencies([]*privatev1.AddOnOperatorLocalReference{
				privatev1.AddOnOperatorLocalReference_builder{Id: first.GetId()}.Build(),
			})
			seedAddOnOperatorObject(ctx, first)
			seedAddOnOperatorObject(ctx, second)

			_, err := createClusterWithAddOnOperators(ctx, server, []*privatev1.AddOnOperatorReference{
				privatev1.AddOnOperatorReference_builder{Id: first.GetId()}.Build(),
			})
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("dependency cycle detected"))
		})

		It("rejects mutually exclusive operators", func() {
			first := newTestAddOnOperator("operator-exclusion-a", "operator-exclusion-a", true)
			first.SetExclusions([]*privatev1.AddOnOperatorLocalReference{
				privatev1.AddOnOperatorLocalReference_builder{Id: "operator-exclusion-b"}.Build(),
			})
			second := newTestAddOnOperator("operator-exclusion-b", "operator-exclusion-b", true)
			seedAddOnOperatorObject(ctx, first)
			seedAddOnOperatorObject(ctx, second)

			_, err := createClusterWithAddOnOperators(ctx, server, []*privatev1.AddOnOperatorReference{
				privatev1.AddOnOperatorReference_builder{Id: first.GetId()}.Build(),
				privatev1.AddOnOperatorReference_builder{Id: second.GetId()}.Build(),
			})
			Expect(err).To(HaveOccurred())
			expectAddOnOperatorFieldViolation(err, "spec.add_on_operators.items[0]")
			Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring(first.GetId()))
			Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring(second.GetId()))
		})

		It("rejects an exclusion declared by either selected operator", func() {
			first := newTestAddOnOperator("operator-reverse-exclusion-a", "operator-reverse-exclusion-a", true)
			second := newTestAddOnOperator("operator-reverse-exclusion-b", "operator-reverse-exclusion-b", true)
			second.SetExclusions([]*privatev1.AddOnOperatorLocalReference{
				privatev1.AddOnOperatorLocalReference_builder{Id: first.GetId()}.Build(),
			})
			seedAddOnOperatorObject(ctx, first)
			seedAddOnOperatorObject(ctx, second)

			_, err := createClusterWithAddOnOperators(ctx, server, []*privatev1.AddOnOperatorReference{
				privatev1.AddOnOperatorReference_builder{Id: first.GetId()}.Build(),
				privatev1.AddOnOperatorReference_builder{Id: second.GetId()}.Build(),
			})
			Expect(err).To(HaveOccurred())
			expectAddOnOperatorFieldViolation(err, "spec.add_on_operators.items[1]")
		})

		It("rejects an operator below its minimum cluster version", func() {
			operator := newTestAddOnOperator("operator-versioned", "operator-versioned", true)
			operator.SetMinOcpVersion("4.18.0")
			seedAddOnOperatorObject(ctx, operator)

			_, err := createClusterWithAddOnOperators(ctx, server, []*privatev1.AddOnOperatorReference{
				privatev1.AddOnOperatorReference_builder{Id: operator.GetId()}.Build(),
			})
			Expect(err).To(HaveOccurred())
			expectAddOnOperatorFieldViolation(err, "spec.add_on_operators.items[0]")
			Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("4.18.0"))
		})

		It("rejects an operator above its maximum cluster version", func() {
			operator := newTestAddOnOperator("operator-versioned-max", "operator-versioned-max", true)
			operator.SetMaxOcpVersion("4.16.0")
			seedAddOnOperatorObject(ctx, operator)

			_, err := createClusterWithAddOnOperators(ctx, server, []*privatev1.AddOnOperatorReference{
				privatev1.AddOnOperatorReference_builder{Id: operator.GetId()}.Build(),
			})
			Expect(err).To(HaveOccurred())
			expectAddOnOperatorFieldViolation(err, "spec.add_on_operators.items[0]")
			Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("4.16.0"))
		})

		It("accepts an operator at inclusive cluster version bounds", func() {
			operator := newTestAddOnOperator("operator-version-bound", "operator-version-bound", true)
			operator.SetMinOcpVersion("4.17.0")
			operator.SetMaxOcpVersion("4.17.0")
			seedAddOnOperatorObject(ctx, operator)

			_, err := createClusterWithAddOnOperators(ctx, server, []*privatev1.AddOnOperatorReference{
				privatev1.AddOnOperatorReference_builder{Id: operator.GetId()}.Build(),
			})
			Expect(err).ToNot(HaveOccurred())
		})

		It("rejects an unpublished operator", func() {
			operator := newTestAddOnOperator("operator-unpublished", "operator-unpublished", false)
			seedAddOnOperatorObject(ctx, operator)

			_, err := createClusterWithAddOnOperators(ctx, server, []*privatev1.AddOnOperatorReference{
				privatev1.AddOnOperatorReference_builder{Id: operator.GetId()}.Build(),
			})
			Expect(err).To(HaveOccurred())
			expectAddOnOperatorFieldViolation(err, "spec.add_on_operators.items[0]")
			Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("not published"))
		})

		It("accepts and canonicalizes an unpublished dependency", func() {
			dependency := newTestAddOnOperator("operator-unpublished-dependency", "operator-unpublished-dependency", false)
			seedAddOnOperatorObject(ctx, dependency)
			root := newTestAddOnOperator("operator-with-unpublished-dependency", "operator-with-unpublished-dependency", true)
			root.SetDependencies([]*privatev1.AddOnOperatorLocalReference{
				privatev1.AddOnOperatorLocalReference_builder{Id: dependency.GetId()}.Build(),
			})
			seedAddOnOperatorObject(ctx, root)

			object, err := createClusterWithAddOnOperators(ctx, server, []*privatev1.AddOnOperatorReference{
				privatev1.AddOnOperatorReference_builder{Id: root.GetId()}.Build(),
			})
			Expect(err).ToNot(HaveOccurred())
			operators := object.GetSpec().GetAddOnOperators().GetItems()
			Expect(operators).To(HaveLen(2))
			Expect(operators[0].GetId()).To(Equal(dependency.GetId()))
			Expect(operators[0].GetName()).To(Equal(dependency.GetMetadata().GetName()))
			Expect(operators[1].GetId()).To(Equal(root.GetId()))
			Expect(operators[1].GetName()).To(Equal(root.GetMetadata().GetName()))
		})

		It("rejects an operator reference whose id and name disagree", func() {
			operator := newTestAddOnOperator("operator-id-name", "operator-id-name", true)
			seedAddOnOperatorObject(ctx, operator)

			_, err := createClusterWithAddOnOperators(ctx, server, []*privatev1.AddOnOperatorReference{
				privatev1.AddOnOperatorReference_builder{
					Id:   operator.GetId(),
					Name: "different-name",
				}.Build(),
			})
			Expect(err).To(HaveOccurred())
			expectAddOnOperatorFieldViolation(err, "spec.add_on_operators.items[0]")
			Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("id and name"))
		})

		It("honors an explicit shared scope for an operator name", func() {
			shared := newTestAddOnOperator("operator-shared", "same-operator-name", true)
			seedAddOnOperatorObject(ctx, shared)

			local := newTestAddOnOperator("operator-local", "same-operator-name", true)
			local.GetMetadata().SetTenant(testTenant)
			seedAddOnOperatorObject(ctx, local)

			object, err := createClusterWithAddOnOperators(ctx, server, []*privatev1.AddOnOperatorReference{
				privatev1.AddOnOperatorReference_builder{Name: "same-operator-name", Shared: true}.Build(),
			})
			Expect(err).ToNot(HaveOccurred())
			Expect(object.GetSpec().GetAddOnOperators().GetItems()).To(HaveLen(1))
			resolved := object.GetSpec().GetAddOnOperators().GetItems()[0]
			Expect(resolved.GetId()).To(Equal(shared.GetId()))
			Expect(resolved.GetName()).To(Equal(shared.GetMetadata().GetName()))
			Expect(resolved.GetShared()).To(BeTrue())
			Expect(resolved.GetProject()).To(Equal(shared.GetMetadata().GetProject()))

			updateResponse, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: privatev1.Cluster_builder{
					Id: object.GetId(),
					Spec: privatev1.ClusterSpec_builder{
						AddOnOperators: privatev1.AddOnOperatorReferenceList_builder{
							Items: []*privatev1.AddOnOperatorReference{
								privatev1.AddOnOperatorReference_builder{
									Name:   shared.GetMetadata().GetName(),
									Shared: true,
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.add_on_operators"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetSpec().GetAddOnOperators().GetItems()).To(HaveLen(1))
			Expect(updateResponse.GetObject().GetSpec().GetAddOnOperators().GetItems()[0].GetShared()).To(BeTrue())
		})

		It("resolves an unscoped shared operator name from a non-default project", func() {
			operator := newTestAddOnOperator("operator-project-scope", "operator-project-scope", true)
			seedAddOnOperatorObject(ctx, operator)
			projectsDAO, err := dao.NewGenericDAO[*privatev1.Project]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = projectsDAO.Create().SetObject(privatev1.Project_builder{
				Metadata: privatev1.Metadata_builder{Name: "workloads", Tenant: testTenant}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{
						Name:    fmt.Sprintf("test-%s", uuid.New()[24:32]),
						Project: "workloads",
					}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
						AddOnOperators: privatev1.AddOnOperatorReferenceList_builder{
							Items: []*privatev1.AddOnOperatorReference{
								privatev1.AddOnOperatorReference_builder{Name: operator.GetMetadata().GetName()}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetSpec().GetAddOnOperators().GetItems()).To(HaveLen(1))
			Expect(response.GetObject().GetSpec().GetAddOnOperators().GetItems()[0].GetId()).To(Equal(operator.GetId()))
			Expect(response.GetObject().GetSpec().GetAddOnOperators().GetItems()[0].GetTenant()).To(Equal(auth.SharedTenant))
		})

		It("resolves same-name add-on references from their selected tenants", func() {
			shared := newTestAddOnOperator("operator-shared-scope", "same-operator-name", true)
			seedAddOnOperatorObject(ctx, shared)

			local := newTestAddOnOperator("operator-local-scope", "same-operator-name", true)
			local.GetMetadata().SetTenant(testTenant)
			seedAddOnOperatorObject(ctx, local)

			object, err := createClusterWithAddOnOperators(ctx, server, []*privatev1.AddOnOperatorReference{
				privatev1.AddOnOperatorReference_builder{Name: "same-operator-name", Tenant: auth.SharedTenant}.Build(),
				privatev1.AddOnOperatorReference_builder{Name: "same-operator-name", Tenant: testTenant}.Build(),
			})
			Expect(err).ToNot(HaveOccurred())

			operators := object.GetSpec().GetAddOnOperators().GetItems()
			Expect(operators).To(HaveLen(2))
			resolvedByID := make(map[string]*privatev1.AddOnOperatorReference, len(operators))
			for _, operator := range operators {
				resolvedByID[operator.GetId()] = operator
			}
			Expect(resolvedByID).To(HaveKey(shared.GetId()))
			Expect(resolvedByID).To(HaveKey(local.GetId()))
			Expect(resolvedByID[shared.GetId()].GetTenant()).To(Equal(auth.SharedTenant))
			Expect(resolvedByID[local.GetId()].GetTenant()).To(Equal(testTenant))
			Expect(resolvedByID[local.GetId()].GetShared()).To(BeFalse())
		})

		It("rejects a deleted operator", func() {
			operator := newTestAddOnOperator("operator-deleted", "operator-deleted", true)
			seedAddOnOperatorObject(ctx, operator)
			operatorDao, err := dao.NewGenericDAO[*privatev1.AddOnOperator]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = operatorDao.Delete().SetId(operator.GetId()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			_, err = createClusterWithAddOnOperators(ctx, server, []*privatev1.AddOnOperatorReference{
				privatev1.AddOnOperatorReference_builder{Id: operator.GetId()}.Build(),
			})
			Expect(err).To(HaveOccurred())
			expectAddOnOperatorFieldViolation(err, "spec.add_on_operators.items[0]")
			Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("deleted"))
		})

		It("rejects an expanded operator set over the maximum size", func() {
			operators := make([]*privatev1.AddOnOperatorReference, 0, 32)
			for i := range 32 {
				dependencyID := fmt.Sprintf("operator-limit-dependency-%d", i)
				seedAddOnOperatorObject(ctx, newTestAddOnOperator(dependencyID, dependencyID, true))

				operatorID := fmt.Sprintf("operator-limit-%d", i)
				operator := newTestAddOnOperator(operatorID, operatorID, true)
				operator.SetDependencies([]*privatev1.AddOnOperatorLocalReference{
					privatev1.AddOnOperatorLocalReference_builder{Id: dependencyID}.Build(),
				})
				seedAddOnOperatorObject(ctx, operator)
				operators = append(operators, privatev1.AddOnOperatorReference_builder{Id: operatorID}.Build())
			}

			_, err := createClusterWithAddOnOperators(ctx, server, operators)
			Expect(err).To(HaveOccurred())
			expectAddOnOperatorFieldViolation(err, "spec.add_on_operators")
			Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("32"))
		})

		It("Rejects changing add-on operators with a field mask", func() {
			createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.New()[24:32])}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
						AddOnOperators: privatev1.AddOnOperatorReferenceList_builder{
							Items: []*privatev1.AddOnOperatorReference{
								privatev1.AddOnOperatorReference_builder{Id: "operator-1", Name: "operator-one"}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: privatev1.Cluster_builder{
					Id: createResponse.GetObject().GetId(),
					Spec: privatev1.ClusterSpec_builder{
						AddOnOperators: privatev1.AddOnOperatorReferenceList_builder{
							Items: []*privatev1.AddOnOperatorReference{
								privatev1.AddOnOperatorReference_builder{Id: "operator-2", Name: "operator-two"}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.add_on_operators"}},
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("spec.add_on_operators"))
			Expect(status.Message()).To(ContainSubstring("immutable"))
		})

		DescribeTable("rejects changing the selection on a full-object update",
			func(selection *privatev1.AddOnOperatorReferenceList) {
				createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.New()[24:32])}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
							AddOnOperators: privatev1.AddOnOperatorReferenceList_builder{
								Items: []*privatev1.AddOnOperatorReference{
									privatev1.AddOnOperatorReference_builder{Id: "operator-1", Name: "operator-one"}.Build(),
								},
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				updated := proto.Clone(createResponse.GetObject()).(*privatev1.Cluster)
				updated.GetSpec().SetAddOnOperators(selection)
				_, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{Object: updated}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("spec.add_on_operators"))
				Expect(status.Message()).To(ContainSubstring("immutable"))
			},
			Entry("with a different operator", privatev1.AddOnOperatorReferenceList_builder{
				Items: []*privatev1.AddOnOperatorReference{
					privatev1.AddOnOperatorReference_builder{Id: "operator-2", Name: "operator-two"}.Build(),
				},
			}.Build()),
			Entry("with an explicit empty selection", &privatev1.AddOnOperatorReferenceList{}),
		)

		It("Rejects a spec update when the masked spec is omitted", func() {
			createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.New()[24:32])}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
						AddOnOperators: privatev1.AddOnOperatorReferenceList_builder{
							Items: []*privatev1.AddOnOperatorReference{
								privatev1.AddOnOperatorReference_builder{Id: "operator-1", Name: "operator-one"}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			for _, path := range []string{"spec.add_on_operators", "spec.version"} {
				_, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object:     privatev1.Cluster_builder{Id: createResponse.GetObject().GetId()}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{path}},
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(Equal("object and spec are required"))
			}
		})

		It("Preserves add-on operators on a full-object metadata update", func() {
			createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.New()[24:32])}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
						AddOnOperators: privatev1.AddOnOperatorReferenceList_builder{
							Items: []*privatev1.AddOnOperatorReference{
								privatev1.AddOnOperatorReference_builder{Id: "operator-1", Name: "operator-one"}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			updateResponse, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: privatev1.Cluster_builder{
					Id: createResponse.GetObject().GetId(),
					Metadata: privatev1.Metadata_builder{
						Name:   createResponse.GetObject().GetMetadata().GetName(),
						Labels: map[string]string{"example.com/my-label": "my-value"},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"metadata.labels"},
				},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetSpec().GetAddOnOperators().GetItems()).To(HaveLen(1))
			Expect(updateResponse.GetObject().GetSpec().GetAddOnOperators().GetItems()[0].GetName()).To(Equal("operator-one"))
			Expect(proto.Equal(updateResponse.GetObject().GetSpec(), createResponse.GetObject().GetSpec())).To(BeTrue())
		})

		It("preserves add-on operators when the referenced operator is deleted", func() {
			createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.New()[24:32])}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
						AddOnOperators: privatev1.AddOnOperatorReferenceList_builder{
							Items: []*privatev1.AddOnOperatorReference{
								privatev1.AddOnOperatorReference_builder{Id: "operator-1", Name: "operator-one"}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			operatorDao, err := dao.NewGenericDAO[*privatev1.AddOnOperator]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = operatorDao.Delete().SetId("operator-1").Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			updateResponse, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: privatev1.Cluster_builder{
					Id: createResponse.GetObject().GetId(),
					Metadata: privatev1.Metadata_builder{
						Name:   createResponse.GetObject().GetMetadata().GetName(),
						Labels: map[string]string{"example.com/my-label": "my-value"},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"metadata.labels"},
				},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetSpec().GetAddOnOperators().GetItems()[0].GetId()).To(Equal("operator-1"))
		})

		It("Creates object with template specified by name", func() {
			// Create the object:
			response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
					}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Name: "my-template-name"}.Build(),
					}.Build(),
					Status: privatev1.ClusterStatus_builder{
						Hub: "my-hub-id",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response).ToNot(BeNil())
			object := response.GetObject()
			Expect(object).ToNot(BeNil())
			Expect(object.GetId()).ToNot(BeEmpty())

			// Verify that the template name was replaced by the identifier and name is preserved:
			Expect(object.GetSpec().GetTemplate().GetId()).To(Equal("my-template-id"))
			Expect(object.GetSpec().GetTemplate().GetName()).To(Equal("my-template-name"))
		})

		It("Fails when creating object with non-existent template name", func() {
			_, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
					}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "does-not-exist"}.Build(),
					}.Build(),
					Status: privatev1.ClusterStatus_builder{
						Hub: "my-hub-id",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(Equal(
				"template 'does-not-exist' not found",
			))
		})

		DescribeTable("checks CaaS NodeSet hardware lifecycle without rewriting resolved references",
			func(path string, shared bool, project string) {
				ref := privatev1.BareMetalInstanceTypeReference_builder{
					Id: "acme-bmit-id", Name: "acme-bmit-name", Shared: shared, Project: project,
				}.Build()
				original := proto.Clone(ref)
				cluster := newCaaSNodeSetCreateRequest("reference-selectors", map[string]*privatev1.ClusterNodeSet{
					"workers": privatev1.ClusterNodeSet_builder{Size: proto.Int32(2), BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: ref}.Build()}.Build(),
				}, nil).GetObject()
				cluster.GetMetadata().SetTenant(testTenant)
				var err error
				switch path {
				case "create":
					err = server.resolveClusterNodeSets(ctx, cluster)
				case "update":
					current := privatev1.Cluster_builder{Spec: privatev1.ClusterSpec_builder{}.Build()}.Build()
					err = server.prepareUpdatedClusterNodeSets(ctx, current, cluster,
						&fieldmaskpb.FieldMask{Paths: []string{"spec.node_sets"}}, false)
				case "fabric":
					err = server.resolveFabricInterfaces(ctx, cluster)
				}
				Expect(err).ToNot(HaveOccurred())
				if path == "fabric" {
					Expect(cluster.GetSpec().GetNodeSets()["workers"].GetBareMetal().GetFabricInterface()).To(Equal("data-0"))
					return
				}
				Expect(proto.Equal(ref, original)).To(BeTrue())
			},
			Entry("create without shared=true", "create", false, ""),
			Entry("update without shared=true", "update", false, ""),
			Entry("fabric without shared=true", "fabric", false, ""),
			Entry("create with a project", "create", true, "other"),
			Entry("update with a project", "update", true, "other"),
			Entry("fabric with a project", "fabric", true, "other"),
		)

		It("resolves an explicitly shared name-only CaaS NodeSet reference without mutating the request", func() {
			request := newCaaSNodeSetCreateRequest("shared-name-only", map[string]*privatev1.ClusterNodeSet{
				"workers": privatev1.ClusterNodeSet_builder{
					Size: proto.Int32(2),
					BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{
						Name: "acme-bmit-name", Shared: true,
					}.Build()}.Build(),
				}.Build(),
			}, nil)
			original := proto.Clone(request)
			response, err := server.Create(ctx, request)
			Expect(err).ToNot(HaveOccurred())
			Expect(proto.Equal(request, original)).To(BeTrue())
			resolved := response.GetObject().GetSpec().GetNodeSets()["workers"].GetBareMetal().GetInstanceType()
			Expect(resolved.GetId()).To(Equal("acme-bmit-id"))
			Expect(resolved.GetName()).To(Equal("acme-bmit-name"))
			Expect(resolved.GetShared()).To(BeTrue())
		})

		DescribeTable("rejects unavailable resolved CaaS NodeSet hardware", func(path, state string) {
			id := "acme-bmit-id"
			if state == "missing" {
				id = "missing-bmit-id"
			} else {
				object, err := getReferenceResource(ctx, server.bareMetalInstanceTypesDao, id)
				Expect(err).ToNot(HaveOccurred())
				object.GetMetadata().SetFinalizers([]string{"test-finalizer"})
				_, err = server.bareMetalInstanceTypesDao.Update().SetObject(object).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				_, err = server.bareMetalInstanceTypesDao.Delete().SetId(id).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
			}
			cluster := newCaaSNodeSetCreateRequest("unavailable-hardware", map[string]*privatev1.ClusterNodeSet{
				"workers": privatev1.ClusterNodeSet_builder{
					Size: proto.Int32(2),
					BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{
						Id: id, Name: "acme-bmit-name", Shared: true,
					}.Build()}.Build(),
				}.Build(),
			}, nil).GetObject()
			var err error
			if path == "create" {
				err = server.resolveClusterNodeSets(ctx, cluster)
			} else {
				current := privatev1.Cluster_builder{Spec: privatev1.ClusterSpec_builder{}.Build()}.Build()
				err = server.prepareUpdatedClusterNodeSets(ctx, current, cluster,
					&fieldmaskpb.FieldMask{Paths: []string{"spec.node_sets"}}, false)
			}
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(err).To(MatchError(ContainSubstring("node_sets.workers.bare_metal.instance_type")))
			if state == "missing" {
				Expect(err).To(MatchError(ContainSubstring("not found")))
			} else {
				Expect(err).To(MatchError(ContainSubstring("deleted")))
			}
		},
			Entry("deleted type on create", "create", "deleted"),
			Entry("deleted type on update", "update", "deleted"),
			Entry("missing type on create", "create", "missing"),
			Entry("missing type on update", "update", "missing"),
		)

		It("validates the fabric port using the exact shared BMIT resolved for the NodeSet", func() {
			seedCaaSTestBareMetalInstanceType(ctx, "shared-fabric-worker-id", "fabric-worker", auth.SharedTenant,
				[]*privatev1.BareMetalNetworkPortSpec{
					privatev1.BareMetalNetworkPortSpec_builder{Name: "data-0", Role: "fabric"}.Build(),
				})
			// This different tenant BMIT has a unique name, but its name equals the shared BMIT ID.
			// A second lookup using `id == key || name == key` must not replace/ambiguate the
			// already-resolved shared object used for fabric validation.
			seedCaaSTestBareMetalInstanceType(ctx, "tenant-other-worker-id", "shared-fabric-worker-id", testTenant, nil)
			response, err := server.Create(ctx, newCaaSNodeSetCreateRequest("shared-fabric", map[string]*privatev1.ClusterNodeSet{
				"workers": privatev1.ClusterNodeSet_builder{
					Size: proto.Int32(2),
					BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{
						Name: "fabric-worker", Shared: true,
					}.Build()}.Build(),
				}.Build(),
			}, privatev1.ClusterNetworkAttachment_builder{
				Subnet: privatev1.SubnetLocalReference_builder{Id: "subnet-1"}.Build(),
			}.Build()))
			Expect(err).ToNot(HaveOccurred())
			resolved := response.GetObject().GetSpec().GetNodeSets()["workers"]
			Expect(resolved.GetBareMetal().GetInstanceType().GetId()).To(Equal("shared-fabric-worker-id"))
			Expect(resolved.GetBareMetal().GetInstanceType().GetShared()).To(BeTrue())
			Expect(resolved.GetBareMetal().GetFabricInterface()).To(Equal("data-0"))
		})

		DescribeTable("preserves hardware immutability without validating reference selectors on update",
			func(nodeSetName string, shared bool, project string) {
				created, err := server.Create(ctx, newCaaSNodeSetCreateRequest("invalid-scope-update", map[string]*privatev1.ClusterNodeSet{
					"compute": privatev1.ClusterNodeSet_builder{
						Size:      proto.Int32(2),
						BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-bmit-id", Shared: true}.Build()}.Build(),
					}.Build(),
				}, nil))
				Expect(err).ToNot(HaveOccurred())
				request := privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: created.GetObject().GetId(),
						Spec: privatev1.ClusterSpec_builder{NodeSets: map[string]*privatev1.ClusterNodeSet{
							nodeSetName: privatev1.ClusterNodeSet_builder{
								Size: proto.Int32(1),
								BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{
									Name: "acme-gpu-name", Shared: shared, Project: project,
								}.Build()}.Build(),
							}.Build(),
						}}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.node_sets"}},
				}.Build()
				original := proto.Clone(request)
				response, err := server.Update(ctx, request)
				expectedSpec := created.GetObject().GetSpec()
				if nodeSetName == "compute" {
					// Existing hardware is immutable, so this fails before reference resolution.
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
					Expect(err).To(MatchError(ContainSubstring("instance_type is immutable")))
				} else {
					Expect(err).ToNot(HaveOccurred())
					expectedSpec = response.GetObject().GetSpec()
					ref := expectedSpec.GetNodeSets()[nodeSetName].GetBareMetal().GetInstanceType()
					Expect(ref.GetId()).To(Equal("acme-gpu-bmit-id"))
					Expect(ref.GetName()).To(Equal("acme-gpu-name"))
					Expect(ref.GetShared()).To(Equal(shared))
					Expect(ref.GetProject()).To(Equal(project))
				}
				Expect(proto.Equal(request, original)).To(BeTrue())
				stored, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: created.GetObject().GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(proto.Equal(stored.GetObject().GetSpec(), expectedSpec)).To(BeTrue())
			},
			Entry("new NodeSet without shared=true", "gpu", false, ""),
			Entry("changed NodeSet without shared=true", "compute", false, ""),
			// The fixture resource lives in shared/""; after
			// OSAC-6381 the validator scopes name lookups to the
			// resolved project, so these entries must use the
			// resource's actual project.
			Entry("new NodeSet with shared=true", "gpu", true, ""),
			Entry("changed NodeSet with shared=true", "compute", true, ""),
		)

		It("canonicalizes newly added shared NodeSets on update and preserves them on size-only updates", func() {
			created, err := server.Create(ctx, newCaaSNodeSetCreateRequest("shared-update", map[string]*privatev1.ClusterNodeSet{
				"compute": privatev1.ClusterNodeSet_builder{
					Size: proto.Int32(2),
					BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{
						Id: "acme-bmit-id", Shared: true,
					}.Build()}.Build(),
				}.Build(),
			}, nil))
			Expect(err).ToNot(HaveOccurred())

			updated, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: privatev1.Cluster_builder{
					Id: created.GetObject().GetId(),
					Spec: privatev1.ClusterSpec_builder{NodeSets: map[string]*privatev1.ClusterNodeSet{
						"compute": privatev1.ClusterNodeSet_builder{
							Size: proto.Int32(2),
							BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{
								Id: "acme-bmit-id", Shared: true,
							}.Build()}.Build(),
						}.Build(),
						"gpu": privatev1.ClusterNodeSet_builder{
							Size: proto.Int32(1),
							BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{
								Name: "acme-gpu-name", Shared: true,
							}.Build()}.Build(),
						}.Build(),
					}}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.node_sets"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			gpu := updated.GetObject().GetSpec().GetNodeSets()["gpu"]
			Expect(gpu.GetBareMetal().GetInstanceType().GetId()).To(Equal("acme-gpu-bmit-id"))
			Expect(gpu.GetBareMetal().GetInstanceType().GetName()).To(Equal("acme-gpu-name"))
			Expect(gpu.GetBareMetal().GetInstanceType().GetShared()).To(BeTrue())

			sized, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: privatev1.Cluster_builder{
					Id: created.GetObject().GetId(),
					Spec: privatev1.ClusterSpec_builder{NodeSets: map[string]*privatev1.ClusterNodeSet{
						"gpu": privatev1.ClusterNodeSet_builder{Size: proto.Int32(4)}.Build(),
					}}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.node_sets.gpu.size"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			gpu = sized.GetObject().GetSpec().GetNodeSets()["gpu"]
			Expect(gpu.GetSize()).To(Equal(int32(4)))
			Expect(gpu.GetBareMetal().GetInstanceType().GetId()).To(Equal("acme-gpu-bmit-id"))
			Expect(gpu.GetBareMetal().GetInstanceType().GetShared()).To(BeTrue())
		})

		It("preserves legacy tenant BMIT and fabric interface when only scaling a NodeSet", func() {
			seedCaaSTestBareMetalInstanceType(ctx, "legacy-tenant-bmit-id", "legacy-tenant-bmit", testTenant,
				[]*privatev1.BareMetalNetworkPortSpec{
					privatev1.BareMetalNetworkPortSpec_builder{Name: "legacy-fabric", Role: "fabric"}.Build(),
				})
			clustersDao, err := dao.NewGenericDAO[*privatev1.Cluster]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			// Simulate an existing Cluster created before CaaS enforced shared-only BMITs.
			created, err := clustersDao.Create().SetObject(privatev1.Cluster_builder{
				Metadata: privatev1.Metadata_builder{Name: "legacy-bmit-scale", Tenant: testTenant}.Build(),
				Spec: privatev1.ClusterSpec_builder{
					Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					NodeSets: map[string]*privatev1.ClusterNodeSet{
						"workers": privatev1.ClusterNodeSet_builder{
							Size:      proto.Int32(2),
							BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "legacy-tenant-bmit-id", Name: "legacy-tenant-bmit"}.Build(), FabricInterface: "legacy-fabric"}.Build(),
						}.Build(),
					},
					NetworkAttachment: privatev1.ClusterNetworkAttachment_builder{
						Subnet: privatev1.SubnetLocalReference_builder{Id: "subnet-1"}.Build(),
					}.Build(),
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			updated, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: privatev1.Cluster_builder{
					Id: created.GetObject().GetId(),
					Spec: privatev1.ClusterSpec_builder{NodeSets: map[string]*privatev1.ClusterNodeSet{
						"workers": privatev1.ClusterNodeSet_builder{Size: proto.Int32(3)}.Build(),
					}}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.node_sets.workers.size"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			workers := updated.GetObject().GetSpec().GetNodeSets()["workers"]
			Expect(workers.GetSize()).To(Equal(int32(3)))
			Expect(workers.GetBareMetal().GetInstanceType().GetId()).To(Equal("legacy-tenant-bmit-id"))
			Expect(workers.GetBareMetal().GetInstanceType().GetName()).To(Equal("legacy-tenant-bmit"))
			Expect(workers.GetBareMetal().GetInstanceType().GetShared()).To(BeFalse())
			Expect(workers.GetBareMetal().GetFabricInterface()).To(Equal("legacy-fabric"))
		})

		It("rejects a size-only mask that adds a NodeSet without a hardware type", func() {
			created, err := server.Create(ctx, newCaaSNodeSetCreateRequest("size-only-new-node-set", map[string]*privatev1.ClusterNodeSet{
				"workers": privatev1.ClusterNodeSet_builder{
					Size:      proto.Int32(2),
					BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-bmit-id", Shared: true}.Build()}.Build(),
				}.Build(),
			}, nil))
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: privatev1.Cluster_builder{
					Id: created.GetObject().GetId(),
					Spec: privatev1.ClusterSpec_builder{NodeSets: map[string]*privatev1.ClusterNodeSet{
						"gpu": privatev1.ClusterNodeSet_builder{Size: proto.Int32(1)}.Build(),
					}}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.node_sets.gpu.size"}},
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(err).To(MatchError(ContainSubstring("node_sets")))
		})

		It("refuses an incomplete node set through the quota check and accepts a complete one", func() {
			workers := privatev1.ClusterNodeSet_builder{
				Size:      proto.Int32(2),
				BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-bmit-id", Shared: true}.Build()}.Build(),
			}.Build()
			created, err := server.Create(ctx, newCaaSNodeSetCreateRequest("incomplete-new-node-set", map[string]*privatev1.ClusterNodeSet{
				"workers": workers,
			}, nil))
			Expect(err).ToNot(HaveOccurred())

			updateNodeSets := func(gpu *privatev1.ClusterNodeSet) (*privatev1.ClustersUpdateResponse, error) {
				return server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: created.GetObject().GetId(),
						Spec: privatev1.ClusterSpec_builder{NodeSets: map[string]*privatev1.ClusterNodeSet{
							"workers": workers,
							"gpu":     gpu,
						}}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.node_sets"}},
				}.Build())
			}

			// Complete node sets require a size and a selected worker configuration.
			for _, testCase := range []struct {
				gpu   *privatev1.ClusterNodeSet
				value string
			}{
				{privatev1.ClusterNodeSet_builder{BareMetal: cloneMessage(workers.GetBareMetal())}.Build(), "size"},
				{privatev1.ClusterNodeSet_builder{Size: proto.Int32(1)}.Build(), "exactly one field is required in oneof"},
			} {
				_, err = updateNodeSets(testCase.gpu)
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(grpcstatus.Convert(err).Message()).To(
					ContainSubstring(testCase.value))
			}

			// Nothing was written: the stored cluster keeps its one complete node set:
			stored, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{
				Id: created.GetObject().GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(stored.GetObject().GetSpec().GetNodeSets()).To(HaveLen(1))
			Expect(stored.GetObject().GetSpec().GetNodeSets()).To(HaveKey("workers"))

			// A complete node set passes the check:
			updated, err := updateNodeSets(privatev1.ClusterNodeSet_builder{
				Size:      proto.Int32(1),
				BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-bmit-id", Shared: true}.Build()}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updated.GetObject().GetSpec().GetNodeSets()).To(HaveLen(2))
			Expect(updated.GetObject().GetSpec().GetNodeSets()).To(HaveKey("gpu"))
		})

		It("Creates object with template specified by name and bare metal instance type in node set", func() {
			// Create a cluster specifying the template by name and the bare metal instance type by name:
			response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
					}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Name: "my-template-name"}.Build(),
						NodeSets: map[string]*privatev1.ClusterNodeSet{
							"compute": privatev1.ClusterNodeSet_builder{
								BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Name: "acme-bmit-name", Shared: true}.Build()}.Build(),
								Size:      proto.Int32(7),
							}.Build(),
						},
					}.Build(),
					Status: privatev1.ClusterStatus_builder{
						Hub: "my-hub-id",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response).ToNot(BeNil())
			object := response.GetObject()
			Expect(object).ToNot(BeNil())
			Expect(object.GetId()).ToNot(BeEmpty())

			// Verify that the template and bare metal instance type names were replaced by the
			// identifiers and metadata names are preserved on the resolved references:
			Expect(object.GetSpec().GetTemplate().GetId()).To(Equal("my-template-id"))
			Expect(object.GetSpec().GetTemplate().GetName()).To(Equal("my-template-name"))
			nodeSets := object.GetSpec().GetNodeSets()
			Expect(nodeSets).To(HaveKey("compute"))
			nodeSet := nodeSets["compute"]
			Expect(nodeSet.GetBareMetal().GetInstanceType().GetId()).To(Equal("acme-bmit-id"))
			Expect(nodeSet.GetBareMetal().GetInstanceType().GetName()).To(Equal("acme-bmit-name"))
		})

		It("Fails when creating object with non-existent bare metal instance type name", func() {
			_, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
					}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
						NodeSets: map[string]*privatev1.ClusterNodeSet{
							"compute": privatev1.ClusterNodeSet_builder{
								BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Name: "does-not-exist", Shared: true}.Build()}.Build(),
								Size:      proto.Int32(5),
							}.Build(),
						},
					}.Build(),
					Status: privatev1.ClusterStatus_builder{
						Hub: "my-hub-id",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("does-not-exist"))
		})

		It("Accepts an additional node set with a valid bare metal instance type", func() {
			response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
					}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
						NodeSets: map[string]*privatev1.ClusterNodeSet{
							"does-not-exist": privatev1.ClusterNodeSet_builder{
								BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-bmit-id", Shared: true}.Build()}.Build(),
								Size:      proto.Int32(5),
							}.Build(),
						},
					}.Build(),
					Status: privatev1.ClusterStatus_builder{
						Hub: "my-hub-id",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			nodes := response.GetObject().GetSpec().GetNodeSets()
			Expect(nodes).To(HaveLen(1))
			Expect(nodes["does-not-exist"].GetBareMetal().GetInstanceType().GetId()).To(Equal("acme-bmit-id"))
			Expect(nodes["does-not-exist"].GetBareMetal().GetInstanceType().GetName()).To(Equal("acme-bmit-name"))
		})

		It("Rejects an additional node set without bare metal instance type", func() {
			_, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
					}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
						NodeSets: map[string]*privatev1.ClusterNodeSet{
							"does-not-exist": privatev1.ClusterNodeSet_builder{
								Size: proto.Int32(5),
							}.Build(),
						},
					}.Build(),
					Status: privatev1.ClusterStatus_builder{
						Hub: "my-hub-id",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("worker configuration for node set 'does-not-exist' is required"))
		})

		It("rejects a cluster without request or catalog node sets", func() {
			// The template cannot supply node sets.
			_, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
					}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "no-bmit-template-id"}.Build(),
					}.Build(),
					Status: privatev1.ClusterStatus_builder{
						Hub: "my-hub-id",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("at least one node set"))
		})

		It("Returns 'already exists' when creating object with existing identifier", func() {
			// Create an object with a specific identifier:
			id := uuid.New()
			_, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Id: id,
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
					}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					}.Build(),
					Status: privatev1.ClusterStatus_builder{
						Hub: "my-hub-id",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			// Try to create another object with the same identifier:
			name := fmt.Sprintf("test-%s", uuid.New()[24:32])
			_, err = server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Id: id,
					Metadata: privatev1.Metadata_builder{
						Name: name,
					}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					}.Build(),
					Status: privatev1.ClusterStatus_builder{
						Hub: "my-hub-id",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.AlreadyExists))
			Expect(status.Message()).To(Equal(fmt.Sprintf("cluster with identifier '%s' and name '%s' already exists", id, name)))
		})

		It("List objects", func() {
			// Create a few objects:
			const count = 10
			for i := range count {
				_, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: fmt.Sprintf("my-template-id-%d", i)}.Build(),
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: fmt.Sprintf("my-hub-id-%d", i),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			}

			// List the objects:
			response, err := server.List(ctx, privatev1.ClustersListRequest_builder{}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response).ToNot(BeNil())
			items := response.GetItems()
			Expect(items).To(HaveLen(count))
		})

		It("List objects with limit", func() {
			// Create a few objects:
			const count = 10
			for i := range count {
				_, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: fmt.Sprintf("my-template-id-%d", i)}.Build(),
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: fmt.Sprintf("my-hub-id-%d", i),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			}

			// List the objects:
			response, err := server.List(ctx, privatev1.ClustersListRequest_builder{
				Limit: new(int32(1)),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetSize()).To(BeNumerically("==", 1))
		})

		It("List objects with offset", func() {
			// Create a few objects:
			const count = 10
			for i := range count {
				_, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: fmt.Sprintf("my-template-id-%d", i)}.Build(),
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: fmt.Sprintf("my-hub-id-%d", i),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			}

			// List the objects:
			response, err := server.List(ctx, privatev1.ClustersListRequest_builder{
				Offset: new(int32(1)),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetSize()).To(BeNumerically("==", count-1))
		})

		It("List objects with filter", func() {
			// Create a few objects:
			const count = 10
			var objects []*privatev1.Cluster
			for i := range count {
				response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: fmt.Sprintf("my-template-id-%d", i)}.Build(),
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: fmt.Sprintf("my-hub-%d", i),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				objects = append(objects, response.GetObject())
			}

			// List the objects:
			for _, object := range objects {
				response, err := server.List(ctx, privatev1.ClustersListRequest_builder{
					Filter: new(fmt.Sprintf("this.id == '%s'", object.GetId())),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetSize()).To(BeNumerically("==", 1))
				Expect(response.GetItems()[0].GetId()).To(Equal(object.GetId()))
			}
		})

		It("Get object", func() {
			// Create the object:
			createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
					}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					}.Build(),
					Status: privatev1.ClusterStatus_builder{
						Hub: "my-hub",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			// Get it:
			getResponse, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{
				Id: createResponse.GetObject().GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(proto.Equal(createResponse.GetObject(), getResponse.GetObject())).To(BeTrue())
		})

		It("Canonicalizes network CIDRs on Update", func() {
			createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{Name: "test-cluster"}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					}.Build(),
					Status: privatev1.ClusterStatus_builder{
						Hub: "my-hub-id",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			updateResponse, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: privatev1.Cluster_builder{
					Id: object.GetId(),
					Spec: privatev1.ClusterSpec_builder{
						Template: object.GetSpec().GetTemplate(),
						Network: privatev1.ClusterNetwork_builder{
							PodCidr:     new("10.128.0.5/14"),
							ServiceCidr: new("172.30.1.0/16"),
						}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.network.pod_cidr", "spec.network.service_cidr"},
				},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			network := updateResponse.GetObject().GetSpec().GetNetwork()
			Expect(network.GetPodCidr()).To(Equal("10.128.0.0/14"))
			Expect(network.GetServiceCidr()).To(Equal("172.30.0.0/16"))

			getResponse, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			network = getResponse.GetObject().GetSpec().GetNetwork()
			Expect(network.GetPodCidr()).To(Equal("10.128.0.0/14"))
			Expect(network.GetServiceCidr()).To(Equal("172.30.0.0/16"))
		})

		It("Update object", func() {
			// Create the object:
			createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{Name: "test-cluster"}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					}.Build(),
					Status: privatev1.ClusterStatus_builder{
						Hub: "my-hub-id",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()
			name := object.GetMetadata().GetName()
			// Update the object (keeping template unchanged):
			updateResponse, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: privatev1.Cluster_builder{
					Id:       object.GetId(),
					Metadata: privatev1.Metadata_builder{Name: name}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template:          object.GetSpec().GetTemplate(),
						NetworkAttachment: object.GetSpec().GetNetworkAttachment(),
						NodeSets:          object.GetSpec().GetNodeSets(),
					}.Build(),
					Status: privatev1.ClusterStatus_builder{
						Hub: "your_hub",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetSpec().GetTemplate().GetId()).To(Equal("my-template-id"))
			Expect(updateResponse.GetObject().GetStatus().GetHub()).To(Equal("your_hub"))

			// Get and verify:
			getResponse, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(getResponse.GetObject().GetSpec().GetTemplate().GetId()).To(Equal("my-template-id"))
			Expect(getResponse.GetObject().GetStatus().GetHub()).To(Equal("your_hub"))
		})

		It("Delete object", func() {
			// Create the object:
			createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{
						Name:       "test-cluster",
						Finalizers: []string{"a"},
					}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					}.Build(),
					Status: privatev1.ClusterStatus_builder{
						Hub: "my-hub-id",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			// Delete the object:
			deleteResponse, err := server.Delete(ctx, privatev1.ClustersDeleteRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			deleted := deleteResponse.GetObject()
			Expect(deleted).ToNot(BeNil())
			Expect(deleted.GetId()).To(Equal(object.GetId()))
			Expect(deleted.GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())

			// Get and verify:
			getResponse, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object = getResponse.GetObject()
			Expect(object.GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())
		})

		It("Rejects creation with duplicate condition", func() {
			_, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
					}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					}.Build(),
					Status: privatev1.ClusterStatus_builder{
						Conditions: []*privatev1.ClusterCondition{
							privatev1.ClusterCondition_builder{
								Type: privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_READY,
							}.Build(),
							privatev1.ClusterCondition_builder{
								Type: privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_READY,
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(Equal("condition 'CLUSTER_CONDITION_TYPE_READY' is duplicated"))
		})

		It("Rejects update with duplicate condition", func() {
			_, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{Name: "test-cluster"}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					}.Build(),
					Status: privatev1.ClusterStatus_builder{
						Conditions: []*privatev1.ClusterCondition{
							privatev1.ClusterCondition_builder{
								Type: privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_READY,
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			_, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: privatev1.Cluster_builder{
					Status: privatev1.ClusterStatus_builder{
						Conditions: []*privatev1.ClusterCondition{
							privatev1.ClusterCondition_builder{
								Type: privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_READY,
							}.Build(),
							privatev1.ClusterCondition_builder{
								Type: privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_READY,
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(Equal("condition 'CLUSTER_CONDITION_TYPE_READY' is duplicated"))
		})

		It("Allows adding a new node set", func() {
			// Create a cluster with the default node sets from the template
			createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{Name: "test-cluster"}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()
			Expect(object.GetSpec().GetNodeSets()).To(HaveLen(2)) // compute and gpu

			// Add a new node set
			updated, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: privatev1.Cluster_builder{
					Id: object.GetId(),
					Spec: privatev1.ClusterSpec_builder{
						NodeSets: map[string]*privatev1.ClusterNodeSet{
							"compute": privatev1.ClusterNodeSet_builder{
								BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-bmit-id", Shared: true}.Build()}.Build(),
								Size:      proto.Int32(3),
							}.Build(),
							"gpu": privatev1.ClusterNodeSet_builder{
								BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-gpu-bmit-id", Shared: true}.Build()}.Build(),
								Size:      proto.Int32(1),
							}.Build(),
							"storage": privatev1.ClusterNodeSet_builder{
								BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-bmit-id", Shared: true}.Build()}.Build(),
								Size:      proto.Int32(2),
							}.Build(),
						},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.node_sets"},
				},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(proto.Equal(updated.GetObject().GetStatus().GetNodeSets()["storage"].GetVersion(),
				object.GetSpec().GetVersion())).To(BeTrue())
		})

		It("Allows removing a node set when multiple exist", func() {
			// Create a cluster with the default node sets from the template
			createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{Name: "test-cluster"}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()
			Expect(object.GetSpec().GetNodeSets()).To(HaveLen(2)) // compute and gpu

			// Remove the gpu node set
			_, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: privatev1.Cluster_builder{
					Id: object.GetId(),
					Spec: privatev1.ClusterSpec_builder{
						NodeSets: map[string]*privatev1.ClusterNodeSet{
							"compute": privatev1.ClusterNodeSet_builder{
								BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-bmit-id", Shared: true}.Build()}.Build(),
								Size:      proto.Int32(3),
							}.Build(),
						},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.node_sets"},
				},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		It("Rejects removing the last node set", func() {
			// Create a cluster with a template that has only one node set
			createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{Name: "test-cluster"}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id-0"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()
			Expect(object.GetSpec().GetNodeSets()).To(HaveLen(1)) // only compute

			// Try to remove the last node set
			_, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: privatev1.Cluster_builder{
					Id: object.GetId(),
					Spec: privatev1.ClusterSpec_builder{
						NodeSets: map[string]*privatev1.ClusterNodeSet{},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.node_sets"},
				},
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(Equal("cannot remove the last node set: clusters must have at least one node set"))
		})

		It("Rejects changing bare_metal.instance_type of an existing node set", func() {
			// Create a cluster with the default node sets from the template
			createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{Name: "test-cluster"}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			// Try to change the bare metal instance type of the compute node set
			_, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: privatev1.Cluster_builder{
					Id: object.GetId(),
					Spec: privatev1.ClusterSpec_builder{
						NodeSets: map[string]*privatev1.ClusterNodeSet{
							"compute": privatev1.ClusterNodeSet_builder{
								BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-gpu-bmit-id", Shared: true}.Build()}.Build(), // Changed from acme-bmit-id
								Size:      proto.Int32(3),
							}.Build(),
							"gpu": privatev1.ClusterNodeSet_builder{
								BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-gpu-bmit-id", Shared: true}.Build()}.Build(),
								Size:      proto.Int32(1),
							}.Build(),
						},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.node_sets"},
				},
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(Equal("cannot change instance_type for node set 'compute' from 'acme-bmit-id' to 'acme-gpu-bmit-id': instance_type is immutable"))
		})

		It("Rejects changing bare_metal.instance_type in a full-object update", func() {
			created, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{Name: "immutable-hardware-full-update"}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			original := created.GetObject()
			updated := proto.Clone(original).(*privatev1.Cluster)
			updated.GetSpec().GetNodeSets()["compute"].GetBareMetal().SetInstanceType(
				privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-gpu-bmit-id", Shared: true}.Build())

			_, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{Object: updated}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring(
				"cannot change instance_type for node set 'compute'"))

			stored, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: original.GetId()}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(proto.Equal(stored.GetObject().GetSpec(), original.GetSpec())).To(BeTrue())
		})

		It("Allows changing size of an existing node set", func() {
			// Create a cluster with the default node sets from the template
			createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{Name: "test-cluster"}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			// Change the size of the compute node set
			updateResponse, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: privatev1.Cluster_builder{
					Id: object.GetId(),
					Spec: privatev1.ClusterSpec_builder{
						NodeSets: map[string]*privatev1.ClusterNodeSet{
							"compute": privatev1.ClusterNodeSet_builder{
								BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-bmit-id", Shared: true}.Build()}.Build(),
								Size:      proto.Int32(5),
							}.Build(),
							"gpu": privatev1.ClusterNodeSet_builder{
								BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-gpu-bmit-id", Shared: true}.Build()}.Build(),
								Size:      proto.Int32(1),
							}.Build(),
						},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.node_sets"},
				},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			updatedObject := updateResponse.GetObject()
			Expect(updatedObject.GetSpec().GetNodeSets()["compute"].GetSize()).To(Equal(int32(5)))
		})

		It("Allows changing size with granular field mask", func() {
			// Create a cluster with the default node sets from the template
			createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{Name: "test-cluster"}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			// Get the initial size
			initialSize := object.GetSpec().GetNodeSets()["compute"].GetSize()
			newSize := initialSize + 2

			// Change only the size using a granular field mask
			updateResponse, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: privatev1.Cluster_builder{
					Id: object.GetId(),
					Spec: privatev1.ClusterSpec_builder{
						NodeSets: map[string]*privatev1.ClusterNodeSet{
							"compute": privatev1.ClusterNodeSet_builder{
								Size: proto.Int32(newSize),
							}.Build(),
						},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.node_sets.compute.size"},
				},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			updatedObject := updateResponse.GetObject()
			Expect(updatedObject.GetSpec().GetNodeSets()["compute"].GetSize()).To(Equal(newSize))
		})

		Describe("Cluster state validation for spec updates", func() {
			createClusterWithState := func(state privatev1.ClusterState) *privatev1.Cluster {
				createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				object := createResponse.GetObject()

				_, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: object.GetId(),
						Status: privatev1.ClusterStatus_builder{
							State:               state,
							StateTransitionTime: timestamppb.New(time.Now().Truncate(time.Second)),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"status.state", "status.state_transition_time"},
					},
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				getResponse, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{
					Id: object.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				return getResponse.GetObject()
			}

			It("Rejects spec update when cluster state is failed", func() {
				object := createClusterWithState(privatev1.ClusterState_CLUSTER_STATE_FAILED)

				_, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: object.GetId(),
						Spec: privatev1.ClusterSpec_builder{
							NodeSets: map[string]*privatev1.ClusterNodeSet{
								"compute": privatev1.ClusterNodeSet_builder{
									Size: proto.Int32(5),
								}.Build(),
							},
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.node_sets.compute.size"},
					},
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("cannot update cluster spec"))
				Expect(status.Message()).To(ContainSubstring("CLUSTER_STATE_FAILED"))
			})

			It("Rejects spec update when cluster state is delete_failed", func() {
				object := createClusterWithState(privatev1.ClusterState_CLUSTER_STATE_DELETE_FAILED)

				_, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: object.GetId(),
						Spec: privatev1.ClusterSpec_builder{
							NodeSets: map[string]*privatev1.ClusterNodeSet{
								"compute": privatev1.ClusterNodeSet_builder{
									Size: proto.Int32(5),
								}.Build(),
							},
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.node_sets.compute.size"},
					},
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("cannot update cluster spec"))
				Expect(status.Message()).To(ContainSubstring("CLUSTER_STATE_DELETE_FAILED"))
			})

			It("Rejects spec update when cluster state is deleting", func() {
				object := createClusterWithState(privatev1.ClusterState_CLUSTER_STATE_DELETING)

				_, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: object.GetId(),
						Spec: privatev1.ClusterSpec_builder{
							NodeSets: map[string]*privatev1.ClusterNodeSet{
								"compute": privatev1.ClusterNodeSet_builder{
									Size: proto.Int32(5),
								}.Build(),
							},
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.node_sets.compute.size"},
					},
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("cannot update cluster spec"))
				Expect(status.Message()).To(ContainSubstring("CLUSTER_STATE_DELETING"))
			})

			It("Allows spec update when cluster state is unspecified", func() {
				object := createClusterWithState(privatev1.ClusterState_CLUSTER_STATE_UNSPECIFIED)

				_, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: object.GetId(),
						Spec: privatev1.ClusterSpec_builder{
							NodeSets: map[string]*privatev1.ClusterNodeSet{
								"compute": privatev1.ClusterNodeSet_builder{
									Size: proto.Int32(5),
								}.Build(),
							},
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.node_sets.compute.size"},
					},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			})

			It("Allows status-only update when cluster state is failed", func() {
				object := createClusterWithState(privatev1.ClusterState_CLUSTER_STATE_FAILED)

				_, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: object.GetId(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "updated-hub",
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"status.hub"},
					},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			})

			It("Allows spec update when cluster state is ready", func() {
				object := createClusterWithState(privatev1.ClusterState_CLUSTER_STATE_READY)

				_, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: object.GetId(),
						Spec: privatev1.ClusterSpec_builder{
							NodeSets: map[string]*privatev1.ClusterNodeSet{
								"compute": privatev1.ClusterNodeSet_builder{
									Size: proto.Int32(5),
								}.Build(),
							},
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.node_sets.compute.size"},
					},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			})

			It("Allows spec update when cluster state is progressing", func() {
				object := createClusterWithState(privatev1.ClusterState_CLUSTER_STATE_PROGRESSING)

				_, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: object.GetId(),
						Spec: privatev1.ClusterSpec_builder{
							NodeSets: map[string]*privatev1.ClusterNodeSet{
								"compute": privatev1.ClusterNodeSet_builder{
									Size: proto.Int32(5),
								}.Build(),
							},
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.node_sets.compute.size"},
					},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			})
		})

		It("Rejects changing template field", func() {
			oldTemplate := "my-template-id"
			newTemplate := "my-template-id-0"

			// Create a cluster
			createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{Name: "test-cluster"}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: oldTemplate}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			// Try to change the template
			_, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: privatev1.Cluster_builder{
					Id: object.GetId(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: newTemplate}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.template"},
				},
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(Equal(fmt.Sprintf(
				"cannot change spec.template from '%s' to '%s': template is immutable",
				oldTemplate, newTemplate,
			)))
		})

		It("Rejects changing template_parameters field", func() {
			// Create a cluster with template parameters
			createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{Name: "test-cluster"}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			// Try to change the template parameters
			_, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: privatev1.Cluster_builder{
					Id: object.GetId(),
					Spec: privatev1.ClusterSpec_builder{
						Template:           object.GetSpec().GetTemplate(),
						TemplateParameters: map[string]*anypb.Any{"key": nil},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.template_parameters"},
				},
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(Equal("cannot change spec.template_parameters: template parameters are immutable"))
		})

		Describe("Network attachment immutability", func() {
			createClusterWithNetworkAttachment := func(subnet *privatev1.SubnetLocalReference, securityGroups []*privatev1.SecurityGroupLocalReference) *privatev1.Cluster {
				createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: "test-cluster"}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
							NetworkAttachment: privatev1.ClusterNetworkAttachment_builder{
								Subnet:         subnet,
								SecurityGroups: securityGroups,
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				return createResponse.GetObject()
			}

			It("Rejects changing subnet via whole attachment replacement", func() {
				object := createClusterWithNetworkAttachment(privatev1.SubnetLocalReference_builder{Id: "subnet-1"}.Build(), []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: "default-sg"}.Build()})

				_, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: object.GetId(),
						Spec: privatev1.ClusterSpec_builder{
							NetworkAttachment: privatev1.ClusterNetworkAttachment_builder{
								Subnet:         privatev1.SubnetLocalReference_builder{Id: "subnet-2"}.Build(),
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: "default-sg"}.Build()},
							}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.network_attachment"},
					},
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(Equal(
					"cannot change spec.network_attachment.subnet from 'subnet-1' to 'subnet-2': subnet is immutable",
				))
				stored, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: object.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(proto.Equal(stored.GetObject().GetSpec().GetNetworkAttachment(), object.GetSpec().GetNetworkAttachment())).To(BeTrue())
			})

			It("Rejects removing network_attachment when one exists", func() {
				object := createClusterWithNetworkAttachment(privatev1.SubnetLocalReference_builder{Id: "subnet-1"}.Build(), []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: "default-sg"}.Build()})

				_, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id:   object.GetId(),
						Spec: privatev1.ClusterSpec_builder{}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.network_attachment"},
					},
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(Equal(
					"cannot change spec.network_attachment.subnet from 'subnet-1' to '': subnet is immutable",
				))
				stored, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: object.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(proto.Equal(stored.GetObject().GetSpec().GetNetworkAttachment(), object.GetSpec().GetNetworkAttachment())).To(BeTrue())
			})

			It("Rejects replacing the resolved default network_attachment", func() {
				defaults := seedReadyDefaultNetworkingWithNAT(testTenant)
				createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: "test-cluster"}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				object := createResponse.GetObject()

				_, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: object.GetId(),
						Spec: privatev1.ClusterSpec_builder{
							NetworkAttachment: privatev1.ClusterNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: "subnet-1"}.Build(),
							}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.network_attachment"},
					},
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(Equal(
					fmt.Sprintf(
						"cannot change spec.network_attachment.subnet from '%s' to 'subnet-1': subnet is immutable",
						defaults.subnetID,
					),
				))
				stored, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: object.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(proto.Equal(stored.GetObject().GetSpec().GetNetworkAttachment(), object.GetSpec().GetNetworkAttachment())).To(BeTrue())
			})

			It("Rejects changing security_groups with same subnet", func() {
				object := createClusterWithNetworkAttachment(privatev1.SubnetLocalReference_builder{Id: "subnet-1"}.Build(), []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: "default-sg"}.Build()})

				updateResponse, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: object.GetId(),
						Spec: privatev1.ClusterSpec_builder{
							NetworkAttachment: privatev1.ClusterNetworkAttachment_builder{
								Subnet:         privatev1.SubnetLocalReference_builder{Id: "subnet-1"}.Build(),
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: "default-sg"}.Build(), privatev1.SecurityGroupLocalReference_builder{Id: "sg-2"}.Build()},
							}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.network_attachment"},
					},
				}.Build())
				Expect(updateResponse).To(BeNil())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				stored, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: object.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				attachment := stored.GetObject().GetSpec().GetNetworkAttachment()
				Expect(attachment.GetSubnet().GetId()).To(Equal("subnet-1"))
				Expect(attachment.GetSecurityGroups()).To(HaveLen(1))
				Expect(attachment.GetSecurityGroups()[0].GetId()).To(Equal("default-sg"))
			})

			It("Rejects updating security_groups via sub-field mask", func() {
				object := createClusterWithNetworkAttachment(privatev1.SubnetLocalReference_builder{Id: "subnet-1"}.Build(), []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: "default-sg"}.Build()})

				updateResponse, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: object.GetId(),
						Spec: privatev1.ClusterSpec_builder{
							NetworkAttachment: privatev1.ClusterNetworkAttachment_builder{
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: "sg-2"}.Build(), privatev1.SecurityGroupLocalReference_builder{Id: "sg-3"}.Build()},
							}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.network_attachment.security_groups"},
					},
				}.Build())
				Expect(updateResponse).To(BeNil())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				stored, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: object.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				attachment := stored.GetObject().GetSpec().GetNetworkAttachment()
				Expect(attachment.GetSubnet().GetId()).To(Equal("subnet-1"))
				Expect(attachment.GetSecurityGroups()).To(HaveLen(1))
				Expect(attachment.GetSecurityGroups()[0].GetId()).To(Equal("default-sg"))
			})

			It("Accepts an identical network_attachment", func() {
				object := createClusterWithNetworkAttachment(
					privatev1.SubnetLocalReference_builder{Id: "subnet-1"}.Build(),
					[]*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: "default-sg"}.Build()},
				)
				updated, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: object.GetId(),
						Spec: privatev1.ClusterSpec_builder{
							NetworkAttachment: privatev1.ClusterNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: "subnet-1"}.Build(),
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{
									privatev1.SecurityGroupLocalReference_builder{Id: "default-sg"}.Build(),
								},
							}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.network_attachment"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				attachment := updated.GetObject().GetSpec().GetNetworkAttachment()
				Expect(attachment.GetSubnet().GetId()).To(Equal("subnet-1"))
				Expect(attachment.GetSecurityGroups()[0].GetId()).To(Equal("default-sg"))
			})

			It("Passes through when mask does not include network_attachment", func() {
				object := createClusterWithNetworkAttachment(privatev1.SubnetLocalReference_builder{Id: "subnet-1"}.Build(), []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: "default-sg"}.Build()})

				updateResponse, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: object.GetId(),
						Status: privatev1.ClusterStatus_builder{
							State:               privatev1.ClusterState_CLUSTER_STATE_READY,
							StateTransitionTime: timestamppb.New(time.Now().Truncate(time.Second)),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"status.state", "status.state_transition_time"},
					},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				updated := updateResponse.GetObject()
				Expect(updated.GetSpec().GetNetworkAttachment().GetSubnet().GetId()).To(Equal("subnet-1"))
			})

			It("Rejects removing security_groups with same subnet", func() {
				object := createClusterWithNetworkAttachment(privatev1.SubnetLocalReference_builder{Id: "subnet-1"}.Build(), []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: "default-sg"}.Build()})

				_, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: object.GetId(),
						Spec: privatev1.ClusterSpec_builder{
							NetworkAttachment: privatev1.ClusterNetworkAttachment_builder{
								Subnet:         privatev1.SubnetLocalReference_builder{Id: "subnet-1"}.Build(),
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{},
							}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.network_attachment"},
					},
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("security groups are immutable"))
				stored, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: object.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(proto.Equal(stored.GetObject().GetSpec().GetNetworkAttachment(), object.GetSpec().GetNetworkAttachment())).To(BeTrue())
			})

			It("Rejects reordering equivalent security_groups", func() {
				object := createClusterWithNetworkAttachment(
					privatev1.SubnetLocalReference_builder{Id: "subnet-1"}.Build(),
					[]*privatev1.SecurityGroupLocalReference{
						privatev1.SecurityGroupLocalReference_builder{Id: "default-sg"}.Build(),
						privatev1.SecurityGroupLocalReference_builder{Id: "sg-2"}.Build(),
					},
				)

				_, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: object.GetId(),
						Spec: privatev1.ClusterSpec_builder{
							NetworkAttachment: privatev1.ClusterNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: "subnet-1"}.Build(),
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{
									privatev1.SecurityGroupLocalReference_builder{Id: "sg-2"}.Build(),
									privatev1.SecurityGroupLocalReference_builder{Id: "default-sg"}.Build(),
								},
							}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.network_attachment"},
					},
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("security groups are immutable"))
				stored, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: object.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				attachment := stored.GetObject().GetSpec().GetNetworkAttachment()
				Expect(attachment.GetSecurityGroups()).To(HaveLen(2))
				Expect(attachment.GetSecurityGroups()[0].GetId()).To(Equal("default-sg"))
				Expect(attachment.GetSecurityGroups()[1].GetId()).To(Equal("sg-2"))
			})
		})

		Context("Auto external IP attachment immutability", func() {
			createClusterWithAttachment := func() *privatev1.Cluster {
				createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: "test-cluster"}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
							NetworkAttachment: privatev1.ClusterNetworkAttachment_builder{
								Subnet:         privatev1.SubnetLocalReference_builder{Id: "subnet-1"}.Build(),
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: "default-sg"}.Build()},
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				return createResponse.GetObject()
			}

			It("Rejects enabling auto_external_ip_attachment and provisions nothing", func() {
				object := createClusterWithAttachment()

				_, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: object.GetId(),
						Spec: privatev1.ClusterSpec_builder{
							AutoExternalIpAttachment: proto.Bool(true),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.auto_external_ip_attachment"},
					},
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("auto_external_ip_attachment is immutable"))

				eipDao, err := dao.NewGenericDAO[*privatev1.ExternalIP]().
					SetLogger(logger).SetTenancyLogic(tenancy).Build()
				Expect(err).ToNot(HaveOccurred())
				eipList, err := eipDao.List().
					SetFilter(fmt.Sprintf("this.metadata.labels['%s'] == '%s'", autoCreatedForLabel, object.GetId())).
					Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				Expect(eipList.GetItems()).To(BeEmpty())

				attDao, err := dao.NewGenericDAO[*privatev1.ExternalIPAttachment]().
					SetLogger(logger).SetTenancyLogic(tenancy).Build()
				Expect(err).ToNot(HaveOccurred())
				attList, err := attDao.List().
					SetFilter(fmt.Sprintf("this.metadata.labels['%s'] == '%s'", autoCreatedForLabel, object.GetId())).
					Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				Expect(attList.GetItems()).To(BeEmpty())

				stored, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: object.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(stored.GetObject().GetSpec().GetAutoExternalIpAttachment()).To(BeFalse())
			})
		})

		Describe("Tenant-default networking", func() {
			var defaultSubnetID, defaultGroupID string

			BeforeEach(func() {
				subnet, err := findDefaultSubnet(ctx, logger, fixtureDAO[*privatev1.Subnet](), testTenant, "")
				Expect(err).NotTo(HaveOccurred())
				Expect(subnet).NotTo(BeNil())
				defaultSubnetID = subnet.GetId()
				group, err := findDefaultSecurityGroup(ctx, logger, fixtureDAO[*privatev1.SecurityGroup](),
					subnet.GetSpec().GetVirtualNetwork().GetId(), testTenant, "")
				Expect(err).NotTo(HaveOccurred())
				Expect(group).NotTo(BeNil())
				defaultGroupID = group.GetId()
			})
			setSubnetDefaultState := func(state string) {
				subnetsDao, err := dao.NewGenericDAO[*privatev1.Subnet]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				getResponse, err := subnetsDao.Get().SetId(defaultSubnetID).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				subnet := getResponse.GetObject()
				switch state {
				case "missing":
					subnet.GetMetadata().SetLabels(map[string]string{})
				case "pending":
					subnet.GetStatus().SetState(privatev1.SubnetState_SUBNET_STATE_PENDING)
				case "failed":
					subnet.GetStatus().SetState(privatev1.SubnetState_SUBNET_STATE_FAILED)
				case "deleting":
					subnet.GetMetadata().SetFinalizers([]string{"test-finalizer"})
				}
				_, err = subnetsDao.Update().SetObject(subnet).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				if state == "deleting" {
					_, err = subnetsDao.Delete().SetId(defaultSubnetID).Do(ctx)
					Expect(err).ToNot(HaveOccurred())
				}
			}

			setSecurityGroupDefaultState := func(state string) {
				securityGroupsDao, err := dao.NewGenericDAO[*privatev1.SecurityGroup]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				getResponse, err := securityGroupsDao.Get().SetId(defaultGroupID).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				securityGroup := getResponse.GetObject()
				switch state {
				case "missing":
					securityGroup.GetMetadata().SetLabels(map[string]string{})
				case "pending":
					securityGroup.GetStatus().SetState(privatev1.SecurityGroupState_SECURITY_GROUP_STATE_PENDING)
				case "failed":
					securityGroup.GetStatus().SetState(privatev1.SecurityGroupState_SECURITY_GROUP_STATE_FAILED)
				case "deleting":
					securityGroup.GetMetadata().SetFinalizers([]string{"test-finalizer"})
				}
				_, err = securityGroupsDao.Update().SetObject(securityGroup).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				if state == "deleting" {
					_, err = securityGroupsDao.Delete().SetId(defaultGroupID).Do(ctx)
					Expect(err).ToNot(HaveOccurred())
				}
			}

			newOmittedAttachmentRequest := func() *privatev1.ClustersCreateRequest {
				return privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: uuid.New(),
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
						}.Build(),
					}.Build(),
				}.Build()
			}

			newExplicitAttachmentRequest := func() *privatev1.ClustersCreateRequest {
				request := newOmittedAttachmentRequest()
				request.GetObject().GetSpec().SetNetworkAttachment(privatev1.ClusterNetworkAttachment_builder{
					Subnet: privatev1.SubnetLocalReference_builder{Id: "subnet-2"}.Build(),
					SecurityGroups: []*privatev1.SecurityGroupLocalReference{
						privatev1.SecurityGroupLocalReference_builder{Id: "sg-2"}.Build(),
					},
				}.Build())
				return request
			}

			expectNoStoredCluster := func(request *privatev1.ClustersCreateRequest) {
				_, getErr := server.Get(ctx, privatev1.ClustersGetRequest_builder{
					Id: request.GetObject().GetId(),
				}.Build())
				Expect(grpcstatus.Code(getErr)).To(Equal(grpccodes.NotFound))
			}

			DescribeTable("classifies an omitted attachment with an unusable default",
				func(configure func(), code grpccodes.Code, reason string) {
					configure()
					request := newOmittedAttachmentRequest()
					response, err := server.Create(ctx, request)
					Expect(err).To(HaveOccurred())
					Expect(response).To(BeNil())
					st, ok := grpcstatus.FromError(err)
					Expect(ok).To(BeTrue())
					Expect(st.Code()).To(Equal(code))
					Expect(st.Message()).To(ContainSubstring(reason))
					expectNoStoredCluster(request)
				},
				Entry("missing default Subnet", func() { setSubnetDefaultState("missing") },
					grpccodes.InvalidArgument, "no tenant default subnet is available"),
				Entry("pending default Subnet", func() { setSubnetDefaultState("pending") },
					grpccodes.FailedPrecondition, "SUBNET_STATE_PENDING"),
				Entry("failed default Subnet", func() { setSubnetDefaultState("failed") },
					grpccodes.FailedPrecondition, "SUBNET_STATE_FAILED"),
				Entry("deleting default Subnet", func() { setSubnetDefaultState("deleting") },
					grpccodes.FailedPrecondition, "is being deleted"),
				Entry("missing default SecurityGroup", func() { setSecurityGroupDefaultState("missing") },
					grpccodes.InvalidArgument, "no tenant default security group is available"),
				Entry("pending default SecurityGroup", func() { setSecurityGroupDefaultState("pending") },
					grpccodes.FailedPrecondition, "SECURITY_GROUP_STATE_PENDING"),
				Entry("failed default SecurityGroup", func() { setSecurityGroupDefaultState("failed") },
					grpccodes.FailedPrecondition, "SECURITY_GROUP_STATE_FAILED"),
				Entry("deleting default SecurityGroup", func() { setSecurityGroupDefaultState("deleting") },
					grpccodes.FailedPrecondition, "is being deleted"),
			)

			It("resolves ready defaults and stores both references", func() {
				response, err := server.Create(ctx, newOmittedAttachmentRequest())
				Expect(err).ToNot(HaveOccurred())
				Expect(response).ToNot(BeNil())
				attachment := response.GetObject().GetSpec().GetNetworkAttachment()
				Expect(attachment.GetSubnet().GetId()).To(Equal(defaultSubnetID))
				Expect(attachment.GetSecurityGroups()).To(HaveLen(1))
				Expect(attachment.GetSecurityGroups()[0].GetId()).To(Equal(defaultGroupID))
				Expect(response.GetObject().GetSpec().GetNodeSets()["compute"].GetBareMetal().GetFabricInterface()).
					To(Equal("data-0"))

				stored, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{
					Id: response.GetObject().GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				storedAttachment := stored.GetObject().GetSpec().GetNetworkAttachment()
				Expect(storedAttachment.GetSubnet().GetId()).To(Equal(defaultSubnetID))
				Expect(storedAttachment.GetSecurityGroups()).To(HaveLen(1))
				Expect(storedAttachment.GetSecurityGroups()[0].GetId()).To(Equal(defaultGroupID))
			})

			It("preserves a complete explicit attachment without labelled defaults", func() {
				setSubnetDefaultState("missing")
				setSecurityGroupDefaultState("missing")
				request := newExplicitAttachmentRequest()
				response, err := server.Create(ctx, request)
				Expect(err).ToNot(HaveOccurred())
				Expect(response).ToNot(BeNil())
				attachment := response.GetObject().GetSpec().GetNetworkAttachment()
				Expect(attachment.GetSubnet().GetId()).To(Equal("subnet-2"))
				Expect(attachment.GetSubnet().GetName()).To(Equal("subnet-2"))
				Expect(attachment.GetSecurityGroups()).To(HaveLen(1))
				Expect(attachment.GetSecurityGroups()[0].GetId()).To(Equal("sg-2"))
				Expect(attachment.GetSecurityGroups()[0].GetName()).To(Equal("sg-2"))

				stored, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{
					Id: request.GetObject().GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				storedAttachment := stored.GetObject().GetSpec().GetNetworkAttachment()
				Expect(storedAttachment.GetSubnet().GetId()).To(Equal("subnet-2"))
				Expect(storedAttachment.GetSecurityGroups()).To(HaveLen(1))
				Expect(storedAttachment.GetSecurityGroups()[0].GetId()).To(Equal("sg-2"))
			})
		})

		Describe("Catalog item", func() {
			var catalogItemsDao *dao.GenericDAO[*privatev1.ClusterCatalogItem]

			BeforeEach(func() {
				var err error
				catalogItemsDao, err = dao.NewGenericDAO[*privatev1.ClusterCatalogItem]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
			})

			createCatalogItem := func(id string, published bool, fields *privatev1.ClusterCatalogItemFields) {
				if fields == nil {
					fields = &privatev1.ClusterCatalogItemFields{}
				}
				if fields.GetNodeSets() == nil {
					fields = proto.Clone(fields).(*privatev1.ClusterCatalogItemFields)
					fields.SetNodeSets(privatev1.ClusterNodeSetMapPolicy_builder{
						Editable: privatev1.EditableClusterNodeSetMap_builder{
							DefaultValue: privatev1.ClusterNodeSetMap_builder{Items: map[string]*privatev1.ClusterCatalogNodeSet{
								"compute": privatev1.ClusterCatalogNodeSet_builder{Size: 3, BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-bmit-id", Name: "acme-bmit-name", Shared: true}.Build()}.Build()}.Build(),
								"gpu":     privatev1.ClusterCatalogNodeSet_builder{Size: 1, BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-gpu-bmit-id", Name: "acme-gpu-name", Shared: true}.Build()}.Build()}.Build(),
							}}.Build(),
						}.Build(),
					}.Build())
				}
				_, err := catalogItemsDao.Create().SetObject(
					privatev1.ClusterCatalogItem_builder{
						Id: id,
						Metadata: privatev1.Metadata_builder{
							Name:   id + "-name",
							Tenant: testTenant,
						}.Build(),
						Title:     "Test Catalog Item",
						Published: published,
						Template:  privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
						Fields:    fields,
					}.Build(),
				).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
			}

			Describe("add-on operator selections", func() {
				const (
					editableCatalogID = "cat-editable-operators"
					lockedCatalogID   = "cat-locked-operators"
					unsetCatalogID    = "cat-unset-operators"
					firstID           = "first-catalog-operator"
					secondID          = "second-catalog-operator"
					dependencyID      = "catalog-operator-dependency"
				)

				BeforeEach(func() {
					seedAddOnOperator(ctx, firstID, firstID, true)
					seedAddOnOperator(ctx, dependencyID, dependencyID, true)
					second := newTestAddOnOperator(secondID, secondID, true)
					second.SetDependencies([]*privatev1.AddOnOperatorLocalReference{
						privatev1.AddOnOperatorLocalReference_builder{Id: dependencyID}.Build(),
					})
					seedAddOnOperatorObject(ctx, second)

					firstRef := privatev1.AddOnOperatorReference_builder{Id: firstID}.Build()
					secondRef := privatev1.AddOnOperatorReference_builder{Id: secondID}.Build()
					editable := privatev1.AddOnOperatorReferenceListFieldPolicy_builder{
						Editable: privatev1.EditableAddOnOperatorReferenceList_builder{
							DefaultValue: privatev1.AddOnOperatorReferenceList_builder{
								Items: []*privatev1.AddOnOperatorReference{firstRef, secondRef},
							}.Build(),
						}.Build(),
					}.Build()
					locked := privatev1.AddOnOperatorReferenceListFieldPolicy_builder{
						Locked: privatev1.AddOnOperatorReferenceList_builder{
							Items: []*privatev1.AddOnOperatorReference{secondRef},
						}.Build(),
					}.Build()
					createCatalogItem(editableCatalogID, true, privatev1.ClusterCatalogItemFields_builder{AddOnOperators: editable}.Build())
					createCatalogItem(lockedCatalogID, true, privatev1.ClusterCatalogItemFields_builder{AddOnOperators: locked}.Build())
					createCatalogItem(unsetCatalogID, true, nil)
				})

				selectOperator := func(id string) *privatev1.AddOnOperatorReferenceList {
					return privatev1.AddOnOperatorReferenceList_builder{
						Items: []*privatev1.AddOnOperatorReference{privatev1.AddOnOperatorReference_builder{Id: id}.Build()},
					}.Build()
				}

				newOrder := func(catalogID string, selection *privatev1.AddOnOperatorReferenceList) *privatev1.ClustersCreateRequest {
					return privatev1.ClustersCreateRequest_builder{
						Object: privatev1.Cluster_builder{
							Id:       uuid.New(),
							Metadata: privatev1.Metadata_builder{Name: "catalog-operator-order"}.Build(),
							Spec: privatev1.ClusterSpec_builder{
								CatalogItem:    privatev1.ClusterCatalogItemReference_builder{Id: catalogID}.Build(),
								AddOnOperators: selection,
							}.Build(),
							Status: privatev1.ClusterStatus_builder{Hub: "my-hub-id"}.Build(),
						}.Build(),
					}.Build()
				}

				DescribeTable("persists the resolved selection through private Create and Get",
					func(catalogID string, selection *privatev1.AddOnOperatorReferenceList, wantIDs []string, wantPresent bool) {
						request := newOrder(catalogID, selection)
						created, err := server.Create(ctx, request)
						Expect(err).ToNot(HaveOccurred())
						Expect(created.GetObject().GetId()).To(Equal(request.GetObject().GetId()))
						Expect(created.GetObject().GetSpec().HasAddOnOperators()).To(Equal(wantPresent))
						expectAddOnOperatorIDs(created.GetObject().GetSpec().GetAddOnOperators().GetItems(), wantIDs)
						stored, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: created.GetObject().GetId()}.Build())
						Expect(err).ToNot(HaveOccurred())
						Expect(stored.GetObject().GetSpec().HasAddOnOperators()).To(Equal(wantPresent))
						expectAddOnOperatorIDs(stored.GetObject().GetSpec().GetAddOnOperators().GetItems(), wantIDs)
					},
					Entry("editable with selection omitted uses all defaults",
						editableCatalogID, nil, []string{firstID, secondID, dependencyID}, true),
					Entry("editable with explicit empty selection clears the defaults",
						editableCatalogID, &privatev1.AddOnOperatorReferenceList{}, []string{}, true),
					Entry("editable with explicit nonempty selection removes an unselected default",
						editableCatalogID, selectOperator(secondID), []string{secondID, dependencyID}, true),
					Entry("unset with explicit empty selection stays empty",
						unsetCatalogID, &privatev1.AddOnOperatorReferenceList{}, []string{}, true),
					Entry("unset with selection omitted stays absent", unsetCatalogID, nil, []string{}, false),
					Entry("locked with selection omitted uses the locked list",
						lockedCatalogID, nil, []string{secondID, dependencyID}, true),
				)

				DescribeTable("rejects locked overrides without storing a cluster",
					func(selection *privatev1.AddOnOperatorReferenceList) {
						request := newOrder(lockedCatalogID, selection)
						created, err := server.Create(ctx, request)
						Expect(created).To(BeNil())
						expectAddOnOperatorFieldViolation(err, "spec.add_on_operators")
						Expect(grpcstatus.Convert(err).Message()).To(Equal("add_on_operators: field is not editable"))

						_, err = server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: request.GetObject().GetId()}.Build())
						Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
					},
					Entry("explicit empty", &privatev1.AddOnOperatorReferenceList{}),
					Entry("explicit nonempty even when it matches the locked list", selectOperator(secondID)),
				)
			})

			It("Creates cluster with catalog item and populates node sets from its policy", func() {
				createCatalogItem("cat-happy", true, nil)

				response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							CatalogItem: privatev1.ClusterCatalogItemReference_builder{Id: "cat-happy"}.Build(),
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response).ToNot(BeNil())
				object := response.GetObject()
				Expect(object).ToNot(BeNil())
				Expect(object.GetId()).ToNot(BeEmpty())
				Expect(object.GetSpec().GetTemplate().GetId()).To(Equal("my-template-id"))
				Expect(object.GetSpec().GetTemplate().GetName()).To(Equal("my-template-name"))
				Expect(object.GetSpec().GetCatalogItem().GetId()).To(Equal("cat-happy"))

				// Verify node sets are populated from the catalog policy:
				nodeSets := object.GetSpec().GetNodeSets()
				Expect(nodeSets).To(HaveLen(2))
				Expect(nodeSets).To(HaveKey("compute"))
				Expect(nodeSets["compute"].GetBareMetal().GetInstanceType().GetId()).To(Equal("acme-bmit-id"))
				Expect(nodeSets["compute"].GetBareMetal().GetInstanceType().GetName()).To(Equal("acme-bmit-name"))
				Expect(nodeSets["compute"].GetSize()).To(Equal(int32(3)))
				Expect(nodeSets).To(HaveKey("gpu"))
				Expect(nodeSets["gpu"].GetBareMetal().GetInstanceType().GetId()).To(Equal("acme-gpu-bmit-id"))
				Expect(nodeSets["gpu"].GetBareMetal().GetInstanceType().GetName()).To(Equal("acme-gpu-name"))
				Expect(nodeSets["gpu"].GetSize()).To(Equal(int32(1)))
			})

			It("Creates cluster with catalog item specified by name", func() {
				createCatalogItem("cat-by-name", true, nil)

				response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							CatalogItem: privatev1.ClusterCatalogItemReference_builder{Name: "cat-by-name-name"}.Build(),
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response).ToNot(BeNil())
				object := response.GetObject()
				Expect(object).ToNot(BeNil())
				Expect(object.GetSpec().GetTemplate().GetId()).To(Equal("my-template-id"))
			})

			It("Fails when catalog item not found", func() {
				_, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							CatalogItem: privatev1.ClusterCatalogItemReference_builder{Id: "nonexistent"}.Build(),
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.NotFound))
				Expect(status.Message()).To(Equal(
					"catalog item 'nonexistent' not found",
				))
			})

			It("Fails when catalog item is not published", func() {
				createCatalogItem("cat-unpublished", false, nil)

				_, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							CatalogItem: privatev1.ClusterCatalogItemReference_builder{Id: "cat-unpublished"}.Build(),
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.NotFound))
				Expect(status.Message()).To(Equal(
					"catalog item 'cat-unpublished' is not published",
				))
			})

			It("Fails when both catalog_item and template are set", func() {
				_, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							CatalogItem: privatev1.ClusterCatalogItemReference_builder{Id: "any-catalog-item"}.Build(),
							Template:    privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(Equal("catalog_item and template are mutually exclusive"))
			})

			It("Rejects user value for non-editable field", func() {
				createCatalogItem("cat-noneditable", true, privatev1.ClusterCatalogItemFields_builder{Network: privatev1.ClusterNetworkFieldPolicies_builder{PodCidr: privatev1.StringFieldPolicy_builder{Locked: proto.String("10.132.0.0/14")}.Build()}.Build()}.Build())

				_, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							CatalogItem: privatev1.ClusterCatalogItemReference_builder{Id: "cat-noneditable"}.Build(),
							Network:     privatev1.ClusterNetwork_builder{PodCidr: new("10.200.0.0/14")}.Build(),
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("not editable"))
			})

			DescribeTable("validates editable pod CIDRs",
				func(catID string, value string, expectError bool) {
					createCatalogItem(catID, true, privatev1.ClusterCatalogItemFields_builder{Network: privatev1.ClusterNetworkFieldPolicies_builder{PodCidr: privatev1.StringFieldPolicy_builder{Editable: privatev1.EditableStringField_builder{}.Build()}.Build()}.Build()}.Build())

					response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
						Object: privatev1.Cluster_builder{
							Metadata: privatev1.Metadata_builder{
								Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
							}.Build(),
							Spec: privatev1.ClusterSpec_builder{
								CatalogItem: privatev1.ClusterCatalogItemReference_builder{Id: catID}.Build(),
								Network:     privatev1.ClusterNetwork_builder{PodCidr: new(value)}.Build(),
							}.Build(),
							Status: privatev1.ClusterStatus_builder{
								Hub: "my-hub-id",
							}.Build(),
						}.Build(),
					}.Build())
					if expectError {
						Expect(err).To(HaveOccurred())
						status, ok := grpcstatus.FromError(err)
						Expect(ok).To(BeTrue())
						Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
						Expect(status.Message()).To(ContainSubstring("pod_cidr"))
					} else {
						Expect(err).ToNot(HaveOccurred())
						Expect(response.GetObject().GetSpec().GetNetwork().GetPodCidr()).To(Equal(value))
					}
				},
				Entry("rejects malformed value", "cat-cidr-invalid", "300.0.0.0/8", true),
				Entry("accepts a valid CIDR", "cat-cidr-valid", "10.128.0.0/14", false),
			)

			It("Applies default for editable field when not provided", func() {
				createCatalogItem("cat-default", true, privatev1.ClusterCatalogItemFields_builder{Network: privatev1.ClusterNetworkFieldPolicies_builder{PodCidr: privatev1.StringFieldPolicy_builder{Editable: privatev1.EditableStringField_builder{DefaultValue: proto.String("10.132.0.0/14")}.Build()}.Build()}.Build()}.Build())

				response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							CatalogItem: privatev1.ClusterCatalogItemReference_builder{Id: "cat-default"}.Build(),
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				object := response.GetObject()
				Expect(object.GetSpec().GetNetwork().GetPodCidr()).To(Equal("10.132.0.0/14"))
			})

			It("Applies spec defaults from template when created via catalog item", func() {
				// Create a template with spec defaults:
				templatesDao, err := dao.NewGenericDAO[*privatev1.ClusterTemplate]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = templatesDao.Create().
					SetObject(
						privatev1.ClusterTemplate_builder{
							Id: "template-with-defaults",
							Metadata: privatev1.Metadata_builder{
								Name:   "template-with-defaults-name",
								Tenant: testTenant,
							}.Build(),
							Title:       "Template with defaults",
							Description: "Template with spec defaults",
							SpecDefaults: privatev1.ClusterTemplateSpecDefaults_builder{
								Network: privatev1.ClusterNetwork_builder{PodCidr: proto.String("10.132.0.0/14")}.Build(),
							}.Build(),
						}.Build(),
					).
					Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				// Create a catalog item referencing the template with defaults:
				_, err = catalogItemsDao.Create().SetObject(
					privatev1.ClusterCatalogItem_builder{
						Id: "cat-with-defaults",
						Metadata: privatev1.Metadata_builder{
							Name:   "cat-with-defaults-name",
							Tenant: testTenant,
						}.Build(),
						Title:     "Catalog Item with Template Defaults",
						Published: true,
						Template:  privatev1.ClusterTemplateReference_builder{Id: "template-with-defaults"}.Build(),
					}.Build(),
				).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				// Create a cluster via catalog item without specifying a pod CIDR:
				response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							CatalogItem: privatev1.ClusterCatalogItemReference_builder{Id: "cat-with-defaults"}.Build(),
							NodeSets: map[string]*privatev1.ClusterNodeSet{
								"worker": privatev1.ClusterNodeSet_builder{Size: proto.Int32(2), BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-bmit-id", Shared: true}.Build()}.Build()}.Build(),
							},
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				object := response.GetObject()

				// Verify spec defaults from template are applied:
				Expect(object.GetSpec().GetNetwork().GetPodCidr()).To(Equal("10.132.0.0/14"))

				// Verify the explicit Cluster node sets remain populated:
				nodeSets := object.GetSpec().GetNodeSets()
				Expect(nodeSets).To(HaveLen(1))
				Expect(nodeSets).To(HaveKey("worker"))
				Expect(nodeSets["worker"].GetBareMetal().GetInstanceType().GetId()).To(Equal("acme-bmit-id"))
				Expect(nodeSets["worker"].GetSize()).To(Equal(int32(2)))
			})

			It("Applies version from template spec_defaults via catalog item", func() {
				// Seed a non-default ClusterVersion for the template to pin:
				seedClusterVersion(ctx, privatev1.ClusterVersion_builder{
					Id: uuid.New(),
					Metadata: privatev1.Metadata_builder{
						Name:   "4-18-0",
						Tenant: testTenant,
					}.Build(),
					Spec: privatev1.ClusterVersionSpec_builder{
						Image:   "quay.io/openshift-release-dev/ocp-release:4.18.0-multi",
						Enabled: proto.Bool(true),
						Version: "4.18.0",
					}.Build(),
				}.Build())

				// Create a template whose spec_defaults pins version:
				templatesDao, err := dao.NewGenericDAO[*privatev1.ClusterTemplate]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = templatesDao.Create().
					SetObject(
						privatev1.ClusterTemplate_builder{
							Id: "template-version-pinned",
							Metadata: privatev1.Metadata_builder{
								Name:   "template-version-pinned-name",
								Tenant: testTenant,
							}.Build(),
							Title:       "Version-pinned template",
							Description: "Template that pins version via spec_defaults",
							SpecDefaults: privatev1.ClusterTemplateSpecDefaults_builder{
								Version: &privatev1.ClusterVersionReference{Name: "4-18-0"},
							}.Build(),
						}.Build(),
					).
					Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				// Create a catalog item referencing the version-pinned template
				// (no version field_definition):
				_, err = catalogItemsDao.Create().SetObject(
					privatev1.ClusterCatalogItem_builder{
						Id: "cat-version-pinned",
						Metadata: privatev1.Metadata_builder{
							Name:   "cat-version-pinned-name",
							Tenant: testTenant,
						}.Build(),
						Title:     "Catalog Item with Version-Pinned Template",
						Published: true,
						Template:  &privatev1.ClusterTemplateReference{Id: "template-version-pinned"},
					}.Build(),
				).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				// Create a cluster via catalog item without specifying version:
				response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							CatalogItem: &privatev1.ClusterCatalogItemReference{Id: "cat-version-pinned"},
							NodeSets:    map[string]*privatev1.ClusterNodeSet{"worker": privatev1.ClusterNodeSet_builder{Size: proto.Int32(2), BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-bmit-id", Shared: true}.Build()}.Build()}.Build()},
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				// Template spec_defaults.version should win over system default:
				Expect(response.GetObject().GetSpec().GetVersion().GetName()).To(Equal("4-18-0"))
			})

			It("Field definition version overrides template spec_defaults via catalog item", func() {
				// Seed a non-default ClusterVersion for the field_definition to set:
				seedClusterVersion(ctx, privatev1.ClusterVersion_builder{
					Id: uuid.New(),
					Metadata: privatev1.Metadata_builder{
						Name:   "4-19-0",
						Tenant: testTenant,
					}.Build(),
					Spec: privatev1.ClusterVersionSpec_builder{
						Image:   "quay.io/openshift-release-dev/ocp-release:4.19.0-multi",
						Enabled: proto.Bool(true),
						Version: "4.19.0",
					}.Build(),
				}.Build())

				// Create a template whose spec_defaults pins version to 4-17-0
				// (the system default, but specified explicitly as a template default):
				templatesDao, err := dao.NewGenericDAO[*privatev1.ClusterTemplate]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = templatesDao.Create().
					SetObject(
						privatev1.ClusterTemplate_builder{
							Id: "template-fd-override",
							Metadata: privatev1.Metadata_builder{
								Name:   "template-fd-override-name",
								Tenant: testTenant,
							}.Build(),
							Title:       "Template for FD override test",
							Description: "Template whose spec_defaults are overridden by fields",
							SpecDefaults: privatev1.ClusterTemplateSpecDefaults_builder{
								Version: &privatev1.ClusterVersionReference{Name: "4-17-0"},
							}.Build(),
						}.Build(),
					).
					Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				// Create a catalog item with a field_definition that overrides version:
				_, err = catalogItemsDao.Create().SetObject(
					privatev1.ClusterCatalogItem_builder{
						Id: "cat-fd-override",
						Metadata: privatev1.Metadata_builder{
							Name:   "cat-fd-override-name",
							Tenant: testTenant,
						}.Build(),
						Title:     "Catalog Item with FD version override",
						Published: true,
						Template:  &privatev1.ClusterTemplateReference{Id: "template-fd-override"},
						Fields:    privatev1.ClusterCatalogItemFields_builder{Version: privatev1.ClusterVersionReferenceFieldPolicy_builder{Locked: privatev1.ClusterVersionReference_builder{Name: "4-19-0"}.Build()}.Build()}.Build(),
					}.Build(),
				).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				// Create a cluster via catalog item without specifying version:
				response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							CatalogItem: &privatev1.ClusterCatalogItemReference{Id: "cat-fd-override"},
							NodeSets:    map[string]*privatev1.ClusterNodeSet{"worker": privatev1.ClusterNodeSet_builder{Size: proto.Int32(2), BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-bmit-id", Shared: true}.Build()}.Build()}.Build()},
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				// Field definition default should win over template spec_defaults:
				Expect(response.GetObject().GetSpec().GetVersion().GetName()).To(Equal("4-19-0"))
			})

			It("Falls back to system default version via catalog item when nothing sets version", func() {
				// Create a template with no spec_defaults.version:
				templatesDao, err := dao.NewGenericDAO[*privatev1.ClusterTemplate]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = templatesDao.Create().
					SetObject(
						privatev1.ClusterTemplate_builder{
							Id: "template-no-version",
							Metadata: privatev1.Metadata_builder{
								Name:   "template-no-version-name",
								Tenant: testTenant,
							}.Build(),
							Title:       "Template without version default",
							Description: "Template with no spec_defaults.version",
						}.Build(),
					).
					Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				// Create a catalog item with no version field_definition:
				_, err = catalogItemsDao.Create().SetObject(
					privatev1.ClusterCatalogItem_builder{
						Id: "cat-no-version",
						Metadata: privatev1.Metadata_builder{
							Name:   "cat-no-version-name",
							Tenant: testTenant,
						}.Build(),
						Title:     "Catalog Item without version",
						Published: true,
						Template:  &privatev1.ClusterTemplateReference{Id: "template-no-version"},
					}.Build(),
				).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				// Create a cluster via catalog item without specifying version:
				response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							CatalogItem: &privatev1.ClusterCatalogItemReference{Id: "cat-no-version"},
							NodeSets:    map[string]*privatev1.ClusterNodeSet{"worker": privatev1.ClusterNodeSet_builder{Size: proto.Int32(2), BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-bmit-id", Shared: true}.Build()}.Build()}.Build()},
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				// System default (4-17-0) should be used as last resort:
				Expect(response.GetObject().GetSpec().GetVersion().GetName()).To(Equal("4-17-0"))
			})

			It("Fails when catalog item has no template", func() {
				_, err := catalogItemsDao.Create().SetObject(
					privatev1.ClusterCatalogItem_builder{
						Id: "cat-no-template",
						Metadata: privatev1.Metadata_builder{
							Name:   "cat-no-template-name",
							Tenant: testTenant,
						}.Build(),
						Title:     "Catalog Item Without Template",
						Published: true,
					}.Build(),
				).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				_, err = server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							CatalogItem: privatev1.ClusterCatalogItemReference_builder{Id: "cat-no-template"}.Build(),
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("no template"))
			})

			It("Rejects changing catalog_item on update", func() {
				createCatalogItem("cat-immut", true, nil)

				createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: "test-cluster"}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							CatalogItem: privatev1.ClusterCatalogItemReference_builder{Id: "cat-immut"}.Build(),
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				object := createResponse.GetObject()

				_, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: object.GetId(),
						Spec: privatev1.ClusterSpec_builder{
							CatalogItem: privatev1.ClusterCatalogItemReference_builder{Id: "different-catalog-item"}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.catalog_item"},
					},
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(Equal(
					"cannot change spec.catalog_item from 'cat-immut' to 'different-catalog-item': catalog item is immutable",
				))
			})
		})

		It("Allows changing version to a valid version on update", func() {
			versionName := "4-17-0"

			// Create a cluster with an explicit version:
			createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "test-cluster",
					}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: &privatev1.ClusterTemplateReference{Id: "my-template-id"},
						Version:  &privatev1.ClusterVersionReference{Name: versionName},
					}.Build(),
					Status: privatev1.ClusterStatus_builder{
						Hub: "my-hub-id",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := seedClusterObservedVersion(ctx, createResponse.GetObject(), "4.17.0")
			object = openClusterUpgradeGate(ctx, server, object)

			// Seed a second usable ClusterVersion:
			seedClusterVersion(ctx, privatev1.ClusterVersion_builder{
				Id: uuid.New(),
				Metadata: privatev1.Metadata_builder{
					Name:   "4-18-0",
					Tenant: testTenant,
				}.Build(),
				Spec: privatev1.ClusterVersionSpec_builder{
					Image:   "quay.io/openshift-release-dev/ocp-release:4.18.0-multi",
					Enabled: proto.Bool(true),
					Version: "4.18.0",
				}.Build(),
			}.Build())

			// Change the version:
			newVersion := "4-18-0"
			updateResponse, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: privatev1.Cluster_builder{
					Id: object.GetId(),
					Spec: privatev1.ClusterSpec_builder{
						Version: &privatev1.ClusterVersionReference{Name: newVersion},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.version"},
				},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetSpec().GetVersion().GetName()).To(Equal("4-18-0"))
			for _, status := range updateResponse.GetObject().GetStatus().GetNodeSets() {
				Expect(status.GetVersion().GetName()).To(Equal("4-17-0"))
			}

			nodeSets := map[string]*privatev1.ClusterNodeSet{}
			for name, nodeSet := range updateResponse.GetObject().GetSpec().GetNodeSets() {
				nodeSets[name] = proto.Clone(nodeSet).(*privatev1.ClusterNodeSet)
			}
			nodeSets["compute"].SetSize(nodeSets["compute"].GetSize() + 1)
			nodeSets["storage"] = privatev1.ClusterNodeSet_builder{
				Size: proto.Int32(2),
				BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{
					Id: "acme-bmit-id", Shared: true,
				}.Build()}.Build(),
			}.Build()
			updated, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: privatev1.Cluster_builder{
					Id:   object.GetId(),
					Spec: privatev1.ClusterSpec_builder{NodeSets: nodeSets}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.node_sets"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updated.GetObject().GetSpec().GetVersion().GetName()).To(Equal("4-18-0"))
			for _, name := range []string{"compute", "gpu"} {
				Expect(proto.Equal(updated.GetObject().GetStatus().GetNodeSets()[name].GetVersion(),
					object.GetSpec().GetVersion())).To(BeTrue())
			}
			Expect(proto.Equal(updated.GetObject().GetStatus().GetNodeSets()["storage"].GetVersion(),
				updated.GetObject().GetSpec().GetVersion())).To(BeTrue())
		})

		Describe("whole-cluster version updates", func() {
			var cluster *privatev1.Cluster

			BeforeEach(func() {
				projectsDao, err := dao.NewGenericDAO[*privatev1.Project]().
					SetLogger(logger).SetTenancyLogic(tenancy).Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = projectsDao.Create().SetObject(privatev1.Project_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "same-version-project", Tenant: testTenant,
					}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				for _, target := range []struct{ id, name, version, image, project string }{
					{"cv-next", "4-18-0", "4.18.0", "4.18.0-multi", ""},
					{"cv-later", "4-19-0", "4.19.0", "4.19.0-multi", ""},
					{"cv-same", "4-17-0-alias", "4.17.0", "4.17.0-alt", "same-version-project"},
					{"cv-lower", "4-16-0", "4.16.0", "4.16.0-multi", ""},
					{"cv-skew-ok", "4-20-0", "4.20.0", "4.20.0-multi", ""},
					{"cv-skew-too-new", "4-21-0", "4.21.0", "4.21.0-multi", ""},
				} {
					seedClusterVersion(ctx, privatev1.ClusterVersion_builder{
						Id: target.id,
						Metadata: privatev1.Metadata_builder{
							Name: target.name, Tenant: testTenant, Project: target.project,
						}.Build(),
						Spec: privatev1.ClusterVersionSpec_builder{
							Image:   "quay.io/openshift-release-dev/ocp-release:" + target.image,
							Enabled: proto.Bool(true), Version: target.version,
						}.Build(),
					}.Build())
				}
				seedClusterVersion(ctx, privatev1.ClusterVersion_builder{
					Id: "cv-deprecated",
					Metadata: privatev1.Metadata_builder{
						Name: "4-18-1-deprecated", Tenant: testTenant,
					}.Build(),
					Spec: privatev1.ClusterVersionSpec_builder{
						Image:   "quay.io/openshift-release-dev/ocp-release:4.18.1-multi",
						Enabled: proto.Bool(true), Version: "4.18.1",
						State: privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_DEPRECATED,
					}.Build(),
				}.Build())
				seedClusterVersion(ctx, privatev1.ClusterVersion_builder{
					Id: "cv-disabled",
					Metadata: privatev1.Metadata_builder{
						Name: "4-18-2-disabled", Tenant: testTenant,
					}.Build(),
					Spec: privatev1.ClusterVersionSpec_builder{
						Image:   "quay.io/openshift-release-dev/ocp-release:4.18.2-multi",
						Enabled: proto.Bool(false), Version: "4.18.2",
					}.Build(),
				}.Build())
				seedClusterVersion(ctx, privatev1.ClusterVersion_builder{
					Id: "cv-obsolete",
					Metadata: privatev1.Metadata_builder{
						Name: "4-18-3-obsolete", Tenant: testTenant,
					}.Build(),
					Spec: privatev1.ClusterVersionSpec_builder{
						Image:   "quay.io/openshift-release-dev/ocp-release:4.18.3-multi",
						Enabled: proto.Bool(true), Version: "4.18.3",
						State: privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_OBSOLETE,
					}.Build(),
				}.Build())
				seedClusterVersion(ctx, privatev1.ClusterVersion_builder{
					Id: "cv-deleted",
					Metadata: privatev1.Metadata_builder{
						Name: "4-18-4-deleted", Tenant: testTenant,
					}.Build(),
					Spec: privatev1.ClusterVersionSpec_builder{
						Image:   "quay.io/openshift-release-dev/ocp-release:4.18.4-multi",
						Enabled: proto.Bool(true), Version: "4.18.4",
					}.Build(),
				}.Build())
				clusterVersionsDao, err := dao.NewGenericDAO[*privatev1.ClusterVersion]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = clusterVersionsDao.Delete().SetId("cv-deleted").Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				created, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: "whole-cluster-upgrade"}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				cluster = seedClusterObservedVersion(ctx, created.GetObject(), "4.17.0")
			})

			seedCluster := func(mutate func(*privatev1.Cluster)) *privatev1.Cluster {
				GinkgoHelper()
				clustersDao, err := dao.NewGenericDAO[*privatev1.Cluster]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				stored := proto.Clone(cluster).(*privatev1.Cluster)
				if mutate != nil {
					mutate(stored)
				}
				_, err = clustersDao.Update().SetObject(stored).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				return stored
			}

			seedObservedVersions := func(controlPlane string, nodeSets map[string]string) *privatev1.Cluster {
				return seedCluster(func(stored *privatev1.Cluster) {
					stored.GetStatus().SetObservedVersion(controlPlane)
					statuses := map[string]*privatev1.ClusterNodeSetStatus{}
					for name, existing := range stored.GetStatus().GetNodeSets() {
						status := &privatev1.ClusterNodeSetStatus{}
						status.SetVersion(cloneMessage(existing.GetVersion()))
						status.SetObservedVersion(nodeSets[name])
						if nodeSet := stored.GetSpec().GetNodeSets()[name]; nodeSet != nil {
							status.SetSize(nodeSet.GetSize())
						}
						statuses[name] = status
					}
					stored.GetStatus().SetNodeSets(statuses)
				})
			}

			findUpgradeAdmissibleCondition := func(object *privatev1.Cluster) *privatev1.ClusterCondition {
				GinkgoHelper()
				for _, condition := range object.GetStatus().GetConditions() {
					if condition.GetType() == privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_UPGRADE_ADMISSIBLE {
						return condition
					}
				}
				return nil
			}

			sendReadinessFeedback := func(state privatev1.ClusterState,
				controlPlaneReady, workersReady privatev1.ConditionStatus,
				controlPlane string, nodeSets map[string]string) *privatev1.Cluster {
				GinkgoHelper()
				candidate := proto.Clone(cluster).(*privatev1.Cluster)
				candidate.GetStatus().SetState(state)
				candidate.GetStatus().SetStateTransitionTime(timestamppb.New(time.Now().Add(time.Second)))
				conditions := make([]*privatev1.ClusterCondition, 0, len(candidate.GetStatus().GetConditions())+2)
				for _, condition := range candidate.GetStatus().GetConditions() {
					if condition.GetType() != privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_CONTROL_PLANE_AVAILABLE &&
						condition.GetType() != privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_WORKERS_READY {
						conditions = append(conditions, condition)
					}
				}
				conditions = append(conditions,
					privatev1.ClusterCondition_builder{
						Type:               privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_CONTROL_PLANE_AVAILABLE,
						Status:             controlPlaneReady,
						LastTransitionTime: timestamppb.New(time.Now().Add(time.Second)),
					}.Build(),
					privatev1.ClusterCondition_builder{
						Type:               privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_WORKERS_READY,
						Status:             workersReady,
						LastTransitionTime: timestamppb.New(time.Now().Add(time.Second)),
					}.Build())
				candidate.GetStatus().SetConditions(conditions)
				candidate.GetStatus().SetObservedVersion(controlPlane)
				statuses := map[string]*privatev1.ClusterNodeSetStatus{}
				for name, existing := range candidate.GetStatus().GetNodeSets() {
					status := &privatev1.ClusterNodeSetStatus{}
					status.SetVersion(cloneMessage(existing.GetVersion()))
					status.SetObservedVersion(nodeSets[name])
					if nodeSet := candidate.GetSpec().GetNodeSets()[name]; nodeSet != nil {
						status.SetSize(nodeSet.GetSize())
					}
					statuses[name] = status
				}
				candidate.GetStatus().SetNodeSets(statuses)
				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
						"status.state", "status.state_transition_time", "status.conditions",
						"status.observed_version", "status.node_sets",
					}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				cluster = response.GetObject()
				return cluster
			}

			openUpgradeAdmissibility := func() *privatev1.Cluster {
				controlPlane := cluster.GetStatus().GetObservedVersion()
				nodeSets := make(map[string]string, len(cluster.GetSpec().GetNodeSets()))
				for name := range cluster.GetSpec().GetNodeSets() {
					observed := cluster.GetStatus().GetNodeSets()[name].GetObservedVersion()
					if observed == "" {
						observed = controlPlane
					}
					nodeSets[name] = observed
				}
				return sendReadinessFeedback(
					privatev1.ClusterState_CLUSTER_STATE_READY,
					privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
					privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
					controlPlane, nodeSets)
			}

			updateCandidate := func(candidate *privatev1.Cluster) *privatev1.Cluster {
				if candidate.GetSpec().GetVersion().GetId() != cluster.GetSpec().GetVersion().GetId() &&
					!clusterUpgradeAdmissible(cluster.GetStatus()) {
					cluster = openUpgradeAdmissibility()
					candidate.GetStatus().SetStateTransitionTime(
						cluster.GetStatus().GetStateTransitionTime())
				}
				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: candidate,
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				return response.GetObject()
			}

			updateTarget := func(name string) *privatev1.Cluster {
				if !clusterUpgradeAdmissible(cluster.GetStatus()) {
					cluster = openUpgradeAdmissibility()
				}
				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: cluster.GetId(),
						Spec: privatev1.ClusterSpec_builder{
							Version: privatev1.ClusterVersionReference_builder{Name: name}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.version"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				cluster = response.GetObject()
				return cluster
			}

			It("opens the idle gate from readiness and complete observed baselines", func() {
				closedTime := time.Now().Add(-time.Minute).Truncate(time.Second)
				cluster = seedCluster(func(stored *privatev1.Cluster) {
					gate := findUpgradeAdmissibleCondition(stored)
					Expect(gate).NotTo(BeNil())
					gate.SetLastTransitionTime(timestamppb.New(closedTime))
				})
				closed := findUpgradeAdmissibleCondition(cluster)
				Expect(closed).NotTo(BeNil())
				Expect(closed.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))

				opened := sendReadinessFeedback(
					privatev1.ClusterState_CLUSTER_STATE_READY,
					privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
					privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
					"4.17.0",
					map[string]string{"compute": "4.17.0", "gpu": "4.17.0"},
				)

				gate := findUpgradeAdmissibleCondition(opened)
				Expect(gate).NotTo(BeNil())
				Expect(gate.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
				Expect(gate.GetReason()).To(Equal("Admissible"))
				Expect(gate.GetMessage()).To(Equal("A new cluster upgrade request may be admitted."))
				Expect(gate.GetLastTransitionTime().AsTime()).To(BeTemporally(">", closedTime))
				Expect(opened.GetStatus().GetUpgradeHistory()).To(BeEmpty())
				Expect(opened.GetStatus().GetActiveUpgradeAttempt()).To(BeNil())
			})

			It("keeps the gate closed until readiness and every baseline are present", func() {
				missingControlPlane := sendReadinessFeedback(
					privatev1.ClusterState_CLUSTER_STATE_READY,
					privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
					privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
					"",
					map[string]string{"compute": "4.17.0", "gpu": "4.17.0"},
				)
				missingNodeSet := sendReadinessFeedback(
					privatev1.ClusterState_CLUSTER_STATE_READY,
					privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
					privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
					"4.17.0",
					map[string]string{"compute": "4.17.0", "gpu": ""},
				)
				controlPlaneUnavailable := sendReadinessFeedback(
					privatev1.ClusterState_CLUSTER_STATE_READY,
					privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
					privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
					"4.17.0",
					map[string]string{"compute": "4.17.0", "gpu": "4.17.0"},
				)
				workersNotReady := sendReadinessFeedback(
					privatev1.ClusterState_CLUSTER_STATE_READY,
					privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
					privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
					"4.17.0",
					map[string]string{"compute": "4.17.0", "gpu": "4.17.0"},
				)

				for _, object := range []*privatev1.Cluster{missingControlPlane, missingNodeSet, controlPlaneUnavailable, workersNotReady} {
					gate := findUpgradeAdmissibleCondition(object)
					Expect(gate.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
					Expect(gate.GetReason()).To(Equal("AwaitingReadiness"))
				}
			})

			It("keeps blocked cluster states closed and closes the gate on health loss", func() {
				for _, state := range []privatev1.ClusterState{
					privatev1.ClusterState_CLUSTER_STATE_FAILED,
					privatev1.ClusterState_CLUSTER_STATE_DELETING,
					privatev1.ClusterState_CLUSTER_STATE_DELETE_FAILED,
				} {
					blocked := sendReadinessFeedback(state,
						privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
						privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
						"4.17.0",
						map[string]string{"compute": "4.17.0", "gpu": "4.17.0"},
					)
					gate := findUpgradeAdmissibleCondition(blocked)
					Expect(gate.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE), state.String())
					Expect(gate.GetReason()).To(Equal("ClusterStateBlocked"), state.String())
				}

				blockedUpdate, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: cluster.GetId(),
						Spec: privatev1.ClusterSpec_builder{
							Version: privatev1.ClusterVersionReference_builder{Name: "4-18-0"}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.version"}},
				}.Build())
				Expect(err).To(HaveOccurred())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(grpcstatus.Convert(err).Message()).
					To(ContainSubstring("cannot update cluster spec when cluster state is CLUSTER_STATE_DELETE_FAILED"))
				Expect(blockedUpdate).To(BeNil())

				opened := sendReadinessFeedback(
					privatev1.ClusterState_CLUSTER_STATE_PROGRESSING,
					privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
					privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
					"4.17.0",
					map[string]string{"compute": "4.17.0", "gpu": "4.17.0"},
				)
				openTime := findUpgradeAdmissibleCondition(opened).GetLastTransitionTime()
				healthLost := sendReadinessFeedback(
					privatev1.ClusterState_CLUSTER_STATE_PROGRESSING,
					privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
					privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
					"4.17.0",
					map[string]string{"compute": "4.17.0", "gpu": "4.17.0"},
				)

				gate := findUpgradeAdmissibleCondition(healthLost)
				Expect(gate.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
				Expect(gate.GetReason()).To(Equal("AwaitingReadiness"))
				Expect(gate.GetLastTransitionTime().AsTime()).To(BeTemporally(">=", openTime.AsTime()))
			})

			It("does not require a selected-version lookup when adding an idle node set", func() {
				cluster = seedCluster(func(stored *privatev1.Cluster) {
					stored.GetStatus().SetVersionTransitionTime(timestamppb.New(time.Now().Add(time.Second)))
					stored.GetSpec().GetVersion().SetId("missing-cluster-version")
				})
				candidate := proto.Clone(cluster).(*privatev1.Cluster)
				nodeSets := make(map[string]*privatev1.ClusterNodeSet, len(candidate.GetSpec().GetNodeSets())+1)
				for name, nodeSet := range candidate.GetSpec().GetNodeSets() {
					nodeSets[name] = proto.Clone(nodeSet).(*privatev1.ClusterNodeSet)
				}
				nodeSets["storage"] = privatev1.ClusterNodeSet_builder{
					Size:      proto.Int32(1),
					BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-bmit-id", Shared: true}.Build()}.Build(),
				}.Build()
				candidate.GetSpec().SetNodeSets(nodeSets)

				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object:     candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.node_sets"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				updated := response.GetObject()
				Expect(updated.GetSpec().GetVersion().GetId()).To(Equal("missing-cluster-version"))
				storage := updated.GetStatus().GetNodeSets()["storage"]
				Expect(storage).NotTo(BeNil())
				Expect(storage.GetObservedVersion()).To(BeEmpty())
			})

			It("closes and reopens the gate from current readiness observations", func() {
				opened := openUpgradeAdmissibility()
				Expect(clusterUpgradeAdmissible(opened.GetStatus())).To(BeTrue())

				healthLost := sendReadinessFeedback(
					privatev1.ClusterState_CLUSTER_STATE_READY,
					privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
					privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
					"4.17.0",
					map[string]string{"compute": "4.17.0", "gpu": "4.17.0"},
				)
				Expect(clusterUpgradeAdmissible(healthLost.GetStatus())).To(BeFalse())
				Expect(findUpgradeAdmissibleCondition(healthLost).GetReason()).To(Equal("AwaitingReadiness"))

				healthRecovered := sendReadinessFeedback(
					privatev1.ClusterState_CLUSTER_STATE_READY,
					privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
					privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
					"4.17.0",
					map[string]string{"compute": "4.17.0", "gpu": "4.17.0"},
				)
				Expect(clusterUpgradeAdmissible(healthRecovered.GetStatus())).To(BeTrue())
			})

			It("closes the gate until a node-set size change is observed", func() {
				opened := openUpgradeAdmissibility()
				candidate := proto.Clone(opened).(*privatev1.Cluster)
				candidate.GetSpec().GetNodeSets()["compute"].SetSize(4)

				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object:     candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.node_sets"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				updated := response.GetObject()
				cluster = updated
				Expect(updated.GetStatus().GetNodeSets()["compute"].GetSize()).To(Equal(int32(3)))
				Expect(clusterUpgradeAdmissible(updated.GetStatus())).To(BeFalse())

				reopened := sendReadinessFeedback(
					privatev1.ClusterState_CLUSTER_STATE_READY,
					privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
					privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
					"4.17.0",
					map[string]string{"compute": "4.17.0", "gpu": "4.17.0"},
				)
				Expect(reopened.GetStatus().GetNodeSets()["compute"].GetSize()).To(Equal(int32(4)))
				Expect(clusterUpgradeAdmissible(reopened.GetStatus())).To(BeTrue())
			})

			It("admits a combined version and node-set update from the pre-edit gate", func() {
				opened := openUpgradeAdmissibility()
				candidate := proto.Clone(opened).(*privatev1.Cluster)
				candidate.GetSpec().SetVersion(privatev1.ClusterVersionReference_builder{Name: "4-18-0"}.Build())
				nodeSets := make(map[string]*privatev1.ClusterNodeSet, len(candidate.GetSpec().GetNodeSets())+1)
				for name, nodeSet := range candidate.GetSpec().GetNodeSets() {
					nodeSets[name] = proto.Clone(nodeSet).(*privatev1.ClusterNodeSet)
				}
				nodeSets["storage"] = privatev1.ClusterNodeSet_builder{
					Size:      proto.Int32(1),
					BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-bmit-id", Shared: true}.Build()}.Build(),
				}.Build()
				candidate.GetSpec().SetNodeSets(nodeSets)

				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object:     candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.version", "spec.node_sets"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				updated := response.GetObject()
				Expect(updated.GetSpec().GetVersion().GetId()).To(Equal("cv-next"))
				Expect(updated.GetStatus().GetActiveUpgradeAttempt()).NotTo(BeNil())
				Expect(clusterUpgradeAdmissible(updated.GetStatus())).To(BeFalse())

				storage := updated.GetStatus().GetNodeSets()["storage"]
				Expect(storage).NotTo(BeNil())
				Expect(storage.GetObservedVersion()).To(BeEmpty())

				_, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: updated.GetId(),
						Spec: privatev1.ClusterSpec_builder{
							Version: privatev1.ClusterVersionReference_builder{Name: "4-19-0"}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.version"}},
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
				Expect(grpcstatus.Convert(err).Message()).
					To(ContainSubstring("An upgrade attempt is already active."))
			})

			It("ignores caller-supplied gate timestamps and deletion", func() {
				opened := sendReadinessFeedback(
					privatev1.ClusterState_CLUSTER_STATE_PROGRESSING,
					privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
					privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
					"4.17.0",
					map[string]string{"compute": "4.17.0", "gpu": "4.17.0"},
				)
				openTime := findUpgradeAdmissibleCondition(opened).GetLastTransitionTime()

				candidate := proto.Clone(opened).(*privatev1.Cluster)
				findUpgradeAdmissibleCondition(candidate).SetLastTransitionTime(
					timestamppb.New(openTime.AsTime().Add(time.Hour)))
				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object:     candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.conditions"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(findUpgradeAdmissibleCondition(response.GetObject()).GetLastTransitionTime()).To(Equal(openTime))

				candidate = proto.Clone(opened).(*privatev1.Cluster)
				conditions := make([]*privatev1.ClusterCondition, 0, len(candidate.GetStatus().GetConditions()))
				for _, condition := range candidate.GetStatus().GetConditions() {
					if condition.GetType() != privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_UPGRADE_ADMISSIBLE {
						conditions = append(conditions, condition)
					}
				}
				candidate.GetStatus().SetConditions(conditions)
				response, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object:     candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.conditions"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				gate := findUpgradeAdmissibleCondition(response.GetObject())
				Expect(gate).NotTo(BeNil())
				Expect(gate.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
				Expect(gate.GetLastTransitionTime()).To(Equal(openTime))
			})

			It("leaves an idle-added node set unobserved until feedback", func() {
				cluster = sendReadinessFeedback(
					privatev1.ClusterState_CLUSTER_STATE_PROGRESSING,
					privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
					privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
					"4.17.0",
					map[string]string{"compute": "4.17.0", "gpu": "4.17.0"},
				)
				candidate := proto.Clone(cluster).(*privatev1.Cluster)
				nodeSets := make(map[string]*privatev1.ClusterNodeSet, len(candidate.GetSpec().GetNodeSets())+1)
				for name, nodeSet := range candidate.GetSpec().GetNodeSets() {
					nodeSets[name] = proto.Clone(nodeSet).(*privatev1.ClusterNodeSet)
				}
				nodeSets["storage"] = privatev1.ClusterNodeSet_builder{
					Size:      proto.Int32(1),
					BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-bmit-id", Shared: true}.Build()}.Build(),
				}.Build()
				candidate.GetSpec().SetNodeSets(nodeSets)

				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object:     candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.node_sets"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				updated := response.GetObject()

				status := updated.GetStatus().GetNodeSets()["storage"]
				Expect(status).NotTo(BeNil())
				Expect(status.GetObservedVersion()).To(BeEmpty())
				Expect(proto.Equal(status.GetVersion(), updated.GetSpec().GetVersion())).To(BeTrue())
				gate := findUpgradeAdmissibleCondition(updated)
				Expect(gate.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
			})

			rejectTarget := func(reference *privatev1.ClusterVersionReference, message string) {
				_, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: cluster.GetId(),
						Spec: privatev1.ClusterSpec_builder{
							Version: reference,
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.version"}},
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring(message))
			}

			It("creates one aggregate attempt with detailed private state", func() {
				updated := updateTarget("4-18-0")

				Expect(updated.GetSpec().GetVersion().GetId()).To(Equal("cv-next"))
				Expect(updated.GetStatus().GetUpgradeAttemptId()).NotTo(BeEmpty())
				Expect(updated.GetStatus().GetUpgradeHistory()).To(HaveLen(1))
				entry := updated.GetStatus().GetUpgradeHistory()[0]
				Expect(entry.GetAttemptId()).To(Equal(updated.GetStatus().GetUpgradeAttemptId()))
				Expect(entry.GetSourceVersion()).To(Equal("4.17.0"))
				Expect(entry.GetTargetVersion()).To(Equal("4.18.0"))
				Expect(entry.GetState()).To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
				Expect(entry.GetMessage()).To(Equal("Waiting for control plane upgrade"))
				Expect(entry.GetAcceptedTime()).NotTo(BeNil())
				Expect(entry.GetStateTransitionTime()).To(Equal(entry.GetAcceptedTime()))

				active := updated.GetStatus().GetActiveUpgradeAttempt()
				Expect(active).NotTo(BeNil())
				Expect(active.GetControlPlane()).NotTo(BeNil())
				Expect(active.GetControlPlane().GetState()).To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
				Expect(active.GetControlPlane().GetAcceptedTime()).To(Equal(entry.GetAcceptedTime()))
				Expect(active.GetControlPlane().GetStateTransitionTime()).To(Equal(entry.GetStateTransitionTime()))
				Expect(active.GetNodeSets()).To(HaveLen(2))
				Expect(active.GetNodeSets()[0].GetNodeSetId()).To(Equal("compute"))
				Expect(active.GetNodeSets()[1].GetNodeSetId()).To(Equal("gpu"))
				for _, nodeSet := range active.GetNodeSets() {
					Expect(nodeSet.GetState()).To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
					Expect(nodeSet.GetTimeoutNodeCount()).To(BeNumerically(">=", 1))
				}
				Expect(active.GetNodeSetsScheduledTime()).To(BeNil())
				for _, name := range []string{"compute", "gpu"} {
					status := updated.GetStatus().GetNodeSets()[name]
					Expect(status).NotTo(BeNil(), name)
					Expect(status.GetVersion().GetId()).To(Equal("cv-default"), name)
				}
			})

			DescribeTable("rejects invalid whole-cluster targets without mutation",
				func(prepare func(), reference *privatev1.ClusterVersionReference, message string) {
					if prepare != nil {
						prepare()
					}
					before := proto.Clone(cluster).(*privatev1.Cluster)
					rejectTarget(reference, message)
					stored, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{
						Id: cluster.GetId(),
					}.Build())
					Expect(err).ToNot(HaveOccurred())
					Expect(proto.Equal(stored.GetObject().GetSpec(), before.GetSpec())).To(BeTrue())
					storedHistory := stored.GetObject().GetStatus().GetUpgradeHistory()
					beforeHistory := before.GetStatus().GetUpgradeHistory()
					Expect(storedHistory).To(HaveLen(len(beforeHistory)))
					for i := range beforeHistory {
						Expect(proto.Equal(storedHistory[i], beforeHistory[i])).To(BeTrue())
					}
					Expect(proto.Equal(stored.GetObject().GetStatus().GetActiveUpgradeAttempt(),
						before.GetStatus().GetActiveUpgradeAttempt())).To(BeTrue())
					Expect(stored.GetObject().GetStatus().GetUpgradeAttemptId()).
						To(Equal(before.GetStatus().GetUpgradeAttemptId()))
					storedNodeSets := stored.GetObject().GetStatus().GetNodeSets()
					beforeNodeSets := before.GetStatus().GetNodeSets()
					Expect(storedNodeSets).To(HaveLen(len(beforeNodeSets)))
					for name, beforeNodeSet := range beforeNodeSets {
						Expect(proto.Equal(storedNodeSets[name], beforeNodeSet)).To(BeTrue(), name)
					}
				},
				Entry("same semantic version with a different image", nil,
					privatev1.ClusterVersionReference_builder{
						Name: "4-17-0-alias", Project: "same-version-project",
					}.Build(), "must be newer"),
				Entry("older semantic version", nil,
					privatev1.ClusterVersionReference_builder{Name: "4-16-0"}.Build(), "must be newer"),
				Entry("four minor versions newer", nil,
					privatev1.ClusterVersionReference_builder{Name: "4-21-0"}.Build(),
					"more than 3 minor versions newer"),
				Entry("missing catalog target", nil,
					privatev1.ClusterVersionReference_builder{Name: "missing-target"}.Build(), "not found"),
				Entry("disabled catalog target", nil,
					privatev1.ClusterVersionReference_builder{Name: "4-18-2-disabled"}.Build(), "is disabled"),
				Entry("obsolete catalog target", nil,
					privatev1.ClusterVersionReference_builder{Name: "4-18-3-obsolete"}.Build(), "is obsolete"),
				Entry("deleted catalog target", nil,
					privatev1.ClusterVersionReference_builder{Name: "4-18-4-deleted"}.Build(), "not found"),
				Entry("failed cluster state", func() {
					cluster = seedCluster(func(stored *privatev1.Cluster) {
						stored.GetStatus().SetState(privatev1.ClusterState_CLUSTER_STATE_FAILED)
						stored.GetStatus().SetStateTransitionTime(timestamppb.Now())
					})
				}, privatev1.ClusterVersionReference_builder{Name: "4-18-0"}.Build(),
					"cannot update cluster spec"),
				Entry("deleting cluster state", func() {
					cluster = seedCluster(func(stored *privatev1.Cluster) {
						stored.GetStatus().SetState(privatev1.ClusterState_CLUSTER_STATE_DELETING)
						stored.GetStatus().SetStateTransitionTime(timestamppb.Now())
					})
				}, privatev1.ClusterVersionReference_builder{Name: "4-18-0"}.Build(),
					"cannot update cluster spec"),
				Entry("delete-failed cluster state", func() {
					cluster = seedCluster(func(stored *privatev1.Cluster) {
						stored.GetStatus().SetState(privatev1.ClusterState_CLUSTER_STATE_DELETE_FAILED)
						stored.GetStatus().SetStateTransitionTime(timestamppb.Now())
					})
				}, privatev1.ClusterVersionReference_builder{Name: "4-18-0"}.Build(),
					"cannot update cluster spec"),
			)

			It("accepts a target three minor versions newer", func() {
				updated := updateTarget("4-20-0")

				Expect(updated.GetSpec().GetVersion().GetId()).To(Equal("cv-skew-ok"))
				Expect(updated.GetStatus().GetUpgradeHistory()[0].GetTargetVersion()).To(Equal("4.20.0"))
			})

			It("accepts an enabled deprecated target", func() {
				updated := updateTarget("4-18-1-deprecated")

				Expect(updated.GetSpec().GetVersion().GetId()).To(Equal("cv-deprecated"))
				Expect(updated.GetStatus().GetUpgradeHistory()[0].GetTargetVersion()).To(Equal("4.18.1"))
			})

			It("rejects an unchanged target while an attempt is active", func() {
				updated := updateTarget("4-18-0")
				_, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: updated.GetId(),
						Spec: privatev1.ClusterSpec_builder{
							Version: privatev1.ClusterVersionReference_builder{Name: "4-18-0"}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.version"}},
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
				Expect(grpcstatus.Convert(err).Message()).
					To(ContainSubstring("An upgrade attempt is already active."))

				stored, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: updated.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(stored.GetObject().GetStatus().GetUpgradeAttemptId()).
					To(Equal(updated.GetStatus().GetUpgradeAttemptId()))
				Expect(stored.GetObject().GetStatus().GetUpgradeHistory()).To(HaveLen(1))
				Expect(proto.Equal(stored.GetObject().GetStatus().GetActiveUpgradeAttempt(),
					updated.GetStatus().GetActiveUpgradeAttempt())).To(BeTrue())
			})

			It("includes existing NodePools regardless of live observed versions", func() {
				cluster = seedObservedVersions("4.17.0", map[string]string{
					"compute": "4.18.0", "gpu": "4.17.0",
				})
				updated := updateTarget("4-18-0")

				active := updated.GetStatus().GetActiveUpgradeAttempt()
				Expect(active.GetNodeSets()).To(HaveLen(2))
				Expect(active.GetNodeSets()[0].GetNodeSetId()).To(Equal("compute"))
				Expect(active.GetNodeSets()[1].GetNodeSetId()).To(Equal("gpu"))
				Expect(updated.GetStatus().GetNodeSets()["compute"].GetVersion().GetId()).To(Equal("cv-default"))
				Expect(updated.GetStatus().GetNodeSets()["gpu"].GetVersion().GetId()).To(Equal("cv-default"))
			})

			It("excludes a node set added in the same accepted edit", func() {
				candidate := proto.Clone(cluster).(*privatev1.Cluster)
				candidate.GetSpec().SetVersion(privatev1.ClusterVersionReference_builder{Name: "4-18-0"}.Build())
				nodeSets := make(map[string]*privatev1.ClusterNodeSet, len(candidate.GetSpec().GetNodeSets())+1)
				for name, nodeSet := range candidate.GetSpec().GetNodeSets() {
					nodeSets[name] = proto.Clone(nodeSet).(*privatev1.ClusterNodeSet)
				}
				nodeSets["storage"] = privatev1.ClusterNodeSet_builder{
					Size: proto.Int32(2),
					BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{
						Id: "acme-bmit-id", Shared: true,
					}.Build()}.Build(),
				}.Build()
				candidate.GetSpec().SetNodeSets(nodeSets)

				updated := updateCandidate(candidate)

				Expect(updated.GetStatus().GetUpgradeHistory()).To(HaveLen(1))
				active := updated.GetStatus().GetActiveUpgradeAttempt()
				Expect(active.GetNodeSets()).To(HaveLen(2))
				Expect(active.GetNodeSets()[0].GetNodeSetId()).To(Equal("compute"))
				Expect(active.GetNodeSets()[1].GetNodeSetId()).To(Equal("gpu"))
				Expect(updated.GetStatus().GetNodeSets()["storage"].GetVersion().GetId()).To(Equal("cv-next"))
				Expect(updated.GetStatus().GetNodeSets()["storage"].GetObservedVersion()).To(BeEmpty())
				for _, name := range []string{"compute", "gpu"} {
					Expect(updated.GetStatus().GetNodeSets()[name].GetVersion().GetId()).To(Equal("cv-default"), name)
				}
			})

			It("allows scaling during an active upgrade and freezes the accepted node count", func() {
				candidate := proto.Clone(cluster).(*privatev1.Cluster)
				candidate.GetSpec().SetVersion(privatev1.ClusterVersionReference_builder{Name: "4-18-0"}.Build())
				candidate.GetSpec().GetNodeSets()["compute"].SetSize(7)

				updated := updateCandidate(candidate)

				active := updated.GetStatus().GetActiveUpgradeAttempt()
				Expect(active.GetNodeSets()).To(HaveLen(2))
				Expect(active.GetNodeSets()[0].GetNodeSetId()).To(Equal("compute"))
				Expect(active.GetNodeSets()[0].GetTimeoutNodeCount()).To(Equal(int32(7)))

				candidate = proto.Clone(updated).(*privatev1.Cluster)
				// Scaling while an attempt is active is intentional. The accepted
				// attempt keeps its frozen node count; only a new version selection is rejected.
				candidate.GetSpec().GetNodeSets()["compute"].SetSize(9)
				scaled := updateCandidate(candidate)
				Expect(scaled.GetSpec().GetNodeSets()["compute"].GetSize()).To(Equal(int32(9)))
				Expect(scaled.GetStatus().GetUpgradeAttemptId()).To(Equal(updated.GetStatus().GetUpgradeAttemptId()))
				Expect(scaled.GetStatus().GetActiveUpgradeAttempt().GetNodeSets()[0].GetTimeoutNodeCount()).To(Equal(int32(7)))
			})

			It("does not infer control-plane success from a live observed version", func() {
				cluster = seedObservedVersions("4.17.0", map[string]string{
					"compute": "4.17.0", "gpu": "4.18.0",
				})
				updated := updateTarget("4-18-0")

				entry := updated.GetStatus().GetUpgradeHistory()[0]
				Expect(entry.GetState()).To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
				active := updated.GetStatus().GetActiveUpgradeAttempt()
				Expect(active.GetControlPlane().GetState()).To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
				Expect(active.GetNodeSets()).To(HaveLen(2))
				Expect(active.GetNodeSets()[0].GetNodeSetId()).To(Equal("compute"))
				Expect(active.GetNodeSets()[1].GetNodeSetId()).To(Equal("gpu"))
				Expect(active.GetNodeSetsScheduledTime()).To(BeNil())
				Expect(updated.GetStatus().GetNodeSets()["compute"].GetVersion().GetId()).To(Equal("cv-default"))
				Expect(updated.GetStatus().GetNodeSets()["gpu"].GetVersion().GetId()).To(Equal("cv-default"))
				Expect(updated.GetStatus().GetUpgradeHistory()[0].GetMessage()).
					To(Equal("Waiting for control plane upgrade"))
			})

			It("does not schedule a node set removed in the accepted edit", func() {
				cluster = seedObservedVersions("4.17.0", map[string]string{
					"compute": "4.17.0", "gpu": "4.17.0",
				})
				candidate := proto.Clone(cluster).(*privatev1.Cluster)
				candidate.GetSpec().SetVersion(privatev1.ClusterVersionReference_builder{Name: "4-18-0"}.Build())
				delete(candidate.GetSpec().GetNodeSets(), "gpu")

				updated := updateCandidate(candidate)

				active := updated.GetStatus().GetActiveUpgradeAttempt()
				Expect(active.GetNodeSets()).To(HaveLen(1))
				Expect(active.GetNodeSets()[0].GetNodeSetId()).To(Equal("compute"))
				Expect(updated.GetStatus().GetNodeSets()["compute"].GetVersion().GetId()).To(Equal("cv-default"))
				Expect(updated.GetStatus().GetNodeSets()["gpu"].GetVersion().GetId()).To(Equal("cv-default"))

				feedback := proto.Clone(updated).(*privatev1.Cluster)
				controlPlane := feedback.GetStatus().GetActiveUpgradeAttempt().GetControlPlane()
				controlPlane.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
				controlPlane.SetStateTransitionTime(timestamppb.New(controlPlane.GetStateTransitionTime().AsTime().Add(time.Second)))
				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: feedback,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
						"status.upgrade_attempt_id", "status.active_upgrade_attempt",
					}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				scheduled := response.GetObject()
				Expect(scheduled.GetStatus().GetActiveUpgradeAttempt().GetNodeSetsScheduledTime()).NotTo(BeNil())
				Expect(scheduled.GetStatus().GetNodeSets()["compute"].GetVersion().GetId()).To(Equal("cv-next"))
				Expect(scheduled.GetSpec().GetNodeSets()).NotTo(HaveKey("gpu"))
				if gpuStatus, ok := scheduled.GetStatus().GetNodeSets()["gpu"]; ok {
					Expect(gpuStatus.GetVersion().GetId()).To(Equal("cv-default"))
				}
			})

			It("requires upgrade success feedback when live versions already match the target", func() {
				cluster = seedObservedVersions("4.18.0", map[string]string{
					"compute": "4.18.0", "gpu": "4.18.0",
				})
				updated := updateTarget("4-18-0")

				Expect(updated.GetStatus().GetUpgradeAttemptId()).NotTo(BeEmpty())
				Expect(updated.GetStatus().GetUpgradeHistory()).To(HaveLen(1))
				Expect(updated.GetStatus().GetUpgradeHistory()[0].GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
				active := updated.GetStatus().GetActiveUpgradeAttempt()
				Expect(active.GetControlPlane().GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
				Expect(active.GetNodeSets()).To(HaveLen(2))
				Expect(active.GetNodeSetsScheduledTime()).To(BeNil())
			})

			sendControlPlaneState := func(cluster *privatev1.Cluster,
				state privatev1.ClusterUpgradeState) *privatev1.Cluster {
				candidate := proto.Clone(cluster).(*privatev1.Cluster)
				controlPlane := candidate.GetStatus().GetActiveUpgradeAttempt().GetControlPlane()
				controlPlane.SetState(state)
				controlPlane.SetStateTransitionTime(
					timestamppb.New(cluster.GetStatus().GetActiveUpgradeAttempt().GetControlPlane().
						GetStateTransitionTime().AsTime().Add(time.Second)))
				candidate.GetStatus().SetUpgradeHistory(nil)
				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
						"status.upgrade_attempt_id", "status.active_upgrade_attempt",
					}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				return response.GetObject()
			}

			It("schedules a lagging node pool when the control plane was already at the target", func() {
				cluster = seedObservedVersions("4.18.0", map[string]string{
					"compute": "4.17.0", "gpu": "4.18.0",
				})
				accepted := updateTarget("4-18-0")
				Expect(accepted.GetStatus().GetUpgradeHistory()[0].GetSourceVersion()).To(Equal("4.18.0"))
				Expect(accepted.GetStatus().GetActiveUpgradeAttempt().GetNodeSetsScheduledTime()).To(BeNil())

				scheduled := sendControlPlaneState(accepted,
					privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
				Expect(scheduled.GetStatus().GetObservedVersion()).To(Equal("4.18.0"))
				Expect(scheduled.GetStatus().GetNodeSets()["compute"].GetVersion().GetId()).To(Equal("cv-next"))
				Expect(scheduled.GetStatus().GetActiveUpgradeAttempt().GetNodeSetsScheduledTime()).NotTo(BeNil())
			})

			Context("OSAC-9490 release payload admission", func() {
				const (
					targetVersion = "4.22.0"
					sourceID      = "cv-rhcos"
					targetID      = "cv-ga"
					orderName     = "payload-test"
					namespace     = "hosted"
				)
				releaseImage := "registry.example.test/ocp/release@sha256:" + strings.Repeat("a", 64)
				newerImage := "registry.example.test/ocp/release@sha256:" + strings.Repeat("b", 64)
				var hostedCluster, controlPlane, compute, gpu *unstructured.Unstructured

				resource := func(kind, ns, name string, spec, status map[string]any) *unstructured.Unstructured {
					obj := &unstructured.Unstructured{Object: map[string]any{"spec": spec, "status": status}}
					obj.SetAPIVersion("hypershift.openshift.io/v1beta1")
					obj.SetKind(kind)
					obj.SetNamespace(ns)
					obj.SetName(name)
					obj.SetGeneration(2)
					obj.SetLabels(map[string]string{"osac.openshift.io/cluster-order": orderName})
					return obj
				}
				conditions := func(values map[string]string) []any {
					result := make([]any, 0, len(values))
					for kind, value := range values {
						result = append(result, map[string]any{
							"type": kind, "status": value, "observedGeneration": int64(2), "reason": "AsExpected",
						})
					}
					return result
				}
				releaseSpec := func(image string) map[string]any {
					return map[string]any{"release": map[string]any{"image": image}}
				}
				nodePool := func(name string, replicas int32) *unstructured.Unstructured {
					spec := releaseSpec(releaseImage)
					spec["clusterName"] = orderName
					pool := resource("NodePool", namespace, name, spec, map[string]any{
						"version": targetVersion, "replicas": int64(replicas),
						"conditions": conditions(map[string]string{
							"UpdatingVersion": "False", "UpdatingConfig": "False",
							"AllMachinesReady": "True", "Ready": "True", "ValidReleaseImage": "True",
						}),
					})
					pool.SetLabels(map[string]string{
						"osac.openshift.io/cluster-order": orderName, "osac.openshift.io/node-set": name,
					})
					pool.SetUID(types.UID("pool-" + name))
					pool.SetResourceVersion("2")
					return pool
				}
				useHubWithEvidence := func(changeEvidence func(*osacv1alpha1.NodeRequestStatus), objects ...*unstructured.Unstructured) {
					GinkgoHelper()
					hubScheme, err := scheme.NewHub()
					Expect(err).NotTo(HaveOccurred())
					order := &osacv1alpha1.ClusterOrder{
						ObjectMeta: metav1.ObjectMeta{
							Name: orderName, Namespace: "hub",
							Labels: map[string]string{labels.ClusterOrderUuid: cluster.GetId()},
						},
					}
					order.SetClusterReferenceNamespace(namespace)
					order.SetClusterReferenceHostedClusterName(orderName)
					builder := fake.NewClientBuilder().WithScheme(hubScheme)
					for _, object := range objects {
						builder.WithObjects(object)
						if object.GetKind() == "NodePool" {
							status := osacv1alpha1.NodeRequestStatus{
								NodeSet: object.GetLabels()[hypershift.NodeSetLabel],
								AppliedRelease: &osacv1alpha1.NodePoolReleaseObservation{
									NodePoolUID: string(object.GetUID()), ResourceVersion: object.GetResourceVersion(),
									Digest: hypershift.ReleaseDigest(releaseImage),
								},
							}
							if changeEvidence != nil {
								changeEvidence(&status)
							}
							order.Status.NodeRequests = append(order.Status.NodeRequests, status)
						}
					}
					provider := NewMockHubClientProvider(gomock.NewController(GinkgoT()))
					provider.EXPECT().GetClient(gomock.Any(), "fixture-hub").
						Return(&HubClientInfo{Client: builder.WithObjects(order).Build(), Namespace: order.Namespace}, nil).AnyTimes()
					server.clusterUpgradeHubClient = provider.GetClient
				}
				useHub := func(objects ...*unstructured.Unstructured) {
					useHubWithEvidence(nil, objects...)
				}
				versionRequest := func(target string, nodeSets map[string]*privatev1.ClusterNodeSet) *privatev1.ClustersUpdateRequest {
					GinkgoHelper()
					paths := []string{"spec.version"}
					if nodeSets != nil {
						paths = append(paths, "spec.node_sets")
					}
					return privatev1.ClustersUpdateRequest_builder{
						Object: privatev1.Cluster_builder{
							Id: cluster.GetId(),
							Spec: privatev1.ClusterSpec_builder{
								Version:  privatev1.ClusterVersionReference_builder{Id: target}.Build(),
								NodeSets: nodeSets,
							}.Build(),
						}.Build(),
						UpdateMask: &fieldmaskpb.FieldMask{Paths: paths},
					}.Build()
				}

				requestVersion := func(target string, nodeSets map[string]*privatev1.ClusterNodeSet) (
					*privatev1.ClustersUpdateResponse, error) {
					GinkgoHelper()
					return server.Update(ctx, versionRequest(target, nodeSets))
				}

				BeforeEach(func() {
					for _, version := range []struct{ id, name, version, image string }{
						{sourceID, "4-22-0-rhcos", "4.22.0-rhcos", releaseImage},
						{targetID, "4-22-0", targetVersion, releaseImage},
						{"cv-new-payload", "4-22-1", "4.22.1", newerImage},
					} {
						seedClusterVersion(ctx, privatev1.ClusterVersion_builder{
							Id:       version.id,
							Metadata: privatev1.Metadata_builder{Name: version.name, Tenant: testTenant}.Build(),
							Spec: privatev1.ClusterVersionSpec_builder{
								Version: version.version, Image: version.image, Enabled: proto.Bool(true),
							}.Build(),
						}.Build())
					}
					cluster = seedCluster(func(stored *privatev1.Cluster) {
						reference := privatev1.ClusterVersionReference_builder{Id: sourceID, Name: "4-22-0-rhcos"}.Build()
						stored.GetSpec().SetVersion(reference)
						stored.GetStatus().SetHub("fixture-hub")
						stored.GetStatus().SetVersionTransitionTime(timestamppb.Now())
						stored.GetStatus().SetObservedVersion(targetVersion)
						for _, status := range stored.GetStatus().GetNodeSets() {
							status.SetVersion(reference)
							status.SetObservedVersion(targetVersion)
						}
					})
					cluster = openUpgradeAdmissibility()
					history := func() map[string]any {
						return map[string]any{
							"observedGeneration": int64(2),
							"desired":            map[string]any{"image": releaseImage, "version": targetVersion},
							"history": []any{map[string]any{
								"image": releaseImage, "version": targetVersion, "state": "Completed",
							}},
						}
					}
					hostedCluster = resource("HostedCluster", namespace, orderName, releaseSpec(releaseImage), map[string]any{
						"conditions": conditions(map[string]string{
							"Available": "True", "Degraded": "False",
							"ClusterVersionSucceeding": "True", "ClusterVersionProgressing": "False",
						}),
					})
					controlPlane = resource("HostedControlPlane", namespace+"-"+orderName, orderName,
						map[string]any{"releaseImage": releaseImage},
						map[string]any{"controlPlaneVersion": history(), "versionStatus": history()})
					controlPlane.SetAnnotations(map[string]string{"hypershift.openshift.io/cluster": namespace + "/" + orderName})
					compute = nodePool("compute", cluster.GetSpec().GetNodeSets()["compute"].GetSize())
					gpu = nodePool("gpu", cluster.GetSpec().GetNodeSets()["gpu"].GetSize())
				})

				It("rejects a confirmed no-op without persisting or scheduling anything", func() {
					useHub(hostedCluster, controlPlane, compute, gpu)
					before, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: cluster.GetId()}.Build())
					Expect(err).NotTo(HaveOccurred())

					response, err := requestVersion(targetID, nil)

					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
					Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("already running the target release"))
					Expect(response).To(BeNil())
					after, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: cluster.GetId()}.Build())
					Expect(err).NotTo(HaveOccurred())
					Expect(proto.Equal(after.GetObject(), before.GetObject())).To(BeTrue())
				})

				It("asks the caller to retry when all live probe slots are in use", func() {
					useHub(hostedCluster, controlPlane, compute, gpu)
					for range cap(clusterUpgradeProbeSlots) {
						clusterUpgradeProbeSlots <- struct{}{}
					}
					DeferCleanup(func() {
						for range cap(clusterUpgradeProbeSlots) {
							<-clusterUpgradeProbeSlots
						}
					})
					before, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: cluster.GetId()}.Build())
					Expect(err).NotTo(HaveOccurred())

					response, err := requestVersion(targetID, nil)

					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.Unavailable))
					Expect(response).To(BeNil())
					after, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: cluster.GetId()}.Build())
					Expect(err).NotTo(HaveOccurred())
					Expect(proto.Equal(after.GetObject(), before.GetObject())).To(BeTrue())
				})

				It("uses only retained node sets to decide if there is work to do", func() {
					Expect(unstructured.SetNestedField(gpu.Object, "4.21.0", "status", "version")).To(Succeed())
					useHub(hostedCluster, controlPlane, compute, gpu)
					nodeSets := map[string]*privatev1.ClusterNodeSet{"compute": cluster.GetSpec().GetNodeSets()["compute"]}

					_, err := requestVersion(targetID, nodeSets)

					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
					Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("already running the target release"))
				})

				It("schedules a node-pool-only attempt and uses correlated worker feedback to finish it", func() {
					Expect(unstructured.SetNestedField(compute.Object, "4.21.0", "status", "version")).To(Succeed())
					Expect(unstructured.SetNestedField(compute.Object, "registry.example.test/ocp/release@sha256:"+strings.Repeat("c", 64), "spec", "release", "image")).To(Succeed())
					cluster = sendReadinessFeedback(privatev1.ClusterState_CLUSTER_STATE_READY,
						privatev1.ConditionStatus_CONDITION_STATUS_TRUE, privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
						targetVersion, map[string]string{"compute": "4.21.0", "gpu": targetVersion})
					useHub(hostedCluster, controlPlane, compute, gpu)

					response, err := requestVersion(targetID, nil)
					Expect(err).NotTo(HaveOccurred())
					accepted := response.GetObject()
					status := accepted.GetStatus()
					attemptID := status.GetUpgradeAttemptId()
					active := status.GetActiveUpgradeAttempt()
					succeeded := privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED
					pending := privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING
					progressing := privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING
					Expect(attemptID).NotTo(BeEmpty())
					Expect(active.GetControlPlane().GetState()).To(Equal(succeeded))
					Expect(active.GetNodeSetsScheduledTime()).NotTo(BeNil())
					Expect(active.GetNodeSets()).To(HaveLen(2))
					Expect(status.GetUpgradeHistory()).To(HaveLen(1))
					Expect(status.GetUpgradeHistory()[0].GetAttemptId()).To(Equal(attemptID))
					Expect(status.GetUpgradeHistory()[0].GetState()).To(Equal(progressing))
					Expect(status.GetNodeSets()["compute"].GetVersion().GetId()).To(Equal(targetID))

					finishPool := func(id string, poolIndex int) *privatev1.Cluster {
						GinkgoHelper()
						feedback := proto.Clone(active).(*privatev1.ClusterUpgradeAttemptState)
						// Worker completion does not include any new control-plane feedback.
						feedback.ClearControlPlane()
						pool := feedback.GetNodeSets()[poolIndex]
						pool.SetState(succeeded)
						pool.SetStateTransitionTime(timestamppb.New(pool.GetStateTransitionTime().AsTime().Add(time.Second)))
						result, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
							Object: privatev1.Cluster_builder{
								Id: cluster.GetId(),
								Status: privatev1.ClusterStatus_builder{
									UpgradeAttemptId: id, ActiveUpgradeAttempt: feedback,
								}.Build(),
							}.Build(),
							UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
								"status.upgrade_attempt_id", "status.active_upgrade_attempt",
							}},
						}.Build())
						Expect(err).NotTo(HaveOccurred())
						return result.GetObject()
					}
					mismatched := finishPool("previous-attempt", 0).GetStatus()
					Expect(mismatched.GetActiveUpgradeAttempt().GetNodeSets()[0].GetState()).To(Equal(pending))
					Expect(mismatched.GetNodeSets()["compute"].GetObservedVersion()).To(Equal("4.21.0"))

					partial := finishPool(attemptID, 0).GetStatus()
					Expect(partial.GetActiveUpgradeAttempt().GetNodeSets()[0].GetState()).To(Equal(succeeded))
					Expect(partial.GetNodeSets()["compute"].GetObservedVersion()).To(Equal(targetVersion))
					Expect(partial.GetUpgradeHistory()[0].GetState()).To(Equal(progressing))

					complete := finishPool(attemptID, 1).GetStatus()
					Expect(complete.GetActiveUpgradeAttempt()).To(BeNil())
					Expect(complete.GetUpgradeHistory()).To(HaveLen(1))
					Expect(complete.GetUpgradeHistory()[0].GetAttemptId()).To(Equal(attemptID))
					Expect(complete.GetUpgradeHistory()[0].GetState()).To(Equal(succeeded))
					Expect(clusterUpgradeAdmissible(complete)).To(BeTrue())
				})

				It("uses the normal control-plane-first path for a genuinely newer release", func() {
					useHub(hostedCluster, controlPlane, compute, gpu)

					response, err := requestVersion("cv-new-payload", nil)

					Expect(err).NotTo(HaveOccurred())
					active := response.GetObject().GetStatus().GetActiveUpgradeAttempt()
					Expect(active.GetControlPlane().GetState()).
						To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
					Expect(active.GetNodeSetsScheduledTime()).To(BeNil())
				})

				It("keeps the control plane pending if completed history reports a different payload with the same version", func() {
					guest, _, err := unstructured.NestedSlice(controlPlane.Object, "status", "versionStatus", "history")
					Expect(err).NotTo(HaveOccurred())
					guest[0].(map[string]any)["image"] = newerImage
					Expect(unstructured.SetNestedSlice(controlPlane.Object, guest, "status", "versionStatus", "history")).To(Succeed())
					useHub(hostedCluster, controlPlane, compute, gpu)

					response, err := requestVersion(targetID, nil)

					Expect(err).NotTo(HaveOccurred())
					active := response.GetObject().GetStatus().GetActiveUpgradeAttempt()
					Expect(active.GetControlPlane().GetState()).
						To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
					Expect(active.GetNodeSetsScheduledTime()).To(BeNil())
				})

				It("does not infer a no-op from display versions and matching catalog images alone", func() {
					useHub(hostedCluster, controlPlane, compute)
					response, err := requestVersion(targetID, nil)
					Expect(err).NotTo(HaveOccurred())
					Expect(response.GetObject().GetStatus().GetUpgradeAttemptId()).NotTo(BeEmpty())
				})

				DescribeTable("falls through to worker-only admission for unconfirmed worker payloads", func(change func(*osacv1alpha1.NodeRequestStatus)) {
					useHubWithEvidence(func(status *osacv1alpha1.NodeRequestStatus) {
						if status.NodeSet == "compute" {
							change(status)
						}
					}, hostedCluster, controlPlane, compute, gpu)

					response, err := requestVersion(targetID, nil)

					Expect(err).NotTo(HaveOccurred())
					active := response.GetObject().GetStatus().GetActiveUpgradeAttempt()
					Expect(active.GetControlPlane().GetState()).To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED))
					Expect(active.GetNodeSetsScheduledTime()).NotTo(BeNil())
				},
					Entry("same version and requested image with a different applied digest", func(status *osacv1alpha1.NodeRequestStatus) {
						status.AppliedRelease.Digest = hypershift.ReleaseDigest(newerImage)
					}),
					Entry("missing applied payload evidence", func(status *osacv1alpha1.NodeRequestStatus) {
						status.AppliedRelease = nil
					}),
					Entry("applied payload evidence from an earlier pool revision", func(status *osacv1alpha1.NodeRequestStatus) {
						status.AppliedRelease.ResourceVersion = "1"
					}),
					Entry("applied payload evidence from the replaced pool", func(status *osacv1alpha1.NodeRequestStatus) {
						status.AppliedRelease.NodePoolUID = "previous-pool"
					}),
				)

				It("reads the Hub before taking write locks and ignores evidence from a prior cluster revision", func() {
					useHub(hostedCluster, controlPlane, compute, gpu)
					hub := server.clusterUpgradeHubClient
					Expect(suiteTx.End(ctx)).To(Succeed())
					suiteTx = nil

					provider := NewMockHubClientProvider(gomock.NewController(GinkgoT()))
					provider.EXPECT().GetClient(gomock.Any(), "fixture-hub").
						DoAndReturn(func(probeCtx context.Context, id string) (*HubClientInfo, error) {
							_, err := database.WithNewTx(probeCtx, func(otherCtx context.Context) (*privatev1.ClustersUpdateResponse, error) {
								tx, err := database.TxFromContext(otherCtx)
								Expect(err).NotTo(HaveOccurred())
								var acquired int
								Expect(tx.QueryRow(otherCtx, "select 1 from tenants where id = $1 for no key update nowait",
									testTenant).Scan(&acquired)).To(Succeed())
								Expect(tx.QueryRow(otherCtx, "select 1 from clusters where id = $1 for update nowait",
									cluster.GetId()).Scan(&acquired)).To(Succeed())
								update := privatev1.Cluster_builder{Id: cluster.GetId(), Status: &privatev1.ClusterStatus{}}.Build()
								update.GetStatus().SetObservedVersion("4.22.1")
								return server.Update(otherCtx, privatev1.ClustersUpdateRequest_builder{
									Object:     update,
									UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.observed_version"}},
								}.Build())
							})
							Expect(err).NotTo(HaveOccurred())
							return hub(probeCtx, id)
						})
					server.clusterUpgradeHubClient = provider.GetClient

					response, err := database.WithNewTx(ctx, func(updateCtx context.Context) (*privatev1.ClustersUpdateResponse, error) {
						return server.Update(updateCtx, versionRequest(targetID, nil))
					})

					Expect(err).NotTo(HaveOccurred())
					updated := response.GetObject()
					Expect(updated.GetStatus().GetObservedVersion()).To(Equal("4.22.1"))
					active := updated.GetStatus().GetActiveUpgradeAttempt()
					Expect(active.GetControlPlane().GetState()).
						To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
					Expect(active.GetNodeSetsScheduledTime()).To(BeNil())
				})

				It("still persists the normal attempt when the optional hub lookup fails", func() {
					provider := NewMockHubClientProvider(gomock.NewController(GinkgoT()))
					provider.EXPECT().GetClient(gomock.Any(), "fixture-hub").
						DoAndReturn(func(probeCtx context.Context, _ string) (*HubClientInfo, error) {
							tx, err := database.TxFromContext(probeCtx)
							Expect(err).NotTo(HaveOccurred())
							_, err = tx.Exec(probeCtx, "select 1/0")
							Expect(err).To(HaveOccurred())
							return nil, err
						})
					server.clusterUpgradeHubClient = provider.GetClient

					response, err := requestVersion(targetID, nil)

					Expect(err).NotTo(HaveOccurred())
					stored, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: cluster.GetId()}.Build())
					Expect(err).NotTo(HaveOccurred())
					Expect(stored.GetObject().GetStatus().GetUpgradeAttemptId()).NotTo(BeEmpty())
					Expect(proto.Equal(stored.GetObject(), response.GetObject())).To(BeTrue())
				})

				It("does not release workers early based on a stale control-plane history", func() {
					controlPlane.SetGeneration(3)
					useHub(hostedCluster, controlPlane, compute, gpu)

					response, err := requestVersion(targetID, nil)

					Expect(err).NotTo(HaveOccurred())
					active := response.GetObject().GetStatus().GetActiveUpgradeAttempt()
					Expect(active.GetControlPlane().GetState()).
						To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
					Expect(active.GetNodeSetsScheduledTime()).To(BeNil())
				})

				It("does not infer a no-op from stale worker readiness", func() {
					compute.SetGeneration(3)
					useHub(hostedCluster, controlPlane, compute, gpu)
					response, err := requestVersion(targetID, nil)
					Expect(err).NotTo(HaveOccurred())
					Expect(response.GetObject().GetStatus().GetUpgradeAttemptId()).NotTo(BeEmpty())
				})
			})

			It("rejects a changed target while the gate is closed", func() {
				before := proto.Clone(cluster).(*privatev1.Cluster)
				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: cluster.GetId(),
						Spec: privatev1.ClusterSpec_builder{
							Version: privatev1.ClusterVersionReference_builder{Name: "4-18-0"}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.version"}},
				}.Build())
				Expect(err).To(HaveOccurred())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
				Expect(grpcstatus.Convert(err).Message()).
					To(ContainSubstring("Observed control-plane and node-pool versions are not yet established."))
				Expect(response).To(BeNil())

				stored, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: cluster.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(proto.Equal(stored.GetObject().GetSpec(), before.GetSpec())).To(BeTrue())
				Expect(stored.GetObject().GetStatus().GetUpgradeAttemptId()).To(BeEmpty())
				Expect(stored.GetObject().GetStatus().GetUpgradeHistory()).To(BeEmpty())
				Expect(clusterUpgradeAdmissible(stored.GetObject().GetStatus())).To(BeFalse())
			})

			It("rejects explicit same and different targets while an attempt is active", func() {
				base := openUpgradeAdmissibility()
				winner, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: base.GetId(),
						Spec: privatev1.ClusterSpec_builder{
							Version: privatev1.ClusterVersionReference_builder{Name: "4-18-0"}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.version"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				for _, target := range []string{"4-18-0", "4-19-0"} {
					_, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
						Object: privatev1.Cluster_builder{
							Id: base.GetId(),
							Spec: privatev1.ClusterSpec_builder{
								Version: privatev1.ClusterVersionReference_builder{Name: target}.Build(),
							}.Build(),
						}.Build(),
						UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.version"}},
					}.Build())
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition), target)
					Expect(grpcstatus.Convert(err).Message()).
						To(ContainSubstring("An upgrade attempt is already active."), target)
				}

				stored, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: base.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(stored.GetObject().GetSpec().GetVersion().GetId()).To(Equal("cv-next"))
				Expect(stored.GetObject().GetStatus().GetUpgradeAttemptId()).
					To(Equal(winner.GetObject().GetStatus().GetUpgradeAttemptId()))
				Expect(stored.GetObject().GetStatus().GetUpgradeHistory()).To(HaveLen(1))
				Expect(clusterUpgradeAdmissible(stored.GetObject().GetStatus())).To(BeFalse())
			})

			It("returns Aborted for a stale locked request before the active-attempt reason", func() {
				base := openUpgradeAdmissibility()
				_, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: base.GetId(),
						Spec: privatev1.ClusterSpec_builder{
							Version: privatev1.ClusterVersionReference_builder{Name: "4-18-0"}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.version"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				for _, target := range []string{"4-18-0", "4-19-0"} {
					stale := proto.Clone(base).(*privatev1.Cluster)
					stale.GetSpec().SetVersion(privatev1.ClusterVersionReference_builder{Name: target}.Build())
					_, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
						Object:     stale,
						UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.version"}},
						Lock:       true,
					}.Build())
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.Aborted), target)

					fresh, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: base.GetId()}.Build())
					Expect(err).ToNot(HaveOccurred())
					fresh.GetObject().GetSpec().SetVersion(
						privatev1.ClusterVersionReference_builder{Name: target}.Build())
					_, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
						Object:     fresh.GetObject(),
						UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.version"}},
						Lock:       true,
					}.Build())
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition), target)
					Expect(grpcstatus.Convert(err).Message()).
						To(ContainSubstring("An upgrade attempt is already active."), target)
				}
			})

			It("admits only one of two concurrent upgrade requests", func(ctx context.Context) {
				base := openUpgradeAdmissibility()
				Expect(suiteTx.End(ctx)).To(Succeed())
				suiteTx = nil

				type updateResult struct {
					response *privatev1.ClustersUpdateResponse
					err      error
				}

				updateCtx, cancelUpdates := context.WithTimeout(ctx, 30*time.Second)
				defer cancelUpdates()
				newTx := func() (context.Context, func()) {
					tx, err := tm.Begin(updateCtx)
					Expect(err).ToNot(HaveOccurred())
					var ended bool
					end := func() {
						if ended {
							return
						}
						ended = true
						cleanupCtx, cancelCleanup := context.WithTimeout(context.Background(), 10*time.Second)
						defer cancelCleanup()
						Expect(tx.End(cleanupCtx)).To(Succeed())
					}
					DeferCleanup(end)
					return database.TxIntoContext(updateCtx, tx), end
				}

				ctxOne, endOne := newTx()
				ctxTwo, endTwo := newTx()

				results := make(chan updateResult, 2)
				start := make(chan struct{})
				var workers sync.WaitGroup
				updates := []struct {
					target string
					ctx    context.Context
					end    func()
				}{
					{target: "4-18-0", ctx: ctxOne, end: endOne},
					{target: "4-19-0", ctx: ctxTwo, end: endTwo},
				}
				for _, update := range updates {
					workers.Add(1)
					go func(target string, updateCtx context.Context, end func()) {
						defer GinkgoRecover()
						defer workers.Done()
						defer end()
						<-start
						response, err := server.Update(updateCtx, privatev1.ClustersUpdateRequest_builder{
							Object: privatev1.Cluster_builder{
								Id: base.GetId(),
								Spec: privatev1.ClusterSpec_builder{
									Version: privatev1.ClusterVersionReference_builder{Name: target}.Build(),
								}.Build(),
							}.Build(),
							UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.version"}},
						}.Build())
						results <- updateResult{response: response, err: err}
					}(update.target, update.ctx, update.end)
				}
				close(start)

				var first, second updateResult
				Eventually(results, 30*time.Second, 10*time.Millisecond).Should(Receive(&first))
				Eventually(results, 30*time.Second, 10*time.Millisecond).Should(Receive(&second))
				workers.Wait()
				close(results)

				var successes, failures int
				var winner *privatev1.ClustersUpdateResponse
				for _, result := range []updateResult{first, second} {
					if result.err == nil {
						successes++
						winner = result.response
						continue
					}
					failures++
					Expect(grpcstatus.Code(result.err)).To(Equal(grpccodes.FailedPrecondition), result.err.Error())
					Expect(grpcstatus.Convert(result.err).Message()).
						To(ContainSubstring("An upgrade attempt is already active."))
				}
				Expect(successes).To(Equal(1))
				Expect(failures).To(Equal(1))

				verifyTx, err := tm.Begin(ctx)
				Expect(err).ToNot(HaveOccurred())
				DeferCleanup(func() {
					cleanupCtx, cancelCleanup := context.WithTimeout(context.Background(), 10*time.Second)
					defer cancelCleanup()
					Expect(verifyTx.End(cleanupCtx)).To(Succeed())
				})
				verifyCtx := database.TxIntoContext(ctx, verifyTx)
				stored, err := server.Get(verifyCtx, privatev1.ClustersGetRequest_builder{Id: base.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(winner).NotTo(BeNil())
				Expect(stored.GetObject().GetSpec().GetVersion().GetId()).
					To(Equal(winner.GetObject().GetSpec().GetVersion().GetId()))
				Expect(stored.GetObject().GetStatus().GetUpgradeAttemptId()).
					To(Equal(winner.GetObject().GetStatus().GetUpgradeAttemptId()))
				Expect(stored.GetObject().GetStatus().GetUpgradeHistory()).To(HaveLen(1))
				Expect(clusterUpgradeAdmissible(stored.GetObject().GetStatus())).To(BeFalse())
			})

			It("does not create an attempt for an idle same-reference selection", func() {
				base := openUpgradeAdmissibility()
				cluster = base
				again := updateTarget("4-17-0")

				Expect(again.GetSpec().GetVersion().GetId()).To(Equal("cv-default"))
				Expect(again.GetStatus().GetVersionTransitionTime()).To(BeNil())
				Expect(again.GetStatus().GetUpgradeAttemptId()).To(BeEmpty())
				Expect(again.GetStatus().GetUpgradeHistory()).To(BeEmpty())
				Expect(clusterUpgradeAdmissible(again.GetStatus())).To(BeTrue())
			})

			It("allows an unrelated edit that retains the stored version during an attempt", func() {
				base := openUpgradeAdmissibility()
				accepted, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: base.GetId(),
						Spec: privatev1.ClusterSpec_builder{
							Version: privatev1.ClusterVersionReference_builder{Name: "4-18-0"}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.version"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				candidate := proto.Clone(accepted.GetObject()).(*privatev1.Cluster)
				candidate.GetSpec().GetNodeSets()["compute"].SetSize(
					candidate.GetSpec().GetNodeSets()["compute"].GetSize() + 1)
				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object:     candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.node_sets"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				updated := response.GetObject()

				stored, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: base.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(stored.GetObject().GetSpec().GetNodeSets()["compute"].GetSize()).
					To(Equal(candidate.GetSpec().GetNodeSets()["compute"].GetSize()))
				Expect(updated.GetSpec().GetVersion().GetId()).To(Equal("cv-next"))
				Expect(updated.GetStatus().GetUpgradeAttemptId()).
					To(Equal(accepted.GetObject().GetStatus().GetUpgradeAttemptId()))
				Expect(updated.GetStatus().GetUpgradeHistory()).To(HaveLen(1))
				Expect(clusterUpgradeAdmissible(updated.GetStatus())).To(BeFalse())
			})

			It("rejects a superseding target and keeps the observed history state", func() {
				first := sendControlPlaneState(updateTarget("4-18-0"),
					privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING)
				oldID := first.GetStatus().GetUpgradeAttemptId()
				oldEntry := first.GetStatus().GetUpgradeHistory()[0]
				Expect(oldEntry.GetState()).To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING))

				_, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: first.GetId(),
						Spec: privatev1.ClusterSpec_builder{
							Version: privatev1.ClusterVersionReference_builder{Name: "4-19-0"}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.version"}},
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
				Expect(grpcstatus.Convert(err).Message()).
					To(ContainSubstring("An upgrade attempt is already active."))

				stored, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: first.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(stored.GetObject().GetStatus().GetUpgradeAttemptId()).To(Equal(oldID))
				Expect(stored.GetObject().GetStatus().GetUpgradeHistory()).To(HaveLen(1))
				retained := stored.GetObject().GetStatus().GetUpgradeHistory()[0]
				Expect(retained.GetAttemptId()).To(Equal(oldID))
				Expect(retained.GetState()).To(Equal(oldEntry.GetState()))
				Expect(retained.GetMessage()).To(Equal(oldEntry.GetMessage()))
				Expect(retained.GetStateTransitionTime().AsTime()).
					To(BeTemporally("==", oldEntry.GetStateTransitionTime().AsTime()))
				Expect(stored.GetObject().GetStatus().GetActiveUpgradeAttempt().GetControlPlane().GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING))
			})

			It("treats a removed and re-added node set as new", func() {
				seedObservedVersions("4.17.0", map[string]string{
					"compute": "4.17.0", "gpu": "4.19.0",
				})
				updated := updateTarget("4-18-0")
				Expect(updated.GetStatus().GetActiveUpgradeAttempt().GetNodeSets()).
					To(HaveLen(2))
				readded := proto.Clone(updated.GetSpec().GetNodeSets()["gpu"]).(*privatev1.ClusterNodeSet)
				readded.SetSize(5)

				candidate := proto.Clone(updated).(*privatev1.Cluster)
				delete(candidate.GetSpec().GetNodeSets(), "gpu")
				removed := updateCandidate(candidate)
				Expect(removed.GetStatus().GetActiveUpgradeAttempt().GetNodeSets()).
					To(HaveLen(1))
				Expect(clusterUpgradeAdmissible(removed.GetStatus())).To(BeFalse())

				candidate = proto.Clone(removed).(*privatev1.Cluster)
				candidate.GetSpec().GetNodeSets()["gpu"] = readded
				readdedResponse := updateCandidate(candidate)

				active := readdedResponse.GetStatus().GetActiveUpgradeAttempt()
				Expect(active.GetNodeSets()).To(HaveLen(1))
				Expect(active.GetNodeSets()[0].GetNodeSetId()).To(Equal("compute"))
				Expect(readdedResponse.GetStatus().GetNodeSets()["gpu"].GetObservedVersion()).To(BeEmpty())
				Expect(readdedResponse.GetStatus().GetNodeSets()["gpu"].GetVersion().GetId()).To(Equal("cv-next"))

				scheduled := sendControlPlaneState(readdedResponse,
					privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
				candidate = proto.Clone(scheduled).(*privatev1.Cluster)
				active = candidate.GetStatus().GetActiveUpgradeAttempt()
				for _, nodeSet := range active.GetNodeSets() {
					nodeSet.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
					nodeSet.SetStateTransitionTime(timestamppb.New(
						nodeSet.GetStateTransitionTime().AsTime().Add(time.Second)))
				}
				entry := candidate.GetStatus().GetUpgradeHistory()[0]
				entry.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
				entry.SetStateTransitionTime(timestamppb.New(
					entry.GetStateTransitionTime().AsTime().Add(time.Second)))
				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
						"status.active_upgrade_attempt", "status.upgrade_history",
					}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				finished := response.GetObject()
				Expect(finished.GetStatus().GetActiveUpgradeAttempt()).To(BeNil())
				cluster = finished
				targetSeeded := updateTarget("4-19-0")
				ids := []string{}
				for _, nodeSet := range targetSeeded.GetStatus().GetActiveUpgradeAttempt().GetNodeSets() {
					ids = append(ids, nodeSet.GetNodeSetId())
				}
				Expect(ids).To(ConsistOf("compute", "gpu"))
			})

			It("ignores NodePool feedback before the batch is scheduled", func() {
				updated := updateTarget("4-18-0")
				candidate := proto.Clone(updated).(*privatev1.Cluster)
				worker := candidate.GetStatus().GetActiveUpgradeAttempt().GetNodeSets()[0]
				worker.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING)
				worker.SetStateTransitionTime(timestamppb.New(worker.GetStateTransitionTime().AsTime().Add(time.Second)))
				entry := candidate.GetStatus().GetUpgradeHistory()[0]
				entry.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING)
				entry.SetStateTransitionTime(timestamppb.New(entry.GetStateTransitionTime().AsTime().Add(time.Second)))

				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
						"status.active_upgrade_attempt", "status.upgrade_history",
					}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				merged := response.GetObject()

				Expect(merged.GetStatus().GetUpgradeHistory()[0].GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
				active := merged.GetStatus().GetActiveUpgradeAttempt()
				Expect(active.GetNodeSetsScheduledTime()).To(BeNil())
				Expect(active.GetNodeSets()).To(HaveLen(2))
				states := make(map[string]privatev1.ClusterUpgradeState)
				for _, nodeSet := range active.GetNodeSets() {
					states[nodeSet.GetNodeSetId()] = nodeSet.GetState()
				}
				Expect(states).To(Equal(map[string]privatev1.ClusterUpgradeState{
					"compute": privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING,
					"gpu":     privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING,
				}))
			})

			It("does not publish success from a rejected control-plane transition", func() {
				updated := updateTarget("4-18-0")
				candidate := proto.Clone(updated).(*privatev1.Cluster)
				candidate.GetStatus().GetActiveUpgradeAttempt().GetControlPlane().SetState(
					privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)

				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
						"status.upgrade_attempt_id", "status.active_upgrade_attempt",
					}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetStatus().GetActiveUpgradeAttempt().GetControlPlane().GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
				Expect(response.GetObject().GetStatus().GetObservedVersion()).To(Equal("4.17.0"))
			})

			It("rejects NodePool feedback from a pre-release active-state snapshot", func() {
				updated := updateTarget("4-18-0")
				scheduled := sendControlPlaneState(updated,
					privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)

				// This candidate was assembled before Fulfillment released NodePools.
				candidate := proto.Clone(updated).(*privatev1.Cluster)
				worker := candidate.GetStatus().GetActiveUpgradeAttempt().GetNodeSets()[0]
				worker.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING)
				worker.SetStateTransitionTime(timestamppb.New(
					worker.GetStateTransitionTime().AsTime().Add(2 * time.Second)))
				entry := candidate.GetStatus().GetUpgradeHistory()[0]
				entry.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING)
				entry.SetStateTransitionTime(timestamppb.New(
					entry.GetStateTransitionTime().AsTime().Add(2 * time.Second)))

				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
						"status.active_upgrade_attempt", "status.upgrade_history",
					}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				stale := response.GetObject()

				Expect(stale.GetStatus().GetActiveUpgradeAttempt().GetNodeSetsScheduledTime().AsTime()).
					To(BeTemporally("==", scheduled.GetStatus().GetActiveUpgradeAttempt().
						GetNodeSetsScheduledTime().AsTime()))
				for _, nodeSet := range stale.GetStatus().GetActiveUpgradeAttempt().GetNodeSets() {
					Expect(nodeSet.GetState()).
						To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
				}

				// A fresh read carries the release marker and worker feedback is accepted.
				candidate = proto.Clone(stale).(*privatev1.Cluster)
				worker = candidate.GetStatus().GetActiveUpgradeAttempt().GetNodeSets()[0]
				worker.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING)
				worker.SetStateTransitionTime(timestamppb.New(
					worker.GetStateTransitionTime().AsTime().Add(3 * time.Second)))
				response, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
						"status.active_upgrade_attempt", "status.upgrade_history",
					}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				fresh := response.GetObject()

				Expect(fresh.GetStatus().GetActiveUpgradeAttempt().GetNodeSets()[0].GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING))
			})

			It("rejects stale partial NodePool feedback and accepts fresh feedback", func() {
				updated := updateTarget("4-18-0")
				scheduled := sendControlPlaneState(updated,
					privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)

				candidate := proto.Clone(updated).(*privatev1.Cluster)
				nodePool := candidate.GetStatus().GetActiveUpgradeAttempt().GetNodeSets()[0]
				Expect(nodePool.GetNodeSetId()).To(Equal("compute"))
				nodePool.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING)
				nodePool.SetStateTransitionTime(timestamppb.New(
					nodePool.GetStateTransitionTime().AsTime().Add(2 * time.Second)))

				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
						"status.active_upgrade_attempt.node_sets",
					}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				merged := response.GetObject()

				mergedActive := merged.GetStatus().GetActiveUpgradeAttempt()
				Expect(mergedActive.GetNodeSetsScheduledTime().AsTime()).
					To(BeTemporally("==", scheduled.GetStatus().GetActiveUpgradeAttempt().
						GetNodeSetsScheduledTime().AsTime()))
				Expect(mergedActive.GetNodeSets()).To(HaveLen(2))
				for _, nodeSet := range mergedActive.GetNodeSets() {
					Expect(nodeSet.GetState()).
						To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
				}

				// The same partial mask must accept feedback from a post-release snapshot.
				candidate = proto.Clone(merged).(*privatev1.Cluster)
				nodePool = candidate.GetStatus().GetActiveUpgradeAttempt().GetNodeSets()[0]
				Expect(nodePool.GetNodeSetId()).To(Equal("compute"))
				nodePool.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING)
				nodePool.SetStateTransitionTime(timestamppb.New(
					nodePool.GetStateTransitionTime().AsTime().Add(3 * time.Second)))
				response, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
						"status.active_upgrade_attempt.node_sets",
					}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetStatus().GetActiveUpgradeAttempt().GetNodeSets()[0].GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING))
			})

			It("rejects a mismatched NodePool release marker", func() {
				scheduled := sendControlPlaneState(updateTarget("4-18-0"),
					privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
				candidate := proto.Clone(scheduled).(*privatev1.Cluster)
				active := candidate.GetStatus().GetActiveUpgradeAttempt()
				active.SetNodeSetsScheduledTime(timestamppb.New(
					active.GetNodeSetsScheduledTime().AsTime().Add(time.Second)))
				worker := active.GetNodeSets()[0]
				worker.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
				worker.SetStateTransitionTime(timestamppb.New(
					worker.GetStateTransitionTime().AsTime().Add(time.Second)))

				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
						"status.upgrade_attempt_id", "status.active_upgrade_attempt", "status.upgrade_history",
					}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				merged := response.GetObject()

				mergedActive := merged.GetStatus().GetActiveUpgradeAttempt()
				Expect(mergedActive.GetNodeSetsScheduledTime().AsTime()).
					To(BeTemporally("==", scheduled.GetStatus().GetActiveUpgradeAttempt().
						GetNodeSetsScheduledTime().AsTime()))
				for _, nodeSet := range mergedActive.GetNodeSets() {
					Expect(nodeSet.GetState()).
						To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
				}
				Expect(merged.GetStatus().GetNodeSets()["compute"].GetObservedVersion()).To(Equal("4.17.0"))
			})

			It("does not let a NodePool added during an attempt delay success tracking", func() {
				scheduled := sendControlPlaneState(updateTarget("4-18-0"),
					privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
				candidate := proto.Clone(scheduled).(*privatev1.Cluster)
				active := candidate.GetStatus().GetActiveUpgradeAttempt()
				for _, nodeSet := range active.GetNodeSets() {
					nodeSet.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
					nodeSet.SetStateTransitionTime(timestamppb.New(
						nodeSet.GetStateTransitionTime().AsTime().Add(time.Second)))
				}
				candidate.GetSpec().GetNodeSets()["storage"] = privatev1.ClusterNodeSet_builder{
					Size:      proto.Int32(1),
					BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-bmit-id", Shared: true}.Build()}.Build(),
				}.Build()

				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
						"spec.node_sets", "status.active_upgrade_attempt", "status.upgrade_history",
					}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				completed := response.GetObject()

				Expect(completed.GetStatus().GetActiveUpgradeAttempt()).To(BeNil())
				Expect(completed.GetStatus().GetNodeSets()["storage"].GetVersion().GetId()).
					To(Equal("cv-next"))
				Expect(completed.GetStatus().GetNodeSets()["storage"].GetObservedVersion()).To(BeEmpty())
				Expect(clusterUpgradeAdmissible(completed.GetStatus())).To(BeFalse())
			})

			It("moves the control-plane aggregate through start timeout, progress, completion timeout, and success", func() {
				send := func(cluster *privatev1.Cluster, change func(*privatev1.ClusterUpgradeControlPlaneState)) *privatev1.Cluster {
					candidate := proto.Clone(cluster).(*privatev1.Cluster)
					change(candidate.GetStatus().GetActiveUpgradeAttempt().GetControlPlane())
					response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
						Object: candidate,
						UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
							"status.active_upgrade_attempt", "status.upgrade_history",
						}},
					}.Build())
					Expect(err).ToNot(HaveOccurred())
					return response.GetObject()
				}
				updated := updateTarget("4-18-0")
				accepted := updated.GetStatus().GetActiveUpgradeAttempt().GetControlPlane().
					GetStateTransitionTime().AsTime()
				timedOutStarting := send(updated, func(state *privatev1.ClusterUpgradeControlPlaneState) {
					state.SetTimeoutTime(timestamppb.New(accepted.Add(time.Second)))
					state.SetMessage("Control plane upgrade is taking longer to start")
				})
				Expect(timedOutStarting.GetStatus().GetActiveUpgradeAttempt().GetControlPlane().GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
				Expect(timedOutStarting.GetStatus().GetUpgradeHistory()[0].GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_TIMED_OUT))
				Expect(timedOutStarting.GetStatus().GetUpgradeHistory()[0].GetMessage()).
					To(Equal("Control plane upgrade is taking longer to start"))
				startWarningTime := timedOutStarting.GetStatus().GetUpgradeHistory()[0].GetStateTransitionTime().AsTime()

				progressing := send(timedOutStarting, func(state *privatev1.ClusterUpgradeControlPlaneState) {
					state.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING)
					state.SetStateTransitionTime(timestamppb.New(accepted.Add(2 * time.Second)))
					state.ClearTimeoutTime()
					state.SetMessage("")
				})
				Expect(progressing.GetStatus().GetActiveUpgradeAttempt().GetControlPlane().GetTimeoutTime()).To(BeNil())
				Expect(progressing.GetStatus().GetUpgradeHistory()[0].GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING))
				Expect(progressing.GetStatus().GetUpgradeHistory()[0].GetStateTransitionTime().AsTime()).
					To(BeTemporally(">", startWarningTime))

				timedOutFinishing := send(progressing, func(state *privatev1.ClusterUpgradeControlPlaneState) {
					state.SetTimeoutTime(timestamppb.New(accepted.Add(3 * time.Second)))
					state.SetMessage("Control plane upgrade is taking longer to finish")
				})
				Expect(timedOutFinishing.GetStatus().GetActiveUpgradeAttempt().GetControlPlane().GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING))
				Expect(timedOutFinishing.GetStatus().GetUpgradeHistory()[0].GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_TIMED_OUT))
				Expect(clusterUpgradeAdmissible(timedOutFinishing.GetStatus())).To(BeFalse())
				finishWarningTime := timedOutFinishing.GetStatus().GetUpgradeHistory()[0].GetStateTransitionTime().AsTime()
				repeated := send(timedOutFinishing, func(state *privatev1.ClusterUpgradeControlPlaneState) {})
				Expect(repeated.GetStatus().GetUpgradeHistory()[0].GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_TIMED_OUT))
				Expect(repeated.GetStatus().GetUpgradeHistory()[0].GetStateTransitionTime().AsTime()).
					To(BeTemporally("==", finishWarningTime))

				controlPlaneDone := send(repeated, func(state *privatev1.ClusterUpgradeControlPlaneState) {
					state.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
					state.SetStateTransitionTime(timestamppb.New(accepted.Add(4 * time.Second)))
					state.ClearTimeoutTime()
					state.SetMessage("")
				})
				Expect(controlPlaneDone.GetStatus().GetUpgradeHistory()[0].GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING))
				Expect(controlPlaneDone.GetStatus().GetUpgradeHistory()[0].GetMessage()).
					To(Equal("Waiting for node pool upgrades"))
				Expect(controlPlaneDone.GetStatus().GetActiveUpgradeAttempt().GetNodeSetsScheduledTime()).NotTo(BeNil())
			})

			It("keeps a NodePool completion timeout until success", func() {
				scheduled := sendControlPlaneState(updateTarget("4-18-0"),
					privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
				send := func(cluster *privatev1.Cluster, change func(*privatev1.ClusterUpgradeNodeSetState)) *privatev1.Cluster {
					candidate := proto.Clone(cluster).(*privatev1.Cluster)
					change(candidate.GetStatus().GetActiveUpgradeAttempt().GetNodeSets()[1])
					response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
						Object: candidate,
						UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
							"status.active_upgrade_attempt", "status.upgrade_history",
						}},
					}.Build())
					Expect(err).ToNot(HaveOccurred())
					return response.GetObject()
				}
				base := scheduled.GetStatus().GetActiveUpgradeAttempt().GetNodeSets()[1].
					GetStateTransitionTime().AsTime()
				timedOutStarting := send(scheduled, func(state *privatev1.ClusterUpgradeNodeSetState) {
					state.SetTimeoutTime(timestamppb.New(base.Add(time.Second)))
					state.SetMessage("NodePool \"gpu\" is taking longer to start")
				})
				Expect(timedOutStarting.GetStatus().GetUpgradeHistory()[0].GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_TIMED_OUT))
				progressing := send(timedOutStarting, func(state *privatev1.ClusterUpgradeNodeSetState) {
					state.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING)
					state.SetStateTransitionTime(timestamppb.New(base.Add(2 * time.Second)))
					state.ClearTimeoutTime()
					state.SetMessage("")
				})
				Expect(progressing.GetStatus().GetUpgradeHistory()[0].GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING))
				Expect(progressing.GetStatus().GetActiveUpgradeAttempt().GetNodeSets()[1].GetTimeoutTime()).To(BeNil())
				timedOutFinishing := send(progressing, func(state *privatev1.ClusterUpgradeNodeSetState) {
					state.SetTimeoutTime(timestamppb.New(base.Add(3 * time.Second)))
					state.SetMessage("NodePool \"gpu\" is taking longer to finish")
				})
				Expect(timedOutFinishing.GetStatus().GetUpgradeHistory()[0].GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_TIMED_OUT))
				warningTime := timedOutFinishing.GetStatus().GetUpgradeHistory()[0].GetStateTransitionTime().AsTime()
				repeated := send(timedOutFinishing, func(state *privatev1.ClusterUpgradeNodeSetState) {})
				Expect(repeated.GetStatus().GetUpgradeHistory()[0].GetStateTransitionTime().AsTime()).
					To(BeTemporally("==", warningTime))
				partial := send(repeated, func(state *privatev1.ClusterUpgradeNodeSetState) {
					state.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
					state.SetStateTransitionTime(timestamppb.New(base.Add(4 * time.Second)))
					state.ClearTimeoutTime()
					state.SetMessage("")
				})
				Expect(partial.GetStatus().GetUpgradeHistory()[0].GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING))
				Expect(partial.GetStatus().GetActiveUpgradeAttempt().GetNodeSets()[1].GetTimeoutTime()).To(BeNil())
				Expect(partial.GetStatus().GetNodeSets()["gpu"].GetObservedVersion()).To(Equal("4.18.0"))
				Expect(clusterUpgradeAdmissible(partial.GetStatus())).To(BeFalse())

				candidate := proto.Clone(partial).(*privatev1.Cluster)
				candidate.GetStatus().GetNodeSets()["gpu"].SetObservedVersion("4.17.0")
				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
						"status.node_sets", "status.upgrade_attempt_id", "status.active_upgrade_attempt",
					}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetStatus().GetNodeSets()["gpu"].GetObservedVersion()).To(Equal("4.17.0"))
			})

			It("does not release a terminal history entry without every participant success", func() {
				scheduled := sendControlPlaneState(updateTarget("4-18-0"),
					privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
				candidate := proto.Clone(scheduled).(*privatev1.Cluster)
				gpu := candidate.GetStatus().GetActiveUpgradeAttempt().GetNodeSets()[1]
				gpu.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
				gpu.SetStateTransitionTime(timestamppb.New(
					gpu.GetStateTransitionTime().AsTime().Add(time.Second)))
				cluster = candidate
				seeded := seedCluster(func(stored *privatev1.Cluster) {
					entry := stored.GetStatus().GetUpgradeHistory()[0]
					entry.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
					entry.SetStateTransitionTime(timestamppb.New(
						entry.GetStateTransitionTime().AsTime().Add(time.Second)))
				})

				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: proto.Clone(seeded).(*privatev1.Cluster),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				merged := response.GetObject()

				Expect(merged.GetStatus().GetUpgradeHistory()[0].GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED))
				active := merged.GetStatus().GetActiveUpgradeAttempt()
				Expect(active).NotTo(BeNil())
				Expect(active.GetControlPlane().GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED))
				Expect(active.GetNodeSets()[0].GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
				Expect(active.GetNodeSets()[1].GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED))
				Expect(clusterUpgradeAdmissible(merged.GetStatus())).To(BeFalse())
			})

			It("merges active state from a parent status mask", func() {
				updated := updateTarget("4-18-0")
				candidate := proto.Clone(updated).(*privatev1.Cluster)
				candidate.GetStatus().GetActiveUpgradeAttempt().GetControlPlane().
					SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
				candidate.GetStatus().GetActiveUpgradeAttempt().GetControlPlane().SetStateTransitionTime(
					timestamppb.New(time.Now().Add(time.Second)))
				entry := candidate.GetStatus().GetUpgradeHistory()[0]
				entry.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING)
				entry.SetStateTransitionTime(timestamppb.New(entry.GetStateTransitionTime().AsTime().Add(time.Second)))

				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object:     candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				active := response.GetObject().GetStatus().GetActiveUpgradeAttempt()
				Expect(active.GetControlPlane().GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED))
				Expect(active.GetNodeSetsScheduledTime()).NotTo(BeNil())
			})

			It("keeps node-set references unchanged while the control plane is pending", func() {
				updated := updateTarget("4-18-0")
				candidate := proto.Clone(updated).(*privatev1.Cluster)
				candidate.GetStatus().SetObservedVersion("4.18.0")
				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object:     candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.observed_version"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				for _, name := range []string{"compute", "gpu"} {
					status := response.GetObject().GetStatus().GetNodeSets()[name]
					Expect(status).NotTo(BeNil(), name)
					Expect(status.GetVersion().GetId()).To(Equal("cv-default"), name)
				}
				Expect(response.GetObject().GetStatus().GetActiveUpgradeAttempt().GetNodeSetsScheduledTime()).To(BeNil())
			})

			It("schedules still-selected participants after control-plane success", func() {
				updated := updateTarget("4-18-0")
				accepted := updated.GetStatus().GetActiveUpgradeAttempt().GetControlPlane().GetAcceptedTime()

				scheduled := sendControlPlaneState(updated,
					privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)

				Expect(scheduled.GetStatus().GetUpgradeHistory()[0].GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING))
				Expect(scheduled.GetStatus().GetUpgradeHistory()[0].GetMessage()).
					To(Equal("Waiting for node pool upgrades"))
				Expect(scheduled.GetStatus().GetObservedVersion()).To(Equal("4.18.0"))
				active := scheduled.GetStatus().GetActiveUpgradeAttempt()
				Expect(active.GetNodeSetsScheduledTime()).NotTo(BeNil())
				Expect(active.GetNodeSetsScheduledTime().AsTime()).To(BeTemporally(">=", accepted.AsTime()))
				for _, nodeSet := range active.GetNodeSets() {
					Expect(nodeSet.GetState()).To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
				}
				for _, name := range []string{"compute", "gpu"} {
					Expect(scheduled.GetStatus().GetNodeSets()[name]).NotTo(BeNil(), name)
					Expect(scheduled.GetStatus().GetNodeSets()[name].GetVersion().GetId()).To(Equal("cv-next"), name)
				}
			})

			It("does not schedule node pools above the completed control plane", func() {
				scheduled := sendControlPlaneState(updateTarget("4-18-0"),
					privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)

				for name, status := range scheduled.GetStatus().GetNodeSets() {
					Expect(status.GetVersion().GetId()).To(Equal("cv-next"), name)
					Expect(status.GetVersion().GetId()).ToNot(Equal("cv-later"), name)
				}
			})

			It("updates the node-pool message when progress begins without changing the aggregate state", func() {
				scheduled := sendControlPlaneState(updateTarget("4-18-0"),
					privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
				pending := scheduled.GetStatus().GetUpgradeHistory()[0]
				Expect(pending.GetState()).To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING))
				Expect(pending.GetMessage()).To(Equal("Waiting for node pool upgrades"))

				candidate := proto.Clone(scheduled).(*privatev1.Cluster)
				nodeSet := candidate.GetStatus().GetActiveUpgradeAttempt().GetNodeSets()[0]
				nodeSet.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING)
				nodeSet.SetStateTransitionTime(timestamppb.New(
					candidate.GetStatus().GetActiveUpgradeAttempt().GetNodeSetsScheduledTime().AsTime().Add(time.Second)))
				candidate.GetStatus().SetUpgradeHistory(nil)
				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
						"status.upgrade_attempt_id", "status.active_upgrade_attempt",
					}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				progressing := response.GetObject().GetStatus().GetUpgradeHistory()[0]
				Expect(progressing.GetState()).To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING))
				Expect(progressing.GetMessage()).To(Equal("NodePool upgrades in progress"))
				Expect(progressing.GetStateTransitionTime().AsTime()).
					To(BeTemporally("==", pending.GetStateTransitionTime().AsTime()))
			})

			It("skips participants removed before scheduling", func() {
				updated := updateTarget("4-18-0")
				candidate := proto.Clone(updated).(*privatev1.Cluster)
				delete(candidate.GetSpec().GetNodeSets(), "gpu")
				candidate.GetStatus().GetActiveUpgradeAttempt().GetControlPlane().
					SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
				candidate.GetStatus().GetActiveUpgradeAttempt().GetControlPlane().SetStateTransitionTime(
					timestamppb.New(time.Now().Add(time.Second)))
				entry := candidate.GetStatus().GetUpgradeHistory()[0]
				entry.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING)
				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
						"spec.node_sets", "status.active_upgrade_attempt", "status.upgrade_history",
					}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				scheduled := response.GetObject()

				active := scheduled.GetStatus().GetActiveUpgradeAttempt()
				Expect(active).NotTo(BeNil())
				byName := map[string]*privatev1.ClusterUpgradeNodeSetState{}
				for _, nodeSet := range active.GetNodeSets() {
					byName[nodeSet.GetNodeSetId()] = nodeSet
				}
				Expect(byName).To(HaveLen(1))
				Expect(byName).To(HaveKey("compute"))
				Expect(active.GetNodeSetsScheduledTime()).NotTo(BeNil())
				Expect(scheduled.GetStatus().GetUpgradeHistory()[0].GetMessage()).
					To(Equal("Waiting for node pool upgrades"))
				Expect(scheduled.GetStatus().GetNodeSets()["compute"].GetVersion().GetId()).To(Equal("cv-next"))
				if gpuStatus, ok := scheduled.GetStatus().GetNodeSets()["gpu"]; ok {
					Expect(gpuStatus.GetVersion().GetId()).To(Equal("cv-default"))
				}
			})

			It("uses the accepted membership change when removal completes the attempt", func() {
				updateTarget("4-18-0")
				accepted := seedCluster(func(stored *privatev1.Cluster) {
					active := stored.GetStatus().GetActiveUpgradeAttempt()
					active.GetControlPlane().SetStateTransitionTime(timestamppb.New(
						time.Now().Add(-3 * time.Second).Truncate(time.Second)))
					for _, nodeSet := range active.GetNodeSets() {
						nodeSet.SetStateTransitionTime(timestamppb.New(
							time.Now().Add(-2 * time.Second).Truncate(time.Second)))
					}
				})
				scheduled := sendControlPlaneState(accepted,
					privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
				scheduledHistoryTime := scheduled.GetStatus().GetUpgradeHistory()[0].
					GetStateTransitionTime().AsTime()
				candidate := proto.Clone(scheduled).(*privatev1.Cluster)
				active := candidate.GetStatus().GetActiveUpgradeAttempt()
				var compute *privatev1.ClusterUpgradeNodeSetState
				for _, nodeSet := range active.GetNodeSets() {
					if nodeSet.GetNodeSetId() == "compute" {
						compute = nodeSet
						break
					}
				}
				Expect(compute).NotTo(BeNil())
				computeSuccess := time.Now().Add(-time.Second).Truncate(time.Second).Add(time.Nanosecond)
				compute.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
				compute.SetStateTransitionTime(timestamppb.New(computeSuccess))
				delete(candidate.GetSpec().GetNodeSets(), "gpu")

				completed := updateCandidate(candidate)
				entry := completed.GetStatus().GetUpgradeHistory()[0]

				Expect(entry.GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED))
				Expect(entry.GetStateTransitionTime().AsTime()).
					To(BeTemporally(">", computeSuccess))
				Expect(entry.GetStateTransitionTime().AsTime()).
					To(BeTemporally(">", scheduledHistoryTime))
				Expect(completed.GetStatus().GetActiveUpgradeAttempt()).To(BeNil())
			})

			It("completes an attempt when every participant was removed before scheduling", func() {
				candidate := proto.Clone(cluster).(*privatev1.Cluster)
				candidate.GetSpec().SetVersion(privatev1.ClusterVersionReference_builder{Name: "4-18-0"}.Build())
				nodeSets := map[string]*privatev1.ClusterNodeSet{
					"storage": {
						Size: proto.Int32(1),
						Worker: &privatev1.ClusterNodeSet_BareMetal{BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{
							Id: "acme-bmit-id", Shared: true,
						}.Build()}.Build()},
					},
				}
				candidate.GetSpec().SetNodeSets(nodeSets)
				updated := updateCandidate(candidate)
				Expect(updated.GetStatus().GetActiveUpgradeAttempt().GetNodeSets()).To(BeEmpty())

				completed := sendControlPlaneState(updated,
					privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)

				Expect(completed.GetStatus().GetUpgradeHistory()[0].GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED))
				Expect(completed.GetStatus().GetActiveUpgradeAttempt()).To(BeNil())
				Expect(completed.GetStatus().GetUpgradeAttemptId()).To(Equal(updated.GetStatus().GetUpgradeAttemptId()))
			})

			It("completes an attempt when accepted participants are replaced before scheduling", func() {
				updated := updateTarget("4-18-0")
				candidate := proto.Clone(updated).(*privatev1.Cluster)
				candidate.GetSpec().SetNodeSets(map[string]*privatev1.ClusterNodeSet{
					"storage": {
						Size: proto.Int32(1),
						Worker: &privatev1.ClusterNodeSet_BareMetal{BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{
							Id: "acme-bmit-id", Shared: true,
						}.Build()}.Build()},
					},
				})
				removed := updateCandidate(candidate)
				Expect(removed.GetStatus().GetActiveUpgradeAttempt().GetNodeSets()).To(BeEmpty())

				completed := sendControlPlaneState(removed,
					privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)

				Expect(completed.GetStatus().GetUpgradeHistory()[0].GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED))
				Expect(completed.GetStatus().GetUpgradeHistory()[0].GetMessage()).To(BeEmpty())
				Expect(completed.GetStatus().GetActiveUpgradeAttempt()).To(BeNil())
			})

			It("preserves server-owned history when a caller rewrites its entry", func() {
				updated := updateTarget("4-18-0")
				candidate := proto.Clone(updated).(*privatev1.Cluster)
				entry := candidate.GetStatus().GetUpgradeHistory()[0]
				entry.SetAttemptId("old-attempt")
				entry.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING)
				entry.SetStateTransitionTime(timestamppb.New(entry.GetStateTransitionTime().AsTime().Add(time.Second)))

				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object:     candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.upgrade_history"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				merged := response.GetObject().GetStatus().GetUpgradeHistory()
				Expect(merged).To(HaveLen(1))
				Expect(merged[0].GetAttemptId()).To(Equal(updated.GetStatus().GetUpgradeAttemptId()))
				Expect(merged[0].GetState()).To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
			})

			It("rejects feedback without a request attempt ID", func() {
				updated := updateTarget("4-18-0")
				candidate := proto.Clone(updated).(*privatev1.Cluster)
				candidate.GetStatus().SetUpgradeAttemptId("")
				candidate.GetStatus().GetActiveUpgradeAttempt().GetControlPlane().SetState(
					privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
				candidate.GetStatus().GetActiveUpgradeAttempt().GetControlPlane().SetStateTransitionTime(
					timestamppb.New(time.Now().Add(time.Second)))
				entry := candidate.GetStatus().GetUpgradeHistory()[0]
				entry.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING)
				entry.SetStateTransitionTime(timestamppb.New(time.Now().Add(time.Second)))

				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
						"status.upgrade_attempt_id", "status.active_upgrade_attempt", "status.upgrade_history",
					}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				merged := response.GetObject()

				Expect(merged.GetStatus().GetUpgradeAttemptId()).To(Equal(updated.GetStatus().GetUpgradeAttemptId()))
				Expect(merged.GetStatus().GetUpgradeHistory()[0].GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
				active := merged.GetStatus().GetActiveUpgradeAttempt()
				Expect(active.GetControlPlane().GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
				Expect(active.GetNodeSetsScheduledTime()).To(BeNil())
			})

			It("ignores active-state and scheduling feedback from a superseded attempt", func() {
				updated := updateTarget("4-18-0")
				candidate := proto.Clone(updated).(*privatev1.Cluster)
				candidate.GetStatus().SetUpgradeAttemptId("old-attempt")
				entry := candidate.GetStatus().GetUpgradeHistory()[0]
				entry.SetAttemptId("old-attempt")
				candidate.GetStatus().GetActiveUpgradeAttempt().GetControlPlane().SetState(
					privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
				candidate.GetStatus().GetActiveUpgradeAttempt().GetControlPlane().SetStateTransitionTime(
					timestamppb.New(time.Now().Add(time.Second)))
				entry.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING)
				entry.SetStateTransitionTime(timestamppb.New(time.Now().Add(time.Second)))

				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
						"status.active_upgrade_attempt", "status.upgrade_history",
					}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				merged := response.GetObject()

				Expect(merged.GetStatus().GetUpgradeAttemptId()).To(Equal(updated.GetStatus().GetUpgradeAttemptId()))
				Expect(merged.GetStatus().GetUpgradeHistory()[0].GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
				active := merged.GetStatus().GetActiveUpgradeAttempt()
				Expect(active.GetControlPlane().GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
				Expect(active.GetNodeSetsScheduledTime()).To(BeNil())
			})

			It("prunes participants while accepting independent live observations", func() {
				cluster = seedObservedVersions("4.17.0", map[string]string{
					"compute": "4.17.0", "gpu": "4.17.0",
				})
				updated := updateTarget("4-18-0")
				candidate := proto.Clone(updated).(*privatev1.Cluster)
				delete(candidate.GetSpec().GetNodeSets(), "gpu")
				candidate.GetStatus().SetObservedVersion("4.19.0")
				for _, status := range candidate.GetStatus().GetNodeSets() {
					status.SetObservedVersion("4.19.0")
				}
				candidate.GetStatus().GetUpgradeHistory()[0].SetAttemptId("old-attempt")

				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
						"spec.node_sets", "status.observed_version", "status.node_sets",
						"status.active_upgrade_attempt", "status.upgrade_history",
					}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				merged := response.GetObject()

				Expect(merged.GetStatus().GetUpgradeAttemptId()).To(Equal(updated.GetStatus().GetUpgradeAttemptId()))
				Expect(merged.GetStatus().GetObservedVersion()).To(Equal("4.19.0"))
				Expect(merged.GetStatus().GetNodeSets()["compute"]).NotTo(BeNil())
				Expect(merged.GetStatus().GetNodeSets()["compute"].GetObservedVersion()).To(Equal("4.19.0"))
				active := merged.GetStatus().GetActiveUpgradeAttempt()
				ids := []string{}
				for _, nodeSet := range active.GetNodeSets() {
					ids = append(ids, nodeSet.GetNodeSetId())
				}
				Expect(ids).To(ConsistOf("compute"))
			})

			It("requires participant evidence for terminal history feedback", func() {
				updated := updateTarget("4-18-0")
				candidate := proto.Clone(updated).(*privatev1.Cluster)
				entry := candidate.GetStatus().GetUpgradeHistory()[0]
				entry.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
				entry.SetStateTransitionTime(timestamppb.New(entry.GetStateTransitionTime().AsTime().Add(time.Second)))

				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object:     candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.upgrade_history"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				merged := response.GetObject()

				Expect(merged.GetStatus().GetUpgradeHistory()[0].GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
				Expect(merged.GetStatus().GetActiveUpgradeAttempt()).NotTo(BeNil())
			})

			It("keeps terminal aggregate history immutable", func() {
				scheduled := sendControlPlaneState(updateTarget("4-18-0"),
					privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
				candidate := proto.Clone(scheduled).(*privatev1.Cluster)
				for _, nodeSet := range candidate.GetStatus().GetActiveUpgradeAttempt().GetNodeSets() {
					nodeSet.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
					nodeSet.SetStateTransitionTime(timestamppb.New(
						nodeSet.GetStateTransitionTime().AsTime().Add(time.Second)))
				}
				entry := candidate.GetStatus().GetUpgradeHistory()[0]
				entry.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
				entry.SetStateTransitionTime(timestamppb.New(
					entry.GetStateTransitionTime().AsTime().Add(time.Second)))
				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
						"status.active_upgrade_attempt", "status.upgrade_history",
					}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				completed := response.GetObject()
				storedMessage := completed.GetStatus().GetUpgradeHistory()[0].GetMessage()
				storedTime := completed.GetStatus().GetUpgradeHistory()[0].GetStateTransitionTime()

				candidate = proto.Clone(completed).(*privatev1.Cluster)
				entry = candidate.GetStatus().GetUpgradeHistory()[0]
				entry.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
				entry.SetMessage("Rewritten control plane success")
				entry.SetStateTransitionTime(timestamppb.New(storedTime.AsTime().Add(time.Second)))

				response, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object:     candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.upgrade_history"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				merged := response.GetObject().GetStatus().GetUpgradeHistory()[0]
				Expect(merged.GetState()).To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED))
				Expect(merged.GetMessage()).To(Equal(storedMessage))
				Expect(merged.GetStateTransitionTime().AsTime()).To(BeTemporally("==", storedTime.AsTime()))
				Expect(response.GetObject().GetStatus().GetActiveUpgradeAttempt()).To(BeNil())
			})

			It("clears active state after terminal participant evidence", func() {
				updated := sendControlPlaneState(updateTarget("4-18-0"),
					privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
				candidate := proto.Clone(updated).(*privatev1.Cluster)
				for _, nodeSet := range candidate.GetStatus().GetActiveUpgradeAttempt().GetNodeSets() {
					nodeSet.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
					nodeSet.SetStateTransitionTime(timestamppb.New(
						nodeSet.GetStateTransitionTime().AsTime().Add(time.Second)))
				}
				entry := candidate.GetStatus().GetUpgradeHistory()[0]
				entry.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
				entry.SetStateTransitionTime(timestamppb.New(
					entry.GetStateTransitionTime().AsTime().Add(time.Second)))

				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
						"status.active_upgrade_attempt", "status.upgrade_history",
					}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				completed := response.GetObject()

				Expect(completed.GetStatus().GetUpgradeHistory()[0].GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED))
				Expect(completed.GetStatus().GetActiveUpgradeAttempt()).To(BeNil())
			})

			It("ignores history-only messages without reordering history", func() {
				older := privatev1.ClusterUpgradeHistoryEntry_builder{
					AttemptId: "older-attempt", SourceVersion: "4.16.0", TargetVersion: "4.17.0",
					AcceptedTime:        timestamppb.New(time.Unix(900, 0)),
					StateTransitionTime: timestamppb.New(time.Unix(901, 0)),
					State:               privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED,
				}.Build()
				cluster = seedCluster(func(stored *privatev1.Cluster) {
					stored.GetStatus().SetUpgradeHistory([]*privatev1.ClusterUpgradeHistoryEntry{older})
				})
				updated := updateTarget("4-18-0")
				candidate := proto.Clone(updated).(*privatev1.Cluster)
				entry := candidate.GetStatus().GetUpgradeHistory()[0]
				entry.SetMessage("Still waiting for HyperShift")
				entry.SetStateTransitionTime(timestamppb.New(entry.GetStateTransitionTime().AsTime().Add(time.Second)))

				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object:     candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.upgrade_history"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				merged := response.GetObject().GetStatus().GetUpgradeHistory()
				Expect(merged).To(HaveLen(2))
				Expect(merged[0].GetAttemptId()).To(Equal(updated.GetStatus().GetUpgradeAttemptId()))
				Expect(merged[1].GetAttemptId()).To(Equal("older-attempt"))
				Expect(merged[0].GetMessage()).To(Equal("Waiting for control plane upgrade"))
				Expect(merged[0].GetSourceVersion()).To(Equal("4.17.0"))
				Expect(merged[0].GetTargetVersion()).To(Equal("4.18.0"))
				Expect(merged[0].GetAcceptedTime().AsTime()).To(BeTemporally("==",
					updated.GetStatus().GetUpgradeHistory()[0].GetAcceptedTime().AsTime()))
			})

			It("ignores active-state participants outside the frozen set", func() {
				scheduled := sendControlPlaneState(updateTarget("4-18-0"),
					privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
				candidate := proto.Clone(scheduled).(*privatev1.Cluster)
				active := candidate.GetStatus().GetActiveUpgradeAttempt()
				active.GetNodeSets()[0].SetState(
					privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING)
				active.GetNodeSets()[0].SetStateTransitionTime(
					timestamppb.New(time.Now().Add(time.Second)))
				active.GetNodeSets()[1].SetState(
					privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING)
				active.GetNodeSets()[1].SetStateTransitionTime(
					timestamppb.New(time.Now().Add(time.Second)))
				active.SetNodeSets(append(active.GetNodeSets(),
					privatev1.ClusterUpgradeNodeSetState_builder{
						NodeSetId: "storage", State: privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED,
						StateTransitionTime: timestamppb.New(time.Now().Add(time.Second)),
					}.Build()))
				entry := candidate.GetStatus().GetUpgradeHistory()[0]
				entry.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING)
				entry.SetStateTransitionTime(timestamppb.New(time.Now().Add(time.Second)))

				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
						"status.active_upgrade_attempt", "status.upgrade_history",
					}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				merged := response.GetObject()

				Expect(merged.GetStatus().GetUpgradeHistory()[0].GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING))
				mergedActive := merged.GetStatus().GetActiveUpgradeAttempt()
				Expect(mergedActive).NotTo(BeNil())
				Expect(mergedActive.GetNodeSets()[0].GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PROGRESSING))
				Expect(mergedActive.GetNodeSets()[1].GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
				ids := []string{}
				for _, nodeSet := range mergedActive.GetNodeSets() {
					ids = append(ids, nodeSet.GetNodeSetId())
				}
				Expect(ids).To(ConsistOf("compute", "gpu"))

				candidate = proto.Clone(merged).(*privatev1.Cluster)
				candidate.GetSpec().GetNodeSets()["storage"] = privatev1.ClusterNodeSet_builder{
					Size: proto.Int32(1),
					BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{
						Id: "acme-bmit-id", Shared: true,
					}.Build()}.Build(),
				}.Build()
				withStorage := updateCandidate(candidate)
				mergedActive = withStorage.GetStatus().GetActiveUpgradeAttempt()
				ids = ids[:0]
				for _, nodeSet := range mergedActive.GetNodeSets() {
					ids = append(ids, nodeSet.GetNodeSetId())
				}
				Expect(ids).To(ConsistOf("compute", "gpu"))
			})

			It("keeps terminal active component state immutable", func() {
				scheduled := sendControlPlaneState(updateTarget("4-18-0"),
					privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
				candidate := proto.Clone(scheduled).(*privatev1.Cluster)
				compute := candidate.GetStatus().GetActiveUpgradeAttempt().GetNodeSets()[0]
				compute.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
				compute.SetMessage("Compute upgrade succeeded")
				compute.SetStateTransitionTime(timestamppb.New(time.Now().Add(time.Second)))
				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
						"status.active_upgrade_attempt", "status.upgrade_history",
					}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				succeeded := response.GetObject()
				storedCompute := succeeded.GetStatus().GetActiveUpgradeAttempt().GetNodeSets()[0]
				storedMessage := storedCompute.GetMessage()
				storedTime := storedCompute.GetStateTransitionTime()
				Expect(storedCompute.GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED))

				candidate = proto.Clone(succeeded).(*privatev1.Cluster)
				compute = candidate.GetStatus().GetActiveUpgradeAttempt().GetNodeSets()[0]
				compute.SetState(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
				compute.SetMessage("Compute upgrade succeeded again")
				compute.SetStateTransitionTime(timestamppb.New(storedTime.AsTime().Add(time.Second)))
				response, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
						"status.active_upgrade_attempt", "status.upgrade_history",
					}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				sameState := response.GetObject()
				mergedCompute := sameState.GetStatus().GetActiveUpgradeAttempt().GetNodeSets()[0]
				Expect(mergedCompute.GetState()).
					To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED))
				Expect(mergedCompute.GetMessage()).To(Equal(storedMessage))
				Expect(mergedCompute.GetStateTransitionTime().AsTime()).To(BeTemporally("==", storedTime.AsTime()))

			})

			It("retains the newest 100 aggregate attempts", func() {
				history := make([]*privatev1.ClusterUpgradeHistoryEntry, 100)
				for i := range history {
					timestamp := timestamppb.New(time.Unix(int64(1000-i), 0))
					history[i] = privatev1.ClusterUpgradeHistoryEntry_builder{
						AttemptId: fmt.Sprintf("history-%03d", i), SourceVersion: "4.16.0",
						TargetVersion: "4.17.0", AcceptedTime: timestamp,
						StateTransitionTime: timestamp,
						State:               privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED,
					}.Build()
				}
				cluster = seedCluster(func(stored *privatev1.Cluster) {
					stored.GetStatus().SetUpgradeHistory(history)
				})

				updated := updateTarget("4-18-0")
				result := updated.GetStatus().GetUpgradeHistory()

				Expect(result).To(HaveLen(100))
				Expect(result[0].GetAttemptId()).To(Equal(updated.GetStatus().GetUpgradeAttemptId()))
				Expect(result[1].GetAttemptId()).To(Equal("history-000"))
				Expect(result[99].GetAttemptId()).To(Equal("history-098"))
			})

			It("preserves the current attempt on a full-object edit", func() {
				updated := updateTarget("4-18-0")
				full := proto.Clone(updated).(*privatev1.Cluster)
				full.GetStatus().SetUpgradeAttemptId("caller-value")
				full.GetStatus().SetUpgradeHistory(nil)
				full.GetStatus().ClearActiveUpgradeAttempt()

				response := updateCandidate(full)

				Expect(response.GetStatus().GetUpgradeAttemptId()).To(Equal(updated.GetStatus().GetUpgradeAttemptId()))
				Expect(response.GetStatus().GetUpgradeHistory()).To(HaveLen(1))
				Expect(proto.Equal(response.GetStatus().GetActiveUpgradeAttempt(),
					updated.GetStatus().GetActiveUpgradeAttempt())).To(BeTrue())
			})
		})

		Describe("cluster version update constraints", func() {
			var cluster *privatev1.Cluster

			BeforeEach(func() {
				seedClusterVersion(ctx, privatev1.ClusterVersion_builder{
					Id: "cv-next",
					Metadata: privatev1.Metadata_builder{
						Name: "4-18-0", Tenant: testTenant,
					}.Build(),
					Spec: privatev1.ClusterVersionSpec_builder{
						Image:   "quay.io/openshift-release-dev/ocp-release:4.18.0-multi",
						Enabled: proto.Bool(true), Version: "4.18.0",
					}.Build(),
				}.Build())
				created, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: "cluster-version-constraints"}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				cluster = seedClusterObservedVersion(ctx, created.GetObject(), "4.17.0")
			})

			addStorageNodeSet := func() map[string]*privatev1.ClusterNodeSet {
				nodeSets := make(map[string]*privatev1.ClusterNodeSet, len(cluster.GetSpec().GetNodeSets())+1)
				for name, nodeSet := range cluster.GetSpec().GetNodeSets() {
					nodeSets[name] = proto.Clone(nodeSet).(*privatev1.ClusterNodeSet)
				}
				nodeSets["storage"] = privatev1.ClusterNodeSet_builder{
					Size: proto.Int32(2),
					BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{
						Id: "acme-bmit-id", Shared: true,
					}.Build()}.Build(),
				}.Build()
				return nodeSets
			}

			It("rejects a partial control-plane version reference mask", func() {
				_, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: cluster.GetId(),
						Spec: privatev1.ClusterSpec_builder{
							Version: privatev1.ClusterVersionReference_builder{Name: "4-18-0"}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.version.name"}},
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(err).To(MatchError(ContainSubstring("spec.version must be replaced as a complete reference")))
			})

			It("rejects a node-set version status mask", func() {
				_, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: cluster.GetId(),
						Status: privatev1.ClusterStatus_builder{
							NodeSets: map[string]*privatev1.ClusterNodeSetStatus{
								"compute": privatev1.ClusterNodeSetStatus_builder{}.Build(),
							},
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
						"status.node_sets.compute.version",
					}},
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(err).To(MatchError(ContainSubstring("version is server-owned")))
			})

			It("preserves node-set selected versions in a full-object status replacement", func() {
				full := proto.Clone(cluster).(*privatev1.Cluster)
				for _, status := range full.GetStatus().GetNodeSets() {
					status.SetVersion(privatev1.ClusterVersionReference_builder{Id: "caller-value"}.Build())
				}

				updated, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{Object: full}.Build())
				Expect(err).ToNot(HaveOccurred())
				for _, status := range updated.GetObject().GetStatus().GetNodeSets() {
					Expect(status.GetVersion().GetId()).To(Equal("cv-default"))
				}
			})

			It("restores node-set versions omitted from a full-object status replacement", func() {
				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id:       cluster.GetId(),
						Metadata: proto.Clone(cluster.GetMetadata()).(*privatev1.Metadata),
						Spec:     proto.Clone(cluster.GetSpec()).(*privatev1.ClusterSpec),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				statuses := response.GetObject().GetStatus().GetNodeSets()
				for name := range cluster.GetSpec().GetNodeSets() {
					status, ok := statuses[name]
					Expect(ok).To(BeTrue(), name)
					Expect(status.GetVersion().GetId()).To(Equal("cv-default"), name)
				}
			})

			DescribeTable("allows scaling a node set with a control-plane version change",
				func(mask *fieldmaskpb.FieldMask) {
					cluster = openClusterUpgradeGate(ctx, server, cluster)
					full := proto.Clone(cluster).(*privatev1.Cluster)
					compute := full.GetSpec().GetNodeSets()["compute"]
					compute.SetSize(compute.GetSize() + 1)
					full.GetSpec().SetVersion(privatev1.ClusterVersionReference_builder{Name: "4-18-0"}.Build())
					updated, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
						Object: full, UpdateMask: mask,
					}.Build())
					Expect(err).ToNot(HaveOccurred())
					Expect(updated.GetObject().GetSpec().GetVersion().GetId()).To(Equal("cv-next"))
					Expect(updated.GetObject().GetSpec().GetNodeSets()["compute"].GetSize()).To(Equal(compute.GetSize()))
					Expect(updated.GetObject().GetStatus().GetNodeSets()["compute"].GetVersion().GetId()).To(Equal("cv-default"))
				},
				Entry("full object", (*fieldmaskpb.FieldMask)(nil)),
				Entry("full spec", &fieldmaskpb.FieldMask{Paths: []string{"spec"}}),
				Entry("control-plane version and node-set size", &fieldmaskpb.FieldMask{Paths: []string{
					"spec.version", "spec.node_sets.compute.size",
				}}),
			)

			It("leaves an idle-added node set unobserved from the selected ClusterVersion", func() {
				updated, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id:   cluster.GetId(),
						Spec: privatev1.ClusterSpec_builder{NodeSets: addStorageNodeSet()}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.node_sets"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(updated.GetObject().GetStatus().GetNodeSets()["storage"].GetVersion().GetId()).To(Equal("cv-default"))
				Expect(updated.GetObject().GetStatus().GetNodeSets()["storage"].GetObservedVersion()).To(BeEmpty())
				Expect(updated.GetObject().GetStatus().GetNodeSets()["compute"].GetVersion().GetId()).To(Equal("cv-default"))
			})

			It("seeds node-set state from the control-plane version on creation", func() {
				created, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: "matching-new-node-version"}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
							Version:  privatev1.ClusterVersionReference_builder{Name: "4-17-0"}.Build(),
							NodeSets: addStorageNodeSet(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(created.GetObject().GetStatus().GetNodeSets()["storage"].GetVersion().GetId()).To(Equal("cv-default"))
			})

		})

		It("pins new node sets to the resolved cluster version", func() {
			response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{Name: "new-versioned-node-sets"}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					}.Build(),
					Status: privatev1.ClusterStatus_builder{Hub: "my-hub-id"}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			cluster := response.GetObject()
			Expect(cluster.GetSpec().GetVersion().GetId()).To(Equal("cv-default"))
			Expect(cluster.GetSpec().GetNodeSets()).To(HaveLen(2))
			for _, status := range cluster.GetStatus().GetNodeSets() {
				Expect(proto.Equal(status.GetVersion(), cluster.GetSpec().GetVersion())).To(BeTrue())
			}
		})

		It("pins existing node sets until control-plane success", func() {
			clustersDao, err := dao.NewGenericDAO[*privatev1.Cluster]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			oldVersion := privatev1.ClusterVersionReference_builder{Id: "cv-default", Name: "4-17-0"}.Build()
			created, err := clustersDao.Create().SetObject(privatev1.Cluster_builder{
				Metadata: privatev1.Metadata_builder{Name: "existing-node-versions", Tenant: testTenant}.Build(),
				Spec: privatev1.ClusterSpec_builder{
					Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					Version:  oldVersion,
					NodeSets: map[string]*privatev1.ClusterNodeSet{
						"compute": privatev1.ClusterNodeSet_builder{
							Size: proto.Int32(3), BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-bmit-id", Shared: true}.Build()}.Build(),
						}.Build(),
						"gpu": privatev1.ClusterNodeSet_builder{
							Size: proto.Int32(1), BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-gpu-bmit-id", Shared: true}.Build()}.Build(),
						}.Build(),
					},
				}.Build(),
				Status: privatev1.ClusterStatus_builder{
					Hub:             "my-hub-id",
					ObservedVersion: "4.17.0",
					NodeSets: map[string]*privatev1.ClusterNodeSetStatus{
						"compute": privatev1.ClusterNodeSetStatus_builder{
							Version: oldVersion, ObservedVersion: "4.17.0",
						}.Build(),
						"gpu": privatev1.ClusterNodeSetStatus_builder{
							Version: oldVersion, ObservedVersion: "4.17.0",
						}.Build(),
					},
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			cluster := openClusterUpgradeGate(ctx, server, created.GetObject())
			clusterID := cluster.GetId()

			seedClusterVersion(ctx, privatev1.ClusterVersion_builder{
				Id:       "cv-next",
				Metadata: privatev1.Metadata_builder{Name: "4-18-0", Tenant: testTenant}.Build(),
				Spec: privatev1.ClusterVersionSpec_builder{
					Image: "quay.io/openshift-release-dev/ocp-release:4.18.0-multi", Enabled: proto.Bool(true), Version: "4.18.0",
				}.Build(),
			}.Build())

			metadataOnly, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: privatev1.Cluster_builder{
					Id:       clusterID,
					Metadata: privatev1.Metadata_builder{Labels: map[string]string{"env": "test"}}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(proto.Equal(metadataOnly.GetObject().GetSpec(), created.GetObject().GetSpec())).To(BeTrue())

			sizeOnly, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: privatev1.Cluster_builder{
					Id: clusterID,
					Spec: privatev1.ClusterSpec_builder{NodeSets: map[string]*privatev1.ClusterNodeSet{
						"compute": privatev1.ClusterNodeSet_builder{Size: proto.Int32(4)}.Build(),
					}}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.node_sets.compute.size"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			for _, status := range sizeOnly.GetObject().GetStatus().GetNodeSets() {
				Expect(status.GetVersion().GetId()).To(Equal(oldVersion.GetId()))
			}
			openClusterUpgradeGate(ctx, server, sizeOnly.GetObject())

			updateVersion := func(version string) (*privatev1.Cluster, error) {
				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: clusterID,
						Spec: privatev1.ClusterSpec_builder{
							Version: privatev1.ClusterVersionReference_builder{Name: version}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.version"}},
				}.Build())
				if err != nil {
					return nil, err
				}
				return response.GetObject(), nil
			}

			same, err := updateVersion("4-17-0")
			Expect(err).ToNot(HaveOccurred())
			Expect(same.GetStatus().GetUpgradeAttemptId()).To(BeEmpty())
			Expect(same.GetStatus().GetUpgradeHistory()).To(BeEmpty())
			for _, status := range same.GetStatus().GetNodeSets() {
				Expect(status.GetVersion().GetId()).To(Equal(oldVersion.GetId()))
			}

			updated, err := updateVersion("4-18-0")
			Expect(err).ToNot(HaveOccurred())
			Expect(updated.GetSpec().GetVersion().GetName()).To(Equal("4-18-0"))
			Expect(updated.GetStatus().GetUpgradeAttemptId()).NotTo(BeEmpty())
			Expect(updated.GetStatus().GetUpgradeHistory()).To(HaveLen(1))
			Expect(updated.GetStatus().GetActiveUpgradeAttempt().GetControlPlane()).NotTo(BeNil())
			for _, status := range updated.GetStatus().GetNodeSets() {
				Expect(status.GetVersion().GetId()).To(Equal(oldVersion.GetId()))
			}

			_, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: privatev1.Cluster_builder{
					Id: clusterID,
					Spec: privatev1.ClusterSpec_builder{
						Version: privatev1.ClusterVersionReference_builder{Name: "4-17-0"}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.version"}},
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
			Expect(grpcstatus.Convert(err).Message()).
				To(ContainSubstring("An upgrade attempt is already active."))

			stored, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: clusterID}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(stored.GetObject().GetSpec().GetVersion().GetId()).To(Equal("cv-next"))
			Expect(stored.GetObject().GetStatus().GetUpgradeAttemptId()).NotTo(BeEmpty())
			for _, status := range stored.GetObject().GetStatus().GetNodeSets() {
				Expect(status.GetVersion().GetId()).To(Equal(oldVersion.GetId()))
			}
		})

		It("Rejects an empty version reference on update", func() {
			versionName := "4-17-0"

			createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{
						Name: "test-cluster",
					}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: &privatev1.ClusterTemplateReference{Id: "my-template-id"},
						Version:  &privatev1.ClusterVersionReference{Name: versionName},
					}.Build(),
					Status: privatev1.ClusterStatus_builder{
						Hub: "my-hub-id",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			_, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: privatev1.Cluster_builder{
					Id: object.GetId(),
					Spec: privatev1.ClusterSpec_builder{
						Version: &privatev1.ClusterVersionReference{Name: ""},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.version"},
				},
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(err).To(MatchError(ContainSubstring("spec.version must specify id or name")))
		})

		It("Rejects changing version to a non-existent version", func() {
			versionName := "4-17-0"

			// Create a cluster with an explicit version:
			createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
					}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: &privatev1.ClusterTemplateReference{Id: "my-template-id"},
						Version:  &privatev1.ClusterVersionReference{Name: versionName},
					}.Build(),
					Status: privatev1.ClusterStatus_builder{
						Hub: "my-hub-id",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			// Try to change to a non-existent version:
			nonExistent := "does-not-exist"
			_, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: privatev1.Cluster_builder{
					Id: object.GetId(),
					Spec: privatev1.ClusterSpec_builder{
						Version: &privatev1.ClusterVersionReference{Name: nonExistent},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.version"},
				},
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
		})

		It("Rejects changing version to a disabled version", func() {
			versionName := "4-17-0"

			// Create a cluster with an explicit version:
			createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
					}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: &privatev1.ClusterTemplateReference{Id: "my-template-id"},
						Version:  &privatev1.ClusterVersionReference{Name: versionName},
					}.Build(),
					Status: privatev1.ClusterStatus_builder{
						Hub: "my-hub-id",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			// Seed a disabled ClusterVersion:
			seedClusterVersion(ctx, privatev1.ClusterVersion_builder{
				Id: uuid.New(),
				Metadata: privatev1.Metadata_builder{
					Name:   "4-18-0-disabled",
					Tenant: testTenant,
				}.Build(),
				Spec: privatev1.ClusterVersionSpec_builder{
					Image:   "quay.io/openshift-release-dev/ocp-release:4.18.0-multi",
					Enabled: proto.Bool(false),
					Version: "4.18.0",
				}.Build(),
			}.Build())

			// Try to change to the disabled version:
			disabledName := "4-18-0-disabled"
			_, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: privatev1.Cluster_builder{
					Id: object.GetId(),
					Spec: privatev1.ClusterSpec_builder{
						Version: &privatev1.ClusterVersionReference{Name: disabledName},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.version"},
				},
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
		})

		It("Rejects changing version to an obsolete version", func() {
			versionName := "4-17-0"

			// Create a cluster with an explicit version:
			createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
					}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: &privatev1.ClusterTemplateReference{Id: "my-template-id"},
						Version:  &privatev1.ClusterVersionReference{Name: versionName},
					}.Build(),
					Status: privatev1.ClusterStatus_builder{
						Hub: "my-hub-id",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			// Seed an obsolete ClusterVersion:
			seedClusterVersion(ctx, privatev1.ClusterVersion_builder{
				Id: uuid.New(),
				Metadata: privatev1.Metadata_builder{
					Name:   "4-16-0-obsolete",
					Tenant: testTenant,
				}.Build(),
				Spec: privatev1.ClusterVersionSpec_builder{
					Image:   "quay.io/openshift-release-dev/ocp-release:4.16.0-multi",
					Enabled: proto.Bool(true),
					Version: "4.16.0",
					State:   privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_OBSOLETE,
				}.Build(),
			}.Build())

			// Try to change to the obsolete version:
			obsoleteName := "4-16-0-obsolete"
			_, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: privatev1.Cluster_builder{
					Id: object.GetId(),
					Spec: privatev1.ClusterSpec_builder{
						Version: &privatev1.ClusterVersionReference{Name: obsoleteName},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"spec.version"},
				},
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
		})

		It("Rejects non-existent version on nil-mask full-object update", func() {
			versionName := "4-17-0"

			// Create a cluster with a valid version:
			createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
				Object: privatev1.Cluster_builder{
					Metadata: privatev1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
					}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: &privatev1.ClusterTemplateReference{Id: "my-template-id"},
						Version:  &privatev1.ClusterVersionReference{Name: versionName},
					}.Build(),
					Status: privatev1.ClusterStatus_builder{
						Hub: "my-hub-id",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			// Full-object update with nil mask and a non-existent version:
			object.GetSpec().SetVersion(&privatev1.ClusterVersionReference{Name: "does-not-exist"})
			_, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: object,
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
		})

		Describe("ClusterVersion validation", func() {
			var validatedServer *clusterCreationFixture

			BeforeEach(func() {
				privateServer, buildErr := NewPrivateClustersServer().
					SetLogger(logger).
					SetAttributionLogic(attribution).
					SetTenancyLogic(tenancy).
					Build()
				Expect(buildErr).ToNot(HaveOccurred())
				validatedServer = &clusterCreationFixture{PrivateClustersServer: privateServer}
			})

			It("Rejects updating a cluster to a ClusterVersion without a disk image", func() {
				seedClusterVersionWithoutDiskImage(ctx, privatev1.ClusterVersion_builder{
					Metadata: privatev1.Metadata_builder{Name: "version-without-disk-image", Tenant: testTenant}.Build(),
					Spec:     privatev1.ClusterVersionSpec_builder{Version: "4.20.0", Image: "quay.io/ocp:4.20.0", Enabled: proto.Bool(true)}.Build(),
				}.Build())
				created, err := validatedServer.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: "cluster-version-update"}.Build(),
						Spec:     privatev1.ClusterSpec_builder{Template: &privatev1.ClusterTemplateReference{Id: "my-template-id"}}.Build(),
						Status:   privatev1.ClusterStatus_builder{Hub: "my-hub-id"}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				_, err = validatedServer.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id:   created.GetObject().GetId(),
						Spec: privatev1.ClusterSpec_builder{Version: &privatev1.ClusterVersionReference{Name: "version-without-disk-image"}}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.version"}},
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
				Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("disk image"))
			})

			It("Rejects a BM cluster when the explicitly selected ClusterVersion has no DiskImage", func() {
				seedClusterVersionWithoutDiskImage(ctx, privatev1.ClusterVersion_builder{
					Id: uuid.New(),
					Metadata: privatev1.Metadata_builder{
						Name:   "4-19-0-no-disk-image",
						Tenant: testTenant,
					}.Build(),
					Spec: privatev1.ClusterVersionSpec_builder{
						Image:   "quay.io/openshift-release-dev/ocp-release:4.19.0-multi",
						Enabled: proto.Bool(true),
						Version: "4.19.0",
					}.Build(),
				}.Build())

				_, err := validatedServer.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.New()[24:32])}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: &privatev1.ClusterTemplateReference{Id: "my-template-id"},
							Version:  &privatev1.ClusterVersionReference{Name: "4-19-0-no-disk-image"},
						}.Build(),
						Status: privatev1.ClusterStatus_builder{Hub: "my-hub-id"}.Build(),
					}.Build(),
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
				Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("disk image"))
			})

			It("Does not auto-resolve a BM cluster to a default ClusterVersion without a DiskImage", func() {
				clusterVersionsDao, err := dao.NewGenericDAO[*privatev1.ClusterVersion]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = clusterVersionsDao.Delete().SetId("cv-default").Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				seedClusterVersionWithoutDiskImage(ctx, privatev1.ClusterVersion_builder{
					Id:       "cv-default",
					Metadata: privatev1.Metadata_builder{Name: "4-17-0", Tenant: testTenant}.Build(),
					Spec: privatev1.ClusterVersionSpec_builder{
						Image:     "quay.io/openshift-release-dev/ocp-release:4.17.0-multi",
						Enabled:   proto.Bool(true),
						IsDefault: proto.Bool(true),
						Version:   "4.17.0",
						State:     privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_ACTIVE,
					}.Build(),
				}.Build())
				seedClusterVersion(ctx, privatev1.ClusterVersion_builder{
					Id:       "cv-non-default-with-disk-image",
					Metadata: privatev1.Metadata_builder{Name: "4-18-0", Tenant: testTenant}.Build(),
					Spec: privatev1.ClusterVersionSpec_builder{
						Image:     "quay.io/openshift-release-dev/ocp-release:4.18.0-multi",
						DiskImage: privatev1.DiskImageReference_builder{Id: "test-disk-image"}.Build(),
						Enabled:   proto.Bool(true),
						Version:   "4.18.0",
						State:     privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_ACTIVE,
					}.Build(),
				}.Build())

				_, err = validatedServer.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.New()[24:32])}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: &privatev1.ClusterTemplateReference{Id: "my-template-id"},
						}.Build(),
						Status: privatev1.ClusterStatus_builder{Hub: "my-hub-id"}.Build(),
					}.Build(),
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
				Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("disk image"))
			})

			It("Rejects a ClusterTemplate-pinned BM ClusterVersion without a DiskImage", func() {
				seedClusterVersionWithoutDiskImage(ctx, privatev1.ClusterVersion_builder{
					Id: uuid.New(),
					Metadata: privatev1.Metadata_builder{
						Name:   "4-19-0-template-no-disk-image",
						Tenant: testTenant,
					}.Build(),
					Spec: privatev1.ClusterVersionSpec_builder{
						Image:   "quay.io/openshift-release-dev/ocp-release:4.19.0-multi",
						Enabled: proto.Bool(true),
						Version: "4.19.0",
					}.Build(),
				}.Build())

				templatesDao, err := dao.NewGenericDAO[*privatev1.ClusterTemplate]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = templatesDao.Create().SetObject(privatev1.ClusterTemplate_builder{
					Id:       "template-pinned-no-disk-image",
					Metadata: privatev1.Metadata_builder{Name: "template-pinned-no-disk-image", Tenant: testTenant}.Build(),
					Title:    "Template with incompatible version",
					SpecDefaults: privatev1.ClusterTemplateSpecDefaults_builder{
						Version: &privatev1.ClusterVersionReference{Name: "4-19-0-template-no-disk-image"},
					}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				_, err = validatedServer.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.New()[24:32])}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: &privatev1.ClusterTemplateReference{Id: "template-pinned-no-disk-image"},
						}.Build(),
						Status: privatev1.ClusterStatus_builder{Hub: "my-hub-id"}.Build(),
					}.Build(),
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
				Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("disk image"))
			})

			It("Rejects create with non-existent version", func() {
				_, err := validatedServer.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: &privatev1.ClusterTemplateReference{Id: "my-template-id"},
							Version:  &privatev1.ClusterVersionReference{Name: "does-not-exist"},
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("version 'does-not-exist' not found"))
			})

			It("Rejects create with disabled version", func() {
				// Seed a disabled ClusterVersion:
				seedClusterVersion(ctx, privatev1.ClusterVersion_builder{
					Id: uuid.New(),
					Metadata: privatev1.Metadata_builder{
						Name:   "4-18-0-disabled",
						Tenant: testTenant,
					}.Build(),
					Spec: privatev1.ClusterVersionSpec_builder{
						Image:   "quay.io/openshift-release-dev/ocp-release:4.18.0-multi",
						Enabled: proto.Bool(false),
						Version: "4.18.0",
					}.Build(),
				}.Build())

				disabledName := "4-18-0-disabled"
				_, err := validatedServer.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: &privatev1.ClusterTemplateReference{Id: "my-template-id"},
							Version:  &privatev1.ClusterVersionReference{Name: disabledName},
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("is disabled"))
			})

			It("Rejects create with obsolete version", func() {
				// Seed an obsolete ClusterVersion:
				seedClusterVersion(ctx, privatev1.ClusterVersion_builder{
					Id: uuid.New(),
					Metadata: privatev1.Metadata_builder{
						Name:   "4-16-0-obsolete",
						Tenant: testTenant,
					}.Build(),
					Spec: privatev1.ClusterVersionSpec_builder{
						Image:   "quay.io/openshift-release-dev/ocp-release:4.16.0-multi",
						Enabled: proto.Bool(true),
						Version: "4.16.0",
						State:   privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_OBSOLETE,
					}.Build(),
				}.Build())

				obsoleteName := "4-16-0-obsolete"
				_, err := validatedServer.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: &privatev1.ClusterTemplateReference{Id: "my-template-id"},
							Version:  &privatev1.ClusterVersionReference{Name: obsoleteName},
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("is obsolete"))
			})

			It("Resolves system default version when none specified", func() {
				// The BeforeEach in the parent Behaviour block already seeds a default
				// ClusterVersion with name "4-17-0" and is_default=true.
				response, err := validatedServer.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: &privatev1.ClusterTemplateReference{Id: "my-template-id"},
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetSpec().GetVersion().GetName()).To(Equal("4-17-0"))
			})

			It("Rejects create when no system default version exists", func() {
				// Delete the default ClusterVersion:
				clusterVersionsDao, err := dao.NewGenericDAO[*privatev1.ClusterVersion]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = clusterVersionsDao.Delete().
					SetId("cv-default").
					Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				_, err = validatedServer.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: &privatev1.ClusterTemplateReference{Id: "my-template-id"},
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.FailedPrecondition))
				Expect(status.Message()).To(ContainSubstring("no version specified and no system default"))
			})

			It("Rejects create when system default version is disabled", func() {
				// Replace the existing default with a disabled one:
				clusterVersionsDao, err := dao.NewGenericDAO[*privatev1.ClusterVersion]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = clusterVersionsDao.Delete().
					SetId("cv-default").
					Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				_, err = clusterVersionsDao.Create().
					SetObject(
						privatev1.ClusterVersion_builder{
							Id: uuid.New(),
							Metadata: privatev1.Metadata_builder{
								Name:   "4-18-0-disabled-default",
								Tenant: testTenant,
							}.Build(),
							Spec: privatev1.ClusterVersionSpec_builder{
								Image:     "quay.io/openshift-release-dev/ocp-release:4.18.0-multi",
								DiskImage: privatev1.DiskImageReference_builder{Id: "test-disk-image-id"}.Build(),
								Enabled:   proto.Bool(false),
								IsDefault: proto.Bool(true),
								Version:   "4.18.0",
								State:     privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_ACTIVE,
							}.Build(),
						}.Build(),
					).
					Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				_, err = validatedServer.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: &privatev1.ClusterTemplateReference{Id: "my-template-id"},
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("is disabled"))
			})

			It("Rejects create when system default version is obsolete", func() {
				// Replace the existing default with an obsolete one:
				clusterVersionsDao, err := dao.NewGenericDAO[*privatev1.ClusterVersion]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = clusterVersionsDao.Delete().
					SetId("cv-default").
					Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				_, err = clusterVersionsDao.Create().
					SetObject(
						privatev1.ClusterVersion_builder{
							Id: uuid.New(),
							Metadata: privatev1.Metadata_builder{
								Name:   "4-16-0-obsolete-default",
								Tenant: testTenant,
							}.Build(),
							Spec: privatev1.ClusterVersionSpec_builder{
								Image:     "quay.io/openshift-release-dev/ocp-release:4.16.0-multi",
								DiskImage: privatev1.DiskImageReference_builder{Id: "test-disk-image-id"}.Build(),
								Enabled:   proto.Bool(true),
								IsDefault: proto.Bool(true),
								Version:   "4.16.0",
								State:     privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_OBSOLETE,
							}.Build(),
						}.Build(),
					).
					Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				_, err = validatedServer.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: &privatev1.ClusterTemplateReference{Id: "my-template-id"},
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("is obsolete"))
			})
		})

		Describe("Version", func() {
			createCluster := func() *privatev1.Cluster {
				response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: "test-cluster"}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				return response.GetObject()
			}

			It("Is zero on create", func() {
				object := createCluster()
				Expect(object.GetMetadata().GetVersion()).To(BeZero())
			})

			It("Is zero when retrieved after create", func() {
				object := createCluster()
				id := object.GetId()
				getResponse, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{
					Id: id,
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				object = getResponse.GetObject()
				Expect(object.GetMetadata().GetVersion()).To(BeZero())
			})

			It("Is zero when listed after create", func() {
				object := createCluster()
				id := object.GetId()
				listResponse, err := server.List(ctx, privatev1.ClustersListRequest_builder{
					Filter: new(fmt.Sprintf("this.id == %q", id)),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				items := listResponse.GetItems()
				Expect(items).To(HaveLen(1))
				item := items[0]
				Expect(item.GetMetadata().GetVersion()).To(BeZero())
			})

			It("Increments on update", func() {
				// Create the object:
				object := createCluster()
				version := object.GetMetadata().GetVersion()

				// Update the object and verify that the version has been incremented:
				object.GetStatus().SetHub("hub-v1")
				updateResponse, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: object,
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				object = updateResponse.GetObject()
				Expect(object.GetMetadata().GetVersion()).To(BeNumerically(">", version))
			})

			It("Does not increment on no-op update", func() {
				// Create the object and get the initialversion:
				object := createCluster()
				version := object.GetMetadata().GetVersion()

				// Send an update request that doesn't really update anything, and then verify that the
				// version has not been incremented:
				updateResponse, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: object,
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				object = updateResponse.GetObject()
				Expect(object.GetMetadata().GetVersion()).To(Equal(version))
			})

			It("Lock succeeds when version matches", func() {
				// Create the object:
				object := createCluster()

				// Update with lock enabled and the right version:
				object.GetStatus().SetHub("your-hub-id")
				_, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: object,
					Lock:   true,
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			})

			It("Lock fails when version does not match", func() {
				// Create the object:
				object := createCluster()

				// Try to update with lock enabled but a wrong version:
				object.GetMetadata().SetVersion(math.MaxInt32)
				object.GetStatus().SetHub("your-hub-id")
				_, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: object,
					Lock:   true,
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.Aborted))

				// Verify that our changes were not applied:
				getResponse, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{
					Id: object.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				object = getResponse.GetObject()
				Expect(object.GetStatus().GetHub()).To(Equal("my-hub-id"))
			})

			It("Lock is not enabled by default", func() {
				// Create the object:
				object := createCluster()

				// Send an update with a wrong version in the metadata but without enabling lock. The update
				// should succeed because optimistic locking is not enabled.
				object.GetMetadata().SetVersion(math.MaxInt32)
				object.GetStatus().SetHub("your-hub-id")
				_, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: object,
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				// Verify that our changes were applied:
				getResponse, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{
					Id: object.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				object = getResponse.GetObject()
				Expect(object.GetStatus().GetHub()).To(Equal("your-hub-id"))

			})
		})

		Describe("Version transition time", func() {
			createCluster := func() *privatev1.Cluster {
				response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: "test-cluster"}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				candidate := response.GetObject()
				candidate.GetStatus().SetObservedVersion("4.17.0")
				for name, status := range candidate.GetStatus().GetNodeSets() {
					status.SetObservedVersion("4.17.0")
					if nodeSet := candidate.GetSpec().GetNodeSets()[name]; nodeSet != nil {
						status.SetSize(nodeSet.GetSize())
					}
				}
				conditions := make([]*privatev1.ClusterCondition, 0,
					len(candidate.GetStatus().GetConditions())+2)
				for _, condition := range candidate.GetStatus().GetConditions() {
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
				candidate.GetStatus().SetConditions(conditions)
				ready, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: candidate,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
						"status.conditions", "status.observed_version", "status.node_sets",
					}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				return ready.GetObject()
			}

			seedSharedProject := func(name string) {
				projectsDao, err := dao.NewGenericDAO[*privatev1.Project]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = projectsDao.Create().SetObject(privatev1.Project_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   name,
						Tenant: auth.SharedTenant,
					}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
			}

			seedNextVersion := func() {
				seedSharedProject("cluster-version-next")
				seedClusterVersion(ctx, privatev1.ClusterVersion_builder{
					Id: "cv-next",
					Metadata: privatev1.Metadata_builder{
						Name:    "4-18-0",
						Tenant:  auth.SharedTenant,
						Project: "cluster-version-next",
					}.Build(),
					Spec: privatev1.ClusterVersionSpec_builder{
						Image:   "quay.io/openshift-release-dev/ocp-release:4.18.0-multi",
						Enabled: proto.Bool(true), Version: "4.18.0",
					}.Build(),
				}.Build())
			}

			seedSharedDifferentSemverSameImage := func() {
				seedSharedProject("cluster-version-shared-different")
				seedClusterVersion(ctx, privatev1.ClusterVersion_builder{
					Id: "cv-next-shared-different-semver",
					Metadata: privatev1.Metadata_builder{
						Name:    "4-19-0-shared",
						Tenant:  auth.SharedTenant,
						Project: "cluster-version-shared-different",
					}.Build(),
					Spec: privatev1.ClusterVersionSpec_builder{
						Image:   "quay.io/openshift-release-dev/ocp-release:4.18.0-multi",
						Enabled: proto.Bool(true), Version: "4.19.0",
					}.Build(),
				}.Build())
			}

			updateSharedVersion := func(id, name, project string) *privatev1.Cluster {
				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: id,
						Spec: privatev1.ClusterSpec_builder{
							Version: privatev1.ClusterVersionReference_builder{
								Name: name, Shared: true, Project: project,
							}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.version"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				return response.GetObject()
			}

			updateNextVersion := func(id string) *privatev1.Cluster {
				return updateSharedVersion(id, "4-18-0", "cluster-version-next")
			}

			It("Is unset until the version changes", func() {
				object := createCluster()
				Expect(object.GetStatus().GetVersionTransitionTime()).To(BeNil())
			})

			It("Is stamped when a version change is accepted", func() {
				object := createCluster()
				seedNextVersion()

				updated := updateNextVersion(object.GetId())

				Expect(updated.GetSpec().GetVersion().GetName()).To(Equal("4-18-0"))
				Expect(updated.GetStatus().GetVersionTransitionTime()).ToNot(BeNil())
				Expect(updated.GetStatus().GetUpgradeHistory()).To(HaveLen(1))
				attempt := updated.GetStatus().GetUpgradeHistory()[0]
				Expect(attempt.GetAttemptId()).NotTo(BeEmpty())
				Expect(attempt.GetSourceVersion()).To(Equal("4.17.0"))
				Expect(attempt.GetTargetVersion()).To(Equal("4.18.0"))
				Expect(attempt.GetState()).To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
				Expect(attempt.GetAcceptedTime()).To(Equal(attempt.GetStateTransitionTime()))
				Expect(updated.GetStatus().GetUpgradeAttemptId()).To(Equal(attempt.GetAttemptId()))
				Expect(updated.GetStatus().GetActiveUpgradeAttempt().GetControlPlane()).NotTo(BeNil())
			})

			It("rejects setting the same version again while an attempt is active", func() {
				object := createCluster()
				seedNextVersion()

				updated := updateNextVersion(object.GetId())
				stamp := updated.GetStatus().GetVersionTransitionTime()
				Expect(stamp).ToNot(BeNil())

				_, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: object.GetId(),
						Spec: privatev1.ClusterSpec_builder{
							Version: privatev1.ClusterVersionReference_builder{
								Name: "4-18-0", Shared: true, Project: "cluster-version-next",
							}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.version"}},
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
				Expect(grpcstatus.Convert(err).Message()).
					To(ContainSubstring("An upgrade attempt is already active."))

				stored, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: object.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(stored.GetObject().GetStatus().GetVersionTransitionTime().AsTime()).
					To(Equal(stamp.AsTime()))
				Expect(stored.GetObject().GetStatus().GetUpgradeHistory()).To(HaveLen(1))
				Expect(stored.GetObject().GetStatus().GetUpgradeAttemptId()).
					To(Equal(updated.GetStatus().GetUpgradeAttemptId()))
			})

			It("rejects a different semantic version while an attempt is active", func() {
				object := createCluster()
				seedNextVersion()
				updated := updateNextVersion(object.GetId())
				seedSharedDifferentSemverSameImage()

				_, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: object.GetId(),
						Spec: privatev1.ClusterSpec_builder{
							Version: privatev1.ClusterVersionReference_builder{
								Name: "4-19-0-shared", Shared: true, Project: "cluster-version-shared-different",
							}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.version"}},
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
				Expect(grpcstatus.Convert(err).Message()).
					To(ContainSubstring("An upgrade attempt is already active."))

				stored, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: object.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(stored.GetObject().GetSpec().GetVersion().GetId()).To(Equal("cv-next"))
				Expect(stored.GetObject().GetStatus().GetUpgradeAttemptId()).
					To(Equal(updated.GetStatus().GetUpgradeAttemptId()))
				Expect(stored.GetObject().GetStatus().GetUpgradeHistory()).To(HaveLen(1))
				Expect(stored.GetObject().GetStatus().GetUpgradeHistory()[0].GetTargetVersion()).
					To(Equal("4.18.0"))
			})

			It("persists independent observed-version feedback without changing upgrade intent or history", func() {
				cluster := createCluster()
				initialSpec := proto.Clone(cluster.GetSpec())
				initialHistory := proto.Clone(cluster.GetStatus()).(*privatev1.ClusterStatus).GetUpgradeHistory()
				incomingStatus := proto.Clone(cluster.GetStatus()).(*privatev1.ClusterStatus)
				incomingStatus.SetObservedVersion("4.17.1")
				for _, nodeSet := range incomingStatus.GetNodeSets() {
					nodeSet.SetObservedVersion("4.17.1")
				}
				updated, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{Id: cluster.GetId(), Status: incomingStatus}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
						"status.observed_version", "status.node_sets",
					}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(updated.GetObject().GetStatus().GetObservedVersion()).To(Equal("4.17.1"))
				stored, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: cluster.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(proto.Equal(stored.GetObject().GetSpec(), initialSpec)).To(BeTrue())
				Expect(stored.GetObject().GetStatus().GetObservedVersion()).To(Equal("4.17.1"))
				Expect(stored.GetObject().GetStatus().GetNodeSets()).To(HaveKey("compute"))
				Expect(stored.GetObject().GetStatus().GetNodeSets()).To(HaveKey("gpu"))
				Expect(stored.GetObject().GetStatus().GetNodeSets()["compute"].GetObservedVersion()).
					To(Equal("4.17.1"))
				Expect(stored.GetObject().GetStatus().GetNodeSets()["gpu"].GetObservedVersion()).
					To(Equal("4.17.1"))
				Expect(stored.GetObject().GetStatus().GetUpgradeHistory()).To(Equal(initialHistory))
			})

			It("canonicalizes a carried version and preserves the attempt ID on full-object edits", func() {
				cluster := createCluster()
				seedNextVersion()
				updated := updateNextVersion(cluster.GetId())
				id := updated.GetStatus().GetUpgradeAttemptId()
				full := proto.Clone(updated).(*privatev1.Cluster)
				full.GetSpec().GetVersion().SetName("stale-version-name")
				full.GetStatus().SetUpgradeAttemptId("caller-value")
				full.GetStatus().SetUpgradeHistory(nil)
				full.GetStatus().ClearActiveUpgradeAttempt()
				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{Object: full}.Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(response.GetObject().GetStatus().GetUpgradeAttemptId()).To(Equal(id))
				Expect(proto.Equal(response.GetObject().GetSpec().GetVersion(),
					updated.GetSpec().GetVersion())).To(BeTrue())
				Expect(response.GetObject().GetStatus().GetUpgradeHistory()).To(HaveLen(1))
				Expect(proto.Equal(response.GetObject().GetStatus().GetActiveUpgradeAttempt(),
					updated.GetStatus().GetActiveUpgradeAttempt())).To(BeTrue())
				partial := privatev1.Cluster_builder{
					Id:     cluster.GetId(),
					Spec:   proto.Clone(updated.GetSpec()).(*privatev1.ClusterSpec),
					Status: privatev1.ClusterStatus_builder{UpgradeAttemptId: "other-caller-value"}.Build(),
				}.Build()
				response, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: partial, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec"}},
				}.Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(response.GetObject().GetStatus().GetUpgradeAttemptId()).To(Equal(id))
				stored, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: cluster.GetId()}.Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(stored.GetObject().GetStatus().GetUpgradeAttemptId()).To(Equal(id))
				Expect(proto.Equal(stored.GetObject().GetSpec().GetVersion(),
					updated.GetSpec().GetVersion())).To(BeTrue())
			})

			It("Is preserved by updates that do not change the version", func() {
				object := createCluster()
				seedNextVersion()

				updated := updateNextVersion(object.GetId())
				stamp := updated.GetStatus().GetVersionTransitionTime()
				Expect(stamp).ToNot(BeNil())

				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: updated.GetId(),
						Spec: privatev1.ClusterSpec_builder{
							Version: privatev1.ClusterVersionReference_builder{Name: "4-18-0", Shared: true, Project: "cluster-version-next"}.Build(),
							NodeSets: map[string]*privatev1.ClusterNodeSet{
								"compute": privatev1.ClusterNodeSet_builder{
									Size:      proto.Int32(3),
									BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-bmit-id", Shared: true}.Build()}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.node_sets"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				Expect(response.GetObject().GetStatus().GetVersionTransitionTime().AsTime()).To(Equal(stamp.AsTime()))
			})
		})

		Describe("Dry run", func() {
			It("Returns resolved cluster with template path", func() {
				response, err := server.Create(dryRunCtx(), privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "test-cluster",
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Name: "my-template-name"}.Build(),
							NodeSets: map[string]*privatev1.ClusterNodeSet{
								"compute": privatev1.ClusterNodeSet_builder{
									BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Name: "acme-bmit-name", Shared: true}.Build()}.Build(),
									Size:      proto.Int32(7),
								}.Build(),
							},
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				object := response.GetObject()
				Expect(object).ToNot(BeNil())
				Expect(object.GetSpec().GetTemplate().GetId()).To(Equal("my-template-id"))
				nodeSets := object.GetSpec().GetNodeSets()
				Expect(nodeSets).To(HaveKey("compute"))
				Expect(nodeSets["compute"].GetBareMetal().GetInstanceType().GetId()).To(Equal("acme-bmit-id"))
			})

			It("Returns resolved cluster with catalog item path", func() {
				catalogItemsDao, err := dao.NewGenericDAO[*privatev1.ClusterCatalogItem]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = catalogItemsDao.Create().SetObject(
					privatev1.ClusterCatalogItem_builder{
						Id: "cat-dry-run",
						Metadata: privatev1.Metadata_builder{
							Name:   "cat-dry-run-name",
							Tenant: testTenant,
						}.Build(),
						Title:     "Dry Run Catalog Item",
						Published: true,
						Template:  privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					}.Build(),
				).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				response, err := server.Create(dryRunCtx(), privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "test-cluster",
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							CatalogItem: privatev1.ClusterCatalogItemReference_builder{Id: "cat-dry-run"}.Build(),
							NodeSets:    map[string]*privatev1.ClusterNodeSet{"compute": privatev1.ClusterNodeSet_builder{Size: proto.Int32(3), BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-bmit-id", Shared: true}.Build()}.Build()}.Build()},
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				object := response.GetObject()
				Expect(object).ToNot(BeNil())
				Expect(object.GetSpec().GetTemplate().GetId()).To(Equal("my-template-id"))
				Expect(object.GetSpec().GetCatalogItem().GetId()).To(Equal("cat-dry-run"))
			})

			It("Does not persist the object", func() {
				_, err := server.Create(dryRunCtx(), privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "test-cluster",
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Name: "my-template-name"}.Build(),
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				listResponse, err := server.List(ctx, privatev1.ClustersListRequest_builder{}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(listResponse.GetTotal()).To(Equal(int32(0)))
			})

			It("Returns same error as real creation for invalid template", func() {
				_, realErr := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "test-cluster",
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "non-existent-template"}.Build(),
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(realErr).To(HaveOccurred())

				_, dryRunErr := server.Create(dryRunCtx(), privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: "test-cluster",
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "non-existent-template"}.Build(),
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(dryRunErr).To(HaveOccurred())
				Expect(grpcstatus.Code(dryRunErr)).To(Equal(grpcstatus.Code(realErr)))
				Expect(grpcstatus.Convert(dryRunErr).Message()).To(Equal(grpcstatus.Convert(realErr).Message()))
			})
		})

		Describe("Pull secret secret reference", func() {
			var secretsDao *dao.GenericDAO[*privatev1.Secret]

			BeforeEach(func() {
				var err error
				secretsDao, err = dao.NewGenericDAO[*privatev1.Secret]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())

				_, err = secretsDao.Create().SetObject(privatev1.Secret_builder{
					Id:   "my-secret-id",
					Type: privatev1.SecretType_SECRET_TYPE_PULL_SECRET,
					Metadata: privatev1.Metadata_builder{
						Name:   "my-secret-name",
						Tenant: testTenant,
					}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				_, err = secretsDao.Create().SetObject(privatev1.Secret_builder{
					Id:   "override-secret-id",
					Type: privatev1.SecretType_SECRET_TYPE_PULL_SECRET,
					Metadata: privatev1.Metadata_builder{
						Name:   "override-secret-name",
						Tenant: testTenant,
					}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
			})

			It("Creates a cluster with pull_secret_secret reference by id", func() {
				response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
							NodeSets: map[string]*privatev1.ClusterNodeSet{
								"compute": privatev1.ClusterNodeSet_builder{Size: proto.Int32(3), BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-bmit-id", Shared: true}.Build()}.Build()}.Build(),
								"gpu":     privatev1.ClusterNodeSet_builder{Size: proto.Int32(1), BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-gpu-bmit-id", Shared: true}.Build()}.Build()}.Build(),
							},
							PullSecretSecret: privatev1.SecretLocalReference_builder{Id: "my-secret-id"}.Build(),
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetSpec().GetPullSecretSecret()).ToNot(BeNil())
				Expect(response.GetObject().GetSpec().GetPullSecretSecret().GetId()).To(Equal("my-secret-id"))
				Expect(response.GetObject().GetSpec().GetPullSecretSecret().GetName()).To(Equal("my-secret-name"))
			})

			It("Creates a cluster with pull_secret_secret reference by name", func() {
				response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
							NodeSets: map[string]*privatev1.ClusterNodeSet{
								"compute": privatev1.ClusterNodeSet_builder{Size: proto.Int32(3), BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-bmit-id", Shared: true}.Build()}.Build()}.Build(),
								"gpu":     privatev1.ClusterNodeSet_builder{Size: proto.Int32(1), BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-gpu-bmit-id", Shared: true}.Build()}.Build()}.Build(),
							},
							PullSecretSecret: privatev1.SecretLocalReference_builder{Name: "my-secret-name"}.Build(),
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetSpec().GetPullSecretSecret().GetId()).To(Equal("my-secret-id"))
				Expect(response.GetObject().GetSpec().GetPullSecretSecret().GetName()).To(Equal("my-secret-name"))
			})

			It("Rejects create when pull_secret_secret references a non-existent secret", func() {
				_, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
							NodeSets: map[string]*privatev1.ClusterNodeSet{
								"compute": privatev1.ClusterNodeSet_builder{Size: proto.Int32(3), BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-bmit-id", Shared: true}.Build()}.Build()}.Build(),
								"gpu":     privatev1.ClusterNodeSet_builder{Size: proto.Int32(1), BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-gpu-bmit-id", Shared: true}.Build()}.Build()}.Build(),
							},
							PullSecretSecret: privatev1.SecretLocalReference_builder{Id: "nonexistent-secret"}.Build(),
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("pull_secret_secret 'nonexistent-secret' not found"))
			})

			It("Rejects a directly supplied shared pull_secret_secret reference", func() {
				_, err := secretsDao.Create().SetObject(privatev1.Secret_builder{
					Id:   "shared-secret-direct-id",
					Type: privatev1.SecretType_SECRET_TYPE_PULL_SECRET,
					Metadata: privatev1.Metadata_builder{
						Name:   "shared-secret-direct",
						Tenant: auth.SharedTenant,
					}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				_, err = server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
							NodeSets: map[string]*privatev1.ClusterNodeSet{
								"compute": privatev1.ClusterNodeSet_builder{Size: proto.Int32(3), BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-bmit-id", Shared: true}.Build()}.Build()}.Build(),
								"gpu":     privatev1.ClusterNodeSet_builder{Size: proto.Int32(1), BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-gpu-bmit-id", Shared: true}.Build()}.Build()}.Build(),
							},
							PullSecretSecret: privatev1.SecretLocalReference_builder{Id: "shared-secret-direct-id"}.Build(),
						}.Build(),
						Status: privatev1.ClusterStatus_builder{Hub: "my-hub-id"}.Build(),
					}.Build(),
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("pull_secret_secret 'shared-secret-direct-id' not found"))
			})

			It("Updates a cluster with pull_secret_secret reference", func() {
				createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
							NodeSets: map[string]*privatev1.ClusterNodeSet{
								"compute": privatev1.ClusterNodeSet_builder{Size: proto.Int32(3), BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-bmit-id", Shared: true}.Build()}.Build()}.Build(),
								"gpu":     privatev1.ClusterNodeSet_builder{Size: proto.Int32(1), BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-gpu-bmit-id", Shared: true}.Build()}.Build()}.Build(),
							},
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				updateMask, err := fieldmaskpb.New(createResponse.GetObject(), "spec.pull_secret_secret")
				Expect(err).ToNot(HaveOccurred())

				updateResponse, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: createResponse.GetObject().GetId(),
						Spec: privatev1.ClusterSpec_builder{
							PullSecretSecret: privatev1.SecretLocalReference_builder{Id: "my-secret-id"}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: updateMask,
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(updateResponse.GetObject().GetSpec().GetPullSecretSecret().GetId()).To(Equal("my-secret-id"))
				Expect(updateResponse.GetObject().GetSpec().GetPullSecretSecret().GetName()).To(Equal("my-secret-name"))
			})

			It("Applies pull_secret_secret from template defaults", func() {
				templatesDao, err := dao.NewGenericDAO[*privatev1.ClusterTemplate]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = templatesDao.Create().
					SetObject(
						privatev1.ClusterTemplate_builder{
							Id: "template-with-secret-ref",
							Metadata: privatev1.Metadata_builder{
								Name:   "template-with-secret-ref-name",
								Tenant: testTenant,
							}.Build(),
							Title:       "Template with secret ref default",
							Description: "Template with pull_secret_secret in spec defaults",
							SpecDefaults: privatev1.ClusterTemplateSpecDefaults_builder{
								PullSecretSecret: privatev1.SecretLocalReference_builder{Id: "my-secret-id"}.Build(),
							}.Build(),
						}.Build(),
					).
					Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "template-with-secret-ref"}.Build(),
							NodeSets: map[string]*privatev1.ClusterNodeSet{
								"compute": privatev1.ClusterNodeSet_builder{Size: proto.Int32(3), BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-bmit-id", Shared: true}.Build()}.Build()}.Build(),
							},
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetSpec().GetPullSecretSecret()).ToNot(BeNil())
				Expect(response.GetObject().GetSpec().GetPullSecretSecret().GetId()).To(Equal("my-secret-id"))
			})

			It("inherits a canonical shared pull Secret when a tenant Secret has the same name", func() {
				_, err := secretsDao.Create().SetObject(privatev1.Secret_builder{
					Id:   "shared-pull-secret-id",
					Type: privatev1.SecretType_SECRET_TYPE_PULL_SECRET,
					Metadata: privatev1.Metadata_builder{
						Name:   "my-secret-name",
						Tenant: auth.SharedTenant,
					}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				templatesDao, err := dao.NewGenericDAO[*privatev1.ClusterTemplate]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = templatesDao.Create().SetObject(privatev1.ClusterTemplate_builder{
					Id: "shared-template-with-secret-ref",
					Metadata: privatev1.Metadata_builder{
						Name:   "shared-template-with-secret-ref",
						Tenant: auth.SharedTenant,
					}.Build(),
					Title:       "Shared template with pull Secret",
					Description: "Shared template with a canonical pull Secret reference",
					SpecDefaults: privatev1.ClusterTemplateSpecDefaults_builder{
						PullSecretSecret: privatev1.SecretLocalReference_builder{
							Id:   "shared-pull-secret-id",
							Name: "my-secret-name",
						}.Build(),
					}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{
								Id: "shared-template-with-secret-ref",
							}.Build(),
							NodeSets: map[string]*privatev1.ClusterNodeSet{
								"compute": privatev1.ClusterNodeSet_builder{Size: proto.Int32(3), BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-bmit-id", Shared: true}.Build()}.Build()}.Build(),
							},
						}.Build(),
						Status: privatev1.ClusterStatus_builder{Hub: "my-hub-id"}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetSpec().GetPullSecretSecret().GetId()).
					To(Equal("shared-pull-secret-id"))

				updateResponse, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id: response.GetObject().GetId(),
						Spec: privatev1.ClusterSpec_builder{
							PullSecretSecret: privatev1.SecretLocalReference_builder{
								Id:   "shared-pull-secret-id",
								Name: "my-secret-name",
							}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.pull_secret_secret"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(updateResponse.GetObject().GetSpec().GetPullSecretSecret().GetId()).
					To(Equal("shared-pull-secret-id"))
			})

			It("User-provided pull_secret_secret overrides the template default", func() {
				templatesDao, err := dao.NewGenericDAO[*privatev1.ClusterTemplate]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = templatesDao.Create().
					SetObject(
						privatev1.ClusterTemplate_builder{
							Id: "template-override-secret",
							Metadata: privatev1.Metadata_builder{
								Name:   "template-override-secret-name",
								Tenant: testTenant,
							}.Build(),
							Title:       "Template override test",
							Description: "Template with pull_secret_secret default",
							SpecDefaults: privatev1.ClusterTemplateSpecDefaults_builder{
								PullSecretSecret: privatev1.SecretLocalReference_builder{Id: "my-secret-id"}.Build(),
							}.Build(),
						}.Build(),
					).
					Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "template-override-secret"}.Build(),
							NodeSets: map[string]*privatev1.ClusterNodeSet{
								"compute": privatev1.ClusterNodeSet_builder{Size: proto.Int32(3), BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "acme-bmit-id", Shared: true}.Build()}.Build()}.Build(),
							},
							PullSecretSecret: privatev1.SecretLocalReference_builder{
								Id: "override-secret-id",
							}.Build(),
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "my-hub-id",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetSpec().GetPullSecretSecret().GetId()).To(Equal("override-secret-id"))
				Expect(response.GetObject().GetSpec().GetPullSecretSecret().GetName()).To(Equal("override-secret-name"))
			})
		})

		Describe("Default network_attachment population", func() {
			baseNodeSets := func() map[string]*privatev1.ClusterNodeSet {
				return map[string]*privatev1.ClusterNodeSet{
					"compute": privatev1.ClusterNodeSet_builder{
						Size: proto.Int32(3),
						BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{
							Id: "acme-bmit-id",
						}.Build()}.Build(),
					}.Build(),
				}
			}

			It("Populates omitted network_attachment from tenant defaults", func() {
				response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: "na-omit"}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
							NodeSets: baseNodeSets(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				attachment := response.GetObject().GetSpec().GetNetworkAttachment()
				Expect(attachment).ToNot(BeNil())
				Expect(attachment.GetSubnet().GetId()).To(Equal("tenant-default-subnet"))
				Expect(attachment.GetSecurityGroups()).To(HaveLen(1))
				Expect(attachment.GetSecurityGroups()[0].GetId()).To(Equal("tenant-default-sg"))
			})

			It("Populates empty network_attachment from tenant defaults", func() {
				response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: "na-empty"}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template:          privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
							NodeSets:          baseNodeSets(),
							NetworkAttachment: privatev1.ClusterNetworkAttachment_builder{}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				attachment := response.GetObject().GetSpec().GetNetworkAttachment()
				Expect(attachment).ToNot(BeNil())
				Expect(attachment.GetSubnet().GetId()).To(Equal("tenant-default-subnet"))
				Expect(attachment.GetSecurityGroups()).To(HaveLen(1))
				Expect(attachment.GetSecurityGroups()[0].GetId()).To(Equal("tenant-default-sg"))
			})

			It("Fills missing subnet and preserves supplied security_groups", func() {
				response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: "na-missing-subnet"}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
							NodeSets: baseNodeSets(),
							NetworkAttachment: privatev1.ClusterNetworkAttachment_builder{
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{
									privatev1.SecurityGroupLocalReference_builder{Id: "sg-2"}.Build(),
								},
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				attachment := response.GetObject().GetSpec().GetNetworkAttachment()
				Expect(attachment.GetSubnet().GetId()).To(Equal("tenant-default-subnet"))
				Expect(attachment.GetSecurityGroups()).To(HaveLen(1))
				Expect(attachment.GetSecurityGroups()[0].GetId()).To(Equal("sg-2"))
			})

			It("Fills empty security_groups on default-VN subnet and preserves subnet", func() {
				response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: "na-missing-sg"}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
							NodeSets: baseNodeSets(),
							NetworkAttachment: privatev1.ClusterNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: "subnet-1"}.Build(),
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				attachment := response.GetObject().GetSpec().GetNetworkAttachment()
				Expect(attachment.GetSubnet().GetId()).To(Equal("subnet-1"))
				Expect(attachment.GetSecurityGroups()).To(HaveLen(1))
				Expect(attachment.GetSecurityGroups()[0].GetId()).To(Equal("tenant-default-sg"))
			})

			It("Rejects multiple default VirtualNetworks as a configuration error", func() {
				vnDao, err := dao.NewGenericDAO[*privatev1.VirtualNetwork]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = vnDao.Create().SetObject(privatev1.VirtualNetwork_builder{
					Id: "second-default-vnet",
					Metadata: privatev1.Metadata_builder{
						Name: "second-default-vnet", Tenant: testTenant,
						Labels: map[string]string{defaultLabel: "true"},
					}.Build(),
					Status: privatev1.VirtualNetworkStatus_builder{
						State: privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_READY,
					}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				_, err = server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: "na-multiple-default-vnets"}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
							NodeSets: baseNodeSets(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
				Expect(err.Error()).To(ContainSubstring("multiple default VirtualNetwork resources found"))
			})

			It("Rejects multiple default Subnets as a configuration error", func() {
				subnetsDao, err := dao.NewGenericDAO[*privatev1.Subnet]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = subnetsDao.Create().SetObject(privatev1.Subnet_builder{
					Id: "second-default-subnet",
					Metadata: privatev1.Metadata_builder{
						Name: "second-default-subnet", Tenant: testTenant,
						Labels: map[string]string{defaultLabel: "true"},
					}.Build(),
					Spec: privatev1.SubnetSpec_builder{
						VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "test-vnet"}.Build(),
						Ipv4Cidr:       new("10.0.20.0/24"),
					}.Build(),
					Status: privatev1.SubnetStatus_builder{
						State: privatev1.SubnetState_SUBNET_STATE_READY,
					}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				_, err = server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: "na-multiple-default-subnets"}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
							NodeSets: baseNodeSets(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
				Expect(err.Error()).To(ContainSubstring("multiple default Subnet resources found"))
			})

			It("Rejects multiple default SecurityGroups on the default VirtualNetwork", func() {
				sgDao, err := dao.NewGenericDAO[*privatev1.SecurityGroup]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = sgDao.Create().SetObject(privatev1.SecurityGroup_builder{
					Id: "second-default-sg",
					Metadata: privatev1.Metadata_builder{
						Name: "second-default-sg", Tenant: testTenant,
						Labels: map[string]string{defaultLabel: "true"},
					}.Build(),
					Spec: privatev1.SecurityGroupSpec_builder{
						VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "test-vnet"}.Build(),
					}.Build(),
					Status: privatev1.SecurityGroupStatus_builder{
						State: privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY,
					}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				_, err = server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: "na-multiple-default-sgs"}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
							NodeSets: baseNodeSets(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
				Expect(err.Error()).To(ContainSubstring("multiple default SecurityGroup resources found"))
			})

			It("Rejects a default subnet on a different VirtualNetwork than the unique default", func() {
				const project = "project-inconsistent-network-defaults"
				projectsDao, err := dao.NewGenericDAO[*privatev1.Project]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = projectsDao.Create().SetObject(privatev1.Project_builder{
					Metadata: privatev1.Metadata_builder{Name: project, Tenant: testTenant}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				vnDao, err := dao.NewGenericDAO[*privatev1.VirtualNetwork]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				for _, vn := range []struct {
					id        string
					isDefault bool
				}{
					{id: "project-default-vn", isDefault: true},
					{id: "project-subnet-vn"},
				} {
					labels := map[string]string(nil)
					if vn.isDefault {
						labels = map[string]string{defaultLabel: "true"}
					}
					_, err = vnDao.Create().SetObject(privatev1.VirtualNetwork_builder{
						Id: vn.id,
						Metadata: privatev1.Metadata_builder{
							Name: vn.id, Tenant: testTenant, Project: project, Labels: labels,
						}.Build(),
						Status: privatev1.VirtualNetworkStatus_builder{
							State: privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_READY,
						}.Build(),
					}.Build()).Do(ctx)
					Expect(err).ToNot(HaveOccurred())
				}

				subnetsDao, err := dao.NewGenericDAO[*privatev1.Subnet]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = subnetsDao.Create().SetObject(privatev1.Subnet_builder{
					Id: "project-default-subnet",
					Metadata: privatev1.Metadata_builder{
						Name: "project-default-subnet", Tenant: testTenant, Project: project,
						Labels: map[string]string{defaultLabel: "true"},
					}.Build(),
					Spec: privatev1.SubnetSpec_builder{
						VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "project-subnet-vn"}.Build(),
						Ipv4Cidr:       new("10.2.0.0/24"),
					}.Build(),
					Status: privatev1.SubnetStatus_builder{
						State: privatev1.SubnetState_SUBNET_STATE_READY,
					}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				sgDao, err := dao.NewGenericDAO[*privatev1.SecurityGroup]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = sgDao.Create().SetObject(privatev1.SecurityGroup_builder{
					Id: "project-subnet-default-sg",
					Metadata: privatev1.Metadata_builder{
						Name: "project-subnet-default-sg", Tenant: testTenant, Project: project,
						Labels: map[string]string{defaultLabel: "true"},
					}.Build(),
					Spec: privatev1.SecurityGroupSpec_builder{
						VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "project-subnet-vn"}.Build(),
					}.Build(),
					Status: privatev1.SecurityGroupStatus_builder{
						State: privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY,
					}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				_, err = server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: "na-inconsistent-default-network", Project: project}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
							NodeSets: baseNodeSets(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
				Expect(err.Error()).To(ContainSubstring("tenant default networking is misconfigured"))
				Expect(err.Error()).ToNot(ContainSubstring("security_groups are required"))
			})

			It("Returns InvalidArgument when the required default VirtualNetwork is missing", func() {
				virtualNetwork, err := server.virtualNetworksDao.Get().SetId("test-vnet").Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				virtualNetwork.GetObject().GetMetadata().SetLabels(nil)
				_, err = server.virtualNetworksDao.Update().SetObject(virtualNetwork.GetObject()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				_, err = server.Create(ctx, newCaaSNodeSetCreateRequest("na-missing-default-vnet", baseNodeSets(), nil))
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(err.Error()).To(ContainSubstring("has no default VirtualNetwork"))
			})

			It("Rejects explicit and tenant-defaulted attachments without a NATGateway", func() {
				_, err := server.natGatewaysDao.Delete().SetId("test-nat-gateway").Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				requests := []struct {
					name       string
					attachment *privatev1.ClusterNetworkAttachment
				}{
					{
						name: "na-explicit-no-nat",
						attachment: privatev1.ClusterNetworkAttachment_builder{
							Subnet: privatev1.SubnetLocalReference_builder{Id: "subnet-1"}.Build(),
							SecurityGroups: []*privatev1.SecurityGroupLocalReference{
								privatev1.SecurityGroupLocalReference_builder{Id: "default-sg"}.Build(),
							},
						}.Build(),
					},
					{name: "na-defaulted-no-nat"},
				}
				for _, request := range requests {
					_, err := server.Create(ctx, newCaaSNodeSetCreateRequest(request.name, baseNodeSets(), request.attachment))
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
					Expect(err.Error()).To(ContainSubstring("does not have a READY NATGateway"))

					stored, listErr := server.List(ctx, privatev1.ClustersListRequest_builder{
						Filter: new(fmt.Sprintf("this.metadata.name == %q", request.name)),
					}.Build())
					Expect(listErr).ToNot(HaveOccurred())
					Expect(stored.GetItems()).To(BeEmpty())
				}
			})

			DescribeTable("Rejects creation unless the NATGateway is READY",
				func(state privatev1.NATGatewayState) {
					gateway, err := server.natGatewaysDao.Get().SetId("test-nat-gateway").Do(ctx)
					Expect(err).ToNot(HaveOccurred())
					gateway.GetObject().GetStatus().SetState(state)
					gateway.GetObject().GetStatus().SetStateTransitionTime(timestamppb.New(time.Now().Add(time.Second)))
					_, err = server.natGatewaysDao.Update().SetObject(gateway.GetObject()).Do(ctx)
					Expect(err).ToNot(HaveOccurred())

					_, err = server.Create(ctx, newCaaSNodeSetCreateRequest("na-nonready-nat", baseNodeSets(),
						privatev1.ClusterNetworkAttachment_builder{
							Subnet: privatev1.SubnetLocalReference_builder{Id: "subnet-1"}.Build(),
							SecurityGroups: []*privatev1.SecurityGroupLocalReference{
								privatev1.SecurityGroupLocalReference_builder{Id: "default-sg"}.Build(),
							},
						}.Build()))
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
					Expect(err.Error()).To(ContainSubstring("does not have a READY NATGateway"))
				},
				Entry("unspecified", privatev1.NATGatewayState_NAT_GATEWAY_STATE_UNSPECIFIED),
				Entry("pending", privatev1.NATGatewayState_NAT_GATEWAY_STATE_PENDING),
				Entry("failed", privatev1.NATGatewayState_NAT_GATEWAY_STATE_FAILED),
				Entry("deleting", privatev1.NATGatewayState_NAT_GATEWAY_STATE_DELETING),
			)

			It("Fills the tenant default security group for a Cluster in a project", func() {
				const project = "project-default-vn-without-subnet"
				projectsDao, err := dao.NewGenericDAO[*privatev1.Project]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = projectsDao.Create().SetObject(privatev1.Project_builder{
					Metadata: privatev1.Metadata_builder{Name: project, Tenant: testTenant}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: "na-tenant-default-sg-in-project", Project: project}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
							NodeSets: baseNodeSets(),
							NetworkAttachment: privatev1.ClusterNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: "tenant-default-subnet"}.Build(),
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				attachment := response.GetObject().GetSpec().GetNetworkAttachment()
				Expect(attachment.GetSubnet().GetId()).To(Equal("tenant-default-subnet"))
				Expect(attachment.GetSecurityGroups()).To(HaveLen(1))
				Expect(attachment.GetSecurityGroups()[0].GetId()).To(Equal("tenant-default-sg"))
			})

			It("Does not overwrite fully specified network_attachment", func() {
				response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: "na-full"}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
							NodeSets: baseNodeSets(),
							NetworkAttachment: privatev1.ClusterNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: "subnet-1"}.Build(),
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{
									privatev1.SecurityGroupLocalReference_builder{Id: "sg-2"}.Build(),
								},
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				attachment := response.GetObject().GetSpec().GetNetworkAttachment()
				Expect(attachment.GetSubnet().GetId()).To(Equal("subnet-1"))
				Expect(attachment.GetSecurityGroups()).To(HaveLen(1))
				Expect(attachment.GetSecurityGroups()[0].GetId()).To(Equal("sg-2"))
			})

			It("Rejects empty security_groups when subnet is not on the tenant default VirtualNetwork", func() {
				vnDao, err := dao.NewGenericDAO[*privatev1.VirtualNetwork]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = vnDao.Create().SetObject(privatev1.VirtualNetwork_builder{
					Id: "other-vnet",
					Metadata: privatev1.Metadata_builder{
						Name:   "other-vnet",
						Tenant: testTenant,
					}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				subnetsDao, err := dao.NewGenericDAO[*privatev1.Subnet]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = subnetsDao.Create().SetObject(privatev1.Subnet_builder{
					Id: "other-subnet",
					Metadata: privatev1.Metadata_builder{
						Name:   "other-subnet",
						Tenant: testTenant,
					}.Build(),
					Spec: privatev1.SubnetSpec_builder{
						VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: "other-vnet"}.Build(),
						Ipv4Cidr:       new("10.1.0.0/24"),
					}.Build(),
					Status: privatev1.SubnetStatus_builder{
						State: privatev1.SubnetState_SUBNET_STATE_READY,
					}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				_, err = server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: "na-non-default-vn"}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
							NodeSets: baseNodeSets(),
							NetworkAttachment: privatev1.ClusterNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: "other-subnet"}.Build(),
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("security_groups are required"))
				Expect(status.Message()).To(ContainSubstring("default VirtualNetwork"))
			})

			It("Rejects omitted network_attachment when no tenant default subnet exists", func() {
				subnetsDao, err := dao.NewGenericDAO[*privatev1.Subnet]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				subnetResponse, err := subnetsDao.Get().SetId("tenant-default-subnet").Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				subnetResponse.GetObject().GetMetadata().SetLabels(nil)
				_, err = subnetsDao.Update().SetObject(subnetResponse.GetObject()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				_, err = server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: "na-no-defaults"}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
							NodeSets: baseNodeSets(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("no tenant default subnet is available"))
			})

			It("Rejects cross-tenant subnet references", func() {
				const otherTenant = "other-tenant-cluster-na"
				const clusterID = "na-cross-tenant-subnet"
				createTenant(otherTenant)
				seedClusterTenantDefaultNetworking(ctx, otherTenant, "")
				otherSubnetID := "tenant-default-subnet-" + otherTenant

				response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id:       clusterID,
						Metadata: privatev1.Metadata_builder{Name: "na-cross-tenant"}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
							NodeSets: baseNodeSets(),
							NetworkAttachment: privatev1.ClusterNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: otherSubnetID}.Build(),
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{
									privatev1.SecurityGroupLocalReference_builder{Id: "sg-2"}.Build(),
								},
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				Expect(response).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("does not exist"))
				_, getErr := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: clusterID}.Build())
				Expect(grpcstatus.Code(getErr)).To(Equal(grpccodes.NotFound))
			})

			It("Rejects cross-tenant security group references without storing the Cluster", func() {
				const otherTenant = "other-tenant-cluster-na-sg"
				const clusterID = "na-cross-tenant-sg"
				createTenant(otherTenant)
				seedClusterTenantDefaultNetworking(ctx, otherTenant, "")
				otherSecurityGroupID := "tenant-default-sg-" + otherTenant

				response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id:       clusterID,
						Metadata: privatev1.Metadata_builder{Name: "na-cross-tenant-sg"}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
							NodeSets: baseNodeSets(),
							NetworkAttachment: privatev1.ClusterNetworkAttachment_builder{
								Subnet: privatev1.SubnetLocalReference_builder{Id: "tenant-default-subnet"}.Build(),
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{
									privatev1.SecurityGroupLocalReference_builder{Id: otherSecurityGroupID}.Build(),
								},
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				Expect(response).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
				Expect(status.Message()).To(ContainSubstring("does not exist"))

				_, getErr := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: clusterID}.Build())
				Expect(grpcstatus.Code(getErr)).To(Equal(grpccodes.NotFound))
			})
		})

		Describe("Fabric interface resolution from BareMetalInstanceType", func() {
			BeforeEach(func() {
				seedCaaSTestBareMetalInstanceType(ctx, "bmit-fabric-id", "bmit-fabric-name", auth.SharedTenant,
					[]*privatev1.BareMetalNetworkPortSpec{
						privatev1.BareMetalNetworkPortSpec_builder{Name: "mgmt-0", Role: "management"}.Build(),
						privatev1.BareMetalNetworkPortSpec_builder{Name: "data-0", Role: "fabric"}.Build(),
						privatev1.BareMetalNetworkPortSpec_builder{Name: "data-1", Role: "fabric"}.Build(),
					})
				seedCaaSTestBareMetalInstanceType(ctx, "bmit-no-fabric-id", "bmit-no-fabric-name", auth.SharedTenant,
					[]*privatev1.BareMetalNetworkPortSpec{
						privatev1.BareMetalNetworkPortSpec_builder{Name: "mgmt-0", Role: "management"}.Build(),
					})
			})

			It("Loads fabric hardware by ID without revalidating the reference name", func() {
				ref := privatev1.BareMetalInstanceTypeReference_builder{
					Id: "bmit-fabric-id", Name: "bmit-no-fabric-name", Shared: true,
				}.Build()
				cluster := newCaaSNodeSetCreateRequest("fabric-by-id", map[string]*privatev1.ClusterNodeSet{
					"compute": privatev1.ClusterNodeSet_builder{Size: proto.Int32(3), BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: ref}.Build()}.Build(),
				}, nil).GetObject()

				err := server.resolveFabricInterfaces(ctx, cluster)
				Expect(err).ToNot(HaveOccurred())
				Expect(cluster.GetSpec().GetNodeSets()["compute"].GetBareMetal().GetFabricInterface()).To(Equal("data-0"))
				Expect(ref.GetName()).To(Equal("bmit-no-fabric-name"))
			})

			It("Does not resolve a name-only fabric hardware reference", func() {
				cluster := newCaaSNodeSetCreateRequest("fabric-name-only", map[string]*privatev1.ClusterNodeSet{
					"compute": privatev1.ClusterNodeSet_builder{
						Size: proto.Int32(3),
						BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{
							Name: "bmit-fabric-name", Shared: true,
						}.Build()}.Build(),
					}.Build(),
				}, nil).GetObject()

				err := server.resolveFabricInterfaces(ctx, cluster)
				Expect(err).To(HaveOccurred())
				Expect(cluster.GetSpec().GetNodeSets()["compute"].GetBareMetal().GetFabricInterface()).To(BeEmpty())
			})

			It("Populates fabric_interface from the first fabric port", func() {
				response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: "fabric-happy"}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
							NodeSets: map[string]*privatev1.ClusterNodeSet{
								"compute": privatev1.ClusterNodeSet_builder{
									BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "bmit-fabric-id", Shared: true}.
										Build()}.Build(),
									Size: proto.Int32(3),
								}.Build(),
							},
							NetworkAttachment: privatev1.ClusterNetworkAttachment_builder{
								Subnet:         privatev1.SubnetLocalReference_builder{Id: "subnet-1"}.Build(),
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: "default-sg"}.Build()},
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response).ToNot(BeNil())
				nodeSet := response.GetObject().GetSpec().GetNodeSets()["compute"]
				Expect(nodeSet).ToNot(BeNil())
				// The first port with role=fabric is "data-0"
				Expect(nodeSet.GetBareMetal().GetFabricInterface()).To(Equal("data-0"))
			})

			It("Keeps fabric_interface when BMIT fabric ports change after Create", func() {
				response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: "fabric-immutable"}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
							NodeSets: map[string]*privatev1.ClusterNodeSet{
								"compute": privatev1.ClusterNodeSet_builder{
									BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{
										Id: "bmit-fabric-id", Shared: true,
									}.Build()}.Build(),
									Size: proto.Int32(3),
								}.Build(),
							},
							NetworkAttachment: privatev1.ClusterNetworkAttachment_builder{
								Subnet:         privatev1.SubnetLocalReference_builder{Id: "subnet-1"}.Build(),
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: "default-sg"}.Build()},
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetSpec().GetNodeSets()["compute"].GetBareMetal().GetFabricInterface()).To(Equal("data-0"))

				// Reorder BMIT ports so the first fabric port would now be data-1.
				bmitDao, err := dao.NewGenericDAO[*privatev1.BareMetalInstanceType]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				getResp, err := bmitDao.Get().SetId("bmit-fabric-id").Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				bmit := getResp.GetObject()
				bmit.GetSpec().GetHardware().SetNetworkPorts([]*privatev1.BareMetalNetworkPortSpec{
					privatev1.BareMetalNetworkPortSpec_builder{
						Name: "mgmt-0", Role: "management", Type: "Ethernet", Speed: "1Gbps",
					}.Build(),
					privatev1.BareMetalNetworkPortSpec_builder{
						Name: "data-1", Role: "fabric", Type: "Ethernet", Speed: "100Gbps",
					}.Build(),
					privatev1.BareMetalNetworkPortSpec_builder{
						Name: "data-0", Role: "fabric", Type: "Ethernet", Speed: "100Gbps",
					}.Build(),
				})
				_, err = bmitDao.Update().SetObject(bmit).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				getCluster, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{
					Id: response.GetObject().GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(getCluster.GetObject().GetSpec().GetNodeSets()["compute"].GetBareMetal().GetFabricInterface()).
					To(Equal("data-0"), "stored fabric_interface must not track later BMIT changes")
			})
			It("Returns FailedPrecondition when BMIT has no fabric port", func() {
				_, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: "fabric-missing"}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
							NodeSets: map[string]*privatev1.ClusterNodeSet{
								"compute": privatev1.ClusterNodeSet_builder{
									BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "bmit-no-fabric-id", Shared: true}.
										Build()}.Build(),
									Size: proto.Int32(3),
								}.Build(),
							},
							NetworkAttachment: privatev1.ClusterNetworkAttachment_builder{
								Subnet:         privatev1.SubnetLocalReference_builder{Id: "subnet-1"}.Build(),
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: "default-sg"}.Build()},
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				st, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(st.Code()).To(Equal(grpccodes.FailedPrecondition))
				Expect(st.Message()).To(ContainSubstring("no network port with role 'fabric'"))
			})

			It("Injects tenant defaults and resolves the wrapper-provided BMIT fabric when network_attachment is omitted", func() {
				created, err := server.Create(ctx, newCaaSNodeSetCreateRequest("default-network-ready",
					map[string]*privatev1.ClusterNodeSet{
						"compute": privatev1.ClusterNodeSet_builder{
							Size: proto.Int32(3),
							BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{
								Id: "acme-bmit-id", Shared: true,
							}.Build()}.Build(),
						}.Build(),
					}, nil))
				Expect(err).NotTo(HaveOccurred())
				attachment := created.GetObject().GetSpec().GetNetworkAttachment()
				Expect(attachment.GetSubnet().GetId()).To(Equal("tenant-default-subnet"))
				Expect(attachment.GetSecurityGroups()).To(HaveLen(1))
				Expect(attachment.GetSecurityGroups()[0].GetId()).To(Equal("tenant-default-sg"))
				nodeSet := created.GetObject().GetSpec().GetNodeSets()["compute"]
				Expect(nodeSet.GetBareMetal().GetInstanceType().GetId()).To(Equal("acme-bmit-id"))
				Expect(nodeSet.GetBareMetal().GetFabricInterface()).To(Equal("data-0"))
			})

			It("Rejects an omitted network attachment when tenant defaults are not ready", func() {
				seedReadyDefaultNetworking(testTenant, 0)
				tenantDao := fixtureDAO[*privatev1.Tenant]()
				tenantResponse, err := tenantDao.Get().SetId(testTenant).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				tenant := tenantResponse.GetObject()
				tenant.GetStatus().SetConditions([]*privatev1.TenantCondition{
					privatev1.TenantCondition_builder{
						Type:    privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY,
						Status:  privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
						Reason:  proto.String("ResourcesPending"),
						Message: proto.String(tenantDefaultNetworkingPendingDetail),
					}.Build(),
				})
				_, err = tenantDao.Update().SetObject(tenant).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				By("rejecting the omitted attachment while the readiness reads False")
				const name = "default-network-not-ready"
				response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: name}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(response).To(BeNil())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
				Expect(grpcstatus.Convert(err).Message()).To(Equal(tenantDefaultNetworkingPendingMessage))

				listed, err := server.List(ctx, privatev1.ClustersListRequest_builder{
					Filter: new(fmt.Sprintf("this.metadata.name == %q", name)),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(listed.GetTotal()).To(BeZero(), "a rejected Cluster Create must not persist the Cluster")

				By("storing a complete explicit attachment despite the not-ready defaults")
				created, err := server.Create(ctx, newCaaSNodeSetCreateRequest("explicit-network-after-readiness-reset",
					map[string]*privatev1.ClusterNodeSet{
						"compute": privatev1.ClusterNodeSet_builder{
							Size: proto.Int32(3),
							BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{
								Id: "bmit-fabric-id", Shared: true,
							}.Build()}.Build(),
						}.Build(),
					}, privatev1.ClusterNetworkAttachment_builder{
						Subnet:         privatev1.SubnetLocalReference_builder{Id: "subnet-1"}.Build(),
						SecurityGroups: []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: "default-sg"}.Build()},
					}.Build()))
				Expect(err).ToNot(HaveOccurred())
				Expect(created).ToNot(BeNil())
				Expect(created.GetObject().GetId()).ToNot(BeEmpty())
				storedAttachment := created.GetObject().GetSpec().GetNetworkAttachment()
				Expect(storedAttachment.GetSubnet().GetId()).To(Equal("subnet-1"))
				Expect(storedAttachment.GetSecurityGroups()).To(HaveLen(1))
				Expect(storedAttachment.GetSecurityGroups()[0].GetId()).To(Equal("default-sg"))
			})

			It("Resolves tenant defaults when provider networking is disabled", func() {
				server.settings.ProvisioningEnabled = false
				_, err := server.natGatewaysDao.Delete().SetId("test-nat-gateway").Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				defaults := seedReadyDefaultNetworking(testTenant, 0)

				response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: "networking-disabled"}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "osac.templates.ocp_small"}.Build(),
							NodeSets: map[string]*privatev1.ClusterNodeSet{
								"compute": privatev1.ClusterNodeSet_builder{
									BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{
										Id: "bmit-fabric-id", Shared: true,
									}.Build()}.Build(),
									Size: proto.Int32(3),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())

				Expect(err).NotTo(HaveOccurred())
				Expect(response.GetObject().GetSpec().GetAutoExternalIpAttachment()).To(BeTrue())
				networkAttachment := response.GetObject().GetSpec().GetNetworkAttachment()
				Expect(networkAttachment.GetSubnet().GetId()).To(Equal(defaults.subnetID))
				Expect(networkAttachment.GetSecurityGroups()).To(HaveLen(1))
				Expect(networkAttachment.GetSecurityGroups()[0].GetId()).To(Equal(defaults.securityGroupID))
				Expect(response.GetObject().GetSpec().GetNodeSets()["compute"].GetBareMetal().GetFabricInterface()).To(Equal("data-0"))
				autoIPs, err := server.externalIPDao.List().SetFilter(fmt.Sprintf(
					"this.metadata.labels['%s'] == '%s'", autoCreatedForLabel, response.GetObject().GetId(),
				)).Do(ctx)
				Expect(err).NotTo(HaveOccurred())
				Expect(autoIPs.GetItems()).To(BeEmpty())
			})

			It("Selects the first fabric port when multiple exist", func() {
				response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{Name: "fabric-multi"}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
							NodeSets: map[string]*privatev1.ClusterNodeSet{
								"compute": privatev1.ClusterNodeSet_builder{
									BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "bmit-fabric-id", Shared: true}.
										Build()}.Build(),
									Size: proto.Int32(3),
								}.Build(),
							},
							NetworkAttachment: privatev1.ClusterNetworkAttachment_builder{
								Subnet:         privatev1.SubnetLocalReference_builder{Id: "subnet-1"}.Build(),
								SecurityGroups: []*privatev1.SecurityGroupLocalReference{privatev1.SecurityGroupLocalReference_builder{Id: "default-sg"}.Build()},
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response).ToNot(BeNil())
				nodeSet := response.GetObject().GetSpec().GetNodeSets()["compute"]
				Expect(nodeSet).ToNot(BeNil())
				// bmit-fabric-id has mgmt-0 (management), data-0 (fabric), data-1 (fabric)
				// The first fabric port should be selected: "data-0"
				Expect(nodeSet.GetBareMetal().GetFabricInterface()).To(Equal("data-0"))
			})

		})

		Describe("controller-reported endpoint validation", func() {
			type endpointField struct {
				path string
				set  func(*privatev1.ClusterStatus, string)
				get  func(*privatev1.ClusterStatus) string
			}

			fields := []endpointField{
				{
					path: "status.api_endpoint",
					set:  func(status *privatev1.ClusterStatus, value string) { status.SetApiEndpoint(value) },
					get:  func(status *privatev1.ClusterStatus) string { return status.GetApiEndpoint() },
				},
				{
					path: "status.ingress_endpoint",
					set:  func(status *privatev1.ClusterStatus, value string) { status.SetIngressEndpoint(value) },
					get:  func(status *privatev1.ClusterStatus) string { return status.GetIngressEndpoint() },
				},
			}

			invalidValues := []struct {
				name  string
				value string
			}{
				{name: "IPv6", value: "2001:db8::1"},
				{name: "IPv4-mapped IPv6", value: "::ffff:192.0.2.1"},
				{name: "malformed address", value: "not-an-ip"},
				{name: "non-canonical address", value: "192.000.2.1"},
				{name: "CIDR suffix", value: "192.0.2.1/32"},
			}

			newCluster := func(name string, status *privatev1.ClusterStatus) *privatev1.Cluster {
				return privatev1.Cluster_builder{
					Id:       uuid.New(),
					Metadata: privatev1.Metadata_builder{Name: name}.Build(),
					Spec: privatev1.ClusterSpec_builder{
						Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
					}.Build(),
					Status: status,
				}.Build()
			}

			It("accepts empty and canonical IPv4 endpoints on Create and Update", func() {
				status := privatev1.ClusterStatus_builder{
					ApiEndpoint:     "192.0.2.10",
					IngressEndpoint: "192.0.2.11",
				}.Build()
				object := newCluster("endpoint-valid-"+uuid.New()[24:32], status)
				createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{Object: object}.Build())
				Expect(err).ToNot(HaveOccurred())
				id := createResponse.GetObject().GetId()
				DeferCleanup(func() {
					_, deleteErr := server.Delete(ctx, privatev1.ClustersDeleteRequest_builder{Id: id}.Build())
					Expect(deleteErr).ToNot(HaveOccurred())
				})

				for _, field := range fields {
					By("accepting canonical IPv4 for " + field.path)
					updateStatus := privatev1.ClusterStatus_builder{}.Build()
					field.set(updateStatus, "198.51.100.9")
					updateResponse, updateErr := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
						Object:     privatev1.Cluster_builder{Id: id, Status: updateStatus}.Build(),
						UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{field.path}},
					}.Build())
					Expect(updateErr).ToNot(HaveOccurred())
					Expect(field.get(updateResponse.GetObject().GetStatus())).To(Equal("198.51.100.9"))
				}

				// An empty value is valid while the provisioning controller has not discovered a VIP.
				emptyCluster := newCluster("endpoint-empty-"+uuid.New()[24:32], privatev1.ClusterStatus_builder{}.Build())
				emptyResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{Object: emptyCluster}.Build())
				Expect(err).ToNot(HaveOccurred())
				DeferCleanup(func() {
					_, deleteErr := server.Delete(ctx, privatev1.ClustersDeleteRequest_builder{Id: emptyResponse.GetObject().GetId()}.Build())
					Expect(deleteErr).ToNot(HaveOccurred())
				})
			})

			It("rejects invalid endpoints before Create persistence", func() {
				for _, field := range fields {
					for _, invalid := range invalidValues {
						By("rejecting " + invalid.name + " for " + field.path)
						status := privatev1.ClusterStatus_builder{}.Build()
						field.set(status, invalid.value)
						object := newCluster("endpoint-invalid-"+uuid.New()[24:32], status)
						id := object.GetId()
						_, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{Object: object}.Build())
						if err == nil {
							_, deleteErr := server.Delete(ctx, privatev1.ClustersDeleteRequest_builder{Id: id}.Build())
							Expect(deleteErr).ToNot(HaveOccurred())
							Fail("Create accepted " + invalid.name + " for " + field.path)
						}

						errStatus, ok := grpcstatus.FromError(err)
						Expect(ok).To(BeTrue())
						Expect(errStatus.Code()).To(Equal(grpccodes.InvalidArgument))
						Expect(err.Error()).To(ContainSubstring(field.path))
						Expect(err.Error()).To(ContainSubstring("canonical IPv4"))

						_, getErr := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: id}.Build())
						getStatus, getOK := grpcstatus.FromError(getErr)
						Expect(getOK).To(BeTrue())
						Expect(getStatus.Code()).To(Equal(grpccodes.NotFound))
					}
				}
			})

			It("rejects invalid endpoint updates without changing stored status", func() {
				object := newCluster("endpoint-update-"+uuid.New()[24:32], privatev1.ClusterStatus_builder{
					ApiEndpoint:     "192.0.2.10",
					IngressEndpoint: "192.0.2.11",
				}.Build())
				createResponse, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{Object: object}.Build())
				Expect(err).ToNot(HaveOccurred())
				id := createResponse.GetObject().GetId()
				DeferCleanup(func() {
					_, deleteErr := server.Delete(ctx, privatev1.ClustersDeleteRequest_builder{Id: id}.Build())
					Expect(deleteErr).ToNot(HaveOccurred())
				})

				By("rejecting an invalid endpoint in a full-object update")
				fullObjectResponse, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: id}.Build())
				Expect(err).ToNot(HaveOccurred())
				fullObject := fullObjectResponse.GetObject()
				fullObject.GetStatus().SetApiEndpoint("2001:db8::9")
				_, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{Object: fullObject}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(err.Error()).To(ContainSubstring("status.api_endpoint"))
				Expect(err.Error()).To(ContainSubstring("canonical IPv4"))
				storedResponse, err := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: id}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(storedResponse.GetObject().GetStatus().GetApiEndpoint()).To(Equal("192.0.2.10"))

				for _, field := range fields {
					for _, invalid := range invalidValues {
						By("rejecting " + invalid.name + " for " + field.path)
						updateStatus := privatev1.ClusterStatus_builder{}.Build()
						field.set(updateStatus, invalid.value)
						_, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
							Object:     privatev1.Cluster_builder{Id: id, Status: updateStatus}.Build(),
							UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{field.path}},
						}.Build())
						errStatus, ok := grpcstatus.FromError(err)
						Expect(ok).To(BeTrue())
						Expect(errStatus.Code()).To(Equal(grpccodes.InvalidArgument))
						Expect(err.Error()).To(ContainSubstring(field.path))
						Expect(err.Error()).To(ContainSubstring("canonical IPv4"))

						getResponse, getErr := server.Get(ctx, privatev1.ClustersGetRequest_builder{Id: id}.Build())
						Expect(getErr).ToNot(HaveOccurred())
						Expect(field.get(getResponse.GetObject().GetStatus())).To(
							Equal(map[string]string{
								"status.api_endpoint":     "192.0.2.10",
								"status.ingress_endpoint": "192.0.2.11",
							}[field.path]))
					}

					By("accepting an empty endpoint for " + field.path)
					updateStatus := privatev1.ClusterStatus_builder{}.Build()
					field.set(updateStatus, "")
					_, err = server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
						Object:     privatev1.Cluster_builder{Id: id, Status: updateStatus}.Build(),
						UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{field.path}},
					}.Build())
					Expect(err).ToNot(HaveOccurred())
				}

			})
		})

		Describe("Cluster SSH key reference", func() {
			seedSSHKeySecretInProject := func(name string, tenant string, project string, secretType privatev1.SecretType, data map[string][]byte) *privatev1.Secret {
				GinkgoHelper()
				secretsDao, err := dao.NewGenericDAO[*privatev1.Secret]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				created, err := secretsDao.Create().SetObject(privatev1.Secret_builder{
					Metadata: privatev1.Metadata_builder{Name: name, Tenant: tenant, Project: project}.Build(),
					Type:     secretType,
					Data:     data,
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				return created.GetObject()
			}

			seedSSHKeySecret := func(name string, tenant string, secretType privatev1.SecretType, data map[string][]byte) *privatev1.Secret {
				GinkgoHelper()
				return seedSSHKeySecretInProject(name, tenant, "", secretType, data)
			}

			createCluster := func(sshKey *privatev1.SecretReference) (*privatev1.Cluster, error) {
				GinkgoHelper()
				response, err := server.Create(ctx, privatev1.ClustersCreateRequest_builder{
					Object: privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.New()[24:32]),
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my-template-id"}.Build(),
							SshKey:   sshKey,
						}.Build(),
						Status: privatev1.ClusterStatus_builder{Hub: "my-hub-id"}.Build(),
					}.Build(),
				}.Build())
				if err != nil {
					return nil, err
				}
				return response.GetObject(), nil
			}

			updateClusterSSHKey := func(id string, sshKey *privatev1.SecretReference, paths ...string) (*privatev1.Cluster, error) {
				GinkgoHelper()
				if len(paths) == 0 {
					paths = []string{"spec.ssh_key"}
				}
				response, err := server.Update(ctx, privatev1.ClustersUpdateRequest_builder{
					Object: privatev1.Cluster_builder{
						Id:   id,
						Spec: privatev1.ClusterSpec_builder{SshKey: sshKey}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: paths},
				}.Build())
				if err != nil {
					return nil, err
				}
				return response.GetObject(), nil
			}

			It("canonicalizes a named SSH key Secret and stores no key material", func() {
				secret := seedSSHKeySecret(
					fmt.Sprintf("cluster-key-%s", uuid.New()[24:32]),
					testTenant,
					privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
					map[string][]byte{"public_key": []byte(testSSHPublicKey)},
				)

				object, err := createCluster(privatev1.SecretReference_builder{
					Name: secret.GetMetadata().GetName(), Tenant: testTenant,
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(object.GetSpec().GetSshKey().GetId()).To(Equal(secret.GetId()))
				Expect(object.GetSpec().GetSshKey().GetName()).To(Equal(secret.GetMetadata().GetName()))
				Expect(object.GetSpec().GetSshKey().GetTenant()).To(BeEmpty())
				Expect(object.GetSpec().GetSshKey().GetShared()).To(BeFalse())

				encoded, err := protojson.Marshal(object)
				Expect(err).ToNot(HaveOccurred())
				Expect(string(encoded)).NotTo(ContainSubstring(testSSHPublicKey))
			})

			It("canonicalizes an SSH key Secret selected by ID", func() {
				secret := seedSSHKeySecret(
					fmt.Sprintf("cluster-key-id-%s", uuid.New()[24:32]),
					testTenant,
					privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
					map[string][]byte{"public_key": []byte(testSSHPublicKey)},
				)

				object, err := createCluster(privatev1.SecretReference_builder{Id: secret.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(object.GetSpec().GetSshKey().GetId()).To(Equal(secret.GetId()))
			})

			It("resolves Cluster SSH-key references from any tenant project", func() {
				projects, err := dao.NewGenericDAO[*privatev1.Project]().
					SetLogger(logger).SetTenancyLogic(tenancy).Build()
				Expect(err).ToNot(HaveOccurred())
				for _, project := range []string{"cluster-key-project", "cluster-key-other-project"} {
					_, err = projects.Create().SetObject(privatev1.Project_builder{
						Id:       project,
						Metadata: privatev1.Metadata_builder{Name: project, Tenant: testTenant}.Build(),
					}.Build()).Do(ctx)
					Expect(err).ToNot(HaveOccurred())
				}

				keyName := fmt.Sprintf("cluster-cross-project-key-%s", uuid.New()[24:32])
				rootSecret := seedSSHKeySecret(keyName, testTenant,
					privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
					map[string][]byte{"public_key": []byte(testSSHPublicKey)})
				projectSecret := seedSSHKeySecretInProject(keyName, testTenant, "cluster-key-project",
					privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
					map[string][]byte{"public_key": []byte(testSSHPublicKey)})
				otherSecret := seedSSHKeySecretInProject(keyName, testTenant, "cluster-key-other-project",
					privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
					map[string][]byte{"public_key": []byte(testSSHPublicKey)})
				Expect(rootSecret.GetId()).NotTo(Equal(projectSecret.GetId()))
				Expect(projectSecret.GetId()).NotTo(Equal(otherSecret.GetId()))

				By("selecting the named key from the tenant's default project")
				object, err := createCluster(privatev1.SecretReference_builder{Name: keyName}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(object.GetSpec().GetSshKey().GetId()).To(Equal(rootSecret.GetId()))

				By("selecting the named key from an explicit project of the tenant")
				object, err = createCluster(privatev1.SecretReference_builder{
					Name: keyName, Project: "cluster-key-other-project",
				}.Build())
				Expect(err).ToNot(HaveOccurred(),
					"an explicit project may differ from the cluster's own project")
				Expect(object.GetSpec().GetSshKey().GetId()).To(Equal(otherSecret.GetId()))
				Expect(object.GetSpec().GetSshKey().GetProject()).To(Equal("cluster-key-other-project"))
				Expect(projectSecret.GetId()).NotTo(Equal(otherSecret.GetId()),
					"the explicit project selector must win over the default project's same-name key")
			})

			It("rejects an SSH key reference without id or name", func() {
				_, err := createCluster(privatev1.SecretReference_builder{}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("must specify id or name"))
			})

			It("rejects a shared SSH key Secret reference", func() {
				secret := seedSSHKeySecret(
					fmt.Sprintf("cluster-shared-key-%s", uuid.New()[24:32]),
					auth.SharedTenant,
					privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
					map[string][]byte{"public_key": []byte(testSSHPublicKey)},
				)

				_, err := createCluster(privatev1.SecretReference_builder{Id: secret.GetId(), Shared: true}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("must be tenant-scoped"))
			})

			It("rejects a cross-tenant SSH key Secret reference", func() {
				tenantsDao, err := dao.NewGenericDAO[*privatev1.Tenant]().
					SetLogger(logger).SetTenancyLogic(tenancy).Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = tenantsDao.Create().SetObject(privatev1.Tenant_builder{
					Id:       "other-tenant",
					Metadata: privatev1.Metadata_builder{Name: "other-tenant", Tenant: "other-tenant"}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				secret := seedSSHKeySecret(
					fmt.Sprintf("cluster-other-key-%s", uuid.New()[24:32]),
					"other-tenant",
					privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
					map[string][]byte{"public_key": []byte(testSSHPublicKey)},
				)

				_, err = createCluster(privatev1.SecretReference_builder{Id: secret.GetId()}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
				Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("not found or is not visible"))
			})

			It("rejects an SSH key reference with an explicit non-owner tenant", func() {
				tenantsDao, err := dao.NewGenericDAO[*privatev1.Tenant]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = tenantsDao.Create().SetObject(privatev1.Tenant_builder{
					Id:       "ssh-key-selected-tenant",
					Metadata: privatev1.Metadata_builder{Name: "ssh-key-selected-tenant", Tenant: "ssh-key-selected-tenant"}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				keyName := fmt.Sprintf("cluster-selected-tenant-key-%s", uuid.New()[24:32])
				ownerSecret := seedSSHKeySecret(
					keyName,
					testTenant,
					privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
					map[string][]byte{"public_key": []byte(testSSHPublicKey)},
				)
				selectedSecret := seedSSHKeySecret(
					keyName,
					"ssh-key-selected-tenant",
					privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
					map[string][]byte{"public_key": []byte(testSSHPublicKey)},
				)
				Expect(ownerSecret.GetId()).NotTo(Equal(selectedSecret.GetId()))

				for _, reference := range []*privatev1.SecretReference{
					privatev1.SecretReference_builder{Id: ownerSecret.GetId(), Tenant: "ssh-key-selected-tenant"}.Build(),
					privatev1.SecretReference_builder{Name: keyName, Tenant: "ssh-key-selected-tenant"}.Build(),
				} {
					_, err = createCluster(reference)
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
					Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("not found or is not visible"))
				}
			})

			It("rejects a missing SSH key Secret reference", func() {
				_, err := createCluster(privatev1.SecretReference_builder{Name: "no-such-key"}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
				Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("not found or is not visible"))
			})

			DescribeTable("rejects unusable SSH key Secrets without exposing material",
				func(secretType privatev1.SecretType, data map[string][]byte, messagePart string) {
					secret := seedSSHKeySecret(
						fmt.Sprintf("cluster-bad-key-%s", uuid.New()[24:32]),
						testTenant,
						secretType,
						data,
					)

					_, err := createCluster(privatev1.SecretReference_builder{Id: secret.GetId()}.Build())
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
					Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring(messagePart))
					Expect(err.Error()).NotTo(ContainSubstring(testSSHPublicKey))
				},
				Entry("wrong type", privatev1.SecretType_SECRET_TYPE_USER_DATA, map[string][]byte{"userdata": []byte("#cloud-config")}, "type"),
				Entry("missing public key entry", privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY, nil, "public_key"),
				Entry("malformed OpenSSH data", privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY, map[string][]byte{"public_key": []byte("not-a-key")}, "invalid OpenSSH public key"),
			)

			It("rejects changing the SSH key reference", func() {
				secretA := seedSSHKeySecret(
					fmt.Sprintf("cluster-ready-a-%s", uuid.New()[24:32]),
					testTenant, privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
					map[string][]byte{"public_key": []byte(testSSHPublicKey)},
				)
				secretB := seedSSHKeySecret(
					fmt.Sprintf("cluster-ready-b-%s", uuid.New()[24:32]),
					testTenant, privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
					map[string][]byte{"public_key": []byte(testSSHPublicKey)},
				)

				object, err := createCluster(privatev1.SecretReference_builder{Id: secretA.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())

				_, err = updateClusterSSHKey(object.GetId(), privatev1.SecretReference_builder{Id: secretB.GetId()}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("ssh_key is immutable"))
			})

			It("keeps a stale reference on unrelated updates after the Secret was deleted", func() {
				secret := seedSSHKeySecret(
					fmt.Sprintf("cluster-stale-%s", uuid.New()[24:32]),
					testTenant, privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
					map[string][]byte{"public_key": []byte(testSSHPublicKey)})

				object, err := createCluster(privatev1.SecretReference_builder{Id: secret.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())

				secretsDao, err := dao.NewGenericDAO[*privatev1.Secret]().
					SetLogger(logger).SetTenancyLogic(tenancy).Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = secretsDao.Delete().SetId(secret.GetId()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				updated, err := updateClusterSSHKey(object.GetId(), nil, "spec.version")
				Expect(err).ToNot(HaveOccurred())
				Expect(updated.GetSpec().GetSshKey()).NotTo(BeNil())
				Expect(updated.GetSpec().GetSshKey().GetId()).To(Equal(secret.GetId()))
			})

		})
	})
})
