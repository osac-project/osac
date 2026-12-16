// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

// Package shared covers shared networking-resource and cross-service Kind/AWX scenarios.
package shared

import (
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/tests/integration/caas/suites/fixtures"
)

// TestShared runs shared networking consumers against the prepared installation.
func TestShared(t *testing.T) {
	RegisterFailHandler(Fail)
	fixtures.ConfigureLogging("shared")
	SetDefaultEventuallyPollingInterval(time.Second)
	RunSpecs(t, "Networking shared consumer")
}
