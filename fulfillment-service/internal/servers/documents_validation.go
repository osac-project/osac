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
	"bytes"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/validation"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const (
	maxDocumentTitleCodePoints = 256
	maxDocumentVariantBytes    = 65536
	maxDocumentAggregateBytes  = 1048576
)

func prepareDocumentCandidate(
	ctx context.Context,
	current,
	candidate *privatev1.Document,
) error {
	if candidate == nil || candidate.GetSpec() == nil {
		return documentInvalidArgument("spec is required")
	}

	spec := candidate.GetSpec()
	if len(spec.GetVariants()) < 1 || len(spec.GetVariants()) > 32 {
		return nil
	}

	variants, variantKeys, err := canonicalizeDocumentVariants(spec.GetVariants())
	if err != nil {
		return documentInvalidArgument("%s", err)
	}
	spec.SetVariants(variants)

	if !spec.HasFallback() {
		if current != nil {
			return documentInvalidArgument("fallback is required")
		}
		fallback, err := defaultDocumentFallback(variantKeys)
		if err != nil {
			return documentInvalidArgument("%s", err)
		}
		spec.SetFallback(fallback)
	} else if spec.GetFallback() == "" {
		return documentInvalidArgument("fallback must not be empty")
	}

	fallback, err := validation.ParseCanonicalLanguageTag(spec.GetFallback())
	if err != nil {
		return documentInvalidArgument("%s", err)
	}
	if _, ok := variants[fallback]; !ok {
		return documentInvalidArgument("fallback %q does not match any variant", spec.GetFallback())
	}
	spec.SetFallback(fallback)

	if err := validateDocumentVariants(variants, variantKeys); err != nil {
		return documentInvalidArgument("%s", err)
	}
	if err := validateDocumentAggregate(variants, fallback, variantKeys); err != nil {
		return documentInvalidArgument("%s", err)
	}
	return nil
}

func documentInvalidArgument(format string, args ...any) error {
	return grpcstatus.Errorf(grpccodes.InvalidArgument, format, args...)
}

func normalizeDocumentUpdateRequest(request *privatev1.DocumentsUpdateRequest) error {
	if request == nil || request.GetUpdateMask() == nil || request.GetObject().GetSpec() == nil {
		return nil
	}

	mask := request.GetUpdateMask()
	if err := validateNoDocumentOwnerInMask(mask); err != nil {
		return err
	}
	paths := make([]string, 0, len(mask.GetPaths()))
	for _, path := range mask.GetPaths() {
		normalizedPath, err := normalizeDocumentVariantMaskPath(path, request.GetObject().GetSpec())
		if err != nil {
			return documentInvalidArgument("%s", err)
		}
		paths = append(paths, normalizedPath)
	}
	mask.Paths = paths
	return nil
}

func validateNoDocumentOwnerInMask(mask *fieldmaskpb.FieldMask) error {
	for _, path := range mask.GetPaths() {
		normalizedPath := normalizeFieldMaskPath(path)
		if normalizedPath == "spec.owner" || strings.HasPrefix(normalizedPath, "spec.owner.") {
			return documentInvalidArgument(
				"update mask path '%s' is not allowed: owner fields are immutable",
				path,
			)
		}
	}
	return nil
}

func normalizeDocumentVariantMaskPath(
	path string,
	spec *privatev1.DocumentSpec,
) (string, error) {
	normalizedPath := normalizeFieldMaskPath(path)
	if normalizedPath == "spec" || normalizedPath == "spec.variants" {
		variants, _, err := canonicalizeDocumentVariants(spec.GetVariants())
		if err != nil {
			return "", err
		}
		spec.SetVariants(variants)
		return normalizedPath, nil
	}

	const variantsPrefix = "spec.variants."
	if !strings.HasPrefix(normalizedPath, variantsPrefix) {
		return normalizedPath, nil
	}

	key, remainingPath, _ := strings.Cut(strings.TrimPrefix(normalizedPath, variantsPrefix), ".")
	if key == "" {
		return normalizedPath, nil
	}
	canonicalKey, err := validation.ParseCanonicalLanguageTag(key)
	if err != nil {
		return "", err
	}
	if remainingPath != "" {
		return "", fmt.Errorf(
			"field mask path %q is not supported; update the complete variant with %q",
			normalizedPath,
			variantsPrefix+canonicalKey,
		)
	}

	if err := moveDocumentVariantForCanonicalKey(spec, canonicalKey); err != nil {
		return "", err
	}
	return variantsPrefix + canonicalKey, nil
}

func moveDocumentVariantForCanonicalKey(
	spec *privatev1.DocumentSpec,
	canonicalKey string,
) error {
	variants := spec.GetVariants()
	var matchingKey string
	var matchingVariant *privatev1.DocumentVariant
	for _, requestKey := range slices.Sorted(maps.Keys(variants)) {
		parsedKey, err := validation.ParseCanonicalLanguageTag(requestKey)
		if err != nil || parsedKey != canonicalKey {
			continue
		}
		if matchingKey != "" {
			return fmt.Errorf(
				"variant keys %q and %q canonicalize to duplicate language tag %q",
				matchingKey,
				requestKey,
				canonicalKey,
			)
		}
		matchingKey = requestKey
		matchingVariant = variants[requestKey]
	}
	if matchingKey == "" {
		return nil
	}

	delete(variants, matchingKey)
	variants[canonicalKey] = matchingVariant
	spec.SetVariants(variants)
	return nil
}

func canonicalizeDocumentVariants(
	variants map[string]*privatev1.DocumentVariant,
) (map[string]*privatev1.DocumentVariant, []string, error) {
	canonicalVariants := make(map[string]*privatev1.DocumentVariant, len(variants))
	originalKeys := make(map[string]string, len(variants))
	for _, key := range slices.Sorted(maps.Keys(variants)) {
		variant := variants[key]
		if variant == nil {
			return nil, nil, fmt.Errorf("variant %q is required", key)
		}
		canonicalKey, err := validation.ParseCanonicalLanguageTag(key)
		if err != nil {
			return nil, nil, err
		}
		if originalKey, ok := originalKeys[canonicalKey]; ok {
			return nil, nil, fmt.Errorf(
				"variant keys %q and %q canonicalize to duplicate language tag %q",
				originalKey,
				key,
				canonicalKey,
			)
		}
		originalKeys[canonicalKey] = key
		canonicalVariants[canonicalKey] = variant
	}
	return canonicalVariants, slices.Sorted(maps.Keys(canonicalVariants)), nil
}

func defaultDocumentFallback(variantKeys []string) (string, error) {
	for _, key := range variantKeys {
		if key == "i-default" {
			continue
		}
		if key == "en" || strings.HasPrefix(key, "en-") {
			return key, nil
		}
	}
	return "", fmt.Errorf("fallback is required when no English variant exists")
}

func validateDocumentVariants(
	variants map[string]*privatev1.DocumentVariant,
	variantKeys []string,
) error {
	for _, key := range variantKeys {
		variant := variants[key]
		if strings.TrimSpace(variant.GetTitle()) == "" &&
			len(bytes.TrimSpace(variant.GetContent())) == 0 {
			return fmt.Errorf("variant %q must have a title or content", key)
		}
		if utf8.RuneCountInString(variant.GetTitle()) > maxDocumentTitleCodePoints {
			return fmt.Errorf(
				"title for variant %q exceeds %d Unicode code points",
				key,
				maxDocumentTitleCodePoints,
			)
		}
		if len(variant.GetContent()) > maxDocumentVariantBytes {
			return fmt.Errorf(
				"content for variant %q exceeds %d bytes",
				key,
				maxDocumentVariantBytes,
			)
		}
	}
	return nil
}

func validateDocumentAggregate(
	variants map[string]*privatev1.DocumentVariant,
	fallback string,
	variantKeys []string,
) error {
	total := len(fallback)
	for _, key := range variantKeys {
		variant := variants[key]
		total += len(key) + len(variant.GetTitle()) + len(variant.GetContent())
	}
	if total > maxDocumentAggregateBytes {
		return fmt.Errorf(
			"document exceeds %d-byte aggregate limit",
			maxDocumentAggregateBytes,
		)
	}
	return nil
}
