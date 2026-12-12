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

const noNICInventoryMessage = "no NIC inventory found"

var (
	// ErrNoNICInventory indicates that an allocated host has no NIC inventory.
	ErrNoNICInventory = errors.New(noNICInventoryMessage)
)

// HostNICsFromMACs converts MAC addresses to HostNIC entries. It lowercases
// each MAC and preserves the input order.
func HostNICsFromMACs(macs []string) []HostNIC {
	nics := make([]HostNIC, 0, len(macs))
	for _, mac := range macs {
		nics = append(nics, HostNIC{MAC: strings.ToLower(mac)})
	}
	return nics
}

// ValidateHostNICs returns ErrNoNICInventory when an allocated host has no NIC
// inventory.
func ValidateHostNICs(nics []HostNIC) error {
	if len(nics) > 0 {
		return nil
	}
	return ErrNoNICInventory
}
