/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"errors"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("Networking CIDRs lock", func() {
	var lockCtx context.Context

	// begin starts an independent transaction that is rolled back if the spec ends without ending it.
	begin := func() (context.Context, database.Tx) {
		tx, err := tm.Begin(lockCtx)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func() {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			abortErr := errors.New("spec finished without ending the transaction")
			tx.ReportError(&abortErr)
			// Ending an already ended transaction only returns an error.
			_ = tx.End(cleanupCtx)
		})
		return database.TxIntoContext(lockCtx, tx), tx
	}

	// lockAsync takes the lock in its own goroutine and returns a channel that receives the result.
	lockAsync := func(ctx context.Context, exclusive bool) chan error {
		result := make(chan error, 1)
		go func() {
			defer GinkgoRecover()
			result <- lockNetworkingCIDRs(ctx, exclusive)
		}()
		return result
	}

	BeforeEach(func() {
		// The suite transaction stays open for the whole spec; end it so the transactions below are independent.
		Expect(suiteTx.End(ctx)).To(Succeed())
		suiteTx = nil

		var cancel context.CancelFunc
		lockCtx, cancel = context.WithTimeout(context.Background(), time.Minute)
		DeferCleanup(cancel)
	})

	It("makes an exclusive lock wait until the transaction that holds it commits", func() {
		firstCtx, firstTx := begin()
		Expect(lockNetworkingCIDRs(firstCtx, true)).To(Succeed())

		secondCtx, secondTx := begin()
		second := lockAsync(secondCtx, true)
		Consistently(second, 500*time.Millisecond).ShouldNot(Receive())

		Expect(firstTx.End(firstCtx)).To(Succeed())
		Eventually(second, 10*time.Second).Should(Receive(BeNil()))
		Expect(secondTx.End(secondCtx)).To(Succeed())
	})

	It("makes an exclusive lock wait for a shared one", func() {
		firstCtx, firstTx := begin()
		Expect(lockNetworkingCIDRs(firstCtx, false)).To(Succeed())

		secondCtx, secondTx := begin()
		second := lockAsync(secondCtx, true)
		Consistently(second, 500*time.Millisecond).ShouldNot(Receive())

		Expect(firstTx.End(firstCtx)).To(Succeed())
		Eventually(second, 10*time.Second).Should(Receive(BeNil()))
		Expect(secondTx.End(secondCtx)).To(Succeed())
	})

	It("makes a Cluster create wait while a pool create holds the exclusive lock", func() {
		server, err := NewPrivateClustersServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		firstCtx, firstTx := begin()
		Expect(lockNetworkingCIDRs(firstCtx, true)).To(Succeed())

		secondCtx, _ := begin()
		secondCtx = auth.ContextWithSubject(secondCtx, &auth.Subject{User: "test-user"})
		second := make(chan struct{})
		go func() {
			defer GinkgoRecover()
			defer close(second)
			// The candidate has no template, so preparation fails once it gets past the lock:
			_ = server.prepareCreate(secondCtx, privatev1.Cluster_builder{
				Metadata: privatev1.Metadata_builder{Name: "lock-order", Tenant: testTenant}.Build(),
			}.Build())
		}()
		Consistently(second, 500*time.Millisecond).ShouldNot(BeClosed())

		Expect(firstTx.End(firstCtx)).To(Succeed())
		Eventually(second, 10*time.Second).Should(BeClosed())
	})

	It("lets shared locks proceed together", func() {
		firstCtx, firstTx := begin()
		Expect(lockNetworkingCIDRs(firstCtx, false)).To(Succeed())

		secondCtx, secondTx := begin()
		Eventually(lockAsync(secondCtx, false), 10*time.Second).Should(Receive(BeNil()))

		Expect(secondTx.End(secondCtx)).To(Succeed())
		Expect(firstTx.End(firstCtx)).To(Succeed())
	})
})
