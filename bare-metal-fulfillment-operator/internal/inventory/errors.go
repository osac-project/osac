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

import "errors"

var (
	// ErrNICDiscoveryUnsupported indicates that the backend does not support
	// NIC discovery for this host class. Callers may treat this as "not
	// applicable" rather than a failure.
	ErrNICDiscoveryUnsupported = errors.New("NIC discovery is not supported")

	// ErrNICInventoryUnavailable indicates that the backend supports NIC
	// discovery, but NIC data is unavailable for an allocated host, either
	// because the result was empty or because the backend call failed.
	ErrNICInventoryUnavailable = errors.New("NIC inventory is unavailable")
)
