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

package inventory

import (
	"errors"
	"strings"
)

const noNICInventoryMessage = "no NIC inventory"

var (
	// ErrNICDiscoveryUnsupported indicates that NIC discovery is not available
	// for this host. Callers may treat this as "not applicable" rather than a
	// failure. BCM returns it when the BMH has no hardware inspection data, to
	// preserve the existing empty-NIC flow.
	ErrNICDiscoveryUnsupported = errors.New("NIC discovery is not supported")

	// ErrNoNICInventory indicates that the backend supports NIC discovery, but
	// an allocated host has no NIC data.
	ErrNoNICInventory = errors.New(noNICInventoryMessage)
)

// HostNICsFromMACs converts MAC addresses to inventory NIC entries. It
// lowercases each MAC and preserves the input order; backends remain
// responsible for their own filtering, deduplication, and sorting.
func HostNICsFromMACs(macs []string) []HostNIC {
	nics := make([]HostNIC, 0, len(macs))
	for _, mac := range macs {
		nics = append(nics, HostNIC{MAC: strings.ToLower(mac)})
	}
	return nics
}

// BuildHostNICs converts MAC addresses and returns ErrNoNICInventory when the
// result is empty. Callers add their own host/backend context around the error.
func BuildHostNICs(macs []string) ([]HostNIC, error) {
	nics := HostNICsFromMACs(macs)
	if err := ValidateHostNICs(nics); err != nil {
		return nil, err
	}
	return nics, nil
}

// ValidateHostNICs returns ErrNoNICInventory when an allocated host has no NIC
// inventory. Callers add their own host/backend context around the error.
func ValidateHostNICs(nics []HostNIC) error {
	if len(nics) > 0 {
		return nil
	}
	return ErrNoNICInventory
}
