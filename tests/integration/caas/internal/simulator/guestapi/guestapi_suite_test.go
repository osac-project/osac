// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package guestapi

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestGuestAPI(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Guest API TLS Unit Suite")
}
