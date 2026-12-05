// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package virt

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("hostAddress", func() {
	It("picks a stable host offset inside an IPv4 CIDR", func() {
		address, err := hostAddress("10.9.0.0/25", 10)
		Expect(err).NotTo(HaveOccurred())
		Expect(address).To(Equal("10.9.0.10"))
	})

	It("rejects offsets outside the CIDR", func() {
		_, err := hostAddress("10.9.0.0/30", 10)
		Expect(err).To(HaveOccurred())
	})
})
