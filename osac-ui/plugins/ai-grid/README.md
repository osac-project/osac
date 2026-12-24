# AI Grid provider console

AI Grid provides Overview, Monitoring, Grid clusters, Models, and Subscriptions
as an OSAC UI plugin. The OSAC proxy forwards the signed-in user's requests to
the plugin BFF, which verifies the OSAC access token and requires an OSAC admin.
The AI Grid provider backend runs alongside the BFF and listens on pod loopback.

This port starts from [console PR #203](https://github.com/ai-grid-cloud/ai-grid-provider-console/pull/203).
The frontend keeps its own pnpm lockfile and Perses patches. The Go BFF uses its
own module.

## Build

From this directory, build the plugin image and push it to a registry the cluster
can pull from.

```sh
podman build -t quay.io/example/ai-grid-provider-console:dev .
```

## Register

Deploy the [AI Grid chart](charts/ai-grid-provider-console) with the plugin image,
the provider backend prerequisites, and the issuer and client ID used by OSAC UI.
Set `console.plugin.enabled` to `true`, `console.plugin.oidcIssuerUrl` to the OSAC
issuer URL, and `console.plugin.oidcClientId` to the OSAC UI client ID.

Add the remote to the OSAC installer's `ui.plugins` values. Use the actual AI Grid
Route and Service hostnames.

```yaml
ui:
  plugins:
    - id: ai-grid-provider-console
      url: https://ai-grid.example.com/plugins/ai-grid-provider-console/
      backend:
        url: https://ai-grid-provider-console.ai-grid.svc:8443
```

Include the Service certificate issuer in the OSAC proxy's configured Fulfillment
TLS trust bundle. See the [OSAC plugin guide](../../docs/plugins.md#plugin-backend-routes)
for the proxy configuration and [local development](../../docs/plugins.md#run-a-plugin-locally)
for `PLUGINS_CONFIG`. For local registration, use
`plugins/ai-grid/frontend/plugins.ai-grid.dev.yaml` from `osac-ui/` and run
`corepack pnpm dev:plugin` from this plugin's `frontend/` directory.

Perses dashboards require the OSAC host to provide a style nonce and allow fonts
from the remote origin in its content security policy.

## Select API sources at runtime

`console.plugin.apiRouting` in the chart sets the BFF's `AI_GRID_API_ROUTING`
JSON environment variable. It is served through the provider-admin-only
`/api/v1/provider-config` endpoint. Deploy the updated BFF configuration and reload the
plugin to apply it immediately. The plugin also checks while open and on
returning to the tab.

Tenants, Models, Subscriptions and Clusters default to `provider`. In a Vite
development build, set `models: fulfillment` to browse Models in the list,
details, Overview and subscription selectors through the OSAC
`/api/fulfillment` proxy. The same switch enables model deployment, editing and
deletion against public Fulfillment fixtures.
The plugin pauses subscription writes while those workflows use different API sources.
The plugin reports
invalid or unavailable sources and prevents affected API requests. Perses uses
its own configuration and relay.

The development Models switch also enables the deploy wizard. It reads eligible
cluster names from public Models and uses the configured cluster source for site
and hardware context. Placement changes require unique cluster names. The
wizard supports fixed replicas or KEDA scaling and
sends the All rollout strategy for a new model. Editing sends a locked update
for changed fields, and deletion requires a current version. Subscription
references are shown from the configured subscription read service. Production
stays on the provider path until the merged MaaS service, placement explanations,
hardware, and policy behavior are
verified. Fulfillment writes with an uncertain outcome stay recorded at their
source for reconciliation. The console never replays them against the provider.

Set `clusters: fulfillment` to use the OSAC inventory of registered MaaS spokes.
The selection applies to Grid clusters, Overview, related cluster lookups, and
cluster label edits. Use `clusters: provider` for first enrollment of
unregistered ACM clusters. Fulfillment can re-enroll a registered spoke.
Removal through Fulfillment remains unavailable pending backend-owner confirmation
of the safeguards for the last ingress cluster and clusters serving models.

Before enabling the Fulfillment source for operators, start with
`writesPaused: [clusters]` in a lab. Record the deployed plugin, Fulfillment and
operator revisions and the provider-admin role binding. Verify private
WorkloadClusters List and Get through the authenticated OSAC proxy as a provider
admin, and verify denial of List, Get and Update for an ordinary tenant.
Compare registrations and observed fields with the provider inventory. On an
approved lab registration, lift the pause for a controlled, version-locked
label-only Update. Verify that the requested labels reconcile and that the
cluster's provisioning report is visible after reload. Keep the provider
source for deployments that require first enrollment or removal.

To test public Tenant lookups in a development plugin, set `tenants: fulfillment`
and provide `tenantOrganizationIds` as a one-to-one map from public OSAC tenant
IDs to provider organization IDs. Use fixture records with independently verified
IDs. Monitoring and provider subscription writes keep provider organization IDs. The console never matches names or domains to infer
a mapping. Subscription customer links require an authorized public Get for the
mapped tenant. Production remains on provider Tenants until deployment checks
verify access, identity mapping, and subscriber inference. See the
[tenant migration verification runbook](tools/tenant-migration/README.md).

In a development plugin, set `subscriptions: fulfillment` to read subscription
lists, details, and model references from public Fulfillment. Public subscriptions
identify their customer by OSAC Tenant ID. The page shows the ID when no public
tenant directory entry is mapped. Model links and subscription references are
available when Models and Subscriptions use the same API source.

Create, edit, and delete are available in development when Tenants, Models,
and Subscriptions all use Fulfillment, subscription writes are unpaused, and
the subscription's customer has a verified tenant mapping. A watch reads the
subscription at the source that accepted the write, even after rollback.
Readiness depends on the subscription, its authorization policies, and its
model registrations. Deletion remains pending until the public API reports the
subscription is gone. Models can be deleted only when both catalogs use the
same API source. Production subscription traffic stays on the provider
pending the [activation checks](tools/tenant-migration/README.md#verify-model-identity-and-subscription-delivery).

For a controlled switch or rollback, set `writesPaused: [models]` (or the
affected group) before changing sources. Verify the pause in open operator
sessions. Check outstanding notifications and reconcile uncertain operations
at their recorded origin. A pre-migration watch belongs to the provider. An
unconfirmed operation holds writes to its resource group. Use **Recheck at provider** or **Recheck at Fulfillment** to verify an operation
through its original API. If the console
cannot confirm it, keep the group explicitly paused in `writesPaused` and verify
the final outcome using the original service's authoritative operation history.
Check that processing has ended, including for an operation that never applied.
Use **Record verified outcome** to acknowledge that result and clear the
operation's hold in this tab. The configured group pause stays in effect.
Compare resource identity, visibility
and versions at the destination, switch the configured source with writes
still paused, and reload. Verify the destination's reads before removing the
pause and confirming a single write against a freshly read version. Use only
isolated test fixtures for Fulfillment creates. The pause applies to AI Grid
plugin traffic.

From `frontend/`, run `pnpm run generate:fulfillment` to regenerate the public
Models, Subscriptions and Tenants bindings at `.fulfillment-api-version` and the
private WorkloadClusters bindings at `.fulfillment-workload-clusters-version`.
The private contract comes from [OSAC #3267](https://github.com/osac-project/osac/pull/3267).
`pnpm run check:fulfillment` checks both generated contracts and compares the pinned public
descriptor against `.fulfillment-api-compatibility-version`. The original
baseline from [OSAC #2543](https://github.com/osac-project/osac/pull/2543)
established `MODEL_PHASE_FAILED` at 3 and
`MODEL_PHASE_PARTIALLY_AVAILABLE` at 4. Both pins advanced together once to
[OSAC #3246](https://github.com/osac-project/osac/pull/3246) at `43a56ab497db`.
The reviewed change removes the reservations for Metadata fields 10 and 11
and the names `display_name` and `description`. The new definition adds
`optional string description` at field 10 and matches upstream `main`.
CI checks future source pin updates against this baseline. Before production
activation, update the source pin to the merged revision and run the
descriptor check and plugin tests against it.

## Public catalog compatibility

The catalog comparison used Ryan Johnson's fork at `53d102d7f` and the
Fulfillment draft at `f45019d0`. The shared Models wizard validates HTTP(S)
sources and 0–99 fixed replicas on the public API path. It sends the nested
model URI with explicit cluster-name placement. Model details distinguish
requested placement, including a single `name` label, from cluster reports.
The configured serving runtime is shown independently of the container image.

Public subscription ID conflicts leave the draft open and link to the existing
subscription. Fixture tests cover the conflict, a single Create call and no
automatic read of the other record. Customer selection requires an explicit
verified mapping. Standalone Organizations retain their provider reads, writes,
and IdP fields. Public recovery reads the recorded operation through Fulfillment
and keeps an ambiguous operation pending without resending it.

Production activation still needs the merged MaaS service, authoritative
placement exclusions, and the deployed [tenant and subscriber checks](tools/tenant-migration/README.md).

## Validate

From this directory:

```sh
(cd frontend && corepack pnpm install --frozen-lockfile)
(cd frontend && corepack pnpm typecheck && corepack pnpm lint && corepack pnpm test)
(cd frontend && corepack pnpm build:plugin)
(cd bff && GOWORK=off go test ./... && GOWORK=off go vet ./...)
helm lint charts/ai-grid-provider-console \
  --set console.plugin.enabled=true \
  --set console.plugin.oidcIssuerUrl=https://keycloak.example.com/realms/osac \
  --set console.plugin.oidcClientId=osac-ui
```
