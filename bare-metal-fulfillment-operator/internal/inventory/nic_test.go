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
	"fmt"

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

	Describe("BuildHostNICs", func() {
		It("returns NICs when data exists", func() {
			got, err := BuildHostNICs("host-1", []string{"AA:BB:CC:DD:EE:01"}, ErrNICInventoryUnavailable)
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(Equal([]HostNIC{{MAC: "aa:bb:cc:dd:ee:01"}}))
		})

		It("returns ErrNICInventoryUnavailable with the shared message when data is empty", func() {
			_, err := BuildHostNICs("host-1", nil, ErrNICInventoryUnavailable)
			Expect(errors.Is(err, ErrNICInventoryUnavailable)).To(BeTrue())
			Expect(err).To(MatchError(ContainSubstring(fmt.Sprintf(noNICInventoryMessage, "host-1"))))
		})

		It("returns ErrNICDiscoveryUnsupported for a non-fatal empty result", func() {
			_, err := BuildHostNICs("host-1", nil, ErrNICDiscoveryUnsupported)
			Expect(errors.Is(err, ErrNICDiscoveryUnsupported)).To(BeTrue())
		})
	})
})
