// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package fixtures

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("ProfileOwnsScenario", func() {
	It("matches checked-in consumer scenario rows for known profiles", func() {
		Expect(ProfileOwnsScenario("bmaas-netris", "shared-resource-lifecycle")).To(BeTrue())
		Expect(ProfileOwnsScenario("bmaas-agentless-net", "shared-capability-rejection")).To(BeTrue())
		Expect(ProfileOwnsScenario("networking-disabled", "vmaas-lifecycle")).To(BeFalse())
		Expect(ProfileOwnsScenario("unknown-profile", "shared-resource-lifecycle")).To(BeFalse())
	})
})
