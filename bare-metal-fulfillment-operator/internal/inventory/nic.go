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
	"fmt"
)

var (
	// ErrNICDiscoveryUnsupported indicates that NIC discovery is not available
	// for this host. Callers may treat this as "not applicable" rather than a
	// failure. BCM returns it when the BMH has no hardware inspection data, to
	// preserve the existing empty-NIC flow.
	ErrNICDiscoveryUnsupported = errors.New("NIC discovery is not supported")

	// ErrNICInventoryUnavailable indicates that the backend supports NIC
	// discovery, but NIC data is unavailable for an allocated host, either
	// because the result was empty or because the backend call failed.
	ErrNICInventoryUnavailable = errors.New("NIC inventory is unavailable")
)

// ValidateHostNICs returns an error wrapping emptyErr when an allocated host
// has no NIC inventory. Backends choose whether an empty result is fatal
// (ErrNICInventoryUnavailable) or a non-fatal unsupported case
// (ErrNICDiscoveryUnsupported).
func ValidateHostNICs(inventoryHostID string, nics []HostNIC, emptyErr error) error {
	if len(nics) > 0 {
		return nil
	}
	if emptyErr == nil {
		emptyErr = ErrNICInventoryUnavailable
	}
	return fmt.Errorf("%w: host %s has no NIC inventory despite being allocated",
		emptyErr, inventoryHostID)
}
