# Keycloak Setup and Configuration Guide

This guide explains how to set up Keycloak as an Identity Provider (IDP) broker for the fulfillment service
and configure the necessary mappings and authorization rules.

> **Note**: The fulfillment service uses Keycloak as the identity provider broker.
> The Keycloak setup requires:
>
> - A valid OAuth issuer URL
> - User JWTs containing a username claim (`preferred_username` or `username`) and an `organization` claim
> - Tenant-scoped service-account client-credentials JWTs containing `client_id` and `osac_tenant` claims
> - The ability to validate tokens using the issuer's public keys
>


## Table of Contents

1. [Prerequisites](#prerequisites)
2. [Installing Keycloak](#installing-keycloak)
3. [Keycloak Configuration](#keycloak-configuration)
4. [Fulfillment Service Configuration](#fulfillment-service-configuration)
   - [Service-account credential lifecycle](#service-account-credential-lifecycle)
5. [User and Group Mapping](#user-and-group-mapping)
6. [Tenancy Logic](#tenancy-logic)
7. [Authorization Configuration](#authorization-configuration)
8. [Authorization Flow](#authorization-flow)
9. [Verification](#verification)
10. [Troubleshooting](#troubleshooting)

## Prerequisites

Before installing Keycloak, ensure you have:

- A Kubernetes cluster (Kind or OpenShift)
- [cert-manager](https://cert-manager.io/) operator installed
- At least one cert-manager issuer configured (ClusterIssuer or Issuer)
## Installing Keycloak

The fulfillment service includes a Helm chart for deploying Keycloak. The chart is published with
each release as an OCI image at [ghcr.io/osac/charts/keycloak][keycloak-chart].

[keycloak-chart]: https://github.com/osac-project/osac/pkgs/container/charts%2Fkeycloak
[helm-guide]: ../../docs/guides/installation/helm-deployment-guide.md

### Installation Steps

Install Keycloak using the published Helm chart from the OCI registry:

**For OpenShift clusters:**

```bash
helm install keycloak oci://ghcr.io/osac/charts/keycloak \
  --version 0.0.27 \
  --namespace keycloak \
  --create-namespace \
  --set variant=openshift \
  --set hostname=keycloak.keycloak.svc.cluster.local \
  --set certs.issuerRef.name=default-ca \
  --wait
```

**For Kind clusters:**

```bash
helm install keycloak oci://ghcr.io/osac/charts/keycloak \
  --version 0.0.27 \
  --namespace keycloak \
  --create-namespace \
  --set variant=kind \
  --set hostname=keycloak.keycloak.svc.cluster.local \
  --set certs.issuerRef.name=default-ca \
  --wait
```

Replace `0.0.27` with the version you want to use. You can find available versions at the [chart
registry][keycloak-chart].

**Using a values file (optional):**

You can also create a `keycloak-values.yaml` file with your configuration:

```yaml
variant: openshift  # or "kind" for Kind clusters

hostname: keycloak.keycloak.svc.cluster.local

certs:
  issuerRef:
    kind: ClusterIssuer  # or "Issuer" for namespace-scoped issuer
    name: default-ca     # Replace with your cert-manager issuer name

```

Then install with:

```bash
helm install keycloak oci://ghcr.io/osac/charts/keycloak \
  --version 0.0.27 \
  --namespace keycloak \
  --create-namespace \
  --values keycloak-values.yaml \
  --wait
```

### Verify the Installation

   ```bash
   kubectl get pods -n keycloak
   kubectl get svc -n keycloak
   ```

   Wait until the Keycloak pod is in `Running` state and ready.

### Keycloak Configuration Parameters

| Parameter | Description | Required | Default |
|-----------|-------------|----------|---------|
| `variant` | Deployment variant (`openshift` or `kind`) | No | `kind` |
| `hostname` | The hostname that Keycloak uses to refer to itself | **Yes** | None |
| `certs.issuerRef.kind` | The kind of cert-manager issuer (`ClusterIssuer` or `Issuer`) | No | `ClusterIssuer` |
| `certs.issuerRef.name` | The name of the cert-manager issuer for TLS certificates | **Yes** | None |
| `images.keycloak` | The Keycloak container image | No | `quay.io/keycloak/keycloak:26.3` |
| `images.postgres` | The PostgreSQL container image | No | `quay.io/sclorg/postgresql-18-c10s:latest` |

### Important Notes

- The `hostname` parameter is critical and must match the hostname
  that Keycloak will use to reference itself, meaning that when
  Keycloak redirects users, or generates a URL for itself, it will
  use this host name. This is also used for token issuer URLs.

- Keycloak admin and example-user credentials are configured
  through the `osac-infra` chart (not the standalone OCI chart
  above). The `osac-infra` values `keycloak.adminUsername`,
  `keycloak.adminPassword`, and `keycloak.defaultUserPassword`
  control the bootstrap admin account and the pre-seeded realm
  users respectively. See the
  [Helm deployment guide][helm-guide] for defaults,
  override instructions, and production guidance.

  **Important**: Always override the default credentials in
  production environments.

## Keycloak Configuration

The Helm chart includes a pre-configured realm named `osac` with the following setup:

### Realm Configuration

- **Realm Name**: `osac`

### Pre-configured Clients

The realm includes the **osac-cli** (Public) client:
   - Client ID: `osac-cli`
   - Type: Public client (no client secret required)
   - Enabled flows: Standard flow (authorization code), Direct access grants, Device authorization
   - PKCE: S256
   - Use case: Command-line interface authentication (via `osac login`)
   - Default client scopes: `groups`, `basic`, `username`, `organization`, `roles`, `osac-api`

### Pre-configured Realm Roles

The realm includes the following roles used by browser clients:

| Role | Description |
|------|-------------|
| `cloud-provider-idp-manager` | Provider-wide identity provider management and user lookup |
| `tenant-admin` | Tenant administrator with full user and IdP management permissions |
| `tenant-idp-manager` | Tenant IdP manager with IdP configuration permissions only (no user management) |

The tenant-visible shared Role catalog offers `cloud-provider-reader`, `tenant-idp-manager`,
`tenant-admin`, `tenant-reader`, and `tenant-automation` for explicit RoleBindings. The
`osac-csi-driver` Role is stored in the system tenant and is visible only to cloud administrators.
Fulfillment resolves API permissions for users from live RoleBindings. In a tenant where a user
has no binding, the shared `tenant-user` Role supplies baseline permissions. An explicit binding
replaces that baseline, including when its Role grants no methods. Removing the last binding
restores the baseline on the next request with the same token. For example, removing a user's
only `tenant-reader` binding restores ordinary tenant writes.

#### Delegated tenant access

Cloud Provider Admins can use the standard public workload operations (List, Get,
Create, Update and Delete) under a tenant's designated support account. The server
uses the same enabled services, public handlers and live RBAC permissions as the
ordinary API. Private, administrative, streaming and non-CRUD RPCs are not delegated.

**Rollout:** Setting `service.delegation.providerGroup` in the installer activates
delegation by default. Leave it empty or set `service.delegation.enabled: false`
to omit the listener and routes. For the standalone chart omit the `service.` prefix.
Enable both the shared audit producer and consumer for queryable history. Disabling the
producer leaves reads enabled but disables writes. Before production rollout, verify delivery and both
audit views as well as grant revocation and isolation on the deployed system.

Use only a group reserved for human provider staff by the trusted User RoleBinding issuer
(`auth.issuerUrl`), with the exact group claim value. Set `delegation.clientId` to a trusted
interactive client without service accounts (default `osac-cli`). Delegated requests use the
public API hostname. No additional DNS entry is needed. The dev-full Kind profile uses
the `admins` group and `https://fulfillment-api.osac.localhost:8443`.

A Cloud Provider Admin uses their own login. Never distribute a service account credential or
create a human User in the target tenant for this purpose. Each request needs all three grants:

1. A human identity from the configured provider issuer, group and interactive client, with
   `impersonate` from a live RoleBinding in `system`. Initially only the seeded
   `cloud-provider-admin` Role has this capability. An RPC wildcard is not sufficient.
2. An account-use RoleBinding for the exact issuer and subject, the tenant's designated support
   account ID and the selected project IDs. Project scope is exact, not inherited by descendants.
3. An ordinary RoleBinding granting the account the requested workload method.

**Set up access on the ordinary API.** The grantor needs ordinary ServiceAccount Create/Get and
RoleBinding management permissions. To grant use, they must manage every selected project and
be allowed to assign the account's current permissions. Use the provider issuer selected for
User RoleBindings, not an email address or a tenant-local username.

```sh
osac create delegated-access --tenant tenant-a --issuer "$PROVIDER_ISSUER" \
  --subject "$FIRST_ADMIN_SUB" --project-id "$BLUE_PROJECT_ID" --role compute-instance-viewer
osac create delegated-access --tenant tenant-a --issuer "$PROVIDER_ISSUER" \
  --subject "$SECOND_ADMIN_SUB" --project-id "$BLUE_PROJECT_ID"
```

The first command gives the account VM List and Get permissions and lets the first admin use it in Blue.
The second adds only the other admin's use grant. Omit `--role` to leave account roles unchanged.

`--role` accepts a role name subject to the same checks as `osac create rolebinding`.
It adds a role without replacing existing roles. **This affects everyone using the account**,
each within their own project scope. The viewer role grants both VM List and Get, not writes.
For service accounts, the viewer role is restricted to the designated support account
and only applies to delegated requests, not direct logins. The CLI validates the use
grant before adding a role. The writes are separate: if the final grant fails, review
the reported role binding before retrying. Other admins may already be using it.
Repeat `--project-id` for additional projects. Save the binding IDs printed by the command.

Equivalent gRPC JSON requests, using placeholders for returned IDs:

1. `ServiceAccounts.Create`:
   `{"object":{"metadata":{"tenant":"tenant-a","name":"provider-support"}},"ensureTenantSupport":true}`.
   Retries return the recorded ID. A same-name unrelated account is a conflict, never adopted.
2. Poll `ServiceAccounts.Get` with `{"id":"ACCOUNT_ID"}` until `SERVICE_ACCOUNT_STATE_READY`.
   Stop on failure. Creating the account alone grants nothing.
3. If needed, use `RoleBindings.Create` to bind the shared VM viewer role:

   ```json
   {"object":{"metadata":{"tenant":"tenant-a","name":"support-viewer"},
     "spec":{"role":{"name":"compute-instance-viewer"},
             "serviceAccounts":[{"id":"ACCOUNT_ID"}]}}}
   ```

4. For each person, use `RoleBindings.Create` with a distinct name:

   ```json
   {"object":{"metadata":{"tenant":"tenant-a","name":"support-blue-first"},
     "spec":{"accountUse":{"issuer":"https://provider.example","subject":"FIRST_ADMIN_SUB",
             "serviceAccount":{"id":"ACCOUNT_ID"},"projects":[{"id":"BLUE_PROJECT_ID"}]}}}}
   ```

**Revoke on the ordinary API.** Use `RoleBindings.Delete` with `{"id":"USE_BINDING_ID"}` to
remove one person's grant or `{"id":"ROLE_BINDING_ID"}` to remove the account's grant for
everyone. Equivalent CLI alternatives:

```sh
osac delete rolebinding "$USE_BINDING_ID" --tenant tenant-a
osac delete rolebinding "$ROLE_BINDING_ID" --tenant tenant-a
```

The next request is denied once the last sufficient binding is gone. Removing the last provider
`impersonate` binding instead affects that person in every tenant.

**Select a tenant for one request.** Log in to the usual API address using verified TLS.
The CLI selects a separate route when you pass `--as-tenant`.

```sh
osac login "$API" --ca-file "$CA_FILE" --flow device
osac can-i list computeinstances --as-tenant tenant-a
osac get computeinstances --as-tenant tenant-a -o json
osac can-i get computeinstances --as-tenant tenant-b
osac get computeinstance "$VM_ID" --as-tenant tenant-b -o json
```

The target is printed on stderr and never saved. Ordinary `--tenant` scopes the ordinary login;
it does not delegate. A negative preview prints `no` and exits 1. A positive preview is not a
grant for a later call. The viewer grants List and Get. Each request checks the current
permissions and project scope. When given a name or ID, the CLI resolves matches with
List and then calls Get for each match, including for table output. Both permissions
are required and the two operations are authorized separately.

**Workload writes.** Bind the existing shared editor role for the requested workload.
The predefined role families are `compute-instance`, `volume`, `cluster` and
`bare-metal-instance`, each with `-viewer` and `-editor` variants. Review existing use
bindings first: an editor role grants all permitted CRUD operations to **everyone
using the account**, within their own project scope. Neither viewer, tenant-admin
nor automation grants opt in to delegated writes. Workload roles do not authorize
direct service-account logins.

Use the generic file-based create command with a public object including `@type`.
The saved project is not applied. Supply the project explicitly or in the file.
Specialized create subcommands that need extra catalog lookups are not delegated.

```sh
osac can-i create computeinstances --as-tenant tenant-a
osac create -f vm.yaml --project blue --as-tenant tenant-a
osac edit computeinstance "$VM_ID" --as-tenant tenant-a
osac delete computeinstance "$VM_ID" --as-tenant tenant-a
```

Writes cannot change ownership or use another tenant's private resources.
For example, a VM in tenant A cannot reference tenant B's private DiskImage,
even by ID or through a template default. A permitted shared image remains usable.
The server checks the exact project and references, including those resolved
inside the handler. Operations requiring unsupported dependencies or secondary
writes to other resource types are denied. A permission preview checks the
method grant, not a specific object or its references.

For example, use the ordinary editor to change VM power state:

- Start: set `run_strategy` to `COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS`.
- Stop: set `run_strategy` to `COMPUTE_INSTANCE_RUN_STRATEGY_HALTED`.
- Restart a running VM: set `restart_requested_at` to the current UTC time
  (a quoted RFC 3339 timestamp later than the previous request and acknowledgment).

The CLI sends changed fields with the original ID and version. A successful
update changes desired state; it does not wait for the VM to reach that state.

**API clients.** Use the same login and supply exactly one `x-osac-target-tenant` value.
For REST, send `X-OSAC-Target-Tenant: tenant-a` on
`GET /delegated/api/fulfillment/v1/compute_instances` or append `/{id}` for Get.
POST to the collection for Create, DELETE by ID, or PATCH by ID with changed fields, e.g.
`{"spec":{"run_strategy":"COMPUTE_INSTANCE_RUN_STRATEGY_HALTED"}}`.
For gRPC, use the public request and response types with these method paths:

- `/osac.delegated.v1.ComputeInstances/List`
- `/osac.delegated.v1.ComputeInstances/Get`
- `/osac.delegated.v1.ComputeInstances/Create`
- `/osac.delegated.v1.ComputeInstances/Update` (supply an explicit field mask)
- `/osac.delegated.v1.ComputeInstances/Delete`
- `/osac.delegated.v1.SelfSubjectAccessReviews/Create` (workload CRUD only)

The ingress routes delegated gRPC calls to a dedicated internal listener. The REST gateway
uses that same listener. Permissions and audit actions retain the public RPC names.
The route selects delegation, not the header: a missing or conflicting selector is invalid
(HTTP 400), and missing grants deny the operation (403). If delegation is disabled or the
server lacks these routes, the CLI fails rather than retrying as an ordinary request.

**Audit history.** On the dedicated listener, the shared audit interceptor captures
authenticated delegated attempts, including successful workload List and Get. This does not
change which ordinary GETs are audited. Each call uses one request (`PENDING`) and one
completion with distinct event IDs and the same request ID, owned by the authenticated
caller's tenant (or `system` when unknown). No extra record is published to a target topic.

Use the ordinary `AuditRecords.List` API to read the history. Authorized platform readers
see the original issuer, subject and username, plus the verified target and effective
support account ID once resolved. The target tenant sees only a completion attributed
to **Cloud Provider Admin**, even when the caller's home tenant is the target. An
unverified selector never grants visibility. These rules apply to filters, totals and
pages. Delivery is asynchronous and best effort: monitor `audit_records_dropped_total`;
do not retry a workload operation to compensate for a missing audit event.

### Token Audience (`aud` Claim)

The realm includes an `osac-api` client scope that adds a custom audience claim to access tokens
using an `oidc-audience-mapper`. This ensures tokens issued for the `osac-cli` client contain
`"aud": "osac-api"` in their payload. The scope is included in the `osac-cli` client's default
scopes, so no additional configuration is needed.

### Keycloak Organizations

The realm has Keycloak Organizations enabled (`organizationsEnabled: true`). When organizations are
configured, the `organization` claim is included in JWT tokens via the `oidc-organization-membership-mapper`.
This claim is used by the authorization policy to determine the user's tenant (see [Subject
Resolution](#subject-resolution)).

### Accessing Keycloak Admin Console

To access the Keycloak Admin Console:

1. **Access the console**:

   Add the host name used internally in the cluster pointing to `127.0.0.1` to `/etc/hosts`:

   ```
   127.0.0.1 keycloak.keycloak.svc.cluster.local
   ```

   Open your browser and navigate to https://keycloak.keycloak.svc.cluster.local:8000, then accept
   the self-signed certificate warning.

2. **Login**:

   - Username: the configured `keycloak.adminUsername`
     (default `admin`)
   - Password: the configured `keycloak.adminPassword`
     (default `admin`)

3. **Select the realm**:

   - Click on the realm dropdown (top left)
   - Select `osac`

### Exporting Realm Configuration

If you need to export the realm configuration for backup or modification:

1. Find the Keycloak pod:

   ```bash
   pod=$(
      kubectl get pods -n keycloak -l app=keycloak-service -o json |
      jq -r '.items[].metadata.name'
   )
   ```

2. Export the realm:

   ```bash
   kubectl exec -n keycloak "${pod}" -- /opt/keycloak/bin/kc.sh export --realm osac --file /tmp/realm.json
   ```

3. Copy the exported file:

   ```bash
   kubectl exec -n keycloak "${pod}" -- cat /tmp/realm.json > realm.json
   ```

4. (Optional) Update the chart's realm file (in the `osac-installer` repo, not here):

   ```bash
   cp realm.json osac-installer/charts/osac-infra/files/realm.json
   ```

## Fulfillment Service Configuration

After Keycloak is installed, you need to configure the fulfillment service to use Keycloak as its
identity provider.

### 1. Configure the Issuer URL

The fulfillment service needs to know the Keycloak issuer URL to validate JWT tokens. The issuer URL
format is:

```
https://<keycloak-hostname>:<port>/realms/<realm-name>
```

For example:
```
https://keycloak.keycloak.svc.cluster.local:8000/realms/osac
```

### 2. Update the Fulfillment Service Deployment

When installing the fulfillment service using the Helm chart, set the `auth.issuerUrl` parameter:

```bash
helm install fulfillment-service oci://ghcr.io/osac/charts/fulfillment-service \
  --version 0.0.27 \
  --namespace osac \
  --create-namespace \
  --set variant=kind \
  --set hostname=fulfillment-api.osac.cluster.local \
  --set certs.issuerRef.name=default-ca \
  --set certs.caBundle.configMap=ca-bundle \
  --set auth.issuerUrl=https://keycloak.keycloak.svc.cluster.local:8000/realms/osac \
  --wait
```

Or in a values file:

```yaml
auth:
  issuerUrl: https://keycloak.keycloak.svc.cluster.local:8000/realms/osac
```

### 3. Update the Server Configuration

For OIDC-based authentication, configure the fulfillment service with the trusted token issuer via
the `--grpc-authn-trusted-token-issuers` flag in the deployment.

The Helm chart automatically sets this from the `auth.issuerUrl` value. It also sets
`--controller-oauth-issuer` from the same value, which pins reserved Project creation to the
controller's issuer. If you configure multiple trusted token issuers manually, set
`--controller-oauth-issuer` explicitly to the one that issues tokens for `osac-controller`. In the
deployment, you'll see:

```yaml
- --grpc-authn-trusted-token-issuers=https://keycloak.keycloak.svc.cluster.local:8000/realms/osac
- --controller-oauth-issuer=https://keycloak.keycloak.svc.cluster.local:8000/realms/osac
```

For a manual in-cluster setup with no external trusted issuer, leave `--controller-oauth-issuer`
unset. The controller OAuth grant is disabled, while Kubernetes service-account authentication
can still use the in-cluster issuer. Reserved Project creation remains unavailable until a trusted
external issuer is configured. The standard service Helm chart requires `auth.issuerUrl`.

### 4. Configure Controller Credentials

The fulfillment service controller authenticates to the API using the OAuth client credentials flow.
Configure the controller credentials in the Helm chart values:

```yaml
auth:
  controllerCredentials:
  - secret:
      name: fulfillment-controller-credentials
      items:
      - key: client-id
        param: client-id
      - key: client-secret
        param: client-secret
```

The controller's service account (`service-account-osac-controller`) is listed as an admin service
account in the authorization policy, granting it full access to all API methods. The private Projects
handler reserves the top-level `system` Project name for tenant onboarding and permits its creation
only for a validated JWT with the `osac-controller` OAuth client ID from the configured controller
issuer. A matching username alone, including an emergency Kubernetes service account, is insufficient.

> **Note**: The fulfillment service no longer uses Kubernetes service accounts (`controller` or
> `client`) for internal authentication. All service-to-service communication now uses OAuth client
> credentials.

### 5. Configure Identity Provider (IDP) Management

The fulfillment service manages organizations in the identity provider via the organization
reconciler. This requires a separate set of credentials with IDP admin permissions:

```yaml
idp:
  provider: keycloak
  url: https://keycloak.keycloak.svc.cluster.local:8000
  credentials:
  - secret:
      name: fulfillment-controller-credentials
      items:
      - key: client-id
        param: client-id
      - key: client-secret
        param: client-secret
```

The IDP credentials must have sufficient privileges to manage organizations and users (for
Keycloak, this means the `realm-management` client roles: `manage-realm`, `manage-users`,
`view-realm`, `view-users`). You can reuse the same credentials as `auth.controllerCredentials`
if the service account has both API access and IDP management permissions.

The same `idp.credentials` principal creates, rotates, and deletes service-account clients. Grant it the
`realm-management` client roles `create-client` and `view-clients` in addition to its existing roles.
`view-clients` is read-only; the controller uses it to check one stored client UUID when a
registration-token delete returns HTTP 401. The installer configures a Keycloak Client Policy to
disable registration-token rotation for updates authorized by a registration token. This lets the
controller retry after a failed system-scoped Secret write without granting it `manage-clients`. Each
created client's registration access token is stored in a system-scoped Secret through the private
Secrets API and authorizes rotation and deletion. The client credential is stored in a tenant-scoped
Secret referenced by the service account's status.
The Fulfillment controller reads the IDP credentials from
`/etc/fulfillment-controller/idp`; no `realm-admin` grant is required.

#### Service-account credential lifecycle

For tenant administration, CLI usage, and workload authentication, see the
[Tenant Service Accounts Guide](../../docs/guides/tenant-service-accounts.md). The
[service-account reconciler](../internal/controllers/serviceaccount/service_account_reconciler_function.go)
owns asynchronous Keycloak provisioning, credential publication, rotation, and cleanup.

The controller creates a tenant-scoped Secret containing `client_id` and `client_secret` and sets
`status.client_secret` to reference it. The account becomes `READY` only after that Secret is
available. Registration credentials are kept separately in a system-scoped Secret; do not expose
that Secret to tenant workloads.

Before rotating a client secret, the controller persists a generated replacement and its rotation
generation alongside the current registration token in the system-scoped Secret. It applies that
staged secret to Keycloak using the registration token, persists any returned registration token,
and publishes the replacement to the tenant credential Secret. Rotation is marked complete only
after publication. Retries reuse the staged replacement, and repeated `RegenerateSecret` requests
while rotation is pending or retrying reuse the same rotation. The private REST route is
`POST /api/private/v1/service_accounts/{id}/regenerate_secret`.

If rotation fails before the existing credential is affected, the account can remain `READY` with
an explanatory `status.message`. If the Keycloak update may have applied without successful
publication, or Keycloak reports a missing client, the account becomes `FAILED` while the controller
retries. The installer-managed Client Policy described above allows retries to reuse the stored
registration token without granting broad client-management permissions.

If `status.message` reports a Keycloak client without recoverable registration credentials, a
platform administrator must identify the exact client belonging to the affected tenant/account and
obtain approval before removing it from Keycloak. Do not remove unrelated clients or delete Secrets
as a workaround. Once that orphaned client is removed, reconciliation retries provisioning or
completes pending account deletion.

### 6. Trusted Token Issuers

The fulfillment service maintains a single list of trusted token issuers, configured via the
`--grpc-authn-trusted-token-issuers` server flag. This same list is used in two places:

1. **Server-side authentication**: The server validates that incoming JWT tokens were issued by one
   of the trusted issuers.

2. **Client discovery**: The Capabilities API (`Capabilities/Get`) returns the trusted issuers list
   in the `authn.trusted_token_issuers` field. Clients like `osac login` use this to auto-select
   which OAuth issuer to authenticate against, without requiring the user to specify one explicitly.

## User and Group Mapping

The fulfillment service maps users and groups from Keycloak to its internal user
and tenant concepts.

### Key Concepts

- **Users**: Represent individual authenticated entities (users or service accounts)
- **Tenants**: Represent groups of users. In Keycloak, these map to **Organizations**, but the fulfillment
  service refers to them as **tenants**
- **Organizations**: The fulfillment service does **not** have an explicit "organization" concept.
  Organizations and tenants are defined and managed in the external identity provider (Keycloak)
- **Projects**: Represents hierarchical directories within a **tenant**. It groups objects together, and provides
  a boundary to allow certain groups of users to view those objects. In Keycloak, this maps to **Organization Groups**.

### Subject Resolution

The fulfillment service's authentication and authorization interceptors set the subject's
`user`, home `tenant`, and set of visible tenants (`tenants`). Tenancy logic adds `shared`
to the visible tenants separately.

For JWT-authenticated users, the `user` is taken from the `preferred_username` claim (falling back
to `username` if not present). The **`organization` claim** identifies candidate tenants. The subject includes the tenants that grant the requested method. This claim can be in two formats:
- Array format: `["org-name"]`
- Object format: `{"org-name": {"groups": [...]}}`

For tenant users and tenant admins, a single Keycloak organization also identifies the home
`tenant`. The home tenant is unset for anonymous callers and for tenant users or tenant
admins without an unambiguous organization.

Tenant-scoped service-account client-credentials tokens use `client_id` as the subject username and
use the tenant of the resolved Fulfillment service account as the home tenant. The controller
configures `client_id` and `osac_tenant` claims on each service-account client. OAuth client tokens
without `osac_tenant` do not receive this fallback.

JWT users without an `organization` claim will have an empty tenant list and **cannot create objects**
(they can only view objects in the `shared` tenant).

For non-admin Kubernetes service accounts, the namespace is used as the tenant and the short
service account name as the user.

Platform administrators, platform service clients, and configured Kubernetes emergency accounts
have the `system` home tenant and universal tenant visibility. The platform CSI client also has
deployment-wide volume access and is attributed to `system`.

### Configuring Keycloak Organizations

The fulfillment service relies on Keycloak Organizations to provide tenant membership via the
`organization` claim in JWT tokens. The pre-configured `osac` realm includes an
`oidc-organization-membership-mapper` that automatically adds this claim when a user belongs to an
organization.

To configure organization membership:

1. **Access the Keycloak Admin Console**
   (see [Accessing Keycloak Admin Console](#accessing-keycloak-admin-console))

2. **Create Organizations**:
   - Go to **Organizations** (in the left menu)
   - Click **Create organization**
   - Set the organization name (this becomes the tenant name in the fulfillment service)
   - Create as many organizations as needed

3. **Add Users to Organizations**:
   - Go to **Organizations** → Select an organization → **Members** tab
   - Click **Add member** and select users to add
   - Fulfillment evaluates each organization in the token separately.

The `organization` claim will be automatically included in JWT tokens for users who are members of
organizations.

## Tenancy Logic

The fulfillment service implements a tenancy logic that manages how resources are associated with
tenants and which resources users can access. The tenancy logic operates with three distinct
concepts:

1. **Assignable Tenants**: The set of tenants that can be assigned to a resource, either explicitly
   by the user or automatically as defaults. This represents the complete set of valid tenant
   assignments for the user's context. Note that some assignable tenants may be invisible to the
   user, meaning the user cannot explicitly select them, but they could still be assigned by
   default.

2. **Default Tenant**: The tenant that will be automatically assigned to a resource when the user
   creates it without explicitly specifying a tenant. The default tenant is always one of the
   assignable tenants.

3. **Visible Tenants**: The tenants from which a user can see resources. When listing or querying
   resources, only those belonging to visible tenants will be returned. Users can only explicitly
   assign a tenant that is both assignable and visible to them.

The tenancy logic can be configured using the `--tenancy-logic` command-line flag when starting the
fulfillment service. Valid values are `default` and `guest`.

### Additional Tenancy Concepts

1. **Shared Tenant**: The `shared` tenant is a special tenant that is always included in the visible
   tenants for all users. Resources assigned to the `shared` tenant are visible to **everyone**.
   This is useful for templates, shared configurations, or other resources that should be accessible
   across all tenants. Note that tenant-scoped resource types (such as projects, identity providers,
   clusters, compute instances, and networking resources) cannot be created in the `shared` tenant
   and must be scoped to a specific tenant. Platform-scoped resources (such as roles, users, host
   types, instance types, templates, and catalog items) can be placed in the `shared` tenant.

   Secrets used by shared templates are a special case: their metadata is visible so references can
   be resolved, but decrypted data and mutations are restricted to platform administrators and
   controllers.

2. **System Tenant**: The `system` tenant is a special tenant used for objects that are only visible
   to the system itself. Resources assigned to the `system` tenant are not visible to regular users.
   This is used internally for system-level resources. As with the `shared` tenant, tenant-scoped
   resources cannot be created in the `system` tenant.

3. **Organization Membership**: A user can have different permissions in each organization.
   Each resource belongs to one tenant. Shared definitions are visible for reference lookups.

4. **Tenant Assignment**: When a user creates a resource:

   - The user is recorded in the `metadata.creator` field of the object, and is purely informative.
     The system doesn't currently use it to make any authorization or visibility decisions.
   - If the user explicitly specifies a tenant, that tenant is assigned. The user can only
     explicitly assign a tenant that is both assignable and visible.
   - If the user doesn't specify a tenant, the default tenant is automatically assigned.
   - Tenant assignment is recorded in the `metadata.tenant` field and is used by the server to make
     visibility decisions.

5. **Tenant Visibility**: When a user queries resources, the visible tenants determine what they can
   see. A user can only see a resource if the resource's assigned tenant is one of the user's
   visible tenants.

### Tenancy Logic Implementations

The following tenancy logic implementations are available:

#### Default

Use `--tenancy-logic=default` (this is the default). This implementation reads the tenants directly
from the `tenants` field of the subject, which the authentication interceptor populates from the
JWT token claims (see [Subject Resolution](#subject-resolution)).

- **Assignable Tenants**: All tenants from the subject
- **Default Tenant**: First tenant from the subject. When the subject has access to all tenants
  (e.g., an admin with the universal set `["*"]`), the default tenant is `shared` because a
  universal set cannot be stored as the tenant of an object. For tenant-scoped resource types that
  cannot be placed in the `shared` tenant, admin users must explicitly specify `metadata.tenant`
  in the create request; otherwise the request will be rejected with `PermissionDenied`.
- **Visible Tenants**: All subject's tenants plus the `shared` tenant. For admins with the
  universal set, all tenants are visible.

Example with a JWT user:
- User `alice` is a member of Keycloak organization: `"team-a"`
- The service receives this as the `organization` claim: `["team-a"]`
- Assignable tenants: `["team-a"]`
- Default tenant: `"team-a"`
- When `alice` creates a cluster without specifying a tenant:
  - The cluster is assigned to tenant: `"team-a"`
- When `alice` lists clusters:
  - She can see clusters from: `["team-a", "shared"]`

Example with a service account:
- Service account `system:serviceaccount:osac:client`
- The service extracts the namespace `osac` as the tenant: `["osac"]`
- Assignable tenants: `["osac"]`
- Default tenant: `"osac"`
- When creating a resource without specifying a tenant:
  - Assigned to tenant: `"osac"`
- When listing resources:
  - Can see resources from: `["osac", "shared"]`

#### Guest

Use `--tenancy-logic=guest` for guest user access:

- **Assignable Tenants**: The `guest` tenant only
- **Default Tenant**: The `guest` tenant
- **Visible Tenants**: The `guest` tenant plus the `shared` tenant

This is intended only for development and testing environments, in combination with the `guest`
authentication function.

Example:
- Any user (authenticated or guest)
- Assignable tenants: `["guest"]`
- Default tenant: `"guest"`
- When creating a resource without specifying a tenant:
  - Assigned to tenant: `"guest"`
- When listing resources:
  - Can see resources from: `["guest", "shared"]`

### Configuring Tenancy in Keycloak

To configure multi-tenant access in Keycloak, use Keycloak Organizations as described in
[Configuring Keycloak Organizations](#configuring-keycloak-organizations). Each organization
becomes a tenant in the fulfillment service.

### Future Enhancements

Future enhancements may include:
- Custom tenant naming conventions
- Additional tenancy logic implementations for specific use cases

## Authorization Configuration

The gRPC authorization interceptor and SelfSubjectAccessReviews use the same evaluator.
It resolves assignments from verified identity claims or current RoleBindings, reads live Roles
from PostgreSQL, and expands each Role's permission rules against the permission catalog.

### Role assignments

| Principal | Assignment and scope |
|------------|----------------------|
| Platform administrator | A system User bound to the canonical shared `cloud-provider-admin` Role has universal tenant scope. |
| Cloud provider IdP manager | A binding to the shared `cloud-provider-idp-manager` Role provides this assignment. Its grants give the caller global scope for IdP management, including the `system` tenant, and for reading Roles, RoleBindings, and users. Role and RoleBinding mutations follow the caller's tenant and delegation checks. Platform administrators assign this role. |
| Tenant administrator, IdP manager, or reader | Active bindings in the organization tenant select Roles by ID. The evaluator combines their permission rules for that tenant. |
| Standard client | The shared `tenant-user` Role supplies standard public API permissions. The UI backend uses this Role for its service-client requests. |
| Platform service client | The Keycloak `osac-admin` and `osac-controller` clients select the system `platform-service` Role. The authorized client and service-account username must match. |
| Kubernetes service account | An account listed by `--emergency-service-accounts` in the server namespace selects the system `kubernetes-emergency` Role. Other Kubernetes service accounts have standard permissions scoped to their namespace. |
| AAP Secret reader | The dedicated Keycloak client selects the system `aap-secret-reader` Role for private `Secrets/Get`. Fulfillment verifies the issuer, audience, client claims, and service-account username. The Secret server enforces its type and ownership restrictions. |
| Platform CSI driver | The matching `osac-csi-driver` service client with the `osac-csi-driver` realm role selects the system `osac-csi-driver` Role with private Volume permissions across tenants. |
| Managed service account | The live account, credential Secret, and RoleBindings determine the Role assignment and tenant. |

Managed service-account candidates and the dedicated AAP client use their dedicated
assignment paths even when their tokens carry other roles or groups. Managed `tenant-admin`
and `tenant-idp-manager` receive the intersection of their bound Role and the corresponding system
permission limit. The `tenant-automation` Role supplies the standard managed automation grants,
including notification reads and changes and quota usage reads.

The `grpc-reflection` system Role gives standard JWT callers, the UI backend, and the platform
CSI driver access to gRPC v1 reflection. Reader-only and managed service accounts lack that
assignment. Platform administrators, platform service clients, and Kubernetes emergency accounts
receive reflection and private `Capabilities` access through their seeded administrator Roles.
Public `Capabilities`, JWKS, and gRPC health checks are anonymous.

### Authorization Constraints

The authorization system enforces several additional constraints beyond role-based access control:

#### Tenancy Constraints

- **System Tenant:** Reserved for system-only objects (not visible to regular users)
- **Shared Tenant:** Always visible to all authenticated users (used for read-only catalog items, templates)
- **Default Tenancy Logic:** Users inherit tenants from JWT `organization` claim or the service account tenant
- **Assignable Tenants:** Users can only assign objects to tenants they belong to
- **Visible Tenants:** Users see objects from their tenants + shared tenant
- **Admin Default Tenant:** When admins have universal tenant access (`*`), the default tenant is `shared` (cannot store universal set in database)

#### Attribution Constraints

- **Default Attribution:** Creator = User ID (resolved from username via `UserIDResolver`)
- **Fallback:** If user doesn't exist in database, creator = username (for service accounts)
- **System Attribution:** Private API uses `"system"` as creator for all objects
- **JIT Provisioning:** Regular users are automatically provisioned on first
  access in their home tenant. Provisioning is skipped for managed service accounts
  and for subjects whose home tenant is unknown, `system`, or `shared`.

Ordinary JIT creates a User after authorization of a unary request. Before authorization,
the provider-admin bootstrap checks the verified broker identity and the `admins` group.
On the first eligible request it creates the system User and its admin binding together. If the
system User already exists, it backfills the missing binding. Removing the binding revokes
administrator access even while the user remains in the group. Subsequent
requests resolve assignments by the broker subject, username, canonical User ID and Role ID.

### Project access

Fulfillment syncs project memberships to Keycloak organization groups. For the target project,
the group membership in the caller's JWT selects a system Role independently of RoleBindings.
The Role's current rules in PostgreSQL determine which operations are allowed.

- **Project viewer** group `/<project-path>/system:viewers` selects `project-viewer`, which grants
  `Projects/Get` by default.
- **Project manager** group `/<project-path>/system:managers` selects `project-manager`, which grants
  `Projects/Get`, `Projects/Update`, and `Projects/Delete` by default, along with creating, reading,
  updating, and deleting memberships for that project.

For operations that take a project or membership ID, Fulfillment resolves the tenant and project
from the stored object. Tenancy and project membership govern visibility in `Projects/List`.

### Updating permission rules

Edit a Role's permission rules through the Roles API. The next operation or access review reads
the committed rules. Built-in assignments reference a seeded Role ID and its owning tenant.
A missing or deleted Role contributes no permissions. An identically named replacement has a
different ID and therefore does not inherit the assignment. A managed account loses an assignment
on the next request after its RoleBinding is removed, including when it reuses its current token.

## Authorization Flow

The fulfillment service uses built-in gRPC interceptors for authentication and authorization:

1. **Authentication interceptor**: Validates JWT tokens using JWKS endpoints discovered from
   the trusted token issuers.
2. **Authorization interceptor**: Loads the current permission rules for the authenticated subject
   and checks whether they grant the requested method.
3. **Tenancy logic**: Filters resource access based on the user's tenant membership.

### Step-by-Step Authorization Process

1. **User Authentication**:
   - User logs in through Keycloak using `osac login`
   - Receives a JWT access token containing:
     - Username (`preferred_username` claim, falling back to `username`)
     - Tenant membership from the `organization` claim (from Keycloak Organizations)
     - Subject (`sub`) — matched to the User’s Keycloak ID
     - Audience (`aud: "osac-api"`) — API audience claim

2. **Request Initiation**:
   - User makes a request to the fulfillment service API
   - Includes the JWT token in the
     `Authorization: Bearer <token>` header
3. **Authentication**:
   - The authentication interceptor validates the JWT token signature and expiration
   - Extracts user identity and tenants from token claims

4. **Authorization**:
   - The authorization interceptor resolves the assigned Roles
   - Checks if the **operation type** is allowed for this user
   - **If authorized**: Request proceeds to the server handler
   - **If denied**: Returns `PERMISSION_DENIED` to the user

5. **Tenancy Validation**:
   - The service applies tenancy logic to determine:
       - **Assignable tenants**: Which tenants can be assigned to resources
       - **Default tenant**: Which tenant to assign if not explicitly specified
       - **Visible tenants**: Which tenants the user can query
         resources from
     - Validates access to specific resources
     - Performs the operation or returns an error

### Example Authorization Scenarios

#### Scenario 1: Client User Creating a Cluster

1. User `alice` (belongs to groups: `["team-a"]`) authenticates with Keycloak
2. `alice` sends: `POST /api/fulfillment/v1/clusters` with JWT token
3. **Authorization checks**:
   - Is `alice` authenticated? ✅ Yes
   - Is `Create` operation allowed for client users? ✅ Yes
   - **Result**: Authorized ✅
4. **Tenancy**:
   - User: `alice`, tenants: `["team-a"]`
   - Determines assignable tenants: `["team-a"]`, default tenant:
     `"team-a"`, visible tenants: `["team-a", "shared"]`
   - No tenant specified, so assigns the default tenant: `"team-a"`
   - **Result**: Cluster created ✅

#### Scenario 2: Client User Accessing Admin-Only Method

1. User `alice` sends: `POST /api/fulfillment/v1/admin-only-method` with JWT token
2. **Authorization checks**:
   - Is `alice` authenticated? ✅ Yes
   - Is `admin-only-method` allowed for client users? ❌ No
   - Is `alice` an admin? ❌ No
   - **Result**: Denied ❌
3. **User receives**: `PERMISSION_DENIED`

#### Scenario 3: Admin User Accessing Any Method

1. Service account `service-account-osac-admin` sends request with OAuth client credentials token
2. **Authorization checks**:
   - Is service account authenticated? ✅ Yes
   - Is the subject in `admin_service_accounts`? ✅ Yes
   - **Result**: Authorized ✅ (admins can access everything)
3. **Tenancy**:
   - Tenants: `["*"]` (universal)
   - Processes the request with full access to all tenants
   - **Result**: Operation succeeds ✅

#### Scenario 3b: Tenant Admin Managing Users

1. User `bob`, with a `tenant-admin` binding in organization `team-a`, sends:
   `POST /osac.public.v1.Users/Create` with JWT token
2. **Authorization checks**:
   - Is `bob` authenticated? ✅ Yes
   - Does `bob` have `tenant-admin` role? ✅ Yes
   - Is `Users/Create` allowed for tenant admins? ✅ Yes
   - **Result**: Authorized ✅
3. **Tenancy**:
   - User: `bob`, tenants: `["team-a"]`
   - Validates that `bob` can only manage users within tenant `team-a`
   - **Result**: User created in tenant `team-a` ✅

#### Scenario 4: User Viewing Resources (Tenancy Filtering)

1. User `alice` (tenants: `["team-a"]`) sends: `GET /api/fulfillment/v1/clusters`
2. **Authorization checks**:
   - Is `List` operation allowed? ✅ Yes
   - **Result**: Authorized ✅
3. **Tenancy**:
   - Determines visible tenants: `["team-a", "shared"]`
   - Queries database filtering to only return clusters from these
     tenants
   - **Result**: Returns only clusters from `team-a` and `shared`
     tenants ✅

### Assigning a Role to a User

Create a Fulfillment RoleBinding in the User's tenant that references the User and Role.
API requests and `osac can-i` read committed assignments immediately. For allowlisted built-in
Roles the reconciler also projects the realm role to Keycloak for the UI. A refreshed token
reflects that projection. Custom Roles take effect through the API without a Keycloak role.

## Verification

### 1. Verify Keycloak is Running

```bash
kubectl get pods -n keycloak
kubectl get svc -n keycloak
```

### 2. Verify Keycloak Realm

Access the Keycloak Admin Console and verify:
- The `osac` realm exists
- The `osac-cli` client is configured with the correct default scopes
- Organizations are enabled
- Realm roles (`tenant-admin`, `tenant-idp-manager`) exist

### 3. Verify Fulfillment Service Configuration

Check that the fulfillment service is configured with the correct issuer URL:

```bash
kubectl get deployment fulfillment-service -n osac -o yaml | grep issuerUrl
```

### 4. Test Authentication

#### Test with `osac login` (Recommended)

The `osac` CLI provides a `login` command that handles authentication automatically:

```bash
# Login using the device flow (default — opens browser for authentication)
osac login https://fulfillment-api.osac.svc.cluster.local:8000

# Login using password flow (non-interactive)
osac login https://fulfillment-api.osac.svc.cluster.local:8000 \
  --user USERNAME --password PASSWORD

# Login using password flow with credentials read from files (avoids shell history exposure)
osac login https://fulfillment-api.osac.svc.cluster.local:8000 \
  --user-file /run/secrets/username --password-file /run/secrets/password

# Login using client credentials flow (for service accounts)
osac login https://fulfillment-api.osac.svc.cluster.local:8000 \
  --client-id my-service --client-secret MY_SECRET

# Login using client credentials with credentials read from files
osac login https://fulfillment-api.osac.svc.cluster.local:8000 \
  --client-id-file /run/secrets/client-id --client-secret-file /run/secrets/client-secret

# Login with a custom CA certificate
osac login https://fulfillment-api.osac.svc.cluster.local:8000 \
  --ca-file /path/to/ca.crt

# Login with a token script (for Kubernetes service account tokens)
osac login https://fulfillment-api.osac.svc.cluster.local:8000 \
  --token-script 'kubectl create token -n osac client --duration 1h'
```

> **Note — file-based credential flags**: `--password-file`, `--client-secret-file`, `--user-file`,
> and `--client-id-file` read the respective value from a file and trim surrounding whitespace.
> Each is mutually exclusive with its direct counterpart flag. This avoids exposing secrets in
> shell history, `ps` output, and CI logs.

After login, the configuration is saved to `~/.config/osac/` and subsequent `osac` commands use the
stored credentials automatically.

```bash
# Verify login works
osac get cluster
```

#### Test with a Keycloak JWT Token (Manual)

1. **Get a token from Keycloak** (using the osac-cli client):

   ```bash
   TOKEN=$(curl -k -X POST \
     https://keycloak.keycloak.svc.cluster.local:8000/realms/osac/protocol/openid-connect/token \
     -d "client_id=osac-cli" \
     -d "username=USERNAME" \
     -d "password=PASSWORD" \
     -d "grant_type=password" \
     -d "scope=openid" | jq -r '.access_token')
   ```

2. **Test the API with the token**:

   ```bash
   SERVICE_URL=$(kubectl get route -n osac fulfillment-api -o jsonpath='{.spec.host}')

   curl -k -H "Authorization: Bearer ${TOKEN}" \
     https://${SERVICE_URL}/api/fulfillment/v1/cluster_templates
   ```

### 5. Verify Authorization

Test that authorization rules are working:

1. **Test as a client user** (should have limited access):
   - Login with a regular Keycloak user: `osac login <address> --user alice --password ...`
   - Verify access to allowed methods: `osac get cluster`, `osac get computeinstance`
   - Verify denial of admin-only methods (e.g., hub operations)

2. **Test as a tenant admin** (should have client + user management access):
   - Login with a user that has a `tenant-admin` RoleBinding in the target tenant
   - Verify access to user management: `osac get user`

3. **Test as an admin** (should have full access):
   - Login with an admin service account using client credentials flow
   - Verify access to all methods including private APIs

## Troubleshooting

### Keycloak Pod Not Starting

- Check pod logs: `kubectl logs -n keycloak <pod-name>`
- Verify database connectivity
- Check certificate configuration

### Token Validation Failing

- Verify the issuer URL matches exactly (including protocol, hostname, port, and path)
- Check that Keycloak is accessible from the fulfillment service pods
- Verify the realm name is correct (`osac`)
- Check network policies if using them

### Authorization Denied

- Verify the user has the correct authentication method
- Check the authorization interceptor logs
- Verify the subject name mapping in the authorization policy

### Certificate Issues

- Ensure cert-manager is installed and working
- Verify the issuer is correctly configured
- Check certificate status: `kubectl get certificates -n keycloak`

## Additional Resources

- [Keycloak Documentation](https://www.keycloak.org/documentation)
- [Service Chart README](charts/service/README.md)
