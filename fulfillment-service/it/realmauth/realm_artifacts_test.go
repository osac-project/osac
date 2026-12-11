/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package realmauth

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"unicode/utf8"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const realmArtifactDrift = "shipped realm artifacts must have identical JSON content"
const shippedRealmArtifactDrift = "shipped realms must match apart from the exact Helm-only AAP records"
const realmArtifactParseError = "realm artifact must contain one valid JSON document without duplicate keys"

// OSAC-7892 adds the AAP reader only to Helm. Insert its complete reviewed
// records at their shipped positions in the expected prerequisites document,
// then compare every value; no fields or records are discarded.
func compatibleShippedRealmArtifacts(chart, prerequisites string) error {
	actual, err := readRealmArtifact(chart)
	if err != nil {
		return err
	}
	raw, err := readRealmArtifact(prerequisites)
	if err != nil {
		return err
	}
	expected, ok := raw.(map[string]any)
	if !ok {
		return errors.New(shippedRealmArtifactDrift)
	}
	for _, addition := range []struct {
		collection, key, before string
		record                  map[string]any
	}{
		{"clients", "clientId", "osac-controller", map[string]any{
			"clientId":                  "osac-aap-secret-reader",
			"name":                      "OSAC AAP Secret reader",
			"enabled":                   true,
			"clientAuthenticatorType":   "client-secret",
			"secret":                    "__OSAC_AAP_SECRET_READER_CLIENT_SECRET__",
			"standardFlowEnabled":       false,
			"implicitFlowEnabled":       false,
			"directAccessGrantsEnabled": false,
			"serviceAccountsEnabled":    true,
			"publicClient":              false,
			"protocol":                  "openid-connect",
			"attributes": map[string]any{
				"oauth2.device.authorization.grant.enabled": "false",
				"standard.token.exchange.enabled":           "false",
			},
			"fullScopeAllowed":     false,
			"defaultClientScopes":  []any{"basic", "profile", "osac-api", "service_account"},
			"optionalClientScopes": []any{},
		}},
		{"users", "username", "service-account-osac-controller", map[string]any{
			"username":               "service-account-osac-aap-secret-reader",
			"enabled":                true,
			"serviceAccountClientId": "osac-aap-secret-reader",
		}},
	} {
		records, ok := expected[addition.collection].([]any)
		if !ok {
			return errors.New(shippedRealmArtifactDrift)
		}
		position := -1
		for i, value := range records {
			record, ok := value.(map[string]any)
			if !ok || record[addition.key] == addition.record[addition.key] {
				return errors.New(shippedRealmArtifactDrift)
			}
			if record[addition.key] == addition.before {
				if position != -1 {
					return errors.New(shippedRealmArtifactDrift)
				}
				position = i
			}
		}
		if position == -1 {
			return errors.New(shippedRealmArtifactDrift)
		}
		expected[addition.collection] = slices.Insert(records, position, any(addition.record))
	}
	if !reflect.DeepEqual(actual, expected) {
		return errors.New(shippedRealmArtifactDrift)
	}
	return nil
}

// Compare every value before substitution. Object key order and whitespace are
// insignificant; array order, numeric representations, IDs and placeholders are not.
func equivalentRealmArtifacts(left, right string) error {
	first, err := readRealmArtifact(left)
	if err != nil {
		return err
	}
	second, err := readRealmArtifact(right)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(first, second) {
		return errors.New(realmArtifactDrift)
	}
	return nil
}

func readRealmArtifact(path string) (any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	// encoding/json replaces invalid UTF-8 with U+FFFD.
	if !utf8.Valid(data) {
		return nil, errors.New(realmArtifactParseError)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	value, err := realmJSONValue(decoder)
	if err == nil {
		_, err = decoder.Token()
		if errors.Is(err, io.EOF) {
			return value, nil
		}
	}
	// Do not format the document, its keys or decoder errors into test output.
	return nil, errors.New(realmArtifactParseError)
}

// encoding/json normally accepts duplicate object keys, which could hide drift.
// Decode tokens so duplicates are rejected at every object depth.
func realmJSONValue(decoder *json.Decoder) (any, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	switch token {
	case json.Delim('{'):
		object := map[string]any{}
		for decoder.More() {
			key, err := decoder.Token()
			if err != nil {
				return nil, err
			}
			name, ok := key.(string)
			if !ok {
				return nil, errors.New("object key must be a string")
			}
			if _, exists := object[name]; exists {
				return nil, errors.New("duplicate object key")
			}
			value, err := realmJSONValue(decoder)
			if err != nil {
				return nil, err
			}
			object[name] = value
		}
		_, err := decoder.Token() // The decoder validates the closing delimiter.
		return object, err
	case json.Delim('['):
		array := []any{}
		for decoder.More() {
			value, err := realmJSONValue(decoder)
			if err != nil {
				return nil, err
			}
			array = append(array, value)
		}
		_, err := decoder.Token()
		return array, err
	default:
		return token, nil
	}
}

var _ = Describe("Raw shipped realm equivalence", func() {
	const chart = "../../../osac-installer/charts/osac-infra/files/realm.json"
	const prerequisites = "../../../osac-installer/prerequisites/keycloak/service/files/realm.json"

	It("compares complete shared content and exact Helm-only AAP records before substitution", func() {
		Expect(compatibleShippedRealmArtifacts(chart, prerequisites)).To(Succeed())
	})

	DescribeTable("requires the intentional difference in the correct export", func(left, right string) {
		Expect(compatibleShippedRealmArtifacts(left, right)).To(MatchError(shippedRealmArtifactDrift))
	},
		Entry("AAP records must be present in Helm", prerequisites, prerequisites),
		Entry("AAP records must be absent from prerequisites", chart, chart),
		Entry("exports cannot be swapped", prerequisites, chart),
	)

	writeRealm := func(realm any) string {
		GinkgoHelper()
		data, err := json.MarshalIndent(realm, "", "  ")
		Expect(err).ToNot(HaveOccurred())
		path := filepath.Join(GinkgoT().TempDir(), "realm.json")
		Expect(os.WriteFile(path, data, 0600)).To(Succeed())
		return path
	}

	DescribeTable("rejects drift in a Helm-only record", func(collection, field string, value any) {
		realm, err := readRealmArtifact(chart)
		Expect(err).ToNot(HaveOccurred())
		object := realm.(map[string]any)
		found := false
		for _, item := range object[collection].([]any) {
			record := item.(map[string]any)
			if record["clientId"] == "osac-aap-secret-reader" ||
				record["username"] == "service-account-osac-aap-secret-reader" {
				record[field] = value
				found = true
			}
		}
		Expect(found).To(BeTrue())
		Expect(compatibleShippedRealmArtifacts(writeRealm(realm), prerequisites)).To(MatchError(shippedRealmArtifactDrift))
	},
		Entry("widened scope", "clients", "fullScopeAllowed", true),
		Entry("changed placeholder", "clients", "secret", "__CHANGED_PLACEHOLDER__"),
		Entry("additional client field", "clients", "unexpected", true),
		Entry("reordered scopes", "clients", "defaultClientScopes", []any{"profile", "basic", "osac-api", "service_account"}),
		Entry("changed service-account pairing", "users", "serviceAccountClientId", "osac-controller"),
		Entry("additional role grant", "users", "realmRoles", []any{"osac-csi-driver"}),
	)

	DescribeTable("rejects missing or duplicate Helm-only records", func(collection string, duplicate bool) {
		realm, err := readRealmArtifact(chart)
		Expect(err).ToNot(HaveOccurred())
		object := realm.(map[string]any)
		var records []any
		found := false
		for _, item := range object[collection].([]any) {
			record := item.(map[string]any)
			if record["clientId"] == "osac-aap-secret-reader" ||
				record["username"] == "service-account-osac-aap-secret-reader" {
				found = true
				if !duplicate {
					continue
				}
				records = append(records, item)
			}
			records = append(records, item)
		}
		Expect(found).To(BeTrue())
		object[collection] = records
		Expect(compatibleShippedRealmArtifacts(writeRealm(realm), prerequisites)).To(MatchError(shippedRealmArtifactDrift))
	},
		Entry("missing client", "clients", false),
		Entry("duplicate client", "clients", true),
		Entry("missing service account", "users", false),
		Entry("duplicate service account", "users", true),
	)

	DescribeTable("retains strict shared parity on either side", func(path, field string) {
		realm, err := readRealmArtifact(path)
		Expect(err).ToNot(HaveOccurred())
		object := realm.(map[string]any)
		if field == "clients" {
			clients := object["clients"].([]any)
			clients[0], clients[1] = clients[1], clients[0]
		} else {
			object[field] = "deliberate-drift"
		}
		left, right := chart, prerequisites
		if path == chart {
			left = writeRealm(realm)
		} else {
			right = writeRealm(realm)
		}
		Expect(compatibleShippedRealmArtifacts(left, right)).To(MatchError(shippedRealmArtifactDrift))
	},
		Entry("Helm shared scalar", chart, "enabled"),
		Entry("prerequisites shared scalar", prerequisites, "enabled"),
		Entry("Helm shared array order", chart, "clients"),
		Entry("prerequisites shared array order", prerequisites, "clients"),
	)

	It("detects deliberately mutated unrelated-client drift in a temporary copy", func() {
		realm, err := readRealmArtifact(chart)
		Expect(err).ToNot(HaveOccurred())
		object, ok := realm.(map[string]any)
		Expect(ok).To(BeTrue())
		clients, ok := object["clients"].([]any)
		Expect(ok).To(BeTrue())
		mutated := false
		for _, value := range clients {
			client, ok := value.(map[string]any)
			Expect(ok).To(BeTrue())
			if client["clientId"] == "osac-ui" {
				enabled, ok := client["enabled"].(bool)
				Expect(ok).To(BeTrue())
				client["enabled"] = !enabled
				mutated = true
			}
		}
		Expect(mutated).To(BeTrue(), "the browser client must exist for this deliberate mutation control")
		data, err := json.MarshalIndent(realm, "", "  ")
		Expect(err).ToNot(HaveOccurred())
		path := filepath.Join(GinkgoT().TempDir(), "mutated-realm.json")
		Expect(os.WriteFile(path, data, 0600)).To(Succeed())
		Expect(equivalentRealmArtifacts(chart, path)).To(MatchError(realmArtifactDrift))
		Expect(compatibleShippedRealmArtifacts(path, prerequisites)).To(MatchError(shippedRealmArtifactDrift))
	})

	It("rejects invalid UTF-8 and accepts a literal replacement character", func() {
		dir := GinkgoT().TempDir()
		invalid, valid := filepath.Join(dir, "invalid.json"), filepath.Join(dir, "valid.json")
		Expect(os.WriteFile(invalid, []byte("{\"value\":\"\xff\"}"), 0600)).To(Succeed())
		Expect(os.WriteFile(valid, []byte("{\"value\":\"\uFFFD\"}"), 0600)).To(Succeed())
		Expect(equivalentRealmArtifacts(invalid, valid)).To(MatchError(realmArtifactParseError))
		realm, err := readRealmArtifact(valid)
		Expect(err).ToNot(HaveOccurred())
		Expect(realm).To(Equal(map[string]any{"value": "\uFFFD"}))
	})

	DescribeTable("compares strict JSON without normalizing values", func(left, right string, equivalent bool) {
		dir := GinkgoT().TempDir()
		first, second := filepath.Join(dir, "first.json"), filepath.Join(dir, "second.json")
		Expect(os.WriteFile(first, []byte(left), 0600)).To(Succeed())
		Expect(os.WriteFile(second, []byte(right), 0600)).To(Succeed())
		err := equivalentRealmArtifacts(first, second)
		if equivalent {
			Expect(err).ToNot(HaveOccurred())
		} else {
			Expect(err).To(HaveOccurred())
		}
	},
		Entry("ignores only formatting and object key order",
			`{"a":1,"b":{"x":true,"y":null}}`, "{\n  \"b\": {\"y\": null, \"x\": true}, \"a\": 1\n}", true),
		Entry("retains array order", `{"roles":["a","b"]}`, `{"roles":["b","a"]}`, false),
		Entry("retains scalar types", `{"enabled":true}`, `{"enabled":1}`, false),
		Entry("retains numeric precision", `{"id":9007199254740992}`, `{"id":9007199254740993}`, false),
		Entry("retains numeric representations", `{"value":1}`, `{"value":1.0}`, false),
		Entry("retains IDs and placeholders", `{"id":"a","secret":"__ONE__"}`, `{"id":"a","secret":"__TWO__"}`, false),
		Entry("rejects duplicate keys even in matching documents",
			`{"client":{"enabled":false,"enabled":true}}`, `{"client":{"enabled":false,"enabled":true}}`, false),
		Entry("accepts the same key in separate objects", `[{"a":1},{"a":2}]`, `[{"a":1},{"a":2}]`, true),
		Entry("rejects trailing documents", `{} {}`, `{} {}`, false),
		Entry("rejects malformed JSON", `{"a":[}`, `{"a":[}`, false),
	)
})
