// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

// Package shared covers shared networking-resource and cross-service Kind/AWX scenarios.
package shared

import (
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/tests/integration/caas/internal/scenarios"
	"github.com/osac-project/osac/tests/integration/caas/suites/fixtures"
)

// TestShared runs shared networking consumer scenarios against a prepared profile.
func TestShared(t *testing.T) {
	RegisterFailHandler(Fail)
	fixtures.ConfigureLogging("shared")
	SetDefaultEventuallyPollingInterval(time.Second)
	RunSpecs(t, "Networking shared consumer")
}

var _ = Describe("Shared consumer scaffolding", func() {
	It("loads shared and cross-service scenario rows", func() {
		catalog, err := scenarios.Load()
		Expect(err).NotTo(HaveOccurred())
		Expect(catalog.ForPackage("shared")).NotTo(BeEmpty())
	})
})
