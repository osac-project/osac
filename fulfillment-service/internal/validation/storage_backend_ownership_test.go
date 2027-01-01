/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package validation

import (
	"context"
	"crypto/rand"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("Storage backend ownership validation", func() {
	DescribeTable("validates backend configuration according to ownership",
		func(specJSON, expectedError string) {
			spec := &privatev1.StorageBackendSpec{}
			Expect(protojson.Unmarshal([]byte(specJSON), spec)).To(Succeed())
			interceptor, err := NewProtovalidateInterceptor().SetLogger(logger).Build()
			Expect(err).NotTo(HaveOccurred())
			called := false
			response, err := interceptor.UnaryServer(context.Background(),
				privatev1.StorageBackendsCreateRequest_builder{
					Object: privatev1.StorageBackend_builder{
						Metadata: privatev1.Metadata_builder{Name: "ownership-test"}.Build(),
						Spec:     spec,
					}.Build(),
				}.Build(),
				&grpc.UnaryServerInfo{FullMethod: "/osac.private.v1.StorageBackendsService/Create"},
				func(context.Context, any) (any, error) {
					called = true
					return "accepted", nil
				},
			)
			if expectedError != "" {
				Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
				Expect(status.Convert(err).Message()).To(ContainSubstring(expectedError))
				Expect(called).To(BeFalse())
				Expect(response).To(BeNil())
				return
			}
			Expect(err).NotTo(HaveOccurred())
			Expect(called).To(BeTrue())
			Expect(response).To(Equal("accepted"))
		},
		Entry("CSP-managed without endpoint or credentials", `{"provider":"csp-managed"}`, ""),
		Entry("OSAC-managed NetApp", `{"provider":"netapp"}`, "use provider 'csp-managed'"),
		Entry("CSP-managed rejects an endpoint",
			`{"provider":"csp-managed","endpoint":"https://storage.example.com"}`, "do not accept an endpoint or credentials"),
		Entry("CSP-managed rejects inline credentials",
			fmt.Sprintf(`{"provider":"csp-managed","credentials":{"username":"admin","password":%q}}`, rand.Text()), "do not accept an endpoint or credentials"),
		Entry("CSP-managed rejects a password Secret reference",
			`{"provider":"csp-managed","credentials":{"username":"admin","password_secret":{"id":"fixture-secret"}}}`, "do not accept an endpoint or credentials"),
		Entry("OSAC-managed Pure with valid credentials",
			fmt.Sprintf(`{"provider":"pure","endpoint":"https://storage.example.com","credentials":{"username":"admin","password":%q}}`, rand.Text()), ""),
		Entry("OSAC-managed Pure requires credentials",
			`{"provider":"pure","endpoint":"https://storage.example.com"}`, "credentials"),
		Entry("OSAC-managed VAST accepts a Secret reference",
			`{"provider":"vast","endpoint":"https://storage.example.com","credentials":{"username":"admin","password_secret":{"id":"fixture-secret"}}}`, ""),
		Entry("OSAC-managed VAST still requires an endpoint",
			fmt.Sprintf(`{"provider":"vast","credentials":{"username":"admin","password":%q}}`, rand.Text()), "endpoint"),
		Entry("OSAC-managed VAST with endpoint only",
			`{"provider":"vast","endpoint":"https://storage.example.com"}`, ""),
		Entry("OSAC-managed LVMS still requires credentials",
			`{"provider":"lvms","endpoint":"https://storage.example.com"}`, "credentials"),
		Entry("VAST rejects an explicitly empty credential object",
			`{"provider":"vast","endpoint":"https://storage.example.com","credentials":{}}`, "username"),
		Entry("VAST rejects credentials missing a password source",
			`{"provider":"vast","endpoint":"https://storage.example.com","credentials":{"username":"admin"}}`, "exactly one"),
		Entry("requires a provider", `{}`, "provider"),
	)

	It("preserves the provider wire type and reserves the retired ownership field", func() {
		spec := &privatev1.StorageBackendSpec{}
		Expect(protojson.Unmarshal([]byte(`{"provider":"csp-managed"}`), spec)).To(Succeed())
		data, err := protojson.Marshal(spec)
		Expect(err).NotTo(HaveOccurred())
		Expect(data).To(MatchJSON(`{"provider":"csp-managed"}`))

		descriptor := spec.ProtoReflect().Descriptor()
		Expect(descriptor.Fields().ByName("provider").Number()).To(BeEquivalentTo(1))
		Expect(descriptor.ReservedRanges().Has(5)).To(BeTrue())
		Expect(descriptor.ReservedNames().Has("csp_managed")).To(BeTrue())
		for _, field := range []string{"cspManaged", "csp_managed"} {
			Expect(protojson.Unmarshal([]byte(`{"`+field+`":true}`), spec)).To(MatchError(ContainSubstring("unknown field")))
		}
	})
})
