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

package management

// SecureBootSupport describes a provider's Secure Boot capability.
// The zero value is the conservative Unsupported.
type SecureBootSupport uint8

const (
	// SecureBootSupportUnsupported means the provider cannot issue Secure
	// Boot requests.
	SecureBootSupportUnsupported SecureBootSupport = iota
	// SecureBootSupportRequestOnly means the provider forwards a Secure Boot
	// request but cannot confirm it was honored.
	SecureBootSupportRequestOnly
	// SecureBootSupportFailClosed means the provider confirms Secure Boot
	// before tenant-image power-on and fails provisioning otherwise.
	SecureBootSupportFailClosed
)

// ProviderCapabilities groups a provider's capabilities.
type ProviderCapabilities struct {
	SecureBoot SecureBootSupport
}
