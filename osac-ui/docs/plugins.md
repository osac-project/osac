# UI plugins

OSAC UI loads independently built frontends at runtime through Module Federation.
A plugin can contribute pages and navigation, share React context with its
pages, and optionally serve API requests through its plugin backend.
A configured plugin is trusted executable code in the OSAC UI browser page.

## Configure and enable a plugin

The UI Helm chart's `plugins` list configures which remotes the proxy loads. Each
entry has a unique plugin ID, a frontend base URL, and an optional plugin backend
URL:

```yaml
plugins:
  - id: inventory-console
    url: https://plugins.example.com/inventory/
    backend:
      url: https://inventory-backend.example.com
```

Before rollout, update existing plugin entries to use `backend:`. The proxy
strictly validates plugin configuration and fails to start when it encounters
an unknown field.

Plugin IDs must be unique lowercase RFC 1035 labels: 1–63 characters, starting
with a letter and ending with a letter or digit; letters, digits, and hyphens
are allowed. Frontend and plugin backend URLs must be absolute HTTP(S) URLs
without user info, query strings, or fragments. Plugin backend URLs must not
include a path other than `/`.

Plugin frontend and plugin backend URLs must use HTTPS by default. The proxy
accepts HTTP for either URL only when its environment contains
`PLUGINS_INSECURE=1`; see [plugin backend routes](#plugin-backend-routes). Use
this setting only for local development or explicitly controlled environments.

Adding or removing an entry enables or disables the plugin after the UI proxy
rolls out. No separate approval action is required. A fresh page load reads
`GET /api/plugins`; the endpoint returns only each plugin's `id` and frontend
`url` and sends `Cache-Control: no-store`. Plugin backend URLs stay on the
server. The UI HTML response's CSP includes the exact origins of configured
frontend URLs in `script-src`, `style-src`, `font-src`, `img-src`, and
`connect-src`, and does not add plugin backend origins. Each HTML document also
gets a per-response `style-src` nonce and a matching
`<meta name="csp-nonce" content="…">` so federated plugins that inject styles
(Emotion/MUI, Perses Monitoring) can run under the host CSP. The policy also
sets `style-src-attr 'unsafe-inline'` so the host's React/PatternFly
`style={{…}}` attributes keep working when a style nonce is present.

## Build a remote and define its descriptor

Plugins under `osac-ui/plugins/` use the same runtime extension contract as
externally hosted plugins. To reuse an OSAC package, declare it in the plugin's
`package.json`, make it available to the plugin build, and import through its
public exports. Avoid relative imports into `apps/app-frontend/src`, where
files can move as the host changes.

Build a frontend as a Module Federation remote and serve these files from its
configured base URL:

- `osac-plugin.json` — the plugin descriptor
- `mf-manifest.json` — the Module Federation manifest and remote entry metadata

The Module Federation remote name, descriptor `id`, and configured plugin ID
must match. A descriptor uses `apiVersion: osac.ui.plugin.v1` and
package-qualified extension types from the [extension reference](../libs/extensions/README.md).

This descriptor creates an **Inventory tools** sidebar section and adds the
**Inventory** link to it. The link's `section` matches the new section's `id`.

```json
{
  "apiVersion": "osac.ui.plugin.v1",
  "id": "inventory-console",
  "name": "Inventory Console",
  "extensions": [
    {
      "type": "osac.ui.extension.v1.Route",
      "properties": {
        "path": "/extensions/inventory",
        "component": { "$codeRef": "InventoryPage" }
      }
    },
    {
      "type": "osac.ui.extension.v1.NavigationSection",
      "properties": {
        "id": "inventory-console-tools",
        "label": "Inventory tools"
      }
    },
    {
      "type": "osac.ui.extension.v1.NavigationLink",
      "properties": {
        "id": "inventory",
        "label": "Inventory",
        "path": "/extensions/inventory",
        "section": "inventory-console-tools",
        "allowedRoles": ["admin", "tenant-admin"]
      }
    }
  ]
}
```

To place **Inventory** under the built-in **Infrastructure** section for admins,
use a `NavigationLink` with `"section": "nav-infrastructure"`. See the
[NavigationLink example](../libs/extensions/README.md#osacuiextensionv1navigationlink).

A `$codeRef` resolves a module exposed by the remote. A module name selects its
default export; use `ModuleName.exportName` for a named export. Host and remote
must share compatible singleton instances of React, ReactDOM, `react-router`,
and `react-router-dom` when remote components use the host's React or router
context. PatternFly React packages do not need to be singletons, so a plugin
can bundle its own compatible instance. The host supplies PatternFly CSS;
plugins must not import PatternFly CSS. The host assigns each loaded extension
an ID based on its plugin ID and descriptor position: `<plugin-id>:<index>`.

OSAC UI validates every shared package a remote advertises that also appears in
the host's [shared dependency map](../apps/app-frontend/src/extensions/module-federation-shared.ts).
It checks each manifest `shared[].version` against the host's corresponding
`requiredVersion`. If the host marks a dependency as a singleton, the remote
must mark it as a singleton too. If a plugin uses `@patternfly/react-core`, list
it as shared so the generated manifest exposes its installed version. For a
Vite remote, include the package root and subpaths in `shared`:

```ts
shared: {
  '@patternfly/react-core': {},
  '@patternfly/react-core/': {},
}
```

Leave `singleton` disabled and keep the local fallback enabled. This leaves the
plugin free to use its own PatternFly instance. The host's `^6.0.0` range
rejects an advertised `@patternfly/react-core` version outside PatternFly 6. A
plugin that uses PatternFly but omits it from `shared` does not expose its
version in the manifest and cannot be checked; plugins that do not use
`@patternfly/react-core` do not need these entries.

## Runtime updates and trust

On each application load, the browser fetches the plugin source list, descriptor,
and Module Federation manifest. The plugin source endpoint is not cached. The
remote server or CDN controls caching for its descriptor, manifest, and emitted
assets; configure those response headers to match the remote's release process.
After publishing a compatible remote release, a full page reload discovers it
without rebuilding OSAC UI. An already-open page keeps the code it loaded until
that page is reloaded. There is no host/remote API compatibility guarantee;
coordinate changes to descriptors, exposed modules, or shared dependencies.

A remote runs in the host page and can use the browser capabilities available
to OSAC UI. CSP allows the OSAC UI's own origin and configured frontend origins
as script, style, font, image, and connection sources, with a per-document
style nonce for inline styles from trusted plugin code, but it is not a
JavaScript sandbox and does not authorize backend requests. OSAC UI does not
require signed plugin manifests or Subresource Integrity for remote assets.
Configure only plugin URLs and releases that your organization trusts, and
protect their publishing pipeline and hosting.

## Plugin backend routes

The optional `backend.url` is the server-side upstream for the plugin's
same-origin browser route `/api/plugin/<id>`. The proxy strips that prefix,
binds the route to the configured plugin ID, and never sends the upstream URL
to the browser.
It replaces browser-supplied authorization and identity headers with the
Keycloak access token from the user's OSAC session, removes the OSAC session
cookie, and forwards the token as a bearer token. The plugin backend must
validate the token and authorize every API operation; a navigation policy is
not an API security check.

The proxy requires HTTPS for plugin frontend and plugin backend URLs by default.
Its plugin backend client validates the server certificate and uses the proxy's
`FULFILLMENT_TLS_CA_FILE` trust bundle; for a private plugin backend issuer,
include that CA in the configured bundle. The development-only
`FULFILLMENT_TLS_INSECURE=1` setting also disables outbound certificate
verification; do not set it in deployments. To allow HTTP plugin frontend or
plugin backend URLs, set the exact environment value `PLUGINS_INSECURE=1` on
the OSAC UI proxy process. With an HTTP plugin backend, the user's bearer token
travels over HTTP; with an HTTP frontend, remote code and data load without TLS.
Use this opt-out only when those transports are explicitly acceptable. Values
such as `true` do not enable it.

## Run a plugin locally

Install the OSAC UI dependencies once, from `osac-ui/`:

```bash
pnpm install
```

Start the federation demo remote and the OSAC UI host in separate terminals.
The demo uses HTTP locally, so set the unified HTTP opt-in:

```bash
# From osac-ui/
PLUGINS_CONFIG=plugins/federation-demo-remote/plugins.dev.yaml \
PLUGINS_INSECURE=1 \
FULFILLMENT_API_URL=https://fulfillment.your-env.example.com \
  pnpm dev

# In another terminal, from osac-ui/
pnpm dev:frontend-plugin
```

`PLUGINS_CONFIG` points the OSAC proxy at the YAML file that registers plugin
URLs; it does not start the plugin's frontend or plugin backend processes.
Relative paths are resolved from `osac-ui/`. The OSAC dev proxy reads its OIDC
settings from the local environment or, when available, from the `osac-ui`
ConfigMap and `osac-ui-backend-credentials` Secret in the selected OpenShift project.
`load_oc_credentials` uses the `osac` project by default when
`OSAC_UI_NAMESPACE` is unset; set `OSAC_UI_NAMESPACE` to select another project.
For protected API reflection, log in with `oc` and make sure the proxy can read
those resources. See the [quick start](../README.md#quick-start) for TLS and
namespace overrides.

If a local plugin frontend or plugin backend serves HTTP, set
`PLUGINS_INSECURE=1` on the proxy process. For example:

```bash
PLUGINS_INSECURE=1 \
PLUGINS_CONFIG=plugins/federation-demo-remote/plugins.dev.yaml \
FULFILLMENT_API_URL=https://fulfillment.your-env.example.com \
  pnpm dev
```

The plugin backend issuer must be reachable from the plugin process and match
the issuer trusted by OSAC UI. For an in-cluster plugin backend with a different
CA, add that CA to the proxy's configured TLS trust bundle.
