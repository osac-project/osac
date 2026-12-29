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
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/osac-project/osac/fulfillment-service/internal/references"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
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

	It("delegates configured SSH-key reference subtrees to server validation", func() {
		candidate := publicv1.ComputeInstanceCatalogItem_builder{
			Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
				SshKey: publicv1.FullSecretReferenceFieldPolicy_builder{
					Locked: publicv1.SecretReference_builder{Id: "protected-secret", Project: "system"}.Build(),
				}.Build(),
			}.Build(),
		}.Build()
		lookupCalls := 0
		lookup := func(context.Context, string, string, string, string) (*references.ResolvedRef, error) {
			lookupCalls++
			return nil, errSecretReferenceOutsideVisibility
		}

		_, err := reconcilePublicSecretReferences(
			context.Background(), nil, candidate.ProtoReflect(), "tenant", "tenant", lookup, "fields.ssh_key",
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(lookupCalls).To(BeZero())
	})

	It("matches only configured Secret-reference paths and their descendants", func() {
		for _, testCase := range []struct {
			path       string
			paths      []string
			wantServer bool
		}{
			{path: "fields.ssh_key", paths: []string{"fields.ssh_key"}, wantServer: true},
			{path: "fields.ssh_key.locked", paths: []string{"fields.ssh_key"}, wantServer: true},
			{path: "fields.ssh_key_extra", paths: []string{"fields.ssh_key"}},
			{path: "fields.other", paths: []string{"fields.ssh_key"}},
			{path: "fields.ssh_key", paths: []string{"", "fields.ssh_key"}, wantServer: true},
			{path: "", paths: []string{"fields.ssh_key"}},
			{path: "fields.ssh_key", paths: nil},
		} {
			Expect(isServerValidatedPublicSecretReferencePath(testCase.path, testCase.paths)).
				To(Equal(testCase.wantServer), "path %q with registered paths %v", testCase.path, testCase.paths)
		}
	})
})

var _ = Describe("Public Secret reference schema", func() {
	It("keeps writable Secret references outside repeated and map fields", func() {
		objects := []proto.Message{
			&privatev1.Cluster{},
			&privatev1.ComputeInstance{},
			&privatev1.BareMetalInstance{},
			&privatev1.InstanceType{},
			&privatev1.BareMetalInstanceType{},
			&privatev1.ClusterTemplate{},
			&privatev1.ClusterCatalogItem{},
			&privatev1.ComputeInstanceCatalogItem{},
			&privatev1.BareMetalInstanceCatalogItem{},
		}
		type scope struct {
			name       protoreflect.FullName
			collection bool
		}
		visited := make(map[scope]bool)
		var check func(protoreflect.MessageDescriptor, bool)
		check = func(descriptor protoreflect.MessageDescriptor, collection bool) {
			if descriptor.Name() == "SecretReference" {
				Expect(collection).To(BeFalse(), "extend public update reconciliation before adding Secret references in collections")
				return
			}
			key := scope{name: descriptor.FullName(), collection: collection}
			if visited[key] {
				return
			}
			visited[key] = true
			fields := descriptor.Fields()
			for i := range fields.Len() {
				field := fields.Get(i)
				child := field.Message()
				if field.IsMap() {
					child = field.MapValue().Message()
				}
				if child != nil {
					check(child, collection || field.IsList() || field.IsMap())
				}
			}
		}
		for _, object := range objects {
			By(string(object.ProtoReflect().Descriptor().FullName()))
			check(object.ProtoReflect().Descriptor(), false)
		}
	})
})
