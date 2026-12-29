// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package routeadmission

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// TestRouteAdmission runs the simulated OpenShift router contract suite.
func TestRouteAdmission(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Route admission suite")
}
