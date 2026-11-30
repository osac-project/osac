# Secrets Management Configuration

This guide is for cloud provider administrators connecting OSAC to an existing
Vault deployment. **For production, deploy and operate Vault before installing
OSAC.** OSAC does not install, initialize, unseal, back up, or upgrade Vault.
As with an external PostgreSQL database, Vault must be available when OSAC starts.

For creating and using OSAC Secrets after deployment, see
[Managing Secrets](../secrets-guide.md).

## Vault options and versions

This guide uses HashiCorp Vault terminology and CLI commands. OpenBao is also
an option because it provides the Vault-compatible API that OSAC needs.

- **HashiCorp Vault Enterprise 1.1 or later.** A self-managed Vault deployment needs to
  provide namespace support which requires an [Enterprise license](https://developer.hashicorp.com/vault/docs/enterprise/namespaces).
- **OpenBao 2.3.1 or later.** This was the first released version with
  [namespace support](https://openbao.org/docs/2.3.x/release-notes/2-3-0/).

OSAC creates one child namespace per tenant under a parent namespace (normally `osac`).
These are Vault namespaces, not Kubernetes namespaces.

The `osac-infra` chart can deploy OpenBao for testing and CI. This bundled
instance is not intended for production. For production, set
`bundledVault.enabled: false` in the `osac-infra` values file and configure
`service.vault` in the separate `osac` values file to point at your existing
Vault. See the [Helm deployment guide](helm-deployment-guide.md) for the install
order, or the [customer install guide](customer-install-guide.md) if the
infrastructure layer is already installed.

## Prerequisites

The Keycloak-specific steps apply to legacy Vault login. For direct login see
[Authenticate Fulfillment workloads directly to Vault](#authenticate-fulfillment-workloads-directly-to-vault).

Check these prerequisites with the administrators of Vault and
[Keycloak](../keycloak-configuration.md):

- Vault is initialized, unsealed, and reachable over HTTPS from the OSAC
  namespace. Provide its CA certificate to OSAC if the cluster does not already trust it.
- Vault can reach Keycloak's OIDC discovery URL and trust its certificate.
  The issuer URL must exactly match the `iss` claim in Keycloak access tokens.
- For production, create a dedicated Keycloak client such as `osac-vault`.
  Enable client authentication and service accounts so it can use the client
  credentials grant. Give its access token an audience mapper for `osac-api`
  (or your chosen `keycloakAudience` value). The token's `azp` claim must be
  `osac-vault`; the Vault role below checks it. This client needs no Keycloak
  realm-management roles.
- In the OSAC release namespace, provide that client's secret in a Kubernetes
  Secret under the key `client-secret`. Set `service.vault.keycloakClientId` to
  the same client ID and reference the Secret in `service.vault.credentials`.
  The installer provides `osac-controller` and its credentials for dev/CI; you
  can keep using them there without creating a dedicated client.

To read the client ID from the existing credential volume, leave
`service.vault.keycloakClientId` empty and project a second item named
`client-id`. For example:

```yaml
service:
  vault:
    keycloakClientId: ""
    credentials:
      - secret:
          name: fulfillment-vault-credentials
          items:
            - {key: client-id, param: client-id}
            - {key: client-secret, param: client-secret}
```

Each token request checks the projected `client-id` file with one bounded
read, even when a fresh Keycloak token is cached. Once Kubernetes projects a
new ID, this check drops the cached token immediately instead of waiting for
it to expire. The new grant reads the current ID and secret. Fulfillment
reads the `client-secret` file only when it makes a new grant.

Change the ID and secret together, in this order:

1. Create the new Keycloak client.
2. As a Vault administrator, update the externally managed `lifecycle` JWT
   role in the parent namespace to accept both the old and new client IDs.
   Set `bound_claims.azp` to a list, for example
   `{"bound_claims": {"azp": ["osac-vault-old", "osac-vault-new"]}}`, and
   preserve the other role settings. The controller does not update this role
   and needs it to log in and reconcile tenant roles.
3. Put the new ID and secret in the projected Secret. Both Fulfillment
   workloads read the same projection.
4. Reconcile every existing tenant so its role is rebound. Tenants reconcile on
   events and on the controller's startup and periodic synchronization, which
   defaults to every hour and is disabled when `service.controller.sync` is
   `false`. With synchronization enabled, restart the controller to reconcile
   all tenants immediately:
   `kubectl rollout restart deployment/fulfillment-controller -n <release-namespace>`.
   If it is `false`, enable it for the cutover, restart, and restore the value
   afterwards.
5. Confirm the binding for every tenant by enumerating the parent's child
   namespaces, which includes `system` and `shared`. Set the parent namespace
   and the new client ID, then fail the check on any mismatch:

   ```sh
   set -euo pipefail
   VAULT_PARENT=osac
   NEW_CLIENT_ID=osac-vault-new
   namespaces=$(vault namespace list -format=json -namespace="$VAULT_PARENT")
   tenants=$(jq -r 'if type == "array" then .[] else error("unexpected namespace list") end' <<<"$namespaces")
   for tenant in $tenants; do
     vault read -format=json -namespace="$VAULT_PARENT/${tenant%/}" auth/jwt/role/service-access |
       jq -e --arg id "$NEW_CLIENT_ID" '.data.bound_claims.azp[0] == $id' >/dev/null
   done
   ```

   The command must succeed without output. A tenant without a Vault namespace
   has no role bound to the old ID and gets one at its next reconcile. Logins
   with the new ID fail until a tenant's role names it.
6. Once both workloads use the new ID and tenant logins succeed, remove the old
   client ID from the parent `lifecycle` role's `bound_claims.azp`.

If the ID file is temporarily unreadable, Fulfillment can retain a fresh cached
Keycloak token. If another pod has already rebound a tenant role to the new ID,
a retained token for the old ID can still fail the tenant role's `azp` check
even though the issuer accepts it.

The projected Secret must be writable only by cluster administrators. Its value
is bound into each tenant's Vault role on reconcile, so anyone who can change it
can change which client those roles trust. The token cache is in memory, so a
values change that switches the ID source restarts the pod and clears it.

## Authenticate Fulfillment workloads directly to Vault

The default `keycloak` mode uses the static credential described below. To opt
in to `workload` mode, first verify that the backend can validate the cluster's
RS256 service-account JWTs. OSAC does not use Keycloak or TokenReview for this
login. Do not use a Kubernetes legacy service-account-token Secret.

Use the actual HTTPS `iss` for this cluster. Vault must be able to discover
its keys over verified HTTPS, **without** a Kubernetes API bearer token. If
OIDC discovery requires authentication, set `workloadJWKSURL` to a trusted
HTTPS mirror of this issuer's public JWKS. The mirror must follow key rotation.
Do not enable anonymous access to the Kubernetes API. Use a distinct issuer
or trust boundary per cluster, and protect the configured key source. Both
controller-created tenant mounts and the administrator-managed parent mount
must trust the same issuer, verification keys, and key-source CA.

For a new deployment, configure `service.vault` in the platform values file:

```yaml
service:
  vault:
    authMode: workload
    workloadIssuer: https://kubernetes.default.svc.cluster.local # use the actual issuer
    workloadIssuerCAConfigMap: kube-root-ca.crt # ca.crt for discovery, not the Vault server CA
    keycloakClientId: ""
    credentials: []
```

Retain the normal Vault endpoint, namespace, engine mounts and Vault server
CA settings. For a public CA, an empty `workloadIssuerCAConfigMap` uses the
backend's system roots. Supply the same trust settings under `bundledVault` in
the **infra** values file for bundled OpenBao, with `authMode: workload`.
The top-level `osacNamespace` must match the platform release namespace.
The installer Makefile uses the same namespace for both, and the login probe
below verifies the parent role binding. Bundle bootstrap owns the parent role.
The controller owns the roles in tenant namespaces. The endpoint should serve
requests directly (active Vault or request forwarding), not redirect them to a
different server.

For **external Vault Enterprise**, a Vault administrator first creates the
parent namespace and installs the `lifecycle` policy documented in [Prepare
Vault](#prepare-vault). Reserve the `osac-workload` JWT mount exclusively for
OSAC. From the admin workstation, with `VAULT_ADDR` and TLS trust configured:

```sh
vault auth enable -namespace=osac -path=osac-workload jwt
vault write -namespace=osac auth/osac-workload/config \
  bound_issuer="$WORKLOAD_ISSUER" oidc_discovery_url="$WORKLOAD_ISSUER" \
  oidc_discovery_ca_pem=@issuer-ca.pem jwt_supported_algs=RS256
vault write -namespace=osac auth/osac-workload/role/lifecycle \
  role_type=jwt user_claim=sub bound_audiences=osac-vault \
  bound_subject="system:serviceaccount:${OSAC_RELEASE_NAMESPACE}:fulfillment-vault-controller" \
  token_policies=lifecycle token_ttl=600 token_explicit_max_ttl=600 \
  clock_skew_leeway=-1 expiration_leeway=-1 not_before_leeway=-1
```

For a JWKS mirror substitute `jwks_url` and `jwks_ca_pem` for the two discovery
settings and keep `bound_issuer`. Do not overwrite a mount shared by other
applications. Do not grant Kubernetes token-review or broad Kubernetes RBAC to
these accounts. Restrict who can create pods using the accounts or request
tokens for them. The regular Kubernetes API token and CA used by Fulfillment's
existing Kubernetes authentication are separate from the Vault-only projection.

The controller uses `fulfillment-vault-controller` only for lifecycle login.
The `fulfillment-vault-grpc` identity gets a distinct Vault token per tenant,
with `tenant-kv-access` in that namespace. The pod gets a projected token with
audience `osac-vault` and requested lifetime 600 seconds. Each new Vault login
rereads the projection. The backend independently issues a Vault lease capped
at 600 seconds. Verify actual Kubernetes token lifetimes and synchronize clocks.
Deleting a pod does not revoke an offline-verifiable JWT or an existing Vault
lease immediately. User authorization at the Fulfillment API is unchanged.

### Upgrade, verify, and roll back

1. Inventory existing tenants, including `system` and `shared`. Back up the
   legacy auth configuration and identify all users of the Keycloak client.
   Keep legacy roles and credentials usable until retirement. Reserve distinct
   `jwt` (legacy) and `osac-workload` mounts.
2. Configure the new parent workload role first. For bundled OpenBao use
   `bundledVault.authMode: prepare`, preserving the Keycloak settings. Check
   that bootstrap completed and the role has the exact controller subject.
   Install the platform with `service.vault.authMode: prepare`, the issuer
   settings, existing legacy credentials, and `prepareGrpcAuthMode: keycloak`.
   The controller still uses legacy login and provisions both child roles.
3. Gate rollout on successful reconcile of **every** tenant. Verify both mounts
   and `auth/osac-workload/role/service-access` for each child: issuer, exact
   `system:serviceaccount:<release>:fulfillment-vault-grpc` subject, audience,
   lease cap and `tenant-kv-access`. Include tenants created during migration.
   Run positive and negative login probes before switching traffic. Do not
   substitute a delay or a pod readiness check for this inventory.
4. Switch `prepareGrpcAuthMode` to `workload` to canary the gRPC path while the
   controller maintains both roles. Verify tenant onboarding, real secret
   CRUD and cross-tenant denial. Switch `service.vault.authMode` to `workload`
   and clear `credentials` and `keycloakClientId`. Confirm all replicas use the
   dedicated service accounts and neither Deployment has a `vault-credentials`
   mount. For bundled OpenBao switch `bundledVault.authMode` to `workload`.
5. Before retirement, roll back by restoring `prepare` with legacy credentials
   and `prepareGrpcAuthMode: workload`. Wait for legacy role coverage,
   especially for tenants created in workload-only mode. Switch the gRPC
   server back to `keycloak`, verify CRUD, then restore legacy-only mode. Do
   not recreate namespaces, KV engines or data during rollback.
6. After the rollback window, retire legacy parent and child login roles and
   revoke or expire outstanding leases under the old method. Disable old auth
   mounts **only** when exclusively owned by OSAC and approved for removal.
   Verify that old client JWTs can no longer log in. Delete a dedicated Vault
   Keycloak credential only after checking all consumers. Dev/CI profiles can
   share the client with the controller API or IdP path: remove its Vault grants,
   not the shared client. After retirement, a Helm rollback alone cannot
   restore legacy access.

### Compatibility evidence

From `fulfillment-service/`, run the isolated backend compatibility check with
`OSAC_TEST_VAULT_BINARY=/absolute/path/to/bao go test -count=1 -run '^TestWorkloadBackendCompatibility$' ./internal/vault`.
It starts an ephemeral TLS dev server and a local test issuer. OpenBao 2.6.2
passed this backend matrix. Vault Enterprise and live Kubernetes projection
need separate environment-specific verification. Use a licensed
namespace-capable `vault` binary for the Enterprise run. The test covers
backend JWT validation, signing-key rollover, tenant provisioning, KV,
legacy-to-workload migration, rollback, and legacy login retirement. It does not validate a cluster's actual issuer reachability,
projection refresh, or admission and RBAC configuration.

For a prepared disposable cluster, run this probe from `osac-installer/` with
an explicitly selected Kubernetes context and permission to request test tokens
for the two service accounts. Set `VAULT_TOKEN` to a token with `read` access
to `auth/osac-workload/role/lifecycle` in the parent Vault namespace. The probe
uses that token only to read the role, not to test logins. Substitute the
existing release, parent and tenant namespaces. The probe uses real Kubernetes
TokenRequests and verified Vault TLS. It does not print token values.

```sh
python3 scripts/check-vault-workload-logins.py --context "$DISPOSABLE_CONTEXT" \
  --namespace "$OSAC_RELEASE_NAMESPACE" --vault-address "$VAULT_ADDR" \
  --ca-file "$VAULT_CACERT" --parent osac --tenant "$TEST_TENANT"
```

Before production rollout, test the deployed Fulfillment onboarding and secret
suites on an authorized disposable cluster for each supported backend. Observe
continued secret access after kubelet rotates a token without restarting the
pod. Verify wrong audience, expired and wrong-account tokens fail, controller
tokens lack direct KV rights, gRPC tokens lack lifecycle rights, and a token
issued in one tenant cannot access a sibling namespace. Rehearse the migration
and rollback with existing data. A successful local render or TLS dev-server
test is not evidence of a live Enterprise or Kubernetes cutover.

## Prepare Vault

Create the parent namespace, enable JWT authentication there, and grant a
lifecycle role permission to create and configure tenant namespaces. Run the
following commands with an administrator token against your existing Vault.
Replace the issuer URL and client ID to match Keycloak.

```sh
vault namespace create osac
vault auth enable -namespace=osac -path=jwt jwt
vault write -namespace=osac auth/jwt/config \
  oidc_discovery_url=https://keycloak.example.com/realms/osac \
  default_role=lifecycle
```

If Keycloak uses a private CA, add `oidc_discovery_ca_pem=@/path/to/keycloak-ca.pem`
to the `auth/jwt/config` command. This trust setting is on Vault; the OSAC CA
bundle below serves the connection in the other direction.

Create a policy with the permissions OSAC needs for tenant namespace setup and
deletion. Save this as `lifecycle.hcl`:

> **Scope:** The commands below create this policy and its JWT role in the
> Vault `osac` namespace. Vault interprets the policy paths relative to that
> namespace; `+` matches any immediate child namespace. This grants broad
> control over OSAC's child namespaces, including their mounts, auth methods,
> and policies, but does not grant access to Vault's root or sibling namespaces.
> Keep the `osac` parent namespace dedicated to OSAC.

```hcl
path "sys/namespaces/*" {
  capabilities = ["create", "read", "update", "delete", "list", "sudo"]
}
path "sys/namespaces" {
  capabilities = ["list"]
}
path "+/sys/mounts/*" {
  capabilities = ["create", "read", "update", "delete", "sudo"]
}
path "+/sys/mounts" {
  capabilities = ["read", "list"]
}
path "+/sys/policies/*" {
  capabilities = ["create", "read", "update", "delete", "list", "sudo"]
}
path "+/sys/auth/*" {
  capabilities = ["create", "read", "update", "delete", "list", "sudo"]
}
path "+/auth/*" {
  capabilities = ["create", "read", "update", "delete", "list", "sudo"]
}
```

Create the policy and a JWT role limited to your Keycloak client. The `azp`
value below must match its client ID.

```sh
vault policy write -namespace=osac lifecycle lifecycle.hcl
vault write -namespace=osac auth/jwt/role/lifecycle - <<'JSON'
{
  "role_type": "jwt",
  "bound_audiences": ["osac-api"],
  "bound_claims": {"azp": "osac-vault"},
  "user_claim": "sub",
  "token_policies": ["lifecycle"],
  "token_ttl": "1h"
}
JSON
```

OSAC creates each tenant's child namespace, KV v2 mount, JWT method, service
role, and access policy after the tenant is created in OSAC. It also sets up
these resources for its built-in `system` and `shared` tenants after startup.
You do not need to create those tenant resources by hand.

## Configure the OSAC instance

After creating the OSAC release namespace and the Keycloak client, store the
client's secret in that namespace. The example below uses `osac`; substitute
your release namespace if different. Save the client secret to a local file and
create a Kubernetes Secret:

```sh
oc -n osac create secret generic osac-vault-credentials \
  --from-file=client-secret=/path/to/osac-vault-client-secret
```

Reference that Secret in your instance values file:

```yaml
service:
  vault:
    endpoint: https://vault.example.com:8200
    namespace: osac
    kvMountPath: secret
    lifecycleMountPath: jwt
    lifecycleRole: lifecycle
    keycloakIssuerUrl: https://keycloak.example.com/realms/osac
    keycloakClientId: osac-vault
    keycloakAudience: osac-api
    credentials:
      - secret:
          name: osac-vault-credentials
          items:
            - key: client-secret
              param: client-secret
    caBundle:
      configMap: vault-ca-bundle
```

Create `vault-ca-bundle` in the OSAC release namespace with trusted PEM
certificates under the key `bundle.pem`:

```sh
oc -n osac create configmap vault-ca-bundle \
  --from-file=bundle.pem=/path/to/vault-ca.pem
```

Omit `caBundle.configMap` when the existing shared CA pool already trusts Vault.
Keep credentials out of the values file. Set
`keycloakIssuerUrl` to the same issuer used by `service.auth.issuerUrl`; the
other values must match the parent namespace, JWT role, and Keycloak client
configured above. The fulfillment chart requires Vault settings when the
service is enabled; an empty endpoint is not a supported configuration.

## Verify after deployment

After installing or upgrading OSAC with these settings, expect:

1. The `fulfillment-grpc-server` and `fulfillment-controller` deployments
   become available. The gRPC server logs `Vault health check passed` during
   startup.
2. After OSAC finishes its initial setup, `vault namespace list -namespace=osac`
   shows namespaces for OSAC's built-in `system` and `shared` tenants. These
   provide a check immediately after deployment.

The tenant namespace confirms that OSAC authenticated to Vault and provisioned
resources there. Deployment readiness and the startup health check only show
that the services started and Vault responded.

## Troubleshooting

- No `Vault health check passed` log entry: check Vault's endpoint, DNS, TLS
  trust, and whether Vault is initialized and unsealed.
- No child namespace appears for a tenant: check the
  `fulfillment-controller` logs for `Failed to provision vault namespace for tenant`.
  Confirm the parent namespace and lifecycle policy, then compare the Keycloak
  token's `iss`, `aud`, and `azp` claims with the Vault JWT configuration.
