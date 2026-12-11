/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package connect

import (
	"context"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/osac-project/osac/fulfillment-service/internal/config"
	testutils "github.com/osac-project/osac/fulfillment-service/internal/testing"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

type tenantScopedComputeInstancesServer struct {
	publicv1.UnimplementedComputeInstancesServer
	filter string
	items  []*publicv1.ComputeInstance
}

func (s *tenantScopedComputeInstancesServer) List(
	_ context.Context, request *publicv1.ComputeInstancesListRequest,
) (*publicv1.ComputeInstancesListResponse, error) {
	s.filter = request.GetFilter()
	return publicv1.ComputeInstancesListResponse_builder{
		Items: s.items,
		Size:  int32(len(s.items)),
		Total: int32(len(s.items)),
	}.Build(), nil
}

var _ = Describe("ResolveInstance", func() {
	It("scopes the lookup to the selected tenant", func() {
		server := testutils.NewServer()
		DeferCleanup(server.Stop)
		instances := &tenantScopedComputeInstancesServer{
			items: []*publicv1.ComputeInstance{publicv1.ComputeInstance_builder{Id: "vm-id"}.Build()},
		}
		publicv1.RegisterComputeInstancesServer(server.Registrar(), instances)
		server.Start()

		conn, err := grpc.NewClient(server.Address(), grpc.WithTransportCredentials(insecure.NewCredentials()))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(conn.Close)

		ctx := config.TenantIntoContext(context.Background(), "tenant-a")
		id, err := ResolveInstance(ctx, conn, "tenant-vm")
		Expect(err).NotTo(HaveOccurred())
		Expect(id).To(Equal("vm-id"))
		Expect(instances.filter).To(Equal(
			`(this.id == "tenant-vm" || this.metadata.name == "tenant-vm") && this.metadata.tenant == "tenant-a"`,
		))
	})
})
