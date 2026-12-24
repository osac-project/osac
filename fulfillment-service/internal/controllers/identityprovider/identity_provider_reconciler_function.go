/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package identityprovider

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/apiclient"
	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	"github.com/osac-project/osac/fulfillment-service/internal/idp"
	"github.com/osac-project/osac/fulfillment-service/internal/masks"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// FunctionBuilder contains the data needed to build instances of the reconciler function.
type FunctionBuilder struct {
	logger     *slog.Logger
	connection *grpc.ClientConn
	idpClient  idp.ClientInterface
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

// SetIdpClient sets the IDP client that the reconciler will use to manage identity providers.
func (b *FunctionBuilder) SetIdpClient(value idp.ClientInterface) *FunctionBuilder {
	b.idpClient = value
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
	if b.idpClient == nil {
		err = errors.New("IDP client is mandatory")
		return
	}

	result = &function{
		logger:                  b.logger,
		identityProvidersClient: privatev1.NewIdentityProvidersClient(b.connection),
		secretsClient:           privatev1.NewSecretsClient(b.connection),
		idpClient:               b.idpClient,
		maskCalculator:          masks.NewCalculator().Build(),
	}
	return
}

// domainRoutingConditionType marks that the provider's organization-domain routing
// has been reconciled with the current Keycloak Organizations API.
const domainRoutingConditionType = "DomainRoutingSynced"

// domainRoutingCleanupConditionType records whether routing cleanup completed after
// the realm identity provider was deleted. A false condition makes the cleanup
// retryable even if a later ownership check returns 404.
const domainRoutingCleanupConditionType = "DomainRoutingCleanup"

// organizationRollbackConditionType records whether cleanup completed after an
// Organization configuration conflict left a partially created provider behind.
const organizationRollbackConditionType = "OrganizationRollbackCleanup"

// function is the implementation of the reconciler function.
type function struct {
	logger                  *slog.Logger
	identityProvidersClient privatev1.IdentityProvidersClient
	secretsClient           privatev1.SecretsClient
	idpClient               idp.ClientInterface
	maskCalculator          *masks.Calculator
}

// Run executes the reconciliation logic for the given identity provider.
func (r *function) Run(ctx context.Context, identityProvider *privatev1.IdentityProvider) error {
	oldIdp := proto.Clone(identityProvider).(*privatev1.IdentityProvider)

	task := &task{
		r:                   r,
		identityProvider:    identityProvider,
		oldIdentityProvider: oldIdp,
	}

	var reconcileErr error
	if identityProvider.HasMetadata() && identityProvider.GetMetadata().HasDeletionTimestamp() {
		reconcileErr = task.delete(ctx)
	} else {
		reconcileErr = task.update(ctx)
	}

	// Persist status and finalizer changes even when reconciliation returns a retryable
	// error. Routing conditions are the durable marker that tells the next reconcile
	// whether cleanup or upgrade work is still pending.
	updateErr := r.persistChanges(ctx, oldIdp, identityProvider)
	return errors.Join(reconcileErr, updateErr)
}

// persistChanges saves the fields changed by a reconcile pass. It is also used
// to persist a durable cleanup checkpoint before destructive IDP work.
func (r *function) persistChanges(
	ctx context.Context, oldIdentityProvider, identityProvider *privatev1.IdentityProvider,
) error {
	updateMask := r.maskCalculator.Calculate(oldIdentityProvider, identityProvider)
	if len(updateMask.GetPaths()) == 0 {
		return nil
	}

	response, err := r.identityProvidersClient.Update(ctx, privatev1.IdentityProvidersUpdateRequest_builder{
		Object:     identityProvider,
		UpdateMask: updateMask,
	}.Build())
	if err != nil {
		return err
	}

	updated := response.GetObject()
	if updated != nil && updated.HasMetadata() && identityProvider.HasMetadata() {
		identityProvider.GetMetadata().SetVersion(updated.GetMetadata().GetVersion())
	}
	return nil
}

// task contains the data needed to reconcile a single identity provider.
type task struct {
	r                   *function
	identityProvider    *privatev1.IdentityProvider
	oldIdentityProvider *privatev1.IdentityProvider
}

// update performs the reconciliation logic for creating or updating an identity provider.
func (t *task) update(ctx context.Context) error {
	if t.addFinalizer() {
		return nil
	}

	if err := t.validateTenant(); err != nil {
		return err
	}

	t.setDefaults()

	state := t.identityProvider.GetStatus().GetPhase()

	// Skip reconciliation for terminal error state
	if state == privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_ERROR {
		return nil
	}

	// Fast-path: READY IDPs are in sync unless the spec was changed or the
	// organization-domain routing condition needs a one-time upgrade.
	// Phase is reset to UNKNOWN by the private server when a spec update is received.
	if state == privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY {
		if t.hasCondition(domainRoutingConditionType, privatev1.ConditionStatus_CONDITION_STATUS_TRUE) {
			return nil
		}
		return t.ensureDomainRouting(ctx)
	}

	// Identity provider is UNSPECIFIED or UNKNOWN, perform initial sync (or re-sync after spec change) to IDP
	return t.syncToIDP(ctx)
}

// ensureDomainRouting upgrades an already-ready provider without rewriting its realm
// configuration. It verifies that the alias belongs to this tenant, then asks Keycloak to
// recompute the Organization domain routing.
func (t *task) ensureDomainRouting(ctx context.Context) error {
	tenantName := t.identityProvider.GetMetadata().GetTenant()
	alias := fmt.Sprintf(
		"%s-%s",
		tenantName,
		t.identityProvider.GetMetadata().GetName(),
	)
	if _, err := t.r.idpClient.GetIdentityProvider(ctx, tenantName, alias); err != nil {
		if !apiclient.IsNotFound(err) {
			t.setCondition(domainRoutingConditionType, false, "RoutingSyncFailed", "Organization domain routing check failed")
			t.r.logger.ErrorContext(ctx, "Failed to check ready identity provider before routing upgrade",
				slog.String("identity_provider_id", t.identityProvider.GetId()),
				slog.String("alias", alias),
				slog.Any("error", err),
			)
			if retry := t.retryKeycloakError(err); retry != nil {
				return retry
			}
			return err
		}

		// A confirmed not-found result is the only safe repair path. Temporary,
		// permission, and decoding failures must not rewrite a healthy provider.
		t.r.logger.WarnContext(ctx, "Ready identity provider is missing from IDP, resyncing",
			slog.String("identity_provider_id", t.identityProvider.GetId()),
			slog.String("alias", alias),
		)
		// A partial recreation must not re-enter the READY fast path on retry.
		t.identityProvider.GetStatus().SetPhase(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_UNKNOWN)
		return t.syncToIDP(ctx)
	}

	if err := t.r.idpClient.EnsureTenantDomainRouting(ctx, tenantName); err != nil {
		t.setCondition(domainRoutingConditionType, false, "RoutingSyncFailed", "Organization domain routing update failed")
		t.r.logger.ErrorContext(ctx, "Failed to update organization domain routing",
			slog.String("identity_provider_id", t.identityProvider.GetId()),
			slog.String("alias", alias),
			slog.Any("error", err),
		)
		if retry := t.retryKeycloakError(err); retry != nil {
			return retry
		}
		return err
	}

	t.setCondition(domainRoutingConditionType, true, "RoutingSynced", "Organization domain routing is current")
	return nil
}

func (t *task) hasCondition(conditionType string, status privatev1.ConditionStatus) bool {
	return slices.ContainsFunc(t.identityProvider.GetStatus().GetConditions(),
		func(condition *privatev1.IdentityProviderCondition) bool {
			return condition.GetType() == conditionType && condition.GetStatus() == status
		})
}

func (t *task) hasConditionType(conditionType string) bool {
	return slices.ContainsFunc(t.identityProvider.GetStatus().GetConditions(),
		func(condition *privatev1.IdentityProviderCondition) bool {
			return condition.GetType() == conditionType
		})
}

func (t *task) setCondition(conditionType string, success bool, reason, message string) {
	status := privatev1.ConditionStatus_CONDITION_STATUS_FALSE
	if success {
		status = privatev1.ConditionStatus_CONDITION_STATUS_TRUE
	}

	conditions := t.identityProvider.GetStatus().GetConditions()
	index := slices.IndexFunc(conditions, func(condition *privatev1.IdentityProviderCondition) bool {
		return condition.GetType() == conditionType
	})
	if index < 0 {
		t.identityProvider.GetStatus().SetConditions(append(conditions, privatev1.IdentityProviderCondition_builder{
			Type:               conditionType,
			Status:             status,
			Reason:             reason,
			Message:            message,
			LastTransitionTime: timestamppb.New(time.Now()),
		}.Build()))
		return
	}

	existing := conditions[index]
	if existing.GetStatus() == status && existing.GetReason() == reason && existing.GetMessage() == message {
		return
	}
	if existing.GetStatus() != status {
		existing.SetLastTransitionTime(timestamppb.New(time.Now()))
	}
	existing.SetStatus(status)
	existing.SetReason(reason)
	existing.SetMessage(message)
}

func isOrganizationNotFound(err error) bool {
	var notFound *idp.ErrNotFound
	return errors.As(err, &notFound) && notFound.Kind == "organization"
}

func isConflictError(err error) bool {
	var organizationConflict *idp.ErrOrganizationConflict
	if errors.As(err, &organizationConflict) {
		return true
	}
	var apiErr *apiclient.APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusConflict
}

// syncToIDP synchronizes the identity provider to the IDP backend (Keycloak).
func (t *task) syncToIDP(ctx context.Context) error {
	t.setCondition(domainRoutingConditionType, false, "RoutingSyncPending", "Organization domain routing sync is pending")

	tenantName := t.identityProvider.GetMetadata().GetTenant()
	alias := fmt.Sprintf("%s-%s", tenantName, t.identityProvider.GetMetadata().GetName())
	if t.hasCondition(organizationRollbackConditionType, privatev1.ConditionStatus_CONDITION_STATUS_FALSE) {
		return t.resumeRollbackCleanup(ctx, tenantName, alias)
	}

	// Fetch the full identity provider with secrets from the API if available
	// (events have secrets redacted for security, but tests may provide full objects directly)
	fullIdp := t.identityProvider
	if t.r.identityProvidersClient != nil {
		response, err := t.r.identityProvidersClient.Get(ctx, privatev1.IdentityProvidersGetRequest_builder{
			Id: t.identityProvider.GetId(),
		}.Build())
		if err != nil {
			return fmt.Errorf("failed to fetch identity provider: %w", err)
		}
		fullIdp = response.GetObject()
	}

	// Build the IDP provider object from the spec
	// Use tenant-prefixed alias to ensure uniqueness across tenants in Keycloak
	clientSecret, err := t.resolveClientSecret(ctx, fullIdp)
	if err != nil {
		t.identityProvider.GetStatus().SetPhase(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_ERROR)
		t.identityProvider.GetStatus().SetMessage(fmt.Sprintf("Failed to resolve client secret: %v", err))
		return nil
	}
	idpProvider := &idp.IdentityProvider{
		Alias:       alias,
		DisplayName: fullIdp.GetSpec().GetTitle(),
		Type:        t.determineProviderTypeFromIdp(fullIdp),
		Enabled:     fullIdp.GetSpec().GetEnabled(),
		GroupsClaim: fullIdp.GetSpec().GetOidc().GetGroupsClaim(),
		Config:      t.buildConfigFromIdp(fullIdp, clientSecret),
	}

	resultIdp, err := t.r.idpClient.CreateIdentityProvider(ctx, tenantName, idpProvider)
	if err != nil {
		if retry := t.retryKeycloakError(err); retry != nil {
			var rollbackCleanup *idp.ErrRollbackCleanup
			if isConflictError(err) || errors.As(err, &rollbackCleanup) {
				t.setCondition(organizationRollbackConditionType, false, "RollbackPending",
					"Identity provider rollback cleanup is pending")
			}
			return retry
		}

		var organizationConflict *idp.ErrOrganizationConflict
		if errors.As(err, &organizationConflict) {
			t.r.logger.ErrorContext(ctx, "Identity provider Organization configuration conflicted",
				slog.String("identity_provider_id", t.identityProvider.GetId()),
				slog.String("alias", alias),
				slog.String("tenant", tenantName),
				slog.String("operation", organizationConflict.Operation),
				slog.Any("error", err),
			)
			t.identityProvider.GetStatus().SetPhase(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_ERROR)
			t.identityProvider.GetStatus().SetMessage(fmt.Sprintf(
				"Identity provider Organization %s conflict: %v", organizationConflict.Operation, err))
			return nil
		}

		// Handle 409 conflict as upsert: the IdP already exists in Keycloak, update it instead.
		// Before updating, verify ownership via the org-scoped endpoint to prevent cross-tenant
		// alias collisions (e.g. tenant "a-b" + name "c" vs tenant "a" + name "b-c" both produce "a-b-c").
		var apiErr *apiclient.APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusConflict {
			// Ownership check: GetIdentityProvider uses the org-scoped Keycloak endpoint.
			// If the IdP is linked to this tenant's org, the GET succeeds → safe to update.
			// If it returns 404, the IdP belongs to a different tenant → do NOT update.
			_, getErr := t.r.idpClient.GetIdentityProvider(ctx, tenantName, alias)
			if getErr != nil {
				if retry := t.retryKeycloakError(getErr); retry != nil {
					return retry
				}
				t.r.logger.ErrorContext(ctx, "Alias collision: identity provider exists but is not linked to this tenant's organization",
					slog.String("identity_provider_id", t.identityProvider.GetId()),
					slog.String("alias", alias),
					slog.String("tenant", tenantName),
				)
				t.identityProvider.GetStatus().SetPhase(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_ERROR)
				t.identityProvider.GetStatus().SetMessage(fmt.Sprintf(
					"Alias collision: identity provider with alias %q already exists in Keycloak but belongs to a different tenant", alias))
				return nil
			}

			t.r.logger.InfoContext(ctx, "Identity provider already exists in IDP, updating",
				slog.String("identity_provider_id", t.identityProvider.GetId()),
				slog.String("alias", alias),
			)
			resultIdp, err = t.r.idpClient.UpdateIdentityProvider(ctx, tenantName, idpProvider)
			if err != nil {
				if retry := t.retryKeycloakError(err); retry != nil {
					return retry
				}
				var organizationConflict *idp.ErrOrganizationConflict
				if errors.As(err, &organizationConflict) {
					t.identityProvider.GetStatus().SetPhase(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_ERROR)
					t.identityProvider.GetStatus().SetMessage(fmt.Sprintf(
						"Identity provider Organization %s conflict: %v", organizationConflict.Operation, err))
					return nil
				}
				t.identityProvider.GetStatus().SetPhase(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_ERROR)
				t.identityProvider.GetStatus().SetMessage(fmt.Sprintf("Identity provider update in IDP failed: %v", err))
				return nil
			}
		} else {
			t.identityProvider.GetStatus().SetPhase(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_ERROR)
			t.identityProvider.GetStatus().SetMessage(fmt.Sprintf("Identity provider creation in IDP failed: %v", err))
			return nil
		}
	}

	t.identityProvider.GetStatus().SetPhase(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_READY)
	t.identityProvider.GetStatus().SetMessage(fmt.Sprintf("Identity provider synced successfully with alias: %s", resultIdp.Alias))
	t.setCondition(domainRoutingConditionType, true, "RoutingSynced", "Organization domain routing is current")
	if t.hasConditionType(organizationRollbackConditionType) {
		t.setCondition(organizationRollbackConditionType, true, "RollbackComplete",
			"Identity provider rollback cleanup is complete")
	}

	t.r.logger.DebugContext(ctx, "Identity provider synced to IDP",
		slog.String("identity_provider_id", t.identityProvider.GetId()),
		slog.String("alias", resultIdp.Alias),
	)

	return nil
}

func (t *task) identityProviderOwnership(
	ctx context.Context, tenantName, alias string,
) (exists, organizationMissing bool, err error) {
	_, getErr := t.r.idpClient.GetIdentityProvider(ctx, tenantName, alias)
	if getErr == nil {
		return true, false, nil
	}
	if isOrganizationNotFound(getErr) {
		return false, true, nil
	}
	if apiclient.IsNotFound(getErr) {
		return false, false, nil
	}
	return false, false, getErr
}

func (t *task) deleteRealmProvider(ctx context.Context, tenantName, alias string) error {
	if err := t.r.idpClient.DeleteIdentityProvider(ctx, tenantName, alias); err != nil && !apiclient.IsNotFound(err) {
		return err
	}
	return nil
}

func (t *task) repairOrganizationRouting(ctx context.Context, tenantName, alias string) error {
	return t.r.idpClient.EnsureTenantDomainRouting(ctx, tenantName, alias)
}

func (t *task) failRollbackCleanup(ctx context.Context, alias string, err error) error {
	t.setCondition(organizationRollbackConditionType, false, "RollbackFailed",
		"Identity provider rollback cleanup failed")
	t.r.logger.ErrorContext(ctx, "Identity provider rollback cleanup failed",
		slog.String("identity_provider_id", t.identityProvider.GetId()),
		slog.String("alias", alias),
		slog.Any("error", err),
	)
	if retry := t.retryKeycloakError(err); retry != nil {
		return retry
	}
	return fmt.Errorf("identity provider rollback cleanup failed: %w", err)
}

func (t *task) resumeRollbackCleanup(ctx context.Context, tenantName, alias string) error {
	t.setCondition(organizationRollbackConditionType, false, "RollbackPending",
		"Identity provider rollback cleanup is pending")

	_, organizationMissing, err := t.identityProviderOwnership(ctx, tenantName, alias)
	if err != nil {
		return t.failRollbackCleanup(ctx, alias,
			fmt.Errorf("failed to check identity provider ownership: %w", err))
	}
	if organizationMissing {
		return t.failRollbackCleanup(ctx, alias, errors.New("organization is missing"))
	}
	// Rollback is scoped to a provider this reconciler just created. Delete the
	// realm instance even when the Organization link is absent.
	if err := t.deleteRealmProvider(ctx, tenantName, alias); err != nil {
		return t.failRollbackCleanup(ctx, alias,
			fmt.Errorf("failed to delete identity provider: %w", err))
	}
	if err := t.repairOrganizationRouting(ctx, tenantName, alias); err != nil {
		return t.failRollbackCleanup(ctx, alias,
			fmt.Errorf("failed to repair organization domain routing: %w", err))
	}

	t.setCondition(organizationRollbackConditionType, true, "RollbackComplete",
		"Identity provider rollback cleanup is complete")
	return controllers.RequeueAfter(
		errors.New("identity provider rollback cleanup completed"),
		time.Second,
	)
}

func (t *task) retryKeycloakError(err error) error {
	// Use the controller's backoff for transport failures and temporary HTTP errors.
	var requestErr *apiclient.RequestError
	if errors.As(err, &requestErr) || hasRetryableAPIError(err) {
		return controllers.RequeueAfter(err, time.Second)
	}
	return nil
}

// hasRetryableAPIError walks wrapped and joined errors. A failed rollback can
// join a terminal conflict with a retryable cleanup failure, so errors.As's
// first APIError match is not sufficient.
func hasRetryableAPIError(err error) bool {
	if err == nil {
		return false
	}
	if unwrapped, ok := err.(interface{ Unwrap() []error }); ok {
		for _, child := range unwrapped.Unwrap() {
			if hasRetryableAPIError(child) {
				return true
			}
		}
		return false
	}
	if unwrapped, ok := err.(interface{ Unwrap() error }); ok {
		return hasRetryableAPIError(unwrapped.Unwrap())
	}
	apiErr, ok := errors.AsType[*apiclient.APIError](err)
	return ok && (apiErr.StatusCode >= http.StatusInternalServerError ||
		apiErr.StatusCode == http.StatusTooManyRequests || apiErr.StatusCode == http.StatusRequestTimeout)
}

// resolveClientSecret fetches the referenced OIDC client secret via the Secrets API using
// controller auth and extracts data["value"].
func (t *task) resolveClientSecret(ctx context.Context, identityProvider *privatev1.IdentityProvider) (string, error) {
	oidc := identityProvider.GetSpec().GetOidc()
	if oidc == nil {
		return "", nil
	}
	ref := oidc.GetClientSecretSecret()
	if ref == nil {
		return "", nil
	}
	if t.r.secretsClient == nil {
		return "", fmt.Errorf("secrets client is required to resolve client_secret_secret")
	}
	id := ref.GetId()
	if id == "" {
		return "", fmt.Errorf("client_secret_secret must have an id")
	}
	response, err := t.r.secretsClient.Get(ctx, privatev1.SecretsGetRequest_builder{
		Id: id,
	}.Build())
	if err != nil {
		return "", fmt.Errorf("failed to fetch client secret: %w", err)
	}
	value, ok := response.GetObject().GetData()["value"]
	if !ok || len(value) == 0 {
		return "", fmt.Errorf("secret %q is missing data[\"value\"]", id)
	}
	return string(value), nil
}

// determineProviderTypeFromIdp returns the provider type based on which config is set.
func (t *task) determineProviderTypeFromIdp(idp *privatev1.IdentityProvider) string {
	spec := idp.GetSpec()
	if spec.HasOidc() {
		return "oidc"
	}
	return ""
}

// buildConfigFromIdp builds the provider-specific configuration map from any identity provider object.
func (t *task) buildConfigFromIdp(idp *privatev1.IdentityProvider, clientSecret string) map[string]string {
	config := make(map[string]string)
	spec := idp.GetSpec()

	if oidc := spec.GetOidc(); oidc != nil {
		config["authorizationUrl"] = oidc.GetAuthorizationUrl()
		// Keycloak defaults an unset forwardParameters to forwarding acr_values.
		// A comma produces an empty parameter list while remaining non-empty in
		// the provider config, so configured URL parameters are the only values sent.
		config["forwardParameters"] = ","
		config["tokenUrl"] = oidc.GetTokenUrl()
		config["clientId"] = oidc.GetClientId()
		config["clientSecret"] = clientSecret
		config["issuer"] = oidc.GetIssuer()
		// Keycloak requires clientAuthMethod to be set for OIDC providers
		config["clientAuthMethod"] = "client_secret_post"
	}

	return config
}

// validateTenant verifies that the identity provider has a valid tenant assigned.
// Identity providers must belong to a tenant, not "shared".
func (t *task) validateTenant() error {
	if !t.identityProvider.HasMetadata() || t.identityProvider.GetMetadata().GetTenant() == "" {
		return errors.New("Identity provider must have a tenant assigned") //nolint:staticcheck // ST1005: Identity provider is an API resource name
	}
	tenant := t.identityProvider.GetMetadata().GetTenant()
	if tenant == auth.SharedTenant {
		return fmt.Errorf("Identity provider cannot belong to '%s' tenant - must be scoped to a specific tenant", tenant) //nolint:staticcheck // ST1005: Identity provider is an API resource name
	}
	return nil
}

// setDefaults sets default values for the identity provider.
func (t *task) setDefaults() {
	if !t.identityProvider.HasStatus() {
		t.identityProvider.SetStatus(&privatev1.IdentityProviderStatus{})
	}
	if t.identityProvider.GetStatus().GetPhase() == privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_UNSPECIFIED {
		t.identityProvider.GetStatus().SetPhase(privatev1.IdentityProviderPhase_IDENTITY_PROVIDER_PHASE_UNKNOWN)
	}
}

// addFinalizer adds the controller finalizer to the identity provider if not already present.
// Returns true if the finalizer was added (indicating the update should be saved immediately).
func (t *task) addFinalizer() bool {
	if !t.identityProvider.HasMetadata() {
		t.identityProvider.SetMetadata(&privatev1.Metadata{})
	}
	list := t.identityProvider.GetMetadata().GetFinalizers()
	if !slices.Contains(list, finalizers.Controller) {
		list = append(list, finalizers.Controller)
		t.identityProvider.GetMetadata().SetFinalizers(list)
		return true
	}
	return false
}

// removeFinalizer removes the controller finalizer from the identity provider.
func (t *task) removeFinalizer() {
	if !t.identityProvider.HasMetadata() {
		return
	}
	list := t.identityProvider.GetMetadata().GetFinalizers()
	if slices.Contains(list, finalizers.Controller) {
		list = slices.DeleteFunc(list, func(item string) bool {
			return item == finalizers.Controller
		})
		t.identityProvider.GetMetadata().SetFinalizers(list)
	}
}

// delete removes the realm provider and then repairs Organization-domain routing.
// Cleanup is recorded with a status condition so a routing failure remains retryable
// even when the next ownership check sees the already-deleted realm provider as 404.
func (t *task) delete(ctx context.Context) error {
	if t.oldIdentityProvider == nil {
		t.oldIdentityProvider = proto.Clone(t.identityProvider).(*privatev1.IdentityProvider)
	}
	t.setDefaults()

	tenantName := t.identityProvider.GetMetadata().GetTenant()
	alias := fmt.Sprintf("%s-%s", tenantName, t.identityProvider.GetMetadata().GetName())

	exists, organizationMissing, err := t.identityProviderOwnership(ctx, tenantName, alias)
	if err != nil {
		t.r.logger.ErrorContext(ctx, "Failed to check identity provider ownership before deletion",
			slog.String("identity_provider_id", t.identityProvider.GetId()),
			slog.String("alias", alias),
			slog.String("tenant", tenantName),
			slog.Any("error", err),
		)
		if retry := t.retryKeycloakError(err); retry != nil {
			return retry
		}
		return fmt.Errorf("failed to check identity provider ownership: %w", err)
	}
	if organizationMissing {
		// The Organization is the ownership boundary. When it is gone there is no
		// tenant-owned route left to repair and no safe way to verify the realm IdP.
		t.setCondition(domainRoutingCleanupConditionType, true, "CleanupComplete", "Organization is missing")
		t.removeFinalizer()
		return nil
	}

	cleanupPending := t.hasCondition(domainRoutingCleanupConditionType, privatev1.ConditionStatus_CONDITION_STATUS_FALSE)
	rollbackPending := t.hasCondition(organizationRollbackConditionType, privatev1.ConditionStatus_CONDITION_STATUS_FALSE)
	if !exists && !cleanupPending && !rollbackPending {
		// A 404 without pending cleanup is an ownership mismatch or an object that was
		// never synced; it must not modify this tenant's Organization routing.
		t.r.logger.InfoContext(ctx, "Identity provider not found in this tenant's organization, skipping Keycloak delete",
			slog.String("identity_provider_id", t.identityProvider.GetId()),
			slog.String("alias", alias),
			slog.String("tenant", tenantName),
		)
		t.removeFinalizer()
		return nil
	}

	if exists {
		// Persist the ownership-checked checkpoint before destructive realm work. If
		// persistence fails, retry before deleting so cleanup remains resumable.
		if !cleanupPending {
			t.setCondition(domainRoutingCleanupConditionType, false, "CleanupPending", "Organization domain routing cleanup is pending")
			if err := t.r.persistChanges(ctx, t.oldIdentityProvider, t.identityProvider); err != nil {
				t.r.logger.ErrorContext(ctx, "Failed to persist identity provider cleanup checkpoint",
					slog.String("identity_provider_id", t.identityProvider.GetId()),
					slog.String("alias", alias),
					slog.Any("error", err),
				)
				return fmt.Errorf("failed to persist cleanup checkpoint: %w", err)
			}
		}

		if err := t.deleteRealmProvider(ctx, tenantName, alias); err != nil {
			t.r.logger.ErrorContext(ctx, "Failed to delete identity provider from IDP",
				slog.String("identity_provider_id", t.identityProvider.GetId()),
				slog.String("alias", alias),
				slog.Any("error", err),
			)
			if retry := t.retryKeycloakError(err); retry != nil {
				return retry
			}
			return fmt.Errorf("failed to delete identity provider from IDP: %w", err)
		}
		t.r.logger.InfoContext(ctx, "Identity provider deleted from IDP",
			slog.String("identity_provider_id", t.identityProvider.GetId()),
			slog.String("alias", alias),
		)
	}

	if err := t.repairOrganizationRouting(ctx, tenantName, alias); err != nil {
		t.setCondition(domainRoutingCleanupConditionType, false, "CleanupFailed", "Organization domain routing cleanup failed")
		t.r.logger.ErrorContext(ctx, "Failed to repair organization domain routing after identity provider deletion",
			slog.String("identity_provider_id", t.identityProvider.GetId()),
			slog.String("alias", alias),
			slog.Any("error", err),
		)
		if retry := t.retryKeycloakError(err); retry != nil {
			return retry
		}
		return err
	}

	t.setCondition(domainRoutingCleanupConditionType, true, "CleanupComplete", "Organization domain routing cleanup is complete")
	t.removeFinalizer()
	return nil
}
