# Cloud Provider Admin Identity Configuration

This guide explains how a Cloud Provider Admin configures an external identity
provider (IdP) for the pre-existing `system` tenant and grants selected IdP
users Cloud Provider Admin permissions.

## Access model

Users sign in through the `system` tenant's IdP. An existing Cloud Provider
Admin grants provider-wide access by creating a `cloud-provider-admin`
RoleBinding in `system`.

## Bundled Keycloak administrator

Sign in with the bundled OSAC realm administrator and run
`osac get users --tenant system`. On the first API request, Fulfillment creates
the User and its `bootstrap-admin-<user-id>` RoleBinding when the token
qualifies: a human (non-client, non-service-account) JWT from the configured
bootstrap issuer whose groups include `admins` and whose audiences include
`osac-api`. A first request with a token that fails any of these checks creates
the User without the binding, and bootstrap is not retried on later requests.
See the
[issuer configuration](../../../fulfillment-service/docs/AUTH.md#6-trusted-token-issuers)
for deployments that trust multiple issuers.

If the Fulfillment User already exists, or bootstrap was skipped, an authorized
administrator must create the binding explicitly. To revoke bootstrap access,
delete the binding in `system` and remove the user's `admins` membership to end
bootstrap eligibility.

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

Before configuring the IdP, a Cloud Provider Admin must add the email domains
associated with the provider tenant to the pre-existing `system` tenant. OSAC
uses these domains to route a user's login to the appropriate identity
provider. A user whose email domain is not registered cannot be routed to this
IdP.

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

Sign in through the configured IdP and run `osac get clusters --tenant system`.
The first successful API request creates the User in `system`. Use separate
`osac --config` directories to keep the new user's and administrator's sessions.

## 4. Assign the Cloud Provider Admin role

As an existing Cloud Provider Admin, list users and identify the newly
provisioned user's OSAC ID:

```bash
osac get users --tenant system
```

Set `USER_ID` to the OSAC User ID returned by the API.

```bash
export USER_ID="<osac-user-uuid>"

osac create -f - <<EOF
"@type": type.googleapis.com/osac.public.v1.RoleBinding
metadata:
  name: provider-admin-${USER_ID}
  tenant: system
spec:
  role:
    name: cloud-provider-admin
    tenant: shared
  users:
    - id: ${USER_ID}
EOF
```

From the new administrator's existing session, verify provider access:

```bash
osac get users --tenant system
```

The grant takes effect on the next API request after the binding is saved.

## Revoke access

To remove Cloud Provider Admin permissions, delete the RoleBinding or remove
the user from its `spec.users` list:

```bash
osac delete rolebinding "provider-admin-${USER_ID}" --tenant system
```

Repeat `osac get users --tenant system` from the affected user's existing
session. Expect `PermissionDenied` once all applicable admin bindings are removed.

## Troubleshooting

| Symptom | Likely cause | Check |
|---|---|---|
| Login fails after the external IdP sign-in | Redirect URI or broker alias mismatch | Compare the external IdP callback URL with the OSAC IdP alias |
| IdP remains non-ready | Issuer, endpoint, network, TLS, or client configuration error | Inspect the IdentityProvider status message and verify OSAC-to-IdP HTTPS connectivity |
| User can log in but cannot perform provider-admin operations | Missing or incorrect RoleBinding | Check the binding in `system`, its shared Role, and the User ID |
| User is not listed in the system tenant | No qualifying authenticated API request completed, or provisioning failed | Inspect the authentication and fulfillment-service logs, then retry a normal API request |
| Access remains after revocation | Another binding still grants access | Check all bindings for the User in `system` |

## Related documentation

- [Tenant identity and access guide](../tenant-identity-and-access-guide.md) — tenant-scoped IdPs and tenant-admin access.
- [Customer LDAP federation guide](../customer-ldap-federation-guide.md) — using an OIDC IdP backed by LDAP.
- [Fulfillment authorization model](../../../fulfillment-service/docs/AUTH.md) — roles, tenancy, and authorization behavior.
- [OSAC Keycloak configuration](../keycloak-configuration.md) — OSAC realm and broker configuration.
