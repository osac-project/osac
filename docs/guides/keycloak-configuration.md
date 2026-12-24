# OSAC Keycloak Configuration

This guide documents the OSAC-specific Keycloak configuration: the "osac" realm,
required clients, custom scopes, group-based multi-tenancy, and how OSAC services
integrate with Keycloak. For general Keycloak installation and administration, see
the [Keycloak documentation](https://www.keycloak.org/documentation).

For the Keycloak client and OIDC settings needed by Vault or OpenBao, see the
[Secrets Management setup guide](installation/secrets-management-configuration.md).

## Table of Contents

- [Overview](#overview)
  - [Keycloak Version Requirement](#keycloak-version-requirement)
  - [Identity-provider ownership](#identity-provider-ownership)
- [OSAC Realm](#osac-realm)
  - [Clients](#clients)
  - [Client Scopes](#client-scopes)
  - [Groups and Multi-Tenancy](#groups-and-multi-tenancy)
  - [Realm Roles](#realm-roles)
- [Integration with OSAC Services](#integration-with-osac-services)
  - [Fulfillment Service Authentication](#fulfillment-service-authentication)
  - [Controller Credentials](#controller-credentials)
  - [CLI Authentication](#cli-authentication)
  - [Helm Values](#helm-values)
  - [Verification](#verification)
- [Deployment via Helm (default)](#deployment-via-helm-default)
  - [Helm Values](#helm-values-1)
  - [Admin Credentials](#admin-credentials)
  - [Realm Import (Helm)](#realm-import-helm)
  - [Upgrade (Helm)](#upgrade-helm)
- [Deployment via the Installer Prerequisites](#deployment-via-the-installer-prerequisites)
  - [Installation](#installation)
  - [Realm Import (Prerequisites)](#realm-import-prerequisites)
- [BYO Keycloak](#byo-keycloak)

---

## Overview

OSAC uses Keycloak as its identity provider for OAuth 2.0 / OpenID Connect
authentication. All OSAC services authenticate against a single realm named
`osac`. The realm defines:

- **Clients** for the CLI, controller, and admin tools
- **Client scopes** that add OSAC-specific claims (audience, username, groups) to tokens
- **Organizations** that map to OSAC tenants for multi-tenant isolation
- **Realm roles** for authorization (e.g., `tenant-admin`)

The `osac` realm sets `allowedProtocolMapperTypesForClientAdministrators` to
`oidc-hardcoded-claim-mapper,oidc-audience-mapper`. This allows the OSAC
service-account registration flow to use only the reviewed mapper types; it
does not enable unrestricted mapper creation.

The realm definition lives in the
[osac-installer](https://github.com/osac-project/osac) repository in two
copies that are always edited together: the `osac-infra` chart bundles the
deployment copy at `osac-installer/charts/osac-infra/files/realm.json`, and
the installer prerequisites keep their own copy at
`osac-installer/prerequisites/keycloak/service/files/realm.json`. Every
client edit lands in both. The `osac-aap-secret-reader` client and its
service-account user are the one sanctioned exception: they ship only in the
chart copy, because the Helm deployment path provisions the AAP secret
(`ensure_aap_reader_secret`) while the static prerequisites import does not.
The `Raw shipped realm equivalence` contract test enforces exactly this
difference.

### Keycloak Version Requirement

When OSAC manages tenant identity providers linked to Keycloak Organizations,
use **Keycloak 26.8.0 or later**. The fulfillment service sets
`kc.org.broker.login.hide-when-org-unknown` on managed identity providers so
Keycloak hides them when the submitted email does not resolve to an
organization. Keycloak versions before 26.8.0, including 26.7.0, do not apply
this setting and may show those providers for unmatched email domains.

The bundled installer currently uses Keycloak 26.8.4, as set in the
[infra chart values](../../osac-installer/charts/osac-infra/values.yaml). If you
disable bundled Keycloak or use a BYO Keycloak deployment, ensure the external
server meets the 26.8.0 minimum.

### Identity-provider ownership

Keycloak 26.8 supports linking one identity provider to multiple Organizations.
OSAC intentionally uses a narrower one-to-one model: each tenant-owned identity
provider has a tenant-specific alias and belongs to one Organization. OSAC
creates the provider at realm level, links it through the organization-scoped
endpoint, and removes the realm-level provider when the tenant deletes it. This
is safe only while aliases are not shared across Organizations; changing that
invariant requires organization-scoped unlinking instead of realm-level deletion.

OSAC also owns Organization-domain routes that are empty, point to a provider linked
to that Organization, or are being removed for an OSAC-managed provider during deletion
or rollback cleanup. When exactly one enabled linked provider exists, OSAC assigns that
provider and enables automatic routing; otherwise it clears the owned routes. Manual
per-domain choices among linked providers are therefore not preserved. Routes pointing
to providers outside the Organization are preserved.

### Trusted upstream email

OSAC-managed OIDC providers are treated as trusted sources for verified email
claims. The Fulfillment identity-provider reconciler sets Keycloak's top-level
`trustEmail: true` provider property, so brokered users do not enter an
email-verification flow that requires realm SMTP configuration. Only configure
an OIDC provider through this path when its issuer guarantees the email claim's
authenticity and verification status.

---

## OSAC Realm

Realm name: **`osac`**

### Clients

OSAC defines the application-specific clients below. Standard Keycloak clients
(`account`, `admin-cli`, `broker`, etc.) are also present with default settings.

| Client ID | Type | Auth Method | Purpose |
|-----------|------|-------------|---------|
| `osac-cli` | Public | Direct access grants (password flow) | CLI tool authentication for end users |
| `osac-ui` | Public | Standard flow (authorization code with PKCE) | Browser login for the OSAC web console |
| `osac-aap-secret-reader` | Confidential | Client credentials (service account) | AAP automation reading private Fulfillment Secrets |
| `osac-controller` | Confidential | Client credentials (service account) | Fulfillment controller → fulfillment API |
| `osac-notifications` | Confidential | Client credentials (service account) | Notifications service → fulfillment internal API |
| `osac-admin` | Confidential | Client credentials (service account) | Administrative operations |
| `osac-ui-backend` | Confidential | Client credentials (service account) | OSAC UI proxy (gRPC reflection and internal calls) |
| `osac-csi-driver` | Confidential | Client credentials (service account) | OSAC CSI driver → fulfillment service |

#### osac-cli

- **Public client** — no client secret required
- **Direct access grants enabled** — supports username/password login from the CLI
- **Redirect URI:** `http://localhost` (for local CLI callback)
- **Default scopes:** `groups`, `basic`, `username`, `organization`, `roles`, `osac-api`
- **Token claims:** username, group membership, `osac-api` audience

#### osac-controller

- **Confidential client** — requires a client secret
- **Service account enabled** — authenticates via client credentials grant
- **Service account username:** `service-account-osac-controller`
- **Client roles (realm-management):** `manage-realm`, `manage-users`, `view-realm`,
  `view-users`, `manage-identity-providers`, `view-identity-providers`
- **Default scopes:** standard Keycloak scopes plus `kc-admin-api` and `osac-api`

The controller's client secret is read from the `keycloak-client-secrets`
Secret in the `keycloak` namespace and stored in a Kubernetes Secret
(`fulfillment-controller-credentials`). The OPA authorization
policy expects the JWT `preferred_username` to be `service-account-osac-controller`.

#### osac-admin

- **Confidential client** — requires a client secret
- **Service account enabled** — authenticates via client credentials grant
- **Default scopes:** standard scopes plus `osac-api`
- **Token claims:** includes `osac-api` audience (required for API access)

### Client Scopes

Three custom client scopes add OSAC-specific claims to access tokens:

| Scope | Mapper Type | Claim | Description |
|-------|------------|-------|-------------|
| `osac-api` | Audience mapper | `aud: "osac-api"` | Adds the `osac-api` audience to access tokens. Required for the fulfillment API to accept the token. |
| `username` | User attribute mapper | `username` | Adds the user's username as a top-level claim in the token. |
| `groups` | Group membership mapper | `groups` | Adds the user's group memberships as an array claim. Used for tenant-scoped authorization. |

All three scopes are assigned as **default scopes** on the `osac-cli` client,
ensuring CLI tokens always contain these claims.

### Groups and Multi-Tenancy

OSAC maps Keycloak Organization to tenants. Each Organization represents a tenant, and users
are assigned to Keycloak Organization Groups to grant access to that tenant's resources.

| Organization | Purpose |
|-------|---------|
| `admins` | Platform administrators |
| `tenant1` | Test tenant 1 |
| `tenant2` | Test tenant 2 |
| `my_group` | Test group |
| `your_group` | Test group |

The `organization` claim in the JWT token carries the user's tenant memberships.
For regular tenant users, including Tenant Admins, the organizations in this
claim determine tenant scope. Cloud Provider Admins configured as platform
administrators are the only OSAC user persona with universal tenant scope
(`*`); the organization claim does not limit their visibility.

Regular tenant users, including tenant admins, can belong to only one tenant
Organization at a time. Cloud Provider Admins are the only users who may belong
to multiple tenant Organizations.

### Realm Roles

| Role | Description |
|------|-------------|
| `tenant-admin` | Grants elevated permissions within a tenant (e.g., managing users, creating resources) |
| `tenant-idp-manager` | Grants permission to manage identity providers within a tenant |
| `default-roles-my realm` | Composite role assigned to all users (includes `offline_access`, `uma_authorization`, `view-profile`, `manage-account`) |

---

## Integration with OSAC Services

### Fulfillment Service Authentication

The fulfillment service validates JWTs issued by Keycloak. It connects to
Keycloak using these configuration values:

| Setting | Value | Description |
|---------|-------|-------------|
| `auth.issuerUrl` | `https://keycloak.keycloak.svc.cluster.local/realms/osac` | OIDC issuer URL for token validation |
| `idp.provider` | `keycloak` | Identity provider type |
| `idp.url` | `https://keycloak.keycloak.svc.cluster.local` | Keycloak base URL for admin operations |

The fulfillment service fetches the OIDC discovery document from
`{issuerUrl}/.well-known/openid-configuration` to discover JWKS endpoints for
token signature verification.

### Controller Credentials

The fulfillment controller authenticates to the fulfillment API using the
`osac-controller` client's credentials:

```bash
# Read the client secret from the keycloak-client-secrets Secret
FC_CLIENT_SECRET=$(oc get secret keycloak-client-secrets -n keycloak \
  -o jsonpath='{.data.osac-controller}' | base64 -d)

[[ -n "${FC_CLIENT_SECRET}" ]] || {
  echo "ERROR: Could not read osac-controller from keycloak-client-secrets in keycloak" >&2
  exit 1
}

# Create the Kubernetes secret
oc create secret generic fulfillment-controller-credentials \
  --from-literal=client-id=osac-controller \
  --from-literal=client-secret="${FC_CLIENT_SECRET}" \
  -n ${NAMESPACE} --dry-run=client -o yaml | oc apply -f -
```

### CLI Authentication

The `osac` CLI authenticates using the `osac-cli` public client with the
password grant flow:

```bash
# The CLI prompts for username/password and obtains a token from:
# https://keycloak.keycloak.svc.cluster.local/realms/osac/protocol/openid-connect/token
osac login --username tenant1_admin
```

### Helm Values

Configure the fulfillment service Helm chart to point to Keycloak:

```yaml
service:
  auth:
    issuerUrl: https://keycloak.keycloak.svc.cluster.local/realms/osac
    controllerCredentials:
      secretName: fulfillment-controller-credentials
  idp:
    provider: keycloak
    url: https://keycloak.keycloak.svc.cluster.local
```

These values are set in `osac-installer/values/*/values.yaml` and passed
during `helm upgrade --install`.

### Verification

After deploying Keycloak and the fulfillment service, verify the integration:

```bash
# 1. Check the Keycloak realm is accessible
curl -sk https://keycloak.keycloak.svc.cluster.local/realms/osac \
  | jq .realm
# Expected: "osac"

# 2. Obtain a token using the CLI client
TOKEN=$(curl -sk \
  https://keycloak.keycloak.svc.cluster.local/realms/osac/protocol/openid-connect/token \
  -d "client_id=osac-cli" \
  -d "username=tenant1_admin" \
  -d "password=foobar" \
  -d "grant_type=password" | jq -r .access_token)

# 3. Inspect the token claims
echo $TOKEN | cut -d. -f2 | base64 -d 2>/dev/null | jq '{username, groups, aud}'
# Expected: username=tenant1_admin, groups=["/tenant1"], aud includes "osac-api"

# 4. Call the fulfillment API
curl -sk -H "Authorization: Bearer $TOKEN" \
  https://fulfillment-api-${NAMESPACE}.${DOMAIN}/v1/tenants
```

---

## Deployment via Helm (default)

Keycloak is deployed as part of the `osac-infra` Helm chart and is enabled by
default (`keycloak.enabled: true`). No OLM or operator is involved — Keycloak
runs as a standard Kubernetes `Deployment`.

### Helm Values

Key values in your `values.yaml`:

```yaml
keycloak:
  enabled: true
  hostname: keycloak.keycloak.svc.cluster.local  # Used as KC_HOSTNAME
  adminUsername: admin
  adminPassword: ""          # Generated randomly by init container (OSAC-2115)
  defaultUserPassword: ""    # Set on all test/demo users
  images:
    keycloak: quay.io/keycloak/keycloak:26.8.4
    postgres: quay.io/sclorg/postgresql-18-c10s:c10s
  route:
    hostname: ""             # External route hostname (optional)
```

Keycloak listens on HTTPS port `8001`. The `keycloak` Service maps port `443 → 8001`,
so internal callers use `https://keycloak.keycloak.svc.cluster.local`.

### Admin Credentials

The Helm chart creates a `keycloak-admin-credentials` Secret in the `keycloak`
namespace containing:

| Key | Description |
|-----|-------------|
| `admin-username` | Keycloak master realm admin username |
| `admin-password` | Randomly generated by init container on first install |
| `default-user-password` | Password set on all demo/test users |

To retrieve the admin password after deployment:

```bash
oc get secret keycloak-admin-credentials -n keycloak \
  -o jsonpath='{.data.admin-password}' | base64 -d
```

### Realm Import (Helm)

The realm is imported at startup via `--import-realm`. An init container
(`resolve-realm-secrets.sh`) runs first to inject randomized client secrets
into the realm.json before Keycloak starts. Keycloak skips the import when
the `osac` realm already exists, so upgrades never overwrite a live realm's
configuration.

The realm source is bundled in the chart at
`osac-installer/charts/osac-infra/files/realm.json`.

Bundled-realm changes that must reach existing installs are applied by
`osac-infra` reconcile hooks on every install and upgrade, not by
re-importing the realm — for example the `osac-api` client scope and the
`osac-notifications` client. Keycloak stays invisible to the OSAC
administrator: never edit a live realm through the Keycloak administration
console or CLI. Any other realm change goes through the chart — change both
bundled `realm.json` copies and add or extend a reconcile hook so existing
installs converge on the new state.

### Upgrade (Helm)

```bash
# Update keycloak.images.keycloak in the infra values file, then:
helm upgrade osac-infra charts/osac-infra/ -f values/<env>/infra.yaml -n osac-infra

# Rollback if needed
helm rollback osac-infra -n osac-infra
```

> **Note**: Keycloak uses Liquibase for database migrations — these run
> automatically on startup and are forward-only. Always back up the database
> before upgrading.

---

## Deployment via the Installer Prerequisites

> **Note**: This section covers the manifest-based Keycloak deployment in
> `osac-installer/prerequisites/keycloak/` — example manifests for development
> and testing environments. The default `osac-installer` deployment uses the
> Helm-managed Keycloak Deployment described above; if that is your setup,
> refer to the osac-installer chart documentation instead.

OSAC deploys Keycloak here as a plain Kubernetes `Deployment`
(`keycloak-service`) backed by a PostgreSQL `StatefulSet` — no operator and
no OLM are involved. This section summarizes the deployment; for full details
see the [osac-installer prerequisites](https://github.com/osac-project/osac/tree/main/osac-installer/prerequisites/keycloak).

### Installation

The database and service manifests issue their certificates with cert-manager
(the `keycloak-database-client`, `keycloak-database-server` and `keycloak-tls`
`Certificate`s reference the `default-ca` ClusterIssuer), so install
cert-manager, trust-manager and the CA Issuer first — steps 1–3 of the
[prerequisites README](https://github.com/osac-project/osac/blob/main/osac-installer/prerequisites/README.md).

Two inputs are yours to provide before applying. First, `OSAC_UI_URL` in
`prerequisites/keycloak/service/deployment.yaml`: it ships empty and the
realm resolver rejects an empty value, so the Deployment will not start
until you fill it in. The value is substituted into the `osac-ui` client's
`rootUrl`, `redirectUris` and `webOrigins`, must use `https` (except for the
local-development hosts `localhost`, `*.localhost` and `127.0.0.1`), and must
match the URL the browser actually uses — a mismatch fails login with
`Invalid parameter: redirect_uri`. Second, the `keycloak-admin-credentials`
Secret:

```bash
oc create secret generic keycloak-admin-credentials -n keycloak \
  --from-literal=admin-username=<your-admin-username> \
  --from-literal=admin-password=<your-admin-password> \
  --from-literal=default-user-password=<your-default-user-password>
```

The `keycloak-set-passwords` Job applied with `service/` later sets the
`default-user-password` on the realm's demo/test users once Keycloak is up.

Then apply the namespace, the ConfigMaps the manifests mount, the database
and the service, and wait for the rollout:

```bash
oc apply -f prerequisites/keycloak/namespace.yaml
oc create configmap keycloak-db-server-config \
    --from-file=server.conf=prerequisites/keycloak/database/files/server.conf \
    -n keycloak --dry-run=client -o yaml | oc apply -f -
oc create configmap keycloak-db-access-config \
    --from-file=access.conf=prerequisites/keycloak/database/files/access.conf \
    -n keycloak --dry-run=client -o yaml | oc apply -f -
oc create configmap keycloak-realm \
    --from-file=realm.json=prerequisites/keycloak/service/files/realm.json \
    -n keycloak --dry-run=client -o yaml | oc apply -f -
oc apply -f prerequisites/keycloak/database/ -n keycloak
oc apply -f prerequisites/keycloak/service/ -n keycloak
oc wait --for=condition=Available deployment/keycloak-service -n keycloak --timeout=600s
```

Keycloak listens on HTTPS port `8001`; the `keycloak` Service maps port
`443 → 8001` and the `keycloak` Route (TLS passthrough) exposes it, so
in-cluster callers use `https://keycloak.keycloak.svc.cluster.local` — the
same address as the Helm deployment. The Deployment pins the server image
(`quay.io/keycloak/keycloak:26.8.4`).

### Realm Import (Prerequisites)

The realm is imported at startup via `--import-realm`, exactly as in the
Helm deployment: the `resolve-realm-secrets` initContainer resolves the
`__OSAC_*__` placeholders in the `keycloak-realm` ConfigMap's `realm.json`,
creating the `keycloak-client-secrets` Secret with generated
`osac-controller`, `osac-admin`, `osac-csi-driver` and `osac-notifications`
client secrets on first run, and writes the resolved realm to the volume
Keycloak imports. Keycloak skips the import when the `osac` realm already
exists, so re-applying the manifests never overwrites a live realm's
configuration.

---

## BYO Keycloak

OSAC supports using an existing (Bring Your Own) Keycloak instance. Requirements:

1. **Create an "osac" realm** with the clients, scopes, and groups described above
2. **Configure the Helm values** to point to your Keycloak instance:

```yaml
service:
  auth:
    issuerUrl: https://your-keycloak.example.com/realms/osac
  idp:
    provider: keycloak
    url: https://your-keycloak.example.com
notifications:
  fulfillment:
    issuerUrl: https://your-keycloak.example.com/realms/osac
```

3. **Create the controller credentials secret** with the `osac-controller` client
   ID and secret from your realm
4. **Create the notifications client and its credentials secret.** The
   notifications service is always deployed, and with an external realm
   (`keycloak.enabled: false`) no `osac-infra` hook creates either. In your
   realm, create a confidential `osac-notifications` client with service
   accounts enabled — standard flow, implicit flow, direct access grants,
   and redirect URIs disabled — plus a client-level audience mapper that
   adds `osac-api` to access tokens; the bundled definition in
   `osac-installer/charts/osac-infra/files/realm.json` is the reference
   shape. No realm role is involved: fulfillment binds the client by its
   verified token identity — the issuer, the `osac-api` audience, the
   client ID, and the `service-account-osac-notifications` username.
   Create the `osac-notifications-credentials` Secret (the name and the
   `client-id`/`client-secret` keys the chart's
   `notifications.fulfillment.credentials` values read) before installing
   the `osac` chart; the notifications Deployment mounts it at startup:

   ```bash
   : "${NOTIFICATIONS_CLIENT_SECRET:?Set it to the osac-notifications client secret}"
   oc create secret generic osac-notifications-credentials \
     --from-literal=client-id=osac-notifications \
     --from-literal=client-secret="${NOTIFICATIONS_CLIENT_SECRET}" \
     -n "${NAMESPACE}" --dry-run=client -o yaml | oc apply -f -
   ```

5. **Ensure the `osac-api` audience scope** is configured on your clients — the
   fulfillment service validates this audience in tokens

For the realm itself, either create it manually or import the `realm.json` from
the osac-installer repository as a starting point and customize for your
environment. The file carries `__OSAC_*__` client-secret placeholders that
must be resolved with your own secrets before import — see
[Seed the realm](installation/external-services-support-guide.md#53-seed-the-realm)
in the external services guide:

```bash
# Import realm.json via the Keycloak Admin API
curl -k -sf -X POST \
  "https://your-keycloak.example.com/admin/realms" \
  -H "Authorization: Bearer ${ADMIN_TOKEN}" \
  -H "Content-Type: application/json" \
  -d @osac-installer/charts/osac-infra/files/realm.json
```
