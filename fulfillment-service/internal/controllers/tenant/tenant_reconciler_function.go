/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

//go:generate mockgen -destination=projects_client_mock.go -package=tenant github.com/osac-project/osac/proto/gen/osac/private/v1 ProjectsClient
//go:generate mockgen -destination=users_client_mock.go -package=tenant github.com/osac-project/osac/proto/gen/osac/private/v1 UsersClient
//go:generate mockgen -destination=network_classes_client_mock.go -package=tenant github.com/osac-project/osac/proto/gen/osac/private/v1 NetworkClassesClient
//go:generate mockgen -destination=virtual_networks_client_mock.go -package=tenant github.com/osac-project/osac/proto/gen/osac/private/v1 VirtualNetworksClient
//go:generate mockgen -destination=subnets_client_mock.go -package=tenant github.com/osac-project/osac/proto/gen/osac/private/v1 SubnetsClient
//go:generate mockgen -destination=security_groups_client_mock.go -package=tenant github.com/osac-project/osac/proto/gen/osac/private/v1 SecurityGroupsClient
//go:generate mockgen -destination=external_ips_client_mock.go -package=tenant github.com/osac-project/osac/proto/gen/osac/private/v1 ExternalIPsClient
//go:generate mockgen -destination=nat_gateways_client_mock.go -package=tenant github.com/osac-project/osac/proto/gen/osac/private/v1 NATGatewaysClient
//go:generate mockgen -destination=quota_limits_client_mock.go -package=tenant github.com/osac-project/osac/proto/gen/osac/private/v1 QuotaLimitsClient
//go:generate mockgen -destination=quota_thresholds_client_mock.go -package=tenant github.com/osac-project/osac/proto/gen/osac/private/v1 QuotaThresholdsClient
//go:generate mockgen -destination=quota_limit_requests_client_mock.go -package=tenant github.com/osac-project/osac/proto/gen/osac/private/v1 QuotaLimitRequestsClient

package tenant

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/defaultnetworking"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	"github.com/osac-project/osac/fulfillment-service/internal/idp"
	"github.com/osac-project/osac/fulfillment-service/internal/masks"
	"github.com/osac-project/osac/fulfillment-service/internal/password"
	"github.com/osac-project/osac/fulfillment-service/internal/vault"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// FunctionBuilder contains the data needed to build instances of the reconciler function.
type FunctionBuilder struct {
	provisioningEnabled  *bool
	hubCache             controllers.HubCache
	logger               *slog.Logger
	connection           *grpc.ClientConn
	idpManager           *idp.TenantManager
	vaultLifecycle       vault.LifecycleClient
	defaultNetwork       defaultnetworking.Manager
	systemProjectCreator privatev1.ProjectsClient
}

// NewFunction creates a builder that can be used to configure and create reconciler functions.
func NewFunction() *FunctionBuilder {
	return &FunctionBuilder{}
}

// SetLogger sets the logger that the reconciler will use to write log messages.
func (b *FunctionBuilder) SetLogger(value *slog.Logger) *FunctionBuilder {
	b.logger = value
	return b
}

// SetConnection sets the gRPC connection that the reconciler will use to communicate with the API server.
func (b *FunctionBuilder) SetConnection(value *grpc.ClientConn) *FunctionBuilder {
	b.connection = value
	return b
}

// SetSystemProjectCreator sets the Projects client used to ensure the tenant's system Project.
func (b *FunctionBuilder) SetSystemProjectCreator(client privatev1.ProjectsClient) *FunctionBuilder {
	b.systemProjectCreator = client
	return b
}

// SetIdpManager sets the IDP manager that the reconciler will use to manage tenants in the identity provider.
func (b *FunctionBuilder) SetIdpManager(value *idp.TenantManager) *FunctionBuilder {
	b.idpManager = value
	return b
}

// SetVaultLifecycle sets the vault lifecycle client that the reconciler will use to manage tenant namespaces
// in the secret store.
func (b *FunctionBuilder) SetVaultLifecycle(value vault.LifecycleClient) *FunctionBuilder {
	b.vaultLifecycle = value
	return b
}

// SetHubCache sets the connections used to observe tenant infrastructure.
func (b *FunctionBuilder) SetHubCache(value controllers.HubCache) *FunctionBuilder {
	b.hubCache = value
	return b
}

// SetProvisioningEnabled sets the value of global.networking.provisioningEnabled. With provider networking disabled
// the default ExternalIP and NATGateway are not required. The default is true.
func (b *FunctionBuilder) SetProvisioningEnabled(value bool) *FunctionBuilder {
	b.provisioningEnabled = &value
	return b
}

// SetDefaultNetworking sets the controller-owned manager for tenant default
// networking. This is optional for focused controller tests and reserved
// tenants, but is configured by the production controller process.
func (b *FunctionBuilder) SetDefaultNetworking(value defaultnetworking.Manager) *FunctionBuilder {
	b.defaultNetwork = value
	return b
}

// Build uses the data stored in the builder to create and configure a new reconciler function.
func (b *FunctionBuilder) Build() (result *function, err error) {
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}
	if b.connection == nil {
		err = errors.New("connection is mandatory")
		return
	}
	if b.idpManager == nil {
		err = errors.New("IDP manager is mandatory")
		return
	}
	if b.vaultLifecycle == nil {
		err = errors.New("vault lifecycle client is mandatory")
		return
	}

	if b.hubCache == nil {
		err = errors.New("hub cache is mandatory")
		return
	}

	provisioningEnabled := true
	if b.provisioningEnabled != nil {
		provisioningEnabled = *b.provisioningEnabled
	}
	result = &function{
		provisioningEnabled:      provisioningEnabled,
		hubCache:                 b.hubCache,
		hubsClient:               privatev1.NewHubsClient(b.connection),
		logger:                   b.logger,
		tenantsClient:            privatev1.NewTenantsClient(b.connection),
		projectsClient:           privatev1.NewProjectsClient(b.connection),
		systemProjectCreator:     b.systemProjectCreator,
		usersClient:              privatev1.NewUsersClient(b.connection),
		roleBindingsClient:       privatev1.NewRoleBindingsClient(b.connection),
		networkClassesClient:     privatev1.NewNetworkClassesClient(b.connection),
		virtualNetworksClient:    privatev1.NewVirtualNetworksClient(b.connection),
		subnetsClient:            privatev1.NewSubnetsClient(b.connection),
		securityGroupsClient:     privatev1.NewSecurityGroupsClient(b.connection),
		externalIPsClient:        privatev1.NewExternalIPsClient(b.connection),
		natGatewaysClient:        privatev1.NewNATGatewaysClient(b.connection),
		quotaLimitsClient:        privatev1.NewQuotaLimitsClient(b.connection),
		quotaThresholdsClient:    privatev1.NewQuotaThresholdsClient(b.connection),
		quotaLimitRequestsClient: privatev1.NewQuotaLimitRequestsClient(b.connection),
		secretsClient:            privatev1.NewSecretsClient(b.connection),
		idpManager:               b.idpManager,
		vaultLifecycle:           b.vaultLifecycle,
		defaultNetwork:           b.defaultNetwork,
		maskCalculator:           masks.NewCalculator().Build(),
	}
	return
}

// function is the implementation of the reconciler function.
type function struct {
	provisioningEnabled      bool
	hubCache                 controllers.HubCache
	hubsClient               privatev1.HubsClient
	logger                   *slog.Logger
	tenantsClient            privatev1.TenantsClient
	projectsClient           privatev1.ProjectsClient
	systemProjectCreator     privatev1.ProjectsClient
	usersClient              privatev1.UsersClient
	roleBindingsClient       privatev1.RoleBindingsClient
	networkClassesClient     privatev1.NetworkClassesClient
	virtualNetworksClient    privatev1.VirtualNetworksClient
	subnetsClient            privatev1.SubnetsClient
	securityGroupsClient     privatev1.SecurityGroupsClient
	externalIPsClient        privatev1.ExternalIPsClient
	natGatewaysClient        privatev1.NATGatewaysClient
	quotaLimitsClient        privatev1.QuotaLimitsClient
	quotaThresholdsClient    privatev1.QuotaThresholdsClient
	quotaLimitRequestsClient privatev1.QuotaLimitRequestsClient
	secretsClient            privatev1.SecretsClient
	defaultNetwork           defaultnetworking.Manager
	idpManager               *idp.TenantManager
	vaultLifecycle           vault.LifecycleClient
	maskCalculator           *masks.Calculator
}

// Run executes the reconciliation logic for the given tenant.
func (r *function) Run(ctx context.Context, tenant *privatev1.Tenant) error {
	oldTenant := proto.Clone(tenant).(*privatev1.Tenant)

	task := &task{
		r:      r,
		tenant: tenant,
	}

	var reconcileErr error
	if task.addFinalizer() {
		// Persist both barriers before doing any external work.
	} else if tenant.HasMetadata() && tenant.GetMetadata().HasDeletionTimestamp() {
		if err := task.delete(ctx); err != nil {
			// While the default networking resources are deleted, persist the Deleting condition. Also persist
			// when the attempt recorded why deletion is blocked, so the reason is visible to administrators
			// instead of only DELETING=Yes while the state still reads SYNCED.
			if !errors.Is(err, defaultnetworking.ErrResourcesDeleting) && !task.deletionStatusChanged {
				return err
			}
			reconcileErr = err
		}
	} else {
		reconcileErr = task.update(ctx)
		tenant = task.tenant
	}

	updateMask := r.maskCalculator.Calculate(oldTenant, tenant)
	if len(updateMask.GetPaths()) == 0 {
		return reconcileErr
	}
	_, updateErr := r.tenantsClient.Update(ctx, privatev1.TenantsUpdateRequest_builder{
		Object:     tenant,
		UpdateMask: updateMask,
		Lock:       true,
	}.Build())
	return errors.Join(reconcileErr, updateErr)
}

// task contains the data needed to reconcile a single tenant.
type task struct {
	r                      *function
	tenant                 *privatev1.Tenant
	defaultNetworkDefaults *privatev1.NetworkDefaults
	defaultNetworkErr      error
	deletionStatusChanged  bool
}

const defaultRetryTimeout = 60 * time.Second
const breakGlassBindingRetryTimeout = 2 * time.Second

var (
	errBreakGlassBindingNotReady = errors.New("break-glass RoleBinding is not ready")
	errBreakGlassBindingFailed   = errors.New("break-glass RoleBinding reconciliation failed")
)

// update performs the reconciliation logic for creating or updating a tenant,
// then refreshes infrastructure conditions independently of lifecycle errors.
func (t *task) update(ctx context.Context) error {
	oldTenant := proto.Clone(t.tenant).(*privatev1.Tenant)
	reconcileErr := t.updateLifecycle(ctx)
	if reconcileErr != nil {
		modifiedTenant := t.tenant
		// Roll back partial mutations, retaining the status and Secret reference needed to retry.
		t.tenant = oldTenant
		if controllers.IsRequeueable(reconcileErr) {
			restoreRetryState(t.tenant, modifiedTenant)
		}
	}
	if t.r != nil && t.r.hubsClient != nil && t.r.hubCache != nil {
		t.checkInfrastructureConditions(ctx)
	} else {
		t.projectStorageOnboardingCondition(nil, true)
	}
	return reconcileErr
}

func restoreRetryState(initial, modified *privatev1.Tenant) {
	// Restore the status if it was modified during the reconciliation attempt.
	if modified.HasStatus() {
		initial.SetStatus(proto.Clone(modified.GetStatus()).(*privatev1.TenantStatus))
	}
	modifiedRef := modified.GetSpec().GetBreakGlassCredentialsSecret()
	initialRef := initial.GetSpec().GetBreakGlassCredentialsSecret()
	if proto.Equal(modifiedRef, initialRef) {
		return
	}
	// Remove the credentials if it was removed during the reconciliation attempt.
	if modifiedRef == nil {
		if !initial.HasSpec() {
			return
		}
		initial.GetSpec().ClearBreakGlassCredentialsSecret()
		return
	}
	// Set the credentials if it was set during the reconciliation attempt.
	if !initial.HasSpec() {
		initial.SetSpec(&privatev1.TenantSpec{})
	}
	initial.GetSpec().SetBreakGlassCredentialsSecret(proto.Clone(
		modifiedRef).(*privatev1.SecretLocalReference))
}

// updateLifecycle performs the normal tenant lifecycle reconciliation.
func (t *task) updateLifecycle(ctx context.Context) error {
	t.setDefaults()
	t.setConditionDefaults()

	if err := t.validateTenant(); err != nil {
		return err
	}

	state := t.tenant.GetStatus().GetState()

	// Skip reconciliation only for terminal failure state.
	// This prevents infinite retry loops when IDP operations fail.
	if state == privatev1.TenantState_TENANT_STATE_FAILED {
		return nil
	}

	// For synced tenants, update IDP, ensure vault namespace, and check default networking readiness.
	if state == privatev1.TenantState_TENANT_STATE_SYNCED {
		// Backfill the system Project for tenants that were already synced before this feature was installed.
		if t.r.systemProjectCreator != nil && !t.isBuiltin() {
			if err := t.ensureSystemProject(ctx); err != nil {
				return controllers.RequeueAfter(err, defaultRetryTimeout)
			}
		}
		if err := t.updateIDP(ctx); err != nil {
			return err
		}
		if t.tenant.GetStatus().GetState() == privatev1.TenantState_TENANT_STATE_FAILED {
			return nil
		}
		if err := t.ensureVaultNamespace(ctx); err != nil {
			return err
		}
		if t.tenant.GetStatus().GetState() == privatev1.TenantState_TENANT_STATE_FAILED {
			return nil
		}
		if t.tenant.GetSpec().GetBreakGlassCredentialsSecret() != nil {
			_, err := t.validateBreakGlassSecret(ctx)
			if err != nil {
				return err
			}
		}
		if err := t.ensureDefaultNetworking(ctx); err != nil {
			return err
		}
		return t.checkDefaultNetworkingReadiness(ctx)
	}

	// Tenant is PENDING or UNSPECIFIED, perform initial sync to IDP
	return t.syncToIDP(ctx)
}

// syncToIDP synchronizes the tenant to the identity provider.
func (t *task) syncToIDP(ctx context.Context) error {
	var breakGlassPassword string
	if t.tenant.GetStatus().GetIdpTenantName() == "" {
		t.tenant.GetStatus().SetState(privatev1.TenantState_TENANT_STATE_PENDING)

		tenantName := t.tenant.GetMetadata().GetName()
		if err := t.ensureVaultNamespace(ctx); err != nil {
			return err
		}
		if t.r.vaultLifecycle != nil && !t.isConditionTrue(privatev1.TenantConditionType_TENANT_CONDITION_TYPE_VAULT_READY) {
			return controllers.RequeueAfter(errors.New("vault is not ready"), defaultRetryTimeout)
		}
		var err error
		if tenantName != auth.SharedTenant {
			breakGlassPassword, err = t.ensureBreakGlassSecret(ctx)
			if err != nil {
				t.r.logger.ErrorContext(ctx, "Failed to create break-glass credentials secret",
					slog.String("tenant_id", t.tenant.GetId()),
					slog.Any("error", err),
				)
				t.tenant.GetStatus().SetState(privatev1.TenantState_TENANT_STATE_PENDING)
				return controllers.RequeueAfter(err, defaultRetryTimeout)
			}
		}
		config := &idp.TenantConfig{
			Name:                    tenantName,
			Enabled:                 new(tenantName != auth.SharedTenant),
			CreateBreakGlassAccount: tenantName != auth.SharedTenant,
			Domains:                 t.tenant.GetSpec().GetDomains(),
			BreakGlassPassword:      breakGlassPassword,
		}

		credentials, err := t.r.idpManager.CreateTenant(ctx, config)
		if err != nil {
			t.tenant.GetStatus().SetState(privatev1.TenantState_TENANT_STATE_PENDING)
			t.tenant.GetStatus().SetMessage(fmt.Sprintf("Tenant creation in IDP failed: %v", err))
			return controllers.RequeueAfter(err, defaultRetryTimeout)
		}

		// Record the IdP identity after the tenant and break-glass account exist.
		t.tenant.GetStatus().SetIdpTenantName(config.Name)
		if credentials != nil {
			t.tenant.GetStatus().SetBreakGlassUserId(credentials.UserID)
		}
	}
	if t.r.systemProjectCreator != nil && !t.isBuiltin() {
		if err := t.ensureSystemProject(ctx); err != nil {
			t.tenant.GetStatus().SetState(privatev1.TenantState_TENANT_STATE_PENDING)
			t.tenant.GetStatus().SetMessage("System project provisioning pending")
			return controllers.RequeueAfter(err, defaultRetryTimeout)
		}
	}

	if userID := t.tenant.GetStatus().GetBreakGlassUserId(); userID != "" {
		if err := t.ensureBreakGlassBinding(ctx, userID); err != nil {
			t.tenant.GetStatus().SetMessage("Waiting for the break-glass RoleBinding")
			if errors.Is(err, errBreakGlassBindingFailed) {
				t.tenant.GetStatus().SetMessage("Break-glass RoleBinding reconciliation failed")
			}
			if errors.Is(err, errBreakGlassBindingNotReady) {
				return controllers.RequeueAtInterval(err, breakGlassBindingRetryTimeout)
			}
			return controllers.RequeueAfter(err, defaultRetryTimeout)
		}
	}

	t.tenant.GetStatus().SetState(privatev1.TenantState_TENANT_STATE_SYNCED)
	t.tenant.GetStatus().ClearMessage()

	t.r.logger.DebugContext(ctx, "Tenant synced to IDP",
		slog.String("tenant_id", t.tenant.GetId()),
		slog.String("tenant_name", t.tenant.GetMetadata().GetName()),
	)

	return nil
}

func (t *task) ensureSystemProject(ctx context.Context) error {
	_, err := t.r.systemProjectCreator.Create(ctx, privatev1.ProjectsCreateRequest_builder{
		Object: privatev1.Project_builder{
			Metadata: privatev1.Metadata_builder{
				Name: auth.SystemProjectName, Tenant: t.tenant.GetMetadata().GetName(),
			}.Build(),
			Spec: privatev1.ProjectSpec_builder{Title: "System"}.Build(),
		}.Build(),
	}.Build())
	if err != nil {
		return fmt.Errorf("provision tenant system project: %w", err)
	}
	return nil
}

const tenantIDPManagerRole = "tenant-idp-manager"
const breakGlassResourceName = "osac-break-glass"

func (t *task) ensureBreakGlassBinding(ctx context.Context, keycloakID string) error {
	tenant := t.tenant.GetMetadata().GetName()
	username := idp.BreakGlassUsername(tenant)
	// RoleBinding names are globally unique and limited to 63 characters.
	digest := sha256.Sum256([]byte(t.tenant.GetId()))
	bindingName := fmt.Sprintf("%s-%x", breakGlassResourceName, digest[:16])
	const liveRecordFilter = "this.metadata.tenant == %q && this.metadata.name == %q && this.metadata.deletion_timestamp == null"
	created, err := t.r.usersClient.Create(ctx, privatev1.UsersCreateRequest_builder{
		Object: privatev1.User_builder{
			Metadata: privatev1.Metadata_builder{Name: breakGlassResourceName, Tenant: tenant}.Build(),
			Spec: privatev1.UserSpec_builder{
				Username: username, Email: idp.BreakGlassEmail(tenant), Enabled: true,
			}.Build(),
			Status: privatev1.UserStatus_builder{KeycloakUserId: keycloakID}.Build(),
		}.Build(),
	}.Build())
	user := created.GetObject()
	if grpcstatus.Code(err) == grpccodes.AlreadyExists {
		filter := fmt.Sprintf(liveRecordFilter, tenant, breakGlassResourceName)
		response, listErr := t.r.usersClient.List(ctx, privatev1.UsersListRequest_builder{Filter: &filter}.Build())
		if listErr != nil {
			return fmt.Errorf("find existing break-glass User: %w", listErr)
		}
		if len(response.GetItems()) != 1 {
			return errors.New("expected one live break-glass User")
		}
		user, err = response.GetItems()[0], nil
	}
	if err != nil {
		return fmt.Errorf("create break-glass User: %w", err)
	}
	if user.GetId() == "" || user.GetMetadata().GetTenant() != tenant || user.GetSpec().GetUsername() != username ||
		!user.GetSpec().GetEnabled() || user.GetStatus().GetKeycloakUserId() != keycloakID {
		return errors.New("break-glass User does not match the expected tenant and Keycloak identity")
	}
	roleName := tenantIDPManagerRole
	if tenant == auth.SystemTenant {
		roleName = auth.CloudProviderIDPManagerRole
	}

	createdBinding, err := t.r.roleBindingsClient.Create(ctx, privatev1.RoleBindingsCreateRequest_builder{
		Object: privatev1.RoleBinding_builder{
			Metadata: privatev1.Metadata_builder{Name: bindingName, Tenant: tenant}.Build(),
			Spec: privatev1.RoleBindingSpec_builder{
				Role:  privatev1.RoleReference_builder{Name: roleName, Tenant: auth.SharedTenant}.Build(),
				Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: user.GetId()}.Build()},
			}.Build(),
		}.Build(),
	}.Build())
	binding := createdBinding.GetObject()
	if grpcstatus.Code(err) == grpccodes.AlreadyExists {
		filter := fmt.Sprintf(liveRecordFilter, tenant, bindingName)
		bindings, listErr := t.r.roleBindingsClient.List(ctx, privatev1.RoleBindingsListRequest_builder{Filter: &filter}.Build())
		if listErr != nil {
			return fmt.Errorf("find existing break-glass RoleBinding: %w", listErr)
		}
		if len(bindings.GetItems()) == 1 {
			binding = bindings.GetItems()[0]
			spec := binding.GetSpec()
			role := spec.GetRole()
			if binding.GetMetadata().GetTenant() == tenant && role.GetName() == roleName &&
				role.GetTenant() == auth.SharedTenant && len(spec.GetUsers()) == 1 &&
				spec.GetUsers()[0].GetId() == user.GetId() && len(spec.GetServiceAccounts()) == 0 {
				err = nil
			}
		}
	}
	if err != nil {
		return fmt.Errorf("create break-glass RoleBinding: %w", err)
	}
	if binding.GetStatus().GetState() == privatev1.RoleBindingState_ROLE_BINDING_STATE_FAILED {
		return errBreakGlassBindingFailed
	}
	syncedUsers := binding.GetStatus().GetUsers()
	if binding.GetStatus().GetState() != privatev1.RoleBindingState_ROLE_BINDING_STATE_READY ||
		len(syncedUsers) != 1 || syncedUsers[0].GetId() != user.GetId() {
		return errBreakGlassBindingNotReady
	}
	return nil
}

const breakGlassSecretName = "break-glass-credentials"

func (t *task) ensureBreakGlassSecret(ctx context.Context) (string, error) {
	if t.r.secretsClient == nil {
		return "", fmt.Errorf("secrets client is required to ensure break-glass credentials")
	}
	tenantName := t.tenant.GetMetadata().GetName()

	if t.tenant.GetSpec().GetBreakGlassCredentialsSecret() != nil {
		storedPassword, err := t.getBreakGlassSecretPassword(ctx)
		if err == nil {
			return storedPassword, nil
		}
		if grpcstatus.Code(err) == grpccodes.NotFound &&
			t.tenant.GetStatus().GetIdpTenantName() == "" {
			t.clearBreakGlassSecretRef()
		} else {
			return "", err
		}
	}
	breakGlassPassword, err := password.Generate()
	if err != nil {
		return "", fmt.Errorf("failed to generate break-glass password: %w", err)
	}
	if err := t.createBreakGlassSecret(ctx, breakGlassPassword); err != nil {
		if grpcstatus.Code(err) == grpccodes.AlreadyExists {
			return t.adoptExistingBreakGlassSecret(ctx, tenantName)
		}
		return "", fmt.Errorf("failed to store break-glass credentials secret: %w", err)
	}
	return breakGlassPassword, nil
}

func (t *task) getBreakGlassSecretPassword(ctx context.Context) (string, error) {
	ref := t.tenant.GetSpec().GetBreakGlassCredentialsSecret()
	if ref == nil || ref.GetId() == "" {
		return "", errors.New("break_glass_credentials_secret must have an id")
	}
	response, err := t.r.secretsClient.Get(ctx, privatev1.SecretsGetRequest_builder{Id: ref.GetId()}.Build())
	if err != nil {
		return "", err
	}
	if response.GetObject() == nil {
		return "", errors.New("break-glass credentials secret not found")
	}
	if response.GetObject().GetMetadata().GetTenant() != t.tenant.GetMetadata().GetName() {
		return "", errors.New("break-glass credentials secret is not owned by the tenant")
	}
	if response.GetObject().GetType() != privatev1.SecretType_SECRET_TYPE_BREAKGLASS_CREDENTIAL {
		return "", errors.New("break-glass credentials secret is not a break-glass credentials secret")
	}
	data := response.GetObject().GetData()
	if len(data["username"]) == 0 || len(data["password"]) == 0 {
		return "", errors.New("break-glass credentials secret is missing username or password")
	}
	expectedUsername := idp.BreakGlassUsername(t.tenant.GetMetadata().GetName())
	if string(data["username"]) != expectedUsername {
		return "", fmt.Errorf("break-glass credentials secret username must be %q", expectedUsername)
	}
	storedPassword := string(data["password"])
	return storedPassword, nil
}

func (t *task) validateBreakGlassSecret(ctx context.Context) (string, error) {
	if t.r.secretsClient == nil {
		return "", fmt.Errorf("secrets client is required to validate break-glass credentials")
	}
	password, err := t.getBreakGlassSecretPassword(ctx)
	if err != nil {
		return "", err
	}
	return password, nil
}

func (t *task) createBreakGlassSecret(ctx context.Context, password string) error {
	tenantName := t.tenant.GetMetadata().GetName()
	if password == "" {
		return errors.New("cannot create break-glass credentials secret without a password")
	}
	response, err := t.r.secretsClient.Create(ctx, privatev1.SecretsCreateRequest_builder{
		Object: privatev1.Secret_builder{
			Metadata: privatev1.Metadata_builder{
				Name:   breakGlassSecretName,
				Tenant: tenantName,
			}.Build(),
			Type: privatev1.SecretType_SECRET_TYPE_BREAKGLASS_CREDENTIAL,
			Data: map[string][]byte{
				"username": []byte(idp.BreakGlassUsername(tenantName)),
				"password": []byte(password),
			},
		}.Build(),
	}.Build())
	if err != nil {
		return err
	}
	created := response.GetObject()
	t.setBreakGlassSecretRef(created.GetId(), created.GetMetadata().GetName())
	return nil
}

func (t *task) adoptExistingBreakGlassSecret(ctx context.Context, tenantName string) (string, error) {
	filter := fmt.Sprintf(
		"this.metadata.name == %s && this.metadata.tenant == %s",
		strconv.Quote(breakGlassSecretName), strconv.Quote(tenantName),
	)
	listResp, err := t.r.secretsClient.List(ctx, privatev1.SecretsListRequest_builder{
		Filter: new(filter),
		Limit:  new(int32(1)),
	}.Build())
	if err != nil {
		return "", fmt.Errorf("failed to look up existing break-glass credentials secret: %w", err)
	}
	items := listResp.GetItems()
	if len(items) == 0 {
		return "", fmt.Errorf("break-glass credentials secret already exists but could not be found")
	}
	existing := items[0]
	t.setBreakGlassSecretRef(existing.GetId(), existing.GetMetadata().GetName())
	return t.validateBreakGlassSecret(ctx)
}

func (t *task) setBreakGlassSecretRef(id, name string) {
	ref := &privatev1.SecretLocalReference{}
	ref.SetId(id)
	ref.SetName(name)
	if !t.tenant.HasSpec() {
		t.tenant.SetSpec(&privatev1.TenantSpec{})
	}
	t.tenant.GetSpec().SetBreakGlassCredentialsSecret(ref)
}

// updateIDP updates the tenant in the identity provider with the current spec values.
func (t *task) updateIDP(ctx context.Context) error {
	tenantName := t.tenant.GetStatus().GetIdpTenantName()
	if tenantName == "" {
		t.tenant.GetStatus().SetState(privatev1.TenantState_TENANT_STATE_FAILED)
		t.tenant.GetStatus().SetMessage("Tenant name is empty")
		t.r.logger.ErrorContext(
			ctx,
			"Tenant name is empty",
			slog.String("tenant", t.tenant.GetMetadata().GetName()),
		)
		return nil
	}
	domains := t.tenant.GetSpec().GetDomains()
	err := t.r.idpManager.UpdateTenant(ctx, tenantName, domains)
	if err != nil {
		t.r.logger.ErrorContext(ctx, "Failed to update tenant domains in IDP",
			slog.String("tenant_id", t.tenant.GetId()),
			slog.Any("error", err),
		)
		return err
	}
	return nil
}

// setDefaults sets default values for the tenant.
func (t *task) setDefaults() {
	if !t.tenant.HasStatus() {
		t.tenant.SetStatus(&privatev1.TenantStatus{})
	}
	if t.tenant.GetStatus().GetState() == privatev1.TenantState_TENANT_STATE_UNSPECIFIED {
		t.tenant.GetStatus().SetState(privatev1.TenantState_TENANT_STATE_PENDING)
	}
}

// validateTenant verifies that the tenant has a tenant assigned.
func (t *task) validateTenant() error {
	if !t.tenant.HasMetadata() || t.tenant.GetMetadata().GetTenant() == "" {
		return errors.New("Tenant must have a metadata.tenant assigned") //nolint:staticcheck // ST1005: Tenant is an API resource name
	}
	return nil
}

// addFinalizer prepares both cleanup barriers.
// Returns true if the finalizers changed and must be saved immediately.
func (t *task) addFinalizer() bool {
	return finalizers.PrepareTenant(t.tenant)
}

// removeFinalizer removes the controller finalizer from the tenant.
func (t *task) removeFinalizer() {
	if !t.tenant.HasMetadata() {
		return
	}
	list := t.tenant.GetMetadata().GetFinalizers()
	if slices.Contains(list, finalizers.TenantLifecycle) {
		list = slices.DeleteFunc(list, func(item string) bool {
			return item == finalizers.TenantLifecycle
		})
		t.tenant.GetMetadata().SetFinalizers(list)
	}
}

// isBuiltin returns true if the tenant is a builtin tenant like "shared" and "system".
func (t *task) isBuiltin() bool {
	name := t.tenant.GetMetadata().GetName()
	return name == auth.SharedTenant || name == auth.SystemTenant
}

// delete performs the deletion cleanup for a tenant.
func (t *task) delete(ctx context.Context) error {
	if !slices.Contains(t.tenant.GetMetadata().GetFinalizers(), finalizers.TenantLifecycle) {
		return nil
	}

	// Remove the break-glass secret first so its project FK does not block
	// administrators from deleting the default project. Clear the spec ref
	// afterwards so the follow-up Tenants/Update (finalizer removal) is not
	// rejected by SecretLocalReference lookup of a secret that no longer exists.
	if err := t.deleteBreakGlassSecret(ctx); err != nil {
		return err
	}
	t.clearBreakGlassSecretRef()

	// Default networking is tenant-owned. Remove it before projects so their
	// deletion is not blocked by resources in the tenant's default project.
	if t.r.defaultNetwork != nil {
		if err := t.r.defaultNetwork.Delete(ctx, t.tenant.GetMetadata().GetName()); err != nil {
			wrapped := fmt.Errorf("failed to delete default networking: %w", err)
			if errors.Is(err, defaultnetworking.ErrResourcesDeleting) {
				t.updateCondition(privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY,
					privatev1.ConditionStatus_CONDITION_STATUS_FALSE, "Deleting",
					"Deleting the default networking resources: "+strings.Join(t.remainingDefaults(ctx), ", "))
				return controllers.RequeueAtInterval(wrapped, defaultRetryTimeout)
			}
			return wrapped
		}
	}

	// Revoke projected roles while their Keycloak identities are still available.
	if t.r.roleBindingsClient != nil {
		pending, err := t.deleteTenantRoleBindings(ctx)
		if err != nil {
			return err
		}
		if pending {
			return controllers.RequeueAtInterval(errors.New("tenant RoleBindings are still pending deletion"), defaultRetryTimeout)
		}
	}

	// Users are tenant-owned and reference their project, including the root
	// project. Remove them before requesting project deletion so they cannot
	// block the project foreign key.
	pendingUsers, err := t.deleteTenantUsers(ctx)
	if err != nil {
		return err
	}
	if pendingUsers {
		return controllers.RequeueAtInterval(
			errors.New("tenant users are still pending deletion"),
			defaultRetryTimeout,
		)
	}

	// Quota rows are tenant-owned and reference the tenant and its projects,
	// including the root project, with foreign keys. Remove them before
	// requesting project deletion so they cannot block project archival or the
	// final removal of the tenant row.
	pendingQuota, err := t.deleteTenantQuota(ctx)
	if err != nil {
		return err
	}
	if pendingQuota {
		return controllers.RequeueAtInterval(
			errors.New("tenant quota rows are still pending deletion"),
			defaultRetryTimeout,
		)
	}

	// Delete every project in the tenant. Project controllers enforce child-first
	// archival, while this reconciler signals deleting projects again on each
	// retry so parents continue after their children have been archived.
	pendingProjects, err := t.deleteTenantProjects(ctx)
	if err != nil {
		return err
	}
	if pendingProjects {
		return controllers.RequeueAtInterval(
			errors.New("tenant projects are still pending deletion"),
			defaultRetryTimeout,
		)
	}

	// Keep the tenant and its IDP organization until all projects are archived.
	remaining, err := t.countRemainingProjects(ctx)
	if err != nil {
		return fmt.Errorf("failed to query remaining projects: %w", err)
	}
	if remaining > 0 {
		t.r.logger.InfoContext(ctx, "Waiting for projects to be deleted before tenant can be removed",
			slog.String("tenant_id", t.tenant.GetId()),
			slog.Int("remaining_projects", int(remaining)),
		)
		return controllers.RequeueAtInterval(
			fmt.Errorf("tenant still has %d project(s) pending deletion", remaining),
			defaultRetryTimeout,
		)
	}
	t.clearProjectsPendingMessage()

	if err := t.deleteVaultNamespace(ctx); err != nil {
		return err
	}

	// Always attempt IdP cleanup. CreateTenant may have succeeded even when
	// status never reached SYNCED (for example persist failed, or the tenant
	// was deleted mid-sync before idp_tenant_name was saved).
	tenantName := t.tenant.GetStatus().GetIdpTenantName()
	if tenantName == "" {
		tenantName = t.tenant.GetMetadata().GetName()
	}
	if tenantName != "" {
		if err := t.r.idpManager.DeleteTenant(ctx, tenantName); err != nil {
			return fmt.Errorf("failed to delete IDP tenant: %w", err)
		}
		t.r.logger.DebugContext(ctx, "Deleted tenant from IDP",
			slog.String("tenant_id", t.tenant.GetId()),
			slog.String("idp_name", tenantName),
		)
	}

	t.removeFinalizer()
	return nil
}

// deleteBreakGlassSecret removes the persisted break-glass credentials secret so
// it cannot block project or tenant deletion via foreign keys.
func (t *task) deleteBreakGlassSecret(ctx context.Context) error {
	if t.r.secretsClient == nil {
		return nil
	}
	ids, err := t.breakGlassSecretIDs(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := t.r.secretsClient.Delete(ctx, privatev1.SecretsDeleteRequest_builder{
			Id: id,
		}.Build()); err != nil {
			if grpcstatus.Code(err) == grpccodes.NotFound {
				continue
			}
			return fmt.Errorf("failed to delete break-glass credentials secret: %w", err)
		}
	}
	return nil
}

func (t *task) clearBreakGlassSecretRef() {
	if t.tenant.HasSpec() {
		t.tenant.GetSpec().ClearBreakGlassCredentialsSecret()
	}
}

func (t *task) breakGlassSecretIDs(ctx context.Context) ([]string, error) {
	if id := t.tenant.GetSpec().GetBreakGlassCredentialsSecret().GetId(); id != "" {
		return []string{id}, nil
	}
	tenantName := t.tenant.GetMetadata().GetName()
	if tenantName == "" {
		return nil, nil
	}
	filter := fmt.Sprintf(
		"this.metadata.name == %s && this.metadata.tenant == %s",
		strconv.Quote(breakGlassSecretName), strconv.Quote(tenantName),
	)
	listResp, err := t.r.secretsClient.List(ctx, privatev1.SecretsListRequest_builder{
		Filter: new(filter),
	}.Build())
	if err != nil {
		return nil, fmt.Errorf("failed to look up break-glass credentials secret: %w", err)
	}
	items := listResp.GetItems()
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.GetId())
	}
	return ids, nil
}

// countRemainingProjects returns the number of project rows that still belong
// to this tenant, including projects whose deletion is still in progress. The
// tenant reconciler must retain the IdP organization until those projects are
// archived because their controllers may still need it to remove project groups.
func (t *task) countRemainingProjects(ctx context.Context) (int32, error) {
	listFilter := fmt.Sprintf("this.metadata.tenant == %q", t.tenant.GetMetadata().GetName())
	listResp, err := t.r.projectsClient.List(ctx, privatev1.ProjectsListRequest_builder{
		Filter: new(listFilter),
		Limit:  new(int32(0)),
	}.Build())
	if err != nil {
		return 0, err
	}
	return listResp.GetTotal(), nil
}

func (t *task) deleteTenantRoleBindings(ctx context.Context) (bool, error) {
	filter := fmt.Sprintf("this.metadata.tenant == %q", t.tenant.GetMetadata().GetName())
	client := t.r.roleBindingsClient
	return controllers.CascadeDeleteAll(ctx, controllers.CascadeDeleteAllOptions[*privatev1.RoleBinding]{
		Filter: filter,
		List: func(ctx context.Context, filter string, limit, offset int32) ([]*privatev1.RoleBinding, int32, error) {
			page, err := client.List(ctx, privatev1.RoleBindingsListRequest_builder{
				Filter: &filter, Limit: &limit, Offset: &offset,
			}.Build())
			return page.GetItems(), page.GetTotal(), err
		},
		Delete: func(ctx context.Context, id string) error {
			_, err := client.Delete(ctx, privatev1.RoleBindingsDeleteRequest_builder{Id: id}.Build())
			return err
		},
		Signal: func(ctx context.Context, id string) error {
			_, err := client.Signal(ctx, privatev1.RoleBindingsSignalRequest_builder{Id: id}.Build())
			return err
		},
	})
}

// deleteTenantUsers requests deletion of every user in the tenant. Users are
// paginated because tenants may have many users; existing deletion requests are
// signaled again on retries so their finalizers can make progress.
func (t *task) deleteTenantUsers(ctx context.Context) (bool, error) {
	if t.r.usersClient == nil {
		return false, nil
	}

	tenantName := t.tenant.GetMetadata().GetName()
	filter := fmt.Sprintf("this.metadata.tenant == %q", tenantName)
	limit := int32(100)
	var (
		offset int32
		users  []*privatev1.User
		total  *int32
	)
	for {
		listResp, err := t.r.usersClient.List(ctx, privatev1.UsersListRequest_builder{
			Filter: &filter,
			Limit:  &limit,
			Offset: &offset,
		}.Build())
		if err != nil {
			return false, fmt.Errorf("failed to list users for tenant deletion: %w", err)
		}
		if listResp == nil || listResp.GetSize() < 0 ||
			int64(listResp.GetSize()) != int64(len(listResp.GetItems())) ||
			listResp.GetTotal() < 0 {
			return false, errors.New("user listing returned an invalid page")
		}
		pageTotal := listResp.GetTotal()
		if total == nil {
			total = &pageTotal
		} else if *total != pageTotal {
			return false, errors.New("user listing total changed during tenant deletion")
		}
		users = append(users, listResp.GetItems()...)
		if int64(len(users)) > int64(*total) {
			return false, errors.New("user listing returned more items than its total")
		}
		if int64(len(users)) == int64(*total) {
			break
		}
		if listResp.GetSize() == 0 {
			return false, errors.New("user listing returned an incomplete page")
		}
		offset += listResp.GetSize()
	}

	return controllers.CascadeDeleteItems(ctx, controllers.CascadeDeleteItemsOptions[*privatev1.User]{
		Items: users,
		Delete: func(ctx context.Context, id string) error {
			_, err := t.r.usersClient.Delete(ctx, privatev1.UsersDeleteRequest_builder{Id: id}.Build())
			return err
		},
		Signal: func(ctx context.Context, id string) error {
			_, err := t.r.usersClient.Signal(ctx, privatev1.UsersSignalRequest_builder{Id: id}.Build())
			return err
		},
	})
}

// deleteTenantQuota lists and deletes the tenant's quota limits, thresholds and limit requests,
// reading every page before deleting so a tenant with more rows than one page drains in a single
// pass. The quota outbox is cleared by the tenants server when the deletion is accepted, because
// it has no API.
func (t *task) deleteTenantQuota(ctx context.Context) (bool, error) {
	tenantName := t.tenant.GetMetadata().GetName()
	filter := fmt.Sprintf("this.metadata.tenant == %q", tenantName)
	pending := false

	if t.r.quotaLimitsClient != nil {
		deleted, err := controllers.CascadeDeleteAll(ctx, controllers.CascadeDeleteAllOptions[*privatev1.QuotaLimit]{
			Filter: filter,
			List: func(ctx context.Context, filter string, limit, offset int32) ([]*privatev1.QuotaLimit, int32, error) {
				response, err := t.r.quotaLimitsClient.List(ctx, privatev1.QuotaLimitsListRequest_builder{
					Filter: &filter, Limit: &limit, Offset: &offset,
				}.Build())
				if err != nil {
					return nil, 0, fmt.Errorf("failed to list quota limits for tenant deletion: %w", err)
				}
				return response.GetItems(), response.GetTotal(), nil
			},
			Delete: func(ctx context.Context, id string) error {
				_, err := t.r.quotaLimitsClient.Delete(ctx, privatev1.QuotaLimitsDeleteRequest_builder{Id: id}.Build())
				return err
			},
			Signal: func(ctx context.Context, id string) error {
				_, err := t.r.quotaLimitsClient.Signal(ctx, privatev1.QuotaLimitsSignalRequest_builder{Id: id}.Build())
				return err
			},
		})
		if err != nil {
			return false, err
		}
		pending = pending || deleted
	}

	if t.r.quotaThresholdsClient != nil {
		deleted, err := controllers.CascadeDeleteAll(ctx, controllers.CascadeDeleteAllOptions[*privatev1.QuotaThreshold]{
			Filter: filter,
			List: func(ctx context.Context, filter string, limit, offset int32) ([]*privatev1.QuotaThreshold, int32, error) {
				response, err := t.r.quotaThresholdsClient.List(ctx, privatev1.QuotaThresholdsListRequest_builder{
					Filter: &filter, Limit: &limit, Offset: &offset,
				}.Build())
				if err != nil {
					return nil, 0, fmt.Errorf("failed to list quota thresholds for tenant deletion: %w", err)
				}
				return response.GetItems(), response.GetTotal(), nil
			},
			Delete: func(ctx context.Context, id string) error {
				_, err := t.r.quotaThresholdsClient.Delete(ctx, privatev1.QuotaThresholdsDeleteRequest_builder{Id: id}.Build())
				return err
			},
			Signal: func(ctx context.Context, id string) error {
				_, err := t.r.quotaThresholdsClient.Signal(ctx, privatev1.QuotaThresholdsSignalRequest_builder{Id: id}.Build())
				return err
			},
		})
		if err != nil {
			return false, err
		}
		pending = pending || deleted
	}

	if t.r.quotaLimitRequestsClient != nil {
		deleted, err := controllers.CascadeDeleteAll(ctx, controllers.CascadeDeleteAllOptions[*privatev1.QuotaLimitRequest]{
			Filter: filter,
			List: func(ctx context.Context, filter string, limit, offset int32) ([]*privatev1.QuotaLimitRequest, int32, error) {
				response, err := t.r.quotaLimitRequestsClient.List(ctx, privatev1.QuotaLimitRequestsListRequest_builder{
					Filter: &filter, Limit: &limit, Offset: &offset,
				}.Build())
				if err != nil {
					return nil, 0, fmt.Errorf("failed to list quota limit requests for tenant deletion: %w", err)
				}
				return response.GetItems(), response.GetTotal(), nil
			},
			Delete: func(ctx context.Context, id string) error {
				_, err := t.r.quotaLimitRequestsClient.Delete(ctx, privatev1.QuotaLimitRequestsDeleteRequest_builder{Id: id}.Build())
				return err
			},
			Signal: func(ctx context.Context, id string) error {
				_, err := t.r.quotaLimitRequestsClient.Signal(ctx, privatev1.QuotaLimitRequestsSignalRequest_builder{Id: id}.Build())
				return err
			},
		})
		if err != nil {
			return false, err
		}
		pending = pending || deleted
	}

	return pending, nil
}

// deleteTenantProjects requests deletion of every project in the tenant. Existing
// deletion requests are signaled again so projects blocked on children or external
// references retry as the tenant deletion makes progress.
func (t *task) deleteTenantProjects(ctx context.Context) (bool, error) {
	tenantName := t.tenant.GetMetadata().GetName()
	filter := fmt.Sprintf("this.metadata.tenant == %q", tenantName)
	limit := int32(100)
	var (
		offset   int32
		projects []*privatev1.Project
		total    *int32
	)
	for {
		listResp, err := t.r.projectsClient.List(ctx, privatev1.ProjectsListRequest_builder{
			Filter: &filter,
			Limit:  &limit,
			Offset: &offset,
		}.Build())
		if err != nil {
			return false, fmt.Errorf("failed to list projects for tenant deletion: %w", err)
		}
		if listResp == nil || listResp.GetSize() < 0 ||
			int64(listResp.GetSize()) != int64(len(listResp.GetItems())) ||
			listResp.GetTotal() < 0 {
			return false, errors.New("project listing returned an invalid page")
		}
		pageTotal := listResp.GetTotal()
		if total == nil {
			total = &pageTotal
		} else if *total != pageTotal {
			return false, errors.New("project listing total changed during tenant deletion")
		}
		projects = append(projects, listResp.GetItems()...)
		if int64(len(projects)) > int64(*total) {
			return false, errors.New("project listing returned more items than its total")
		}
		if int64(len(projects)) == int64(*total) {
			break
		}
		if listResp.GetSize() == 0 {
			return false, errors.New("project listing returned an incomplete page")
		}
		offset += listResp.GetSize()
	}

	pending, err := controllers.CascadeDeleteItems(ctx, controllers.CascadeDeleteItemsOptions[*privatev1.Project]{
		Items: projects,
		Delete: func(ctx context.Context, id string) error {
			_, err := t.r.projectsClient.Delete(ctx, privatev1.ProjectsDeleteRequest_builder{Id: id}.Build())
			return err
		},
		Signal: func(ctx context.Context, id string) error {
			_, err := t.r.projectsClient.Signal(ctx, privatev1.ProjectsSignalRequest_builder{Id: id}.Build())
			return err
		},
	})
	if pending {
		t.setProjectsPendingMessage(projects)
	}
	return pending, err
}

const (
	projectsPendingText = " project(s) pending deletion"
	firstBlockerText    = "; first blocker: project '"
)

// clearProjectsPendingMessage removes the message setProjectsPendingMessage wrote once no project is left. The
// "project(s) pending deletion" suffix identifies the message: whatever precedes it, a stale blocker must not outlive
// the projects it describes, or it would point operators at the wrong step of the cascade.
func (t *task) clearProjectsPendingMessage() {
	status := t.tenant.GetStatus()
	summary, _, _ := strings.Cut(status.GetMessage(), firstBlockerText)
	if _, ok := strings.CutSuffix(summary, projectsPendingText); !ok {
		return
	}
	status.ClearMessage()
	t.deletionStatusChanged = true
}

// setProjectsPendingMessage records why tenant deletion is waiting on projects. A deletion failure takes precedence
// over ordinary progress, so a parent waiting for children doesn't hide a child's archival failure.
func (t *task) setProjectsPendingMessage(projects []*privatev1.Project) {
	message := strconv.Itoa(len(projects)) + projectsPendingText
	var blocker, blockingReason string
	for _, project := range projects {
		status := project.GetStatus()
		reason := strings.TrimSpace(status.GetMessage())
		if reason == "" {
			continue
		}
		state := status.GetState()
		failed := state == privatev1.ProjectState_PROJECT_STATE_DELETE_FAILED
		if failed || (blocker == "" && state == privatev1.ProjectState_PROJECT_STATE_DELETING) {
			blocker, blockingReason = projectDisplayName(project), reason
		}
		if failed {
			break
		}
	}
	if blockingReason != "" {
		message += firstBlockerText + blocker + "': " + blockingReason
	}
	if !t.tenant.HasStatus() {
		t.tenant.SetStatus(&privatev1.TenantStatus{})
	}
	if t.tenant.GetStatus().GetMessage() == message {
		return
	}
	t.tenant.GetStatus().SetMessage(message)
	t.deletionStatusChanged = true
}

// projectDisplayName returns the tenant qualified name of the project, falling back to its identifier for the root
// project, which has an empty name.
func projectDisplayName(project *privatev1.Project) string {
	name := project.GetMetadata().GetName()
	if name == "" {
		name = project.GetId()
	}
	if tenant := project.GetMetadata().GetTenant(); tenant != "" {
		return tenant + "/" + name
	}
	return name
}

var tenantConditionTypes = []privatev1.TenantConditionType{
	privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY,
	privatev1.TenantConditionType_TENANT_CONDITION_TYPE_VAULT_READY,
}

// setConditionDefaults ensures every known condition type has an entry in the tenant's conditions list.
func (t *task) setConditionDefaults() {
	for _, conditionType := range tenantConditionTypes {
		t.setConditionDefault(conditionType)
	}
}

func (t *task) setConditionDefault(conditionType privatev1.TenantConditionType) {
	for _, c := range t.tenant.GetStatus().GetConditions() {
		if c.GetType() == conditionType {
			return
		}
	}
	conditions := t.tenant.GetStatus().GetConditions()
	conditions = append(conditions, privatev1.TenantCondition_builder{
		Type:   conditionType,
		Status: privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
	}.Build())
	t.tenant.GetStatus().SetConditions(conditions)
}

func (t *task) updateCondition(conditionType privatev1.TenantConditionType, status privatev1.ConditionStatus,
	reason string, message string) {
	conditions := t.tenant.GetStatus().GetConditions()
	for i, c := range conditions {
		if c.GetType() == conditionType {
			transitionTime := c.GetLastTransitionTime()
			if c.GetStatus() != status {
				transitionTime = timestamppb.Now()
			}
			conditions[i] = privatev1.TenantCondition_builder{
				Type:               conditionType,
				Status:             status,
				Reason:             new(reason),
				Message:            new(message),
				LastTransitionTime: transitionTime,
			}.Build()
			t.tenant.GetStatus().SetConditions(conditions)
			return
		}
	}
	conditions = append(conditions, privatev1.TenantCondition_builder{
		Type:               conditionType,
		Status:             status,
		Reason:             new(reason),
		Message:            new(message),
		LastTransitionTime: timestamppb.Now(),
	}.Build())
	t.tenant.GetStatus().SetConditions(conditions)
}

func (t *task) isConditionTrue(conditionType privatev1.TenantConditionType) bool {
	for _, c := range t.tenant.GetStatus().GetConditions() {
		if c.GetType() == conditionType {
			return c.GetStatus() == privatev1.ConditionStatus_CONDITION_STATUS_TRUE
		}
	}
	return false
}

func (t *task) ensureVaultNamespace(ctx context.Context) error {
	condType := privatev1.TenantConditionType_TENANT_CONDITION_TYPE_VAULT_READY

	if t.r.vaultLifecycle == nil {
		return nil
	}

	tenantName := t.tenant.GetMetadata().GetName()
	err := t.r.vaultLifecycle.EnsureTenantNamespace(ctx, tenantName)
	if err != nil {
		code := grpcstatus.Code(vault.ToGrpcError(err))
		t.r.logger.ErrorContext(ctx, "Failed to provision vault namespace for tenant",
			slog.String("tenant_id", t.tenant.GetId()),
			slog.String("tenant_name", tenantName),
			slog.String("error_code", code.String()),
		)

		t.updateCondition(condType, privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
			"ProvisionFailed", "Failed to provision vault namespace ("+code.String()+")")
		return nil
	}

	t.updateCondition(condType, privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
		"NamespaceReady", "Vault namespace provisioned successfully")

	t.r.logger.DebugContext(ctx, "Vault namespace provisioned for tenant",
		slog.String("tenant_id", t.tenant.GetId()),
		slog.String("tenant_name", tenantName),
	)
	return nil
}

func (t *task) deleteVaultNamespace(ctx context.Context) error {
	if t.r.vaultLifecycle == nil {
		return nil
	}
	if t.isBuiltin() {
		return nil
	}

	tenantName := t.tenant.GetMetadata().GetName()
	err := t.r.vaultLifecycle.DeleteTenantNamespace(ctx, tenantName)
	if err != nil {
		t.r.logger.ErrorContext(ctx, "Failed to delete vault namespace for tenant",
			slog.String("tenant_id", t.tenant.GetId()),
			slog.String("tenant_name", tenantName),
			slog.Any("error", err),
		)
		return fmt.Errorf("failed to delete vault namespace: %w", err)
	}

	t.r.logger.DebugContext(ctx, "Vault namespace deleted for tenant",
		slog.String("tenant_id", t.tenant.GetId()),
		slog.String("tenant_name", tenantName),
	)
	return nil
}

const (
	defaultLabelFilter = "this.metadata.labels['osac.openshift.io/default'] == 'true'"
)

func (t *task) ensureDefaultNetworking(ctx context.Context) error {
	if t.r.defaultNetwork == nil {
		return nil
	}
	defaults, err := t.r.defaultNetwork.Ensure(ctx, t.tenant.GetMetadata().GetName())
	if errors.Is(err, defaultnetworking.ErrNoPoolCapacity) || errors.Is(err, defaultnetworking.ErrNoReadyPool) {
		// Reported by the DefaultNetworkingReady condition.
		t.defaultNetworkDefaults = defaults
		t.defaultNetworkErr = err
		return nil
	}
	if err != nil {
		return err
	}
	t.defaultNetworkDefaults = defaults
	return nil
}

// defaultPoolRetryInterval is how often a tenant waiting for a READY ExternalIPPool retries.
const defaultPoolRetryInterval = 30 * time.Second

// defaultResource is one of the tenant's default networking resources and its readiness.
type defaultResource struct {
	name   string
	ready  bool
	failed bool
}

// checkDefaultNetworkingReadiness sets the DefaultNetworkingReady condition: True once the default VirtualNetwork,
// Subnet and SecurityGroup are READY and, with provider networking enabled, the default ExternalIP is ALLOCATED and
// the default NATGateway READY.
func (t *task) checkDefaultNetworkingReadiness(ctx context.Context) error {
	tenantName := t.tenant.GetMetadata().GetName()
	condType := privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY

	if tenantName == auth.SystemTenant || tenantName == auth.SharedTenant {
		t.updateCondition(condType, privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
			"ReservedTenant", "Reserved tenants do not require default networking")
		return nil
	}
	if t.r.virtualNetworksClient == nil {
		return nil
	}

	networkClass, err := t.activeNetworkClass(ctx)
	if err != nil {
		return err
	}
	if networkClass == nil {
		t.setPending("no NetworkClass is configured")
		return nil
	}
	if networkClass.GetStatus().GetState() != privatev1.NetworkClassState_NETWORK_CLASS_STATE_READY {
		t.setPending(fmt.Sprintf("the NetworkClass is not READY (current state: %s)",
			networkClass.GetStatus().GetState()))
		return nil
	}
	if errors.Is(t.defaultNetworkErr, defaultnetworking.ErrNoPoolCapacity) {
		t.setFailed("no READY IPv4 ExternalIPPool has capacity")
		return nil
	}

	resources, err := t.listDefaultResources(ctx)
	if err != nil {
		return err
	}
	var pending, failed []string
	for _, resource := range resources {
		switch {
		case resource.failed:
			failed = append(failed, resource.name)
		case !resource.ready:
			pending = append(pending, resource.name)
		}
	}
	if len(failed) > 0 {
		t.setFailed(fmt.Sprintf("Default networking resources failed: %s", strings.Join(failed, ", ")))
		return nil
	}
	if len(pending) > 0 {
		message := fmt.Sprintf("Default networking resources pending: %s", strings.Join(pending, ", "))
		if errors.Is(t.defaultNetworkErr, defaultnetworking.ErrNoReadyPool) {
			message += "; no READY IPv4 ExternalIPPool"
			t.setPending(message)
			return controllers.RequeueAtInterval(defaultnetworking.ErrNoReadyPool, defaultPoolRetryInterval)
		}
		t.setPending(message)
		return nil
	}
	reason, message := "AllResourcesReady", "All default networking resources are ready"
	if !t.r.provisioningEnabled {
		reason = "ProvisioningDisabled"
		message = "The default VirtualNetwork, Subnet and SecurityGroup are ready; provider networking is " +
			"disabled, so there is no default ExternalIP or NATGateway"
	}
	if !t.isConditionTrue(condType) {
		t.r.logger.InfoContext(ctx, "DefaultNetworkingReady", slog.String("tenant", tenantName),
			slog.String("reason", reason))
	}
	t.updateCondition(condType, privatev1.ConditionStatus_CONDITION_STATUS_TRUE, reason, message)
	return nil
}

func (t *task) setPending(message string) {
	t.updateCondition(privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY,
		privatev1.ConditionStatus_CONDITION_STATUS_FALSE, "ResourcesPending", message)
}

func (t *task) setFailed(message string) {
	t.r.logger.Error("DefaultNetworkingFailed", slog.String("tenant", t.tenant.GetMetadata().GetName()),
		slog.String("message", message))
	t.updateCondition(privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY,
		privatev1.ConditionStatus_CONDITION_STATUS_FALSE, "ResourceFailed", message)
}

// listDefaultResources returns the required default resources of the tenant, including the missing ones.
func (t *task) listDefaultResources(ctx context.Context) ([]defaultResource, error) {
	tenantName := t.tenant.GetMetadata().GetName()
	byName := func(name string) string {
		return fmt.Sprintf("%s && this.metadata.tenant == %q && this.metadata.name == %q",
			defaultLabelFilter, tenantName, name)
	}
	var result []defaultResource
	vns, err := t.r.virtualNetworksClient.List(ctx, privatev1.VirtualNetworksListRequest_builder{
		Filter: new(byName("default")),
	}.Build())
	if err != nil {
		return nil, fmt.Errorf("failed to list default virtual networks: %w", err)
	}
	resource := defaultResource{name: "VirtualNetwork/default"}
	for _, item := range vns.GetItems() {
		resource.ready = item.GetStatus().GetState() == privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_READY
		resource.failed = item.GetStatus().GetState() == privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_FAILED
	}
	result = append(result, resource)

	subnets, err := t.r.subnetsClient.List(ctx, privatev1.SubnetsListRequest_builder{
		Filter: new(byName("default-ipv4")),
	}.Build())
	if err != nil {
		return nil, fmt.Errorf("failed to list default subnets: %w", err)
	}
	resource = defaultResource{name: "Subnet/default-ipv4"}
	for _, item := range subnets.GetItems() {
		resource.ready = item.GetStatus().GetState() == privatev1.SubnetState_SUBNET_STATE_READY
		resource.failed = item.GetStatus().GetState() == privatev1.SubnetState_SUBNET_STATE_FAILED
	}
	result = append(result, resource)

	groups, err := t.r.securityGroupsClient.List(ctx, privatev1.SecurityGroupsListRequest_builder{
		Filter: new(byName("default")),
	}.Build())
	if err != nil {
		return nil, fmt.Errorf("failed to list default security groups: %w", err)
	}
	resource = defaultResource{name: "SecurityGroup/default"}
	for _, item := range groups.GetItems() {
		resource.ready = item.GetStatus().GetState() == privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY
		resource.failed = item.GetStatus().GetState() == privatev1.SecurityGroupState_SECURITY_GROUP_STATE_FAILED
	}
	result = append(result, resource)

	if !t.r.provisioningEnabled {
		return result, nil
	}

	externalIPs, err := t.r.externalIPsClient.List(ctx, privatev1.ExternalIPsListRequest_builder{
		Filter: new(byName("default-nat")),
	}.Build())
	if err != nil {
		return nil, fmt.Errorf("failed to list default external IPs: %w", err)
	}
	resource = defaultResource{name: "ExternalIP/default-nat"}
	for _, item := range externalIPs.GetItems() {
		resource.ready = item.GetStatus().GetState() == privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED
		resource.failed = item.GetStatus().GetState() == privatev1.ExternalIPState_EXTERNAL_IP_STATE_FAILED
	}
	result = append(result, resource)

	gateways, err := t.r.natGatewaysClient.List(ctx, privatev1.NATGatewaysListRequest_builder{
		Filter: new(byName("default")),
	}.Build())
	if err != nil {
		return nil, fmt.Errorf("failed to list default NAT gateways: %w", err)
	}
	resource = defaultResource{name: "NATGateway/default"}
	for _, item := range gateways.GetItems() {
		resource.ready = item.GetStatus().GetState() == privatev1.NATGatewayState_NAT_GATEWAY_STATE_READY
		resource.failed = item.GetStatus().GetState() == privatev1.NATGatewayState_NAT_GATEWAY_STATE_FAILED
	}
	result = append(result, resource)
	return result, nil
}

// remainingDefaults names the default networking resources of a tenant that is being deleted that still exist.
func (t *task) remainingDefaults(ctx context.Context) []string {
	if t.r.virtualNetworksClient == nil {
		return nil
	}
	filter := fmt.Sprintf("%s && this.metadata.tenant == %q", defaultLabelFilter, t.tenant.GetMetadata().GetName())
	var names []string
	if response, err := t.r.natGatewaysClient.List(ctx,
		privatev1.NATGatewaysListRequest_builder{Filter: new(filter)}.Build()); err == nil {
		for _, item := range response.GetItems() {
			names = append(names, "NATGateway/"+item.GetMetadata().GetName())
		}
	}
	if response, err := t.r.externalIPsClient.List(ctx,
		privatev1.ExternalIPsListRequest_builder{Filter: new(filter)}.Build()); err == nil {
		for _, item := range response.GetItems() {
			names = append(names, "ExternalIP/"+item.GetMetadata().GetName())
		}
	}
	if response, err := t.r.subnetsClient.List(ctx,
		privatev1.SubnetsListRequest_builder{Filter: new(filter)}.Build()); err == nil {
		for _, item := range response.GetItems() {
			names = append(names, "Subnet/"+item.GetMetadata().GetName())
		}
	}
	if response, err := t.r.securityGroupsClient.List(ctx,
		privatev1.SecurityGroupsListRequest_builder{Filter: new(filter)}.Build()); err == nil {
		for _, item := range response.GetItems() {
			names = append(names, "SecurityGroup/"+item.GetMetadata().GetName())
		}
	}
	if response, err := t.r.virtualNetworksClient.List(ctx,
		privatev1.VirtualNetworksListRequest_builder{Filter: new(filter)}.Build()); err == nil {
		for _, item := range response.GetItems() {
			names = append(names, "VirtualNetwork/"+item.GetMetadata().GetName())
		}
	}
	return names
}

// activeNetworkClass returns the deployment NetworkClass, or nil when there is none.
func (t *task) activeNetworkClass(ctx context.Context) (*privatev1.NetworkClass, error) {
	response, err := t.r.networkClassesClient.List(ctx, privatev1.NetworkClassesListRequest_builder{
		Limit: new(int32(2)),
	}.Build())
	if err != nil {
		return nil, fmt.Errorf("failed to list NetworkClasses: %w", err)
	}
	if len(response.GetItems()) > 1 {
		return nil, errors.New("multiple NetworkClasses are configured")
	}
	if len(response.GetItems()) == 0 {
		return nil, nil
	}
	return response.GetItems()[0], nil
}
