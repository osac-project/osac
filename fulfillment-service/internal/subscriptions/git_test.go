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

package subscriptions

import (
	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func subscriptionSpecWithGroups(org string, groups ...string) *publicv1.SubscriptionSpec {
	return publicv1.SubscriptionSpec_builder{
		Organization: publicv1.SubscriptionOrganization_builder{Id: org}.Build(),
		Owner:        publicv1.SubscriptionOwner_builder{Groups: groups}.Build(),
	}.Build()
}

var _ = Describe("Subscription owner group qualification", func() {
	DescribeTable("qualifies or rejects each group list",
		func(spec *publicv1.SubscriptionSpec, want []string, wantErr codes.Code) {
			got, err := qualifiedSubscriptionGroups(spec)
			if wantErr != codes.OK {
				Expect(status.Code(err)).To(Equal(wantErr))
				return
			}
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(Equal(want))
		},
		Entry("qualifies a bare tenant group", subscriptionSpecWithGroups("org-uuid", "developers"), []string{"org-uuid/developers"}, codes.OK),
		Entry("keeps a same-org prefixed group", subscriptionSpecWithGroups("org-uuid", "org-uuid/developers"), []string{"org-uuid/developers"}, codes.OK),
		Entry("collapses duplicate groups", subscriptionSpecWithGroups("org-uuid", "developers", "developers"), []string{"org-uuid/developers"}, codes.OK),
		Entry("rejects another org's group", subscriptionSpecWithGroups("org-uuid", "other-org/developers"), nil, codes.InvalidArgument),
		Entry("keeps allowlisted OpenShift groups bare", subscriptionSpecWithGroups("org-uuid", "system:cluster-admins", "system:masters", "developers"), []string{"system:cluster-admins", "system:masters", "org-uuid/developers"}, codes.OK),
		Entry("rejects unknown system groups", subscriptionSpecWithGroups("org-uuid", "system:oauth"), nil, codes.InvalidArgument),
		Entry("rejects empty group names", subscriptionSpecWithGroups("org-uuid", ""), nil, codes.InvalidArgument),
	)
})
