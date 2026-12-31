/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
the License. You may obtain a copy of the License at

   http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package servers

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("Document candidate validation", func() {
	ctx := context.Background()

	newSpec := func(fallback *string, variants map[string]*privatev1.DocumentVariant) *privatev1.Document {
		return privatev1.Document_builder{
			Spec: privatev1.DocumentSpec_builder{
				Fallback: fallback,
				Variants: variants,
			}.Build(),
		}.Build()
	}

	stringPtr := func(value string) *string {
		return &value
	}

	It("rejects aliases that canonicalize to duplicate variant keys", func() {
		document := newSpec(stringPtr("id"), map[string]*privatev1.DocumentVariant{
			"id": newVariant("Guide", "# Guide"),
			"in": newVariant("Guide", "# Guide"),
		})
		err := prepareDocumentCandidate(ctx, nil, document)
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(err.Error()).To(ContainSubstring(
			`variant keys "id" and "in" canonicalize to duplicate language tag "id"`))
	})

	It("matches a deprecated fallback spelling to the preferred variant", func() {
		document := newSpec(stringPtr("ja-Latn-hepburn-heploc"), map[string]*privatev1.DocumentVariant{
			"ja-Latn-hepburn-alalc97": newVariant("Guide", "# Guide"),
		})
		Expect(prepareDocumentCandidate(ctx, nil, document)).To(Succeed())
		Expect(document.GetSpec().GetFallback()).To(Equal("ja-Latn-alalc97"))
	})

	It("matches a preferred fallback spelling to the deprecated variant", func() {
		document := newSpec(stringPtr("ja-Latn-hepburn-alalc97"), map[string]*privatev1.DocumentVariant{
			"ja-Latn-hepburn-heploc": newVariant("Guide", "# Guide"),
		})
		Expect(prepareDocumentCandidate(ctx, nil, document)).To(Succeed())
		Expect(document.GetSpec().GetFallback()).To(Equal("ja-Latn-alalc97"))
	})

	It("does not treat und as an English fallback", func() {
		document := newSpec(nil, map[string]*privatev1.DocumentVariant{
			"und": newVariant("Guide", "# Guide"),
		})
		err := prepareDocumentCandidate(ctx, nil, document)
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(err.Error()).To(ContainSubstring("fallback is required when no English variant exists"))
	})

	It("does not treat i-default as an English fallback", func() {
		document := newSpec(nil, map[string]*privatev1.DocumentVariant{
			"i-default": newVariant("Guide", "# Guide"),
		})
		err := prepareDocumentCandidate(ctx, nil, document)
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(err.Error()).To(ContainSubstring("fallback is required when no English variant exists"))
	})

	It("accepts i-default as an explicit fallback", func() {
		document := newSpec(stringPtr("i-default"), map[string]*privatev1.DocumentVariant{
			"i-default": newVariant("Guide", "# Guide"),
		})
		Expect(prepareDocumentCandidate(ctx, nil, document)).To(Succeed())
		Expect(document.GetSpec().GetFallback()).To(Equal("i-default"))
	})

	It("rejects an explicit empty fallback", func() {
		document := newSpec(stringPtr(""), map[string]*privatev1.DocumentVariant{
			"en-US": newVariant("Guide", "# Guide"),
		})
		err := prepareDocumentCandidate(ctx, nil, document)
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(err.Error()).To(ContainSubstring("fallback must not be empty"))
	})

	It("rejects an invalid fallback", func() {
		document := newSpec(stringPtr("en_US"), map[string]*privatev1.DocumentVariant{
			"en-US": newVariant("Guide", "# Guide"),
		})
		err := prepareDocumentCandidate(ctx, nil, document)
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(err.Error()).To(ContainSubstring(`language tag "en_US" must not contain underscores`))
	})

	It("rejects a nil variant", func() {
		document := newSpec(stringPtr("en-US"), map[string]*privatev1.DocumentVariant{
			"en-US": nil,
		})
		err := prepareDocumentCandidate(ctx, nil, document)
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(err.Error()).To(ContainSubstring(`variant "en-US" is required`))
	})

	It("rejects every owner update-mask path", func() {
		paths := []string{
			"spec.owner",
			"spec.owner.cluster",
			"spec.owner.cluster.id",
			"spec.owner.cluster.name",
		}
		for _, path := range paths {
			request := privatev1.DocumentsUpdateRequest_builder{
				Object: privatev1.Document_builder{
					Id: "document-id",
					Spec: privatev1.DocumentSpec_builder{
						Owner: privatev1.DocumentOwner_builder{
							Cluster: privatev1.DocumentClusterOwner_builder{Id: "cluster-id"}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{path}},
			}.Build()
			err := normalizeDocumentUpdateRequest(request)
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument), "path %q", path)
			Expect(err.Error()).To(ContainSubstring("owner fields are immutable"), "path %q", path)
		}
	})

	It("accepts an Update that repoints fallback to another existing variant", func() {
		current := newSpec(stringPtr("en-US"), map[string]*privatev1.DocumentVariant{
			"en-US": newVariant("Guide", "# Guide"),
			"es-ES": newVariant("Guía", "# Guía"),
		})
		candidate := newSpec(stringPtr("es-ES"), map[string]*privatev1.DocumentVariant{
			"en-US": newVariant("Guide", "# Guide"),
			"es-ES": newVariant("Guía", "# Guía"),
		})
		Expect(prepareDocumentCandidate(ctx, current, candidate)).To(Succeed())
		Expect(candidate.GetSpec().GetFallback()).To(Equal("es-ES"))
	})

	It("rejects an absent spec", func() {
		document := privatev1.Document_builder{}.Build()
		err := prepareDocumentCandidate(ctx, nil, document)
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(err.Error()).To(ContainSubstring("spec is required"))
	})

})
