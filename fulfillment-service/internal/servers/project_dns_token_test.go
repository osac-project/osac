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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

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
// order, and a pointer to the number of calls made so far. A call beyond
// the scripted results returns an error, so an unexpected extra draw fails
// the owning spec instead of panicking inside a test goroutine.
func scriptedDraw(results ...dnsTokenDrawResult) (func() (string, error), *int) {
	calls := 0
	draw := func() (string, error) {
		if calls >= len(results) {
			return "", fmt.Errorf("scripted draw exhausted after %d results", len(results))
		}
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

// specTx ends itself during spec cleanup if an assertion fails before the
// explicit end, so an open transaction cannot hold its pooled connection
// past the spec and hang the suite teardown, and so its partial writes
// roll back instead of committing.
type specTx struct {
	tx    database.Tx
	ctx   context.Context
	ended bool
}

// end ends the transaction once with the caller's intended outcome: it
// commits a transaction that reached its explicit end. Later calls,
// including the spec cleanup, are no-ops, so a transaction cannot be ended
// twice.
func (s *specTx) end() error {
	if s.ended {
		return nil
	}
	s.ended = true
	return s.tx.End(s.ctx)
}

// cleanup ends the transaction during spec cleanup, after an assertion
// failed before the explicit end. An error is reported first, so the
// partial writes of the failed spec roll back instead of committing.
func (s *specTx) cleanup() error {
	if s.ended {
		return nil
	}
	var failure = errors.New("spec ended without an explicit transaction end")
	s.tx.ReportError(&failure)
	s.ended = true
	return s.tx.End(s.ctx)
}

// trackTx registers the cleanup that ends the transaction when the spec
// ends, and returns the wrapper whose end method disarms that cleanup.
func trackTx(tx database.Tx, ctx context.Context) *specTx {
	spec := &specTx{tx: tx, ctx: ctx}
	DeferCleanup(func() {
		Expect(spec.cleanup()).To(Succeed())
	})
	return spec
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
		var count int
		if token == "" {
			Expect(tx.QueryRow(ctx,
				`select count(*) from issued_project_dns_tokens`).Scan(&count)).To(Succeed())
		} else {
			Expect(tx.QueryRow(ctx,
				`select count(*) from issued_project_dns_tokens where token = $1`,
				token).Scan(&count)).To(Succeed())
		}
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
			// Two distinct paths that share the same leaf:
			otherParent := createProject("other.child", "my-tenant", "other")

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
			// Create the project and its tenant in a committed transaction so
			// the assignment is visible to a fresh instance:
			assignTx, err := tm.Begin(context.Background())
			Expect(err).ToNot(HaveOccurred())
			assignSpec := trackTx(assignTx, auth.ContextWithSubject(
				database.TxIntoContext(context.Background(), assignTx),
				&auth.Subject{User: "test-user"},
			))
			tenantsDao, err := dao.NewGenericDAO[*privatev1.Tenant]().
				SetLogger(logger).
				SetTableName("tenants").
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, err = tenantsDao.Create().
				SetObject(privatev1.Tenant_builder{
					Id: "reuse-tenant",
					Metadata: privatev1.Metadata_builder{
						Name:   "reuse-tenant",
						Tenant: "reuse-tenant",
					}.Build(),
				}.Build()).
				Do(assignSpec.ctx)
			Expect(err).ToNot(HaveOccurred())
			created, err := projects.Create().SetObject(privatev1.Project_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   "root",
					Tenant: "reuse-tenant",
				}.Build(),
			}.Build()).Do(assignSpec.ctx)
			Expect(err).ToNot(HaveOccurred())
			id := created.GetObject().GetId()

			draw, _ := scriptedDraw(dnsTokenDrawResult{token: "abcde"})
			_, err = ensureProjectDNSToken(assignSpec.ctx, projects, id, "reuse-tenant", "root", draw)
			Expect(err).ToNot(HaveOccurred())
			Expect(assignSpec.end()).To(Succeed())
			assigned := readProject(id)

			// A fresh DAO against the same database in a new transaction
			// reuses the stored token without drawing:
			freshProjects, err := dao.NewGenericDAO[*privatev1.Project]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			reuseTx, err := tm.Begin(context.Background())
			Expect(err).ToNot(HaveOccurred())
			reuseSpec := trackTx(reuseTx, auth.ContextWithSubject(
				database.TxIntoContext(context.Background(), reuseTx),
				&auth.Subject{User: "test-user"},
			))
			drawCalls := 0
			neverDraw := func() (string, error) {
				drawCalls++
				return "", errors.New("draw must not be called")
			}
			token, err := ensureProjectDNSToken(reuseSpec.ctx, freshProjects, id, "reuse-tenant", "root", neverDraw)
			Expect(err).ToNot(HaveOccurred())
			Expect(token).To(Equal("abcde"))
			Expect(drawCalls).To(BeZero())
			Expect(reuseSpec.end()).To(Succeed())

			// The version did not advance again and no row was added:
			reused := readProject(id)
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
			} {
				draw, calls := scriptedDraw(dnsTokenDrawResult{token: "abcde"})
				token, err := ensureProjectDNSToken(ctx, projects, args[0], args[1], args[2], draw)
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument), fmt.Sprintf("%v", args))
				Expect(token).To(BeEmpty())
				Expect(*calls).To(BeZero())
			}
		})

		It("Assigns a token to the tenant's default project", func() {
			// The default project is created automatically for each tenant
			// with an empty full name:
			listResponse, err := projects.List().SetFilter(
				`this.metadata.tenant == 'my-tenant' && this.metadata.name == ''`).Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(listResponse.GetItems()).To(HaveLen(1))
			project := listResponse.GetItems()[0]
			Expect(project.GetMetadata().GetName()).To(BeEmpty())
			version := project.GetMetadata().GetVersion()

			draw, calls := scriptedDraw(dnsTokenDrawResult{token: "abcde"})
			token, err := ensureProjectDNSToken(ctx, projects, project.GetId(), "my-tenant", "", draw)
			Expect(err).ToNot(HaveOccurred())
			Expect(token).To(Equal("abcde"))
			Expect(*calls).To(Equal(1))

			// The stored default project carries the token:
			updated := readProject(project.GetId())
			Expect(updated.GetStatus().GetDnsToken()).To(Equal("abcde"))
			Expect(updated.GetMetadata().GetVersion()).To(Equal(version + 1))
			Expect(registryCount("abcde")).To(Equal(1))

			// A mismatched path is still refused for the default project:
			draw, calls = scriptedDraw(dnsTokenDrawResult{token: "zzzzz"})
			_, err = ensureProjectDNSToken(ctx, projects, project.GetId(), "my-tenant", "root", draw)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
			Expect(*calls).To(BeZero())

			// Subsequent calls reuse the stored token without drawing:
			drawCalls := 0
			neverDraw := func() (string, error) {
				drawCalls++
				return "", errors.New("draw must not be called")
			}
			token, err = ensureProjectDNSToken(ctx, projects, project.GetId(), "my-tenant", "", neverDraw)
			Expect(err).ToNot(HaveOccurred())
			Expect(token).To(Equal("abcde"))
			Expect(drawCalls).To(BeZero())
			Expect(registryCount("")).To(Equal(1))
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
			setupSpec := trackTx(setupTx, database.TxIntoContext(context.Background(), setupTx))
			setupCtx := setupSpec.ctx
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
			Expect(setupSpec.end()).To(Succeed())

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
			hiddenSpec := trackTx(hiddenTx, database.TxIntoContext(context.Background(), hiddenTx))
			hiddenCtx := hiddenSpec.ctx
			draw, calls := scriptedDraw(dnsTokenDrawResult{token: "abcde"})
			token, err := ensureProjectDNSToken(hiddenCtx, limitedProjects,
				created.GetObject().GetId(), "hidden-tenant", "root", draw)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
			Expect(token).To(BeEmpty())
			Expect(*calls).To(BeZero())
			Expect(hiddenSpec.end()).To(Succeed())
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

	// dnsTokenOutcome is the result of one assignment call.
	type dnsTokenOutcome struct {
		token string
		err   error
	}

	// dnsTokenCaller is one side of a contention test: an open transaction
	// with its backend PID, and for racing callers the result and
	// completion channels.
	type dnsTokenCaller struct {
		tx      *specTx
		pid     int
		results chan dnsTokenOutcome
		done    chan struct{}
	}

	Describe("Contention, rollback and retirement", func() {
		const tenantName = "race-tenant"

		var projects *dao.GenericDAO[*privatev1.Project]

		beginTx := func() *specTx {
			tx, err := tm.Begin(context.Background())
			Expect(err).ToNot(HaveOccurred())
			return trackTx(tx, auth.ContextWithSubject(
				database.TxIntoContext(context.Background(), tx),
				&auth.Subject{User: "test-user"},
			))
		}

		// committed runs fn in its own committed transaction.
		committed := func(fn func(ctx context.Context)) {
			tx := beginTx()
			fn(tx.ctx)
			Expect(tx.end()).To(Succeed())
		}

		newServer := func() *PrivateProjectsServer {
			server, err := NewPrivateProjectsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			return server
		}

		seedTenant := func() {
			committed(func(ctx context.Context) {
				tenantsDao, err := dao.NewGenericDAO[*privatev1.Tenant]().
					SetLogger(logger).
					SetTableName("tenants").
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())
				_, err = tenantsDao.Create().
					SetObject(privatev1.Tenant_builder{
						Id: tenantName,
						Metadata: privatev1.Metadata_builder{
							Name:   tenantName,
							Tenant: tenantName,
						}.Build(),
					}.Build()).
					Do(ctx)
				Expect(err).ToNot(HaveOccurred())
			})
		}

		createCommittedProject := func(name string, finalizers []string) *privatev1.Project {
			server := newServer()
			var created *privatev1.ProjectsCreateResponse
			committed(func(ctx context.Context) {
				var err error
				created, err = server.Create(ctx, privatev1.ProjectsCreateRequest_builder{
					Object: privatev1.Project_builder{
						Metadata: privatev1.Metadata_builder{
							Name:       name,
							Tenant:     tenantName,
							Finalizers: finalizers,
						}.Build(),
						Spec: privatev1.ProjectSpec_builder{Title: name}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			})
			return created.GetObject()
		}

		assignCommitted := func(id, name string, results ...dnsTokenDrawResult) string {
			var token string
			committed(func(ctx context.Context) {
				draw, _ := scriptedDraw(results...)
				var err error
				token, err = ensureProjectDNSToken(ctx, projects, id, tenantName, name, draw)
				Expect(err).ToNot(HaveOccurred())
			})
			return token
		}

		projectToken := func(id string) (string, bool) {
			tx := beginTx()
			response, err := projects.Get().SetId(id).Do(tx.ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(tx.end()).To(Succeed())
			status := response.GetObject().GetStatus()
			return status.GetDnsToken(), status.HasDnsToken()
		}

		registryRows := func(token string) int {
			tx := beginTx()
			var count int
			if token == "" {
				Expect(tx.tx.QueryRow(tx.ctx,
					`select count(*) from issued_project_dns_tokens`).Scan(&count)).To(Succeed())
			} else {
				Expect(tx.tx.QueryRow(tx.ctx,
					`select count(*) from issued_project_dns_tokens where token = $1`,
					token).Scan(&count)).To(Succeed())
			}
			Expect(tx.end()).To(Succeed())
			return count
		}

		// holdAssignment assigns a token in a dedicated transaction that stays
		// open, so a second caller can be observed blocking on it.
		holdAssignment := func(id, name string, results ...dnsTokenDrawResult) (*dnsTokenCaller, string) {
			holder := &dnsTokenCaller{tx: beginTx()}
			draw, _ := scriptedDraw(results...)
			token, err := ensureProjectDNSToken(holder.tx.ctx, projects, id, tenantName, name, draw)
			Expect(err).ToNot(HaveOccurred())
			Expect(holder.tx.tx.QueryRow(holder.tx.ctx,
				`select pg_backend_pid()`).Scan(&holder.pid)).To(Succeed())
			return holder, token
		}

		// raceCaller starts a second assignment for the same DAO in a bounded
		// goroutine and returns its open transaction, PID, result channel and
		// completion channel.
		raceCaller := func(id, name string, draw func() (string, error)) *dnsTokenCaller {
			racer := &dnsTokenCaller{
				tx:      beginTx(),
				results: make(chan dnsTokenOutcome, 1),
				done:    make(chan struct{}),
			}
			Expect(racer.tx.tx.QueryRow(racer.tx.ctx,
				`select pg_backend_pid()`).Scan(&racer.pid)).To(Succeed())
			raceCtx, cancel := context.WithTimeout(racer.tx.ctx, 2*time.Minute)
			go func() {
				defer close(racer.done)
				token, err := ensureProjectDNSToken(raceCtx, projects, id, tenantName, name, draw)
				racer.results <- dnsTokenOutcome{token, err}
			}()
			// Cancel before ending so a worker still blocked on a lock exits
			// without waiting for the holder. Join the worker through its
			// completion channel rather than its result, then end its
			// transaction: the worker, not a consumed result, decides when
			// the transaction is idle. The cleanup end reports an error
			// first, rolling back whatever the failed spec left open.
			DeferCleanup(func() {
				cancel()
				<-racer.done
				Expect(racer.tx.cleanup()).To(Succeed())
			})
			return racer
		}

		// awaitBlocking waits until the blocker's transaction is really
		// blocking the blocked one, instead of guessing from timing. The
		// query gets a context with its own deadline — Gomega forwards the
		// context unchanged and its WithTimeout timer cannot interrupt a
		// blocked callback — so a stalled reply is cancelled after a
		// minute instead of blocking the spec cleanup.
		awaitBlocking := func(blocker, blocked int) {
			pollCtx, cancel := context.WithTimeout(ctx, time.Minute)
			DeferCleanup(cancel)
			Eventually(func(pollCtx context.Context) bool {
				var is bool
				Expect(testPool.QueryRow(pollCtx,
					`select $1 = any(pg_blocking_pids($2))`, blocker, blocked).
					Scan(&is)).To(Succeed())
				return is
			}).WithContext(pollCtx).WithTimeout(time.Minute).WithPolling(50 * time.Millisecond).Should(BeTrue())
		}

		neverDraw := func() (string, error) {
			return "", errors.New("draw must not be called")
		}

		BeforeEach(func() {
			var err error
			projects, err = dao.NewGenericDAO[*privatev1.Project]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		It("Serializes concurrent first uses of the same project", func() {
			seedTenant()
			project := createCommittedProject("root", nil)

			var holder, racer *dnsTokenCaller

			holder, tokenA := holdAssignment(project.GetId(), "root",
				dnsTokenDrawResult{token: "aaaaa"})
			Expect(tokenA).To(Equal("aaaaa"))

			racer = raceCaller(project.GetId(), "root", neverDraw)
			awaitBlocking(holder.pid, racer.pid)

			// The first caller commits; the second reuses its token without
			// drawing:
			Expect(holder.tx.end()).To(Succeed())

			outcome := <-racer.results
			Expect(outcome.err).ToNot(HaveOccurred())
			Expect(outcome.token).To(Equal("aaaaa"))
			Expect(racer.tx.end()).To(Succeed())

			// Exactly one token and one reservation were stored:
			token, present := projectToken(project.GetId())
			Expect(present).To(BeTrue())
			Expect(token).To(Equal("aaaaa"))
			Expect(registryRows("aaaaa")).To(Equal(1))
			Expect(registryRows("")).To(Equal(1))
		})

		It("Releases the reservation when the assigning caller rolls back", func() {
			seedTenant()
			project := createCommittedProject("root", nil)

			var holder, racer *dnsTokenCaller

			holder, tokenA := holdAssignment(project.GetId(), "root",
				dnsTokenDrawResult{token: "aaaaa"})
			Expect(tokenA).To(Equal("aaaaa"))

			drawB, callsB := scriptedDraw(dnsTokenDrawResult{token: "bbbbb"})
			racer = raceCaller(project.GetId(), "root", drawB)
			awaitBlocking(holder.pid, racer.pid)

			// The first caller fails and rolls back its whole assignment:
			var failure = errors.New("caller failure")
			holder.tx.tx.ReportError(&failure)
			Expect(holder.tx.end()).To(Succeed())

			// The second caller draws its own token and commits it:
			outcome := <-racer.results
			Expect(outcome.err).ToNot(HaveOccurred())
			Expect(outcome.token).To(Equal("bbbbb"))
			Expect(*callsB).To(Equal(1))
			Expect(racer.tx.end()).To(Succeed())

			// The rolled-back candidate was never reserved:
			token, present := projectToken(project.GetId())
			Expect(present).To(BeTrue())
			Expect(token).To(Equal("bbbbb"))
			Expect(registryRows("aaaaa")).To(BeZero())
			Expect(registryRows("bbbbb")).To(Equal(1))
			Expect(registryRows("")).To(Equal(1))
		})

		It("Resolves a registry collision between projects with a fresh draw", func() {
			seedTenant()
			projectOne := createCommittedProject("one", nil)
			projectTwo := createCommittedProject("two", nil)

			var holder, racer *dnsTokenCaller

			holder, tokenA := holdAssignment(projectOne.GetId(), "one",
				dnsTokenDrawResult{token: "aaaaa"})
			Expect(tokenA).To(Equal("aaaaa"))

			// The second project wants the same first candidate:
			drawB, callsB := scriptedDraw(
				dnsTokenDrawResult{token: "aaaaa"},
				dnsTokenDrawResult{token: "bbbbb"},
			)
			racer = raceCaller(projectTwo.GetId(), "two", drawB)

			// Its insert waits for the winner's uncommitted registry row:
			awaitBlocking(holder.pid, racer.pid)

			// The winner commits and keeps its candidate:
			Expect(holder.tx.end()).To(Succeed())

			// The loser retries with a fresh value in the same transaction:
			outcome := <-racer.results
			Expect(outcome.err).ToNot(HaveOccurred())
			Expect(outcome.token).To(Equal("bbbbb"))
			Expect(*callsB).To(Equal(2))
			Expect(racer.tx.end()).To(Succeed())

			// Both projects hold distinct reserved tokens:
			token, present := projectToken(projectOne.GetId())
			Expect(present).To(BeTrue())
			Expect(token).To(Equal("aaaaa"))
			token, present = projectToken(projectTwo.GetId())
			Expect(present).To(BeTrue())
			Expect(token).To(Equal("bbbbb"))
			Expect(registryRows("aaaaa")).To(Equal(1))
			Expect(registryRows("bbbbb")).To(Equal(1))
		})

		It("Retires the token permanently across deletion, pruning and recreation", func() {
			seedTenant()
			server := newServer()
			project := createCommittedProject("root", []string{"example.com/hold"})
			id := project.GetId()
			Expect(assignCommitted(id, "root", dnsTokenDrawResult{token: "abcde"})).
				To(Equal("abcde"))

			// A fresh DAO and server against the same database re-read the
			// token without drawing:
			freshProjects, err := dao.NewGenericDAO[*privatev1.Project]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			var token string
			committed(func(ctx context.Context) {
				var err error
				token, err = ensureProjectDNSToken(ctx, freshProjects, id, tenantName, "root", neverDraw)
				Expect(err).ToNot(HaveOccurred())
			})
			Expect(token).To(Equal("abcde"))

			// Deletion through the normal lifecycle is held by the finalizer
			// until the fresh-version update removes it:
			committed(func(ctx context.Context) {
				_, err := server.Delete(ctx, privatev1.ProjectsDeleteRequest_builder{Id: id}.Build())
				Expect(err).ToNot(HaveOccurred())
			})
			committed(func(ctx context.Context) {
				got, err := server.Get(ctx, privatev1.ProjectsGetRequest_builder{Id: id}.Build())
				Expect(err).ToNot(HaveOccurred())
				_, err = server.Update(ctx, privatev1.ProjectsUpdateRequest_builder{
					Object: privatev1.Project_builder{
						Id: id,
						Metadata: privatev1.Metadata_builder{
							Name:    "root",
							Tenant:  tenantName,
							Version: got.GetObject().GetMetadata().GetVersion(),
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.finalizers"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			})
			committed(func(ctx context.Context) {
				_, err := server.Get(ctx, privatev1.ProjectsGetRequest_builder{Id: id}.Build())
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
			})

			// The retired token stays reserved:
			Expect(registryRows("abcde")).To(Equal(1))

			// Pruning the archived history cannot free it:
			tag, err := testPool.Exec(context.Background(),
				`delete from archived_projects where id = $1`, id)
			Expect(err).ToNot(HaveOccurred())
			Expect(tag.RowsAffected()).To(Equal(int64(1)))
			Expect(registryRows("abcde")).To(Equal(1))

			// A recreated project with the same path is a different project:
			recreated := createCommittedProject("root", nil)
			Expect(recreated.GetId()).ToNot(Equal(id))

			// The old identifier cannot address the new project:
			tx := beginTx()
			draw, calls := scriptedDraw(dnsTokenDrawResult{token: "zzzzz"})
			_, err = ensureProjectDNSToken(tx.ctx, projects, id, tenantName, "root", draw)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
			Expect(*calls).To(BeZero())
			Expect(tx.end()).To(Succeed())
		})

		It("Races the recreation while the retired token stays reserved", func() {
			seedTenant()

			// An unrelated live project keeps its token:
			unrelated := createCommittedProject("other", nil)
			Expect(assignCommitted(unrelated.GetId(), "other",
				dnsTokenDrawResult{token: "zzzzz"})).To(Equal("zzzzz"))

			// The original project and its token are retired:
			original := createCommittedProject("root", nil)
			assignCommitted(original.GetId(), "root", dnsTokenDrawResult{token: "abcde"})
			committed(func(ctx context.Context) {
				_, err := newServer().Delete(ctx,
					privatev1.ProjectsDeleteRequest_builder{Id: original.GetId()}.Build())
				Expect(err).ToNot(HaveOccurred())
			})
			pruneTag, err := testPool.Exec(context.Background(),
				`delete from archived_projects where id = $1`, original.GetId())
			Expect(err).ToNot(HaveOccurred())
			Expect(pruneTag.RowsAffected()).To(Equal(int64(1)))

			// The same path is recreated with a new identity:
			recreated := createCommittedProject("root", nil)

			var holder, racer *dnsTokenCaller

			// The first draw collides with the retired token, so a fresh one
			// is reserved:
			holder, tokenA := holdAssignment(recreated.GetId(), "root",
				dnsTokenDrawResult{token: "abcde"},
				dnsTokenDrawResult{token: "ccccc"})
			Expect(tokenA).To(Equal("ccccc"))

			racer = raceCaller(recreated.GetId(), "root", neverDraw)
			awaitBlocking(holder.pid, racer.pid)

			Expect(holder.tx.end()).To(Succeed())

			// The second caller reuses the fresh value:
			outcome := <-racer.results
			Expect(outcome.err).ToNot(HaveOccurred())
			Expect(outcome.token).To(Equal("ccccc"))
			Expect(racer.tx.end()).To(Succeed())

			// The retired token stays reserved, the fresh one is stored, and
			// the unrelated project is unchanged:
			Expect(registryRows("abcde")).To(Equal(1))
			Expect(registryRows("ccccc")).To(Equal(1))
			token, present := projectToken(recreated.GetId())
			Expect(present).To(BeTrue())
			Expect(token).To(Equal("ccccc"))
			otherToken, present := projectToken(unrelated.GetId())
			Expect(present).To(BeTrue())
			Expect(otherToken).To(Equal("zzzzz"))
		})
	})
})
