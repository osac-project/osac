/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
the License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package restgateway

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/osac-project/osac/fulfillment-service/internal/servers"
	"github.com/osac-project/osac/fulfillment-service/internal/validation"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

type rulesReviewFixture struct {
	privatev1.UnimplementedSelfSubjectRulesReviewsServer
}

func (rulesReviewFixture) Create(
	_ context.Context, request *privatev1.SelfSubjectRulesReviewsCreateRequest,
) (*privatev1.SelfSubjectRulesReviewsCreateResponse, error) {
	object := request.GetObject()
	if object.GetMetadata().GetTenant() != "tenant-a" || object.GetStatus() != nil {
		return nil, status.Error(codes.InvalidArgument, "expected tenant-a and no client-supplied status")
	}
	return &privatev1.SelfSubjectRulesReviewsCreateResponse{Object: &privatev1.SelfSubjectRulesReview{
		Metadata: object.GetMetadata(),
		Status: &privatev1.SelfSubjectRulesReviewStatus{
			Rules: []*privatev1.PermissionRule{{Service: "osac.public.clusters", Methods: []string{"create", "list"}}},
		},
	}}, nil
}

var _ = Describe("Self subject rules review contract", func() {
	const tenantOnly = `{"metadata":{"tenant":"tenant-a"}}`
	const rulesReviewTestTimeout = 5 * time.Second
	var (
		delegate privatev1.SelfSubjectRulesReviewsServer
		conn     *grpc.ClientConn
		gateway  http.Handler
	)

	BeforeEach(func() {
		delegate = &servers.PrivateSelfSubjectRulesReviewsServer{}
	})

	JustBeforeEach(func(ctx SpecContext) {
		logger := slog.Default()
		validator, err := validation.NewProtovalidateInterceptor().SetLogger(logger).Build()
		Expect(err).NotTo(HaveOccurred())
		publicServer, err := servers.NewSelfSubjectRulesReviewsServer(logger, delegate)
		Expect(err).NotTo(HaveOccurred())

		listener := bufconn.Listen(1024 * 1024)
		server := grpc.NewServer(grpc.UnaryInterceptor(validator.UnaryServer))
		privatev1.RegisterSelfSubjectRulesReviewsServer(server, delegate)
		publicv1.RegisterSelfSubjectRulesReviewsServer(server, publicServer)
		serveErr := make(chan error, 1)
		go func() { serveErr <- server.Serve(listener) }()
		DeferCleanup(func() {
			server.Stop()
			Expect(<-serveErr).To(Or(Succeed(), MatchError(grpc.ErrServerStopped)))
		})

		conn, err = grpc.NewClient("passthrough:///rules-review", grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
				return listener.DialContext(ctx)
			}))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(conn.Close)
		mux := newGatewayMux()
		runner := &runnerContext{grpcClient: conn}
		Expect(runner.registerHandlers(ctx, mux)).To(Succeed())
		gateway = mux
	})

	post := func(ctx context.Context, scope, body string) *httptest.ResponseRecorder {
		request := httptest.NewRequestWithContext(ctx, http.MethodPost,
			"/api/"+scope+"/v1/self_subject_rules_reviews", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		gateway.ServeHTTP(response, request)
		return response
	}

	It("returns Unimplemented over both gRPC services for a tenant-only review", func(ctx SpecContext) {
		_, err := privatev1.NewSelfSubjectRulesReviewsClient(conn).Create(ctx, &privatev1.SelfSubjectRulesReviewsCreateRequest{
			Object: &privatev1.SelfSubjectRulesReview{Metadata: &privatev1.Metadata{Tenant: "tenant-a"}},
		})
		Expect(status.Code(err)).To(Equal(codes.Unimplemented), "%v", err)
		_, err = publicv1.NewSelfSubjectRulesReviewsClient(conn).Create(ctx, &publicv1.SelfSubjectRulesReviewsCreateRequest{
			Object: &publicv1.SelfSubjectRulesReview{Metadata: &publicv1.Metadata{Tenant: "tenant-a"}},
		})
		Expect(status.Code(err)).To(Equal(codes.Unimplemented), "%v", err)
	}, SpecTimeout(rulesReviewTestTimeout))

	for _, scope := range []string{"fulfillment", "private"} {
		Describe("the "+scope+" route", func() {
			DescribeTable("validates the tenant before returning the stub status", func(ctx SpecContext, body string, code int) {
				response := post(ctx, scope, body)
				Expect(response.Code).To(Equal(code), response.Body.String())
			},
				Entry("tenant only", tenantOnly, http.StatusNotImplemented, SpecTimeout(rulesReviewTestTimeout)),
				Entry("missing metadata", `{}`, http.StatusBadRequest, SpecTimeout(rulesReviewTestTimeout)),
				Entry("empty tenant", `{"metadata":{"tenant":""}}`, http.StatusBadRequest, SpecTimeout(rulesReviewTestTimeout)),
				Entry("wildcard tenant", `{"metadata":{"tenant":"*"}}`, http.StatusBadRequest, SpecTimeout(rulesReviewTestTimeout)),
			)
		})
	}

	Context("with a private delegate returning rules", func() {
		BeforeEach(func() { delegate = rulesReviewFixture{} })

		It("maps role permission rules into the public REST response", func(ctx SpecContext) {
			response := post(ctx, "fulfillment", `{
				"metadata":{"tenant":"tenant-a"},
				"status":{"rules":[{"service":"osac.public.clusters","methods":["delete"]}]}
			}`)
			Expect(response.Code).To(Equal(http.StatusOK), response.Body.String())
			Expect(response.Body.String()).To(MatchJSON(`{
				"metadata":{"tenant":"tenant-a"},
				"status":{
					"rules":[{"service":"osac.public.clusters","methods":["create","list"]}]
				}
			}`))
		}, SpecTimeout(rulesReviewTestTimeout))
	})
})
