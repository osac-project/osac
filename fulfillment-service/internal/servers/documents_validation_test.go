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
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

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

	newVariant := func(title string, content string) *privatev1.DocumentVariant {
		return privatev1.DocumentVariant_builder{
			Title:   title,
			Content: []byte(content),
		}.Build()
	}

	stringPtr := func(value string) *string {
		return &value
	}

	It("canonicalizes variant keys and fallback", func() {
		document := newSpec(stringPtr("en-us"), map[string]*privatev1.DocumentVariant{
			"en-us": newVariant("Guide", "# Guide"),
			"es-es": newVariant("Guía", "# Guía"),
		})
		Expect(prepareDocumentCandidate(ctx, nil, document)).To(Succeed())
		Expect(document.GetSpec().GetFallback()).To(Equal("en-US"))
		Expect(document.GetSpec().GetVariants()).To(HaveLen(2))
		Expect(document.GetSpec().GetVariants()).To(HaveKey("en-US"))
		Expect(document.GetSpec().GetVariants()).To(HaveKey("es-ES"))
	})

	It("rejects duplicate canonical variant keys", func() {
		document := newSpec(stringPtr("en-US"), map[string]*privatev1.DocumentVariant{
			"EN-US": newVariant("Guide", "# Guide"),
			"en-us": newVariant("Guide", "# Guide"),
		})
		err := prepareDocumentCandidate(ctx, nil, document)
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(err.Error()).To(ContainSubstring(
			`variant keys "EN-US" and "en-us" canonicalize to duplicate language tag "en-US"`))
	})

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

	It("defaults Create fallback to the first English variant", func() {
		document := newSpec(nil, map[string]*privatev1.DocumentVariant{
			"en-GB": newVariant("Guide", "# Guide"),
			"en-US": newVariant("Guide", "# Guide"),
			"es-ES": newVariant("Guía", "# Guía"),
		})
		Expect(prepareDocumentCandidate(ctx, nil, document)).To(Succeed())
		Expect(document.GetSpec().GetFallback()).To(Equal("en-GB"))
	})

	It("does not treat und as an English fallback", func() {
		document := newSpec(nil, map[string]*privatev1.DocumentVariant{
			"und": newVariant("Guide", "# Guide"),
		})
		err := prepareDocumentCandidate(ctx, nil, document)
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(err.Error()).To(ContainSubstring("fallback is required when no English variant exists"))
	})

	It("rejects a missing fallback on Update", func() {
		current := newSpec(stringPtr("en-US"), map[string]*privatev1.DocumentVariant{
			"en-US": newVariant("Guide", "# Guide"),
		})
		candidate := newSpec(nil, map[string]*privatev1.DocumentVariant{
			"en-US": newVariant("Guide", "# Guide"),
		})
		err := prepareDocumentCandidate(ctx, current, candidate)
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(err.Error()).To(ContainSubstring("fallback is required"))
	})

	It("rejects an explicit empty fallback", func() {
		document := newSpec(stringPtr(""), map[string]*privatev1.DocumentVariant{
			"en-US": newVariant("Guide", "# Guide"),
		})
		err := prepareDocumentCandidate(ctx, nil, document)
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(err.Error()).To(ContainSubstring("fallback must not be empty"))
	})

	It("rejects a dangling fallback", func() {
		document := newSpec(stringPtr("pt-BR"), map[string]*privatev1.DocumentVariant{
			"en-US": newVariant("Guide", "# Guide"),
			"es-ES": newVariant("Guía", "# Guía"),
		})
		err := prepareDocumentCandidate(ctx, nil, document)
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(err.Error()).To(ContainSubstring(`fallback "pt-BR" does not match any variant`))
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

	DescribeTable("validates variant content",
		func(title string, content string, expectedError string) {
			document := newSpec(stringPtr("en-US"), map[string]*privatev1.DocumentVariant{
				"en-US": newVariant(title, content),
			})
			err := prepareDocumentCandidate(ctx, nil, document)
			if expectedError == "" {
				Expect(err).To(Succeed())
				return
			}
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
			Expect(err.Error()).To(ContainSubstring(expectedError))
		},
		Entry("accepts a title-only variant", "Guide", "", ""),
		Entry("accepts a content-only variant", "", "# Guide", ""),
		Entry("rejects a both-blank variant", " ", "  ", `variant "en-US" must have a title or content`),
		Entry("accepts a title with 256 multibyte code points", strings.Repeat("é", 256), "", ""),
		Entry("rejects a title with 257 multibyte code points", strings.Repeat("é", 257), "",
			`title for variant "en-US" exceeds 256 Unicode code points`),
		Entry("accepts content at the byte boundary", "Guide", strings.Repeat("a", 65536), ""),
		Entry("rejects content over the byte boundary", "Guide", strings.Repeat("a", 65537),
			`content for variant "en-US" exceeds 65536 bytes`),
	)

	It("accepts a document at the aggregate limit", func() {
		variants := map[string]*privatev1.DocumentVariant{}
		keys := []string{
			"en", "es", "fr", "de", "it", "pt", "ru", "ja",
			"ko", "zh", "ar", "hi", "nl", "sv", "pl", "tr",
		}
		fallbackBytes := len("en")
		keyBytes := 0
		for _, key := range keys {
			keyBytes += len(key)
		}
		for index, key := range keys {
			contentSize := 65536
			if index == len(keys)-1 {
				contentSize = 1048576 - 65536*(len(keys)-1) - keyBytes - fallbackBytes
			}
			variants[key] = newVariant("", strings.Repeat("a", contentSize))
		}
		document := newSpec(stringPtr("en"), variants)
		Expect(prepareDocumentCandidate(ctx, nil, document)).To(Succeed())
	})

	It("rejects a document over the aggregate limit", func() {
		variants := map[string]*privatev1.DocumentVariant{}
		keys := []string{
			"en", "es", "fr", "de", "it", "pt", "ru", "ja",
			"ko", "zh", "ar", "hi", "nl", "sv", "pl", "tr",
		}
		for _, key := range keys {
			variants[key] = newVariant("", strings.Repeat("a", 65536))
		}
		document := newSpec(stringPtr("en"), variants)
		err := prepareDocumentCandidate(ctx, nil, document)
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(err.Error()).To(ContainSubstring("document exceeds 1048576-byte aggregate limit"))
	})
})
