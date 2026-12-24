/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package idp

import (
	"context"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
)

var _ = Describe("Organization lock", func() {
	It("returns the context error while another operation holds the lock", func() {
		lock := newOrganizationLock()
		Expect(lock.lock(context.Background())).To(Succeed())

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		Expect(lock.lock(ctx)).To(MatchError(context.Canceled))

		lock.unlock()
	})

	It("returns the context error without taking a free lock", func() {
		lock := newOrganizationLock()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		Expect(lock.lock(ctx)).To(MatchError(context.Canceled))
		Expect(lock.lock(context.Background())).To(Succeed())
		lock.unlock()
	})

	It("keeps tenant-domain updates cancellable while another operation holds the lock", func() {
		client := &Client{}
		lock := newOrganizationLock()
		Expect(lock.lock(context.Background())).To(Succeed())
		client.organizationLocks.Store("tenant-1", lock)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := client.UpdateTenantDomains(ctx, "tenant-1", []string{"example.com"})
		Expect(err).To(MatchError(context.Canceled))

		lock.unlock()
	})

	It("keeps DeleteTenant cancellable while another operation holds the lock", func() {
		client := &Client{}
		lock := newOrganizationLock()
		Expect(lock.lock(context.Background())).To(Succeed())
		client.organizationLocks.Store("tenant-1", lock)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		Expect(client.DeleteTenant(ctx, "tenant-1")).To(MatchError(context.Canceled))

		lock.unlock()
	})
})
