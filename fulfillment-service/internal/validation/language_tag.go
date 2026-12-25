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
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/language"
)

const maxLanguageTagBytes = 255

func ParseCanonicalLanguageTag(value string) (string, error) {
	if value == "" {
		return "", errors.New("language tag is empty")
	}
	if strings.Contains(value, "_") {
		return "", fmt.Errorf("language tag %q must not contain underscores", value)
	}
	if strings.ContainsFunc(value, unicode.IsSpace) {
		return "", fmt.Errorf("language tag %q must not contain whitespace", value)
	}
	if value == "*" {
		return "", fmt.Errorf("language tag %q is not supported", value)
	}
	if len(value) > maxLanguageTagBytes {
		return "", fmt.Errorf("language tag %q must not exceed %d bytes", value, maxLanguageTagBytes)
	}
	// root and en-US-POSIX are CLDR compatibility tags, not BCP 47 tags.
	switch strings.ToLower(value) {
	case "root", "en-us-posix":
		return "", fmt.Errorf("language tag %q is not a valid registered BCP 47 tag", value)
	case "i-default":
		return "i-default", nil
	}

	// Check the raw input before rewriting so a rewrite cannot hide a repeated variant.
	rawTag, rawParseErr := language.Parse(value)
	if rawParseErr == nil {
		if variant, repeated := repeatedVariantSubtag(value, rawTag.Variants()); repeated {
			return "", fmt.Errorf(
				"language tag %q must not repeat variant subtag %q",
				value,
				variant,
			)
		}
	}

	canonicalValue := canonicalizeDeprecatedVariants(value)
	canonicalValue = canonicalizePreferredLanguageTag(canonicalValue)
	if err := validateExtlangSequence(canonicalValue); err != nil {
		return "", err
	}
	if err := validateExtensionSingletons(canonicalValue, value); err != nil {
		return "", err
	}

	tag, err := language.Parse(canonicalValue)
	if err != nil {
		var valueErr language.ValueError
		if errors.As(err, &valueErr) {
			return "", fmt.Errorf(
				"language tag %q is not registered: subtag %q is unknown",
				value,
				valueErr.Subtag(),
			)
		}
		return "", fmt.Errorf("language tag %q is not a valid registered BCP 47 tag: %w", value, err)
	}
	// x/text can reorder variants, so canonicalize the parser output as well.
	canonical := canonicalizePreferredLanguageTag(tag.String())
	if len(canonical) > maxLanguageTagBytes {
		return "", fmt.Errorf(
			"language tag %q canonicalizes to a tag exceeding %d bytes",
			value,
			maxLanguageTagBytes,
		)
	}
	if variant, repeated := repeatedVariantSubtag(canonicalValue, tag.Variants()); repeated {
		return "", fmt.Errorf(
			"language tag %q must not repeat variant subtag %q",
			value,
			variant,
		)
	}
	return canonical, nil
}

func canonicalizeDeprecatedVariants(tag string) string {
	subtags := strings.Split(tag, "-")
	end := variantEndIndex(subtags)
	for index := 1; index < end; index++ {
		if replacement, ok := deprecatedVariants[strings.ToLower(subtags[index])]; ok {
			subtags[index] = replacement
		}
	}
	return strings.Join(subtags, "-")
}

func canonicalizePreferredLanguageTag(tag string) string {
	subtags := strings.Split(tag, "-")
	if len(subtags) < 4 {
		return tag
	}

	prefix := strings.ToLower(strings.Join(subtags[:4], "-"))
	switch prefix {
	case "ja-latn-hepburn-heploc", "ja-latn-hepburn-alalc97":
		replacement := []string{"ja", "Latn", "alalc97"}
		subtags = append(replacement, subtags[4:]...)
		return strings.Join(subtags, "-")
	default:
		return tag
	}
}

func validateExtlangSequence(tag string) error {
	if isGrandfatheredTag(tag) {
		return nil
	}

	subtags := strings.Split(tag, "-")
	if len(subtags) < 2 {
		return nil
	}

	primary := subtags[0]
	if len(primary) < 2 || len(primary) > 3 {
		return nil
	}

	extlang := subtags[1]
	if len(extlang) != 3 || !isASCIILetters(extlang) {
		return nil
	}

	prefix, registered := extlangPrefix(extlang)
	if !registered || !strings.EqualFold(primary, prefix) {
		return fmt.Errorf(
			"language tag %q has invalid extlang subtag %q",
			tag,
			extlang,
		)
	}
	if len(subtags) >= 3 && len(subtags[2]) == 3 && isASCIILetters(subtags[2]) {
		return fmt.Errorf("language tag %q has too many extlang subtags", tag)
	}
	return nil
}

func extlangPrefix(extlang string) (string, bool) {
	for prefix, extlangs := range extlangGroups {
		if slices.Contains(extlangs, strings.ToLower(extlang)) {
			return prefix, true
		}
	}
	return "", false
}

func isGrandfatheredTag(tag string) bool {
	_, ok := grandfatheredTags[strings.ToLower(tag)]
	return ok
}

func isASCIILetters(value string) bool {
	if value == "" {
		return false
	}
	for index := 0; index < len(value); index++ {
		char := value[index]
		isLower := 'a' <= char && char <= 'z'
		isUpper := 'A' <= char && char <= 'Z'
		if !isLower && !isUpper {
			return false
		}
	}
	return true
}

func validateExtensionSingletons(tag, originalTag string) error {
	var seenT, seenU bool
	privateUse := false
	for index, subtag := range strings.Split(tag, "-") {
		if index == 0 {
			privateUse = strings.EqualFold(subtag, "x")
			continue
		}
		if privateUse {
			continue
		}
		if len(subtag) != 1 {
			continue
		}
		singleton := unicode.ToLower(rune(subtag[0]))
		switch singleton {
		case 'x':
			// Everything after the private-use singleton belongs to private use.
			privateUse = true
		case 't':
			if seenT {
				return fmt.Errorf(
					"language tag %q must not repeat extension singleton %q",
					originalTag,
					string(singleton),
				)
			}
			seenT = true
		case 'u':
			if seenU {
				return fmt.Errorf(
					"language tag %q must not repeat extension singleton %q",
					originalTag,
					string(singleton),
				)
			}
			seenU = true
		default:
			return fmt.Errorf(
				"language tag %q has unregistered extension singleton %q",
				originalTag,
				string(singleton),
			)
		}
	}
	return nil
}

func variantEndIndex(subtags []string) int {
	if index := slices.IndexFunc(subtags, func(subtag string) bool {
		return len(subtag) == 1
	}); index >= 0 {
		return index
	}
	return len(subtags)
}

func repeatedVariantSubtag(tag string, variants []language.Variant) (string, bool) {
	if len(variants) == 0 {
		return "", false
	}

	subtags := strings.Split(tag, "-")
	variantEnd := variantEndIndex(subtags)
	if variantEnd < 1 {
		return "", false
	}

	for _, variant := range variants {
		count := 0
		for _, subtag := range subtags[1:variantEnd] {
			if strings.EqualFold(subtag, variant.String()) {
				count++
			}
		}
		if count > 1 {
			return variant.String(), true
		}
	}
	return "", false
}
