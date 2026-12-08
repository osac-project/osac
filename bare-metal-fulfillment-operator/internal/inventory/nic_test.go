/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package inventory

import (
	"errors"

	. "github.com/onsi/ginkgo/v2" //nolint:revive,staticcheck
	. "github.com/onsi/gomega"    //nolint:revive,staticcheck
)

var _ = Describe("NIC inventory helpers", func() {
	Describe("HostNICsFromMACs", func() {
		It("lowercases MACs and preserves input order", func() {
			got := HostNICsFromMACs([]string{"AA:BB:CC:DD:EE:01", "ff:00:11:22:33:44"})
			Expect(got).To(Equal([]HostNIC{
				{MAC: "aa:bb:cc:dd:ee:01"},
				{MAC: "ff:00:11:22:33:44"},
			}))
		})
	})

	Describe("ValidateHostNICs", func() {
		It("returns ErrNoNICInventory when no NICs are present", func() {
			err := ValidateHostNICs(nil)
			Expect(errors.Is(err, ErrNoNICInventory)).To(BeTrue())
			Expect(err).To(MatchError(noNICInventoryMessage))
		})

		It("returns nil when NICs are present", func() {
			Expect(ValidateHostNICs([]HostNIC{{MAC: "aa:bb:cc:dd:ee:01"}})).To(Succeed())
		})
	})

	Describe("BuildHostNICs", func() {
		It("returns NICs when data exists", func() {
			got, err := BuildHostNICs([]string{"AA:BB:CC:DD:EE:01"})
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(Equal([]HostNIC{{MAC: "aa:bb:cc:dd:ee:01"}}))
		})

		It("returns ErrNoNICInventory when data is empty", func() {
			_, err := BuildHostNICs(nil)
			Expect(errors.Is(err, ErrNoNICInventory)).To(BeTrue())
			Expect(err).To(MatchError(noNICInventoryMessage))
		})
	})
})
