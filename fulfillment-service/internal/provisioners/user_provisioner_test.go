/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package provisioners

import (
	"context"
	"fmt"
	"log/slog"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func TestUserProvisioner(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "User Provisioner Suite")
}

var (
	ctx         context.Context
	ctrl        *gomock.Controller
	logger      *slog.Logger
	usersServer *MockUsersServer
	mockTx      *database.MockTx
	prov        *UserProvisioner
)

// usersServerAdapter satisfies privatev1.UsersServer's unexported
// mustEmbedUnimplementedUsersServer method, which mockgen's reflect mode
// can't generate for a type outside the proto package. Only the methods
// UserProvisioner actually calls are forwarded to the mock; the rest fall
// back to UnimplementedUsersServer's stubs.
type usersServerAdapter struct {
	privatev1.UnimplementedUsersServer
	mock *MockUsersServer
}

func (a usersServerAdapter) Create(ctx context.Context,
	req *privatev1.UsersCreateRequest) (*privatev1.UsersCreateResponse, error) {
	return a.mock.Create(ctx, req)
}

// existenceRow is a pgx.Row that scans a single boolean column, for mocking the
// tenant-scoped user existence query.
type existenceRow struct {
	exists bool
	err    error
}

func (r existenceRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != 1 {
		return fmt.Errorf("expected one scan destination, got %d", len(dest))
	}
	target, ok := dest[0].(*bool)
	if !ok {
		return fmt.Errorf("unsupported scan destination %T", dest[0])
	}
	*target = r.exists
	return nil
}

var _ pgx.Row = existenceRow{}

var _ = BeforeSuite(func() {
	var err error

	// Create the mock controller:
	ctrl = gomock.NewController(GinkgoT())
	DeferCleanup(ctrl.Finish)

	// Create logger:
	logger, err = logging.NewLogger().
		SetLevel(slog.LevelDebug.String()).
		SetWriter(GinkgoWriter).
		Build()
	Expect(err).ToNot(HaveOccurred())
})

var _ = BeforeEach(func() {
	var err error

	// Create a context with a mock transaction:
	mockTx = database.NewMockTx(ctrl)
	mockTx.EXPECT().ReportError(gomock.Any()).AnyTimes()
	mockTx.EXPECT().Savepoint(gomock.Any(), gomock.Any()).DoAndReturn(
		func(ctx context.Context, fn func(context.Context) error) error {
			return fn(ctx)
		},
	).AnyTimes()
	ctx = database.TxIntoContext(context.Background(), mockTx)

	// Create mock users server:
	usersServer = NewMockUsersServer(ctrl)

	// Create provisioner:
	prov, err = NewUserProvisioner().
		SetLogger(logger).
		SetUsersServer(usersServerAdapter{mock: usersServer}).
		Build()
	Expect(err).ToNot(HaveOccurred())
})

var _ = Describe("UserProvisioner", func() {

	Describe("Builder validation", func() {
		It("Requires users server", func() {
			_, err := NewUserProvisioner().
				SetLogger(logger).
				Build()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("users server is mandatory"))
		})

		It("Builds successfully with all required parameters", func() {
			p, err := NewUserProvisioner().
				SetLogger(logger).
				SetUsersServer(usersServerAdapter{mock: usersServer}).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(p).ToNot(BeNil())
		})
	})

	Describe("Provision", func() {
		It("Creates a new user with all fields populated", func() {
			claims := jwt.MapClaims{
				"email": "alice@example.com",
			}

			// Mock the existence check to report no existing users
			mockTx.EXPECT().QueryRow(gomock.Any(), gomock.Any(), auth.SystemTenant, "alice").
				Return(existenceRow{})

			// Mock Create to succeed
			var capturedRequest *privatev1.UsersCreateRequest
			usersServer.EXPECT().
				Create(gomock.Any(), gomock.Any()).
				DoAndReturn(func(_ context.Context, req *privatev1.UsersCreateRequest) (*privatev1.UsersCreateResponse, error) {
					capturedRequest = req
					return &privatev1.UsersCreateResponse{Object: req.GetObject()}, nil
				})

			err := prov.Provision(ctx, "alice", auth.SystemTenant, claims)
			Expect(err).ToNot(HaveOccurred())

			// Verify the created user had correct fields:
			Expect(capturedRequest).ToNot(BeNil())
			user := capturedRequest.GetObject()
			Expect(user.GetMetadata().GetName()).To(Equal("alice"))
			Expect(user.GetMetadata().GetTenant()).To(Equal(auth.SystemTenant))
			Expect(user.GetSpec().GetUsername()).To(Equal("alice"))
			Expect(user.GetSpec().GetEmail()).To(Equal("alice@example.com"))
			Expect(user.GetSpec().GetEnabled()).To(BeTrue())
		})

		It("Creates a user with minimal claims", func() {
			claims := jwt.MapClaims{}

			// Mock the existence check to report no existing users
			mockTx.EXPECT().QueryRow(gomock.Any(), gomock.Any(), auth.SystemTenant, "bob").
				Return(existenceRow{})

			// Mock Create to succeed
			var capturedRequest *privatev1.UsersCreateRequest
			usersServer.EXPECT().
				Create(gomock.Any(), gomock.Any()).
				DoAndReturn(func(_ context.Context, req *privatev1.UsersCreateRequest) (*privatev1.UsersCreateResponse, error) {
					capturedRequest = req
					return &privatev1.UsersCreateResponse{Object: req.GetObject()}, nil
				})

			err := prov.Provision(ctx, "bob", auth.SystemTenant, claims)
			Expect(err).ToNot(HaveOccurred())

			// Verify the created user had correct fields:
			Expect(capturedRequest).ToNot(BeNil())
			user := capturedRequest.GetObject()
			Expect(user.GetMetadata().GetName()).To(Equal("bob"))
			Expect(user.GetMetadata().GetTenant()).To(Equal(auth.SystemTenant))
			Expect(user.GetSpec().GetUsername()).To(Equal("bob"))
			Expect(user.GetSpec().GetEmail()).To(Equal(""))
			Expect(user.GetSpec().GetEnabled()).To(BeTrue())
		})

		It("Does not create duplicate user if user already exists", func() {
			claims := jwt.MapClaims{
				"email": "eve@example.com",
			}

			// Mock the existence check to report an existing user
			mockTx.EXPECT().QueryRow(gomock.Any(), gomock.Any(), auth.SystemTenant, "eve").
				Return(existenceRow{exists: true})

			// Create should not be called since user already exists
			err := prov.Provision(ctx, "eve", auth.SystemTenant, claims)
			Expect(err).ToNot(HaveOccurred())
		})

		It("Handles email claim as non-string gracefully", func() {
			claims := jwt.MapClaims{
				"email": 12345, // Number instead of string
			}

			// Mock the existence check to report no existing users
			mockTx.EXPECT().QueryRow(gomock.Any(), gomock.Any(), auth.SystemTenant, "harry").
				Return(existenceRow{})

			// Mock Create to succeed
			var capturedRequest *privatev1.UsersCreateRequest
			usersServer.EXPECT().
				Create(gomock.Any(), gomock.Any()).
				DoAndReturn(func(_ context.Context, req *privatev1.UsersCreateRequest) (*privatev1.UsersCreateResponse, error) {
					capturedRequest = req
					return &privatev1.UsersCreateResponse{Object: req.GetObject()}, nil
				})

			err := prov.Provision(ctx, "harry", auth.SystemTenant, claims)
			Expect(err).ToNot(HaveOccurred())

			// Verify email defaults to empty string for non-string
			Expect(capturedRequest).ToNot(BeNil())
			user := capturedRequest.GetObject()
			Expect(user.GetSpec().GetEmail()).To(Equal(""))
		})

		DescribeTable("Handles create conflicts",
			func(createErr error, wantCode codes.Code) {
				mockTx.EXPECT().QueryRow(gomock.Any(), gomock.Any(), auth.SystemTenant, "concurrent").
					Return(existenceRow{})
				usersServer.EXPECT().Create(gomock.Any(), gomock.Any()).Return(nil, createErr)
				if wantCode == codes.AlreadyExists {
					mockTx.EXPECT().QueryRow(gomock.Any(), gomock.Any(), auth.SystemTenant, "concurrent").
						Return(existenceRow{})
				}

				err := prov.Provision(ctx, "concurrent", auth.SystemTenant, jwt.MapClaims{})
				Expect(status.Code(err)).To(Equal(wantCode))
			},
			Entry("accepts a concurrent create of the same username", &auth.UsernameAlreadyExistsError{}, codes.OK),
			Entry("propagates an untyped conflict",
				status.Error(codes.AlreadyExists, (&auth.UsernameAlreadyExistsError{}).Error()), codes.AlreadyExists),
		)

		It("Sanitizes username for DNS-1123 compliance in metadata.name", func() {
			claims := jwt.MapClaims{
				"email": "service@example.com",
			}

			// Mock the existence check to report no existing users
			mockTx.EXPECT().QueryRow(gomock.Any(), gomock.Any(), auth.SystemTenant, "service_account").
				Return(existenceRow{})

			// Mock Create to succeed
			var capturedRequest *privatev1.UsersCreateRequest
			usersServer.EXPECT().
				Create(gomock.Any(), gomock.Any()).
				DoAndReturn(func(_ context.Context, req *privatev1.UsersCreateRequest) (*privatev1.UsersCreateResponse, error) {
					capturedRequest = req
					return &privatev1.UsersCreateResponse{Object: req.GetObject()}, nil
				})

			err := prov.Provision(ctx, "service_account", auth.SystemTenant, claims)
			Expect(err).ToNot(HaveOccurred())

			// Verify metadata.name has underscores replaced with hyphens
			Expect(capturedRequest).ToNot(BeNil())
			user := capturedRequest.GetObject()
			Expect(user.GetMetadata().GetName()).To(Equal("service-account"))
			// But spec.username preserves the original
			Expect(user.GetSpec().GetUsername()).To(Equal("service_account"))
		})

		It("Converts uppercase to lowercase in metadata.name", func() {
			claims := jwt.MapClaims{}

			mockTx.EXPECT().QueryRow(gomock.Any(), gomock.Any(), auth.SystemTenant, "John.Doe").
				Return(existenceRow{})

			var capturedRequest *privatev1.UsersCreateRequest
			usersServer.EXPECT().
				Create(gomock.Any(), gomock.Any()).
				DoAndReturn(func(_ context.Context, req *privatev1.UsersCreateRequest) (*privatev1.UsersCreateResponse, error) {
					capturedRequest = req
					return &privatev1.UsersCreateResponse{Object: req.GetObject()}, nil
				})

			err := prov.Provision(ctx, "John.Doe", auth.SystemTenant, claims)
			Expect(err).ToNot(HaveOccurred())

			user := capturedRequest.GetObject()
			Expect(user.GetMetadata().GetName()).To(Equal("john-doe"))
			Expect(user.GetSpec().GetUsername()).To(Equal("John.Doe"))
		})

		It("Removes leading and trailing hyphens from metadata.name", func() {
			claims := jwt.MapClaims{}

			mockTx.EXPECT().QueryRow(gomock.Any(), gomock.Any(), auth.SystemTenant, "_user@domain_").
				Return(existenceRow{})

			var capturedRequest *privatev1.UsersCreateRequest
			usersServer.EXPECT().
				Create(gomock.Any(), gomock.Any()).
				DoAndReturn(func(_ context.Context, req *privatev1.UsersCreateRequest) (*privatev1.UsersCreateResponse, error) {
					capturedRequest = req
					return &privatev1.UsersCreateResponse{Object: req.GetObject()}, nil
				})

			err := prov.Provision(ctx, "_user@domain_", auth.SystemTenant, claims)
			Expect(err).ToNot(HaveOccurred())

			user := capturedRequest.GetObject()
			Expect(user.GetMetadata().GetName()).To(Equal("user-domain"))
			Expect(user.GetSpec().GetUsername()).To(Equal("_user@domain_"))
		})

		It("Leaves the realm identity for the User controller to resolve", func() {
			claims := jwt.MapClaims{
				"sub": "identity-123",
			}

			// Mock the existence check to report no existing users
			mockTx.EXPECT().QueryRow(gomock.Any(), gomock.Any(), auth.SystemTenant, "carol").
				Return(existenceRow{})

			// Mock Create to succeed
			var capturedRequest *privatev1.UsersCreateRequest
			usersServer.EXPECT().
				Create(gomock.Any(), gomock.Any()).
				DoAndReturn(func(_ context.Context, req *privatev1.UsersCreateRequest) (*privatev1.UsersCreateResponse, error) {
					capturedRequest = req
					return &privatev1.UsersCreateResponse{Object: req.GetObject()}, nil
				})

			err := prov.Provision(ctx, "carol", auth.SystemTenant, claims)
			Expect(err).ToNot(HaveOccurred())

			Expect(capturedRequest).ToNot(BeNil())
			Expect(capturedRequest.GetObject().GetStatus().GetKeycloakUserId()).To(BeEmpty())
		})

	})
})
