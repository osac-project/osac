/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
    "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package subscriptionwebhook

import (
	"strings"
	"testing"
)

func TestValidateFilter(t *testing.T) {
	if err := ValidateFilter(`kind == "event" && severity == "warning"`); err != nil {
		t.Fatalf("expected valid filter: %v", err)
	}
	if err := ValidateFilter(""); err == nil {
		t.Fatal("expected empty filter error")
	}
	if err := ValidateFilter("kind =="); err == nil {
		t.Fatal("expected invalid filter error")
	}
	if err := ValidateFilter("kind"); err == nil {
		t.Fatal("expected non-bool filter error")
	}
	if err := ValidateFilter(strings.Repeat("a", MaxFilterLength+1)); err == nil {
		t.Fatal("expected oversized filter error")
	}
}

func TestValidateFilterRejectsExpensiveComprehensions(t *testing.T) {
	// Five nested 10-element all() comprehensions exceed FilterCostLimit.
	expr := "true"
	for i := 0; i < 5; i++ {
		expr = "[1,2,3,4,5,6,7,8,9,10].all(x" + strings.Repeat("x", i) + ", " + expr + ")"
	}
	if err := ValidateFilter(expr); err == nil {
		t.Fatal("expected expensive filter error")
	}
}

func TestNewEnvAttrNames(t *testing.T) {
	env, err := NewEnv()
	if err != nil {
		t.Fatal(err)
	}
	if env == nil {
		t.Fatal("expected env")
	}
	if len(AttrNames) != 5 {
		t.Fatalf("AttrNames len = %d, want 5", len(AttrNames))
	}
}
