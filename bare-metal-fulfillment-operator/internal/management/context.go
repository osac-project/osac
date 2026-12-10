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

import "context"

// ownerKey types the context key carrying the BareMetalInstance UID on whose
// behalf BMF performs an operation. Backends that verify allocation ownership
// in the provider read it before acting.
type ownerKey struct{}

// WithOwnerUID returns a context carrying the UID of the BareMetalInstance on
// whose behalf BMF performs an operation.
func WithOwnerUID(ctx context.Context, uid string) context.Context {
	return context.WithValue(ctx, ownerKey{}, uid)
}

// OwnerUIDFromContext returns the UID of the BareMetalInstance on whose behalf
// BMF performs an operation.
func OwnerUIDFromContext(ctx context.Context) (string, bool) {
	uid, ok := ctx.Value(ownerKey{}).(string)
	return uid, ok
}
