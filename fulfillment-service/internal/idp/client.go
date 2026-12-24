/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package idp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/google/uuid"

	"github.com/osac-project/osac/fulfillment-service/internal/apiclient"
	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/tlsconfig"
	"github.com/osac-project/osac/fulfillment-service/internal/trust"
)

// Client is a Keycloak admin client for managing identity provider resources.
//
// Architecture:
// - One Keycloak realm contains all OSAC (default: "osac" realm)
// - OSAC organizations map to Keycloak Organizations within that realm
// - Identity providers are realm-level resources assigned to organizations
type Client struct {
	logger                 *slog.Logger
	httpClient             *apiclient.Client
	registrationHTTPClient *http.Client
	baseURL                string
	organizationLocks      sync.Map

	// realmName is the single Keycloak realm that contains all OSAC organizations
	realmName               string
	realmManagementClientID string
}

// ClientBuilder builds a Keycloak client.
type ClientBuilder struct {
	logger      *slog.Logger
	baseURL     string
	tokenSource auth.TokenSource
	caPool      *trust.CertPool
	httpClient  *http.Client
	realmName   string
}

// NewClient creates a builder for a Keycloak admin client.
func NewClient() *ClientBuilder {
	return &ClientBuilder{}
}

// SetLogger sets the logger.
func (b *ClientBuilder) SetLogger(value *slog.Logger) *ClientBuilder {
	b.logger = value
	return b
}

// SetBaseURL sets the base URL of the Keycloak server.
func (b *ClientBuilder) SetBaseURL(value string) *ClientBuilder {
	b.baseURL = value
	return b
}

// SetTokenSource sets the token source for authentication.
func (b *ClientBuilder) SetTokenSource(value auth.TokenSource) *ClientBuilder {
	b.tokenSource = value
	return b
}

// SetRealmName sets the realm name.
// This is the single Keycloak realm that contains all OSAC organizations.
// If not set, the default realm name is "osac".
func (b *ClientBuilder) SetRealmName(value string) *ClientBuilder {
	b.realmName = value
	return b
}

// SetCaPool sets the CA certificate pool.
func (b *ClientBuilder) SetCaPool(value *trust.CertPool) *ClientBuilder {
	b.caPool = value
	return b
}

// SetHTTPClient sets a custom HTTP client.
func (b *ClientBuilder) SetHTTPClient(value *http.Client) *ClientBuilder {
	b.httpClient = value
	return b
}

// Build creates the Keycloak client.
func (b *ClientBuilder) Build() (result *Client, err error) {
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}
	if b.baseURL == "" {
		err = errors.New("base URL is mandatory")
		return
	}
	if b.tokenSource == nil {
		err = errors.New("token source is mandatory")
		return
	}
	if b.realmName == "" {
		b.realmName = "osac"
	}

	// Build the underlying HTTP client
	registrationHTTPClient := b.httpClient
	if registrationHTTPClient == nil {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.TLSClientConfig = tlsconfig.NewClientTLSConfig()
		if b.caPool != nil {
			transport.TLSClientConfig.RootCAs = b.caPool.Pool()
		}
		registrationHTTPClient = &http.Client{Transport: transport}
	}
	httpClientBuilder := apiclient.NewClient().
		SetLogger(b.logger).
		SetBaseURL(strings.TrimSuffix(b.baseURL, "/")).
		SetTokenSource(b.tokenSource).
		SetHTTPClient(registrationHTTPClient)

	httpClient, err := httpClientBuilder.Build()
	if err != nil {
		return nil, fmt.Errorf("failed to build HTTP client: %w", err)
	}

	result = &Client{
		logger:                 b.logger,
		httpClient:             httpClient,
		registrationHTTPClient: registrationHTTPClient,
		baseURL:                strings.TrimSuffix(b.baseURL, "/"),
		realmName:              b.realmName,
	}
	return
}

func isConflictError(err error) bool {
	var apiErr *apiclient.APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusConflict
}

// organizationLock is a context-aware, process-local lock for one Organization.
// It serializes read-modify-write updates to Organization domains while allowing
// unrelated realm work, and it can abort while waiting for another operation.
type organizationLock struct {
	semaphore chan struct{}
}

func newOrganizationLock() *organizationLock {
	return &organizationLock{semaphore: make(chan struct{}, 1)}
}

func (l *organizationLock) lock(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case l.semaphore <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *organizationLock) unlock() {
	<-l.semaphore
}

// organizationLockFor returns the process-local lock for an organization.
func (c *Client) organizationLockFor(name string) *organizationLock {
	value, _ := c.organizationLocks.LoadOrStore(name, newOrganizationLock())
	return value.(*organizationLock)
}

// withOrganizationLock runs fn while holding the named Organization lock.
func (c *Client) withOrganizationLock(ctx context.Context, name string, fn func() error) error {
	lock := c.organizationLockFor(name)
	if err := lock.lock(ctx); err != nil {
		return err
	}
	defer lock.unlock()
	return fn()
}

// withOrganizationLockValue wraps a value-returning operation in the Organization lock.
func withOrganizationLockValue[T any](c *Client, ctx context.Context, name string, fn func() (T, error)) (T, error) {
	var result T
	err := c.withOrganizationLock(ctx, name, func() error {
		var callErr error
		result, callErr = fn()
		return callErr
	})
	return result, err
}

// CreateTenant creates a new tenant (Keycloak organization in the configured realm).
// Returns the created tenant with server-assigned ID and any server defaults.
func (c *Client) CreateTenant(ctx context.Context, tenant *Tenant) (*Tenant, error) {
	if tenant == nil {
		return nil, fmt.Errorf("organization is required")
	}

	return withOrganizationLockValue(c, ctx, tenant.Name, func() (*Tenant, error) {
		kcOrg := toKeycloakOrganization(tenant)
		response, err := c.httpClient.DoRequest(ctx, http.MethodPost, fmt.Sprintf("/admin/realms/%s/organizations", c.realmName), kcOrg)
		if err != nil {
			if isConflictError(err) {
				return c.GetTenant(ctx, tenant.Name)
			}
			return nil, fmt.Errorf("failed to create organization: %w", err)
		}
		response.Body.Close()

		// Keycloak's POST /admin/realms returns 201 with no body, so we fetch the created organization
		// to get the server-assigned ID and verify the organization was actually created
		return c.GetTenant(ctx, tenant.Name)
	})
}

// GetTenant retrieves a tenant (Keycloak organization in the configured realm) by name.
func (c *Client) GetTenant(ctx context.Context, name string) (*Tenant, error) {
	query := url.Values{}
	query.Add("search", name)
	query.Add("exact", "true")
	path := fmt.Sprintf("/admin/realms/%s/organizations?%s", c.realmName, query.Encode())
	response, err := c.httpClient.DoRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to get organization: %w", err)
	}
	defer response.Body.Close()

	var kcOrgs []keycloakOrganization
	if err = json.NewDecoder(response.Body).Decode(&kcOrgs); err != nil {
		return nil, fmt.Errorf("failed to decode organization response: %w", err)
	}
	if len(kcOrgs) == 0 {
		return nil, &ErrNotFound{Kind: "organization", Name: name}
	}
	kcOrg := kcOrgs[0]
	return fromKeycloakOrganization(&kcOrg), nil
}

// UpdateTenantDomains replaces a tenant's domain names and recomputes routing.
// The whole read/merge/routing/write sequence runs under the Client's
// Organization lock.
func (c *Client) UpdateTenantDomains(
	ctx context.Context, tenantName string, domains []string,
) (*Tenant, error) {
	if tenantName == "" {
		return nil, fmt.Errorf("organization name is required for update")
	}

	return withOrganizationLockValue(c, ctx, tenantName, func() (*Tenant, error) {
		tenant, changed, err := c.mutateTenantDomainsLocked(ctx, tenantName, func(tenant *Tenant) error {
			currentNames := tenantDomainNames(tenant.Domains)
			desiredNames := slices.Clone(domains)
			slices.Sort(currentNames)
			slices.Sort(desiredNames)
			if !slices.Equal(currentNames, desiredNames) {
				tenant.Domains = mergeTenantDomains(tenant.Domains, domains)
			}
			return c.reconcileTenantDomainRouting(ctx, tenant)
		})
		if err != nil {
			return nil, err
		}
		if !changed {
			return tenant, nil
		}
		return c.GetTenant(ctx, tenant.Name)
	})
}

func (c *Client) mutateTenantDomainsLocked(
	ctx context.Context,
	tenantName string,
	mutate func(*Tenant) error,
) (*Tenant, bool, error) {
	tenant, err := c.GetTenant(ctx, tenantName)
	if err != nil {
		return nil, false, fmt.Errorf("failed to get organization: %w", err)
	}
	if tenant == nil {
		return nil, false, fmt.Errorf("organization %q not found", tenantName)
	}

	originalDomains := slices.Clone(tenant.Domains)
	if err := mutate(tenant); err != nil {
		return nil, false, err
	}
	if slices.Equal(originalDomains, tenant.Domains) {
		return tenant, false, nil
	}
	if err := c.putTenant(ctx, tenant); err != nil {
		return nil, false, err
	}
	return tenant, true, nil
}

func (c *Client) reconcileTenantDomainRouting(
	ctx context.Context, tenant *Tenant, removedAliases ...string,
) error {
	providers, err := c.listIdentityProvidersForOrganization(ctx, tenant)
	if err != nil {
		return fmt.Errorf("failed to list organization identity providers: %w", err)
	}
	applyOrganizationDomainRouting(tenant.Domains, providers, removedAliases...)
	return nil
}

// EnsureTenantDomainRouting recomputes Organization-domain routing after provider links change.
//
// Keycloak 26.8 requires both identityProviderAlias and autoRedirect on each matching
// Organization domain. OSAC enables automatic routing only when a tenant has exactly one
// enabled linked provider, avoiding an arbitrary choice between multiple providers.
func (c *Client) EnsureTenantDomainRouting(ctx context.Context, tenantName string, removedAliases ...string) error {
	return c.withOrganizationLock(ctx, tenantName, func() error {
		return c.ensureTenantDomainRoutingLocked(ctx, tenantName, removedAliases...)
	})
}

func (c *Client) ensureTenantDomainRoutingLocked(
	ctx context.Context, tenantName string, removedAliases ...string,
) error {
	tenant, changed, err := c.mutateTenantDomainsLocked(ctx, tenantName, func(tenant *Tenant) error {
		return c.reconcileTenantDomainRouting(ctx, tenant, removedAliases...)
	})
	if err != nil {
		return err
	}
	if !changed {
		return nil
	}
	c.logger.DebugContext(ctx, "Updated organization domain routing",
		slog.String("organization", tenantName),
		slog.Int("domain_count", len(tenant.Domains)),
	)
	return nil
}

func (c *Client) putTenant(ctx context.Context, tenant *Tenant) error {
	kcOrg := toKeycloakOrganization(tenant)
	path := fmt.Sprintf("/admin/realms/%s/organizations/%s", c.realmName, url.PathEscape(tenant.ID))
	response, err := c.httpClient.DoRequest(ctx, http.MethodPut, path, kcOrg)
	if err != nil {
		return fmt.Errorf("failed to update organization: %w", err)
	}
	response.Body.Close()
	return nil
}

func applyOrganizationDomainRouting(
	domains []TenantDomain, providers []*IdentityProvider, removedAliases ...string,
) {
	linkedAliases := make(map[string]struct{}, len(providers))
	enabledAliases := make(map[string]struct{}, len(providers))
	for _, provider := range providers {
		if provider == nil || provider.Alias == "" {
			continue
		}
		linkedAliases[provider.Alias] = struct{}{}
		if provider.Enabled {
			enabledAliases[provider.Alias] = struct{}{}
		}
	}

	soleEnabledAlias := ""
	if len(enabledAliases) == 1 {
		for alias := range enabledAliases {
			soleEnabledAlias = alias
		}
	}

	for i := range domains {
		currentAlias := domains[i].IdentityProviderAlias
		_, isLinked := linkedAliases[currentAlias]
		isRemoved := slices.Contains(removedAliases, currentAlias)

		switch {
		case currentAlias == "", isRemoved, isLinked:
			// OSAC owns routes to linked or just-removed providers. Assign the sole
			// enabled provider when one exists; otherwise clear the route.
			if soleEnabledAlias != "" {
				domains[i].IdentityProviderAlias = soleEnabledAlias
				domains[i].AutoRedirect = true
			} else {
				domains[i].IdentityProviderAlias = ""
				domains[i].AutoRedirect = false
			}
		default:
			// Preserve externally managed per-domain choices.
		}
	}
}

// DeleteTenant deletes a tenant (Keycloak organization in the configured realm) by name.
func (c *Client) DeleteTenant(ctx context.Context, tenantName string) error {
	return c.withOrganizationLock(ctx, tenantName, func() error {
		breakGlassUsername := BreakGlassUsername(tenantName)
		if err := c.deleteBreakGlassAccount(ctx, tenantName, breakGlassUsername); err != nil {
			return fmt.Errorf("failed to delete break-glass account: %w", err)
		}

		org, err := c.GetTenant(ctx, tenantName)
		if err != nil {
			if _, ok := errors.AsType[*ErrNotFound](err); ok {
				return nil
			}
			return fmt.Errorf("failed to get organization: %w", err)
		}
		response, err := c.httpClient.DoRequest(ctx, http.MethodDelete, fmt.Sprintf("/admin/realms/%s/organizations/%s", c.realmName, org.ID), nil)
		if err != nil {
			return fmt.Errorf("failed to delete organization: %w", err)
		}
		defer response.Body.Close()

		return nil
	})
}

func (c *Client) AddUserToOrganization(ctx context.Context, tenantName string, userID string) error {
	org, err := c.GetTenant(ctx, tenantName)
	if err != nil {
		return fmt.Errorf("failed to get organization: %w", err)
	}
	path := fmt.Sprintf("/admin/realms/%s/organizations/%s/members", c.realmName, org.ID)
	response, err := c.httpClient.DoRequest(ctx, http.MethodPost, path, userID)
	if err != nil {
		if isConflictError(err) {
			return nil
		}
		return fmt.Errorf("failed to add user to organization: %w", err)
	}
	defer response.Body.Close()
	return nil
}

func (c *Client) CreateUserInRealm(ctx context.Context, user *User) (*User, error) {
	kcUser := toKeycloakUser(user)
	response, err := c.httpClient.DoRequest(ctx, http.MethodPost, fmt.Sprintf("/admin/realms/%s/users", c.realmName), kcUser)
	if err != nil {
		if isConflictError(err) {
			existing, lookupErr := c.getUserByUsername(ctx, user.Username)
			if lookupErr != nil || existing == nil {
				return nil, fmt.Errorf("user %q already exists but failed to look up: %w", user.Username, errors.Join(err, lookupErr))
			}
			return existing, nil
		}
		return nil, fmt.Errorf("failed to create user: %w", err)
	}
	defer response.Body.Close()

	location := response.Header.Get("Location")
	if location == "" {
		return nil, fmt.Errorf("Location header not present in create user response") //nolint:staticcheck // ST1005: Location is an HTTP header name
	}

	// Extract the user ID from the Location header (e.g., "/admin/realms/osac/users/user-123" -> "user-123")
	parts := strings.Split(strings.TrimSuffix(location, "/"), "/")
	userID := parts[len(parts)-1]
	kcUser.ID = userID
	return fromKeycloakUser(kcUser), nil
}

// CreateUser creates a new user in the OSAC realm and adds them to an organization.
// Returns the created user with ID populated.
// If adding to the organization fails, the user is still created in the realm and can be
// added to the organization later using AddUserToOrganization.
func (c *Client) CreateUser(ctx context.Context, tenantName string, user *User) (*User, error) {
	// Step 1: Create user in the OSAC realm
	createdUser, err := c.CreateUserInRealm(ctx, user)
	if err != nil {
		return nil, err
	}

	// Step 2: Add user to the organization
	err = c.AddUserToOrganization(ctx, tenantName, createdUser.ID)
	if err != nil {
		c.logger.WarnContext(ctx, "User created but failed to add to organization",
			slog.String("user_id", createdUser.ID),
			slog.String("organization", tenantName),
			slog.Any("error", err),
		)
		return createdUser, fmt.Errorf("failed to add user to organization (user %s created in realm): %w", createdUser.ID, err)
	}

	return createdUser, nil
}

// GetUser retrieves a user by ID from the realm.
func (c *Client) GetUser(ctx context.Context, tenantName, userID string) (*User, error) {
	response, err := c.httpClient.DoRequest(ctx, http.MethodGet, fmt.Sprintf("/admin/realms/%s/users/%s", c.realmName, url.PathEscape(userID)), nil)
	if err != nil {
		return nil, fmt.Errorf("failed to get user: %w", err)
	}
	defer response.Body.Close()

	var kcUser keycloakUser
	if err = json.NewDecoder(response.Body).Decode(&kcUser); err != nil {
		return nil, fmt.Errorf("failed to decode user response: %w", err)
	}
	return fromKeycloakUser(&kcUser), nil
}

// ListUsers lists all users (members) in an organization.
func (c *Client) ListUsers(ctx context.Context, tenantName string) ([]*User, error) {
	var allUsers []*User
	const maxPerPage = 100
	first := 0

	// Fetches all pages to ensure no users are missed due to Keycloak's pagination.
	for {
		// Check if context is cancelled before making the next API call
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		// Fetch one page of organization members
		path := fmt.Sprintf("/admin/realms/%s/organizations/%s/members?first=%d&max=%d",
			c.realmName,
			url.PathEscape(tenantName), first, maxPerPage)

		response, err := c.httpClient.DoRequest(ctx, http.MethodGet, path, nil)
		if err != nil {
			return nil, fmt.Errorf("failed to list organization members: %w", err)
		}

		var kcUsers []keycloakUser
		err = json.NewDecoder(response.Body).Decode(&kcUsers)
		response.Body.Close()

		if err != nil {
			return nil, fmt.Errorf("failed to decode organization members response: %w", err)
		}

		// Convert and append this page
		for _, kcUser := range kcUsers {
			allUsers = append(allUsers, fromKeycloakUser(&kcUser))
		}

		// If we got fewer than max, we've reached the last page
		if len(kcUsers) < maxPerPage {
			break
		}

		// Move to next page
		first += maxPerPage
	}

	return allUsers, nil
}

// DeleteUserFromOrganization removes a user (member) from an organization.
func (c *Client) DeleteUserFromOrganization(ctx context.Context, tenantName, userID string) error {
	response, err := c.httpClient.DoRequest(ctx, http.MethodDelete, fmt.Sprintf("/admin/realms/%s/organizations/%s/members/%s", c.realmName, url.PathEscape(tenantName), url.PathEscape(userID)), nil)
	if err != nil {
		var apiErr *apiclient.APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
			return fmt.Errorf("user %q not found in organization %q: %w", userID, tenantName, err)
		}
		return fmt.Errorf("failed to remove user %q from organization %q: %w", userID, tenantName, err)
	}
	defer response.Body.Close()
	return nil
}

// isMissing reports whether Keycloak says that a user or a role doesn't exist. OSAC uses a single realm, so its absence
// also confirms that the account is gone. Unknown routes and proxy 404s don't count.
func isMissing(err error) bool {
	apiErr, ok := errors.AsType[*apiclient.APIError](err)
	if !ok || apiErr.StatusCode != http.StatusNotFound {
		return false
	}
	var body struct {
		Error string `json:"error"`
	}
	if json.Unmarshal([]byte(apiErr.Body), &body) != nil {
		return false
	}
	switch body.Error {
	case "User not found", "Realm not found.", "Role not found", "Could not find role":
		return true
	default:
		return false
	}
}

// DeleteUserFromRealm deletes a realm user if it still exists.
func (c *Client) DeleteUserFromRealm(ctx context.Context, userID string) error {
	response, err := c.httpClient.DoRequest(ctx, http.MethodDelete, fmt.Sprintf("/admin/realms/%s/users/%s", c.realmName, url.PathEscape(userID)), nil)
	if err != nil {
		if isMissing(err) {
			return nil
		}
		return fmt.Errorf("failed to delete user %q from realm: %w", userID, err)
	}
	defer response.Body.Close()
	return nil
}

// DeleteUser deletes a user by ID from the realm.
// Note: Deleting a user from the realm automatically removes them from all organizations,
// so there's no need to explicitly remove them from the organization first.
func (c *Client) DeleteUser(ctx context.Context, tenantName, userID string) error {
	return c.DeleteUserFromRealm(ctx, userID)
}

// ListTenantRoles lists all tenant-level roles.
// Note: Organizations in Keycloak don't have their own roles - they use realm roles.
func (c *Client) ListTenantRoles(ctx context.Context, tenantName string) ([]*Role, error) {
	// TODO: implement function
	return nil, nil
}

// ListClientRoles lists all roles for a specific client.
//
// The clientID parameter accepts either format for convenience:
//   - Human-readable clientId: "realm-management", "account", "my-app"
//   - Internal UUID: "a1b2c3d4-e5f6-7890-abcd-ef1234567890"
func (c *Client) ListClientRoles(ctx context.Context, tenantName, clientID string) ([]*Role, error) {
	// Resolve to internal UUID
	internalID, err := c.GetRealmClientByClientID(ctx, clientID, c.realmName)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve client ID: %w", err)
	}

	response, err := c.httpClient.DoRequest(ctx, http.MethodGet, fmt.Sprintf("/admin/realms/%s/clients/%s/roles", c.realmName, url.PathEscape(internalID)), nil)
	if err != nil {
		return nil, fmt.Errorf("failed to list client roles: %w", err)
	}
	defer response.Body.Close()

	var kcRoles []keycloakRole
	if err = json.NewDecoder(response.Body).Decode(&kcRoles); err != nil {
		return nil, fmt.Errorf("failed to decode client roles response: %w", err)
	}

	roles := make([]*Role, len(kcRoles))
	for i, kcRole := range kcRoles {
		roles[i] = fromKeycloakRole(&kcRole)
	}
	return roles, nil
}

// AssignTenantRolesToUser adds tenant-level roles to a user. It returns ErrNotFound if the user or a role doesn't exist.
func (c *Client) AssignTenantRolesToUser(ctx context.Context, tenantName, userID string, roles []*Role) (err error) {
	defer func() {
		if isMissing(err) {
			err = fmt.Errorf("%w: %w", &ErrNotFound{Kind: "user or role"}, err)
		}
	}()

	// Fetch full role objects from Keycloak to get their IDs
	kcRoles, err := c.fetchAndConvertRealmRoles(ctx, roles)
	if err != nil {
		return err
	}

	response, err := c.httpClient.DoRequest(ctx, http.MethodPost, fmt.Sprintf("/admin/realms/%s/users/%s/role-mappings/realm", c.realmName, url.PathEscape(userID)), kcRoles)
	if err != nil {
		return fmt.Errorf("failed to assign realm roles to user: %w", err)
	}
	defer response.Body.Close()
	return nil
}

// AssignClientRolesToUser adds client-level roles to a user.
//
// The clientID parameter accepts either format:
//   - Human-readable clientId: "realm-management", "account", "my-app"
//   - Internal UUID: "a1b2c3d4-e5f6-7890-abcd-ef1234567890"
func (c *Client) AssignClientRolesToUser(ctx context.Context, tenantName, userID, clientID string, roles []*Role) error {
	// Resolve to internal UUID
	internalID, err := c.GetRealmClientByClientID(ctx, clientID, c.realmName)
	if err != nil {
		return fmt.Errorf("failed to resolve client ID: %w", err)
	}

	kcRoles := c.convertRolesToKeycloak(roles)

	response, err := c.httpClient.DoRequest(ctx, http.MethodPost, fmt.Sprintf("/admin/realms/%s/users/%s/role-mappings/clients/%s", c.realmName, url.PathEscape(userID), url.PathEscape(internalID)), kcRoles)
	if err != nil {
		return fmt.Errorf("failed to assign client roles to user: %w", err)
	}
	defer response.Body.Close()
	return nil
}

// RemoveTenantRolesFromUser removes tenant-level roles from a user. It isn't an error if the user or a role doesn't exist.
func (c *Client) RemoveTenantRolesFromUser(ctx context.Context, tenantName, userID string, roles []*Role) (err error) {
	defer func() {
		if isMissing(err) {
			err = nil
		}
	}()

	// Fetch full role objects from Keycloak to get their IDs
	kcRoles, err := c.fetchAndConvertRealmRoles(ctx, roles)
	if err != nil {
		return err
	}

	response, err := c.httpClient.DoRequest(ctx, http.MethodDelete, fmt.Sprintf("/admin/realms/%s/users/%s/role-mappings/realm", c.realmName, url.PathEscape(userID)), kcRoles)
	if err != nil {
		return fmt.Errorf("failed to remove realm roles from user: %w", err)
	}
	defer response.Body.Close()
	return nil
}

// RemoveRealmRolesFromUser removes realm-level roles from a user.
func (c *Client) RemoveRealmRolesFromUser(ctx context.Context, userID string, roles []*Role) error {
	kcRoles := c.convertRolesToKeycloak(roles)

	response, err := c.httpClient.DoRequest(ctx, http.MethodDelete, fmt.Sprintf("/admin/realms/%s/users/%s/role-mappings/realm", c.realmName, url.PathEscape(userID)), kcRoles)
	if err != nil {
		return fmt.Errorf("failed to remove realm roles from user: %w", err)
	}
	defer response.Body.Close()
	return nil
}

// RemoveClientRolesFromUser removes client-level roles from a user.
//
// The clientID parameter accepts either format:
//   - Human-readable clientId: "realm-management", "account", "my-app"
//   - Internal UUID: "a1b2c3d4-e5f6-7890-abcd-ef1234567890"
func (c *Client) RemoveClientRolesFromUser(ctx context.Context, tenantName, userID, clientID string, roles []*Role) error {
	// Resolve to internal UUID
	internalID, err := c.GetRealmClientByClientID(ctx, clientID, c.realmName)
	if err != nil {
		return fmt.Errorf("failed to resolve client ID: %w", err)
	}

	kcRoles := c.convertRolesToKeycloak(roles)

	response, err := c.httpClient.DoRequest(ctx, http.MethodDelete, fmt.Sprintf("/admin/realms/%s/users/%s/role-mappings/clients/%s", c.realmName, url.PathEscape(userID), url.PathEscape(internalID)), kcRoles)
	if err != nil {
		return fmt.Errorf("failed to remove client roles from user: %w", err)
	}
	defer response.Body.Close()
	return nil
}

// GetUserTenantRoles gets the tenant-level roles assigned to a user.
func (c *Client) GetUserTenantRoles(ctx context.Context, tenantName, userID string) ([]*Role, error) {
	// TODO: implement function
	return nil, nil
}

// GetUserClientRoles gets the client-level roles assigned to a user.
//
// The clientID parameter accepts either format:
//   - Human-readable clientId: "realm-management", "account", "my-app"
//   - Internal UUID: "a1b2c3d4-e5f6-7890-abcd-ef1234567890"
func (c *Client) GetUserClientRoles(ctx context.Context, tenantName, userID, clientID string) ([]*Role, error) {
	// Resolve to internal UUID
	internalID, err := c.GetRealmClientByClientID(ctx, clientID, c.realmName)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve client ID: %w", err)
	}

	response, err := c.httpClient.DoRequest(ctx, http.MethodGet, fmt.Sprintf("/admin/realms/%s/users/%s/role-mappings/clients/%s", c.realmName, url.PathEscape(userID), url.PathEscape(internalID)), nil)
	if err != nil {
		return nil, fmt.Errorf("failed to get user client roles: %w", err)
	}
	defer response.Body.Close()

	var kcRoles []keycloakRole
	if err = json.NewDecoder(response.Body).Decode(&kcRoles); err != nil {
		return nil, fmt.Errorf("failed to decode user client roles response: %w", err)
	}

	roles := make([]*Role, len(kcRoles))
	for i, kcRole := range kcRoles {
		roles[i] = fromKeycloakRole(&kcRole)
	}
	return roles, nil
}

// GetRealmClientByClientID resolves a client identifier to its internal UUID.
//
// The clientID parameter accepts either format:
//   - Human-readable clientId: "realm-management", "account", "my-app"
//   - Internal UUID: "a1b2c3d4-e5f6-7890-abcd-ef1234567890"
//
// The method first checks if clientID is a valid UUID. If so, it returns it immediately
// (no API call needed).
//
// This is needed because Keycloak's role-mapping API endpoints require the internal UUID,
// but we use the human-readable clientId "realm-management".
//
// Example:
//
//	uuid, err := client.GetRealmClientByClientID(ctx, "realm-management", "osac")
//
// "realm-management" is the human-readable clientId
// "osac" is the realm name
//
//	// Returns: "a1b2c3d4-e5f6-7890-..." (internal UUID)
func (c *Client) GetRealmClientByClientID(ctx context.Context, clientID, realmName string) (string, error) {
	// Check if clientID is already a valid UUID (internal ID)
	// If so, return it immediately without making an API call
	if _, err := uuid.Parse(clientID); err == nil {
		return clientID, nil
	}

	// For realm-management client, use the cached client ID if available
	if clientID == realmManagementClientID {
		if c.realmManagementClientID != "" {
			return c.realmManagementClientID, nil
		}
	}

	// Look up the client UUID via API
	response, err := c.httpClient.DoRequest(ctx, http.MethodGet, fmt.Sprintf("/admin/realms/%s/clients?clientId=%s", realmName, url.QueryEscape(clientID)), nil)
	if err != nil {
		return "", fmt.Errorf("failed to get client by clientId: %w", err)
	}
	defer response.Body.Close()

	var kcClients []keycloakClient
	if err = json.NewDecoder(response.Body).Decode(&kcClients); err != nil {
		return "", fmt.Errorf("failed to decode clients response: %w", err)
	}

	if len(kcClients) == 0 {
		return "", fmt.Errorf("client %q not found", clientID)
	}

	internalUUID := kcClients[0].ID
	// For realm-management client, cache the client ID if not already cached
	if clientID == realmManagementClientID {
		c.realmManagementClientID = internalUUID
	}
	return internalUUID, nil
}

// AssignTenantAdminPermissions grants administrative access to a tenant for the specified user.
//
// For Keycloak, this assigns organization-level admin roles to the user.
func (c *Client) AssignTenantAdminPermissions(ctx context.Context, tenantName, userID string) error {
	// TODO: implement function
	return nil
}

func (c *Client) GetRealmRole(ctx context.Context, roleName string) (*Role, error) {
	response, err := c.httpClient.DoRequest(ctx, http.MethodGet, fmt.Sprintf("/admin/realms/%s/roles/%s", c.realmName, url.PathEscape(roleName)), nil)
	if err != nil {
		return nil, fmt.Errorf("failed to get role: %w", err)
	}
	defer response.Body.Close()
	var kcRole keycloakRole
	if err = json.NewDecoder(response.Body).Decode(&kcRole); err != nil {
		return nil, fmt.Errorf("failed to decode role response: %w", err)
	}
	return fromKeycloakRole(&kcRole), nil
}

// GetUserByUsername implements the Client interface method.
// Note: tenantName is accepted for interface compatibility but not used in the Keycloak implementation
// since users in Keycloak are realm-scoped, not organization-scoped.
func (c *Client) GetUserByUsername(ctx context.Context, tenantName, username string) (*User, error) {
	return c.getUserByUsername(ctx, username)
}

// getUserByUsername retrieves a user by username from the realm.
// Returns nil if the user is not found.
func (c *Client) getUserByUsername(ctx context.Context, username string) (*User, error) {
	query := url.Values{}
	query.Add("username", username)
	query.Add("exact", "true")
	path := fmt.Sprintf("/admin/realms/%s/users?%s", c.realmName, query.Encode())

	response, err := c.httpClient.DoRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to query user by username: %w", err)
	}
	defer response.Body.Close()

	var kcUsers []keycloakUser
	if err = json.NewDecoder(response.Body).Decode(&kcUsers); err != nil {
		return nil, fmt.Errorf("failed to decode user query response: %w", err)
	}

	if len(kcUsers) == 0 {
		// User not found - return nil without error
		return nil, nil
	}

	return fromKeycloakUser(&kcUsers[0]), nil
}

// deleteBreakGlassAccount is a Keycloak-specific helper that deletes the break-glass account.
// In Keycloak, the break-glass account belongs to the realm (not the organization),
// so it must be explicitly deleted and won't be cascade-deleted with the organization.
func (c *Client) deleteBreakGlassAccount(ctx context.Context, tenantName, breakGlassUsername string) error {
	// Query for the break-glass user by username
	user, err := c.getUserByUsername(ctx, breakGlassUsername)
	if err != nil {
		return fmt.Errorf("failed to get user by username: %w", err)
	}

	if user == nil {
		// Break-glass account not found - may have been already deleted
		// This is not an error, just return success
		return nil
	}

	// Delete the break-glass user
	err = c.DeleteUser(ctx, tenantName, user.ID)
	if err != nil {
		return fmt.Errorf("failed to delete break-glass user: %w", err)
	}

	return nil
}

// CreateIdentityProvider creates an identity provider for a specific organization.
// In Keycloak, this creates the IdP at realm level and links it to the organization.
func (c *Client) CreateIdentityProvider(ctx context.Context, tenantName string, idpProvider *IdentityProvider) (*IdentityProvider, error) {
	if idpProvider == nil {
		return nil, fmt.Errorf("identity provider is nil")
	}
	c.logger.InfoContext(ctx, "Creating identity provider",
		slog.String("realm", c.realmName),
		slog.String("organization", tenantName),
		slog.String("alias", idpProvider.Alias),
		slog.String("type", idpProvider.Type),
	)

	// Step 1: Create at realm level
	path := fmt.Sprintf("/admin/realms/%s/identity-provider/instances", url.PathEscape(c.realmName))
	kcIdp := toKeycloakIdentityProvider(idpProvider)

	response, err := c.httpClient.DoRequest(ctx, http.MethodPost, path, kcIdp)
	if err != nil {
		return nil, fmt.Errorf("failed to create identity provider: %w", err)
	}
	defer response.Body.Close()

	// Step 2: Link to organization
	err = c.linkIdentityProviderToOrganization(ctx, tenantName, idpProvider.Alias)
	if err != nil {
		// Try to clean up the realm-level IdP and any Organization-domain route
		// that may have been written before the link operation failed.
		cleanupErr := c.deleteIdentityProviderFromRealm(ctx, idpProvider.Alias)
		if cleanupErr != nil && !apiclient.IsNotFound(cleanupErr) {
			return nil, &ErrRollbackCleanup{Err: err, CleanupErr: cleanupErr}
		}
		if routingErr := c.EnsureTenantDomainRouting(ctx, tenantName, idpProvider.Alias); routingErr != nil {
			return nil, &ErrRollbackCleanup{Err: err, CleanupErr: routingErr}
		}
		return nil, fmt.Errorf("failed to link identity provider to organization: %w", err)
	}

	// Step 3: Configure the mapper after linking so the upsert can verify ownership and retry.
	if idpProvider.Type == "oidc" && idpProvider.GroupsClaim != "" {
		if err := c.createUpstreamGroupsMapper(ctx, idpProvider); err != nil {
			return nil, err
		}
	}

	// Step 4: Fetch and return (Keycloak returns empty body on creation)
	result, err := c.GetIdentityProvider(ctx, tenantName, idpProvider.Alias)
	if err != nil {
		// IdP was successfully created and linked - treat read failure as non-fatal
		c.logger.WarnContext(ctx, "Created identity provider but failed to fetch it back",
			slog.String("organization", tenantName),
			slog.String("alias", idpProvider.Alias),
			slog.String("error", err.Error()),
		)
		// Return a sanitized copy without sensitive Config data
		return &IdentityProvider{
			Alias:       idpProvider.Alias,
			DisplayName: idpProvider.DisplayName,
			Type:        idpProvider.Type,
			Enabled:     idpProvider.Enabled,
			Config:      nil, // Secrets are automatically filtered in GET responses
		}, nil
	}
	return result, nil
}

// UpdateIdentityProvider updates an existing identity provider at the realm level.
// In Keycloak, this replaces the full IdP representation using PUT.
func (c *Client) UpdateIdentityProvider(ctx context.Context, tenantName string, idpProvider *IdentityProvider) (*IdentityProvider, error) {
	if idpProvider == nil {
		return nil, fmt.Errorf("identity provider is nil")
	}
	c.logger.InfoContext(ctx, "Updating identity provider",
		slog.String("realm", c.realmName),
		slog.String("organization", tenantName),
		slog.String("alias", idpProvider.Alias),
		slog.String("type", idpProvider.Type),
	)

	path := fmt.Sprintf("/admin/realms/%s/identity-provider/instances/%s",
		url.PathEscape(c.realmName),
		url.PathEscape(idpProvider.Alias),
	)
	kcIdp := toKeycloakIdentityProvider(idpProvider)

	response, err := c.httpClient.DoRequest(ctx, http.MethodPut, path, kcIdp)
	if err != nil {
		return nil, fmt.Errorf("failed to update identity provider: %w", err)
	}
	if closeErr := response.Body.Close(); closeErr != nil {
		c.logger.WarnContext(ctx, "Failed to close update identity provider response body",
			slog.String("alias", idpProvider.Alias),
			slog.Any("error", closeErr),
		)
	}

	// Re-link to the organization after realm-level PUT.
	// Keycloak's PUT on realm-level instances may unlink the IdP from its organization.
	// The helper ignores only the harmless "already linked" 409 from its link POST;
	// membership and routing conflicts must reach the reconciler.
	err = c.linkIdentityProviderToOrganization(ctx, tenantName, idpProvider.Alias)
	if err != nil {
		return nil, fmt.Errorf("failed to re-link identity provider to organization after update: %w", err)
	}

	// Reconcile the groups mapper for OIDC providers.
	if idpProvider.Type == "oidc" {
		if err := c.updateUpstreamGroupsMapper(ctx, idpProvider); err != nil {
			return nil, err
		}
	}

	// Fetch and return the updated representation
	result, err := c.GetIdentityProvider(ctx, tenantName, idpProvider.Alias)
	if err != nil {
		// IdP was successfully updated - treat read failure as non-fatal
		c.logger.WarnContext(ctx, "Updated identity provider but failed to fetch it back",
			slog.String("organization", tenantName),
			slog.String("alias", idpProvider.Alias),
			slog.String("error", err.Error()),
		)
		return &IdentityProvider{
			Alias:       idpProvider.Alias,
			DisplayName: idpProvider.DisplayName,
			Type:        idpProvider.Type,
			Enabled:     idpProvider.Enabled,
			Config:      nil,
		}, nil
	}
	return result, nil
}

func (c *Client) createUpstreamGroupsMapper(ctx context.Context, provider *IdentityProvider) error {
	// Import the upstream claim as an attribute without changing any realm group memberships.
	mapper := keycloakIdentityProviderMapper{
		Name:                   upstreamGroupsMapperName,
		IdentityProviderAlias:  provider.Alias,
		IdentityProviderMapper: oidcAttributeImporter,
		Config: map[string]string{
			"claim":          c.upstreamGroupsClaim(provider),
			"user.attribute": "upstream_groups",
			"syncMode":       "FORCE",
		},
	}

	// Create the mapper on the new OIDC provider.
	response, err := c.httpClient.DoRequest(ctx, http.MethodPost, c.identityProviderMappersPath(provider.Alias), mapper)
	if err != nil {
		return fmt.Errorf("failed to create upstream groups mapper: %w", err)
	}
	defer c.closeGroupsMapperResponse(ctx, response, provider.Alias)
	return nil
}

func (c *Client) updateUpstreamGroupsMapper(ctx context.Context, provider *IdentityProvider) error {
	// Find the existing mapper for this provider.
	path := c.identityProviderMappersPath(provider.Alias)
	response, err := c.httpClient.DoRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return fmt.Errorf("failed to list identity provider mappers: %w", err)
	}
	defer c.closeGroupsMapperResponse(ctx, response, provider.Alias)
	var mappers []keycloakIdentityProviderMapper
	if err := json.NewDecoder(response.Body).Decode(&mappers); err != nil {
		return fmt.Errorf("failed to decode identity provider mappers: %w", err)
	}

	// Keep existing mappers in place when disabled so the next broker login clears stored groups.
	claim := c.upstreamGroupsClaim(provider)
	for _, mapper := range mappers {
		if mapper.Name != upstreamGroupsMapperName || mapper.IdentityProviderMapper != oidcAttributeImporter ||
			mapper.Config["user.attribute"] != "upstream_groups" {
			continue
		}
		if claim == "" {
			claim = disabledUpstreamGroupsClaim
		}
		if mapper.Config["claim"] == claim {
			return nil
		}
		mapper.Config["claim"] = claim
		result, err := c.httpClient.DoRequest(ctx, http.MethodPut, path+"/"+url.PathEscape(mapper.ID), mapper)
		if err != nil {
			return fmt.Errorf("failed to update upstream groups mapper: %w", err)
		}
		defer c.closeGroupsMapperResponse(ctx, result, provider.Alias)
		return nil
	}

	// Add a mapper only when the provider opts in to importing groups.
	if claim != "" {
		return c.createUpstreamGroupsMapper(ctx, provider)
	}
	return nil
}

func (c *Client) closeGroupsMapperResponse(ctx context.Context, response *http.Response, alias string) {
	if err := response.Body.Close(); err != nil {
		c.logger.WarnContext(
			ctx,
			"Failed to close upstream groups mapper response body",
			slog.String("alias", alias),
			slog.Any("error", err),
		)
	}
}

func (c *Client) identityProviderMappersPath(alias string) string {
	return fmt.Sprintf("/admin/realms/%s/identity-provider/instances/%s/mappers",
		url.PathEscape(c.realmName), url.PathEscape(alias))
}

func (c *Client) upstreamGroupsClaim(provider *IdentityProvider) string {
	// Keycloak interprets unescaped dots as path separators, but the API accepts a literal claim name.
	return strings.NewReplacer(`\`, `\\`, `.`, `\.`).Replace(provider.GroupsClaim)
}

// GetIdentityProvider retrieves an identity provider for a specific organization.
func (c *Client) GetIdentityProvider(ctx context.Context, tenantName, alias string) (*IdentityProvider, error) {
	c.logger.InfoContext(ctx, "Getting identity provider",
		slog.String("realm", c.realmName),
		slog.String("organization", tenantName),
		slog.String("alias", alias),
	)

	// Get the organization to obtain its ID
	org, err := c.GetTenant(ctx, tenantName)
	if err != nil {
		return nil, fmt.Errorf("failed to get organization: %w", err)
	}

	// Get the IdP from the organization endpoint
	path := fmt.Sprintf("/admin/realms/%s/organizations/%s/identity-providers/%s",
		url.PathEscape(c.realmName),
		url.PathEscape(org.ID),
		url.PathEscape(alias),
	)

	response, err := c.httpClient.DoRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to get identity provider: %w", err)
	}
	defer response.Body.Close()

	var kcIdp keycloakIdentityProvider
	if err := json.NewDecoder(response.Body).Decode(&kcIdp); err != nil {
		return nil, fmt.Errorf("failed to decode identity provider response: %w", err)
	}

	return fromKeycloakIdentityProvider(&kcIdp), nil
}

// DeleteIdentityProvider deletes the realm-level IdP. The caller remains responsible
// for separately repairing Organization-domain routing so that cleanup is retryable
// even after the realm IdP has already disappeared.
func (c *Client) DeleteIdentityProvider(ctx context.Context, tenantName, alias string) error {
	c.logger.InfoContext(ctx, "Deleting identity provider",
		slog.String("realm", c.realmName),
		slog.String("organization", tenantName),
		slog.String("alias", alias),
	)

	return c.deleteIdentityProviderFromRealm(ctx, alias)
}

// deleteIdentityProviderFromRealm is an internal helper that deletes at realm level.
func (c *Client) deleteIdentityProviderFromRealm(ctx context.Context, alias string) error {
	path := fmt.Sprintf("/admin/realms/%s/identity-provider/instances/%s",
		url.PathEscape(c.realmName),
		url.PathEscape(alias),
	)

	response, err := c.httpClient.DoRequest(ctx, http.MethodDelete, path, nil)
	if err != nil {
		return fmt.Errorf("failed to delete identity provider: %w", err)
	}
	defer response.Body.Close()

	return nil
}

// linkIdentityProviderToOrganization is an internal helper that links an IdP to an organization.
func (c *Client) linkIdentityProviderToOrganization(ctx context.Context, tenantName, alias string) error {
	return c.withOrganizationLock(ctx, tenantName, func() error {
		c.logger.InfoContext(ctx, "Linking identity provider to organization",
			slog.String("organization", tenantName),
			slog.String("alias", alias),
		)

		org, err := c.GetTenant(ctx, tenantName)
		if err != nil {
			return fmt.Errorf("failed to get organization: %w", err)
		}

		path := fmt.Sprintf("/admin/realms/%s/organizations/%s/identity-providers",
			url.PathEscape(c.realmName),
			url.PathEscape(org.ID),
		)

		response, err := c.httpClient.DoRequest(ctx, http.MethodPost, path, alias)
		if err != nil && !isConflictError(err) {
			return fmt.Errorf("failed to link identity provider to organization: %w", err)
		}
		if response != nil {
			defer response.Body.Close()
		}

		linkPath := fmt.Sprintf("%s/%s", path, url.PathEscape(alias))
		linkSettings := map[string]any{
			"autoMembership": true,
			"membershipType": "MANAGED",
		}
		linkResponse, err := c.httpClient.DoRequest(ctx, http.MethodPut, linkPath, linkSettings)
		if err != nil {
			if isConflictError(err) {
				return &ErrOrganizationConflict{Operation: "membership", Err: err}
			}
			return fmt.Errorf("failed to configure identity provider organization membership: %w", err)
		}
		defer func() {
			if err := linkResponse.Body.Close(); err != nil {
				c.logger.WarnContext(
					ctx,
					"Failed to close identity provider organization membership response",
					slog.String("organization", tenantName),
					slog.String("alias", alias),
					slog.Any("error", err),
				)
			}
		}()

		if err := c.ensureTenantDomainRoutingLocked(ctx, tenantName); err != nil {
			if isConflictError(err) {
				return &ErrOrganizationConflict{Operation: "routing", Err: err}
			}
			return fmt.Errorf("failed to configure organization domain routing: %w", err)
		}
		return nil
	})
}

// ListIdentityProviders lists all identity providers for a specific organization.
func (c *Client) ListIdentityProviders(ctx context.Context, tenantName string) ([]*IdentityProvider, error) {
	c.logger.InfoContext(ctx, "Listing organization identity providers",
		slog.String("organization", tenantName),
	)

	org, err := c.GetTenant(ctx, tenantName)
	if err != nil {
		return nil, fmt.Errorf("failed to get organization: %w", err)
	}
	return c.listIdentityProvidersForOrganization(ctx, org)
}

func (c *Client) listIdentityProvidersForOrganization(ctx context.Context, org *Tenant) ([]*IdentityProvider, error) {
	if org == nil {
		return nil, fmt.Errorf("organization is required")
	}

	path := fmt.Sprintf("/admin/realms/%s/organizations/%s/identity-providers",
		url.PathEscape(c.realmName),
		url.PathEscape(org.ID),
	)
	response, err := c.httpClient.DoRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to list organization identity providers: %w", err)
	}
	defer response.Body.Close()

	var kcIdps []keycloakIdentityProvider
	if err := json.NewDecoder(response.Body).Decode(&kcIdps); err != nil {
		return nil, fmt.Errorf("failed to decode organization identity providers response: %w", err)
	}

	idps := make([]*IdentityProvider, 0, len(kcIdps))
	for i := range kcIdps {
		idps = append(idps, fromKeycloakIdentityProvider(&kcIdps[i]))
	}

	c.logger.InfoContext(ctx, "Listed organization identity providers",
		slog.String("organization", org.Name),
		slog.Int("count", len(idps)),
	)
	return idps, nil
}

// Helper methods for role conversion

// fetchAndConvertRealmRoles fetches full realm role objects from Keycloak by name
// and converts them to keycloakRole format. This is needed when assigning/removing
// realm roles because Keycloak requires the full role representation including ID.
func (c *Client) fetchAndConvertRealmRoles(ctx context.Context, roles []*Role) ([]keycloakRole, error) {
	kcRoles := make([]keycloakRole, 0, len(roles))
	for _, role := range roles {
		domainRole, err := c.GetRealmRole(ctx, role.Name)
		if err != nil {
			return nil, fmt.Errorf("failed to get realm role %s: %w", role.Name, err)
		}
		kcRoles = append(kcRoles, *toKeycloakRole(domainRole))
	}
	return kcRoles, nil
}

// convertRolesToKeycloak converts domain Role objects to keycloakRole format.
// This is used when the caller already has complete role information (including ID).
func (c *Client) convertRolesToKeycloak(roles []*Role) []keycloakRole {
	kcRoles := make([]keycloakRole, len(roles))
	for i, role := range roles {
		kcRoles[i] = *toKeycloakRole(role)
	}
	return kcRoles
}

const (
	upstreamGroupsMapperName = "upstream-groups"
	oidcAttributeImporter    = "oidc-user-attribute-idp-mapper"

	// Keycloak drops blank mapper values. This path cannot match: the JWT's standard
	// issuer is not a custom claim, and UserInfo claim paths cannot end in a dot.
	disabledUpstreamGroupsClaim = "iss."
)
