/*
Copyright (c) 2026 Red Hat Inc.
Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at
  http://www.apache.org/licenses/LICENSE-2.0
Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package restgateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	reflectionv1 "google.golang.org/grpc/reflection/grpc_reflection_v1"
	"google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/delegation"
	test "github.com/osac-project/osac/fulfillment-service/internal/testing"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// The transport must deliver the requested target and the caller's credentials together.
// Only this test backend decides whether the credential can read that target.
type probeReads struct{ calls atomic.Int32 }

func (p *probeReads) admit(ctx context.Context, target string) error {
	p.calls.Add(1)
	auth := metadata.ValueFromIncomingContext(ctx, "authorization")
	if len(auth) != 1 || auth[0] != "Bearer test-actor" || target != "a" {
		return status.Error(codes.PermissionDenied, "not granted")
	}
	return nil
}

func (p *probeReads) List(ctx context.Context, target string, _ *publicv1.ComputeInstancesListRequest) (*publicv1.ComputeInstancesListResponse, error) {
	if err := p.admit(ctx, target); err != nil {
		return nil, err
	}
	return publicv1.ComputeInstancesListResponse_builder{Total: 1}.Build(), nil
}

func (p *probeReads) Get(ctx context.Context, target string, req *publicv1.ComputeInstancesGetRequest) (*publicv1.ComputeInstancesGetResponse, error) {
	if err := p.admit(ctx, target); err != nil {
		return nil, err
	}
	return publicv1.ComputeInstancesGetResponse_builder{Object: publicv1.ComputeInstance_builder{Id: req.GetId()}.Build()}.Build(), nil
}

func (p *probeReads) Review(ctx context.Context, target string, req *publicv1.SelfSubjectAccessReviewsCreateRequest) (*publicv1.SelfSubjectAccessReviewsCreateResponse, error) {
	if err := p.admit(ctx, target); err != nil {
		return nil, err
	}
	return publicv1.SelfSubjectAccessReviewsCreateResponse_builder{Object: req.GetObject()}.Build(), nil
}

var _ = Describe("Delegated VM read transports", func() {
	var conn *grpc.ClientConn
	var handler http.Handler
	var reads *probeReads
	const vmPath = "/delegated/api/fulfillment/v1/compute_instances"
	const reviewPath = "/delegated/api/fulfillment/v1/self_subject_access_reviews"
	const key = "x-osac-target-tenant"
	const alias = "Grpc-Metadata-X-Osac-Target-Tenant"

	BeforeEach(func(ctx context.Context) {
		reads = &probeReads{}
		server := test.NewServer()
		Expect(delegation.RegisterReads(server.Registrar(), reads)).To(Succeed())
		server.Start()
		DeferCleanup(server.Stop)
		var err error
		conn, err = grpc.NewClient(server.Address(), grpc.WithTransportCredentials(insecure.NewCredentials()))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(conn.Close)
		ordinary := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
		handler, err = withDelegatedRoutes(ctx, ordinary, conn)
		Expect(err).NotTo(HaveOccurred())
	})

	request := func(method, path, body string, headers ...string) *httptest.ResponseRecorder {
		GinkgoHelper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer test-actor")
		for i := 0; i < len(headers); i += 2 {
			r.Header.Add(headers[i], headers[i+1])
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}

	It("delivers the target, credentials and object identifier to the read backend", func(ctx context.Context) {
		c := publicv1.NewComputeInstancesClient(&delegation.Client{Conn: conn})
		ctx = metadata.AppendToOutgoingContext(ctx, key, "a", "authorization", "Bearer test-actor")
		result, err := c.List(ctx, &publicv1.ComputeInstancesListRequest{})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.GetTotal()).To(Equal(int32(1)))
		resp := request("GET", vmPath+"/vm-a", "", key, "a")
		Expect(resp.Code).To(Equal(200))
		Expect(resp.Body.String()).To(MatchJSON(`{"id":"vm-a"}`))
		Expect(request("GET", vmPath, "", key, "b").Code).To(Equal(403))
	})

	DescribeTable("rejects malformed native selectors before any resource call", func(values ...string) {
		ctx := metadata.AppendToOutgoingContext(context.Background(), "authorization", "Bearer test-actor")
		for _, value := range values {
			ctx = metadata.AppendToOutgoingContext(ctx, key, value)
		}
		// Call the wire path directly so the client cannot reject a missing selector first.
		err := conn.Invoke(ctx, "/osac.delegated.v1.ComputeInstances/List", &publicv1.ComputeInstancesListRequest{}, &publicv1.ComputeInstancesListResponse{})
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(reads.calls.Load()).To(BeZero())
	}, Entry("missing"), Entry("empty", ""), Entry("duplicate", "a", "a"), Entry("conflict", "a", "b"),
		Entry("combined", "a,b"), Entry("whitespace", " a "), Entry("bad tenant name", "a/b"),
		Entry("too long", strings.Repeat("a", 64)))

	DescribeTable("rejects ambiguous HTTP selectors before any resource call", func(headers ...string) {
		Expect(request("GET", vmPath, "", headers...).Code).To(Equal(400))
		Expect(reads.calls.Load()).To(BeZero())
	}, Entry("missing"), Entry("duplicate", key, "a", key, "a"), Entry("combined", key, "a,b"),
		Entry("invalid", key, "-a"), Entry("alias only", alias, "a"),
		Entry("alias plus canonical", alias, "a", key, "a"), Entry("conflicting alias", key, "a", alias, "b"))

	It("limits previews to VM reads in the selected tenant", func() {
		const spec = `"spec":{"service":"osac.public.v1.ComputeInstances","method":"List"}`
		resp := request("POST", reviewPath, "{"+spec+"}", key, "a")
		Expect(resp.Code).To(Equal(200))
		Expect(resp.Body.String()).To(MatchJSON(`{"metadata":{"tenant":"a"},` + spec + "}"))
		Expect(request("POST", reviewPath, `{"metadata":{"tenant":"b"},`+spec+"}", key, "a").Code).To(Equal(400))
		Expect(request("POST", reviewPath, `{"spec":{"service":"osac.public.v1.ComputeInstances","method":"Delete"}}`, key, "a").Code).NotTo(Equal(200))
		Expect(request("POST", reviewPath, `{"spec":{"service":"osac.public.v1.Secrets","method":"List"}}`, key, "a").Code).To(Equal(400))
		Expect(request("POST", reviewPath, `{"spec":{"service":"osac.private.v1.ComputeInstances","method":"Get"}}`, key, "a").Code).To(Equal(400))
		Expect(reads.calls.Load()).To(Equal(int32(1)))
	})

	DescribeTable("rejects success from a backend that did not confirm this delegated tenant", func(ctx context.Context, ack ...string) {
		old := test.NewServer()
		route := publicv1.ComputeInstances_ServiceDesc
		route.ServiceName = "osac.delegated.v1.ComputeInstances"
		old.Registrar().RegisterService(&route, &test.ComputeInstancesServerFuncs{
			ListFunc: func(ctx context.Context, _ *publicv1.ComputeInstancesListRequest) (*publicv1.ComputeInstancesListResponse, error) {
				md := metadata.MD{}
				md.Set("x-osac-delegated-tenant", ack...)
				if err := grpc.SetHeader(ctx, md); err != nil {
					return nil, err
				}
				return publicv1.ComputeInstancesListResponse_builder{Items: []*publicv1.ComputeInstance{
					publicv1.ComputeInstance_builder{Id: "ordinary-vm"}.Build(),
				}}.Build(), nil
			},
		})
		old.Start()
		DeferCleanup(old.Stop)
		legacy, err := grpc.NewClient(old.Address(), grpc.WithTransportCredentials(insecure.NewCredentials()))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(legacy.Close)
		handler, err = NewDelegatedHandler(ctx, legacy)
		Expect(err).NotTo(HaveOccurred())
		resp := request("GET", vmPath, "", key, "a")
		Expect(resp.Code).To(Equal(http.StatusServiceUnavailable))
		Expect(resp.Body.String()).NotTo(ContainSubstring("ordinary-vm"))

		// Invoke is also used directly by the CLI reflection helper, without a generated client.
		result := &publicv1.ComputeInstancesListResponse{}
		client := &delegation.Client{Conn: legacy, TargetTenant: "a"}
		err = client.Invoke(ctx, publicv1.ComputeInstances_List_FullMethodName, &publicv1.ComputeInstancesListRequest{}, result)
		Expect(status.Code(err)).To(Equal(codes.Unavailable))
		Expect(result.GetItems()).To(BeEmpty())
	}, Entry("ordinary backend"), Entry("wrong target", "b"), Entry("duplicate", "a", "a"))

	It("does not expose mutation, private, or streaming services", func(ctx context.Context) {
		ctx = metadata.AppendToOutgoingContext(ctx, key, "a", "authorization", "Bearer test-actor")
		err := conn.Invoke(ctx, "/osac.delegated.v1.ComputeInstances/Create", &publicv1.ComputeInstancesCreateRequest{}, &publicv1.ComputeInstancesCreateResponse{})
		Expect(status.Code(err)).To(Equal(codes.Unimplemented))
		_, err = publicv1.NewComputeInstancesClient(conn).List(ctx, &publicv1.ComputeInstancesListRequest{})
		Expect(status.Code(err)).To(Equal(codes.Unimplemented))
		_, err = privatev1.NewComputeInstancesClient(conn).List(ctx, &privatev1.ComputeInstancesListRequest{})
		Expect(status.Code(err)).To(Equal(codes.Unimplemented))
		stream, err := reflectionv1.NewServerReflectionClient(conn).ServerReflectionInfo(ctx)
		Expect(err).NotTo(HaveOccurred())
		_, err = stream.Recv()
		Expect(status.Code(err)).To(Equal(codes.Unimplemented))
		Expect(request("POST", vmPath, "{}", key, "a").Code).To(Equal(http.StatusMethodNotAllowed))
		Expect(request("POST", vmPath, "", key, "a", "X-HTTP-Method-Override", "GET").Code).To(Equal(http.StatusMethodNotAllowed))
		Expect(request("GET", "/api/fulfillment/v1/compute_instances", "", key, "a").Code).To(Equal(http.StatusNoContent))
		Expect(reads.calls.Load()).To(BeZero())
	})
})
