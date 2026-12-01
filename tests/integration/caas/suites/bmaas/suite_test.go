// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

// Package bmaas covers standalone BareMetalInstance networking Kind/AWX scenarios.
package bmaas

import (
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/tests/integration/caas/internal/scenarios"
	"github.com/osac-project/osac/tests/integration/caas/suites/fixtures"
)

// TestBmaas runs standalone BMaaS networking consumer scenarios against a prepared profile.
func TestBmaas(t *testing.T) {
	RegisterFailHandler(Fail)
	fixtures.ConfigureLogging("bmaas")
	SetDefaultEventuallyPollingInterval(time.Second)
	RunSpecs(t, "Networking BMaaS consumer")
}

var _ = Describe("BMaaS consumer scaffolding", func() {
	It("loads standalone BMaaS scenario rows including agentless", func() {
		catalog, err := scenarios.Load()
		Expect(err).NotTo(HaveOccurred())
		Expect(catalog.ForPackage("bmaas")).NotTo(BeEmpty())
		Expect(catalog.ForProfile("bmaas-agentless-net")).NotTo(BeEmpty())
	})
})
