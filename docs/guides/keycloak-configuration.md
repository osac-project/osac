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
- [OSAC Realm](#osac-realm)
  - [Clients](#clients)
  - [Client Scopes](#client-scopes)
  - [Groups and Multi-Tenancy](#groups-and-multi-tenancy)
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
- [Deployment via OLM](#deployment-via-olm)
  - [Operator Installation](#operator-installation)
  - [Keycloak Instance](#keycloak-instance)
  - [Realm Import (OLM)](#realm-import-olm)
- [BYO Keycloak](#byo-keycloak)

---

## Overview

OSAC uses Keycloak as its identity provider for OAuth 2.0 / OpenID Connect
authentication. All OSAC services authenticate against a single realm named
`osac`. The realm defines:

- **Clients** for the CLI, controller, and admin tools
- **Client scopes** that add claims used by OSAC, including the API audience
- **Organizations** that map to OSAC tenants for multi-tenant isolation

Start with the [realm file shipped with the installer](../../osac-installer/charts/osac-infra/files/realm.json).
Grant human API access through Fulfillment RoleBindings. See the
[tenant access guide](tenant-identity-and-access-guide.md#flow-6--rolebinding-tenant-admin)
and the [provider admin guide](admin/cloud-provider-admin-identity-configuration.md).

### Keycloak Version Requirement

When OSAC manages tenant identity providers linked to Keycloak Organizations,
use **Keycloak 26.6.0 or later**. The fulfillment service sets
`kc.org.broker.login.hide-when-org-unknown` on managed identity providers so
Keycloak hides them when the submitted email does not resolve to an
organization. Keycloak versions before 26.6.0, including 26.5.0, do not apply
this setting and may show those providers for unmatched email domains.

The bundled installer currently uses Keycloak 26.6.4, as set in the
[infra chart values](../../osac-installer/charts/osac-infra/values.yaml). If you
disable bundled Keycloak or use a BYO Keycloak deployment, ensure the external
server meets the 26.6.0 minimum.

---

## OSAC Realm

Realm name: **`osac`**

### Clients

These clients cover CLI access, reconciliation, and administrative tooling.

| Client ID | Type | Auth Method | Purpose |
|-----------|------|-------------|---------|
| `osac-cli` | Public | Device flow or direct access grants | CLI authentication for users |
| `osac-controller` | Confidential | Client credentials (service account) | Fulfillment controller → fulfillment API |
| `osac-admin` | Confidential | Client credentials (service account) | Administrative operations |

#### osac-cli

- **Public client** — no client secret required
- **Direct access grants enabled** — supports username/password login from the CLI
- **Redirect URI:** `http://localhost` (for local CLI callback)
- **Default scopes:** `groups`, `basic`, `username`, `organization`, `roles`, `osac-api`
- **Token claims:** subject, username, organization membership, `osac-api` audience, and groups where applicable

#### osac-controller

- **Confidential client** — requires a client secret
- **Service account enabled** — authenticates via client credentials grant
- **Service account username:** `service-account-osac-controller`
- **Client roles (realm-management):** `manage-realm`, `manage-users`, `view-realm`,
  `view-users`, `manage-identity-providers`, `view-identity-providers`
- **Default scopes:** standard Keycloak scopes (web-origins, profile, roles, email)

The controller's client secret is extracted from `realm.json` and stored in a
Kubernetes Secret (`fulfillment-controller-credentials`). Fulfillment matches
the client and its `service-account-osac-controller` username.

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
| `groups` | Group membership mapper | `groups` | Includes groups such as `admins` for initial provider-admin bootstrap. |

All three scopes are assigned as **default scopes** on the `osac-cli` client,
ensuring CLI tokens always contain these claims.

### Groups and Multi-Tenancy

Each Keycloak organization maps to an OSAC tenant. Fulfillment uses the
`organization` claim in the access token to identify the tenants in which to
check permissions. For tenant users, including Tenant Admins, a single
organization identifies their home tenant.

OSAC RoleBindings grant tenant roles such as `tenant-admin` and
`tenant-idp-manager`. A `cloud-provider-admin` RoleBinding in the `system`
tenant grants access across all tenants. The Keycloak `admins` group is used
to bootstrap this binding for the bundled OSAC administrator. See the
[provider admin guide](admin/cloud-provider-admin-identity-configuration.md#bundled-keycloak-administrator).

Fulfillment also syncs project memberships to Keycloak organization groups.
The viewer and manager groups in the token help determine access to individual
projects. See [Project access](../../fulfillment-service/docs/AUTH.md#project-access).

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
# Extract the client secret from realm.json
FC_CLIENT_SECRET=$(jq -r \
  '.clients[] | select(.clientId == "osac-controller") | .secret' \
  /path/to/realm-resolved.json)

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

After deploying Keycloak and Fulfillment, sign in as a tenant user and verify
that the expected tenant appears. Use the Fulfillment API hostname and its
trusted CA.

```bash
osac login --ca-file "$OSAC_CA_FILE" "$OSAC_API"
osac get tenants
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
  adminPassword: "<keycloak-admin-password>"
  devFixtures:
    enabled: false
  realmOverwrite: false      # Set to true to force-overwrite realm on restart
  images:
    keycloak: quay.io/keycloak/keycloak:26.6.4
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
| `admin-password` | Keycloak master realm admin password |
| `default-user-password` | Password for development fixtures when enabled |

To retrieve the admin password after deployment:

```bash
oc get secret keycloak-admin-credentials -n keycloak \
  -o jsonpath='{.data.admin-password}' | base64 -d
```

### Realm Import (Helm)

The realm is imported at startup via `--import-realm`. An init container
(`resolve-realm-secrets.sh`) runs first to inject randomized client secrets
into the realm.json before Keycloak starts.

Follow the [provider admin guide](admin/cloud-provider-admin-identity-configuration.md#bundled-keycloak-administrator)
to verify the bundled OSAC administrator. Keep the master realm credentials for
Keycloak administration.

### Upgrade (Helm)

`helm upgrade` resets any key missing from the values file to the chart
default, including values that install passed with `--set`. Before upgrading,
confirm that `my-infra-values.yaml` carries the installed values — check them
with `helm get values osac-infra -n osac-infra` — and preserve the Keycloak
keys listed in the
[Helm deployment guide](installation/helm-deployment-guide.md#phase-1b-install-shared-infrastructure):
`keycloak.hostname`, `keycloak.route.publicIngress`, `keycloak.route.hostname`,
`keycloak.uiUrl`, and `bundledVault.keycloakIssuerUrl`. Losing them changes the
Keycloak issuer URL and interrupts sign-in.

```bash
# Run from osac-installer/ with your infrastructure values file.
helm upgrade osac-infra charts/osac-infra/ -f my-infra-values.yaml -n osac-infra

# Rollback if needed
helm rollback osac-infra -n osac-infra
```

> **Note**: Keycloak uses Liquibase for database migrations — these run
> automatically on startup and are forward-only. Always back up the database
> before upgrading.

---

## Deployment via OLM

> **Note**: This section covers the OLM-based (carrier-grade) Keycloak deployment.
> The default `osac-installer` deployment uses a Helm-managed Keycloak Deployment —
> if that is your setup, refer to the osac-installer chart documentation instead.

OSAC deploys Keycloak using the upstream Keycloak Operator via OLM (Operator
Lifecycle Manager). This section summarizes the deployment; for full details
see the [osac-installer prerequisites](https://github.com/osac-project/osac/tree/main/osac-installer/prerequisites/keycloak).

### Operator Installation

```bash
# Apply the OLM manifests (Namespace + OperatorGroup + Subscription)
oc apply -f prerequisites/keycloak/operator.yaml

# Wait for the operator CSV to succeed
until KC_CSV=$(oc get csv --no-headers -n keycloak 2>/dev/null \
  | awk '/keycloak/ { print $1 }' | tail -1) && [[ -n "${KC_CSV}" ]]; do
  sleep 10
done
oc wait csv/${KC_CSV} -n keycloak \
  --for=jsonpath='{.status.phase}'=Succeeded --timeout=300s
```

The Subscription pins to a specific operator version via `startingCSV`
(e.g. `keycloak-operator.v26.6.4`, matching Keycloak server `26.6.4`) with
`installPlanApproval: Manual` for controlled upgrades.

### Keycloak Instance

```bash
# Deploy the PostgreSQL database
oc apply -k prerequisites/keycloak/database/

# Deploy the Keycloak CR, TLS certificate, and Route
oc apply -f prerequisites/keycloak/keycloak-instance.yaml

# Wait for the Keycloak CR to be ready
oc wait keycloak/osac-keycloak -n keycloak \
  --for=jsonpath='{.status.conditions[?(@.type=="Ready")].status}'=True \
  --timeout=600s
```

The operator creates a Service named `osac-keycloak-service` (derived from the
CR name `osac-keycloak`) on port 8443 (HTTPS).

### Realm Import (OLM)

Resolve the realm file's placeholders as described in
[Seed the realm](installation/external-services-support-guide.md#53-seed-the-realm),
then create a `KeycloakRealmImport`:

```bash
jq '{
    apiVersion: "k8s.keycloak.org/v2beta1",
    kind: "KeycloakRealmImport",
    metadata: {name: "osac-realm-import", namespace: "keycloak"},
    spec: {keycloakCRName: "osac-keycloak", realm: .}
}' realm-resolved.json | oc create -f -

# Wait for the import to complete
oc wait keycloakrealmimport/osac-realm-import -n keycloak \
  --for=jsonpath='{.status.conditions[?(@.type=="Done")].status}'=True \
  --timeout=300s
```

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
```

3. **Create the controller credentials secret** with the `osac-controller` client
   ID and secret from your realm
4. **Ensure the `osac-api` audience scope** is configured on your clients — the
   fulfillment service validates this audience in tokens

For the realm itself, start with the installer realm file and
[resolve its placeholders](installation/external-services-support-guide.md#53-seed-the-realm)
for your environment:

```bash
# Import using a Keycloak administrator token.
curl --fail-with-body --silent --show-error --cacert <kc-ca.pem> -X POST \
  "https://your-keycloak.example.com/admin/realms" \
  -H "Authorization: Bearer ${ADMIN_TOKEN}" \
  -H "Content-Type: application/json" \
  -d @realm-resolved.json
```
