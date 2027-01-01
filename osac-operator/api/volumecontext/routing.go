/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

// Package volumecontext defines the internal routing entries shared by
// Fulfillment and the operator. These entries are not CSI attach parameters.
package volumecontext

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

const (
	// BackendSelection is a reserved Fulfillment annotation, projected into
	// hub Volume status with provider and protocol before provisioning.
	BackendSelection = "admin.osac.openshift.io/volume-backend-selection"
	// BackendBinding records the Secret target used by a successful create.
	BackendBinding = "admin.osac.openshift.io/volume-backend-binding"
)

// Fingerprint compares non-secret routing inputs without exposing them in
// metadata. Inputs are length-prefixed so field boundaries are unambiguous.
func Fingerprint(parts ...string) string {
	var input []byte
	for _, part := range parts {
		input = fmt.Appendf(input, "%d:%s", len(part), part)
	}
	sum := sha256.Sum256(input)
	return hex.EncodeToString(sum[:])
}
