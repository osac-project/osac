# Onboarding a storage provider to the CSI meta-driver

A phased process for contributing a new storage provider to the OSAC CSI
routing meta-driver (`osac-csi-driver`), from the API contract to a tenant
consuming a volume.

The process is shaped around the three ways provider onboarding has gone
wrong in this repository:

- **Copies get out of sync.** The same provider constant (routing keys,
  socket paths) is repeated in several components, and nothing fails when
  the copies diverge.
- **A half-finished provider ships.** A provider listed in the API or charts
  before its provisioner is written is discovered by a tenant, at provision
  time.
- **Vendor deployments are written by hand.** A controller or node DaemonSet
  written from scratch instead of derived from the vendor's official
  manifests no longer matches what the plugin needs — images, args, mounts,
  privileges. Every check in this process runs against fakes, so the
  mismatch passes all gates and shows up only at runtime against the real
  backend.

Each phase is an independently mergeable change with a gate. Do not start a
phase before the previous gate passes; in particular, never advertise a
provider that has no registered `VendorProvisioner`.

> **Status: GA in practice.** The meta-driver is the de facto CSI driver for
> VMaaS and CaaS tenant clusters. Documentation and code in this tree may lag
> that deployment reality. Component integration against a real backend
> remains a tracked gap (OSAC-4845); CSI sanity coverage uses a fake vendor
> and a fulfillment stub.
>
> **NetApp remains wiring-only.** All four current provider keys
> (`vast`, `netapp`, `pure`, `lvms`) landed in the API at once (OSAC-6412).
> `vast`, `lvms` and `pure` now have operator-side `VendorProvisioner`
> implementations (`pure` runs its controller per tenant on the hub and routes
> `none`). `netapp` has API, chart and AAP wiring but no provisioner, so its
> volumes surface the gap in one of two ways: with a configured
> vendor-controller registry they fail with a `ProviderNotImplemented`
> condition; with no operator route configured at all
> (`OSAC_VENDOR_CONTROLLERS` unset) they stay `Progressing`
> (`osac-operator/internal/controller/volume_controller.go`).
> Completing netapp — or onboarding the first new provider — validates, and
> will likely amend, these steps.

## How the meta-driver routes to a provider

The meta-driver's architecture, flags and deployment are documented in the
[osac-csi-driver README](../../../osac-csi-driver/README.md) and
[charts/csi-backends](../../../osac-csi-driver/charts/csi-backends/README.md).
This section covers only what a provider integration depends on: the routing
model.

```text
Tenant cluster                          Hub / control plane
─────────────                           ───────────────────
StorageClass osac-<tenant>-<tier>
  provisioner: csi.osac.openshift.io
  parameters: osac.tier, tenant   (CaaS classes carry osac.tier only;
                                   tenant identity there comes from the
                                   cluster's fulfillment trust)
        │
        ▼
CSI CreateVolume (meta-driver)
        │  delegates to fulfillment Volume API
        ├──────────────────────────────────────► fulfillment resolves the
        │                                         StorageTier → provider and
        ◄──────────────────────────────────────  returns VolumeInfo
        │                                         (backend, vendor volume id,
        │                                          vendor context)
        │                                        fulfillment creates a Volume CR
        ▼
osac-operator Volume reconciler
  VendorProvisionerRegistry.Lookup(provider)
        │  issues vendor CSI CreateVolume
        ▼
Vendor CSI controller (osac-csi-backends namespace, gRPC :50051)

attach/detach: fulfillment Volume API attach/detach (OSAC-4884, in flight);
               today the interim route proxies vendor controllers through
               the chart's vendorControllers (see Phase 4)
mount:         meta-driver node plugin → vendor node DaemonSet socket
```

Two invariants govern every integration:

- Routing uses `osac.backend` together with `osac.protocol`, for both the
  controller and node plugins. Both are set in the volume context at
  `CreateVolume` time: `osac.backend` from the fulfillment-resolved
  `VolumeInfo.Backend` (which must match the StorageBackend
  `spec.provider`), `osac.protocol` from `VolumeInfo.Protocol`. The
  controller looks up `<backend>/<protocol>` first, then falls back to the
  bare `<backend>` key (`vendorRoute`, `pkg/driver/routing.go`).
- Fulfillment owns the volume lifecycle through the Volume API: create and
  delete, and — with attach/detach joining the Volume API (OSAC-4884,
  0.3 milestone) — controller-side attachment as well. Only the node-side
  mount operation is vendor-proxied.

Attach and detach are no-ops for node-local providers that need no
controller-side attachment (the LVMS/TopoLVM path; a vendor-controller
endpoint of `none`).

## Before you start

Decide the following before touching code; each affects several components:

1. **Routing keys.** Pick the *provider key* (the OSAC product routing alias,
   the value of StorageBackend `spec.provider`, e.g. `netapp`) and, if the
   vendor's own CSI driver has a different identity, the *vendor key* used by
   the charts (e.g. `trident`). They may be equal (`vast`, `pure`). Multiple
   products may share one vendor CSI driver, and a single vendor serving
   multiple protocols may expose several routing keys (`vast` and `vast/nfs`),
   each with its own controller Service.
2. **Controller attach semantics.** Does the provider need a controller-side
   `ControllerPublishVolume`, or is attach a no-op (`none`)?
3. **Tenancy model.** Dedicated (per-tenant credentials and storage-side
   tenants) or shared (one credential, per-tenant scoping constructs). See
   [Multitenancy requirements](#multitenancy-requirements).
4. **Node plugin model.** Some vendors serve a single plugin per process and
   need separate deployments per protocol (VAST block vs NFS); note this early.
5. **Vendor parameters.** Does the provider need settings that must reach its
   CSI driver on every volume (export paths, pool names, target portals)?
   Plan them as StorageBackend parameters — see
   [Backend parameters](#backend-parameters).

**Why step one of the process is an API change:** the provider list is a
closed enum in the API (`buf.validate` `in: ["vast", "netapp", "pure",
"lvms"]`), unlike networking's open, registration-driven managers
(`osac-operator/pkg/networkmanager/networkmanager.go`; see
[review patterns](../../agent-context/review-patterns.md) on pluggable
architectures). Allowing open storage provider keys is in flight (OSAC-6412
follow-up work, plus OSAC-8258). Until that lands, treat the closed enum as
the contract: add the key, regenerate, and validate consumers in the same
change. If the enum opens up, the process stays the same; only Phase 1
changes.

## Provider touchpoints

Every place a provider leaves a mark. The phases below tell you when to
touch each one.

| # | Touchpoint | Location | What goes there |
|---|---|---|---|
| 1 | Provider enum + UI choices | `proto/private/osac/private/v1/storage_backend_type.proto` | provider key, display name, parameters map if the vendor needs one |
| 2 | Generated trees | `proto/public/`, `proto/gen/` | regenerated, committed |
| 3 | Vendor controller chart | `osac-csi-driver/charts/csi-backends/templates/<vendor>-controller.yaml`, `values.yaml` | Deployment + Service (`:50051`), vendor values |
| 4 | Node DaemonSet | `osac-csi-driver/charts/csi-driver/templates/<vendor>-node.yaml` | vendor node plugin container |
| 5 | Chart vendor values | `osac-csi-driver/charts/csi-driver/values.yaml` (`vendors.<vendor>`), `values.schema.json` | image, config, `node.socketPath` |
| 6 | Routing default | same `values.yaml`, `controller.vendorControllers` | `provider=endpoint` (or `none`) |
| 7 | Vendor provisioner | `osac-operator/internal/controller/<vendor>_vendor_provisioner.go`, registry wiring in `cmd/main.go` | provisioning implementation |
| 8 | Wire contract record | `osac-csi-driver/charts/csi-backends/README.md` | verified `CreateVolume` contract + tenancy model |
| 9 | AAP service role | `osac-aap/.../service/roles/csi_driver_install/defaults/main.yaml` | `supported_vendors`, provider→vendor name, controller routes, socket path |
| 10 | AAP template role | `osac-aap/.../templates/roles/osac_csi_storage/defaults/main.yaml` | socket path copy |
| 11 | AAP storage_provider gate | `osac-aap/.../service/roles/storage_provider/defaults/main.yaml` | `storage_provider_vmaas_supported_providers`, resolvable `<provider>_storage` role |
| 12 | Installer | `osac-installer/charts/osac/values.yaml` (`operator.vendorControllers`) | operator-side endpoints |
| 13 | Console | pinned UI bindings baseline, i18n keys, page tests (`osac-ui/`) | provider visible in the StorageBackend page |
| 14 | Provider page | `docs/storage/providers/<vendor>.md` | requirements, tenancy declaration |

## Backend parameters

A StorageBackend can carry vendor-specific settings that must reach the
vendor's CSI driver. The intended shape is a generic `parameters` map on
`StorageBackendSpec`: entries are opaque to OSAC and are copied into every
StorageClass resolved from that backend. Copying is only the declaration,
though — a parameter reaches the vendor only when something reads it:

- The vendor controller's `CreateVolume` request receives them through the
  provisioner (Phase 3), which resolves the backend's parameters hub-side;
  `VendorNFSParams` is the existing precedent.
- A value the node plugin needs reaches the node only when the provisioner
  returns it in `VendorContext`: the meta-driver builds the CSI volume
  context from `VendorContext` (`pkg/driver/controller.go`), not from
  StorageClass parameters.

Today the meta-driver's `CreateVolume` reads only `osac.tier` (or legacy
`tier`), `tenant` and `project` from class parameters, so wiring the reader
for anything else is part of onboarding. See
[StorageBackend](../concepts/storagebackend.md) for the field reference.

The rule of thumb:

- **Cross-vendor concepts get strong types.** Anything every provider can
  express — today, StorageTier's `encryptionEnabled`
  (`storage_tier_type.proto`) — is a first-class field with validation and
  console support.
- **Vendor-specific settings go in the generic map.** Anything only one
  vendor understands (a VAST `vipPoolName`, a Trident export path, an
  iSCSI target portal) is a map entry that only the vendor's provisioner
  and CSI driver interpret.

**The generic map does not exist yet.** `StorageBackendSpec` today has
`provider`, `description`, `endpoint`, `credentials` and `cspManaged`
only. If the provider being onboarded needs vendor-specific StorageClass
parameters, add the map in Phase 1 and carry it through:

1. **Phase 1** — add the map to `StorageBackendSpec` (for example
   `map<string, string> parameters`) in the same proto change as the
   provider key. Keep it opaque: OSAC stores, merges and passes the
   entries through, but never interprets them.
2. **Phase 3** — the provisioner resolves the backend's parameters hub-side
   and merges them into the vendor `CreateVolume` request (the
   `parameters.*` fields of the wire contract recorded in Phase 2), and
   returns every node-required value in `VendorContext`.
3. **Phase 5** — both AAP StorageClass tasks copy the backend's parameters
   into every per-tenant `osac-<tenant>-<tier>` class they create, next to
   `osac.tier`, and the meta-driver is wired to forward them — today it
   reads only `osac.tier`, `tenant` and `project`, so copied entries are
   inert until the pass-through exists. The LVMS task
   (`csi_driver_install/tasks/storage_classes.yaml`) writes only `osac.tier`
   and `tenant` and its immutable-field check rejects anything else; the
   CaaS task (`osac_csi_storage/tasks/ensure_storage_class.yaml`) writes
   only `osac.tier`. Extend both, and the LVMS task's check with them.

What to expect when onboarding a tenant (OSAC-managed backends): the
parameters are set by the Cloud Provider Admin on the backend; tenants
select only the tier by name and never modify them. Every tenant's
StorageClass on that backend carries the same backend parameters.
StorageClass parameters are immutable in Kubernetes, so changing a backend
parameter means recreating the affected per-tenant classes — the AAP task
reports the conflict instead of modifying an existing class in place, and
already-provisioned volumes are not touched. On CSP-managed backends the
Cloud Provider Admin creates and manages the classes; OSAC never copies
parameters into them.

## The process

### Phase 1 — API contract

Add the provider key to
`proto/private/osac/private/v1/storage_backend_type.proto`: the `buf.validate`
`in` list on `StorageBackendSpec.provider` and a matching `choices` entry
(display name shown in the console). Regenerate from `proto/`:

```bash
make generate   # or: make -C proto generate from the repo root
make lint
go build ./...
```

`go build ./...` from `proto/` compiles only the proto module. Build every
consumer from its own directory: `fulfillment-service`, `osac-operator`,
`osac-csi-driver`, `bare-metal-fulfillment-operator`, `osac-notifications`,
plus the nested modules `osac-operator/api` and
`osac-metering/{adapters,metering-service,schema}` — a parent `./...` does
not reach nested modules.

Commit the source and both generated trees; CI checks freshness. Validate the
affected consumers (fulfillment-service, osac-operator, osac-csi-driver).
If the provider needs vendor-specific StorageClass parameters, add the
generic backend parameters map in the same change — see
[Backend parameters](#backend-parameters).

At this point the provider exists in the API but is deliberately advertised
nowhere. A StorageBackend using the new key can be created, but volumes
cannot provision until Phase 3 — with a configured registry they fail with
`ProviderNotImplemented`; with no registry they stay `Progressing`.

**Gate:** both generated trees are regenerated and committed; all consumers
compile; `make -C proto lint` passes.

### Phase 2 — Vendor driver analysis

The OSAC vendor controller and the routed node part are derived from the
vendor's official CSI driver deployment, not written from scratch. Start
from the vendor's official distribution — Helm chart, operator manifests or
raw YAMLs — and analyze both parts before writing any OSAC code.

**Controller part** (the source for the csi-backends Deployment, Phase 4):

- The container that serves the CSI controller plugin and its image —
  repository and tag, pinned exactly as the vendor ships it (e.g.
  `docker.io/vastdataorg/csi`, `registry.connect.redhat.com/netapp/trident`,
  `docker.io/portworx/px-pure-csi-driver`). OSAC reuses vendor images
  verbatim.
- The container args, env and configuration the controller needs (endpoint,
  management host, plugin mode).
- Which sidecars the vendor ships (provisioner, attacher, resizer,
  snapshotter, registrar): OSAC deploys none of them. The operator issues
  raw CSI RPCs to the controller and the meta-driver carries its own
  sidecars, so only the plugin container is deployed.
- Prerequisites the controller assumes: CRDs, TLS certificate or credential
  Secrets, registry pull secrets.

**Node part** (the source for the node DaemonSet, Phase 4):

- The image and the socket **directory** the node plugin uses. The full
  endpoint is `unix://<socketPath>/csi.sock` — the chart appends the socket
  file — so `vendors.<vendor>.node.socketPath` holds only the directory,
  not the whole endpoint. Copy that directory into the four places named
  in Phase 4.
- Required hostPath mounts and privileges: kubelet dir with bidirectional
  mount propagation, host `/dev` or `/host` for device discovery, host
  networking, privileged SCC. Replicate exactly what the vendor's node
  DaemonSet needs and no more, and document deviations from the vendor
  chart in template comments (`vast-node.yaml` is the model).
- Protocol variants that need their own process or sidecars (VAST NFS runs
  statd and rpcbind on the host network).

**Wire contract** (the source for the provisioner, Phase 3):

- The exact `CreateVolume` request the vendor controller accepts:
  `volume_capabilities`, required `parameters`, per-request `secrets`,
  `fs_type` quirks (VAST rejects `fs_type=nfs`), and whether controller-side
  attach is required at all (the `none` route). Verify against a running
  controller where possible and record it in `charts/csi-backends/README.md`
  (touchpoint 8) — the verified VAST contract table there is the model.

This phase changes no repository code; its deliverables feed Phases 3 and 4.

**Gate:** controller and node images identified and pinned; socket path,
mounts and privileges known; the `CreateVolume` wire contract and
prerequisites recorded in `charts/csi-backends/README.md`.

### Phase 3 — Vendor provisioner

Actual provisioning is done by the osac-operator Volume reconciler, which
dials the vendor CSI controller. Implement the `VendorProvisioner` interface
(`osac-operator/internal/controller/volume_controller.go`) and register it in
the `VendorProvisionerRegistry` (`vendor_provisioner_registry.go`), keyed by
the provider key, where the registry is built in `osac-operator/cmd/main.go`
from `OSAC_VENDOR_CONTROLLERS`. `VastVendorProvisioner` is the reference
implementation for the shared-controller model; `PureVendorProvisioner` for
the hub-operated, per-tenant-controller model (routed `none`).

**What belongs in a provisioner.** The `VendorProvisioner` interface, the
registry and the reconcile flow are generic; per-vendor files exist because
three things genuinely differ per vendor:

- **Where the controller runs.** `VastVendorProvisioner` dials a shared
  controller Service per routing key; `PureVendorProvisioner` dials a
  per-tenant controller on the hub whose endpoint comes from the tenant's
  hub Secret; `LvmsVendorProvisioner` creates TopoLVM `LogicalVolume` CRs
  and makes no gRPC calls at all.
- **How credentials and endpoints are sourced.** Each vendor defines the
  shape of its per-tenant hub Secret (`vast-tenant-config-<tenant>`,
  `pure-tenant-config-<tenant>`) and how those values reach the CSI request
  — per-request secrets, headers, or a dedicated controller.
- **The `CreateVolume` parameter mapping** — the wire contract recorded in
  Phase 2 — and what state must be returned in `VendorContext` so retries
  and deletion stay idempotent.

Keep vendor-specific code to those three things. If the provider being
onboarded is a standard CSI gRPC controller reachable at a shared Service
with backend credentials, reuse the existing machinery and add only the
parameter mapping — do not copy a provisioner file; if two implementations
share logic, extract it. The long-term goal is a generic CSI provisioner
parameterized by vendor configuration; a new provider should not introduce
a new controller or credential model without strong justification.

Any vendor-specific parameters the attach path needs later (e.g. VAST
`subsystem`, `vip_pool_name`) must be returned in
`VendorCreateVolumeResponse.VendorContext`: it is synced back through
fulfillment and replayed verbatim in the CSI `VolumeContext` at publish and
stage time.

Test against the fake vendor, not a real backend: the operator's
`MockVendorProvisioner` (Envtest) and the CSI-sanity fake vendor
(`osac-csi-driver/test/sanity/fakevendor_test.go`) are the existing pieces. A
fake vendor CSI controller that asserts the `CreateVolume` wire contract your
provisioner emits is the smallest reliable check; there is no storage
contract suite analogous to `tests/contract/network-task/` yet. Assert the
contract recorded in Phase 2, and update
`charts/csi-backends/README.md` (touchpoint 8) with anything the fake vendor
disproves.

```bash
cd osac-operator
make fmt lint test
```

**Gate:** the provisioner is registered and covered by Envtest-backed tests;
the Phase 2 wire contract holds against the fake vendor.

### Phase 4 — CSI charts

Now — and only now — advertise the provider in the charts.

1. Add a vendor CSI controller template under
   `osac-csi-driver/charts/csi-backends/templates/`, built from the Phase 2
   controller analysis: the vendor's controller image, args and env, with
   the vendor's sidecars dropped, exposed as a Deployment + Service serving
   the raw CSI gRPC API on port 50051 in the `osac-csi-backends` namespace.
   Add a values block with the Phase 2 image pins under
   `charts/csi-backends/values.yaml`:

   ```yaml
   <vendor>:
     enabled: false
     image:
       repository: "<vendor-image>"
       tag: "<tag>"
     service:
       port: 50051
     config: {}   # vendor settings + credentialsSecret reference
   ```

   Document prerequisites (CRDs, certificate or credential Secrets, registry
   pull secrets) in `charts/csi-backends/README.md`.

2. Add a node DaemonSet template (`templates/<vendor>-node.yaml`) derived
   from the Phase 2 node analysis: the vendor's node image running with
   `CSI_ENDPOINT=unix://<socketPath>/csi.sock` and the hostPath mounts and
   privileges the vendor's own DaemonSet needs. Add a `vendors.<vendor>`
   block in `values.yaml` (image, config, `node.socketPath`), and extend
   `values.schema.json` accordingly.

3. Add the routing entry to `controller.vendorControllers` — the provider key
   and the Service from step 1, or `none` when there is no shared controller
   Service to proxy to (node-local providers such as `lvms`, or hub-operated
   controllers such as `pure`):

   ```yaml
   controller:
     vendorControllers: "...,<provider>=<vendor>-csi-controller.osac-csi-backends.svc:50051"
   ```

   This entry is the interim controller-attach surface. Attach and detach are
   moving into the Volume API (OSAC-4884, 0.3 milestone), after which the
   driver delegates attachment to fulfillment instead of dialing vendor
   controllers; expect this surface to shrink, not grow. For a provider
   serving several protocols where one needs controller attach and another
   does not, map the attach-less protocol to `none` explicitly
   (`<provider>/<protocol>=none`, e.g. `vast/nfs=none`): without it, that
   protocol falls back to the bare `<provider>` endpoint and attach goes
   to the wrong controller.

The socket path is duplicated in four places with no automated sync check:
the chart values here, the AAP service role (Phase 5), the AAP
`osac_csi_storage` template role, and the `csi_driver_install`
integration-target assertions. Keep all four identical by hand — there is
no automated check that catches a mismatch.

```bash
cd osac-csi-driver
helm lint charts/csi-backends
helm lint charts/csi-driver
make test
```

**Gate:** both charts lint; `make test` passes; socket path copies are
identical; `vendorControllers` advertises only providers with a registered
provisioner.

### Phase 5 — Deployment automation

Add the provider to the AAP role
`osac-aap/collections/ansible_collections/osac/service/roles/csi_driver_install/defaults/main.yaml`:

```yaml
csi_driver_install_supported_vendors:
  # - <provider>
csi_driver_install_provider_vendor_names:
  #   <provider>: <vendor>      # map to the chart vendor key if different
csi_driver_install_vendor_controller_routes:
  #   <provider>: none          # only when there is no shared controller Service
csi_driver_install_vendors_without_shared_controller:
  # - <provider>                # same condition as the routes entry above
csi_driver_install_vendor_node_socket_paths:
  #   <provider>: /var/lib/kubelet/plugins/<socket-dir>
```

Providers outside `supported_vendors` are logged and skipped, so omitting an
entry silently disables tenant-cluster installation of that provider.

Two tasks create per-tenant StorageClasses, with different shapes:

- The `csi_driver_install` role creates a class for every dispatched tier
  whenever the install runs — no opt-in. They are named
  `osac-<tenant>-<tier>`, labeled `osac.openshift.io/tenant` and
  `osac.openshift.io/storage-tier`, with parameters `osac.tier` and
  `tenant`.
- Network-attached providers' classes on CaaS tenant clusters come from
  `osac_csi_storage/tasks/ensure_storage_class.yaml` in the templates
  collection. They are named `osac-<tenant>-<tier>` too, but carry only the
  `osac.tier` parameter and the label
  `osac.openshift.io/managed-by: osac-csi-driver` — no `tenant` parameter
  and no `osac.openshift.io/tenant` label; tenant identity there comes from
  the cluster's fulfillment trust configuration (see
  [Multitenancy requirements](#multitenancy-requirements)).

If the backend carries vendor parameters, extend the
`csi_driver_install` task and the `osac_csi_storage` task for CaaS
guests to copy them into each class, and update the
`csi_driver_install` task's immutable-field check accordingly — see
[Backend parameters](#backend-parameters).

Providers whose tiers reach Tenant storage on the `vmaas` target must also
pass the `storage_provider` gate: the dispatch refuses
`ensure_storage_class` and `teardown_cluster_storage` for any provider not
in `storage_provider_vmaas_supported_providers`
(`service/roles/storage_provider/defaults/main.yaml`) and resolves the
provider's role by name — a `<provider>_storage` role must exist in the
templates collection for the provider to be dispatched at all. The retry
does not help: the gate is a static list check, so a missing entry fails
every tenant storage job for that provider.

```bash
cd osac-aap
make lint
uv run --group development pytest tests/unit
```

**Gate:** all five role maps updated; lint and unit tests pass; the socket
path matches the Phase 4 copies.

### Phase 6 — Console and documentation

The provider is now fully functional through the API and CLI, but invisible
in the console and undocumented. Onboarding is complete only when both are
done:

1. **Console.** Advance the separately authorized, pinned UI bindings
   baseline (`osac-ui/libs/types/src/osac/private/v1/storage_backend_type_pb.ts`),
   add i18n label keys, and update the page tests that hardcode provider
   display names. No CI check fails when the enum gains a key, so this step
   must be tracked explicitly: the StorageBackend create page must offer the
   new provider before the onboarding is called done.
2. **Provider page.** Add `docs/storage/providers/<vendor>.md` (see
   [netapp.md](../providers/netapp.md) for the format) covering the
   [tenancy declaration](#multitenancy-requirements) below, and update the
   [status table](../README.md#status) if the provider changes a profile's
   status.

**Gate:** the console offers the provider; the provider page exists and
states its tenancy model.

### Rollout (operational, not code)

With all gates passed, configure the deployed operator's route for the new
provider (`operator.vendorControllers` — the installer default is an empty
map, and adding the CSI chart route alone does not configure it; an
unconfigured operator leaves volumes `Progressing`). Then the Cloud
Provider Admin registers a StorageBackend for the provider and its
StorageTiers, and tenant onboarding creates the per-tenant StorageClasses
and exposes the tiers to tenants. Do not create tiers that resolve to the
new provider before Phase 3's gate and the operator route are both in
place — the tiers would be selectable and fail or hang at provision time.

## Multitenancy requirements

OSAC's storage tenant isolation is defined by the
[tenancy models](../tenancy/):

- In [dedicated tenancy](../tenancy/dedicated.md), isolation is enforced by
  the storage system's own tenant boundary — separate accounts, virtual
  machines or pools, depending on the provider. One OSAC tenant maps to one
  storage-side tenant with its own credentials and classes.
- In [shared tenancy](../tenancy/shared.md), many OSAC tenants map to a
  single storage-side tenant. The `osac.openshift.io/tenant=csp-managed`
  label is a resolution convention, **not** a security boundary; isolation
  within the shared storage tenant is the storage operator's
  responsibility.

The [responsibility matrix](../architecture/responsibility-matrix.md)
records who owns each resource in each model and the guarantees that follow
from it. A provider integration must either implement the dedicated
boundary itself — through per-tenant credentials or per-tenant scoping
constructs — or state clearly that it supports only the shared model, with
the CSP responsible for intra-tenant isolation.

Beyond that definition, a provider integration must preserve the tenant
isolation chain end to end:

```text
tenant ── LVMS StorageClass (osac.openshift.io/tenant label, tenant parameter)
       ── CaaS StorageClass (osac.tier only) + cluster fulfillment trust
       ── CSI CreateVolume ──► fulfillment Volume metadata (tenant, project)
       ── Volume CR ──► VendorProvisioner ──► vendor-scoped tenant resources
```

- **Tenant identity must reach the storage system.** The meta-driver sets
  `metadata.tenant`/`metadata.project` on the private Volume request, and
  fulfillment scopes and authorizes per tenant. The tenant is taken from the
  StorageClass `tenant` parameter (LVMS classes carry it, and the controller
  requires it when no fixed tenant is configured) or, on CaaS tenant
  clusters, from the driver's fulfillment trust configuration — a
  tenant-scoped controller acts for one tenant only and rejects class
  parameters that name another (`requestTenant` in
  `pkg/driver/controller.go`). The provider integration must translate that
  identity into a storage-side boundary the vendor actually enforces.
- **Choose one credential model and do not mix.** Either per-tenant
  credentials (dedicated tenancy: a tenant-scoped hub Secret per tenant, e.g.
  `vast-tenant-config-<tenant>`), or a shared credential with per-tenant
  scoping constructs (shared tenancy: e.g. one VMS cluster-admin credential
  plus a uniquely-named per-tenant view policy). A shared scoping construct
  name across tenants is ambiguous and fails. VAST also offers tenant-scoped
  authentication (`X-Tenant-Name`), which requires tenant-admin credentials;
  pick that model or the cluster-admin model, never both.
- **Namespace boundaries are fixed.** The meta-driver runs in `osac-csi`
  (`global.fulfillmentTrust.tenantNamespace`), vendor controllers in
  `osac-csi-backends`, and Volume CRs are reconciled in the operator's volume
  namespace. Do not add cross-namespace access; the vendor controller Service
  is the only intended interface between the two CSI namespaces.
- **Preserve tenant annotations.** Resources created on the tenant cluster
  during trust enablement carry `osac.openshift.io/tenant` and
  `osac.openshift.io/owner-reference` (see
  `charts/csi-driver/templates/fulfillment-trust-admission.yaml`). New
  templates and playbooks must apply the same attribution.
- **Fulfillment authentication is mandatory and atomic.** Client ID, secret
  file and issuer URL must be provided together; partial configuration fails
  validation. Credentials live in Kubernetes Secrets, never in Helm values.
- **Node-side isolation is per-vendor.** Each vendor node plugin runs as its
  own privileged DaemonSet sharing only its host socket directory with the
  OSAC node plugin, which dials it read-only. Do not widen the node SCC or
  share socket directories between vendors.
- **Never log or persist vendor credentials.** Credentials passed per-request
  as CSI secrets must not appear in logs, fixtures or chart values; see the
  repository coding-safety rules.

**Tenancy declaration.** The provider page (Phase 6) must state: which
[tenancy model](../tenancy/) the integration uses, what the vendor
enforces as the storage-side tenant boundary, and what a tenant sees when
provisioning fails.

## Verification without a real backend

From `osac-csi-driver/`:

```bash
make fmt vet lint test
helm lint charts/csi-driver
helm lint charts/csi-backends
```

From `osac-operator/`: `make fmt lint test`.

From `osac-installer/`:

```bash
make csi-render-test    # CSI and storage-provider chart rendering
```

CSI sanity (`make test`) exercises the meta-driver against a fake vendor and
a fulfillment stub; it does not prove vendor attach/detach/mount behavior.
Real-backend lifecycle coverage has no component suite yet (OSAC-4845): run
the [E2E suites](../../../tests/e2e/) against a real backend and record the
result in the PR.

## Definition of done

An onboarded provider meets all of the following. A PR series that satisfies
this list is a complete contribution, regardless of how it is sliced:

- [ ] Provider key and display name in the proto enum; both generated trees
      regenerated and committed
- [ ] Vendor controller and node deployments derive from the vendor's
      official driver — images pinned, sidecars dropped, deviations from the
      vendor chart documented in template comments
- [ ] Vendor-specific StorageClass parameters, if any, are carried on the
      StorageBackend — strong types for cross-vendor concepts, the generic
      parameters map for vendor-specific ones — and reach the per-tenant
      StorageClasses
- [ ] `VendorProvisioner` implemented, registered, and covered by
      Envtest-backed tests; wire contract recorded in `charts/csi-backends/README.md`
- [ ] Both CSI charts lint; CSI sanity passes; node socket path identical in
      all four copies
- [ ] `controller.vendorControllers` and installer values advertise only
      providers with a registered provisioner
- [ ] AAP role maps updated; AAP lint and unit tests pass
- [ ] No tier or StorageClass advertises the provider before its provisioner
      is registered
- [ ] Console offers the provider (UI baseline advanced, i18n keys, page tests
      updated)
- [ ] Provider page exists and states the tenancy declaration
- [ ] Real-backend E2E result (or the OSAC-4845 gap) recorded in the PR
- [ ] No vendor credentials in values, logs, fixtures or docs

## Limitations

- The umbrella `osac` chart does not include the CSI charts; per-tenant-cluster
  deployment goes through the AAP `csi_driver_install` role. Installer-side
  changes are limited to `operator.csiInstall`, `operator.vendorControllers`,
  `operator.vendorCSI` and `global.fulfillmentTrust` values.
- The VAST controller serves a single plugin per process; separate protocols
  need separate deployments rather than reconfiguring one.
- `VendorCreateVolumeRequest` carries `Name`, `UID`, `Provider`, `Tenant`,
  `Tier`, `SizeGiB`, `AccessMode`, `Protocol`, `Topology`, `VendorContext`
  and protocol-specific settings (`NFS *VendorNFSParams`, `VASTNFSConfig`);
  providers needing further CSI-level `parameters`, `secrets` or `fs_type`
  extend the struct or source values from resolved backend/tier
  configuration — the VAST NFS path is the precedent: the reconciler
  resolves `VASTNFSConfig` from the tier's backend and the provisioner
  builds `VendorNFSParams` from it.
- Nothing compares the csi-driver chart's default `controller.vendorControllers`
  string with the operator/installer's empty map; the chart default currently
  advertises a `netapp` endpoint whose provisioner does not exist (`pure`
  routes `none` and has one).
- A provider without a registered provisioner surfaces no advance warning:
  StorageBackend/Volume carry no provider-readiness condition, so the first
  observable failure is at provision time.

## See also

- [OSAC CSI driver](../../../osac-csi-driver/README.md): component setup and flags
- [Vendor prerequisites](../../../osac-csi-driver/charts/csi-backends/README.md)
- [Responsibility matrix](../architecture/responsibility-matrix.md)
- [StorageBackend](../concepts/storagebackend.md) and
  [StorageTier](../concepts/storagetier.md)
- [Tenant storage onboarding](tenant-onboarding.md)
- [Tenancy models](../tenancy/): [dedicated](../tenancy/dedicated.md),
  [shared](../tenancy/shared.md)
