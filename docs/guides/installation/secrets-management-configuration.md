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
# the auth table itself: enableJWTAuth lists it to reuse an existing
# jwt/ mount on re-reconcile, like +/sys/mounts for mountEngine
path "+/sys/auth" {
  capabilities = ["read"]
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
