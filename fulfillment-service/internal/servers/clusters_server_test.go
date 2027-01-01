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
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// publicClusterCreationFixture supplies request-owned NodeSets for tests of
// unrelated public fields that previously used template hardware defaults, and
// runs the reference interceptor before calling the public handler.
type publicClusterCreationFixture struct {
	*ClustersServer
	singleNodeSet bool
}

func (s *publicClusterCreationFixture) Create(ctx context.Context, request *publicv1.ClustersCreateRequest) (*publicv1.ClustersCreateResponse, error) {
	request = proto.Clone(request).(*publicv1.ClustersCreateRequest)
	if spec := request.GetObject().GetSpec(); spec != nil && spec.GetTemplate() != nil && spec.GetNodeSets() == nil {
		spec = request.GetObject().GetSpec()
		if spec.GetTemplate().GetId() == "my_bmit_template" || spec.GetTemplate().GetName() == "test-bmit-template" {
			spec.SetNodeSets(map[string]*publicv1.ClusterNodeSet{"workers": publicv1.ClusterNodeSet_builder{
				Size: proto.Int32(3), BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "bmit_standard", Tenant: "shared"}.Build()}.Build(),
			}.Build()})
		} else {
			nodeSets := map[string]*publicv1.ClusterNodeSet{
				"compute": publicv1.ClusterNodeSet_builder{Size: proto.Int32(3), BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "bmit_standard", Tenant: "shared"}.Build()}.Build()}.Build(),
			}
			if !s.singleNodeSet {
				nodeSets["gpu"] = publicv1.ClusterNodeSet_builder{Size: proto.Int32(1), BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "bmit_gpu", Tenant: "shared"}.Build()}.Build()}.Build()
			}
			spec.SetNodeSets(nodeSets)
		}
	}
	if err := s.resolveNodeSetReferences(ctx, request.GetObject().GetSpec().GetNodeSets()); err != nil {
		return nil, err
	}
	return s.ClustersServer.Create(ctx, request)
}

func (s *publicClusterCreationFixture) Update(ctx context.Context, request *publicv1.ClustersUpdateRequest) (*publicv1.ClustersUpdateResponse, error) {
	request = proto.Clone(request).(*publicv1.ClustersUpdateRequest)
	if err := s.resolveNodeSetReferences(ctx, request.GetObject().GetSpec().GetNodeSets()); err != nil {
		return nil, err
	}
	return s.ClustersServer.Update(ctx, request)
}

func (s *publicClusterCreationFixture) resolveNodeSetReferences(ctx context.Context, nodeSets map[string]*publicv1.ClusterNodeSet) error {
	request := publicv1.ClustersCreateRequest_builder{
		Object: publicv1.Cluster_builder{
			Spec: publicv1.ClusterSpec_builder{NodeSets: nodeSets}.Build(),
		}.Build(),
	}.Build()
	return resolveClusterNodeSetReferencesForTest(ctx, request, publicv1.Clusters_Create_FullMethodName)
}

var _ = Describe("Clusters server", func() {
	BeforeEach(func() {
		// Put a context into the subject:
		ctx = auth.ContextWithSubject(
			ctx,
			&auth.Subject{
				User:    auth.SystemTenant,
				Tenants: auth.AllTenants,
			},
		)
	})

	Describe("Creation", func() {
		It("Can be built if all the required parameters are set", func() {
			server, err := NewClustersServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(server).ToNot(BeNil())
		})

		It("Fails if logger is not set", func() {
			server, err := NewClustersServer().
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(MatchError("logger is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if attribution logic is not set", func() {
			server, err := NewClustersServer().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(MatchError("attribution logic is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if tenancy logic is not set", func() {
			server, err := NewClustersServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				Build()
			Expect(err).To(MatchError("tenancy logic is mandatory"))
			Expect(server).To(BeNil())
		})

	})

	Describe("Behaviour", func() {
		var server *publicClusterCreationFixture

		makeAny := func(m proto.Message) *anypb.Any {
			a, err := anypb.New(m)
			Expect(err).ToNot(HaveOccurred())
			return a
		}

		BeforeEach(func() {
			var err error
			seedReadyDefaultNetworkingWithNAT(testTenant)

			// Create the server:
			publicServer, buildErr := NewClustersServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(buildErr).ToNot(HaveOccurred())
			server = &publicClusterCreationFixture{ClustersServer: publicServer}

			// Create the templates DAO:
			templatesDao, err := dao.NewGenericDAO[*privatev1.ClusterTemplate]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// Create the bare metal instance types DAO:
			bmitDao, err := dao.NewGenericDAO[*privatev1.BareMetalInstanceType]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// Create bare metal instance types:
			_, err = bmitDao.Create().
				SetObject(
					privatev1.BareMetalInstanceType_builder{
						Id: "bmit_standard",
						Metadata: privatev1.Metadata_builder{
							Name:   "test-bmit-standard",
							Tenant: auth.SharedTenant,
						}.Build(),
						Spec: privatev1.BareMetalInstanceTypeSpec_builder{
							Hardware: privatev1.BareMetalHardwareSpec_builder{
								NetworkPorts: []*privatev1.BareMetalNetworkPortSpec{
									privatev1.BareMetalNetworkPortSpec_builder{
										Name: "data-0",
										Role: "fabric",
									}.Build(),
									privatev1.BareMetalNetworkPortSpec_builder{
										Name: "mgmt-0",
										Role: "management",
									}.Build(),
								},
							}.Build(),
						}.Build(),
					}.Build(),
				).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			_, err = bmitDao.Create().
				SetObject(
					privatev1.BareMetalInstanceType_builder{
						Id: "bmit_no_fabric",
						Metadata: privatev1.Metadata_builder{
							Name:   "test-bmit-no-fabric",
							Tenant: auth.SharedTenant,
						}.Build(),
						Spec: privatev1.BareMetalInstanceTypeSpec_builder{
							Hardware: privatev1.BareMetalHardwareSpec_builder{
								NetworkPorts: []*privatev1.BareMetalNetworkPortSpec{
									privatev1.BareMetalNetworkPortSpec_builder{
										Name: "mgmt-0",
										Role: "management",
									}.Build(),
								},
							}.Build(),
						}.Build(),
					}.Build(),
				).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			_, err = bmitDao.Create().
				SetObject(
					privatev1.BareMetalInstanceType_builder{
						Id: "bmit_gpu",
						Metadata: privatev1.Metadata_builder{
							Name:   "test-bmit-gpu",
							Tenant: auth.SharedTenant,
						}.Build(),
						Spec: privatev1.BareMetalInstanceTypeSpec_builder{
							Hardware: privatev1.BareMetalHardwareSpec_builder{
								NetworkPorts: []*privatev1.BareMetalNetworkPortSpec{
									privatev1.BareMetalNetworkPortSpec_builder{
										Name: "data-0",
										Role: "fabric",
									}.Build(),
								},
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
						Id:          "my_template",
						Title:       "My template",
						Description: "My template",
						Metadata: privatev1.Metadata_builder{
							Name:   "test-template",
							Tenant: testTenant,
						}.Build(),
					}.Build(),
				).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			// Create a template that has been deleted. Note that we add a finalizer to ensure that it will
			// not be completely deleted and archived, as we will use it to verify that clusters can't be
			// created using deleted templates.
			_, err = templatesDao.Create().
				SetObject(
					privatev1.ClusterTemplate_builder{
						Id:          "my_deleted_template",
						Title:       "My deleted template",
						Description: "My deleted template",
						Metadata: privatev1.Metadata_builder{
							Name:       "test-deleted-template",
							Finalizers: []string{"a"},
							Tenant:     testTenant,
						}.Build(),
					}.Build(),
				).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			_, err = templatesDao.Delete().
				SetId("my_deleted_template").
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			// Create a template with parameters:
			_, err = templatesDao.Create().
				SetObject(
					privatev1.ClusterTemplate_builder{
						Id:          "my_with_parameters",
						Title:       "My with parameters",
						Description: "My with parameters.",
						Metadata: privatev1.Metadata_builder{
							Name:   "test-template-params",
							Tenant: testTenant,
						}.Build(),
						Parameters: []*privatev1.ClusterTemplateParameterDefinition{
							privatev1.ClusterTemplateParameterDefinition_builder{
								Name:        "my_required_bool",
								Title:       "My required bool",
								Description: "My required bool.",
								Required:    true,
								Type:        "type.googleapis.com/google.protobuf.BoolValue",
							}.Build(),
							privatev1.ClusterTemplateParameterDefinition_builder{
								Name:        "my_optional_string",
								Title:       "My optional string",
								Description: "My optional string.",
								Required:    false,
								Type:        "type.googleapis.com/google.protobuf.StringValue",
								Default:     makeAny(wrapperspb.String("my value")),
							}.Build(),
						},
					}.Build(),
				).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			// Create a template with bare metal instance types:
			_, err = templatesDao.Create().
				SetObject(
					privatev1.ClusterTemplate_builder{
						Id:          "my_bmit_template",
						Title:       "My BMI template",
						Description: "Template using bare metal instance types",
						Metadata: privatev1.Metadata_builder{
							Name:   "test-bmit-template",
							Tenant: auth.SharedTenant,
						}.Build(),
					}.Build(),
				).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())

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
			seedAddOnOperator(ctx, "published-operator-id", "published-operator", true)
			seedAddOnOperator(ctx, "unpublished-operator-id", "unpublished-operator", false)
		})

		Describe("catalog add-on operator selections", func() {
			const (
				defaultID    = "published-operator-id"
				selectedID   = "selected-catalog-operator"
				dependencyID = "selected-catalog-dependency"
			)

			selectOperator := func(id string) *publicv1.AddOnOperatorReferenceList {
				return publicv1.AddOnOperatorReferenceList_builder{
					Items: []*publicv1.AddOnOperatorReference{publicv1.AddOnOperatorReference_builder{Id: id}.Build()},
				}.Build()
			}

			newOrder := func(locked bool, selection *publicv1.AddOnOperatorReferenceList) *publicv1.ClustersCreateRequest {
				GinkgoHelper()
				catalogItems, err := dao.NewGenericDAO[*privatev1.ClusterCatalogItem]().
					SetLogger(logger).SetTenancyLogic(tenancy).Build()
				Expect(err).ToNot(HaveOccurred())
				defaults := privatev1.AddOnOperatorReferenceList_builder{
					Items: []*privatev1.AddOnOperatorReference{privatev1.AddOnOperatorReference_builder{Id: defaultID}.Build()},
				}.Build()
				policy := &privatev1.AddOnOperatorReferenceListFieldPolicy{}
				if locked {
					policy.SetLocked(defaults)
				} else {
					policy.SetEditable(privatev1.EditableAddOnOperatorReferenceList_builder{DefaultValue: defaults}.Build())
				}
				item, err := catalogItems.Create().SetObject(privatev1.ClusterCatalogItem_builder{
					Metadata:  privatev1.Metadata_builder{Name: "operator-offering", Tenant: testTenant}.Build(),
					Title:     "Operator offering",
					Published: true,
					Template:  privatev1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
					Fields:    privatev1.ClusterCatalogItemFields_builder{AddOnOperators: policy}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				return publicv1.ClustersCreateRequest_builder{
					Object: publicv1.Cluster_builder{
						Id:       uuid.NewString(),
						Metadata: publicv1.Metadata_builder{Name: "operator-order"}.Build(),
						Spec: publicv1.ClusterSpec_builder{
							CatalogItem:    publicv1.ClusterCatalogItemReference_builder{Id: item.GetObject().GetId()}.Build(),
							AddOnOperators: selection,
							NodeSets: map[string]*publicv1.ClusterNodeSet{
								"compute": publicv1.ClusterNodeSet_builder{
									Size: proto.Int32(3),
									BareMetal: publicv1.ClusterBareMetalWorkers_builder{
										InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "bmit_standard", Tenant: "shared"}.Build(),
									}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build()
			}

			BeforeEach(func() {
				seedAddOnOperator(ctx, dependencyID, dependencyID, true)
				operator := newTestAddOnOperator(selectedID, selectedID, true)
				operator.SetDependencies([]*privatev1.AddOnOperatorLocalReference{
					privatev1.AddOnOperatorLocalReference_builder{Id: dependencyID}.Build(),
				})
				seedAddOnOperatorObject(ctx, operator)
			})

			DescribeTable("persists the resolved selection through public Create and Get",
				func(locked bool, selection *publicv1.AddOnOperatorReferenceList, wantIDs []string) {
					request := newOrder(locked, selection)
					created, err := server.Create(ctx, request)
					Expect(err).ToNot(HaveOccurred())
					Expect(created.GetObject().GetId()).To(Equal(request.GetObject().GetId()))
					Expect(created.GetObject().GetSpec().HasAddOnOperators()).To(BeTrue())
					expectAddOnOperatorIDs(created.GetObject().GetSpec().GetAddOnOperators().GetItems(), wantIDs)
					stored, err := server.Get(ctx, publicv1.ClustersGetRequest_builder{Id: created.GetObject().GetId()}.Build())
					Expect(err).ToNot(HaveOccurred())
					Expect(stored.GetObject().GetSpec().HasAddOnOperators()).To(BeTrue())
					expectAddOnOperatorIDs(stored.GetObject().GetSpec().GetAddOnOperators().GetItems(), wantIDs)
				},
				Entry("uses the default when omitted", false, nil, []string{defaultID}),
				Entry("keeps an explicit empty selection", false, &publicv1.AddOnOperatorReferenceList{}, []string{}),
				Entry("replaces the default and expands dependencies", false, selectOperator(selectedID), []string{selectedID, dependencyID}),
				Entry("uses the locked list when omitted", true, nil, []string{defaultID}),
			)

			DescribeTable("rejects an invalid public selection without storing a cluster",
				func(locked bool, selection *publicv1.AddOnOperatorReferenceList, field string) {
					request := newOrder(locked, selection)
					created, err := server.Create(ctx, request)
					Expect(created).To(BeNil())
					expectAddOnOperatorFieldViolation(err, field)
					_, err = server.Get(ctx, publicv1.ClustersGetRequest_builder{Id: request.GetObject().GetId()}.Build())
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
				},
				Entry("explicit empty override of a locked list", true, &publicv1.AddOnOperatorReferenceList{}, "spec.add_on_operators"),
				Entry("unpublished operator in an editable list", false, selectOperator("unpublished-operator-id"), "spec.add_on_operators.items[0]"),
			)
		})

		It("rejects reserved metadata on public create", func() {
			response, err := server.ClustersServer.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Labels: map[string]string{"admin.osac.openshift.io/managed": "true"},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(response).To(BeNil())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(grpcstatus.Convert(err).Message()).To(Equal(reservedMetadataError))
		})

		It("rejects reserved metadata outside the public update mask", func() {
			response, err := server.ClustersServer.Update(ctx, publicv1.ClustersUpdateRequest_builder{
				Object: publicv1.Cluster_builder{
					Id: "cluster-with-reserved-metadata",
					Metadata: publicv1.Metadata_builder{
						Labels: map[string]string{"admin.osac.openshift.io/managed": "true"},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.description"}},
			}.Build())
			Expect(response).To(BeNil())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(grpcstatus.Convert(err).Message()).To(Equal(reservedMetadataError))
		})

		It("resolves a published add-on operator reference during public create", func() {
			response, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
						AddOnOperators: publicv1.AddOnOperatorReferenceList_builder{
							Items: []*publicv1.AddOnOperatorReference{
								publicv1.AddOnOperatorReference_builder{Name: "published-operator", Tenant: "shared"}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetSpec().GetAddOnOperators().GetItems()[0].GetId()).To(Equal("published-operator-id"))
		})

		It("rejects an unpublished add-on operator during public create", func() {
			_, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
						AddOnOperators: publicv1.AddOnOperatorReferenceList_builder{
							Items: []*publicv1.AddOnOperatorReference{
								publicv1.AddOnOperatorReference_builder{Tenant: "shared", Name: "unpublished-operator"}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			expectAddOnOperatorFieldViolation(err, "spec.add_on_operators.items[0]")
			Expect(status.Message()).To(ContainSubstring("not found"))
		})

		It("rejects a published add-on operator with an unpublished dependency during public create", func() {
			dependency := newTestAddOnOperator("unpublished-dependency-id", "unpublished-dependency", false)
			seedAddOnOperatorObject(ctx, dependency)
			root := newTestAddOnOperator("published-root-id", "published-root", true)
			root.SetDependencies([]*privatev1.AddOnOperatorLocalReference{
				privatev1.AddOnOperatorLocalReference_builder{Id: dependency.GetId()}.Build(),
			})
			seedAddOnOperatorObject(ctx, root)

			_, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
						AddOnOperators: publicv1.AddOnOperatorReferenceList_builder{
							Items: []*publicv1.AddOnOperatorReference{
								publicv1.AddOnOperatorReference_builder{Tenant: "shared", Name: root.GetMetadata().GetName()}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			expectAddOnOperatorFieldViolation(err, "spec.add_on_operators.items[0]")
			Expect(status.Message()).To(ContainSubstring("not found"))
		})

		It("rejects a deleted add-on operator as not found during public create", func() {
			seedAddOnOperator(ctx, "deleted-operator-id", "deleted-operator", true)
			operatorDao, err := dao.NewGenericDAO[*privatev1.AddOnOperator]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = operatorDao.Delete().SetId("deleted-operator-id").Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{Name: fmt.Sprintf("test-%s", uuid.NewString()[:8])}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
						AddOnOperators: publicv1.AddOnOperatorReferenceList_builder{
							Items: []*publicv1.AddOnOperatorReference{
								publicv1.AddOnOperatorReference_builder{Tenant: "shared", Name: "deleted-operator"}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			expectAddOnOperatorFieldViolation(err, "spec.add_on_operators.items[0]")
			Expect(grpcstatus.Convert(err).Message()).To(ContainSubstring("not found"))
		})

		DescribeTable("rejects shared tenant creation through the public wrapper",
			func(tenant string) {
				adminTenancy, err := auth.NewDefaultTenancyLogic().SetLogger(logger).Build()
				Expect(err).ToNot(HaveOccurred())
				publicServer, err := NewClustersServer().SetLogger(logger).
					SetAttributionLogic(attribution).SetTenancyLogic(adminTenancy).Build()
				Expect(err).ToNot(HaveOccurred())
				seedClusterVersion(ctx, privatev1.ClusterVersion_builder{
					Id:       "shared-version-id",
					Metadata: privatev1.Metadata_builder{Name: "shared-version", Tenant: auth.SharedTenant}.Build(),
					Spec: privatev1.ClusterVersionSpec_builder{
						Version: "4.18.0", Image: "quay.io/openshift-release-dev/ocp-release:4.18.0-multi",
						Enabled: proto.Bool(true), State: privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_ACTIVE,
					}.Build(),
				}.Build())
				name := fmt.Sprintf("shared-cluster-%s", uuid.NewString()[:8])
				request := publicv1.ClustersCreateRequest_builder{
					Object: publicv1.Cluster_builder{
						Metadata: publicv1.Metadata_builder{Name: name, Tenant: tenant}.Build(),
						Spec: publicv1.ClusterSpec_builder{
							Template: publicv1.ClusterTemplateReference_builder{Id: "my_bmit_template", Tenant: "shared"}.Build(),
							Version:  publicv1.ClusterVersionReference_builder{Id: "shared-version-id", Tenant: "shared"}.Build(),
							NodeSets: map[string]*publicv1.ClusterNodeSet{
								"workers": publicv1.ClusterNodeSet_builder{
									Size: proto.Int32(1),
									BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{
										Id: "bmit_standard", Name: "test-bmit-standard", Tenant: "shared",
									}.Build()}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build()
				original := proto.Clone(request)
				response, err := publicServer.Create(ctx, request)
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.PermissionDenied))
				Expect(grpcstatus.Convert(err).Message()).To(Equal("objects cannot be placed in the 'shared' tenant"))
				Expect(response).To(BeNil())
				Expect(proto.Equal(request, original)).To(BeTrue())
				listed, err := publicServer.List(ctx, publicv1.ClustersListRequest_builder{
					Filter: new(fmt.Sprintf("this.metadata.name == %q", name)),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(listed.GetTotal()).To(BeZero())
			},
			Entry("explicit shared tenant", auth.SharedTenant),
			Entry("administrator default shared tenant", ""),
		)

		It("Creates object", func() {
			response, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response).ToNot(BeNil())
			object := response.GetObject()
			Expect(object).ToNot(BeNil())
			Expect(object.GetId()).ToNot(BeEmpty())

			var upgradeGate *publicv1.ClusterCondition
			for _, condition := range object.GetStatus().GetConditions() {
				if condition.GetType() == publicv1.ClusterConditionType_CLUSTER_CONDITION_TYPE_UPGRADE_ADMISSIBLE {
					upgradeGate = condition
				}
			}
			Expect(upgradeGate).ToNot(BeNil())
			Expect(upgradeGate.GetStatus()).To(Equal(publicv1.ConditionStatus_CONDITION_STATUS_FALSE))
			Expect(upgradeGate.GetReason()).To(Equal("AwaitingReadiness"))
		})

		It("Drops a caller-supplied status on create", func() {
			// The insert is not checked by the metering source contract, so a spoofed state
			// with a future transition time must never reach the stored object as a
			// fabricated fact.
			response, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
					}.Build(),
					Status: publicv1.ClusterStatus_builder{
						State: publicv1.ClusterState_CLUSTER_STATE_READY,
						StateTransitionTime: timestamppb.New(
							time.Now().Add(24 * time.Hour)),
						Conditions: []*publicv1.ClusterCondition{
							publicv1.ClusterCondition_builder{
								Type:   publicv1.ClusterConditionType_CLUSTER_CONDITION_TYPE_UPGRADE_ADMISSIBLE,
								Status: publicv1.ConditionStatus_CONDITION_STATUS_TRUE,
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := response.GetObject()
			Expect(object.GetStatus().GetState()).To(
				Equal(publicv1.ClusterState_CLUSTER_STATE_UNSPECIFIED))
			Expect(object.GetStatus().GetStateTransitionTime()).To(BeNil())

			var upgradeGate *publicv1.ClusterCondition
			for _, condition := range object.GetStatus().GetConditions() {
				if condition.GetType() == publicv1.ClusterConditionType_CLUSTER_CONDITION_TYPE_UPGRADE_ADMISSIBLE {
					upgradeGate = condition
				}
			}
			Expect(upgradeGate).ToNot(BeNil())
			Expect(upgradeGate.GetStatus()).To(Equal(publicv1.ConditionStatus_CONDITION_STATUS_FALSE))
		})

		It("Doesn't create object without template", func() {
			response, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(response).To(BeNil())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(Equal("template is mandatory"))
		})

		It("Takes default node sets from template", func() {
			response, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := response.GetObject()
			nodeSets := object.GetSpec().GetNodeSets()
			Expect(nodeSets).To(HaveKey("compute"))
			computeNodeSet := nodeSets["compute"]
			Expect(computeNodeSet.GetBareMetal().GetInstanceType().GetId()).To(Equal("bmit_standard"))
			Expect(computeNodeSet.GetBareMetal().GetInstanceType().GetName()).To(Equal("test-bmit-standard"))
			Expect(computeNodeSet.GetSize()).To(BeNumerically("==", 3))
			Expect(nodeSets).To(HaveKey("gpu"))
			gpuNodeSet := nodeSets["gpu"]
			Expect(gpuNodeSet.GetBareMetal().GetInstanceType().GetId()).To(Equal("bmit_gpu"))
			Expect(gpuNodeSet.GetBareMetal().GetInstanceType().GetName()).To(Equal("test-bmit-gpu"))
			Expect(gpuNodeSet.GetSize()).To(BeNumerically("==", 1))
		})

		It("Accepts an additional node set with a valid bare metal instance type", func() {
			response, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
						NodeSets: map[string]*publicv1.ClusterNodeSet{
							"junk": publicv1.ClusterNodeSet_builder{
								BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "bmit_standard", Tenant: "shared"}.Build()}.Build(),
								Size:      proto.Int32(1000),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			nodeSets := response.GetObject().GetSpec().GetNodeSets()
			Expect(nodeSets).To(HaveLen(1))
			Expect(nodeSets["junk"].GetBareMetal().GetInstanceType().GetId()).To(Equal("bmit_standard"))
			Expect(nodeSets["junk"].GetBareMetal().GetInstanceType().GetName()).To(Equal("test-bmit-standard"))
			Expect(nodeSets["junk"].GetSize()).To(Equal(int32(1000)))
		})

		It("Rejects node set with zero size", func() {
			response, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
						NodeSets: map[string]*publicv1.ClusterNodeSet{
							"compute": publicv1.ClusterNodeSet_builder{
								BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "bmit_standard", Tenant: "shared"}.Build()}.Build(),
								Size:      proto.Int32(0),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(response).To(BeNil())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(Equal(
				"node_sets: size for node set 'compute' should be greater than zero, but it is 0",
			))
		})

		It("Rejects node set with negative size", func() {
			response, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
						NodeSets: map[string]*publicv1.ClusterNodeSet{
							"compute": publicv1.ClusterNodeSet_builder{
								BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "bmit_standard", Tenant: "shared"}.Build()}.Build(),
								Size:      proto.Int32(-1),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(response).To(BeNil())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(Equal(
				"node_sets: size for node set 'compute' should be greater than zero, but it is -1",
			))
		})

		It("Accepts node set with explicit size", func() {
			response, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
						NodeSets: map[string]*publicv1.ClusterNodeSet{
							"compute": publicv1.ClusterNodeSet_builder{
								BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "bmit_standard", Tenant: "shared"}.Build()}.Build(),
								Size:      proto.Int32(1000),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := response.GetObject()
			nodeSets := object.GetSpec().GetNodeSets()
			Expect(nodeSets).To(HaveKey("compute"))
			nodeSet := nodeSets["compute"]
			Expect(nodeSet.GetSize()).To(BeNumerically("==", 1000))
		})

		It("Accepts multiple node sets with explicit size", func() {
			response, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
						NodeSets: map[string]*publicv1.ClusterNodeSet{
							"compute": publicv1.ClusterNodeSet_builder{
								BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "bmit_standard", Tenant: "shared"}.Build()}.Build(),
								Size:      proto.Int32(30),
							}.Build(),
							"gpu": publicv1.ClusterNodeSet_builder{
								BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "bmit_gpu", Tenant: "shared"}.Build()}.Build(),
								Size:      proto.Int32(10),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := response.GetObject()
			nodeSets := object.GetSpec().GetNodeSets()
			Expect(nodeSets).To(HaveKey("compute"))
			computeNodeSet := nodeSets["compute"]
			Expect(computeNodeSet.GetSize()).To(BeNumerically("==", 30))
			Expect(nodeSets).To(HaveKey("gpu"))
			gpuNodeSet := nodeSets["gpu"]
			Expect(gpuNodeSet.GetSize()).To(BeNumerically("==", 10))
		})

		It("Uses exactly the supplied node-set map", func() {
			response, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
						NodeSets: map[string]*publicv1.ClusterNodeSet{
							"compute": publicv1.ClusterNodeSet_builder{
								BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "bmit_standard", Tenant: "shared"}.Build()}.Build(),
								Size:      proto.Int32(30),
							}.Build(),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := response.GetObject()
			nodeSets := object.GetSpec().GetNodeSets()
			Expect(nodeSets).To(HaveKey("compute"))
			computeNodeSet := nodeSets["compute"]
			Expect(computeNodeSet.GetSize()).To(BeNumerically("==", 30))
			Expect(nodeSets).To(HaveLen(1))
		})

		It("Rejects template that has been deleted", func() {
			response, err := server.Create(
				ctx,
				publicv1.ClustersCreateRequest_builder{
					Object: publicv1.Cluster_builder{
						Metadata: publicv1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: publicv1.ClusterSpec_builder{
							Template: publicv1.ClusterTemplateReference_builder{Id: "my_deleted_template"}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
			)
			Expect(err).To(HaveOccurred())
			Expect(response).To(BeNil())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(Equal(
				"template 'my_deleted_template' has been deleted",
			))
		})

		It("Doesn't create object if there are missing required template parameters", func() {
			response, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_with_parameters"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(response).To(BeNil())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(Equal(
				"parameter 'my_required_bool' of template 'my_with_parameters' is mandatory",
			))
		})

		It("Doesn't create object if one parameter doesn't exist in the template", func() {
			response, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_with_parameters"}.Build(),
						TemplateParameters: map[string]*anypb.Any{
							"junk": makeAny(wrapperspb.Int32(123)),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(response).To(BeNil())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(Equal(
				"template parameter 'junk' doesn't exist, valid values for template " +
					"'my_with_parameters' are 'my_optional_string' and 'my_required_bool'",
			))
		})

		It("Doesn't create object if two parameters don't exist in the template", func() {
			response, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_with_parameters"}.Build(),
						TemplateParameters: map[string]*anypb.Any{
							"junk1": makeAny(wrapperspb.Int32(123)),
							"junk2": makeAny(wrapperspb.Int32(123)),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(response).To(BeNil())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(Equal(
				"template parameters 'junk1' and 'junk2' don't exist, valid values for template " +
					"'my_with_parameters' are 'my_optional_string' and 'my_required_bool'",
			))
		})

		It("Doesn't create object if parameter type doesn't match the template", func() {
			response, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_with_parameters"}.Build(),
						TemplateParameters: map[string]*anypb.Any{
							"my_required_bool": makeAny(wrapperspb.Int32(123)),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(response).To(BeNil())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(Equal(
				"type of parameter 'my_required_bool' of template 'my_with_parameters' should be " +
					"'type.googleapis.com/google.protobuf.BoolValue', but it is " +
					"'type.googleapis.com/google.protobuf.Int32Value'",
			))
		})

		It("Takes default values of parameters from the template", func() {
			response, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_with_parameters"}.Build(),
						TemplateParameters: map[string]*anypb.Any{
							"my_required_bool": makeAny(wrapperspb.Bool(true)),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := response.GetObject()
			templateParameters := object.GetSpec().GetTemplateParameters()

			parameterValue := templateParameters["my_required_bool"]
			Expect(parameterValue).ToNot(BeNil())
			boolValue := &wrapperspb.BoolValue{}
			err = anypb.UnmarshalTo(parameterValue, boolValue, proto.UnmarshalOptions{})
			Expect(err).ToNot(HaveOccurred())
			Expect(boolValue.GetValue()).To(BeTrue())

			parameterValue = templateParameters["my_optional_string"]
			Expect(parameterValue).ToNot(BeNil())
			stringValue := &wrapperspb.StringValue{}
			err = anypb.UnmarshalTo(parameterValue, stringValue, proto.UnmarshalOptions{})
			Expect(err).ToNot(HaveOccurred())
			Expect(stringValue.GetValue()).To(Equal("my value"))
		})

		It("Allows overriding of default values of template parameters", func() {
			response, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_with_parameters"}.Build(),
						TemplateParameters: map[string]*anypb.Any{
							"my_required_bool":   makeAny(wrapperspb.Bool(false)),
							"my_optional_string": makeAny(wrapperspb.String("your value")),
						},
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := response.GetObject()
			templateParameters := object.GetSpec().GetTemplateParameters()
			parameterValue := templateParameters["my_optional_string"]
			Expect(parameterValue).ToNot(BeNil())
			stringValue := &wrapperspb.StringValue{}
			err = anypb.UnmarshalTo(parameterValue, stringValue, proto.UnmarshalOptions{})
			Expect(err).ToNot(HaveOccurred())
			Expect(stringValue.GetValue()).To(Equal("your value"))
		})

		It("List objects", func() {
			// Create a few objects:
			const count = 10
			for range count {
				_, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
					Object: publicv1.Cluster_builder{
						Metadata: publicv1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: publicv1.ClusterSpec_builder{
							Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			}

			// List the objects:
			response, err := server.List(ctx, publicv1.ClustersListRequest_builder{}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response).ToNot(BeNil())
			items := response.GetItems()
			Expect(items).To(HaveLen(count))
		})

		It("List objects with limit", func() {
			// Create a few objects:
			const count = 10
			for range count {
				_, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
					Object: publicv1.Cluster_builder{
						Metadata: publicv1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: publicv1.ClusterSpec_builder{
							Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			}

			// List the objects:
			response, err := server.List(ctx, publicv1.ClustersListRequest_builder{
				Limit: new(int32(1)),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetSize()).To(BeNumerically("==", 1))
		})

		It("List objects with offset", func() {
			// Create a few objects:
			const count = 10
			for range count {
				_, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
					Object: publicv1.Cluster_builder{
						Metadata: publicv1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: publicv1.ClusterSpec_builder{
							Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			}

			// List the objects:
			response, err := server.List(ctx, publicv1.ClustersListRequest_builder{
				Offset: new(int32(1)),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetSize()).To(BeNumerically("==", count-1))
		})

		It("List objects with filter", func() {
			// Create a few objects:
			const count = 10
			var objects []*publicv1.Cluster
			for range count {
				response, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
					Object: publicv1.Cluster_builder{
						Metadata: publicv1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: publicv1.ClusterSpec_builder{
							Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				objects = append(objects, response.GetObject())
			}

			// List the objects:
			for _, object := range objects {
				response, err := server.List(ctx, publicv1.ClustersListRequest_builder{
					Filter: new(fmt.Sprintf("this.id == '%s'", object.GetId())),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetSize()).To(BeNumerically("==", 1))
				Expect(response.GetItems()[0].GetId()).To(Equal(object.GetId()))
			}
		})

		It("Get object", func() {
			// Create the object:
			createResponse, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			// Get it:
			getResponse, err := server.Get(ctx, publicv1.ClustersGetRequest_builder{
				Id: createResponse.GetObject().GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(proto.Equal(createResponse.GetObject(), getResponse.GetObject())).To(BeTrue())
		})

		It("Returns not found error when getting object that doesn't exist", func() {
			response, err := server.Get(ctx, publicv1.ClustersGetRequest_builder{
				Id: "does-not-exist",
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(response).To(BeNil())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.NotFound))
		})

		It("Update object", func() {
			// Create the object:
			createResponse, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: "test-cluster",
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()
			name := object.GetMetadata().GetName()
			// Update the object:
			updateResponse, err := server.Update(ctx, publicv1.ClustersUpdateRequest_builder{
				Object: publicv1.Cluster_builder{
					Id:       object.GetId(),
					Metadata: publicv1.Metadata_builder{Name: name}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						NodeSets: map[string]*publicv1.ClusterNodeSet{
							"compute": publicv1.ClusterNodeSet_builder{
								BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "bmit_standard", Tenant: "shared"}.Build()}.Build(),
								Size:      proto.Int32(4),
							}.Build(),
						},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.node_sets"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object = updateResponse.GetObject()
			nodeSet := object.GetSpec().GetNodeSets()["compute"]
			Expect(nodeSet.GetBareMetal().GetInstanceType().GetId()).To(Equal("bmit_standard"))
			Expect(nodeSet.GetBareMetal().GetInstanceType().GetName()).To(Equal("test-bmit-standard"))
			Expect(nodeSet.GetSize()).To(BeNumerically("==", 4))

			// Get and verify:
			getResponse, err := server.Get(ctx, publicv1.ClustersGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object = getResponse.GetObject()
			nodeSet = object.GetSpec().GetNodeSets()["compute"]
			Expect(nodeSet.GetBareMetal().GetInstanceType().GetId()).To(Equal("bmit_standard"))
			Expect(nodeSet.GetBareMetal().GetInstanceType().GetName()).To(Equal("test-bmit-standard"))
			Expect(nodeSet.GetSize()).To(BeNumerically("==", 4))
		})

		It("Ignores changes to the status when an object is updated", func() {
			// Create the object:
			createResponse, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: "test-cluster",
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()
			name := object.GetMetadata().GetName()
			// Try to update the status while changing an independent mutable field:
			updateResponse, err := server.Update(ctx, publicv1.ClustersUpdateRequest_builder{
				Object: publicv1.Cluster_builder{
					Id: object.GetId(),
					Metadata: publicv1.Metadata_builder{
						Name:   name,
						Labels: map[string]string{"test": "value"},
					}.Build(),
					Status: publicv1.ClusterStatus_builder{
						ApiUrl:     "https://my.api.com",
						ConsoleUrl: "https://my.console.com",
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object = updateResponse.GetObject()
			Expect(object.GetStatus().GetApiUrl()).To(BeEmpty())
			Expect(object.GetStatus().GetConsoleUrl()).To(BeEmpty())

			// Get the response and verify that the status hasn't been updated:
			getResponse, err := server.Get(ctx, publicv1.ClustersGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object = getResponse.GetObject()
			Expect(object.GetStatus().GetApiUrl()).To(BeEmpty())
			Expect(object.GetStatus().GetConsoleUrl()).To(BeEmpty())
		})

		It("Ignores changes to status on an unmasked update with network attachment preserved", func() {
			createResponse, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{Name: "test-unmasked-status-update"}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			object := proto.Clone(createResponse.GetObject()).(*publicv1.Cluster)
			originalAttachment := proto.Clone(object.GetSpec().GetNetworkAttachment()).(*publicv1.ClusterNetworkAttachment)
			object.GetMetadata().SetLabels(map[string]string{"test": "unmasked-update"})
			object.SetStatus(publicv1.ClusterStatus_builder{
				ApiUrl:     "https://forged.api",
				ConsoleUrl: "https://forged.console",
			}.Build())

			updateResponse, err := server.Update(ctx, publicv1.ClustersUpdateRequest_builder{
				Object: object,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updateResponse.GetObject().GetMetadata().GetLabels()).To(HaveKeyWithValue("test", "unmasked-update"))
			Expect(proto.Equal(updateResponse.GetObject().GetSpec().GetNetworkAttachment(), originalAttachment)).To(BeTrue())
			Expect(updateResponse.GetObject().GetStatus().GetApiUrl()).To(BeEmpty())
			Expect(updateResponse.GetObject().GetStatus().GetConsoleUrl()).To(BeEmpty())

			getResponse, err := server.Get(ctx, publicv1.ClustersGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(proto.Equal(getResponse.GetObject().GetSpec().GetNetworkAttachment(), originalAttachment)).To(BeTrue())
			Expect(getResponse.GetObject().GetStatus().GetApiUrl()).To(BeEmpty())
			Expect(getResponse.GetObject().GetStatus().GetConsoleUrl()).To(BeEmpty())
		})

		It("persists DELETING in public Delete, Get and List through late feedback and retries", func() {
			// Create the object:
			createResponse, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: "test-cluster",
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			// The private controller adds its finalizer before provisioning and feeds back READY.
			getRequest := privatev1.ClustersGetRequest_builder{Id: object.GetId()}.Build()
			stored, err := server.private.Get(ctx, getRequest)
			Expect(err).NotTo(HaveOccurred())
			ready := stored.GetObject()
			ready.GetMetadata().SetFinalizers([]string{"test-cleanup"})
			ready.SetStatus(privatev1.ClusterStatus_builder{
				State:               privatev1.ClusterState_CLUSTER_STATE_READY,
				StateTransitionTime: timestamppb.New(time.Now().Add(-time.Minute).Truncate(time.Second)),
			}.Build())
			readyResponse, err := server.private.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: ready,
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
					"metadata.finalizers", "status.state", "status.state_transition_time",
				}},
			}.Build())
			Expect(err).NotTo(HaveOccurred())

			deleteRequest := publicv1.ClustersDeleteRequest_builder{Id: object.GetId()}.Build()
			deleteResponse, err := server.Delete(ctx, deleteRequest)
			Expect(err).NotTo(HaveOccurred())
			deleted := deleteResponse.GetObject()
			Expect(deleted.GetId()).To(Equal(object.GetId()))
			Expect(deleted.GetMetadata().GetDeletionTimestamp()).ToNot(BeNil())
			Expect(deleted.GetStatus().GetState()).To(Equal(publicv1.ClusterState_CLUSTER_STATE_DELETING))

			expectDeleting := func() {
				GinkgoHelper()
				got, err := server.Get(ctx, publicv1.ClustersGetRequest_builder{Id: object.GetId()}.Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(got.GetObject().GetStatus().GetState()).To(Equal(publicv1.ClusterState_CLUSTER_STATE_DELETING))
				Expect(proto.Equal(got.GetObject().GetMetadata().GetDeletionTimestamp(), deleted.GetMetadata().GetDeletionTimestamp())).To(BeTrue())
				listed, err := server.List(ctx, publicv1.ClustersListRequest_builder{
					Filter: new(fmt.Sprintf("this.id == %q", object.GetId())),
				}.Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(listed.GetItems()).To(HaveLen(1))
				Expect(listed.GetItems()[0].GetStatus().GetState()).To(Equal(publicv1.ClusterState_CLUSTER_STATE_DELETING))
			}
			expectDeleting()

			pending, err := server.private.Get(ctx, getRequest)
			Expect(err).NotTo(HaveOccurred())
			deletingTime := pending.GetObject().GetStatus().GetStateTransitionTime()
			Expect(deletingTime).NotTo(BeNil())
			Expect(deletingTime.AsTime()).To(BeTemporally(">", ready.GetStatus().GetStateTransitionTime().AsTime()))

			// A feedback update based on a pre-delete snapshot still carries useful status.
			stale := readyResponse.GetObject()
			stale.GetStatus().SetApiUrl("https://api.example.test:6443")
			feedback, err := server.private.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object: stale,
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
					"status.state", "status.state_transition_time", "status.api_url",
				}},
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(feedback.GetObject().GetStatus().GetApiUrl()).To(Equal(stale.GetStatus().GetApiUrl()))
			Expect(proto.Equal(feedback.GetObject().GetStatus().GetStateTransitionTime(), deletingTime)).To(BeTrue())
			expectDeleting()

			retried, err := server.Delete(ctx, deleteRequest)
			Expect(err).NotTo(HaveOccurred())
			Expect(proto.Equal(retried.GetObject().GetMetadata().GetDeletionTimestamp(), deleted.GetMetadata().GetDeletionTimestamp())).To(BeTrue())
			Expect(retried.GetObject().GetStatus().GetState()).To(Equal(publicv1.ClusterState_CLUSTER_STATE_DELETING))
			Expect(retried.GetObject().GetMetadata().GetVersion()).To(Equal(feedback.GetObject().GetMetadata().GetVersion()))

			finalized := feedback.GetObject()
			finalized.GetMetadata().SetFinalizers(nil)
			_, err = server.private.Update(ctx, privatev1.ClustersUpdateRequest_builder{
				Object:     finalized,
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.finalizers"}},
				Lock:       true,
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			_, err = server.Get(ctx, publicv1.ClustersGetRequest_builder{Id: object.GetId()}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
		})

		It("rolls back a legacy deletion repair when public Update projection fails", func() {
			private := server.private.(*PrivateClustersServer)
			created, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{Name: "test-cluster"}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			id := created.GetObject().GetId()
			legacy, err := private.generic.dao.Delete().SetId(id).Do(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(legacy.GetObject().GetMetadata().GetFinalizers()).NotTo(BeEmpty())
			subject := auth.SubjectFromContext(ctx)
			commitSuiteTxFixtures()
			caller := jwtSubjectContext(ctx, subject)

			// A strict public mapper fails on private-only fields after the write.
			strictMapper := *server.outMapper
			strictMapper.strict = true
			failingServer := *server.ClustersServer
			failingServer.outMapper = &strictMapper
			interceptor, err := database.NewTxInterceptor().SetLogger(logger).SetManager(tm).Build()
			Expect(err).NotTo(HaveOccurred())
			request := publicv1.ClustersUpdateRequest_builder{
				Object: publicv1.Cluster_builder{
					Id:       id,
					Metadata: publicv1.Metadata_builder{Labels: map[string]string{"test": "updated"}}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels"}},
			}.Build()
			_, err = interceptor.UnaryServer(caller, request, &grpc.UnaryServerInfo{
				FullMethod: publicv1.Clusters_Update_FullMethodName,
			}, func(txCtx context.Context, _ any) (any, error) {
				return failingServer.Update(txCtx, request)
			})
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.Internal))
			Expect(grpcstatus.Convert(err).Message()).To(Equal("failed to process cluster"))

			stored, err := database.WithNewTx(caller, func(txCtx context.Context) (*privatev1.ClustersGetResponse, error) {
				return private.Get(txCtx, privatev1.ClustersGetRequest_builder{Id: id}.Build())
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(proto.Equal(stored.GetObject(), legacy.GetObject())).To(BeTrue(), "the repair and label write must roll back")
		})

		It("Returns not found error when deleting object that doesn't exist", func() {
			response, err := server.Delete(ctx, publicv1.ClustersDeleteRequest_builder{
				Id: "does_not_exist",
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(response).To(BeNil())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.NotFound))
		})

		It("Preserves private data during update", func() {
			// Create the DAO:
			dao, err := dao.NewGenericDAO[*privatev1.Cluster]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// Use the DAO directly to create an object with private data:
			createResponse, err := dao.Create().
				SetObject(
					privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "test-cluster",
							Tenant: testTenant,
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
							NodeSets: map[string]*privatev1.ClusterNodeSet{
								"compute": privatev1.ClusterNodeSet_builder{
									BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "bmit_standard", Name: "test-bmit-standard", Tenant: "shared"}.Build()}.Build(),
									Size:      proto.Int32(3),
								}.Build(),
							},
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							Hub: "123",
						}.
							Build(),
					}.Build(),
				).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()
			name := object.GetMetadata().GetName()
			// Update the object using the public server:
			_, err = server.Update(ctx, publicv1.ClustersUpdateRequest_builder{
				Object: publicv1.Cluster_builder{
					Id:       object.GetId(),
					Metadata: publicv1.Metadata_builder{Name: name}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
						NodeSets: map[string]*publicv1.ClusterNodeSet{
							"compute": publicv1.ClusterNodeSet_builder{
								BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "bmit_standard", Name: "test-bmit-standard", Tenant: "shared"}.Build()}.Build(),
								Size:      proto.Int32(4),
							}.Build(),
						},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.node_sets"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			// Get the object again and verify that the private data hasn't changed:
			getResponse, err := dao.Get().
				SetId(object.GetId()).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			object = getResponse.GetObject()
			Expect(err).ToNot(HaveOccurred())
			Expect(object.GetStatus().GetHub()).To(Equal("123"))
		})

		It("Ignores status during creation", func() {
			// Try to create an object with status:
			createResponse, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
					}.Build(),
					Status: publicv1.ClusterStatus_builder{
						ApiUrl: "https://your.api",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			// Get the object and verify that the status was ignored:
			getResponse, err := server.Get(ctx, publicv1.ClustersGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object = getResponse.GetObject()
			Expect(object.GetStatus().GetApiUrl()).To(BeEmpty())
		})

		It("Ignores changes to status during update", func() {
			// Use the DAO directly to create an object with status:
			dao, err := dao.NewGenericDAO[*privatev1.Cluster]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			createResponse, err := dao.Create().
				SetObject(
					privatev1.Cluster_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "test-cluster",
							Tenant: testTenant,
						}.Build(),
						Spec: privatev1.ClusterSpec_builder{
							Template: privatev1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
						}.Build(),
						Status: privatev1.ClusterStatus_builder{
							ApiUrl: "https://my.api",
						}.Build(),
					}.Build(),
				).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()
			name := object.GetMetadata().GetName()
			// Try to update the status. Use a non-status UpdateMask so status is not
			// applied (and network_attachment is not cleared by a full replace):
			_, err = server.Update(ctx, publicv1.ClustersUpdateRequest_builder{
				Object: publicv1.Cluster_builder{
					Id:       object.GetId(),
					Metadata: publicv1.Metadata_builder{Name: name}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
					}.Build(),
					Status: publicv1.ClusterStatus_builder{
						ApiUrl: "https://your.api",
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.template"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			// Get the object again and verify that the status hasn't changed:
			getResponse, err := dao.Get().SetId(object.GetId()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			object = getResponse.GetObject()
			Expect(object.GetStatus().GetApiUrl()).To(Equal("https://my.api"))
		})

		It("Drops a user-supplied version transition time on public create", func() {
			// Try to create an object with a forged version transition time:
			createResponse, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
					}.Build(),
					Status: publicv1.ClusterStatus_builder{
						VersionTransitionTime: timestamppb.Now(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			// Only the system sets the version transition time; a user-supplied value is dropped.
			getResponse, err := server.Get(ctx, publicv1.ClustersGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(getResponse.GetObject().GetStatus().GetVersionTransitionTime()).To(BeNil())
		})

		It("Rejects a public update of the output-only version transition time", func() {
			// Create the object:
			createResponse, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: "test-cluster",
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			_, err = server.Update(ctx, publicv1.ClustersUpdateRequest_builder{
				Object: publicv1.Cluster_builder{
					Id: object.GetId(),
					Status: publicv1.ClusterStatus_builder{
						VersionTransitionTime: timestamppb.Now(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{"status.version_transition_time"},
				},
			}.Build())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(err.Error()).To(ContainSubstring("status.version_transition_time is output-only"))
		})

		It("preserves server-owned fields through a public spec-masked edit", func() {
			created, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{Name: "test-cluster"}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			id := created.GetObject().GetId()
			privateCluster, err := server.private.Get(ctx, privatev1.ClustersGetRequest_builder{Id: id}.Build())
			Expect(err).NotTo(HaveOccurred())
			privateCluster.GetObject().GetSpec().SetSupportsAutomaticCaasEndpoints(true)
			privateCluster.GetObject().GetStatus().SetObservedVersion("4.17.0")
			clustersDAO, err := dao.NewGenericDAO[*privatev1.Cluster]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).NotTo(HaveOccurred())
			_, err = clustersDAO.Update().SetObject(privateCluster.GetObject()).Do(ctx)
			Expect(err).NotTo(HaveOccurred())
			openClusterUpgradeGate(ctx, server.private, privateCluster.GetObject())
			seedClusterVersion(ctx, privatev1.ClusterVersion_builder{
				Id:       "full-object-target",
				Metadata: privatev1.Metadata_builder{Name: "4-18-full-object", Tenant: testTenant}.Build(),
				Spec: privatev1.ClusterVersionSpec_builder{
					Image:   "quay.io/openshift-release-dev/ocp-release:4.18.7-multi",
					Enabled: proto.Bool(true), Version: "4.18.7",
				}.Build(),
			}.Build())
			_, err = server.Update(ctx, publicv1.ClustersUpdateRequest_builder{
				Object: publicv1.Cluster_builder{Id: id, Spec: publicv1.ClusterSpec_builder{
					Version: publicv1.ClusterVersionReference_builder{Name: "4-18-full-object"}.Build(),
				}.Build()}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.version"}},
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			before, err := server.private.Get(ctx, privatev1.ClustersGetRequest_builder{Id: id}.Build())
			Expect(err).NotTo(HaveOccurred())
			attemptID := before.GetObject().GetStatus().GetUpgradeAttemptId()
			Expect(attemptID).NotTo(BeEmpty())
			Expect(before.GetObject().GetStatus().GetUpgradeHistory()).To(HaveLen(1))

			updated, err := server.Get(ctx, publicv1.ClustersGetRequest_builder{Id: id}.Build())
			Expect(err).NotTo(HaveOccurred())
			full := proto.Clone(updated.GetObject()).(*publicv1.Cluster)
			full.GetMetadata().SetLabels(map[string]string{"example.com/review": "updated"})
			full.GetSpec().GetNodeSets()["compute"].SetSize(4)
			for _, attempt := range full.GetStatus().GetUpgradeHistory() {
				attempt.SetState(publicv1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_SUCCEEDED)
			}
			_, err = server.Update(ctx, publicv1.ClustersUpdateRequest_builder{
				Object:     full,
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels", "spec.node_sets"}},
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			after, err := server.private.Get(ctx, privatev1.ClustersGetRequest_builder{Id: id}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(after.GetObject().GetMetadata().GetLabels()["example.com/review"]).To(Equal("updated"))
			Expect(after.GetObject().GetSpec().GetSupportsAutomaticCaasEndpoints()).To(BeTrue())
			Expect(after.GetObject().GetStatus().GetUpgradeAttemptId()).To(Equal(attemptID))
			Expect(after.GetObject().GetStatus().GetUpgradeHistory()).To(HaveLen(1))
			Expect(after.GetObject().GetStatus().GetUpgradeHistory()[0].GetAttemptId()).To(Equal(attemptID))
			Expect(after.GetObject().GetStatus().GetUpgradeHistory()[0].GetState()).To(Equal(privatev1.ClusterUpgradeState_CLUSTER_UPGRADE_STATE_PENDING))
		})

		It("returns Aborted for a stale locked public update before gate admission", func() {
			created, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{Name: "test-cluster"}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			id := created.GetObject().GetId()

			privateCluster, err := server.private.Get(ctx, privatev1.ClustersGetRequest_builder{Id: id}.Build())
			Expect(err).NotTo(HaveOccurred())
			privateCluster.GetObject().GetStatus().SetObservedVersion("4.17.0")
			clustersDAO, err := dao.NewGenericDAO[*privatev1.Cluster]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).NotTo(HaveOccurred())
			_, err = clustersDAO.Update().SetObject(privateCluster.GetObject()).Do(ctx)
			Expect(err).NotTo(HaveOccurred())
			openClusterUpgradeGate(ctx, server.private, privateCluster.GetObject())
			seedClusterVersion(ctx, privatev1.ClusterVersion_builder{
				Id:       "stale-locked-target",
				Metadata: privatev1.Metadata_builder{Name: "4-18-stale-locked", Tenant: testTenant}.Build(),
				Spec: privatev1.ClusterVersionSpec_builder{
					Image:   "quay.io/openshift-release-dev/ocp-release:4.18.7-multi",
					Enabled: proto.Bool(true), Version: "4.18.7",
				}.Build(),
			}.Build())

			current, err := server.Get(ctx, publicv1.ClustersGetRequest_builder{Id: id}.Build())
			Expect(err).NotTo(HaveOccurred())
			staleVersion := current.GetObject().GetMetadata().GetVersion()
			update := func(lock bool, metadataVersion int32) error {
				_, err := server.Update(ctx, publicv1.ClustersUpdateRequest_builder{
					Object: publicv1.Cluster_builder{
						Id:       id,
						Metadata: publicv1.Metadata_builder{Version: metadataVersion}.Build(),
						Spec: publicv1.ClusterSpec_builder{
							Version: publicv1.ClusterVersionReference_builder{Name: "4-18-stale-locked"}.Build(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.version"}},
					Lock:       lock,
				}.Build())
				return err
			}

			Expect(update(false, 0)).NotTo(HaveOccurred())
			Expect(update(true, staleVersion)).To(HaveOccurred())
			Expect(grpcstatus.Code(update(true, staleVersion))).To(Equal(grpccodes.Aborted))

			refetched, err := server.Get(ctx, publicv1.ClustersGetRequest_builder{Id: id}.Build())
			Expect(err).NotTo(HaveOccurred())
			err = update(false, refetched.GetObject().GetMetadata().GetVersion())
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))

			stored, err := server.private.Get(ctx, privatev1.ClustersGetRequest_builder{Id: id}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(stored.GetObject().GetStatus().GetUpgradeAttemptId()).NotTo(BeEmpty())
			Expect(stored.GetObject().GetStatus().GetActiveUpgradeAttempt()).NotTo(BeNil())
		})

		It("permits ordinary version updates after catalog item deletion", func() {
			catalogs, err := NewPrivateClusterCatalogItemsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).NotTo(HaveOccurred())
			item, err := catalogs.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{
				Object: privatev1.ClusterCatalogItem_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   fmt.Sprintf("ordinary-update-%s", uuid.NewString()[:8]),
						Tenant: testTenant,
					}.Build(),
					Title:     "Ordinary update offering",
					Published: true,
					Template:  privatev1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
					Fields: privatev1.ClusterCatalogItemFields_builder{
						NodeSets: privatev1.ClusterNodeSetMapPolicy_builder{
							Locked: privatev1.ClusterNodeSetMap_builder{
								Items: map[string]*privatev1.ClusterCatalogNodeSet{
									"workers": privatev1.ClusterCatalogNodeSet_builder{
										Size: 1,
										BareMetal: privatev1.ClusterBareMetalWorkers_builder{
											InstanceType: privatev1.BareMetalInstanceTypeReference_builder{
												Id: "bmit_standard", Tenant: "shared",
											}.Build(),
										}.Build(),
									}.Build(),
								},
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).NotTo(HaveOccurred())

			created, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name:   fmt.Sprintf("catalog-update-%s", uuid.NewString()[:8]),
						Tenant: testTenant,
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						CatalogItem: publicv1.ClusterCatalogItemReference_builder{
							Id: item.GetObject().GetId(),
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			id := created.GetObject().GetId()

			privateClusterResponse, err := server.private.Get(ctx, privatev1.ClustersGetRequest_builder{Id: id}.Build())
			Expect(err).NotTo(HaveOccurred())
			privateCluster := seedClusterObservedVersion(ctx, privateClusterResponse.GetObject(), "4.17.0")
			openClusterUpgradeGate(ctx, server.private, privateCluster)

			_, err = catalogs.Delete(ctx, privatev1.ClusterCatalogItemsDeleteRequest_builder{
				Id: item.GetObject().GetId(),
			}.Build())
			Expect(err).NotTo(HaveOccurred())

			seedClusterVersion(ctx, privatev1.ClusterVersion_builder{
				Id:       "cv-catalog-next",
				Metadata: privatev1.Metadata_builder{Name: "4-18-catalog-next", Tenant: testTenant}.Build(),
				Spec: privatev1.ClusterVersionSpec_builder{
					Image:   "quay.io/openshift-release-dev/ocp-release:4.18.0-multi",
					Enabled: proto.Bool(true), Version: "4.18.0",
				}.Build(),
			}.Build())
			_, err = server.Update(ctx, publicv1.ClustersUpdateRequest_builder{
				Object: publicv1.Cluster_builder{
					Id: id,
					Spec: publicv1.ClusterSpec_builder{
						Version: publicv1.ClusterVersionReference_builder{Name: "4-18-catalog-next"}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.version"}},
			}.Build())
			Expect(err).NotTo(HaveOccurred())

			stored, err := server.private.Get(ctx, privatev1.ClustersGetRequest_builder{Id: id}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(stored.GetObject().GetSpec().GetVersion().GetId()).To(Equal("cv-catalog-next"))
			Expect(stored.GetObject().GetStatus().GetActiveUpgradeAttempt()).NotTo(BeNil())
		})

		It("updates node-set size then version in separate masked requests", func() {
			// Create the object:
			createResponse, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: "test-cluster",
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			// Update the object using the field mask:
			updateResponse, err := server.Update(ctx, publicv1.ClustersUpdateRequest_builder{
				Object: publicv1.Cluster_builder{
					Id: object.GetId(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "your_template"}.Build(),
						NodeSets: map[string]*publicv1.ClusterNodeSet{
							"compute": publicv1.ClusterNodeSet_builder{
								Size: proto.Int32(4),
							}.Build(),
							"gpu": publicv1.ClusterNodeSet_builder{
								Size: proto.Int32(2),
							}.Build(),
						},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{
						"spec.node_sets.compute.size",
					},
				},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object = updateResponse.GetObject()
			verify := func(object *publicv1.Cluster) {
				Expect(object.GetSpec().GetTemplate().GetId()).To(Equal("my_template"))
				computeNodeSet := object.GetSpec().GetNodeSets()["compute"]
				Expect(computeNodeSet.GetBareMetal().GetInstanceType().GetName()).To(Equal("test-bmit-standard"))
				Expect(computeNodeSet.GetSize()).To(BeNumerically("==", 4))
				gpuNodeSet := object.GetSpec().GetNodeSets()["gpu"]
				Expect(gpuNodeSet.GetSize()).To(BeNumerically("==", 1))
			}
			verify(object)

			// Get and verify:
			getResponse, err := server.Get(ctx, publicv1.ClustersGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object = getResponse.GetObject()
			verify(object)

			privateCluster, err := server.private.Get(ctx, privatev1.ClustersGetRequest_builder{Id: object.GetId()}.Build())
			Expect(err).ToNot(HaveOccurred())
			privateCluster.GetObject().GetStatus().SetObservedVersion("4.17.0")
			clustersDAO, err := dao.NewGenericDAO[*privatev1.Cluster]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = clustersDAO.Update().SetObject(privateCluster.GetObject()).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			openClusterUpgradeGate(ctx, server.private, privateCluster.GetObject())

			seedClusterVersion(ctx, privatev1.ClusterVersion_builder{
				Id:       "public-node-target",
				Metadata: privatev1.Metadata_builder{Name: "4-18-public", Tenant: testTenant}.Build(),
				Spec: privatev1.ClusterVersionSpec_builder{
					Image:   "quay.io/openshift-release-dev/ocp-release:4.18.7-multi",
					Enabled: proto.Bool(true), Version: "4.18.7",
				}.Build(),
			}.Build())
			updated, err := server.Update(ctx, publicv1.ClustersUpdateRequest_builder{
				Object: publicv1.Cluster_builder{
					Id: object.GetId(),
					Spec: publicv1.ClusterSpec_builder{
						Version: publicv1.ClusterVersionReference_builder{Name: "4-18-public"}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.version"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updated.GetObject().GetSpec().GetVersion().GetId()).To(Equal("public-node-target"))
			Expect(updated.GetObject().GetSpec().GetNodeSets()["compute"].GetSize()).To(Equal(int32(4)))
			privateUpdated, err := server.private.Get(ctx, privatev1.ClustersGetRequest_builder{Id: object.GetId()}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(privateUpdated.GetObject().GetStatus().GetNodeSets()["compute"].GetVersion().GetId()).To(Equal("cv-default"))
			Expect(privateUpdated.GetObject().GetStatus().GetNodeSets()["gpu"].GetVersion().GetId()).To(Equal("cv-default"))
		})

		It("Allows removing a node set when multiple exist", func() {
			// Create a cluster with the default node sets from the template (compute and gpu):
			createResponse, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: "test-cluster",
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()
			Expect(object.GetSpec().GetNodeSets()).To(HaveLen(2))
			Expect(object.GetSpec().GetNodeSets()).To(HaveKey("compute"))
			Expect(object.GetSpec().GetNodeSets()).To(HaveKey("gpu"))

			// Remove the gpu node set by updating with only the compute node set:
			updateResponse, err := server.Update(ctx, publicv1.ClustersUpdateRequest_builder{
				Object: publicv1.Cluster_builder{
					Id: object.GetId(),
					Spec: publicv1.ClusterSpec_builder{
						NodeSets: map[string]*publicv1.ClusterNodeSet{
							"compute": publicv1.ClusterNodeSet_builder{
								BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "bmit_standard", Tenant: "shared"}.Build()}.Build(),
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
			object = updateResponse.GetObject()
			Expect(object.GetSpec().GetNodeSets()).To(HaveLen(1))
			Expect(object.GetSpec().GetNodeSets()).To(HaveKey("compute"))
			Expect(object.GetSpec().GetNodeSets()["compute"].GetBareMetal().GetInstanceType().GetName()).To(Equal("test-bmit-standard"))
			Expect(object.GetSpec().GetNodeSets()).ToNot(HaveKey("gpu"))

			// Get and verify the node set was removed:
			getResponse, err := server.Get(ctx, publicv1.ClustersGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object = getResponse.GetObject()
			Expect(object.GetSpec().GetNodeSets()).To(HaveLen(1))
			Expect(object.GetSpec().GetNodeSets()).To(HaveKey("compute"))
			Expect(object.GetSpec().GetNodeSets()).ToNot(HaveKey("gpu"))
		})

		It("Resolves an added node set's bare metal instance type on update", func() {
			created, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{Name: "test-cluster"}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			updated, err := server.Update(ctx, publicv1.ClustersUpdateRequest_builder{
				Object: publicv1.Cluster_builder{
					Id: created.GetObject().GetId(),
					Spec: publicv1.ClusterSpec_builder{
						NodeSets: map[string]*publicv1.ClusterNodeSet{
							"compute": publicv1.ClusterNodeSet_builder{
								BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "bmit_standard", Tenant: "shared"}.Build()}.Build(),
								Size:      proto.Int32(3),
							}.Build(),
							"gpu": publicv1.ClusterNodeSet_builder{
								BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "bmit_gpu", Tenant: "shared"}.Build()}.Build(),
								Size:      proto.Int32(1),
							}.Build(),
							"extra": publicv1.ClusterNodeSet_builder{
								BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "bmit_standard", Tenant: "shared"}.Build()}.Build(),
								Size:      proto.Int32(2),
							}.Build(),
						},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.node_sets"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updated.GetObject().GetSpec().GetNodeSets()["extra"].GetBareMetal().GetInstanceType().GetName()).To(Equal("test-bmit-standard"))
		})

		It("Sets name when creating", func() {
			response, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: "my-cluster",
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetMetadata().GetName()).To(Equal("my-cluster"))

			// Get and verify:
			getResponse, err := server.Get(ctx, publicv1.ClustersGetRequest_builder{
				Id: response.GetObject().GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(getResponse.GetObject().GetMetadata().GetName()).To(Equal("my-cluster"))
		})

		It("Rejects update of the name of cluster", func() {
			// Create the object with an initial name:
			createResponse, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: "my-name",
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(createResponse.GetObject().GetMetadata().GetName()).To(Equal("my-name"))

			// Update the name:
			_, err = server.Update(ctx, publicv1.ClustersUpdateRequest_builder{
				Object: publicv1.Cluster_builder{
					Id: createResponse.GetObject().GetId(),
					Metadata: publicv1.Metadata_builder{
						Name: "your-name",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("immutable"))
		})

		It("Returns not found error when updating object that doesn't exist", func() {
			response, err := server.Update(ctx, publicv1.ClustersUpdateRequest_builder{
				Object: publicv1.Cluster_builder{
					Id: "does-not-exist",
					Metadata: publicv1.Metadata_builder{
						Name: "my-name",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(response).To(BeNil())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.NotFound))
		})

		// Note: Name validation tests are in internal/validation/protovalidate_interceptor_test.go
		// and it/it_validation_test.go. Name validation is handled by the protovalidate interceptor
		// at the gRPC layer, not by the server code. Unit tests that call the server directly
		// bypass the interceptor, so they cannot test name validation.

		DescribeTable(
			"Accepts creation with valid names",
			func(name string) {
				response, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
					Object: publicv1.Cluster_builder{
						Metadata: publicv1.Metadata_builder{
							Name: name,
						}.Build(),
						Spec: publicv1.ClusterSpec_builder{
							Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetMetadata().GetName()).To(Equal(name))
			},
			Entry(
				"Simple name",
				"simple",
			),
			Entry(
				"With hyphens",
				"with-hyphens",
			),
			Entry(
				"With numbers",
				"with123numbers",
			),
			Entry(
				"Single character",
				"a",
			),
			Entry(
				"Maximum length",
				"a23456789012345678901234567890123456789012345678901234567890123",
			),
		)

		It("Adds label by updating", func() {
			// Create the object:
			createResponse, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: "test-cluster",
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			// Delete the label:
			updateResponse, err := server.Update(ctx, publicv1.ClustersUpdateRequest_builder{
				Object: publicv1.Cluster_builder{
					Id: object.GetId(),
					Metadata: publicv1.Metadata_builder{
						Name: "test-cluster",
						Labels: map[string]string{
							"example.com/my-label": "my-value",
						},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{
						"metadata.labels",
					},
				},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object = updateResponse.GetObject()
			labels := object.GetMetadata().GetLabels()
			Expect(labels).To(HaveKeyWithValue("example.com/my-label", "my-value"))

			// Get and verify:
			getResponse, err := server.Get(ctx, publicv1.ClustersGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object = getResponse.GetObject()
			labels = object.GetMetadata().GetLabels()
			Expect(labels).To(HaveKeyWithValue("example.com/my-label", "my-value"))
		})

		It("Updates label by updating", func() {
			// Create the object:
			createResponse, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: "test-cluster",
						Labels: map[string]string{
							"example.com/my-label": "my-value",
						},
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			// Delete the label:
			updateResponse, err := server.Update(ctx, publicv1.ClustersUpdateRequest_builder{
				Object: publicv1.Cluster_builder{
					Id: object.GetId(),
					Metadata: publicv1.Metadata_builder{
						Name: "test-cluster",
						Labels: map[string]string{
							"example.com/my-label": "your-value",
						},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{
						"metadata.labels",
					},
				},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object = updateResponse.GetObject()
			labels := object.GetMetadata().GetLabels()
			Expect(labels).To(HaveKeyWithValue("example.com/my-label", "your-value"))

			// Get and verify:
			getResponse, err := server.Get(ctx, publicv1.ClustersGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object = getResponse.GetObject()
			labels = object.GetMetadata().GetLabels()
			Expect(labels).To(HaveKeyWithValue("example.com/my-label", "your-value"))
		})

		It("Deletes label by updating", func() {
			// Create the object:
			createResponse, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: "test-cluster",
						Labels: map[string]string{
							"example.com/my-label": "my-value",
						},
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			// Delete the label:
			updateResponse, err := server.Update(ctx, publicv1.ClustersUpdateRequest_builder{
				Object: publicv1.Cluster_builder{
					Id: object.GetId(),
					Metadata: publicv1.Metadata_builder{
						Name:   "test-cluster",
						Labels: map[string]string{},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{
					Paths: []string{
						"metadata.labels",
					},
				},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object = updateResponse.GetObject()
			labels := object.GetMetadata().GetLabels()
			Expect(labels).To(BeEmpty())

			// Get and verify:
			getResponse, err := server.Get(ctx, publicv1.ClustersGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object = getResponse.GetObject()
			labels = object.GetMetadata().GetLabels()
			Expect(labels).To(BeEmpty())
		})

		It("Adds label by updating without specifying the field mask", func() {
			// Create the object:
			createResponse, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: "test-cluster",
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			// Delete the label:
			updateResponse, err := server.Update(ctx, publicv1.ClustersUpdateRequest_builder{
				Object: publicv1.Cluster_builder{
					Id: object.GetId(),
					Metadata: publicv1.Metadata_builder{
						Name: "test-cluster",
						Labels: map[string]string{
							"example.com/my-label": "my-value",
						},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object = updateResponse.GetObject()
			labels := object.GetMetadata().GetLabels()
			Expect(labels).To(HaveKeyWithValue("example.com/my-label", "my-value"))

			// Get and verify:
			getResponse, err := server.Get(ctx, publicv1.ClustersGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object = getResponse.GetObject()
			labels = object.GetMetadata().GetLabels()
			Expect(labels).To(HaveKeyWithValue("example.com/my-label", "my-value"))
		})

		It("Updates label by updating without specifying the field mask", func() {
			// Create the object:
			createResponse, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: "test-cluster",
						Labels: map[string]string{
							"example.com/my-label": "my-value",
						},
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			// Delete the label:
			updateResponse, err := server.Update(ctx, publicv1.ClustersUpdateRequest_builder{
				Object: publicv1.Cluster_builder{
					Id: object.GetId(),
					Metadata: publicv1.Metadata_builder{
						Name: "test-cluster",
						Labels: map[string]string{
							"example.com/my-label": "your-value",
						},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object = updateResponse.GetObject()
			labels := object.GetMetadata().GetLabels()
			Expect(labels).To(HaveKeyWithValue("example.com/my-label", "your-value"))

			// Get and verify:
			getResponse, err := server.Get(ctx, publicv1.ClustersGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object = getResponse.GetObject()
			labels = object.GetMetadata().GetLabels()
			Expect(labels).To(HaveKeyWithValue("example.com/my-label", "your-value"))
		})

		It("Updates label by updating without specifying the field mask", func() {
			// Create the object:
			createResponse, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: "test-cluster",
						Labels: map[string]string{
							"example.com/my-label": "my-value",
						},
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object := createResponse.GetObject()

			// Delete the label:
			updateResponse, err := server.Update(ctx, publicv1.ClustersUpdateRequest_builder{
				Object: publicv1.Cluster_builder{
					Id: object.GetId(),
					Metadata: publicv1.Metadata_builder{
						Name:   "test-cluster",
						Labels: map[string]string{},
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object = updateResponse.GetObject()
			labels := object.GetMetadata().GetLabels()
			Expect(labels).To(BeEmpty())

			// Get and verify:
			getResponse, err := server.Get(ctx, publicv1.ClustersGetRequest_builder{
				Id: object.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			object = getResponse.GetObject()
			labels = object.GetMetadata().GetLabels()
			Expect(labels).To(BeEmpty())
		})

		Describe("BareMetalInstanceType", func() {
			DescribeTable("resolves public CaaS NodeSet hardware without validating reference selectors",
				func(instanceType *publicv1.BareMetalInstanceTypeReference, expectedTenant string) {
					request := publicv1.ClustersCreateRequest_builder{
						Object: publicv1.Cluster_builder{
							Metadata: publicv1.Metadata_builder{Name: fmt.Sprintf("caas-shared-%s", uuid.NewString()[:8])}.Build(),
							Spec: publicv1.ClusterSpec_builder{
								Template: publicv1.ClusterTemplateReference_builder{Id: "my_bmit_template", Tenant: auth.SharedTenant}.Build(),
								NodeSets: map[string]*publicv1.ClusterNodeSet{
									"workers": publicv1.ClusterNodeSet_builder{
										Size:      proto.Int32(2),
										BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: instanceType}.Build(),
									}.Build(),
								},
							}.Build(),
						}.Build(),
					}.Build()
					original := proto.Clone(request)
					response, err := server.Create(ctx, request)
					Expect(proto.Equal(request, original)).To(BeTrue())
					Expect(err).ToNot(HaveOccurred())
					ref := response.GetObject().GetSpec().GetNodeSets()["workers"].GetBareMetal().GetInstanceType()
					Expect(ref.GetId()).To(Equal("bmit_standard"))
					Expect(ref.GetName()).To(Equal("test-bmit-standard"))
					Expect(ref.GetTenant()).To(Equal(expectedTenant))
					Expect(ref.GetShared()).To(Equal(expectedTenant == auth.SharedTenant))
					Expect(ref.GetProject()).To(Equal(instanceType.GetProject()))
				},
				Entry("accepts an explicitly shared name", publicv1.BareMetalInstanceTypeReference_builder{
					Name: "test-bmit-standard", Tenant: auth.SharedTenant,
				}.Build(), auth.SharedTenant),
				Entry("accepts an explicitly shared ID", publicv1.BareMetalInstanceTypeReference_builder{
					Id: "bmit_standard", Tenant: auth.SharedTenant,
				}.Build(), auth.SharedTenant),
				Entry("resolves a name with omitted tenant", publicv1.BareMetalInstanceTypeReference_builder{
					Name: "test-bmit-standard",
				}.Build(), ""),
				Entry("resolves an ID with omitted tenant", publicv1.BareMetalInstanceTypeReference_builder{
					Id: "bmit_standard",
				}.Build(), ""),
				Entry("resolves a legacy shared ID with a project selector", publicv1.BareMetalInstanceTypeReference_builder{
					Id: "bmit_standard", Shared: true, Project: "other",
				}.Build(), auth.SharedTenant),
			)

			It("rejects missing BMIT IDs for public CaaS NodeSets", func() {
				_, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
					Object: publicv1.Cluster_builder{
						Metadata: publicv1.Metadata_builder{Name: fmt.Sprintf("caas-missing-bmit-%s", uuid.NewString()[:8])}.Build(),
						Spec: publicv1.ClusterSpec_builder{
							Template: publicv1.ClusterTemplateReference_builder{Id: "my_bmit_template", Tenant: auth.SharedTenant}.Build(),
							NodeSets: map[string]*publicv1.ClusterNodeSet{
								"workers": publicv1.ClusterNodeSet_builder{
									Size: proto.Int32(2),
									BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{
										Id: "missing-public-bmit-id", Tenant: "shared",
									}.Build()}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			})

			It("round-trips virtual-machine workers through the public API mapping and storage", func() {
				types, err := dao.NewGenericDAO[*privatev1.InstanceType]().SetLogger(logger).SetTenancyLogic(tenancy).Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = types.Create().SetObject(privatev1.InstanceType_builder{
					Id: "public-vm-type", Metadata: privatev1.Metadata_builder{Name: "public-vm-type", Tenant: auth.SharedTenant}.Build(),
					Spec: privatev1.InstanceTypeSpec_builder{Vcpus: 2, MemoryGib: 4}.Build(),
				}.Build()).Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				created, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
					Object: publicv1.Cluster_builder{
						Metadata: publicv1.Metadata_builder{Name: "public-compute"}.Build(),
						Spec: publicv1.ClusterSpec_builder{
							Template: publicv1.ClusterTemplateReference_builder{Id: "my_bmit_template", Tenant: auth.SharedTenant}.Build(),
							NodeSets: map[string]*publicv1.ClusterNodeSet{
								"workers": publicv1.ClusterNodeSet_builder{
									Size: proto.Int32(3),
									VirtualMachine: publicv1.ClusterVirtualMachineWorkers_builder{
										InstanceType: publicv1.InstanceTypeReference_builder{Name: "public-vm-type", Tenant: auth.SharedTenant}.Build(),
									}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				stored, err := server.Get(ctx, publicv1.ClustersGetRequest_builder{Id: created.GetObject().GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
				node := stored.GetObject().GetSpec().GetNodeSets()["workers"]
				Expect(node.GetVirtualMachine().GetInstanceType().GetId()).To(Equal("public-vm-type"))
				Expect(node.HasBareMetal()).To(BeFalse())
			})

			It("Creates clusters with explicit bare_metal.instance_type node sets", func() {
				response, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
					Object: publicv1.Cluster_builder{
						Metadata: publicv1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: publicv1.ClusterSpec_builder{
							Template: publicv1.ClusterTemplateReference_builder{Id: "my_bmit_template", Tenant: auth.SharedTenant}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				object := response.GetObject()
				nodeSets := object.GetSpec().GetNodeSets()
				Expect(nodeSets).To(HaveKey("workers"))
				workersNodeSet := nodeSets["workers"]
				Expect(workersNodeSet.GetBareMetal().GetInstanceType().GetId()).To(Equal("bmit_standard"))
				Expect(workersNodeSet.GetBareMetal().GetInstanceType().GetName()).To(Equal("test-bmit-standard"))
				Expect(workersNodeSet.GetSize()).To(BeNumerically("==", 3))
			})

			It("Accepts node set with explicit size and hardware type", func() {
				response, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
					Object: publicv1.Cluster_builder{
						Metadata: publicv1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: publicv1.ClusterSpec_builder{
							Template: publicv1.ClusterTemplateReference_builder{Id: "my_bmit_template", Tenant: auth.SharedTenant}.Build(),
							NodeSets: map[string]*publicv1.ClusterNodeSet{
								"workers": publicv1.ClusterNodeSet_builder{
									BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "bmit_standard", Tenant: "shared"}.Build()}.Build(),
									Size:      proto.Int32(5),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				object := response.GetObject()
				nodeSets := object.GetSpec().GetNodeSets()
				Expect(nodeSets).To(HaveKey("workers"))
				workersNodeSet := nodeSets["workers"]
				Expect(workersNodeSet.GetBareMetal().GetInstanceType().GetId()).To(Equal("bmit_standard"))
				Expect(workersNodeSet.GetSize()).To(BeNumerically("==", 5))
			})

			It("Accepts node set with bare_metal.instance_type independently of the template", func() {
				response, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
					Object: publicv1.Cluster_builder{
						Metadata: publicv1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: publicv1.ClusterSpec_builder{
							Template: publicv1.ClusterTemplateReference_builder{Id: "my_bmit_template", Tenant: auth.SharedTenant}.Build(),
							NodeSets: map[string]*publicv1.ClusterNodeSet{
								"workers": publicv1.ClusterNodeSet_builder{
									BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "bmit_gpu", Tenant: "shared"}.
										Build()}.Build(),
									Size: proto.Int32(3),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetSpec().GetNodeSets()["workers"].GetBareMetal().GetInstanceType().GetId()).To(Equal("bmit_gpu"))
			})

			It("Accepts node set with bare_metal.instance_type when template has none", func() {
				response, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
					Object: publicv1.Cluster_builder{
						Metadata: publicv1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: publicv1.ClusterSpec_builder{
							Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
							NodeSets: map[string]*publicv1.ClusterNodeSet{
								"compute": publicv1.ClusterNodeSet_builder{
									BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "bmit_standard", Tenant: "shared"}.
										Build()}.Build(),
									Size: proto.Int32(3),
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetSpec().GetNodeSets()["compute"].GetBareMetal().GetInstanceType().GetId()).To(Equal("bmit_standard"))
			})

			It("Rejects update that changes bare_metal.instance_type", func() {
				createResponse, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
					Object: publicv1.Cluster_builder{
						Metadata: publicv1.Metadata_builder{
							Name: "test-bmit-immutable",
						}.Build(),
						Spec: publicv1.ClusterSpec_builder{
							Template: publicv1.ClusterTemplateReference_builder{Id: "my_bmit_template", Tenant: auth.SharedTenant}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				object := createResponse.GetObject()

				_, err = server.Update(ctx, publicv1.ClustersUpdateRequest_builder{
					Object: publicv1.Cluster_builder{
						Id: object.GetId(),
						Spec: publicv1.ClusterSpec_builder{
							NodeSets: map[string]*publicv1.ClusterNodeSet{
								"workers": publicv1.ClusterNodeSet_builder{
									BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "bmit_no_fabric", Tenant: "shared"}.
										Build()}.Build(),
									Size: proto.Int32(3),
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
				Expect(status.Message()).To(ContainSubstring("instance_type is immutable"))
			})

			It("Allows update that keeps the same bare_metal.instance_type", func() {
				createResponse, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
					Object: publicv1.Cluster_builder{
						Metadata: publicv1.Metadata_builder{
							Name: "test-bmit-same",
						}.Build(),
						Spec: publicv1.ClusterSpec_builder{
							Template: publicv1.ClusterTemplateReference_builder{Id: "my_bmit_template", Tenant: auth.SharedTenant}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				object := createResponse.GetObject()

				updateResponse, err := server.Update(ctx, publicv1.ClustersUpdateRequest_builder{
					Object: publicv1.Cluster_builder{
						Id: object.GetId(),
						Spec: publicv1.ClusterSpec_builder{
							NodeSets: map[string]*publicv1.ClusterNodeSet{
								"workers": publicv1.ClusterNodeSet_builder{
									BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "bmit_standard", Tenant: "shared"}.
										Build()}.Build(),
									Size: proto.Int32(5),
								}.Build(),
							},
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.node_sets"},
					},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				nodeSets := updateResponse.GetObject().GetSpec().GetNodeSets()
				Expect(nodeSets["workers"].GetSize()).To(BeNumerically("==", 5))
				Expect(nodeSets["workers"].GetBareMetal().GetInstanceType().GetId()).To(Equal("bmit_standard"))
			})

			It("Resolves fabric interface from BMI network_ports", func() {
				_, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
					Object: publicv1.Cluster_builder{
						Metadata: publicv1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: publicv1.ClusterSpec_builder{
							Template: publicv1.ClusterTemplateReference_builder{Id: "my_bmit_template", Tenant: auth.SharedTenant}.Build(),
							NetworkAttachment: publicv1.ClusterNetworkAttachment_builder{
								Subnet: publicv1.SubnetLocalReference_builder{
									Name: "dummy-subnet",
								}.Build(),
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				if err != nil {
					status, ok := grpcstatus.FromError(err)
					Expect(ok).To(BeTrue())
					Expect(status.Message()).ToNot(ContainSubstring("no network port with role 'fabric'"))
				}
			})

			It("Rejects create when BMI has no fabric port and network_attachment is set", func() {
				defaults := seedReadyDefaultNetworkingWithNAT(testTenant)
				templatesDao, err := dao.NewGenericDAO[*privatev1.ClusterTemplate]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = templatesDao.Create().
					SetObject(
						privatev1.ClusterTemplate_builder{
							Id:          "my_no_fabric_template",
							Title:       "No fabric template",
							Description: "Template with BMI that has no fabric port",
							Metadata: privatev1.Metadata_builder{
								Name:   "test-no-fabric-template",
								Tenant: auth.SharedTenant,
							}.Build(),
						}.Build(),
					).
					Do(ctx)
				Expect(err).ToNot(HaveOccurred())

				response, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
					Object: publicv1.Cluster_builder{
						Metadata: publicv1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: publicv1.ClusterSpec_builder{
							Template: publicv1.ClusterTemplateReference_builder{Id: "my_no_fabric_template", Tenant: "shared"}.Build(),
							NodeSets: map[string]*publicv1.ClusterNodeSet{
								"workers": publicv1.ClusterNodeSet_builder{
									BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "bmit_no_fabric", Tenant: "shared"}.Build()}.Build(),
									Size:      new(int32(2)),
								}.Build(),
							},
							NetworkAttachment: publicv1.ClusterNetworkAttachment_builder{
								Subnet: publicv1.SubnetLocalReference_builder{
									Id: defaults.subnetID,
								}.Build(),
								SecurityGroups: []*publicv1.SecurityGroupLocalReference{
									publicv1.SecurityGroupLocalReference_builder{Id: defaults.securityGroupID}.Build(),
								},
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).To(HaveOccurred())
				Expect(response).To(BeNil())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.FailedPrecondition))
				Expect(status.Message()).To(ContainSubstring(
					"no network port with role 'fabric'",
				))
			})

			It("Resolves bare_metal.instance_type reference by name", func() {
				response, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
					Object: publicv1.Cluster_builder{
						Metadata: publicv1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: publicv1.ClusterSpec_builder{
							Template: publicv1.ClusterTemplateReference_builder{
								Name: "test-bmit-template", Tenant: "shared",
							}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				object := response.GetObject()
				nodeSets := object.GetSpec().GetNodeSets()
				Expect(nodeSets).To(HaveKey("workers"))
				workersNodeSet := nodeSets["workers"]
				Expect(workersNodeSet.GetBareMetal().GetInstanceType().GetId()).To(Equal("bmit_standard"))
				Expect(workersNodeSet.GetBareMetal().GetInstanceType().GetName()).To(Equal("test-bmit-standard"))
			})
		})
	})

	Describe("Explicit fields", func() {
		var server *publicClusterCreationFixture

		BeforeEach(func() {
			var err error
			seedReadyDefaultNetworkingWithNAT(testTenant)

			publicServer, buildErr := NewClustersServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(buildErr).ToNot(HaveOccurred())
			server = &publicClusterCreationFixture{ClustersServer: publicServer, singleNodeSet: true}

			// Create a bare metal instance type:
			bmitDao, err := dao.NewGenericDAO[*privatev1.BareMetalInstanceType]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = bmitDao.Create().
				SetObject(privatev1.BareMetalInstanceType_builder{
					Id: "bmit_standard",
					Metadata: privatev1.Metadata_builder{
						Name:   "test-bmit-standard",
						Tenant: auth.SharedTenant,
					}.Build(),
					Spec: privatev1.BareMetalInstanceTypeSpec_builder{
						Hardware: privatev1.BareMetalHardwareSpec_builder{
							NetworkPorts: []*privatev1.BareMetalNetworkPortSpec{
								privatev1.BareMetalNetworkPortSpec_builder{
									Name: "data-0",
									Role: "fabric",
								}.Build(),
							},
						}.Build(),
					}.Build(),
				}.Build()).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())

			// Create template:
			templatesDao, err := dao.NewGenericDAO[*privatev1.ClusterTemplate]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = templatesDao.Create().
				SetObject(privatev1.ClusterTemplate_builder{
					Id:    "my_template",
					Title: "My template",
					Metadata: privatev1.Metadata_builder{
						Name:   "test-template",
						Tenant: testTenant,
					}.Build(),
				}.Build()).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())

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
		})

		It("Preserves explicit fields through create and get", func() {
			podCIDR := "10.128.0.0/14"
			serviceCIDR := "172.30.0.0/16"

			// Seed a non-default ClusterVersion so the assertion proves the explicit
			// value was preserved, not the system default applied.
			seedClusterVersion(ctx, privatev1.ClusterVersion_builder{
				Id: "cv-non-default",
				Metadata: privatev1.Metadata_builder{
					Name:   "4-18-0",
					Tenant: testTenant,
				}.Build(),
				Spec: privatev1.ClusterVersionSpec_builder{
					Image:   "quay.io/openshift-release-dev/ocp-release:4.18.0-multi",
					Enabled: proto.Bool(true),
					Version: "4.18.0",
					State:   privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_ACTIVE,
				}.Build(),
			}.Build())

			versionName := "4-18-0"
			createResponse, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
						Version:  &publicv1.ClusterVersionReference{Name: versionName},
						Network: publicv1.ClusterNetwork_builder{
							PodCidr:     &podCIDR,
							ServiceCidr: &serviceCIDR,
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			getResponse, err := server.Get(ctx, publicv1.ClustersGetRequest_builder{
				Id: createResponse.GetObject().GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			spec := getResponse.GetObject().GetSpec()

			Expect(spec.GetVersion().GetName()).To(Equal(versionName))
			Expect(spec.GetNetwork().GetPodCidr()).To(Equal(podCIDR))
			Expect(spec.GetNetwork().GetServiceCidr()).To(Equal(serviceCIDR))
		})

		It("Rejects invalid pod_cidr", func() {
			invalidCIDR := "not-a-cidr"
			_, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
						Network: publicv1.ClusterNetwork_builder{
							PodCidr: &invalidCIDR,
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("pod_cidr"))
		})

		It("Rejects invalid service_cidr", func() {
			validPodCIDR := "10.128.0.0/14"
			invalidCIDR := "999.999.999.999/99"
			_, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
						Network: publicv1.ClusterNetwork_builder{
							PodCidr:     &validPodCIDR,
							ServiceCidr: &invalidCIDR,
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("service_cidr"))
		})

		It("Accepts valid CIDRs", func() {
			podCIDR := "10.128.0.0/14"
			serviceCIDR := "172.30.0.0/16"
			response, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
						Network: publicv1.ClusterNetwork_builder{
							PodCidr:     &podCIDR,
							ServiceCidr: &serviceCIDR,
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetSpec().GetNetwork().GetPodCidr()).To(Equal(podCIDR))
			Expect(response.GetObject().GetSpec().GetNetwork().GetServiceCidr()).To(Equal(serviceCIDR))
		})

		It("Rejects invalid pod_cidr on update", func() {
			createResponse, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: "test-cluster",
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			invalidCIDR := "not-a-cidr"
			_, err = server.Update(ctx, publicv1.ClustersUpdateRequest_builder{
				Object: publicv1.Cluster_builder{
					Id: createResponse.GetObject().GetId(),
					Spec: publicv1.ClusterSpec_builder{
						Network: publicv1.ClusterNetwork_builder{
							PodCidr: &invalidCIDR,
						}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.network.pod_cidr"}},
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("pod_cidr"))
		})

		It("Rejects invalid service_cidr on update", func() {
			createResponse, err := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
				Object: publicv1.Cluster_builder{
					Metadata: publicv1.Metadata_builder{
						Name: "test-cluster",
					}.Build(),
					Spec: publicv1.ClusterSpec_builder{
						Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			invalidCIDR := "999.999.999.999/99"
			_, err = server.Update(ctx, publicv1.ClustersUpdateRequest_builder{
				Object: publicv1.Cluster_builder{
					Id: createResponse.GetObject().GetId(),
					Spec: publicv1.ClusterSpec_builder{
						Network: publicv1.ClusterNetwork_builder{
							ServiceCidr: &invalidCIDR,
						}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.network.service_cidr"}},
			}.Build())
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			Expect(status.Message()).To(ContainSubstring("service_cidr"))
		})

		Describe("Dry run", func() {
			It("Returns resolved cluster without persisting", func() {
				response, err := server.Create(dryRunCtx(), publicv1.ClustersCreateRequest_builder{
					Object: publicv1.Cluster_builder{
						Metadata: publicv1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: publicv1.ClusterSpec_builder{
							Template: publicv1.ClusterTemplateReference_builder{Id: "my_template"}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response).ToNot(BeNil())
				Expect(response.GetObject()).ToNot(BeNil())

				listResponse, err := server.List(ctx, publicv1.ClustersListRequest_builder{}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(listResponse.GetTotal()).To(Equal(int32(0)))
			})

			It("Returns same error as real creation for invalid template", func() {
				_, realErr := server.Create(ctx, publicv1.ClustersCreateRequest_builder{
					Object: publicv1.Cluster_builder{
						Metadata: publicv1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: publicv1.ClusterSpec_builder{
							Template: publicv1.ClusterTemplateReference_builder{Id: "non-existent"}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(realErr).To(HaveOccurred())

				_, dryRunErr := server.Create(dryRunCtx(), publicv1.ClustersCreateRequest_builder{
					Object: publicv1.Cluster_builder{
						Metadata: publicv1.Metadata_builder{
							Name: fmt.Sprintf("test-%s", uuid.NewString()[:8]),
						}.Build(),
						Spec: publicv1.ClusterSpec_builder{
							Template: publicv1.ClusterTemplateReference_builder{Id: "non-existent"}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				Expect(dryRunErr).To(HaveOccurred())
				Expect(grpcstatus.Code(dryRunErr)).To(Equal(grpcstatus.Code(realErr)))
				Expect(grpcstatus.Convert(dryRunErr).Message()).To(Equal(grpcstatus.Convert(realErr).Message()))
			})
		})
	})
})
