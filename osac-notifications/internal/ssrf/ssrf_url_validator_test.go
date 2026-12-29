/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package ssrf

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("URL validator", func() {
	var validator *URLValidator

	BeforeEach(func() {
		var err error
		validator, err = NewURLValidator().Build()
		Expect(err).ToNot(HaveOccurred())
	})

	DescribeTable("rejects unsafe URLs",
		func(raw string) {
			Expect(validator.ValidateURL(context.Background(), raw)).To(HaveOccurred())
		},
		Entry("empty", ""),
		Entry("http", "http://hooks.example.com/osac"),
		Entry("loopback", "https://127.0.0.1/hook"),
		Entry("private", "https://10.0.0.5/hook"),
		Entry("metadata", "https://169.254.169.254/latest"),
		Entry("cgnat", "https://100.64.1.1/hook"),
		Entry("benchmarking low", "https://198.18.0.1/hook"),
		Entry("benchmarking high", "https://198.19.255.255/hook"),
	)

	It("accepts a public IP URL", func() {
		err := validator.ValidateURL(context.Background(), "https://8.8.8.8/osac")
		Expect(err).ToNot(HaveOccurred())
	})

	It("honors a canceled context during lookup", func() {
		v, err := NewURLValidator().
			SetDNSLookupFunc(func(ctx context.Context, host string) ([]net.IPAddr, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			}).
			Build()
		Expect(err).ToNot(HaveOccurred())

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err = v.ValidateURL(ctx, "https://unused.example/hook")
		Expect(err).To(HaveOccurred())
		Expect(errors.Is(err, context.Canceled)).To(BeTrue())
		Expect(errors.Is(err, ErrHostLookup)).To(BeTrue())
	})

	It("applies a DNS lookup timeout when the parent context has none", func() {
		v, err := NewURLValidator().
			SetDNSLookupTimeout(50 * time.Millisecond).
			SetDNSLookupFunc(func(ctx context.Context, host string) ([]net.IPAddr, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			}).
			Build()
		Expect(err).ToNot(HaveOccurred())

		err = v.ValidateURL(context.Background(), "https://unused.example/hook")
		Expect(err).To(HaveOccurred())
		Expect(errors.Is(err, context.DeadlineExceeded)).To(BeTrue())
		Expect(errors.Is(err, ErrHostLookup)).To(BeTrue())
	})

	It("refuses to dial loopback from NewHTTPClient", func() {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		DeferCleanup(srv.Close)

		client := validator.NewHTTPClient(5 * time.Second)
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL, nil)
		Expect(err).ToNot(HaveOccurred())
		_, err = client.Do(req)
		Expect(err).To(HaveOccurred())
	})
})
