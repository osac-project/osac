package auth

//go:generate mockgen -destination=authorization_evaluator_mock.go -package=auth . AuthorizationEvaluator

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"google.golang.org/protobuf/reflect/protoregistry"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/osac-project/osac/fulfillment-service/internal/authz"
	"github.com/osac-project/osac/fulfillment-service/internal/authz/catalog"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	k8sfiles "github.com/osac-project/osac/fulfillment-service/internal/kubernetes/files"
	"github.com/osac-project/osac/fulfillment-service/internal/serviceaccounts"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

const grpcAuthzDefaultNamespace = "osac"

// EvaluatorBuilder configures authorization against live PostgreSQL Roles.
type EvaluatorBuilder struct {
	emergencyServiceAccounts []string
	serviceAccountResolver   ManagedServiceAccountResolver
	roleLoader               RoleLoader
	permissionCatalog        *catalog.Catalog
	aapSecretReaderIssuer    string
}

// RoleLoader reads the live Roles with the specified IDs and owning tenants.
type RoleLoader func(context.Context, []authz.RoleKey) (map[authz.RoleKey][]*privatev1.PermissionRule, error)

// ManagedServiceAccountResolver loads current Fulfillment authorization state
// for a candidate managed service-account token.
type ManagedServiceAccountResolver func(
	ctx context.Context,
	clientID string,
	tenant string,
) (*serviceaccounts.AuthorizationIdentity, error)

// AuthzDecision contains the result of an authorization evaluation.
type AuthzDecision struct {
	Allowed               bool
	Reason                string
	SubjectUser           string
	SubjectTenant         string
	SubjectTenants        []string
	ManagedServiceAccount bool
	// TenantGrants carries the current permissions used to validate delegated Role mutations.
	TenantGrants map[string]*authz.Grants
}

// AuthContext holds verified token claims and authoritative request metadata.
type AuthContext struct {
	Issuer          string
	AuthorizedParty string
	ClientID        string
	Audiences       []string

	// AuthMethod indicates the authentication method: "jwt" or "serviceaccount"
	AuthMethod string

	// Username is the authenticated user's name, extracted from preferred_username or username claim
	Username string

	// Groups contains the user's group memberships
	Groups []any

	// Organization contains the organization claim, which can be an array or object
	Organization any

	// RealmAccess is the realm access of the user's authentication
	RealmAccess map[string]any

	// The following fields describe the target resource.
	// Project name, currently only used for project membership authorization.
	Project string
	// ID is the identifier of the incoming request
	ID string
	// Tenant of the object requested by the incoming authorization request
	Tenant string
	// Name of the object requested by the incoming authorization request, currently only used for project operations.
	Name string

	// Managed service-account candidate claims are signed JWT inputs. Authorization
	// is granted only after resolving the client against current Fulfillment state.
	ManagedServiceAccountCandidate   bool
	ManagedServiceAccountClaimsValid bool
	ManagedServiceAccountClientID    string
	ManagedServiceAccountTenantClaim string
}

// NormalizeProjectNameForAuthorization converts the dot-separated project
// name used in object metadata to the slash-separated path used in project authorization groups.
func NormalizeProjectNameForAuthorization(name string) string {
	return strings.ReplaceAll(name, ".", "/")
}

// AuthorizationEvaluator evaluates both RPCs and self-subject access reviews.
type AuthorizationEvaluator interface {
	Evaluate(ctx context.Context, authContext *AuthContext, method string) (*AuthzDecision, error)
}

// RoleEvaluator expands the current permission rules of assigned Roles.
type RoleEvaluator struct {
	emergencyServiceAccounts []string
	serviceAccountResolver   ManagedServiceAccountResolver
	roleLoader               RoleLoader
	permissionCatalog        *catalog.Catalog
	aapSecretReaderIssuer    string
}

// NewEvaluator creates a new Evaluator that can be used to evaluate authorization decisions.
func NewEvaluator() *EvaluatorBuilder {
	return &EvaluatorBuilder{}
}

func (b *EvaluatorBuilder) AddEmergencyServiceAccounts(value []string) *EvaluatorBuilder {
	b.emergencyServiceAccounts = value
	return b
}

func (b *EvaluatorBuilder) SetManagedServiceAccountResolver(
	value ManagedServiceAccountResolver,
) *EvaluatorBuilder {
	b.serviceAccountResolver = value
	return b
}

// SetRolePermissions configures the loader and the catalog used to expand permission rules.
func (b *EvaluatorBuilder) SetRolePermissions(loader RoleLoader, permissionCatalog *catalog.Catalog) *EvaluatorBuilder {
	b.roleLoader = loader
	b.permissionCatalog = permissionCatalog
	return b
}

func (b *EvaluatorBuilder) SetAAPSecretReaderIssuer(value string) *EvaluatorBuilder {
	b.aapSecretReaderIssuer = value
	return b
}

// ResolveAAPSecretReaderIssuer selects a configured OIDC issuer for the reader
// grant. An empty result disables the grant when there is no unique default.
func ResolveAAPSecretReaderIssuer(trustedIssuers []string, configuredIssuer string) (string, error) {
	return resolveGrantIssuer(trustedIssuers, configuredIssuer, "AAP Secret reader")
}

// ResolveControllerOAuthIssuer selects the trusted issuer used by the
// osac-controller OAuth client. With no trusted issuer, the grant is disabled.
func ResolveControllerOAuthIssuer(trustedIssuers []string, configuredIssuer string) (string, error) {
	if len(trustedIssuers) == 0 && configuredIssuer == "" {
		return "", nil
	}
	issuer, err := resolveGrantIssuer(trustedIssuers, configuredIssuer, "controller OAuth")
	if err == nil && issuer == "" {
		err = errors.New("controller OAuth issuer must be configured when there is not exactly one trusted token issuer")
	}
	return issuer, err
}

func resolveGrantIssuer(trustedIssuers []string, configuredIssuer, grant string) (string, error) {
	issuer, err := resolveTrustedIssuer(trustedIssuers, configuredIssuer)
	if errors.Is(err, errIssuerNotTrusted) {
		return "", fmt.Errorf("%s %w", grant, err)
	}
	return issuer, err
}

var errIssuerNotTrusted = errors.New("issuer must be one of the trusted token issuers")

func resolveTrustedIssuer(trustedIssuers []string, configuredIssuer string) (string, error) {
	issuers := make(map[string]struct{}, len(trustedIssuers))
	for _, issuer := range trustedIssuers {
		normalized, err := normalizeIssuerURL(issuer)
		if err != nil {
			return "", fmt.Errorf("invalid trusted token issuer: %w", err)
		}
		issuers[normalized] = struct{}{}
	}
	if configuredIssuer == "" {
		if len(issuers) == 1 {
			for issuer := range issuers {
				return issuer, nil
			}
		}
		return "", nil
	}

	issuer, err := normalizeIssuerURL(configuredIssuer)
	if err != nil {
		return "", err
	}
	if _, ok := issuers[issuer]; !ok {
		return "", errIssuerNotTrusted
	}
	return issuer, nil
}

// Build creates the evaluator using the configured role loader and catalog.
func (b *EvaluatorBuilder) Build() (*RoleEvaluator, error) {
	emergency, err := buildEmergencyServiceAccounts(b.emergencyServiceAccounts)
	if err != nil {
		return nil, fmt.Errorf("failed to build emergency service accounts: %w", err)
	}
	loader := b.roleLoader
	if loader == nil {
		loader = database.LoadRolePermissions
	}
	permissions := b.permissionCatalog
	if permissions == nil {
		permissions, err = catalog.Build(protoregistry.GlobalFiles)
		if err != nil {
			return nil, err
		}
	}
	return &RoleEvaluator{
		emergencyServiceAccounts: emergency,
		serviceAccountResolver:   b.serviceAccountResolver,
		roleLoader:               loader,
		permissionCatalog:        permissions,
		aapSecretReaderIssuer:    b.aapSecretReaderIssuer,
	}, nil
}

func buildEmergencyServiceAccounts(emergencyServiceAccounts []string) ([]string, error) {
	var nsName string
	nsBytes, err := os.ReadFile(k8sfiles.ServiceAccountNamespace)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			nsName = grpcAuthzDefaultNamespace
		} else {
			return nil, fmt.Errorf(
				"failed to read Kubernetes namespace file '%s': %w",
				k8sfiles.ServiceAccountNamespace, err,
			)
		}
	} else {
		nsName = strings.TrimSpace(string(nsBytes))
		if nsName == "" {
			nsName = grpcAuthzDefaultNamespace
		}
	}

	// Validate and build the full Kubernetes service account names for the emergency accounts:
	accounts := make([]string, 0, len(emergencyServiceAccounts))
	for _, emergencyServiceAccount := range emergencyServiceAccounts {
		emergencyServiceAccount = strings.TrimSpace(emergencyServiceAccount)
		errs := validation.IsDNS1123Subdomain(emergencyServiceAccount)
		if len(errs) > 0 {
			return nil, fmt.Errorf(
				"emergency service account name '%s' is not a valid Kubernetes service account name",
				emergencyServiceAccount,
			)
		}

		emergencyServiceAccountName := fmt.Sprintf(
			"system:serviceaccount:%s:%s",
			nsName, emergencyServiceAccount,
		)
		accounts = append(accounts, emergencyServiceAccountName)
	}
	return accounts, nil
}

type roleAssignment struct {
	key   authz.RoleKey
	limit authz.RoleKey
}

type authorizationSubject struct {
	decision         AuthzDecision
	roles            []roleAssignment
	delegate         bool
	globalTenantRole authz.RoleKey
}

// deniesSystemIdentityProviderCreate prevents a tenant-scoped IdP manager from
// using a tenant-idp-manager grant to create a platform identity provider.
// Provider-wide IdP managers are intentionally allowed through this check.
func (s *authorizationSubject) deniesSystemIdentityProviderCreate(identity *AuthContext, method string) bool {
	if method != publicv1.IdentityProviders_Create_FullMethodName {
		return false
	}

	targetTenant := identity.Tenant
	if targetTenant == "" {
		targetTenant = defaultTenantForSubject(s.decision.SubjectTenants)
	}
	if targetTenant != SystemTenant {
		return false
	}

	hasTenantIDPManager := false
	hasProviderIDPManager := false
	for _, role := range s.roles {
		switch role.key.ID {
		case humanRoleIDs["tenant-idp-manager"], humanRoleIDs["tenant-admin"], managedIDPManagerLimitID:
			hasTenantIDPManager = true
		case humanRoleIDs[CloudProviderIDPManagerRole]:
			hasProviderIDPManager = true
		}
	}
	return hasTenantIDPManager && !hasProviderIDPManager
}

func defaultTenantForSubject(tenants []string) string {
	if slices.Contains(tenants, "*") {
		return SharedTenant
	}
	if len(tenants) == 0 {
		return ""
	}
	sorted := slices.Clone(tenants)
	slices.Sort(sorted)
	return sorted[0]
}

// allowsTargetTenant lets the handler check visibility for ID-based requests
// against the stored object. Requests without an ID use the supplied tenant.
func (s *authorizationSubject) allowsTargetTenant(identity *AuthContext) bool {
	return identity.ID != "" || identity.Tenant == "" || identity.Tenant == SharedTenant ||
		slices.Contains(s.decision.SubjectTenants, "*") || slices.Contains(s.decision.SubjectTenants, identity.Tenant)
}

// Evaluate reads and expands all applicable Roles in the caller's transaction.
func (e *RoleEvaluator) Evaluate(ctx context.Context, identity *AuthContext, method string) (*AuthzDecision, error) {
	if identity == nil || method == "" {
		return nil, errors.New("authorization identity and method are mandatory")
	}
	subject, err := e.assignRoles(ctx, identity, method)
	if err != nil {
		return nil, err
	}
	decision := &subject.decision
	if subject.deniesSystemIdentityProviderCreate(identity, method) {
		return decision, nil
	}
	if len(subject.roles) == 0 {
		return decision, nil
	}
	scopedMutation := subject.delegate && roleMutationMethods.Contains(method)
	canExpandTenantScope := !scopedMutation && subject.globalTenantRole.ID != ""
	outsideTenant := !subject.allowsTargetTenant(identity)
	if outsideTenant && !canExpandTenantScope {
		return decision, nil
	}

	keys := make(map[authz.RoleKey]struct{})
	for _, assignment := range subject.roles {
		keys[assignment.key] = struct{}{}
		if assignment.limit.ID != "" {
			keys[assignment.limit] = struct{}{}
		}
	}
	roles, err := e.roleLoader(ctx, slices.Collect(maps.Keys(keys)))
	if err != nil {
		return nil, fmt.Errorf("load Role permissions: %w", err)
	}
	expanded := make(map[authz.RoleKey][]string, len(roles))
	for key, rules := range roles {
		methods, err := authz.ExpandPermissionRules(e.permissionCatalog, rules)
		if err != nil {
			return nil, fmt.Errorf("expand Role %q: %w", key.ID, err)
		}
		expanded[key] = methods
	}

	target := strings.TrimPrefix(method, "/")
	// Only the provider-wide Role can expand visibility for this RPC. Role and
	// RoleBinding mutations still use the caller's tenant delegation grants.
	if canExpandTenantScope && slices.Contains(expanded[subject.globalTenantRole], target) {
		subject.usePlatformScope()
	} else if outsideTenant {
		return decision, nil
	}

	delegatedMethods := make(map[string]struct{})
	var delegationRules []authz.BindingGrant
	for _, assignment := range subject.roles {
		methods := expanded[assignment.key]
		if slices.Contains(methods, target) &&
			(assignment.limit.ID == "" || slices.Contains(expanded[assignment.limit], target)) {
			decision.Allowed = true
		}
		if scopedMutation && len(methods) > 0 {
			for _, granted := range methods {
				delegatedMethods[granted] = struct{}{}
			}
			delegationRules = append(delegationRules, authz.BindingGrant{RoleID: assignment.key.ID, Rules: roles[assignment.key]})
		}
	}
	if decision.Allowed && scopedMutation {
		if identity.Tenant == SharedTenant || identity.Tenant == SystemTenant {
			decision.Allowed = false
			return decision, nil
		}
		methods := slices.Sorted(maps.Keys(delegatedMethods))
		decision.TenantGrants = make(map[string]*authz.Grants, len(decision.SubjectTenants))
		for _, tenant := range decision.SubjectTenants {
			decision.TenantGrants[tenant] = &authz.Grants{Tenant: tenant, Methods: methods, Bindings: delegationRules}
		}
	}
	return decision, nil
}
