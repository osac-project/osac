# Cloud Provider Admin Identity Configuration

This guide explains how a Cloud Provider Admin configures an external identity
provider (IdP) for the pre-existing `system` tenant and grants selected IdP
users Cloud Provider Admin permissions.

This workflow is different from [tenant identity and access](../tenant-identity-and-access-guide.md):

- The IdP is created in the `system` tenant.
- Users who authenticate through this IdP are provisioned in the system
  namespace.
- Authenticating through the IdP does not grant Cloud Provider Admin
  permissions by itself.
- A Cloud Provider Admin must explicitly assign the `cloud-provider-admin`
  role with a `RoleBinding`.

## Access model

The system-tenant IdP is an authentication source, not an authorization grant.
The effective flow is:

```text
Cloud Provider Admin creates system-tenant IdP
        |
        v
User authenticates through the IdP
        |
        v
OSAC creates or updates the user's system-namespace User record
        |
        v
Cloud Provider Admin creates a RoleBinding
        |
        v
User receives cloud-provider-admin permissions after refreshing the token
```

A user can therefore authenticate successfully and still receive `PERMISSION_DENIED`
for Cloud Provider Admin operations until the RoleBinding is ready.

The `system` tenant is reserved for system-level objects and is not visible to
regular tenant users. See the [authorization model](../../../fulfillment-service/docs/AUTH.md)
for the full tenancy and role rules.

## Bundled Keycloak administrator

The bundled Keycloak realm seeds an administrator in the `admins` group. On the
first eligible unary API call, Fulfillment creates or finds that administrator's
system User and ensures a `bootstrap-admin-<user-id>` RoleBinding in the `system` tenant.

Fulfillment uses the sole trusted OIDC issuer by default. If the gRPC server
trusts multiple issuers, set `--bootstrap-admin-issuer` to the Keycloak issuer
from `--grpc-authn-trusted-token-issuers` before the administrator's first API
request. If there is no issuer selected, Fulfillment logs a warning at startup
and skips bootstrap. Setting the issuer later allows the next eligible request
to backfill a binding for an administrator whose Fulfillment User already exists.

To revoke access for a bootstrapped administrator, remove the `admins` group
membership, delete the binding, and obtain a fresh token after the binding's
deletion has reconciled.

## Prerequisites

You need:

- an OIDC-capable external IdP;
- the OSAC CLI configured for the deployment;
- the IdP issuer, authorization URL, token URL, client ID, and client secret;
- the email domains associated with the provider tenant;
- the permission to create an `IdentityProvider` and `RoleBinding` in the
  `system` tenant.

The external IdP must be reachable by OSAC over HTTPS, and its redirect URI
must point to the OSAC broker endpoint. The exact broker hostname depends on
the deployment.

## Prerequisite: Register the tenant's email domains

Before configuring the IdP, register the email domains associated with the
provider tenant on the pre-existing `system` tenant. For a new installation,
set the installer value below before deploying OSAC:

```yaml
service:
  controller:
    cloudProviderAdminDomains:
      - example.com
      - corp.example.com
```

The fulfillment controller applies these domains during startup. It preserves
domains already present on the `system` tenant and adds only domains that are
missing. This setting initializes tenant routing; it does not create an IdP or
grant Cloud Provider Admin permissions. The IdP and its RoleBinding still need
to be configured below.

For an existing installation, or when adding a domain after installation,
update the tenant through `osac` before configuring the IdP. This is a
Fulfillment tenant update, not a Kubernetes `Tenant` resource change. OSAC uses
these domains to route a user's login to the appropriate identity provider. A
user whose email domain is not registered cannot be routed to this IdP.

Edit the `system` tenant:

```bash
osac edit tenant system
```

Set `spec.domains` to the complete list of domains that should be routed to
the provider's IdP:

```yaml
spec:
  domains:
    - example.com
    - corp.example.com
```

Domain values must be lowercase DNS hostnames with at least two labels, such
as `example.com` or `corp.example.com`. Domains must be globally unique across
OSAC tenants. Preserve any existing domains that should continue to route to
system-tenant IdPs; updating `spec.domains` replaces the complete domain list.

Verify the update before continuing:

```bash
osac get tenant system --output yaml
```

The domain users will include in their email addresses must appear in
`spec.domains` before they attempt to log in.

## 1. Create the IdP Client Secret

Store the client secret in the `system` tenant.
Use the same secret resource pattern documented in the [tenant IdP guide](../tenant-identity-and-access-guide.md#flow-4--configure-idp-oidc).

```bash
export CLIENT_SECRET_NAME=provider-oidc-client-secret

OIDC_CLIENT_SECRET="<client-secret>"
CLIENT_SECRET=$(printf "%s" "$OIDC_CLIENT_SECRET" | base64 -w 0)

osac create -f - <<EOF
"@type": type.googleapis.com/osac.private.v1.Secret
metadata:
  name: "${CLIENT_SECRET_NAME}"
  tenant: system
data:
  value: "${CLIENT_SECRET}"
type: SECRET_TYPE_VALUE
EOF

unset OIDC_CLIENT_SECRET CLIENT_SECRET
```

## 2. Create the IdP in the system tenant

```bash
export IDP_NAME=provider-oidc
export OIDC_ISSUER="https://idp.example.com/realms/provider"
export OIDC_AUTHORIZATION_URL="${OIDC_ISSUER}/protocol/openid-connect/auth"
export OIDC_TOKEN_URL="${OIDC_ISSUER}/protocol/openid-connect/token"
export OIDC_CLIENT_ID="osac-provider-admins"

osac create -f - <<EOF
"@type": type.googleapis.com/osac.public.v1.IdentityProvider
metadata:
  name: ${IDP_NAME}
  tenant: system
spec:
  enabled: true
  oidc:
    issuer: "${OIDC_ISSUER}"
    authorizationUrl: "${OIDC_AUTHORIZATION_URL}"
    tokenUrl: "${OIDC_TOKEN_URL}"
    clientId: "${OIDC_CLIENT_ID}"
    clientSecretSecret:
      name: ${CLIENT_SECRET_NAME}
EOF
```

Wait for the IdP to reach `READY` before asking users to sign in:

```bash
osac get identityprovider "${IDP_NAME}" --output yaml
```

**Expected output (ready IdP):**

```text
  message: 'Identity provider created successfully with alias: osac-system-oidc'
  phase: IDENTITY_PROVIDER_PHASE_READY
```

Confirm that the status reports `READY` and record the broker alias. If the
alias differs from the value used in the external IdP redirect URI, update the
external IdP client configuration before continuing.

## 3. Authenticate as a new user

After the first successful authenticated API request, OSAC creates the user's
User record in the `system` tenant.

Assign the `cloud-provider-admin` role to the external IdP user in the next step.

## 4. Assign the Cloud Provider Admin role


As an existing Cloud Provider Admin, list users and identify the newly
provisioned user's OSAC ID:

```bash
osac get users --tenant system
```

Record the user's OSAC UUID as `USER_ID`. Prefer the ID returned by the API,
not the external IdP username, because RoleBindings reference OSAC users.

Create a RoleBinding in the `system` tenant. The predefined role name is
`cloud-provider-admin`.

```bash
export USER_ID=<osac-user-uuid>

osac create -f - <<EOF
"@type": type.googleapis.com/osac.public.v1.RoleBinding
metadata:
  name: provider-admin-${USER_ID}
  tenant: system
spec:
  role:
    name: cloud-provider-admin
  users:
    - id: ${USER_ID}
EOF
```

Check the RoleBinding status:

```bash
osac get rolebinding "provider-admin-${USER_ID}" --output yaml
```

Continue only when the status is `ROLE_BINDING_STATE_READY`. A pending or
failed RoleBinding is not an effective permission grant.

## Revoke access

To remove Cloud Provider Admin permissions, delete the RoleBinding or remove
the user from its `spec.users` list:

```bash
osac delete rolebinding "provider-admin-${USER_ID}"
```

## Troubleshooting

| Symptom | Likely cause | Check |
|---|---|---|
| Login fails after the external IdP sign-in | Redirect URI or broker alias mismatch | Compare the external IdP callback URL with the OSAC IdP alias |
| IdP remains non-ready | Issuer, endpoint, network, TLS, or client configuration error | Inspect the IdentityProvider status message and verify OSAC-to-IdP HTTPS connectivity |
| User can log in but cannot perform provider-admin operations | No ready RoleBinding, or token was not refreshed | Check the system-tenant RoleBinding and obtain a new token |
| User is not listed in the system tenant | No qualifying authenticated API request completed, or provisioning failed | Inspect the authentication and fulfillment-service logs, then retry a normal API request |
| Access remains after revocation | Existing token still contains the role | Log out and obtain a fresh token; then check the RoleBinding status |

## Related documentation

- [Tenant identity and access guide](../tenant-identity-and-access-guide.md) — tenant-scoped IdPs and tenant-admin access.
- [Customer LDAP federation guide](../customer-ldap-federation-guide.md) — using an OIDC IdP backed by LDAP.
- [Fulfillment authorization model](../../../fulfillment-service/docs/AUTH.md) — roles, tenancy, and authorization behavior.
- [OSAC Keycloak configuration](../keycloak-configuration.md) — OSAC realm and broker configuration.
