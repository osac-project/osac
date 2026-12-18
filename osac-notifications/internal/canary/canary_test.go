package canary_test

import (
	. "github.com/onsi/ginkgo/v2"
)

var _ = Describe("Quarantine canary", func() {
	It("fails on purpose and is on the quarantine list", func() {
		Fail("canary: this failure must be ignored by the quarantine gate")
	})

	It("passes", func() {})

	It("fails on purpose and is NOT on the list", func() {
		Fail("canary: this failure must still fail the job")
	})
})
