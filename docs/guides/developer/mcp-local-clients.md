# Connect Codex and MCP Inspector to a local OSAC MCP endpoint

This guide covers the opt-in MCP endpoint in a local OSAC development
deployment. It offers `check_connection`, `list_resources`, `get_resource`,
`create_network_resource`, `delete_network_resource`,
`create_compute_instance`, `update_compute_instance`,
`set_compute_instance_power`, `restart_compute_instance`, and
`delete_compute_instance`, `create_project`, and `update_project`, plus the
catalog-offering Create, Update, Publish, and Delete tools. Call the read-only
`check_connection` diagnostic before provisioning to verify the signed-in
identity and permission summary. The write tools are experimental; use a
development deployment and an account authorized for the intended tenant. The
endpoint is disabled by default.

The examples use development settings and a shared Keycloak client fixture.
For another deployment, obtain its connection values and public OAuth client
registration from the deployment operator.

## Install the Kind development endpoint

From the repository root, a fresh `dev-full` installation with MCP enabled is
one Make command:

```bash
export PROFILE=dev-full
export KUBECONFIG="$HOME/.kube/osac-dev-kind-root.kubeconfig"
make -C osac-installer install \
  PLATFORM=kind PROFILE="$PROFILE" NS=osac \
  INFRA_VALUES_EXTRA='--values values/dev/kind-infra-devfull.yaml --values values/dev/mcp.yaml' \
  EXTRA_HELM_ARGS='--values values/dev/mcp.yaml --set-string global.mcp.issuerURL=https://keycloak.osac.localhost:8443/realms/osac --set-string global.mcp.exchangeTokenEndpoint=https://keycloak.osac.localhost:8443/realms/osac/protocol/openid-connect/token'
```

This profile also installs the local VM stack, seeds a sample catalog, and
onboards `tenant1`; sign in as `tenant1_user` or `tenant1_admin` to see its
resources. The smaller `PROFILE=dev` profile installs the control plane but
does not seed a tenant or any of the MCP resource types, so empty lists
are expected on a fresh installation.

The Kind infrastructure step registers a dedicated confidential MCP resource
client in Keycloak and puts its generated exchange secret in the `osac`
namespace. The Kind instance profile supplies the client ID and Secret name to
the MCP deployment. If you enabled MCP on a cluster installed before this
token-exchange setup, rerun the infrastructure step before `install-osac`:

```bash
make -C osac-installer install-infra PLATFORM=kind PROFILE=dev-full NS=osac \
  INFRA_VALUES_EXTRA='--values values/dev/kind-infra-devfull.yaml --values values/dev/mcp.yaml'
```

The MCP client's access token is scoped to the MCP URL; the server exchanges
it for a separate API token for the same user when a tool runs.
If you change the MCP host or port, set
`global.mcp.exchangeClientID=<external-https-url-with-trailing-slash>` on both
Helm releases: add it to `INFRA_VALUES_EXTRA` for `install-infra` and to
`EXTRA_HELM_ARGS` for `install-osac`. Set
`global.mcp.publicURL=<external-https-url-with-trailing-slash>` on both
releases as well. The connection URL used by Codex or Inspector may omit that
slash; the OAuth resource identifier must be identical in Keycloak, the MCP
metadata, and the exchange client ID.

MCP runs from the **Fulfillment service image**; it has no separate image to
build or push. To update an existing `dev-full` Kind installation with current
MCP source, run these commands from the repository root. Use the same container
runtime as Kind (see the [installer's local-image instructions](../../../osac-installer/README.md#full-local-dev-environment-profiledev-full-kind-only)):

```bash
export PROFILE=dev-full
export KUBECONFIG="$HOME/.kube/osac-dev-kind-root.kubeconfig"
export FULFILLMENT_IMAGE_TAG=mcp-dev
make -C fulfillment-service image-build \
  IMG="localhost/fulfillment-service:$FULFILLMENT_IMAGE_TAG"
make -C fulfillment-service kind-load-image \
  IMG="localhost/fulfillment-service:$FULFILLMENT_IMAGE_TAG" NS=osac
make -C osac-installer install-osac \
  PLATFORM=kind PROFILE="$PROFILE" NS=osac \
  EXTRA_HELM_ARGS="--values values/dev/mcp.yaml --set-string global.mcp.issuerURL=https://keycloak.osac.localhost:8443/realms/osac --set-string global.mcp.exchangeTokenEndpoint=https://keycloak.osac.localhost:8443/realms/osac/protocol/openid-connect/token --set-string service.images.service.repository=localhost/fulfillment-service --set-string service.images.service.tag=$FULFILLMENT_IMAGE_TAG --set service.images.service.pullPolicy=Never"
```

On a fresh cluster, run:

```bash
make -C osac-installer install-infra PLATFORM=kind PROFILE=dev-full NS=osac \
  INFRA_VALUES_EXTRA='--values values/dev/kind-infra-devfull.yaml --values values/dev/mcp.yaml'
```

Run this before `image-build`, and run
`make -C osac-installer install-devstack PLATFORM=kind PROFILE=dev-full NS=osac`
after `install-osac`.
In a new worktree, first run
`helm dependency build osac-installer/charts/osac-devstack` so the local
`awx-operator` chart dependency is available.
Passing `PROFILE=dev-full` to `install-osac` applies the dev-full OSAC values
but does **not** install the `osac-devstack` Helm release or seed `tenant1` and
the catalog. If that release is missing from `helm list -n osac`, run the
`install-devstack` command above. After it finishes, sign in again as
`tenant1_user` or `tenant1_admin` so the new token includes tenant membership.
The cluster must exist before `kind-load-image` runs. Loading a rebuilt image
restarts workloads already using that tag; `install-osac` also applies a new
image tag or MCP values. The override applies to both the Fulfillment API and
MCP server. A `localhost/` image with `pullPolicy=Never` must be loaded into
Kind; no registry push is needed. Keep `EXTRA_HELM_ARGS` on the `install-osac`
invocation so it does not affect unrelated Helm installs.

## Get connection values

Ask the deployment operator for:

- The **externally reachable HTTPS MCP URL** configured with
  `global.mcp.enabled` and `global.mcp.publicURL`. The URL must be reachable
  from the machine running Codex. An in-cluster service name is not a
  workstation URL.
- The HTTPS OAuth issuer URL reachable from both Codex and the browser.
- A public OAuth client ID. The development Keycloak fixture provides
  `osac-mcp-client` when `devFixtures.enabled` is set. That shared fixture is
  for development only. For another deployment, use the client ID registered
  for your host.
- The CA bundle that signs the MCP and issuer certificates, if your
  workstation does not already trust them. For the development installation,
  the operator can obtain the public CA bundle from the `ca-bundle` ConfigMap
  in the OSAC namespace, key `bundle.pem`. It contains CA certificates, not
  a private key. Keep it outside the repository.

For example, the operator can extract that bundle with:

```bash
oc -n <osac-namespace> get configmap ca-bundle \
  -o go-template='{{ index .data "bundle.pem" }}' > /path/to/osac-ca-bundle.pem
```

For the local Kind `PROFILE=dev-full` installation, use this copyable path
outside the repository and verify both HTTPS endpoints:

```bash
export KUBECONFIG="$HOME/.kube/osac-dev-kind-root.kubeconfig"
export OSAC_MCP_URL='https://mcp.osac.localhost:8443'
export OSAC_ISSUER_URL='https://keycloak.osac.localhost:8443/realms/osac'
mkdir -p "$HOME/.config/osac"
kubectl -n osac get configmap ca-bundle \
  -o go-template='{{ index .data "bundle.pem" }}' \
  > "$HOME/.config/osac/ca-bundle.pem"
export OSAC_CA_CERTIFICATE="$HOME/.config/osac/ca-bundle.pem"
openssl x509 -in "$OSAC_CA_CERTIFICATE" -noout -subject
curl --fail --show-error --cacert "$OSAC_CA_CERTIFICATE" \
  "$OSAC_MCP_URL/.well-known/oauth-protected-resource" | \
  jq -e --arg resource "$OSAC_MCP_URL/" '.resource == $resource'
curl --fail --show-error --cacert "$OSAC_CA_CERTIFICATE" \
  "$OSAC_ISSUER_URL/.well-known/openid-configuration"
```

For `PROFILE=dev`, use `$HOME/.kube/osac-dev-kind.kubeconfig` and
`https://keycloak.keycloak.svc.cluster.local:8443/realms/osac` instead. That
issuer's hostname needs a workstation `/etc/hosts` entry mapping it to
`127.0.0.1`; `dev-full` uses `keycloak.osac.localhost` and needs no such entry.

For another deployment, replace these placeholders and verify its endpoints:

```bash
export OSAC_MCP_URL='https://<mcp-host>'
export OSAC_ISSUER_URL='https://<issuer-host>/realms/osac'
export OSAC_CA_CERTIFICATE='/path/to/osac-ca-bundle.pem'

curl --fail --show-error --cacert "$OSAC_CA_CERTIFICATE" \
  "$OSAC_MCP_URL/.well-known/oauth-protected-resource"
curl --fail --show-error --cacert "$OSAC_CA_CERTIFICATE" \
  "$OSAC_ISSUER_URL/.well-known/openid-configuration"
```

The first response should identify the MCP resource and its authorization
server. Use the actual issuer from the deployment rather than assuming the
example realm path. If either request fails, resolve DNS, routing, or CA trust
before starting OAuth. If the system already trusts both endpoints, omit the
CA export and the `--cacert` options. Do not disable TLS verification.

### Give Codex the OSAC CA without losing public roots

`CODEX_CA_CERTIFICATE` applies to all of Codex's HTTPS, login, and WebSocket
clients, not just the OSAC MCP server. Pointing it at the OSAC-only CA file can
break Codex's other connections. Codex does not currently provide a CA setting
for one HTTP MCP server. If both OSAC endpoints are already trusted by Codex,
leave `CODEX_CA_CERTIFICATE` unset. See the [Codex environment variable
reference](https://learn.chatgpt.com/docs/config-file/environment-variables)
and [MCP configuration reference](https://learn.chatgpt.com/docs/config-file/config-reference).

This is not macOS-specific; the setting is process-wide on every platform.
On macOS, `/etc/ssl/cert.pem` provides a PEM file of public roots. Append the
OSAC CA to a copy of it, then check both public and OSAC HTTPS before using
the new bundle:

```bash
codex_ca_bundle="$HOME/.config/osac/codex-ca-bundle.pem"
cat /etc/ssl/cert.pem "$OSAC_CA_CERTIFICATE" > "$codex_ca_bundle" &&
  curl --silent --show-error --head --output /dev/null \
    --cacert "$codex_ca_bundle" https://api.openai.com/ &&
  curl --silent --show-error --head --output /dev/null \
    --cacert "$codex_ca_bundle" https://chatgpt.com/ &&
  curl --fail --show-error --output /dev/null \
    --cacert "$codex_ca_bundle" \
    "$OSAC_MCP_URL/.well-known/oauth-protected-resource" &&
  export CODEX_CA_CERTIFICATE="$codex_ca_bundle"
```

If a check fails, the command does not export the new Codex setting. On other
operating systems, use that OS's trusted PEM CA bundle instead of
`/etc/ssl/cert.pem`. The combined bundle trusts the OSAC CA for all Codex
connections, so use only a CA from a development deployment you control.
Rebuild it after the Kind CA changes. Launch Codex from the shell with the
verified setting, or follow the desktop guidance below.

For either Kind profile, set
`global.mcp.publicURL=https://mcp.osac.localhost:8443/`. Its MCP URL is
`https://mcp.osac.localhost:8443`. The `dev-full` issuer is
`https://keycloak.osac.localhost:8443/realms/osac`; the plain `dev` issuer and
its host mapping are noted above. The browser must also trust the development
CA.

## Register the callback and sign in

For the Kind development installation, the `osac-mcp-client` fixture already
allows `http://localhost:8091/callback`. Configure Codex with that fixed
callback in `~/.codex/config.toml`:

```toml
[mcp_servers.osac]
url = "https://mcp.osac.localhost:8443"
default_tools_approval_mode = "writes"

[mcp_servers.osac.oauth]
client_id = "osac-mcp-client"
callback_url = "http://localhost:8091/callback"
callback_port = 8091
```

If `codex mcp add` already created these tables, edit the existing entries
instead of adding duplicate tables. Both callback settings matter: the port
in `callback_url` does not configure Codex's local listener. Keycloak must
accept the exact callback Codex sends. The development client uses
authorization code with PKCE and has no client secret.

For another development deployment, `codex mcp add` can set the public client
ID, but it has no dedicated callback URL or port flags:

```bash
codex mcp add osac --url "$OSAC_MCP_URL" \
  --oauth-client-id osac-mcp-client
```

Replace `osac-mcp-client` if the deployment uses a different public client.
Register the **exact callback URL printed by Codex** as an allowed redirect
URI for that client's Keycloak registration before login; the fixture's 8091
entry does not automatically cover a different Codex callback. Do not add a
wildcard redirect. The CLI's `-c` options override configuration for that
invocation and do not persist a server-specific callback port; use
`config.toml` for a repeatable fixed callback. See the
[Codex MCP documentation](https://developers.openai.com/codex/mcp) for callback
selection and issuer support.

Then authenticate as the intended OSAC caller:

```bash
codex mcp login osac
codex mcp list
```

Set `default_tools_approval_mode = "writes"` in the existing
`[mcp_servers.osac]` table if you used `codex mcp add`; it is included in the
Kind example above. This makes Codex ask before invoking tools that are not
marked read-only.
Restart Codex, use `/mcp` to confirm the connection and 16 available tools,
call `check_connection` before provisioning, and try a read request first.
For any write, inspect the target and check that Codex presents a separate
approval prompt for the write call. Use the power tool for start or stop and
the restart tool only for an explicit restart; they remain separate from
delete. A conversation request alone is not the host approval step. OSAC
still authorizes each call as the signed-in user through the public
Fulfillment API.

## Explore with MCP Inspector

Inspector uses `NODE_EXTRA_CA_CERTS` to trust the public CA bundle extracted
from Kind's `ca-bundle` ConfigMap. Codex uses the separate combined bundle
above; Node does not use Codex's setting or `curl --cacert`.
For either Kind profile, use the CA file extracted above. The commands set
the MCP URL and CA path explicitly so they also work in a new shell. They
create a temporary Inspector configuration with the public client ID and MCP
URL. A separate temporary storage directory prevents an earlier Inspector
login from reusing cached OAuth discovery for a different Kind profile:

```bash
export OSAC_MCP_URL='https://mcp.osac.localhost:8443'
export OSAC_CA_CERTIFICATE="$HOME/.config/osac/ca-bundle.pem"
openssl x509 -in "$OSAC_CA_CERTIFICATE" -noout -subject
INSPECTOR_DIR="$(mktemp -d "${TMPDIR:-/tmp}/osac-mcp-inspector.XXXXXX")"
mkdir -p "$INSPECTOR_DIR/storage"
jq -n --arg url "$OSAC_MCP_URL" \
  '{mcpServers:{osac:{type:"http",url:$url,oauth:{clientId:"osac-mcp-client"}}}}' \
  > "$INSPECTOR_DIR/inspector-osac.config.json"
jq -e '.mcpServers.osac.url != ""' "$INSPECTOR_DIR/inspector-osac.config.json"
MCP_STORAGE_DIR="$INSPECTOR_DIR/storage" \
  NODE_EXTRA_CA_CERTS="$OSAC_CA_CERTIFICATE" \
  npx --yes @modelcontextprotocol/inspector@2.6.0 \
    --config "$INSPECTOR_DIR/inspector-osac.config.json" --server osac
```

In the Inspector web UI, connect to `osac`, leave **OAuth Client Metadata
Document** empty, and complete Keycloak login. Its browser callback is
`http://localhost:6274/oauth/callback`, which the development client allows.
The Tools tab should list the 16 available tools after login.
The browser must trust the Kind CA separately; `NODE_EXTRA_CA_CERTS` applies
to the Node process. `PROFILE=dev-full` uses `keycloak.osac.localhost` as its
issuer, while `PROFILE=dev` uses `keycloak.keycloak.svc.cluster.local`.

## When the connection fails

- A certificate error usually means the MCP route or OAuth issuer is not
  covered by the CA bundle available to the Codex process. Check both `curl`
  requests above and the process environment. A successful `codex mcp login`
  does not prove the shared app server can use the same CA. A desktop app
  launched outside the shell may not inherit a shell export. The Codex CLI
  may also reuse a background app server started before
  `CODEX_CA_CERTIFICATE` was set. Run `codex doctor` with the combined bundle
  and check its Connectivity section before changing the shared daemon. On
  macOS, `launchctl setenv` makes the setting available to future GUI-launched
  processes, but does not change an already running daemon. Only after the
  public and OSAC TLS checks above succeed, exit active Codex sessions and
  restart the shared daemon from an ordinary macOS Terminal:

  ```bash
  export CODEX_CA_CERTIFICATE="$HOME/.config/osac/codex-ca-bundle.pem"
  launchctl setenv CODEX_CA_CERTIFICATE "$CODEX_CA_CERTIFICATE"
  codex app-server daemon stop
  codex app-server daemon start
  codex resume --last
  ```

  Stopping the daemon disconnects other active Codex sessions. To undo this
  setting, run `launchctl unsetenv CODEX_CA_CERTIFICATE`, run
  `unset CODEX_CA_CERTIFICATE` in the shell, and restart Codex. If `/mcp`
  still reports zero tools, check that `stop` and `start` succeeded and that the
  previous daemon process exited; the Codex CLI can otherwise reconnect to
  that old process.
- If Inspector opens the old `keycloak.osac.localhost` issuer after switching
  to `PROFILE=dev`, compare the MCP protected-resource metadata with the
  browser URL. Inspector caches OAuth discovery and tokens per MCP URL. Use
  the temporary `MCP_STORAGE_DIR` above for a fresh login, or choose **Clear
  OAuth state and disconnect** under **Server Settings → Authorization** for
  that server. Clearing the stored state requires a new login.
- If Inspector reports `Failed to create transport: Invalid URL`, inspect
  `.mcpServers.osac.url` in the temporary config. An empty value means
  `OSAC_MCP_URL` was unset when `jq` created it; rerun the complete Inspector
  block above.
- If Inspector reports `The requested resource is invalid, missing, unknown,
  or malformed`, compare its OAuth request's `resource` parameter with the
  protected-resource metadata `resource` and `global.mcp.exchangeClientID`.
  For the Kind example both must be
  `https://mcp.osac.localhost:8443/`, including the trailing slash. Inspector
  sends the slash for a root URL. From this worktree, rerun `install-infra`,
  rebuild and load the Fulfillment image, and rerun `install-osac` with the
  values above; then use a fresh `MCP_STORAGE_DIR` for a new Inspector login.
  Reauthorize Codex too: an access token issued for the earlier slashless
  audience will fail the updated server's audience check.
- An `Invalid parameter: redirect_uri` page means Keycloak rejected the
  callback Codex sent. The Kind development client already allows
  `http://localhost:8091/callback`; configure both `callback_url` and
  `callback_port` as shown above, or register the exact callback printed by
  `codex mcp add`. Avoid a global `*` redirect. For a headless Codex CLI using
  its random-port loopback callback, Keycloak documents special native-app
  handling for the `127.0.0.1` loopback address
  ([Keycloak documentation](https://www.keycloak.org/securing-apps/oidc-layers)).
  In the test realm involved in this incident, the client had only fixed-port
  callbacks. Adding `http://127.0.0.1/callback/*` to that public client's
  redirect list allowed Codex's callback path and ephemeral port. This was a
  live Keycloak edit, not a change to the Kind fixture in this guide; update
  the environment's realm/client provisioning if the setting needs to survive
  a realm rebuild.
- To log in from a host without a browser, keep the Codex process running and
  use its manual callback mode:

  ```bash
  export SSL_CERT_FILE=/path/to/osac-codex-ca-bundle.pem
  codex mcp login osac --scopes offline_access --no-browser
  ```

  Open the printed authorization URL on a browser-capable device and sign in.
  Copy the full callback URL from the browser address bar and paste it into
  the waiting CLI prompt. If the callback page does not load because
  `127.0.0.1` refers to the browser device, the full URL can still be pasted;
  the manual flow does not require forwarding that browser's loopback port to
  the headless host. Keep the issuer and MCP HTTPS routes reachable from the
  Codex host, and set the CA bundle in the shell that starts Codex.
- OAuth state is stored in the Codex user's home/config directory. Log in and
  start new Codex sessions as the same Unix user with the same `CODEX_HOME`
  and CA environment. `codex mcp list` confirms the server configuration, but
  verify a fresh process with a read-only tool call as well; tool names alone
  do not show whether the token exchange works. A fresh Codex CLI process in
  this session successfully called `osac.list_resources` after login.
- A successful login with denied tools means the caller lacks the required
  tenant or resource authorization. Use an appropriately authorized account;
  do not replace the caller with a privileged service token.

For current Codex OAuth and CA behavior, consult the official
[MCP setup](https://developers.openai.com/codex/mcp) and
[CA environment variable](https://learn.chatgpt.com/docs/config-file/environment-variables) guidance.
