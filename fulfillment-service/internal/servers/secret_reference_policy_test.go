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

package servers

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/references"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("Public Secret reference validation errors", func() {
	It("uses the non-disclosing SSH key error for unresolved ssh_key references", func(ctx context.Context) {
		for _, lookupErr := range []error{
			errSecretReferenceMetadataNotFound,
			errSecretReferenceOutsideVisibility,
		} {
			candidate := publicv1.ComputeInstance_builder{
				Spec: publicv1.ComputeInstanceSpec_builder{
					SshKey: publicv1.SecretReference_builder{Name: "missing-key"}.Build(),
				}.Build(),
			}.Build()
			lookup := func(context.Context, string, string, string, string) (*references.ResolvedRef, error) {
				return nil, lookupErr
			}

			_, err := reconcilePublicSecretReferences(
				ctx, nil, candidate.ProtoReflect(), "tenant", "tenant", lookup,
			)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
			Expect(grpcstatus.Convert(err).Message()).To(Equal(sshKeyReferenceNotFoundMessage))
		}
	})

	It("uses the generic non-disclosing error outside SSH-key fields", func() {
		Expect(publicSecretReferenceNotFoundMessageForPath("spec.ssh_key")).To(Equal(sshKeyReferenceNotFoundMessage))
		Expect(publicSecretReferenceNotFoundMessageForPath("fields.other_reference")).To(
			Equal(publicSecretReferenceNotFoundMessage),
		)
	})
})
