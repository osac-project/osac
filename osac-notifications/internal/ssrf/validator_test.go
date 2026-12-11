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

func newTestValidator(opts ...func(*URLValidatorBuilder)) *URLValidator {
	b := NewURLValidator()
	for _, opt := range opts {
		opt(b)
	}
	v, err := b.Build()
	Expect(err).ToNot(HaveOccurred())
	return v
}

var _ = Describe("URLValidator", func() {
	DescribeTable("rejects unsafe URLs",
		func(raw string) {
			err := newTestValidator().ValidateURL(context.Background(), raw)
			Expect(err).To(HaveOccurred())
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
		err := newTestValidator().ValidateURL(context.Background(), "https://8.8.8.8/osac")
		Expect(err).ToNot(HaveOccurred())
	})

	It("blocks non-public IPs", func() {
		v := newTestValidator()
		Expect(v.isBlockedIP(net.ParseIP("127.0.0.1"))).To(BeTrue())
		Expect(v.isBlockedIP(net.ParseIP("198.18.0.1"))).To(BeTrue())
		Expect(v.isBlockedIP(net.ParseIP("8.8.8.8"))).To(BeFalse())
	})

	It("honors a canceled context during lookup", func() {
		v := newTestValidator(func(b *URLValidatorBuilder) {
			b.SetLookupIPAddr(func(ctx context.Context, host string) ([]net.IPAddr, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			})
		})

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := v.lookupPublicIPs(ctx, "unused.example")
		Expect(err).To(HaveOccurred())
		Expect(errors.Is(err, context.Canceled)).To(BeTrue())
		Expect(errors.Is(err, ErrHostLookup)).To(BeTrue())
	})

	It("adds a DNS deadline when the parent has none", func() {
		v := newTestValidator()
		ctx, cancel := v.withDNSDeadline(context.Background())
		DeferCleanup(cancel)
		deadline, ok := ctx.Deadline()
		Expect(ok).To(BeTrue())
		Expect(time.Until(deadline)).To(BeNumerically("<=", v.dnsTimeout))
	})

	It("refuses to dial loopback from NewHTTPClient", func() {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		DeferCleanup(srv.Close)

		client := newTestValidator().NewHTTPClient(5 * time.Second)
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL, nil)
		Expect(err).ToNot(HaveOccurred())
		_, err = client.Do(req)
		Expect(err).To(HaveOccurred())
	})

	It("rejects blocked IPs in dialPublic", func() {
		dialer := &net.Dialer{Timeout: time.Second}
		_, err := newTestValidator().dialPublic(context.Background(), dialer, "tcp", "127.0.0.1:443")
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("not a public address"))
	})
})
