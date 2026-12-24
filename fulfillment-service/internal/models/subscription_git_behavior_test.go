/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package models

import (
	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
)

var _ = Describe("Subscription persistence behavior", func() {
	var stored, incoming *publicv1.Subscription

	BeforeEach(func() {
		stored = publicv1.Subscription_builder{
			Id: "tenant-a-access",
			Metadata: publicv1.Metadata_builder{
				Name: "tenant-a-access", Labels: map[string]string{"keep": "yes"}, Annotations: map[string]string{"old": "value"},
			}.Build(),
			Spec: publicv1.SubscriptionSpec_builder{
				Organization: publicv1.SubscriptionOrganization_builder{Id: "tenant-a"}.Build(),
				Owner:        publicv1.SubscriptionOwner_builder{Groups: []string{"developers"}}.Build(),
				ModelRefs:    []*publicv1.SubscriptionModelRef{publicv1.SubscriptionModelRef_builder{Name: "granite-3b"}.Build()},
				Priority:     5,
			}.Build(),
		}.Build()
		incoming = publicv1.Subscription_builder{
			Id: "tenant-a-access",
			Metadata: publicv1.Metadata_builder{
				Name: "tenant-a-access", Labels: map[string]string{"replace": "me"}, Annotations: map[string]string{"new": "annotation"},
			}.Build(),
			Spec: publicv1.SubscriptionSpec_builder{
				Owner:     publicv1.SubscriptionOwner_builder{Users: []string{"user@example.test"}}.Build(),
				ModelRefs: []*publicv1.SubscriptionModelRef{publicv1.SubscriptionModelRef_builder{Name: "llama-8b"}.Build()},
				Priority:  9,
			}.Build(),
		}.Build()
	})

	It("applies selected update paths independently and replaces selected maps", func() {
		paths, err := SubscriptionUpdatePaths(&fieldmaskpb.FieldMask{Paths: []string{
			"metadata.labels", "spec.owner", "spec.priority",
		}}, incoming)
		Expect(err).NotTo(HaveOccurred())
		merged := MergeSubscription(stored, incoming, paths)
		Expect(merged.GetMetadata().GetLabels()).To(Equal(map[string]string{"replace": "me"}))
		Expect(merged.GetMetadata().GetAnnotations()).To(Equal(map[string]string{"old": "value"}))
		Expect(merged.GetSpec().GetOwner().GetGroups()).To(BeEmpty())
		Expect(merged.GetSpec().GetOwner().GetUsers()).To(Equal([]string{"user@example.test"}))
		Expect(merged.GetSpec().GetPriority()).To(Equal(int32(9)))
		Expect(merged.GetSpec().GetModelRefs()[0].GetName()).To(Equal("granite-3b"))
	})

	It("changes only the selected keys of a map", func() {
		stored.GetMetadata().SetLabels(map[string]string{"keep": "yes", "team": "a", "stale": "x"})
		incoming.GetMetadata().SetLabels(map[string]string{"team": "b", "ignored": "y"})
		paths, err := SubscriptionUpdatePaths(&fieldmaskpb.FieldMask{Paths: []string{
			"metadata.labels.team", "metadata.labels.stale", "metadata.annotations.new",
		}}, incoming)
		Expect(err).NotTo(HaveOccurred())
		merged := MergeSubscription(stored, incoming, paths)
		Expect(merged.GetMetadata().GetLabels()).To(Equal(map[string]string{"keep": "yes", "team": "b"}))
		Expect(merged.GetMetadata().GetAnnotations()).To(Equal(map[string]string{"old": "value", "new": "annotation"}))
	})

	It("clears inference_priority when the update omits the spec", func() {
		stored.GetSpec().SetInferencePriority(10)
		incoming.ClearSpec()
		paths, err := SubscriptionUpdatePaths(&fieldmaskpb.FieldMask{Paths: []string{"spec.inference_priority"}}, incoming)
		Expect(err).NotTo(HaveOccurred())
		merged := MergeSubscription(stored, incoming, paths)
		Expect(merged.GetSpec().HasInferencePriority()).To(BeFalse())
		Expect(merged.GetSpec().GetPriority()).To(Equal(int32(5)))
	})

	It("uses present writable fields when the update mask is empty", func() {
		paths, err := SubscriptionUpdatePaths(nil, incoming)
		Expect(err).NotTo(HaveOccurred())
		Expect(paths.labels).To(BeTrue())
		Expect(paths.annotations).To(BeTrue())
		Expect(paths.wholeSpec).To(BeTrue())
		merged := MergeSubscription(stored, incoming, paths)
		Expect(merged.GetSpec().GetModelRefs()[0].GetName()).To(Equal("llama-8b"))
		Expect(merged.GetSpec().GetPriority()).To(Equal(int32(9)))
	})

	It("rejects unsupported nested owner paths", func() {
		_, err := SubscriptionUpdatePaths(&fieldmaskpb.FieldMask{Paths: []string{"spec.owner.users"}}, incoming)
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(status.Convert(err).Message()).To(ContainSubstring(`"spec.owner.users"`))
	})

	It("round trips generated objects through the Subscription document", func() {
		subscription := publicTestSubscription("tenant-a-access")
		subscription.GetMetadata().SetAnnotations(map[string]string{"custom": "kept"})
		data, err := renderSubscriptionDoc(subscription, DefaultSubscriptionNamespace, 7)
		Expect(err).NotTo(HaveOccurred())
		doc, err := parseSubscriptionDoc(subscription.GetId(), data)
		Expect(err).NotTo(HaveOccurred())
		Expect(doc.object.GetMetadata().GetVersion()).To(Equal(int32(7)))
		Expect(doc.object.GetMetadata().GetAnnotations()).NotTo(HaveKey(subscriptionVersionAnnotation))
		Expect(doc.object.GetMetadata().GetAnnotations()["custom"]).To(Equal("kept"))
		Expect(doc.object.GetSpec().GetOwner().GetGroups()).To(Equal([]string{"developers"}))
		Expect(doc.object.GetSpec().GetModelRefs()[0].GetNamespace()).To(Equal(DefaultSubscriptionNamespace))
		Expect(doc.policy).NotTo(BeNil())
		Expect(doc.policy.GetId()).To(Equal(subscriptionPolicyName(subscription.GetId())))
	})
})

func publicTestSubscription(id string) *publicv1.Subscription {
	return publicv1.Subscription_builder{
		Id:       id,
		Metadata: publicv1.Metadata_builder{Name: id}.Build(),
		Spec: publicv1.SubscriptionSpec_builder{
			Organization: publicv1.SubscriptionOrganization_builder{Id: "tenant-a"}.Build(),
			Owner:        publicv1.SubscriptionOwner_builder{Groups: []string{"developers"}}.Build(),
			ModelRefs: []*publicv1.SubscriptionModelRef{publicv1.SubscriptionModelRef_builder{
				Name: "granite-3b", TokenRateLimits: []*publicv1.TokenRateLimit{publicv1.TokenRateLimit_builder{Limit: 1000, Window: "1m"}.Build()},
			}.Build()},
		}.Build(),
	}.Build()
}
