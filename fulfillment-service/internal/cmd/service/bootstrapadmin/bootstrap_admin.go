//
// Copyright (c) 2026 Red Hat Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//   http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//

package bootstrapadmin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/apimachinery/pkg/util/wait"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	"github.com/osac-project/osac/fulfillment-service/internal/network"
	"github.com/osac-project/osac/fulfillment-service/internal/oauth"
	"github.com/osac-project/osac/fulfillment-service/internal/trust"
	"github.com/osac-project/osac/fulfillment-service/internal/utils"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const bindingName = "bootstrap-cloud-provider-admin"

// Cmd provides the installer-only operation that seeds the bundled realm admin's binding.
func Cmd() *cobra.Command {
	return &cobra.Command{
		Use:    "bootstrap-admin",
		Short:  "Seed the bundled realm administrator's Fulfillment role binding",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE:   run,
	}
}

func run(cmd *cobra.Command, _ []string) error {
	ctx, cancel := context.WithTimeout(cmd.Context(), 3*time.Minute)
	defer cancel()
	logger := logging.LoggerFromContext(ctx)
	// Keycloak stores realm usernames in lowercase.
	username := strings.ToLower(os.Getenv("OSAC_BOOTSTRAP_ADMIN_USERNAME"))
	if strings.TrimSpace(username) == "" {
		return errors.New("OSAC_BOOTSTRAP_ADMIN_USERNAME must contain the bundled realm admin username")
	}
	issuer := os.Getenv("FULFILLMENT_ISSUER_URL")
	clientID := os.Getenv("FULFILLMENT_CLIENT_ID")
	secretFile := os.Getenv("FULFILLMENT_CLIENT_SECRET_FILE")
	caFile := os.Getenv("FULFILLMENT_CA_FILE")
	address := os.Getenv("FULFILLMENT_GRPC_ADDRESS")
	if !strings.HasPrefix(issuer, "https://") || clientID == "" || secretFile == "" || caFile == "" || address == "" {
		return errors.New("missing Fulfillment HTTPS issuer, client credentials, CA file, or gRPC address")
	}
	caPool, err := trust.NewCertPool().SetLogger(logger).AddFiles(caFile).Build()
	if err != nil {
		return fmt.Errorf("load Fulfillment CA bundle: %w", err)
	}
	store, err := auth.NewMemoryTokenStore().SetLogger(logger).Build()
	if err != nil {
		return fmt.Errorf("create Fulfillment token store: %w", err)
	}
	tokenSource, err := oauth.NewTokenSource().
		SetLogger(logger).
		SetStore(store).
		SetCaPool(caPool).
		SetIssuer(issuer).
		SetFlow(oauth.CredentialsFlow).
		SetClientId(clientID).
		SetClientSecretFile(secretFile).
		Build()
	if err != nil {
		return fmt.Errorf("configure Fulfillment authentication: %w", err)
	}
	conn, err := network.NewGrpcClient().
		SetLogger(logger).
		SetAddress(address).
		SetCaPool(caPool).
		SetTokenSource(tokenSource).
		Build()
	if err != nil {
		return fmt.Errorf("configure Fulfillment gRPC client: %w", err)
	}
	defer conn.Close()

	err = bootstrap(ctx, privatev1.NewUsersClient(conn), privatev1.NewRoleBindingsClient(conn), username, 2*time.Second)
	if err != nil {
		return err
	}
	logger.InfoContext(ctx, "Cloud provider administrator binding is present in Fulfillment")
	return nil
}

func bootstrap(
	ctx context.Context,
	users privatev1.UsersClient,
	bindings privatev1.RoleBindingsClient,
	username string,
	pollInterval time.Duration,
) error {
	user, err := ensureUser(ctx, users, username)
	if err != nil {
		return err
	}
	// A binding reconciled before the User has a Keycloak ID enters a terminal Failed state.
	if user.GetStatus().GetKeycloakUserId() == "" {
		err = wait.PollUntilContextCancel(ctx, pollInterval, true, func(ctx context.Context) (bool, error) {
			response, err := users.Get(ctx, privatev1.UsersGetRequest_builder{Id: user.GetId()}.Build())
			if err != nil {
				return false, err
			}
			current := response.GetObject()
			if current.GetMetadata().HasDeletionTimestamp() || current.GetMetadata().GetTenant() != auth.SystemTenant ||
				current.GetSpec().GetUsername() != username {
				return false, errors.New("system User changed while waiting for its Keycloak ID")
			}
			return current.GetStatus().GetKeycloakUserId() != "", nil
		})
		if err != nil {
			return fmt.Errorf("wait for the system User's Keycloak ID: %w", err)
		}
	}
	return ensureBinding(ctx, bindings, user.GetId())
}

func ensureUser(ctx context.Context, users privatev1.UsersClient, username string) (*privatev1.User, error) {
	filter := fmt.Sprintf("this.metadata.tenant == %q && this.metadata.deletion_timestamp == null && this.spec.username == %q",
		auth.SystemTenant, username)
	limit := int32(2)
	find := func() (*privatev1.User, error) {
		response, err := users.List(ctx, privatev1.UsersListRequest_builder{Filter: &filter, Limit: &limit}.Build())
		if err != nil {
			return nil, fmt.Errorf("find the bootstrap User in the system tenant: %w", err)
		}
		items := response.GetItems()
		if len(items) > 1 {
			return nil, errors.New("multiple active system Users match the bundled realm admin username")
		}
		if len(items) == 1 {
			return items[0], nil
		}
		return nil, nil
	}
	user, err := find()
	if err != nil || user != nil {
		return user, err
	}

	name := utils.SanitizeDNS1123Name(username, 63, nil)
	if name == "" {
		name = "bootstrap-admin"
	}
	response, err := users.Create(ctx, privatev1.UsersCreateRequest_builder{
		Object: privatev1.User_builder{
			Metadata: privatev1.Metadata_builder{Name: name, Tenant: auth.SystemTenant}.Build(),
			Spec:     privatev1.UserSpec_builder{Username: username, Enabled: true}.Build(),
		}.Build(),
	}.Build())
	if status.Code(err) == codes.AlreadyExists {
		user, err = find()
		if err == nil && user == nil {
			err = errors.New("bootstrap User resource name is already in use by a different user")
		}
		return user, err
	}
	if err != nil {
		return nil, fmt.Errorf("create the bootstrap User in the system tenant: %w", err)
	}
	return response.GetObject(), nil
}

func ensureBinding(ctx context.Context, bindings privatev1.RoleBindingsClient, userID string) error {
	filter := fmt.Sprintf("this.metadata.name == %q", bindingName)
	find := func() (bool, error) {
		response, err := bindings.List(ctx, privatev1.RoleBindingsListRequest_builder{Filter: &filter}.Build())
		if err != nil {
			return false, fmt.Errorf("find the bootstrap RoleBinding: %w", err)
		}
		items := response.GetItems()
		if len(items) == 0 {
			return false, nil
		}
		binding := items[0]
		spec := binding.GetSpec()
		role := spec.GetRole()
		users := spec.GetUsers()
		if len(items) != 1 || binding.GetMetadata().GetTenant() != auth.SystemTenant ||
			binding.GetMetadata().HasDeletionTimestamp() || role.GetName() != auth.CloudProviderAdminRole ||
			role.GetTenant() != auth.SharedTenant || len(users) != 1 || users[0].GetId() != userID ||
			len(spec.GetServiceAccounts()) != 0 {
			return false, errors.New("existing bootstrap RoleBinding does not match the expected system User and role")
		}
		return true, nil
	}
	found, err := find()
	if err != nil || found {
		return err
	}

	_, err = bindings.Create(ctx, privatev1.RoleBindingsCreateRequest_builder{
		Object: privatev1.RoleBinding_builder{
			Metadata: privatev1.Metadata_builder{Name: bindingName, Tenant: auth.SystemTenant}.Build(),
			Spec: privatev1.RoleBindingSpec_builder{
				Role: privatev1.RoleReference_builder{
					Name: auth.CloudProviderAdminRole, Tenant: auth.SharedTenant,
				}.Build(),
				Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: userID}.Build()},
			}.Build(),
		}.Build(),
	}.Build())
	if status.Code(err) == codes.AlreadyExists {
		found, err = find()
		if err == nil && !found {
			err = errors.New("bootstrap RoleBinding already exists but could not be verified")
		}
	}
	if err != nil {
		return fmt.Errorf("create the bootstrap RoleBinding: %w", err)
	}
	return nil
}
