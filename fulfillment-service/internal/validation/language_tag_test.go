/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
the License. You may obtain a copy of the License at

   http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package validation

import (
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Language tag validation", func() {
	DescribeTable("canonicalizes strict BCP 47 tags",
		func(tag, expectedTag, expectedError string) {
			canonicalTag, err := ParseCanonicalLanguageTag(tag)
			Expect(canonicalTag).To(Equal(expectedTag))
			if expectedError == "" {
				Expect(err).NotTo(HaveOccurred())
				return
			}
			Expect(err).To(MatchError(ContainSubstring(expectedError)))
		},
		Entry("accepts an already canonical tag", "en-US", "en-US", ""),
		Entry("canonicalizes tag case", "en-us", "en-US", ""),
		Entry("canonicalizes a deprecated language alias", "in", "id", ""),
		Entry("accepts script, region, extension, and private-use subtags",
			"zh-Hant-CN-x-private1-private2",
			"zh-Hant-CN-x-private1-private2",
			""),
		Entry("rejects an empty tag", "", "", "language tag is empty"),
		Entry("rejects an underscore", "en_US", "", "language tag \"en_US\" must not contain underscores"),
		Entry("rejects leading whitespace", " en-US", "", "language tag \" en-US\" must not contain whitespace"),
		Entry("rejects trailing whitespace", "en-US ", "", "language tag \"en-US \" must not contain whitespace"),
		Entry("rejects internal whitespace", "en US", "", "language tag \"en US\" must not contain whitespace"),
		Entry("rejects the wildcard", "*", "", "language tag \"*\" is not supported"),
		Entry("rejects an unregistered language", "english", "",
			"language tag \"english\" is not a valid registered BCP 47 tag"),
		Entry("rejects an unknown subtag", "xx", "",
			"language tag \"xx\" is not registered"),
		Entry("rejects a repeated region subtag", "en-US-US", "",
			"language tag \"en-US-US\" is not a valid registered BCP 47 tag"),
		Entry("accepts the registered t extension", "en-t-fr", "en-t-fr", ""),
		Entry("accepts the registered u extension", "en-u-ca-gregory",
			"en-u-ca-gregory", ""),
		Entry("rejects an unregistered extension singleton", "en-a-foo", "",
			"language tag \"en-a-foo\" has unregistered extension singleton \"a\""),
		Entry("accepts a registered extension before private use", "en-u-ca-gregory-x-u",
			"en-u-ca-gregory-x-u", ""),
		Entry("rejects a repeated registered extension singleton",
			"en-u-ca-gregory-u-nu-latn-x-foo", "",
			"language tag \"en-u-ca-gregory-u-nu-latn-x-foo\" must not repeat extension singleton \"u\""),
		Entry("accepts unregistered-looking data inside private use", "en-x-a-foo",
			"en-x-a-foo", ""),
		Entry("accepts a repeated private-use subtag", "en-x-foo-x-bar",
			"en-x-foo-x-bar", ""),
		Entry("rejects a repeated variant subtag", "sl-rozaj-rozaj", "",
			"language tag \"sl-rozaj-rozaj\" must not repeat variant subtag \"rozaj\""),
		Entry("rejects a repeated raw variant before rewriting",
			"ja-Latn-hepburn-heploc-hepburn", "",
			"language tag \"ja-Latn-hepburn-heploc-hepburn\" must not repeat variant subtag \"hepburn\""),
		Entry("rejects a deprecated alias collision", "ja-Latn-heploc-alalc97", "",
			"language tag \"ja-Latn-heploc-alalc97\" must not repeat variant subtag \"alalc97\""),
		Entry("canonicalizes a deprecated variant subtag",
			"ja-Latn-hepburn-heploc", "ja-Latn-alalc97", ""),
		Entry("canonicalizes the intermediate preferred spelling",
			"ja-Latn-hepburn-alalc97", "ja-Latn-alalc97", ""),
		Entry("accepts the preferred whole-tag spelling",
			"ja-Latn-alalc97", "ja-Latn-alalc97", ""),
		Entry("canonicalizes a parser-reordered preferred spelling",
			"ja-Latn-alalc97-hepburn", "ja-Latn-alalc97", ""),
		Entry("rejects deprecated variant duplicates", "ja-Latn-hepburn-heploc-alalc97", "",
			"language tag \"ja-Latn-hepburn-heploc-alalc97\" must not repeat variant subtag \"alalc97\""),
		Entry("accepts the undetermined language", "und", "und", ""),
		Entry("accepts a registered extlang", "ar-aao", "aao", ""),
		Entry("accepts a registered sign-language extlang", "sgn-ase", "ase", ""),
		Entry("accepts a legacy extlang alias", "zh-yue", "yue", ""),
		Entry("accepts the grandfathered zh-min-nan sequence", "zh-min-nan", "nan", ""),
		Entry("accepts the grandfathered zh-guoyu tag", "zh-guoyu", "cmn", ""),
		Entry("accepts a grandfathered variant tag", "en-GB-oed", "en-GB-oxendict", ""),
		Entry("accepts a grandfathered i-tag", "i-klingon", "tlh", ""),
		Entry("preserves the default-language grandfathered tag", "i-default",
			"i-default", ""),
		Entry("accepts a private-use tag", "x-foo", "x-foo", ""),
		Entry("preserves private-use data", "x-heploc", "x-heploc", ""),
		Entry("rejects the root alias", "root", "",
			"language tag \"root\" is not a valid registered BCP 47 tag"),
		Entry("rejects the root alias case-insensitively", "ROOT", "",
			"language tag \"ROOT\" is not a valid registered BCP 47 tag"),
		Entry("rejects the POSIX compatibility tag", "en-US-POSIX", "",
			"language tag \"en-US-POSIX\" is not a valid registered BCP 47 tag"),
		Entry("rejects the POSIX compatibility tag case-insensitively",
			"en-us-posix", "",
			"language tag \"en-us-posix\" is not a valid registered BCP 47 tag"),
		Entry("accepts the BCP 47 POSIX extension", "en-US-u-va-posix",
			"en-US-u-va-posix", ""),
		Entry("rejects an unregistered extlang", "en-eng", "",
			"language tag \"en-eng\" has invalid extlang subtag \"eng\""),
		Entry("rejects an extlang with the wrong prefix", "en-yue", "",
			"language tag \"en-yue\" has invalid extlang subtag \"yue\""),
		Entry("rejects a second extlang", "zh-yue-cmn", "",
			"language tag \"zh-yue-cmn\" has too many extlang subtags"),
		Entry("rejects excessive extlangs", "zh-yue-cmn-cmn", "",
			"language tag \"zh-yue-cmn-cmn\" has too many extlang subtags"),
		Entry("rejects a tag over the byte limit", strings.Repeat("a", 256), "",
			"must not exceed 255 bytes"),
	)

	It("rejects a canonical tag over the byte limit", func() {
		tag := "sh-x-" + strings.Repeat("abcdefgh-", 27) + "abcdefg"
		Expect(tag).To(HaveLen(255))
		_, err := ParseCanonicalLanguageTag(tag)
		Expect(err).To(MatchError(ContainSubstring(
			"canonicalizes to a tag exceeding 255 bytes")))
	})
})
