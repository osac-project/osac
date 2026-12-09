// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package fixtures

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	fulfillmentit "github.com/osac-project/osac/fulfillment-service/it"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Tenant waits for the normal user's tenant and default networking before workload creation.
func Tenant(ctx context.Context, tool *fulfillmentit.Tool) string {
	GinkgoHelper()

	WaitForTenantReady(ctx, tool, "users")

	return "users"
}

// WaitForTenantReady waits until one tenant's default networking is ready.
func WaitForTenantReady(ctx context.Context, tool *fulfillmentit.Tool, id string) {
	GinkgoHelper()

	client := privatev1.NewTenantsClient(tool.InternalView().AdminConn())

	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()

	Eventually(func(g Gomega) {
		requestCtx, cancel := context.WithTimeout(waitCtx, 30*time.Second)
		defer cancel()

		response, err := client.Get(requestCtx, privatev1.TenantsGetRequest_builder{Id: id}.Build())
		g.Expect(err).NotTo(HaveOccurred())

		tenant := response.GetObject()
		slog.DebugContext(ctx, "observed setup tenant state", "tenant", id, "state", tenant.GetStatus().GetState().String())
		g.Expect(tenant.GetStatus().GetState()).To(Equal(privatev1.TenantState_TENANT_STATE_SYNCED))

		ready := false

		for _, condition := range tenant.GetStatus().GetConditions() {
			if condition.GetType() == privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY &&
				condition.GetStatus() == privatev1.ConditionStatus_CONDITION_STATUS_TRUE {
				ready = true
			}
		}

		slog.DebugContext(ctx, "observed tenant default networking", "tenant", id, "ready", ready)
		g.Expect(ready).To(BeTrue(), "tenant %s networking must finish before workload creation", id)
	}).WithContext(waitCtx).WithPolling(2 * time.Second).Should(Succeed())
	slog.InfoContext(ctx, "setup tenant and default networking ready", "tenant", id)
}

// CreateNetworkingTenant creates a unique tenant for a networking integration spec.
func CreateNetworkingTenant(ctx context.Context, tool *fulfillmentit.Tool) string {
	GinkgoHelper()

	var suffix [8]byte

	_, err := rand.Read(suffix[:])
	Expect(err).NotTo(HaveOccurred())

	name := fmt.Sprintf("caas-it-network-%s", hex.EncodeToString(suffix[:]))

	created, err := privatev1.NewTenantsClient(tool.InternalView().AdminConn()).Create(ctx,
		privatev1.TenantsCreateRequest_builder{Object: privatev1.Tenant_builder{
			Metadata: privatev1.Metadata_builder{Name: name}.Build(),
		}.Build()}.Build())
	Expect(err).NotTo(HaveOccurred(), "create a test-owned networking tenant")

	return created.GetObject().GetId()
}

// DeleteNetworkingTenant deletes a spec-owned tenant and waits for application cleanup.
func DeleteNetworkingTenant(ctx context.Context, tool *fulfillmentit.Tool, id string) {
	GinkgoHelper()

	client := privatev1.NewTenantsClient(tool.InternalView().AdminConn())
	_, err := client.Delete(ctx, privatev1.TenantsDeleteRequest_builder{Id: id}.Build())
	Expect(err).NotTo(HaveOccurred(), "request deletion of the networking test tenant")

	Eventually(func(g Gomega) {
		_, getErr := client.Get(ctx, privatev1.TenantsGetRequest_builder{Id: id}.Build())
		g.Expect(status.Code(getErr)).To(Equal(codes.NotFound), "the networking test tenant must be deleted")
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(5 * time.Minute).Should(Succeed())
}
