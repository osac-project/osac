// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package fixtures

import (
	"encoding/json"
	"fmt"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// ScenarioEvidence is attached to Ginkgo reports for OSAC-7927 diagnostics.
type ScenarioEvidence struct {
	Profile         string
	ScenarioID      string
	Entrypoints     []string
	AWXJobIDs       []int
	FixtureSnapshot string
}

var secretKeyFragments = []string{
	"password", "passwd", "secret", "token", "credential", "apikey", "api_key",
}

// RedactSecrets returns a deep copy of value with credential-like map keys removed.
func RedactSecrets(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))

		for key, child := range typed {
			if isSecretKey(key) {
				continue
			}

			out[key] = RedactSecrets(child)
		}

		return out
	case []any:
		out := make([]any, len(typed))

		for index, child := range typed {
			out[index] = RedactSecrets(child)
		}

		return out
	default:
		return value
	}
}

func isSecretKey(key string) bool {
	lower := strings.ToLower(key)

	for _, fragment := range secretKeyFragments {
		if strings.Contains(lower, fragment) {
			return true
		}
	}

	return false
}

// CaptureScenarioEvidence builds redacted consumer-suite evidence for reports.
func CaptureScenarioEvidence(
	profile, scenarioID string,
	entrypoints []string,
	fixtureState map[string]any,
	jobIDs []int,
) ScenarioEvidence {
	GinkgoHelper()

	redacted, err := json.Marshal(RedactSecrets(fixtureState))
	Expect(err).NotTo(HaveOccurred(), "encode redacted fixture snapshot")

	evidence := ScenarioEvidence{
		Profile:         profile,
		ScenarioID:      scenarioID,
		Entrypoints:     append([]string(nil), entrypoints...),
		AWXJobIDs:       append([]int(nil), jobIDs...),
		FixtureSnapshot: string(redacted),
	}

	AddReportEntry("networking consumer evidence", evidence)

	return evidence
}

// MatchRejection reports whether message contains every required substring.
func MatchRejection(message string, substrings ...string) error {
	for _, substring := range substrings {
		if !strings.Contains(message, substring) {
			return fmt.Errorf("rejection message %q missing %q", message, substring)
		}
	}

	return nil
}
