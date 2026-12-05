// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package virt

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestVirt(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Virt address stub")
}
