/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
the License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package check

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

const reportSchema = "../../charts/osac/files/preflight/report.schema.json"

// The report must validate against the schema the chart ships, so consumers can use one schema for both engines.
func TestReportValidatesAgainstTheChartSchema(t *testing.T) {
	data, err := os.ReadFile(reportSchema)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("report.schema.json", doc); err != nil {
		t.Fatal(err)
	}
	schema, err := c.Compile("report.schema.json")
	if err != nil {
		t.Fatal(err)
	}

	for name, mutate := range map[string]func(*fixture){
		"prepared cluster": func(*fixture) {},
		"missing operator": func(f *fixture) {
			_ = f.ext.ApiextensionsV1().CustomResourceDefinitions().Delete(
				context.Background(), "certificates.cert-manager.io", metav1DeleteOptions())
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, nil)
			f.markOpenShift()
			mutate(f)
			raw, err := json.Marshal(f.run(t))
			if err != nil {
				t.Fatal(err)
			}
			inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			if err := schema.Validate(inst); err != nil {
				t.Fatalf("report does not match the schema: %v", err)
			}
		})
	}
}
