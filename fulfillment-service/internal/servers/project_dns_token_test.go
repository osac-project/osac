/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
the License. You may obtain a copy of the License at

   http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"errors"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// dnsTokenDrawResult is one scripted outcome of a token draw.
type dnsTokenDrawResult struct {
	token string
	err   error
}

// draw returns a dnsTokenDrawResult as its two values.
func (r dnsTokenDrawResult) draw() (string, error) {
	return r.token, r.err
}

// scriptedDraw returns a draw function that returns the given results in
// order, and a pointer to the number of calls made so far. A call beyond the
// scripted results fails the test by panicking with an index error.
func scriptedDraw(results ...dnsTokenDrawResult) (func() (string, error), *int) {
	calls := 0
	draw := func() (string, error) {
		result := results[calls]
		calls++
		return result.draw()
	}
	return draw, &calls
}

// validTokens returns n distinct valid tokens, for collision exhaustion.
func validTokens(n int) []dnsTokenDrawResult {
	results := make([]dnsTokenDrawResult, 0, n)
	for i := range n {
		token := []byte("aaaaa")
		for value, pos := i, len(token)-1; value > 0; pos-- {
			token[pos] = projectDNSTokenAlphabet[value%32]
			value /= 32
		}
		results = append(results, dnsTokenDrawResult{token: string(token)})
	}
	return results
}

var _ = Describe("Project DNS token assignment", func() {
	var projects *dao.GenericDAO[*privatev1.Project]

	createProject := func(name, tenant, parent string) *privatev1.Project {
		response, err := projects.Create().SetObject(privatev1.Project_builder{
			Metadata: privatev1.Metadata_builder{
				Name:    name,
				Tenant:  tenant,
				Project: parent,
			}.Build(),
			Spec: privatev1.ProjectSpec_builder{
				Title: name,
			}.Build(),
		}.Build()).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		return response.GetObject()
	}

	registryCount := func(token string) int {
		tx, err := database.TxFromContext(ctx)
		Expect(err).ToNot(HaveOccurred())
		query := `select count(*) from issued_project_dns_tokens`
		args := []any{}
		if token != "" {
			query += ` where token = $1`
			args = append(args, token)
		}
		var count int
		Expect(tx.QueryRow(ctx, query, args...).Scan(&count)).To(Succeed())
		return count
	}

	readProject := func(id string) *privatev1.Project {
		response, err := projects.Get().SetId(id).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		return response.GetObject()
	}

	BeforeEach(func() {
		var err error

		// Create the tenants used in the tests:
		tenantsDao, err := dao.NewGenericDAO[*privatev1.Tenant]().
			SetLogger(logger).
			SetTableName("tenants").
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())
		for _, name := range []string{"my-tenant", "your-tenant"} {
			_, err = tenantsDao.Create().
				SetObject(privatev1.Tenant_builder{
					Id: name,
					Metadata: privatev1.Metadata_builder{
						Name:   name,
						Tenant: name,
					}.Build(),
				}.Build()).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
		}

		// Create the projects DAO used by the assignment helper:
		projects, err = dao.NewGenericDAO[*privatev1.Project]().
			SetLogger(logger).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())
	})

	Describe("Token generation", func() {
		It("Draws five lowercase base32 characters", func() {
			for range 100 {
				token, err := newProjectDNSToken()
				Expect(err).ToNot(HaveOccurred())
				Expect(token).To(MatchRegexp(`^[a-z2-7]{5}$`))
			}
		})
	})

	Describe("First use", func() {
		It("Assigns a token to a root project and records the reservation", func() {
			project := createProject("root", "my-tenant", "")
			version := project.GetMetadata().GetVersion()

			draw, calls := scriptedDraw(dnsTokenDrawResult{token: "abcde"})
			token, err := ensureProjectDNSToken(ctx, projects, project.GetId(), "my-tenant", "root", draw)
			Expect(err).ToNot(HaveOccurred())
			Expect(token).To(Equal("abcde"))
			Expect(*calls).To(Equal(1))

			// The stored project carries the token, with the version advanced:
			updated := readProject(project.GetId())
			Expect(updated.GetStatus().HasDnsToken()).To(BeTrue())
			Expect(updated.GetStatus().GetDnsToken()).To(Equal("abcde"))
			Expect(updated.GetMetadata().GetVersion()).To(Equal(version + 1))

			// Exactly one registry row exists:
			Expect(registryCount("")).To(Equal(1))
			Expect(registryCount("abcde")).To(Equal(1))
		})

		It("Assigns distinct tokens to equal paths and equal leaves", func() {
			rootMine := createProject("root", "my-tenant", "")
			nested := createProject("root.child", "my-tenant", "root")
			rootYours := createProject("root", "your-tenant", "")
			createProject("other", "my-tenant", "")
			otherParent := createProject("other.leaf", "my-tenant", "other")

			expect := func(project *privatev1.Project, tenant, expected string) {
				draw, _ := scriptedDraw(dnsTokenDrawResult{token: expected})
				token, err := ensureProjectDNSToken(ctx, projects, project.GetId(), tenant,
					project.GetMetadata().GetName(), draw)
				Expect(err).ToNot(HaveOccurred())
				Expect(token).To(Equal(expected))
				stored := readProject(project.GetId())
				Expect(stored.GetStatus().GetDnsToken()).To(Equal(expected))
			}

			expect(rootMine, "my-tenant", "aaaaa")
			expect(rootYours, "your-tenant", "bbbbb")
			expect(nested, "my-tenant", "ccccc")
			expect(otherParent, "my-tenant", "ddddd")

			// One registry row per assignment:
			Expect(registryCount("")).To(Equal(4))
		})

		It("Reuses the stored token without drawing", func() {
			project := createProject("root", "my-tenant", "")
			draw, _ := scriptedDraw(dnsTokenDrawResult{token: "abcde"})
			_, err := ensureProjectDNSToken(ctx, projects, project.GetId(), "my-tenant", "root", draw)
			Expect(err).ToNot(HaveOccurred())
			assigned := readProject(project.GetId())

			drawCalls := 0
			neverDraw := func() (string, error) {
				drawCalls++
				return "", errors.New("draw must not be called")
			}
			token, err := ensureProjectDNSToken(ctx, projects, project.GetId(), "my-tenant", "root", neverDraw)
			Expect(err).ToNot(HaveOccurred())
			Expect(token).To(Equal("abcde"))
			Expect(drawCalls).To(BeZero())

			// The version did not advance again:
			reused := readProject(project.GetId())
			Expect(reused.GetMetadata().GetVersion()).To(Equal(assigned.GetMetadata().GetVersion()))
			Expect(registryCount("")).To(Equal(1))
		})
	})

	Describe("Rejection before drawing", func() {
		It("Rejects missing identity inputs", func() {
			project := createProject("root", "my-tenant", "")
			for _, args := range [][3]string{
				{"", "my-tenant", "root"},
				{project.GetId(), "", "root"},
				{project.GetId(), "my-tenant", ""},
			} {
				draw, calls := scriptedDraw(dnsTokenDrawResult{token: "abcde"})
				token, err := ensureProjectDNSToken(ctx, projects, args[0], args[1], args[2], draw)
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument), fmt.Sprintf("%v", args))
				Expect(token).To(BeEmpty())
				Expect(*calls).To(BeZero())
			}
		})

		It("Rejects a missing project as not found", func() {
			draw, calls := scriptedDraw(dnsTokenDrawResult{token: "abcde"})
			token, err := ensureProjectDNSToken(ctx, projects, "missing-id", "my-tenant", "root", draw)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
			Expect(token).To(BeEmpty())
			Expect(*calls).To(BeZero())
		})

		It("Rejects a tenant or full name mismatch as not found", func() {
			project := createProject("root", "my-tenant", "")
			for _, args := range [][3]string{
				{project.GetId(), "your-tenant", "root"},
				{project.GetId(), "my-tenant", "nope"},
				{project.GetId(), "my-tenant", "root.child"},
			} {
				draw, calls := scriptedDraw(dnsTokenDrawResult{token: "abcde"})
				token, err := ensureProjectDNSToken(ctx, projects, args[0], args[1], args[2], draw)
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound), fmt.Sprintf("%v", args))
				Expect(token).To(BeEmpty())
				Expect(*calls).To(BeZero())
			}

			// The untouched project has no token:
			Expect(readProject(project.GetId()).GetStatus().HasDnsToken()).To(BeFalse())
			Expect(registryCount("")).To(BeZero())
		})

		It("Rejects a project outside the caller's visibility as not found", func() {
			// The project is created and committed outside the suite
			// transaction so a fresh reader can see it:
			setupTx, err := tm.Begin(context.Background())
			Expect(err).ToNot(HaveOccurred())
			setupCtx := database.TxIntoContext(context.Background(), setupTx)
			tenantsDao, err := dao.NewGenericDAO[*privatev1.Tenant]().
				SetLogger(logger).
				SetTableName("tenants").
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = tenantsDao.Create().
				SetObject(privatev1.Tenant_builder{
					Id: "hidden-tenant",
					Metadata: privatev1.Metadata_builder{
						Name:   "hidden-tenant",
						Tenant: "hidden-tenant",
					}.Build(),
				}.Build()).
				Do(setupCtx)
			Expect(err).ToNot(HaveOccurred())
			committedProjects, err := dao.NewGenericDAO[*privatev1.Project]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			created, err := committedProjects.Create().SetObject(privatev1.Project_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   "root",
					Tenant: "hidden-tenant",
				}.Build(),
			}.Build()).Do(setupCtx)
			Expect(err).ToNot(HaveOccurred())
			Expect(setupTx.End(setupCtx)).To(Succeed())

			// A caller that can see only 'my-tenant' cannot address the
			// project, and no draw happens:
			limitedTenancy := auth.NewMockTenancyLogic(ctrl)
			visibility, err := auth.NewVisibility().AddVisibleTenant("my-tenant").Build()
			Expect(err).ToNot(HaveOccurred())
			limitedTenancy.EXPECT().DetermineVisibility(gomock.Any()).
				Return(visibility, nil).
				AnyTimes()
			limitedProjects, err := dao.NewGenericDAO[*privatev1.Project]().
				SetLogger(logger).
				SetTenancyLogic(limitedTenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			hiddenTx, err := tm.Begin(context.Background())
			Expect(err).ToNot(HaveOccurred())
			hiddenCtx := database.TxIntoContext(context.Background(), hiddenTx)
			draw, calls := scriptedDraw(dnsTokenDrawResult{token: "abcde"})
			token, err := ensureProjectDNSToken(hiddenCtx, limitedProjects,
				created.GetObject().GetId(), "hidden-tenant", "root", draw)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
			Expect(token).To(BeEmpty())
			Expect(*calls).To(BeZero())
			Expect(hiddenTx.End(hiddenCtx)).To(Succeed())
		})

		It("Refuses a project that is being deleted", func() {
			project := createProject("root", "my-tenant", "")
			tx, err := database.TxFromContext(ctx)
			Expect(err).ToNot(HaveOccurred())
			_, err = tx.Exec(ctx,
				`update projects set deletion_timestamp = now() where id = $1`, project.GetId())
			Expect(err).ToNot(HaveOccurred())

			draw, calls := scriptedDraw(dnsTokenDrawResult{token: "abcde"})
			token, err := ensureProjectDNSToken(ctx, projects, project.GetId(), "my-tenant", "root", draw)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
			Expect(token).To(BeEmpty())
			Expect(*calls).To(BeZero())
			Expect(registryCount("")).To(BeZero())
		})

		It("Fails closed on a corrupt stored token without repairing it", func() {
			project := createProject("root", "my-tenant", "")
			draw, _ := scriptedDraw(dnsTokenDrawResult{token: "abcde"})
			_, err := ensureProjectDNSToken(ctx, projects, project.GetId(), "my-tenant", "root", draw)
			Expect(err).ToNot(HaveOccurred())

			tx, err := database.TxFromContext(ctx)
			Expect(err).ToNot(HaveOccurred())
			_, err = tx.Exec(ctx,
				`update projects set data = jsonb_set(data, '{status,dns_token}', '"AB1xy"') where id = $1`,
				project.GetId())
			Expect(err).ToNot(HaveOccurred())

			neverDraw := func() (string, error) {
				return "", errors.New("draw must not be called")
			}
			token, err := ensureProjectDNSToken(ctx, projects, project.GetId(), "my-tenant", "root", neverDraw)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.DataLoss))
			Expect(token).To(BeEmpty())

			// The corrupt value is still there, unrepaired:
			Expect(readProject(project.GetId()).GetStatus().GetDnsToken()).To(Equal("AB1xy"))
		})
	})

	Describe("Collisions and failures", func() {
		seedRegistry := func(tokens ...string) {
			tx, err := database.TxFromContext(ctx)
			Expect(err).ToNot(HaveOccurred())
			for _, token := range tokens {
				_, err = tx.Exec(ctx,
					`insert into issued_project_dns_tokens (token) values ($1)`, token)
				Expect(err).ToNot(HaveOccurred())
			}
		}

		It("Retries a live collision and reserves the next candidate", func() {
			project := createProject("root", "my-tenant", "")
			seedRegistry("aaaaa")

			draw, calls := scriptedDraw(
				dnsTokenDrawResult{token: "aaaaa"},
				dnsTokenDrawResult{token: "bbbbb"},
			)
			token, err := ensureProjectDNSToken(ctx, projects, project.GetId(), "my-tenant", "root", draw)
			Expect(err).ToNot(HaveOccurred())
			Expect(token).To(Equal("bbbbb"))
			Expect(*calls).To(Equal(2))

			// Both the pre-existing reservation and the new one are present:
			Expect(registryCount("aaaaa")).To(Equal(1))
			Expect(registryCount("bbbbb")).To(Equal(1))
			Expect(readProject(project.GetId()).GetStatus().GetDnsToken()).To(Equal("bbbbb"))
		})

		It("Stops after 32 collisions without assigning", func() {
			project := createProject("root", "my-tenant", "")
			seeded := validTokens(32)
			seeds := make([]string, 0, 32)
			for _, result := range seeded {
				seeds = append(seeds, result.token)
			}
			seedRegistry(seeds...)

			draw, calls := scriptedDraw(seeded...)
			token, err := ensureProjectDNSToken(ctx, projects, project.GetId(), "my-tenant", "root", draw)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.ResourceExhausted))
			Expect(token).To(BeEmpty())
			Expect(*calls).To(Equal(32))

			// No assignment and no reservation beyond the seeded ones:
			Expect(readProject(project.GetId()).GetStatus().HasDnsToken()).To(BeFalse())
			Expect(registryCount("")).To(Equal(32))
		})

		It("Propagates a draw failure without reserving", func() {
			project := createProject("root", "my-tenant", "")
			draw, calls := scriptedDraw(dnsTokenDrawResult{err: errors.New("entropy exhausted")})
			token, err := ensureProjectDNSToken(ctx, projects, project.GetId(), "my-tenant", "root", draw)
			Expect(err).To(MatchError("entropy exhausted"))
			Expect(token).To(BeEmpty())
			Expect(*calls).To(Equal(1))

			// Nothing was assigned or reserved:
			Expect(readProject(project.GetId()).GetStatus().HasDnsToken()).To(BeFalse())
			Expect(registryCount("")).To(BeZero())
		})

		It("Stops when the context is cancelled", func() {
			project := createProject("root", "my-tenant", "")
			seedRegistry("aaaaa")

			cancellable, cancel := context.WithCancel(ctx)
			DeferCleanup(cancel)
			drawCalls := 0
			draw := func() (string, error) {
				drawCalls++
				// The colliding candidate is drawn, then the caller's
				// context is cancelled before the reservation runs:
				cancel()
				return "aaaaa", nil
			}
			token, err := ensureProjectDNSToken(cancellable, projects, project.GetId(),
				"my-tenant", "root", draw)
			Expect(err).To(MatchError(context.Canceled))
			Expect(token).To(BeEmpty())
			Expect(drawCalls).To(Equal(1))

			// The cancelled call assigned nothing and added no reservation:
			Expect(readProject(project.GetId()).GetStatus().HasDnsToken()).To(BeFalse())
			Expect(registryCount("")).To(Equal(1))
		})
	})
})
