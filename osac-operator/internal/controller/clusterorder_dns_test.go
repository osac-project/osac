/*
Copyright 2026.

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

package controller

import (
	"encoding/json"
	"testing"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

func TestMarkerDNSResultRequiresMatchingProof(t *testing.T) {
	state := &v1alpha1.ClusterEndpointDNSStatus{
		Kind: "api", Generation: 2, Operation: "revoke_and_remove",
		AttemptID: "eadc1c93-cfb0-4cab-b6aa-849393702a2b",
	}
	valid := markerDNSResult{Kind: state.Kind, Generation: state.Generation, Operation: state.Operation, AttemptID: state.AttemptID, Status: "cleanup_verified"}
	for name, change := range map[string]func(*markerDNSResult){
		"matching":   func(*markerDNSResult) {},
		"kind":       func(r *markerDNSResult) { r.Kind = "ingress" },
		"generation": func(r *markerDNSResult) { r.Generation-- },
		"operation":  func(r *markerDNSResult) { r.Operation = "publish" },
		"attempt":    func(r *markerDNSResult) { r.AttemptID = "old" },
		"proof":      func(r *markerDNSResult) { r.Status = "" },
	} {
		t.Run(name, func(t *testing.T) {
			result := valid
			change(&result)
			raw, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			if got := matchesMarkerDNSResult(raw, state, "cleanup_verified"); got != (name == "matching") {
				t.Fatalf("acceptance = %v", got)
			}
		})
	}
}
