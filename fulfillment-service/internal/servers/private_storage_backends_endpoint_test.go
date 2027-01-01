/*
Copyright (c) 2026 Red Hat Inc.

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

package servers

import (
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func TestNormalizeVastStorageBackendEndpoint(t *testing.T) {
	tests := []struct {
		name       string
		provider   string
		cspManaged bool
		endpoint   string
		want       string
		wantError  bool
	}{
		{name: "HTTPS URL", provider: "vast", endpoint: "https://storage.example.com:8443", want: "storage.example.com:8443"},
		{name: "HTTP URL", provider: "vast", endpoint: "http://storage.example.com:8443", want: "storage.example.com:8443"},
		{name: "host and port", provider: "vast", endpoint: "storage.example.com:8443", want: "storage.example.com:8443"},
		{name: "trim surrounding whitespace", provider: "vast", endpoint: " https://storage.example.com/ ", want: "storage.example.com"},
		{name: "reject path", provider: "vast", endpoint: "https://storage.example.com/api", wantError: true},
		{name: "reject query", provider: "vast", endpoint: "https://storage.example.com?tenant=one", wantError: true},
		{name: "reject empty query", provider: "vast", endpoint: "https://storage.example.com?", wantError: true},
		{name: "reject fragment", provider: "vast", endpoint: "https://storage.example.com#", wantError: true},
		{name: "reject user info", provider: "vast", endpoint: "https://user:password@storage.example.com", wantError: true},
		{name: "reject unsupported scheme", provider: "vast", endpoint: "ftp://storage.example.com", wantError: true},
		{name: "reject nonnumeric port", provider: "vast", endpoint: "https://storage.example.com:abc", wantError: true},
		{name: "reject empty port", provider: "vast", endpoint: "https://storage.example.com:", wantError: true},
		{name: "reject port zero", provider: "vast", endpoint: "https://storage.example.com:0", wantError: true},
		{name: "reject port above range", provider: "vast", endpoint: "https://storage.example.com:65536", wantError: true},
		{name: "reject blank endpoint", provider: "vast", endpoint: " \t ", wantError: true},
		{name: "leave CSP-managed endpoints unchanged", provider: "vast", cspManaged: true, endpoint: "https://storage.example.com", want: "https://storage.example.com"},
		{name: "leave other provider endpoints unchanged", provider: "pure", endpoint: "https://storage.example.com", want: "https://storage.example.com"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			backend := privatev1.StorageBackend_builder{
				Spec: privatev1.StorageBackendSpec_builder{
					Provider:   tt.provider,
					CspManaged: tt.cspManaged,
					Endpoint:   tt.endpoint,
				}.Build(),
			}.Build()
			err := normalizeVastStorageBackendEndpoint(backend)
			if tt.wantError {
				if status.Code(err) != codes.InvalidArgument {
					t.Fatalf("expected InvalidArgument, got endpoint=%q err=%v", backend.GetSpec().GetEndpoint(), err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got := backend.GetSpec().GetEndpoint(); got != tt.want {
				t.Fatalf("endpoint = %q, want %q", got, tt.want)
			}
		})
	}
}
