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
	"github.com/osac-project/osac/fulfillment-service/internal/collections"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	k8sfiles "github.com/osac-project/osac/fulfillment-service/internal/kubernetes/files"
	"github.com/osac-project/osac/fulfillment-service/internal/serviceaccounts"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const grpcAuthzDefaultNamespace = "osac"

// EvaluatorBuilder configures authorization against live PostgreSQL Roles.
type EvaluatorBuilder struct {
	emergencyServiceAccounts []string
	serviceAccountResolver   ManagedServiceAccountResolver
	userRoleResolver         UserRoleResolver
	userRoleIssuer           string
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

// UserRoleResolver reads the live assignments for a verified broker identity.
type UserRoleResolver func(context.Context, []string, string, string) (map[string][]authz.RoleKey, error)

// AuthzDecision contains the result of an authorization evaluation.
type AuthzDecision struct {
	Allowed       bool
	Reason        string
	SubjectUser   string
	SubjectTenant string
	// PlatformScoped reports whether SubjectTenant was replaced with the system tenant.
	PlatformScoped bool
	// SubjectHomeTenant is the original home tenant for platform-scoped subjects.
	// An empty value means the home tenant is unknown when PlatformScoped is true.
	SubjectHomeTenant        string
	SubjectTenants           []string
	TenantAdminTenants       []string
	RestrictSharedVisibility bool
	ManagedServiceAccount    bool
	ServiceAccountName       string
	// ServiceAccountID is the resource ID of the authenticated managed service account.
	// It is empty for service accounts that aren't Fulfillment resources.
	ServiceAccountID string
	// TenantGrants carries the current permissions used to validate delegated Role mutations.
	TenantGrants                   map[string]*authz.Grants
	AllowSystemRoleBindingMutation bool
	BindingAdmin                   *BindingAdmin
}

// AuthContext holds verified token claims and authoritative request metadata.
type AuthContext struct {
	Issuer          string
	TokenSubject    string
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

// AuthorizationEvaluator evaluates RPCs and self-subject access reviews using
// the authenticated subject in context.
type AuthorizationEvaluator interface {
	Evaluate(ctx context.Context, authContext *AuthContext, method string) (*AuthzDecision, error)
}

// RoleEvaluator expands the current permission rules of assigned Roles.
type RoleEvaluator struct {
	emergencyServiceAccounts []string
	serviceAccountResolver   ManagedServiceAccountResolver
	userRoleResolver         UserRoleResolver
	userRoleIssuer           string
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

// SetUserRoleBindings configures the broker issuer and database lookup for User RoleBindings.
func (b *EvaluatorBuilder) SetUserRoleBindings(issuer string, resolver UserRoleResolver) *EvaluatorBuilder {
	b.userRoleIssuer = issuer
	b.userRoleResolver = resolver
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
		userRoleIssuer:           b.userRoleIssuer,
		userRoleResolver:         b.userRoleResolver,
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
	key    authz.RoleKey
	limit  authz.RoleKey
	tenant string
}

type authorizationSubject struct {
	*Subject
	decision            AuthzDecision
	roles               []roleAssignment
	usesUserAssignments bool
}

// allowsTargetTenant lets the handler check visibility for ID-based requests
// against the stored object. Requests without an ID use the supplied tenant.
func (s *authorizationSubject) allowsTargetTenant(identity *AuthContext) bool {
	return identity.ID != "" || identity.Tenant == "" || identity.Tenant == SharedTenant ||
		s.Tenants.Contains(identity.Tenant)
}

// Evaluate checks the authenticated subject against the current Role permissions.
// It preserves the caller identity and returns the current authorized tenant scope.
func (e *RoleEvaluator) Evaluate(ctx context.Context, identity *AuthContext, method string) (*AuthzDecision, error) {
	if identity == nil || method == "" {
		return nil, errors.New("authorization identity and method are mandatory")
	}
	caller, ok := SubjectFromContextOK(ctx)
	if !ok || caller == nil {
		return nil, errors.New("authenticated subject is mandatory")
	}
	subject := authorizationSubject{Subject: caller}
	decision := &subject.decision
	decision.SubjectUser = caller.User
	decision.SubjectTenant = caller.Tenant
	decision.PlatformScoped = caller.PlatformScoped
	decision.SubjectHomeTenant = caller.HomeTenant
	decision.ManagedServiceAccount = caller.ManagedServiceAccount
	decision.ServiceAccountName = caller.ServiceAccountName
	decision.ServiceAccountID = caller.ServiceAccountID
	if caller.Tenants.Universal() {
		decision.SubjectTenants = []string{"*"}
	} else {
		decision.SubjectTenants = caller.Tenants.Inclusions()
		slices.Sort(decision.SubjectTenants)
	}
	if caller.User == "" {
		return decision, nil
	}
	if err := e.assignRoles(ctx, &subject, identity, method); err != nil {
		return nil, err
	}
	return e.evaluateAssignments(ctx, identity, method, &subject)
}

// AllowsDelegatedAccount evaluates live, tenant-scoped account roles without
// replacing the authenticated human or issuing a service account credential.
func (e *RoleEvaluator) AllowsDelegatedAccount(ctx context.Context, account *serviceaccounts.AuthorizationIdentity, method string) (bool, error) {
	if account == nil || account.Tenant == "" || account.ID == "" || account.Tenant == SystemTenant || account.Tenant == SharedTenant {
		return false, nil
	}
	subject := &authorizationSubject{Subject: &Subject{Tenant: account.Tenant, Tenants: collections.NewSet(account.Tenant)}}
	workload, ok := serviceaccounts.WorkloadFor(method)
	if !ok {
		return false, nil
	}
	// Preserve the previous managed-account read ceiling. A general tenant
	// role must not implicitly opt in to new workloads or mutations.
	if workload.Read() && workload.RolePrefix == "compute-instance" {
		subject.addManagedRoles(account)
	}
	for _, binding := range account.Roles {
		if binding.Key.Tenant != SharedTenant || binding.Key.ID == "" || binding.Key.ID != serviceaccounts.WorkloadRoleID(binding.Name) {
			continue
		}
		if binding.Name == workload.RolePrefix+"-editor" || (workload.Read() && binding.Name == workload.RolePrefix+"-viewer") {
			subject.addRole(binding.Key.ID, SharedTenant)
		}
	}
	decision, err := e.evaluateAssignments(ctx, &AuthContext{Tenant: account.Tenant}, method, subject)
	return err == nil && decision.Allowed, err
}

func (e *RoleEvaluator) evaluateAssignments(ctx context.Context, identity *AuthContext, method string, subject *authorizationSubject) (*AuthzDecision, error) {
	decision := &subject.decision
	if len(subject.roles) == 0 {
		return decision, nil
	}
	if !subject.usesUserAssignments && !subject.allowsTargetTenant(identity) {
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
	if subject.usesUserAssignments {
		decision = subject.evaluateUserAssignments(identity, method, target, roles, expanded)
		if decision.BindingAdmin != nil && (identity.ClientID != "" || strings.HasPrefix(identity.Username, "service-account-")) {
			decision.BindingAdmin = nil
		}
		if decision.BindingAdmin != nil {
			decision.BindingAdmin.Issuer = e.userRoleIssuer
			decision.BindingAdmin.Subject = identity.TokenSubject
		}
		return decision, nil
	}

	for _, assignment := range subject.roles {
		if slices.Contains(expanded[assignment.key], target) &&
			(assignment.limit.ID == "" || slices.Contains(expanded[assignment.limit], target)) {
			decision.Allowed = true
			break
		}
	}
	return decision, nil
}

func (s *authorizationSubject) evaluateUserAssignments(identity *AuthContext, method, target string,
	roles map[authz.RoleKey][]*privatev1.PermissionRule, expanded map[authz.RoleKey][]string,
) *AuthzDecision {
	decision := &s.decision
	mutation := roleMutationMethods.Contains(method)
	systemRoleBindingMutation := slices.Contains(s.decision.SubjectTenants, SystemTenant) &&
		systemRoleBindingMutationMethods.Contains(method)
	binding := strings.HasPrefix(method, "/osac.public.v1.RoleBindings/") || strings.HasPrefix(method, "/osac.private.v1.RoleBindings/")
	allowedTenants := make(map[string]struct{})
	for _, assignment := range s.roles {
		if !slices.Contains(expanded[assignment.key], target) || (assignment.limit.ID != "" && len(expanded[assignment.limit]) == 0) {
			continue
		}
		if privileged, handled := s.evaluatePrivilegedAssignment(
			mutation, systemRoleBindingMutation, assignment, expanded,
		); handled {
			if binding && assignment.tenant == SystemTenant && IsBuiltInHumanRole(assignment.key, CloudProviderAdminRole) {
				grants := &authz.Grants{Tenant: SystemTenant, Methods: expanded[assignment.key],
					Bindings: []authz.BindingGrant{{RoleID: assignment.key.ID, Rules: roles[assignment.key]}}}
				if canManageBindings(grants) {
					privileged.BindingAdmin = &BindingAdmin{Platform: grants}
				}
			}
			return privileged
		}
		allowedTenants[assignment.tenant] = struct{}{}
		if IsBuiltInHumanRole(assignment.key, TenantAdminRole) {
			decision.TenantAdminTenants = append(decision.TenantAdminTenants, assignment.tenant)
		}
	}
	_, targetAllowed := allowedTenants[identity.Tenant]
	_, sharedGrant := allowedTenants[SharedTenant]
	// Shared definitions are visible to callers with a read permission in their
	// own scope. Shared writes require an explicit grant in shared.
	read := strings.HasSuffix(method, "/Get") || strings.HasSuffix(method, "/List") || strings.HasSuffix(method, "/Watch")
	decision.RestrictSharedVisibility = !read && !sharedGrant && !mutation
	decision.Allowed = len(allowedTenants) > 0 &&
		(identity.ID != "" || identity.Tenant == "" || targetAllowed || (identity.Tenant == SharedTenant && read))
	delete(allowedTenants, "")
	decision.SubjectTenants = slices.Sorted(maps.Keys(allowedTenants))
	if !decision.Allowed || (!mutation && !binding) {
		return decision
	}
	if mutation && (identity.Tenant == SystemTenant || identity.Tenant == SharedTenant) && !decision.AllowSystemRoleBindingMutation {
		decision.Allowed = false
		return decision
	}
	s.collectAssignmentGrants(allowedTenants, mutation, binding, roles, expanded)
	return decision
}

// Only collect assignment ceilings for methods which need them. Reading a
// RoleBinding does not itself authorize visibility of account-use grants.
func (s *authorizationSubject) collectAssignmentGrants(allowedTenants map[string]struct{}, mutation, binding bool,
	roles map[authz.RoleKey][]*privatev1.PermissionRule, expanded map[authz.RoleKey][]string) {
	decision := &s.decision
	if mutation {
		previousGrants := decision.TenantGrants
		decision.TenantGrants = make(map[string]*authz.Grants, len(allowedTenants)+1)
		if systemGrant := previousGrants[SystemTenant]; systemGrant != nil {
			decision.TenantGrants[SystemTenant] = systemGrant
		}
	}
	for tenant := range allowedTenants {
		if tenant == SystemTenant || tenant == SharedTenant {
			continue
		}
		methods := make(map[string]struct{})
		grants := &authz.Grants{Tenant: tenant}
		for _, assignment := range s.roles {
			if assignment.tenant != tenant || len(expanded[assignment.key]) == 0 {
				continue
			}
			for _, granted := range expanded[assignment.key] {
				methods[granted] = struct{}{}
			}
			grants.Bindings = append(grants.Bindings, authz.BindingGrant{
				RoleID: assignment.key.ID, Rules: roles[assignment.key],
			})
		}
		grants.Methods = slices.Sorted(maps.Keys(methods))
		if mutation {
			decision.TenantGrants[tenant] = grants
		}
		if binding && canManageBindings(grants) {
			if decision.BindingAdmin == nil {
				decision.BindingAdmin = &BindingAdmin{Tenants: make(map[string]*authz.Grants)}
			}
			decision.BindingAdmin.Tenants[tenant] = grants
		}
	}
}

// BindingAdmin is the verified human's ordinary RoleBinding authority, never
// derived from delegated use. Only a live system admin binding is platform-wide.
type BindingAdmin struct {
	Issuer   string
	Subject  string
	Platform *authz.Grants
	Tenants  map[string]*authz.Grants
}

func canManageBindings(grants *authz.Grants) bool {
	for _, layer := range []string{"osac.public.v1.RoleBindings/", "osac.private.v1.RoleBindings/"} {
		if grants.Allows(layer+"Create") || grants.Allows(layer+"Update") || grants.Allows(layer+"Delete") {
			return true
		}
	}
	return false
}

func (s *authorizationSubject) evaluatePrivilegedAssignment(
	mutation, systemRoleBindingMutation bool,
	assignment roleAssignment,
	expanded map[authz.RoleKey][]string,
) (*AuthzDecision, bool) {
	platformAdmin := assignment.tenant == SystemTenant && IsBuiltInHumanRole(assignment.key, CloudProviderAdminRole)
	providerIDP := (!mutation || (systemRoleBindingMutation && assignment.tenant == SystemTenant)) &&
		IsBuiltInHumanRole(assignment.key, CloudProviderIDPManagerRole)
	if !platformAdmin && !providerIDP {
		return nil, false
	}
	if providerIDP && systemRoleBindingMutation && !platformAdmin {
		s.decision.Allowed = true
		s.decision.AllowSystemRoleBindingMutation = true
		s.decision.TenantGrants = map[string]*authz.Grants{
			SystemTenant: {Tenant: SystemTenant, Methods: expanded[assignment.key]},
		}
		return nil, false
	}
	s.decision.AllowSystemRoleBindingMutation = false
	s.decision.TenantGrants = nil
	s.usePlatformScope("")
	s.decision.Allowed = true
	return &s.decision, true
}
