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
	"errors"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/references"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

type mapperReferenceNotFound struct{}

func (mapperReferenceNotFound) Error() string {
	return "reference not found"
}

func (mapperReferenceNotFound) IsNotFound() bool {
	return true
}

var _ = Describe("Generic mapper", func() {
	parseDate := func(text string) *timestamppb.Timestamp {
		value, err := time.Parse(time.RFC3339, text)
		Expect(err).ToNot(HaveOccurred())
		return timestamppb.New(value)
	}

	DescribeTable(
		"Copy cluster private to public",
		func(from *privatev1.Cluster, to *publicv1.Cluster, expected *publicv1.Cluster) {
			mapper, err := NewGenericMapper[*privatev1.Cluster, *publicv1.Cluster]().
				SetLogger(logger).
				SetStrict(false).
				Build()
			Expect(err).ToNot(HaveOccurred())
			err = mapper.Copy(ctx, from, to)
			Expect(err).ToNot(HaveOccurred())
			marshalOptions := protojson.MarshalOptions{
				UseProtoNames: true,
			}
			actualJson, err := marshalOptions.Marshal(to)
			Expect(err).ToNot(HaveOccurred())
			expectedJson, err := marshalOptions.Marshal(expected)
			Expect(err).ToNot(HaveOccurred())
			Expect(actualJson).To(MatchJSON(expectedJson))
		},
		Entry(
			"Nil",
			nil,
			nil,
			nil,
		),
		Entry(
			"Empty",
			&privatev1.Cluster{},
			&publicv1.Cluster{},
			&publicv1.Cluster{},
		),
		Entry(
			"Identifier",
			privatev1.Cluster_builder{
				Id: "123",
			}.Build(),
			&publicv1.Cluster{},
			publicv1.Cluster_builder{
				Id: "123",
			}.Build(),
		),
		Entry(
			"Creation timestamp",
			privatev1.Cluster_builder{
				Metadata: privatev1.Metadata_builder{
					CreationTimestamp: parseDate("2025-06-02T14:53:00Z"),
				}.Build(),
			}.Build(),
			&publicv1.Cluster{},
			publicv1.Cluster_builder{
				Metadata: publicv1.Metadata_builder{
					CreationTimestamp: parseDate("2025-06-02T14:53:00Z"),
				}.Build(),
			}.Build(),
		),
		Entry(
			"Deletion timestamp",
			privatev1.Cluster_builder{
				Metadata: privatev1.Metadata_builder{
					DeletionTimestamp: parseDate("2025-06-02T14:53:00Z"),
				}.Build(),
			}.Build(),
			&publicv1.Cluster{},
			publicv1.Cluster_builder{
				Metadata: publicv1.Metadata_builder{
					DeletionTimestamp: parseDate("2025-06-02T14:53:00Z"),
				}.Build(),
			}.Build(),
		),
		Entry(
			"Empty spec",
			privatev1.Cluster_builder{
				Spec: privatev1.ClusterSpec_builder{}.Build(),
			}.Build(),
			&publicv1.Cluster{},
			publicv1.Cluster_builder{
				Spec: publicv1.ClusterSpec_builder{}.Build(),
			}.Build(),
		),
		Entry(
			"Spec with node sets",
			privatev1.Cluster_builder{
				Spec: privatev1.ClusterSpec_builder{
					NodeSets: map[string]*privatev1.ClusterNodeSet{
						"my-node-set": privatev1.ClusterNodeSet_builder{
							BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "my_bmit"}.Build()}.Build(),
							Size:      proto.Int32(123),
						}.Build(),
						"your-node-set": privatev1.ClusterNodeSet_builder{
							BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "your_bmit"}.Build()}.Build(),
							Size:      proto.Int32(456),
						}.Build(),
					},
				}.Build(),
			}.Build(),
			&publicv1.Cluster{},
			publicv1.Cluster_builder{
				Spec: publicv1.ClusterSpec_builder{
					NodeSets: map[string]*publicv1.ClusterNodeSet{
						"my-node-set": publicv1.ClusterNodeSet_builder{
							BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "my_bmit"}.Build()}.Build(),
							Size:      proto.Int32(123),
						}.Build(),
						"your-node-set": publicv1.ClusterNodeSet_builder{
							BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "your_bmit"}.Build()}.Build(),
							Size:      proto.Int32(456),
						}.Build(),
					},
				}.Build(),
			}.Build(),
		),
		Entry(
			"Empty status",
			privatev1.Cluster_builder{
				Status: privatev1.ClusterStatus_builder{}.Build(),
			}.Build(),
			&publicv1.Cluster{},
			publicv1.Cluster_builder{
				Status: publicv1.ClusterStatus_builder{}.Build(),
			}.Build(),
		),
		Entry(
			"Status with state",
			privatev1.Cluster_builder{
				Status: privatev1.ClusterStatus_builder{
					State: privatev1.ClusterState_CLUSTER_STATE_READY,
				}.Build(),
			}.Build(),
			&publicv1.Cluster{},
			publicv1.Cluster_builder{
				Status: publicv1.ClusterStatus_builder{
					State: publicv1.ClusterState_CLUSTER_STATE_READY,
				}.Build(),
			}.Build(),
		),
		Entry(
			"Status with one conditions",
			privatev1.Cluster_builder{
				Status: privatev1.ClusterStatus_builder{
					Conditions: []*privatev1.ClusterCondition{
						privatev1.ClusterCondition_builder{
							Type:               privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_READY,
							Status:             privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
							LastTransitionTime: parseDate("2025-06-02T14:53:00Z"),
							Reason:             new("MyReason"),
							Message:            new("My message."),
						}.Build(),
					},
				}.Build(),
			}.Build(),
			&publicv1.Cluster{},
			publicv1.Cluster_builder{
				Status: publicv1.ClusterStatus_builder{
					Conditions: []*publicv1.ClusterCondition{
						publicv1.ClusterCondition_builder{
							Type:               publicv1.ClusterConditionType_CLUSTER_CONDITION_TYPE_READY,
							Status:             publicv1.ConditionStatus_CONDITION_STATUS_TRUE,
							LastTransitionTime: parseDate("2025-06-02T14:53:00Z"),
							Reason:             new("MyReason"),
							Message:            new("My message."),
						}.Build(),
					},
				}.Build(),
			}.Build(),
		),
		Entry(
			"Status with two conditions",
			privatev1.Cluster_builder{
				Status: privatev1.ClusterStatus_builder{
					Conditions: []*privatev1.ClusterCondition{
						privatev1.ClusterCondition_builder{
							Type:               privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_READY,
							Status:             privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
							LastTransitionTime: parseDate("2025-06-02T14:53:00Z"),
							Reason:             new("MyReason"),
							Message:            new("My message."),
						}.Build(),
						privatev1.ClusterCondition_builder{
							Type:               privatev1.ClusterConditionType_CLUSTER_CONDITION_TYPE_FAILED,
							Status:             privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
							LastTransitionTime: parseDate("2025-06-03T14:53:00Z"),
							Reason:             new("YourReason"),
							Message:            new("Your message."),
						}.Build(),
					},
				}.Build(),
			}.Build(),
			&publicv1.Cluster{},
			publicv1.Cluster_builder{
				Status: publicv1.ClusterStatus_builder{
					Conditions: []*publicv1.ClusterCondition{
						publicv1.ClusterCondition_builder{
							Type:               publicv1.ClusterConditionType_CLUSTER_CONDITION_TYPE_READY,
							Status:             publicv1.ConditionStatus_CONDITION_STATUS_TRUE,
							LastTransitionTime: parseDate("2025-06-02T14:53:00Z"),
							Reason:             new("MyReason"),
							Message:            new("My message."),
						}.Build(),
						publicv1.ClusterCondition_builder{
							Type:               publicv1.ClusterConditionType_CLUSTER_CONDITION_TYPE_FAILED,
							Status:             publicv1.ConditionStatus_CONDITION_STATUS_FALSE,
							LastTransitionTime: parseDate("2025-06-03T14:53:00Z"),
							Reason:             new("YourReason"),
							Message:            new("Your message."),
						}.Build(),
					},
				}.Build(),
			}.Build(),
		),
	)

	DescribeTable(
		"Merge cluster private to public",
		func(from *privatev1.Cluster, to *publicv1.Cluster, expected *publicv1.Cluster) {
			mapper, err := NewGenericMapper[*privatev1.Cluster, *publicv1.Cluster]().
				SetLogger(logger).
				SetStrict(false).
				Build()
			Expect(err).ToNot(HaveOccurred())
			err = mapper.Merge(ctx, from, to)
			Expect(err).ToNot(HaveOccurred())
			marshalOptions := protojson.MarshalOptions{
				UseProtoNames: true,
			}
			actualJson, err := marshalOptions.Marshal(to)
			Expect(err).ToNot(HaveOccurred())
			expectedJson, err := marshalOptions.Marshal(expected)
			Expect(err).ToNot(HaveOccurred())
			Expect(actualJson).To(MatchJSON(expectedJson))
		},
		Entry(
			"Replace scalar field",
			privatev1.Cluster_builder{
				Id: "new-id",
			}.Build(),
			publicv1.Cluster_builder{
				Id: "old-id",
			}.Build(),
			publicv1.Cluster_builder{
				Id: "new-id",
			}.Build(),
		),
		Entry(
			"Merge into empty target",
			privatev1.Cluster_builder{
				Id: "123",
				Metadata: privatev1.Metadata_builder{
					CreationTimestamp: parseDate("2025-06-02T14:53:00Z"),
				}.Build(),
			}.Build(),
			&publicv1.Cluster{},
			publicv1.Cluster_builder{
				Id: "123",
				Metadata: publicv1.Metadata_builder{
					CreationTimestamp: parseDate("2025-06-02T14:53:00Z"),
				}.Build(),
			}.Build(),
		),
		Entry(
			"Combine fields of nested messages",
			privatev1.Cluster_builder{
				Metadata: privatev1.Metadata_builder{
					CreationTimestamp: parseDate("2025-06-02T14:53:00Z"),
				}.Build(),
			}.Build(),
			publicv1.Cluster_builder{
				Metadata: publicv1.Metadata_builder{
					DeletionTimestamp: parseDate("2025-06-02T15:00:00Z"),
				}.Build(),
			}.Build(),
			publicv1.Cluster_builder{
				Metadata: publicv1.Metadata_builder{
					CreationTimestamp: parseDate("2025-06-02T14:53:00Z"),
					DeletionTimestamp: parseDate("2025-06-02T15:00:00Z"),
				}.Build(),
			}.Build(),
		),
		Entry(
			"Merge entries of maps",
			privatev1.Cluster_builder{
				Spec: privatev1.ClusterSpec_builder{
					NodeSets: map[string]*privatev1.ClusterNodeSet{
						"new-node-set": privatev1.ClusterNodeSet_builder{
							BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "new_bmit"}.Build()}.Build(),
							Size:      proto.Int32(789),
						}.Build(),
					},
				}.Build(),
			}.Build(),
			publicv1.Cluster_builder{
				Spec: publicv1.ClusterSpec_builder{
					NodeSets: map[string]*publicv1.ClusterNodeSet{
						"existing-node-set": publicv1.ClusterNodeSet_builder{
							BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "existing_bmit"}.Build()}.Build(),
							Size:      proto.Int32(456),
						}.Build(),
					},
				}.Build(),
			}.Build(),
			publicv1.Cluster_builder{
				Spec: publicv1.ClusterSpec_builder{
					NodeSets: map[string]*publicv1.ClusterNodeSet{
						"existing-node-set": publicv1.ClusterNodeSet_builder{
							BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "existing_bmit"}.Build()}.Build(),
							Size:      proto.Int32(456),
						}.Build(),
						"new-node-set": publicv1.ClusterNodeSet_builder{
							BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "new_bmit"}.Build()}.Build(),
							Size:      proto.Int32(789),
						}.Build(),
					},
				}.Build(),
			}.Build(),
		),
		Entry(
			"Replace map entry",
			privatev1.Cluster_builder{
				Spec: privatev1.ClusterSpec_builder{
					NodeSets: map[string]*privatev1.ClusterNodeSet{
						"node-set": privatev1.ClusterNodeSet_builder{
							BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "updated_bmit"}.Build()}.Build(),
							Size:      proto.Int32(999),
						}.Build(),
					},
				}.Build(),
			}.Build(),
			publicv1.Cluster_builder{
				Spec: publicv1.ClusterSpec_builder{
					NodeSets: map[string]*publicv1.ClusterNodeSet{
						"node-set": publicv1.ClusterNodeSet_builder{
							BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "original_bmit"}.Build()}.Build(),
							Size:      proto.Int32(123),
						}.Build(),
					},
				}.Build(),
			}.Build(),
			publicv1.Cluster_builder{
				Spec: publicv1.ClusterSpec_builder{
					NodeSets: map[string]*publicv1.ClusterNodeSet{
						"node-set": publicv1.ClusterNodeSet_builder{
							BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: "updated_bmit"}.Build()}.Build(),
							Size:      proto.Int32(999),
						}.Build(),
					},
				}.Build(),
			}.Build(),
		),
	)

	It("omits reserved keys only from public Metadata without mutating the source", func() {
		labels := map[string]string{
			"admin.osac.openshift.io/managed":       "system",
			"provider.admin.osac.openshift.io/id":   "provider",
			"fakeadmin.osac.openshift.io/ordinary":  "ordinary",
			"admin.osac.openshift.io.example/value": "ordinary",
			"admin.osac.openshift.io":               "slashless",
			"Admin.osac.openshift.io/managed":       "mixed-case",
			"osac.openshift.io/tenant":              "tenant-a",
		}
		annotations := map[string]string{
			"admin.osac.openshift.io/managed":      "system",
			"provider.admin.osac.openshift.io/id":  "provider",
			"fakeadmin.osac.openshift.io/ordinary": "ordinary",
		}
		privateObject := privatev1.Cluster_builder{
			Metadata: privatev1.Metadata_builder{
				Labels:      labels,
				Annotations: annotations,
			}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				NodeSets: map[string]*privatev1.ClusterNodeSet{
					"admin.osac.openshift.io/ordinary-map": privatev1.ClusterNodeSet_builder{
						Size: proto.Int32(1),
					}.Build(),
				},
			}.Build(),
		}.Build()
		original := proto.Clone(privateObject)

		mapper, err := NewGenericMapper[*privatev1.Cluster, *publicv1.Cluster]().
			SetLogger(logger).
			Build()
		Expect(err).ToNot(HaveOccurred())

		publicObject := &publicv1.Cluster{}
		Expect(mapper.Copy(ctx, privateObject, publicObject)).To(Succeed())
		Expect(publicObject.GetMetadata().GetLabels()).To(Equal(map[string]string{
			"fakeadmin.osac.openshift.io/ordinary":  "ordinary",
			"admin.osac.openshift.io.example/value": "ordinary",
			"admin.osac.openshift.io":               "slashless",
			"Admin.osac.openshift.io/managed":       "mixed-case",
			"osac.openshift.io/tenant":              "tenant-a",
		}))
		Expect(publicObject.GetMetadata().GetAnnotations()).To(Equal(map[string]string{
			"fakeadmin.osac.openshift.io/ordinary": "ordinary",
		}))
		Expect(publicObject.GetSpec().GetNodeSets()).To(HaveKey("admin.osac.openshift.io/ordinary-map"))
		Expect(proto.Equal(privateObject, original)).To(BeTrue())
	})

	It("restores reserved metadata from the current object", func() {
		current := privatev1.Cluster_builder{
			Metadata: privatev1.Metadata_builder{
				Labels: map[string]string{
					"admin.osac.openshift.io/managed":          "system-current",
					"operator.admin.osac.openshift.io/managed": "operator-current",
					"ordinary": "old",
				},
				Annotations: map[string]string{
					"admin.osac.openshift.io/owner": "system-current",
					"ordinary":                      "old",
				},
			}.Build(),
		}.Build()
		candidate := privatev1.Cluster_builder{
			Metadata: privatev1.Metadata_builder{
				Labels: map[string]string{
					"admin.osac.openshift.io/managed":          "stale-request-value",
					"operator.admin.osac.openshift.io/managed": "stale-operator-value",
					"ordinary": "updated",
					"new":      "added",
				},
				Annotations: map[string]string{"ordinary": "updated"},
			}.Build(),
		}.Build()
		originalCurrent := proto.Clone(current)

		restoreReservedMetadata(current, candidate)

		Expect(candidate.GetMetadata().GetLabels()).To(Equal(map[string]string{
			"admin.osac.openshift.io/managed":          "system-current",
			"operator.admin.osac.openshift.io/managed": "operator-current",
			"ordinary": "updated",
			"new":      "added",
		}))
		Expect(candidate.GetMetadata().GetAnnotations()).To(Equal(map[string]string{
			"admin.osac.openshift.io/owner": "system-current",
			"ordinary":                      "updated",
		}))
		Expect(proto.Equal(current, originalCurrent)).To(BeTrue())

		metadataOmittedCandidate := privatev1.Cluster_builder{}.Build()
		restoreReservedMetadata(current, metadataOmittedCandidate)
		Expect(metadataOmittedCandidate.GetMetadata().GetLabels()).To(Equal(map[string]string{
			"admin.osac.openshift.io/managed":          "system-current",
			"operator.admin.osac.openshift.io/managed": "operator-current",
		}))
		Expect(metadataOmittedCandidate.GetMetadata().GetAnnotations()).To(Equal(map[string]string{
			"admin.osac.openshift.io/owner": "system-current",
		}))
	})

	It("does not add omitted metadata when there are no reserved values to restore", func() {
		current := privatev1.Cluster_builder{
			Metadata: privatev1.Metadata_builder{
				Name:        "stored-cluster",
				Labels:      map[string]string{"ordinary": "stored"},
				Annotations: map[string]string{"ordinary": "stored"},
			}.Build(),
		}.Build()
		candidate := privatev1.Cluster_builder{}.Build()

		restoreReservedMetadata(current, candidate)

		Expect(candidate.GetMetadata()).To(BeNil())
	})

	It("rejects reserved metadata on public input before copying", func() {
		publicObject := publicv1.Cluster_builder{
			Id: "input-cluster",
			Metadata: publicv1.Metadata_builder{
				Name: "public-name",
				Labels: map[string]string{
					"admin.osac.openshift.io/managed":     "true",
					"provider.admin.osac.openshift.io/id": "provider-id",
				},
				Annotations: map[string]string{
					"admin.osac.openshift.io/owner": "system",
				},
			}.Build(),
		}.Build()
		privateObject := privatev1.Cluster_builder{
			Id: "unchanged-id",
			Metadata: privatev1.Metadata_builder{
				Name: "unchanged-name",
				Labels: map[string]string{
					"existing": "unchanged",
				},
			}.Build(),
		}.Build()
		originalSource := proto.Clone(publicObject)
		originalDestination := proto.Clone(privateObject)

		mapper, err := NewGenericMapper[*publicv1.Cluster, *privatev1.Cluster]().
			SetLogger(logger).
			Build()
		Expect(err).ToNot(HaveOccurred())

		err = mapper.Copy(ctx, publicObject, privateObject)
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
		Expect(grpcstatus.Convert(err).Message()).To(Equal(reservedMetadataError))
		Expect(proto.Equal(publicObject, originalSource)).To(BeTrue())
		Expect(proto.Equal(privateObject, originalDestination)).To(BeTrue())
	})

	It("rejects metadata description on public input before copying", func() {
		publicObject := publicv1.Cluster_builder{
			Id: "description-input-cluster",
			Metadata: publicv1.Metadata_builder{
				Name:        "public-name",
				Description: proto.String("document-id"),
			}.Build(),
		}.Build()
		privateObject := privatev1.Cluster_builder{
			Id: "unchanged-id",
			Metadata: privatev1.Metadata_builder{
				Name: "unchanged-name",
			}.Build(),
		}.Build()
		originalSource := proto.Clone(publicObject)
		originalDestination := proto.Clone(privateObject)

		mapper, err := NewGenericMapper[*publicv1.Cluster, *privatev1.Cluster]().
			SetLogger(logger).
			Build()
		Expect(err).ToNot(HaveOccurred())

		err = mapper.Copy(ctx, publicObject, privateObject)
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
		Expect(grpcstatus.Convert(err).Message()).To(Equal(metadataDescriptionReadOnlyError))
		Expect(proto.Equal(publicObject, originalSource)).To(BeTrue())
		Expect(proto.Equal(privateObject, originalDestination)).To(BeTrue())
	})

	It("omits reserved metadata from public SelfSubjectAccessReview projections", func() {
		privateObject := privatev1.SelfSubjectAccessReview_builder{
			Metadata: privatev1.Metadata_builder{
				Labels: map[string]string{
					"admin.osac.openshift.io/review": "private",
					"ordinary":                       "visible",
				},
			}.Build(),
		}.Build()

		mapper, err := NewGenericMapper[*privatev1.SelfSubjectAccessReview, *publicv1.SelfSubjectAccessReview]().
			SetLogger(logger).
			Build()
		Expect(err).ToNot(HaveOccurred())

		publicObject := &publicv1.SelfSubjectAccessReview{}
		Expect(mapper.Copy(ctx, privateObject, publicObject)).To(Succeed())
		Expect(publicObject.GetMetadata().GetLabels()).To(Equal(map[string]string{"ordinary": "visible"}))
		Expect(privateObject.GetMetadata().GetLabels()).To(HaveKeyWithValue("admin.osac.openshift.io/review", "private"))
	})

	It("redacts system-tenant full references in public projections", func() {
		privateObject := privatev1.Cluster_builder{
			Spec: privatev1.ClusterSpec_builder{
				Template: privatev1.ClusterTemplateReference_builder{
					Id: "system-template-id", Name: "system-template", Project: "internal",
					Tenant: "system",
				}.Build(),
				AddOnOperators: []*privatev1.AddOnOperatorReference{
					privatev1.AddOnOperatorReference_builder{
						Id: "system-addon-id", Name: "system-addon", Project: "internal",
						Tenant: "system",
					}.Build(),
					privatev1.AddOnOperatorReference_builder{
						Id: "shared-addon-id", Name: "shared-addon", Tenant: "shared", Shared: true,
					}.Build(),
				},
				NodeSets: map[string]*privatev1.ClusterNodeSet{
					"system-node": privatev1.ClusterNodeSet_builder{
						BareMetal: privatev1.ClusterBareMetalWorkers_builder{InstanceType: privatev1.BareMetalInstanceTypeReference_builder{
							Id: "system-instance-type-id", Name: "system-instance-type", Tenant: "system",
						}.Build()}.Build(),
					}.Build(),
				},
			}.Build(),
		}.Build()
		original := proto.Clone(privateObject)

		mapper, err := NewGenericMapper[*privatev1.Cluster, *publicv1.Cluster]().
			SetLogger(logger).
			Build()
		Expect(err).ToNot(HaveOccurred())

		publicObject := &publicv1.Cluster{}
		Expect(mapper.Copy(ctx, privateObject, publicObject)).To(Succeed())

		template := publicObject.GetSpec().GetTemplate()
		Expect(template).ToNot(BeNil())
		Expect(template.GetId()).To(BeEmpty())
		Expect(template.GetName()).To(BeEmpty())
		Expect(template.GetProject()).To(BeEmpty())
		Expect(template.GetTenant()).To(BeEmpty())
		Expect(template.GetShared()).To(BeFalse())

		operators := publicObject.GetSpec().GetAddOnOperators()
		Expect(operators).To(HaveLen(2))
		Expect(operators[0].GetId()).To(BeEmpty())
		Expect(operators[0].GetTenant()).To(BeEmpty())
		Expect(operators[1].GetId()).To(Equal("shared-addon-id"))
		Expect(operators[1].GetTenant()).To(Equal("shared"))
		Expect(operators[1].GetShared()).To(BeTrue())
		nodeSetRef := publicObject.GetSpec().GetNodeSets()["system-node"].GetBareMetal().GetInstanceType()
		Expect(nodeSetRef.GetId()).To(BeEmpty())
		Expect(nodeSetRef.GetTenant()).To(BeEmpty())
		Expect(proto.Equal(privateObject, original)).To(BeTrue())
	})

	It("redacts Secret references into protected scopes and preserves shared references", func() {
		cases := []struct {
			name         string
			ownerTenant  string
			reference    *privatev1.SecretReference
			shouldRedact bool
		}{
			{
				name:        "built-in system tenant",
				ownerTenant: "acme",
				reference: privatev1.SecretReference_builder{
					Id: "global-secret-id", Name: "global-secret", Project: "internal", Tenant: "system",
				}.Build(),
				shouldRedact: true,
			},
			{
				name:        "tenant reserved project",
				ownerTenant: "acme",
				reference: privatev1.SecretReference_builder{
					Id: "reserved-secret-id", Name: "reserved-secret", Project: "system",
				}.Build(),
				shouldRedact: true,
			},
			{
				name:        "tenant reserved project descendant",
				ownerTenant: "acme",
				reference: privatev1.SecretReference_builder{
					Id: "reserved-descendant-secret-id", Name: "nested-secret", Project: "system.workloads",
				}.Build(),
				shouldRedact: true,
			},
			{
				name:        "shared project with the same name",
				ownerTenant: "acme",
				reference: privatev1.SecretReference_builder{
					Id: "shared-secret-id", Name: "shared-secret", Project: "system", Tenant: "shared", Shared: true,
				}.Build(),
			},
			{
				name:        "ordinary tenant project",
				ownerTenant: "acme",
				reference: privatev1.SecretReference_builder{
					Id: "ordinary-secret-id", Name: "ordinary-secret", Project: "apps",
				}.Build(),
			},
			{
				name:        "empty reference",
				ownerTenant: "acme",
				reference:   privatev1.SecretReference_builder{}.Build(),
			},
		}

		mapper, err := NewGenericMapper[*privatev1.Cluster, *publicv1.Cluster]().
			SetLogger(logger).
			SetSecretReferenceLookup(func(
				_ context.Context, tenant, project, id, name string,
			) (*references.ResolvedRef, error) {
				return &references.ResolvedRef{
					ID: id, Name: name, Tenant: tenant, Project: project,
				}, nil
			}).
			Build()
		Expect(err).ToNot(HaveOccurred())

		for _, testCase := range cases {
			By(testCase.name)
			privateObject := privatev1.Cluster_builder{
				Metadata: privatev1.Metadata_builder{Tenant: testCase.ownerTenant}.Build(),
				Spec:     privatev1.ClusterSpec_builder{SshKey: testCase.reference}.Build(),
			}.Build()
			original := proto.Clone(privateObject)
			publicObject := &publicv1.Cluster{}

			Expect(mapper.Copy(ctx, privateObject, publicObject)).To(Succeed())
			publicReference := publicObject.GetSpec().GetSshKey()
			Expect(publicReference).ToNot(BeNil())
			if testCase.shouldRedact {
				Expect(publicReference.GetId()).To(BeEmpty())
				Expect(publicReference.GetName()).To(BeEmpty())
				Expect(publicReference.GetProject()).To(BeEmpty())
				Expect(publicReference.GetTenant()).To(BeEmpty())
				Expect(publicReference.GetShared()).To(BeFalse())
			} else if testCase.reference.GetId() != "" {
				Expect(publicReference.GetId()).To(Equal(testCase.reference.GetId()))
				Expect(publicReference.GetProject()).To(Equal(testCase.reference.GetProject()))
				Expect(publicReference.GetTenant()).To(Equal(testCase.reference.GetTenant()))
			} else {
				Expect(publicReference.GetId()).To(BeEmpty())
				Expect(publicReference.GetName()).To(BeEmpty())
			}
			Expect(proto.Equal(privateObject, original)).To(BeTrue())
		}
	})

	It("redacts nested Secret references in catalog policies", func() {
		privateObject := privatev1.ClusterCatalogItem_builder{
			Metadata: privatev1.Metadata_builder{Tenant: "acme"}.Build(),
			Fields: privatev1.ClusterCatalogItemFields_builder{
				SshKey: privatev1.FullSecretReferenceFieldPolicy_builder{
					Locked: privatev1.SecretReference_builder{
						Id: "system-secret-id", Tenant: "system", Project: "internal",
					}.Build(),
				}.Build(),
			}.Build(),
		}.Build()
		original := proto.Clone(privateObject)
		mapper, err := NewGenericMapper[*privatev1.ClusterCatalogItem, *publicv1.ClusterCatalogItem]().
			SetLogger(logger).
			Build()
		Expect(err).ToNot(HaveOccurred())

		publicObject := &publicv1.ClusterCatalogItem{}
		Expect(mapper.Copy(ctx, privateObject, publicObject)).To(Succeed())
		Expect(publicObject.GetFields().GetSshKey().GetLocked()).ToNot(BeNil())
		Expect(publicObject.GetFields().GetSshKey().GetLocked().GetId()).To(BeEmpty())
		Expect(publicObject.GetFields().GetSshKey().GetLocked().GetTenant()).To(BeEmpty())
		Expect(proto.Equal(privateObject, original)).To(BeTrue())
	})

	It("redacts local Secret references owned by the reserved system project", func() {
		privateObject := privatev1.Cluster_builder{
			Metadata: privatev1.Metadata_builder{Tenant: "acme", Project: "system"}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				PullSecretSecret: privatev1.SecretLocalReference_builder{
					Id: "local-secret-id", Name: "local-secret",
				}.Build(),
			}.Build(),
		}.Build()
		original := proto.Clone(privateObject)
		mapper, err := NewGenericMapper[*privatev1.Cluster, *publicv1.Cluster]().
			SetLogger(logger).
			Build()
		Expect(err).ToNot(HaveOccurred())

		publicObject := &publicv1.Cluster{}
		Expect(mapper.Copy(ctx, privateObject, publicObject)).To(Succeed())
		Expect(publicObject.GetSpec().GetPullSecretSecret()).ToNot(BeNil())
		Expect(publicObject.GetSpec().GetPullSecretSecret().GetId()).To(BeEmpty())
		Expect(publicObject.GetSpec().GetPullSecretSecret().GetName()).To(BeEmpty())
		Expect(proto.Equal(privateObject, original)).To(BeTrue())
	})

	It("redacts Secret references in repeated and map fields", func() {
		stringType := descriptorpb.FieldDescriptorProto_TYPE_STRING
		messageType := descriptorpb.FieldDescriptorProto_TYPE_MESSAGE
		optional := descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL
		repeated := descriptorpb.FieldDescriptorProto_LABEL_REPEATED
		field := func(name string, number int32, label descriptorpb.FieldDescriptorProto_Label,
			typeName descriptorpb.FieldDescriptorProto_Type, messageName string,
		) *descriptorpb.FieldDescriptorProto {
			result := &descriptorpb.FieldDescriptorProto{
				Name:   proto.String(name),
				Number: proto.Int32(number),
				Label:  label.Enum(),
				Type:   typeName.Enum(),
			}
			if messageName != "" {
				result.TypeName = proto.String(messageName)
			}
			return result
		}
		file, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
			Name:    proto.String("secret_reference_test.proto"),
			Package: proto.String("osac.tests.v1"),
			Syntax:  proto.String("proto3"),
			MessageType: []*descriptorpb.DescriptorProto{
				{
					Name: proto.String("SecretReference"),
					Field: []*descriptorpb.FieldDescriptorProto{
						field("id", 1, optional, stringType, ""),
						field("name", 2, optional, stringType, ""),
						field("project", 3, optional, stringType, ""),
						field("tenant", 4, optional, stringType, ""),
					},
				},
				{
					Name: proto.String("ReferenceCollection"),
					Field: []*descriptorpb.FieldDescriptorProto{
						field("singular", 1, optional, messageType, ".osac.tests.v1.SecretReference"),
						field("items", 2, repeated, messageType, ".osac.tests.v1.SecretReference"),
						field("by_name", 3, repeated, messageType, ".osac.tests.v1.ReferenceCollection.ByNameEntry"),
					},
					NestedType: []*descriptorpb.DescriptorProto{
						{
							Name:    proto.String("ByNameEntry"),
							Options: &descriptorpb.MessageOptions{MapEntry: proto.Bool(true)},
							Field: []*descriptorpb.FieldDescriptorProto{
								field("key", 1, optional, stringType, ""),
								field("value", 2, optional, messageType, ".osac.tests.v1.SecretReference"),
							},
						},
					},
				},
			},
		}, nil)
		Expect(err).ToNot(HaveOccurred())

		referenceDescriptor := file.Messages().ByName("SecretReference")
		collectionDescriptor := file.Messages().ByName("ReferenceCollection")
		collection := dynamicpb.NewMessage(collectionDescriptor)
		makeReference := func(id string) protoreflect.Value {
			reference := dynamicpb.NewMessage(referenceDescriptor)
			reference.Set(referenceDescriptor.Fields().ByName("id"), protoreflect.ValueOfString(id))
			reference.Set(referenceDescriptor.Fields().ByName("project"), protoreflect.ValueOfString("system"))
			return protoreflect.ValueOfMessage(reference)
		}
		collection.Set(collectionDescriptor.Fields().ByName("singular"), makeReference("singular-secret"))
		collection.Mutable(collectionDescriptor.Fields().ByName("items")).List().Append(makeReference("list-secret"))
		collection.Mutable(collectionDescriptor.Fields().ByName("by_name")).Map().Set(
			protoreflect.ValueOfString("key").MapKey(), makeReference("map-secret"),
		)

		Expect(filterSystemTenantReferences(ctx, collection.ProtoReflect(), "acme", "apps", nil, nil)).To(Succeed())
		Expect(collection.Get(collectionDescriptor.Fields().ByName("singular")).Message().Get(
			referenceDescriptor.Fields().ByName("id")).String()).To(BeEmpty())
		Expect(collection.Get(collectionDescriptor.Fields().ByName("items")).List().Get(0).Message().Get(
			referenceDescriptor.Fields().ByName("id")).String()).To(BeEmpty())
		Expect(collection.Get(collectionDescriptor.Fields().ByName("by_name")).Map().Get(
			protoreflect.ValueOfString("key").MapKey()).Message().Get(
			referenceDescriptor.Fields().ByName("id")).String()).To(BeEmpty())
	})

	It("resolves ID-only Secret references using metadata before public redaction", func() {
		privateObject := privatev1.Cluster_builder{
			Metadata: privatev1.Metadata_builder{Tenant: "acme"}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				SshKey: privatev1.SecretReference_builder{Id: "secret-id"}.Build(),
			}.Build(),
		}.Build()
		original := proto.Clone(privateObject)
		lookup := func(
			_ context.Context, tenant, project, id, name string,
		) (*references.ResolvedRef, error) {
			Expect(tenant).To(Equal("acme"))
			Expect(project).To(BeEmpty())
			Expect(id).To(Equal("secret-id"))
			Expect(name).To(BeEmpty())
			return &references.ResolvedRef{ID: id, Tenant: tenant, Project: "system"}, nil
		}
		mapper, err := NewGenericMapper[*privatev1.Cluster, *publicv1.Cluster]().
			SetLogger(logger).
			SetSecretReferenceLookup(lookup).
			Build()
		Expect(err).ToNot(HaveOccurred())

		publicObject := &publicv1.Cluster{}
		Expect(mapper.Copy(ctx, privateObject, publicObject)).To(Succeed())
		Expect(publicObject.GetSpec().GetSshKey()).ToNot(BeNil())
		Expect(publicObject.GetSpec().GetSshKey().GetId()).To(BeEmpty())
		Expect(proto.Equal(privateObject, original)).To(BeTrue())
	})

	It("resolves ID-based Secret references without inheriting or trusting a project", func() {
		testCases := []struct {
			name           string
			referenceScope string
			lookupProject  string
		}{
			{
				name:          "empty reference project uses the tenant default",
				lookupProject: "",
			},
			{
				name:           "explicit reference project still resolves ID metadata",
				referenceScope: "apps",
				lookupProject:  "apps",
			},
		}

		for _, testCase := range testCases {
			By(testCase.name)
			privateObject := privatev1.Cluster_builder{
				Metadata: privatev1.Metadata_builder{Tenant: "acme", Project: "apps"}.Build(),
				Spec: privatev1.ClusterSpec_builder{
					SshKey: privatev1.SecretReference_builder{
						Id: "secret-id", Project: testCase.referenceScope,
					}.Build(),
				}.Build(),
			}.Build()
			original := proto.Clone(privateObject)
			lookupCalls := 0
			lookup := func(
				_ context.Context, tenant, project, id, name string,
			) (*references.ResolvedRef, error) {
				lookupCalls++
				Expect(tenant).To(Equal("acme"))
				Expect(project).To(Equal(testCase.lookupProject))
				Expect(id).To(Equal("secret-id"))
				Expect(name).To(BeEmpty())
				return &references.ResolvedRef{ID: id, Tenant: tenant, Project: "system"}, nil
			}
			mapper, err := NewGenericMapper[*privatev1.Cluster, *publicv1.Cluster]().
				SetLogger(logger).
				SetSecretReferenceLookup(lookup).
				Build()
			Expect(err).ToNot(HaveOccurred())

			publicObject := &publicv1.Cluster{}
			Expect(mapper.Copy(ctx, privateObject, publicObject)).To(Succeed())
			Expect(lookupCalls).To(Equal(1))
			Expect(publicObject.GetSpec().GetSshKey()).ToNot(BeNil())
			Expect(publicObject.GetSpec().GetSshKey().GetId()).To(BeEmpty())
			Expect(proto.Equal(privateObject, original)).To(BeTrue())
		}
	})

	It("batches ID-based Secret metadata lookups across list items", func() {
		privateObjects := []*privatev1.Cluster{
			privatev1.Cluster_builder{
				Metadata: privatev1.Metadata_builder{Tenant: "acme"}.Build(),
				Spec: privatev1.ClusterSpec_builder{
					SshKey: privatev1.SecretReference_builder{Id: "protected-secret-id"}.Build(),
				}.Build(),
			}.Build(),
			privatev1.Cluster_builder{
				Metadata: privatev1.Metadata_builder{Tenant: "acme"}.Build(),
				Spec: privatev1.ClusterSpec_builder{
					SshKey: privatev1.SecretReference_builder{Id: "ordinary-secret-id"}.Build(),
				}.Build(),
			}.Build(),
		}
		batchCalls := 0
		singleCalls := 0
		mapper, err := NewGenericMapper[*privatev1.Cluster, *publicv1.Cluster]().
			SetLogger(logger).
			SetSecretReferenceLookup(func(
				_ context.Context, tenant, project, id, name string,
			) (*references.ResolvedRef, error) {
				singleCalls++
				return &references.ResolvedRef{ID: id, Tenant: tenant, Project: project}, nil
			}).
			SetSecretReferenceBatchLookup(func(
				_ context.Context,
				requests []secretReferenceLookupRequest,
			) (map[secretReferenceLookupRequest]secretReferenceLookupResult, error) {
				batchCalls++
				results := make(map[secretReferenceLookupRequest]secretReferenceLookupResult, len(requests))
				for _, request := range requests {
					project := "apps"
					if request.id == "protected-secret-id" {
						project = "system"
					}
					results[request] = secretReferenceLookupResult{
						resolved: &references.ResolvedRef{
							ID: request.id, Name: request.name, Tenant: request.tenant, Project: project,
						},
					}
				}
				return results, nil
			}).
			Build()
		Expect(err).ToNot(HaveOccurred())

		preparedContext, err := mapper.prepareSecretReferenceLookups(ctx, privateObjects...)
		Expect(err).ToNot(HaveOccurred())
		Expect(batchCalls).To(Equal(1))

		publicObjects := make([]*publicv1.Cluster, len(privateObjects))
		for index, privateObject := range privateObjects {
			publicObjects[index] = &publicv1.Cluster{}
			Expect(mapper.Copy(preparedContext, privateObject, publicObjects[index])).To(Succeed())
		}
		Expect(singleCalls).To(BeZero())
		Expect(publicObjects[0].GetSpec().GetSshKey().GetId()).To(BeEmpty())
		Expect(publicObjects[1].GetSpec().GetSshKey().GetId()).To(Equal("ordinary-secret-id"))
	})

	It("withholds a Secret reference when metadata lookup fails", func() {
		privateObject := privatev1.Cluster_builder{
			Metadata: privatev1.Metadata_builder{Tenant: "acme"}.Build(),
			Spec: privatev1.ClusterSpec_builder{
				SshKey: privatev1.SecretReference_builder{Id: "secret-id"}.Build(),
			}.Build(),
		}.Build()
		lookupErr := errors.New("lookup failed for secret-id")
		lookup := func(
			_ context.Context, _, _, _, _ string,
		) (*references.ResolvedRef, error) {
			return nil, lookupErr
		}
		mapper, err := NewGenericMapper[*privatev1.Cluster, *publicv1.Cluster]().
			SetLogger(logger).
			SetSecretReferenceLookup(lookup).
			Build()
		Expect(err).ToNot(HaveOccurred())

		publicObject := &publicv1.Cluster{}
		err = mapper.Copy(ctx, privateObject, publicObject)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).NotTo(ContainSubstring("secret-id"))
		Expect(errors.Is(err, lookupErr)).To(BeTrue())
		Expect(publicObject.GetSpec().GetSshKey()).ToNot(BeNil())
		Expect(publicObject.GetSpec().GetSshKey().GetId()).To(BeEmpty())
	})

	It("resolves ID-only user references before public redaction", func() {
		privateObject := privatev1.ProjectMembership_builder{
			Metadata: privatev1.Metadata_builder{Tenant: "acme"}.Build(),
			Spec: privatev1.ProjectMembershipSpec_builder{
				Users: []*privatev1.UserReference{
					privatev1.UserReference_builder{Id: "system-user-id"}.Build(),
					privatev1.UserReference_builder{Id: "regular-user-id"}.Build(),
					privatev1.UserReference_builder{Id: "shared-user-id"}.Build(),
					privatev1.UserReference_builder{Id: "unavailable-user-id"}.Build(),
					privatev1.UserReference_builder{Id: "explicit-tenant-user-id", Tenant: "acme"}.Build(),
				},
			}.Build(),
		}.Build()

		lookup := func(
			_ context.Context, tenant, project, id, name string,
		) (*references.ResolvedRef, error) {
			Expect(tenant).To(BeElementOf("acme", "shared"))
			Expect(project).To(BeEmpty())
			Expect(name).To(BeEmpty())
			switch id {
			case "system-user-id":
				return nil, mapperReferenceNotFound{}
			case "regular-user-id":
				if tenant == "acme" {
					return &references.ResolvedRef{ID: id, Tenant: "acme"}, nil
				}
			case "shared-user-id":
				if tenant == "shared" {
					return &references.ResolvedRef{ID: id, Tenant: "shared"}, nil
				}
			default:
			}
			return nil, mapperReferenceNotFound{}
		}
		mapper, err := NewGenericMapper[*privatev1.ProjectMembership, *publicv1.ProjectMembership]().
			SetLogger(logger).
			SetUserReferenceLookup(lookup).
			Build()
		Expect(err).ToNot(HaveOccurred())

		publicObject := &publicv1.ProjectMembership{}
		Expect(mapper.Copy(ctx, privateObject, publicObject)).To(Succeed())

		users := publicObject.GetSpec().GetUsers()
		Expect(users).To(HaveLen(5))
		Expect(users[0].GetId()).To(BeEmpty())
		Expect(users[0].GetTenant()).To(BeEmpty())
		Expect(users[1].GetId()).To(Equal("regular-user-id"))
		Expect(users[1].GetTenant()).To(BeEmpty())
		Expect(users[2].GetId()).To(Equal("shared-user-id"))
		Expect(users[3].GetId()).To(BeEmpty())
		Expect(users[4].GetId()).To(Equal("explicit-tenant-user-id"))
		Expect(users[4].GetTenant()).To(Equal("acme"))
	})

	It("preserves system-tenant full references in private mappings", func() {
		publicObject := publicv1.Cluster_builder{
			Spec: publicv1.ClusterSpec_builder{
				Template: publicv1.ClusterTemplateReference_builder{
					Id: "system-template-id", Name: "system-template", Tenant: "system",
				}.Build(),
			}.Build(),
		}.Build()

		mapper, err := NewGenericMapper[*publicv1.Cluster, *privatev1.Cluster]().
			SetLogger(logger).
			Build()
		Expect(err).ToNot(HaveOccurred())

		privateObject := &privatev1.Cluster{}
		Expect(mapper.Copy(ctx, publicObject, privateObject)).To(Succeed())
		Expect(privateObject.GetSpec().GetTemplate().GetId()).To(Equal("system-template-id"))
		Expect(privateObject.GetSpec().GetTemplate().GetTenant()).To(Equal("system"))
	})
})
