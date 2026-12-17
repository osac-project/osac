# OSAC operator

Reconciles custom resources created by the [fulfillment
service](../fulfillment-service/), a sibling component in this repository, or elsewhere.

## Description

OSAC operator is part of the [Open Sovereign AI Cloud
(OSAC)](https://github.com/osac-project) project. It watches the following
custom resources and reconciles them to their desired state:

- **ClusterOrder** (`cord`) — deploys OpenShift clusters via [Hosted Control
  Planes](https://docs.redhat.com/en/documentation/openshift_container_platform/4.18/html/hosted_control_planes/hosted-control-planes-overview).
- **ComputeInstance** (`ci`) — provisions virtual machines via
  [KubeVirt](https://kubevirt.io/).
- **Tenant** — tracks the tenant lifecycle and leaves `status.namespace` unset.
  In remote-cluster mode with provider networking disabled, it creates the
  Tenant-named namespace on the workload cluster and repairs or removes it only
  if its owner UID matches the Tenant. VMs with a subnet
  use the subnet namespace; VMs without one fall back to the tenant name.
- **VirtualNetwork** (`vnet`) — represents a cloud virtual network / VPC with
  an IPv4 CIDR block.
- **Subnet** (`subnet`) — represents a subnet within a VirtualNetwork.
- **SecurityGroup** (`sg`) — defines network security (firewall) rules with
  ingress/egress rules, protocols, port ranges, and CIDR blocks.
- **NetworkClass**, **NetworkAttachment**, **ExternalIPPool**, **ExternalIP**,
  **ExternalIPAttachment**, **NATGateway**, **FabricDomain** — the other
  networking resources. Networking CRs report the `Ready` condition and their
  network manager jobs in `status.jobs` (see `internal/networktask/doc.go`).
- **Volume** (`vol`) — provisions block and NFS storage on vendor arrays via the
  VendorProvisioner interface (vendor CSI controllers).

## ComputeInstance provisioning status

The `Provisioned` condition reports `False/RetryScheduled` during retry
backoff and `False/RetryRunning` while a retry with a saved failure is running.
`status.lastProvisioningFailure` retains only the latest failure: its reason,
fixed public message, failed attempt number and original observation time.
The failed attempt number can differ from the current job's attempt number.
Provider messages and operational job details are not public diagnostics.
Manual management suppresses retry progress and clears stale retry conditions
while preserving the latest failure details and saved job state. Returning to
managed mode resumes normal retry handling.

A terminal job failure reports `False/ProvisioningFailed` and retains its
diagnostics. Job success clears the failure and retry reason, while
`WaitingForVM` or `ProvisioningStorage` continues until the existing
infrastructure check reports `True/InfrastructureReady`. Deletion and a new
configuration clear the old failure without changing retry policy or power
state semantics.

The provision job checkpoint survives status conflicts and controller restart;
reconciliation replays the same failure time or successful clearing. Legacy
`Retrying` entries without a checkpoint report `RetryScheduled` without failure
details. Running entries without a checkpoint keep ordinary progress, even
when their attempt number is greater than one.

Feedback synchronizes these values through the existing Fulfillment API.
See [API status ownership](../fulfillment-service/docs/API.md#computeinstance-provisioning-failure-status).

## Configuration

When connected to Fulfillment, the operator compares
`global.networking.provisioningEnabled` with the saved installation value
before reconciliation. Set `fulfillment.serverAddress` to the private gRPC
endpoint and provide the matching credentials and CA bundle. The operator can
also run without Fulfillment for standalone tests.

Configuration is supplied via environment variables (e.g. from a Secret mounted
into the manager deployment). The following are supported:

### AAP provisioning

Controllers that perform infrastructure provisioning (ClusterOrder, ComputeInstance,
and networking resources) integrate with Ansible Automation Platform over the REST
API. The operator launches job/workflow templates and polls AAP for job status.

Tenant storage provisioning is optional when AAP credentials or templates are not
configured. In remote-cluster mode with provider networking disabled, the Tenant
reconciler ensures the Tenant-named workload-cluster namespace exists; it does
not set `status.namespace`. Feedback controllers sync state to the fulfillment
service over gRPC only (no AAP integration).

- `OSAC_AAP_URL` — AAP server URL (required).
- `OSAC_AAP_TOKEN` — AAP authentication token (required).
- `OSAC_AAP_PROVISION_TEMPLATE` — default AAP template name for provisioning
  (optional).
- `OSAC_AAP_DEPROVISION_TEMPLATE` — default AAP template name for
  deprovisioning (optional).
- `OSAC_AAP_TEMPLATE_PREFIX` — prefix for convention-based template name
  resolution (default: `"osac"`). Networking controllers launch
  `{prefix}-{task with dashes}` (e.g. `osac-create-virtual-network`).
- `OSAC_AAP_ORGANIZATION` — AAP organization (name or ID) where networking job
  labels are created (default: `osac`).
- `OSAC_PROVISIONING_ENABLED` — provider networking (default: `true`). When
  `false`, no networking job runs and networking resources become Ready with
  reason `ProvisioningDisabled`.
- `OSAC_AAP_STATUS_POLL_INTERVAL` — job status polling interval (default:
  `30s`). Duration string, e.g. `30s`, `1m`.
- `OSAC_AAP_INSECURE_SKIP_VERIFY` — skip TLS verification for AAP (default:
  `false`).

**Per-resource AAP template overrides** (optional, override the shared
defaults):

- `OSAC_CLUSTER_AAP_PROVISION_TEMPLATE` /
  `OSAC_CLUSTER_AAP_DEPROVISION_TEMPLATE` — override for ClusterOrder.

**Per-ClusterOrder CSI install job** (optional):

- `OSAC_CSI_INSTALL_ENABLED` — when `true`, launch one job per Ready
  ClusterOrder that installs the OSAC CSI driver for that cluster, and report
  its outcome in the ClusterOrder's `CSIDriverReady` condition (default:
  `false`). The Helm value `csiInstall.enabled` sets it. Upgrade the
  ClusterOrder CRD (operator-crds chart) before enabling it; an older CRD
  drops `status.csiInstallJobs`, so the job would be launched again.
- `OSAC_CSI_INSTALL_AAP_PROVISION_TEMPLATE` — template of that job (default:
  `{prefix}-install-cluster-csi`). The template must exist in AAP before the
  job is enabled; otherwise every launch fails and `CSIDriverReady` reports it.

Networking controllers launch one job template per network manager task:
`{prefix}-{task with dashes}` (e.g. `osac-create-subnet`,
`osac-apply-network-attachment`), all running the generic playbook
`playbook_osac_network_task.yml`. See `internal/networktask/doc.go`.

### Assisted Service discovery ignition TLS

- `OSAC_IGNITION_TRUST_INGRESS_CA` — when `true`, load
  `openshift-config-managed/default-ingress-cert` (`ca-bundle.crt`) at startup
  and add its certificates to the system trust store for discovery ignition
  downloads. The Helm value `ignition.trustIngressCA` enables this for discovery
  ignition. ClusterOrder management Route probes load the same CA independently
  of this flag when the ConfigMap exists; otherwise they verify against system
  roots. The operator's RBAC grants read-only access to only that ConfigMap.
  When discovery ignition trust is enabled, a missing or invalid bundle prevents
  controller startup rather than disabling TLS verification. Restart the
  operator after an ingress CA rotation so it loads the new bundle.

### Vendor CSI controller routes

`OSAC_VENDOR_CONTROLLERS` maps a provider route to a vendor CSI controller's
gRPC endpoint. VAST uses separate controller processes for block and NFS, so
each has its own route:

```text
OSAC_VENDOR_CONTROLLERS=vast=vast-csi-controller.osac-csi-backends.svc:50051,vast/nfs=vast-csi-controller-nfs.osac-csi-backends.svc:50051
```

The Volume status selects provider `vast`; the provisioner then selects the
protocol-specific endpoint. The Helm value is `vendorControllers`, with keys
`vast` and `vast/nfs` as shown in `charts/operator/values.yaml`. With
`csiInstall.enabled`, the chart routes `vast/nfs` to the `csi-backends` chart's
NFS controller unless the value is set; `null` turns that default off.

Any route from the chart, including this default, replaces an
`OSAC_VENDOR_CONTROLLERS` value in the config Secret. Before enabling
`csiInstall`, move the routes from the Secret to `vendorControllers`.

### Read-only VAST block recovery

The operator writes the selected VAST block backend, CSI request name and
exact VMS volume name to Volume status before sending CSI `CreateVolume`.
Block lookup uses labeled
backend Secrets in `OSAC_STORAGE_CONFIG_NAMESPACE`. A tenant-wide alias is
excluded. A recorded backend or a single tier association selects the
backend. Without either, lookup requires a unique eligible Secret. A tier
with multiple associations is ambiguous. Cleanup of an older block Volume
requires evidence of its original backend binding.

Upgrading requires an environment without pre-existing legacy VAST block
Volumes. In-place upgrades with those Volumes are unsupported, and the
operator provides no migration or fallback for them.

Before the checkpoint, `VASTBlockSecretMissing` means the Volume is waiting
for an eligible backend Secret and will retry every 30 seconds. Multiple
matches and invalid Secret data fail provisioning. If the CSI controller is
unreachable before sending the create request, `VASTBlockControllerUnreachable`
reports the connection failure and retries on the same interval.

Defining an administrator-verified VMS public-key rollover procedure is an
immediate follow-up. Keep `OSAC_VAST_BLOCK_RECOVERY_ROUTES` unset for real arrays
until that procedure is in place.

To enable direct VMS lookup for a backend, set
`OSAC_VAST_BLOCK_RECOVERY_ROUTES` in the operator's existing configuration
Secret to comma-separated `backend-id=host[:port]` entries. Use the VMS
**management** endpoint in the backend Secret. The CSI Service route and
storage data VIP are separate, and neither grants the operator pod access to
VMS. The operator needs DNS and HTTPS egress to the approved management host.
This setting does not provision a route or alter network policy.

The operator checks the server name and TLS chain using system roots. For a
private CA, set `OSAC_VAST_BLOCK_RECOVERY_CA_FILE` to a mounted PEM file.
The existing operator CA mount at `/etc/ca-bundle/bundle.pem` is suitable
when it contains the VMS CA. There is no verification opt-out. Only routes
listed here receive direct VMS requests. For those routes, the operator verifies
the tenant's block view before CSI create and records its VMS identity, an
endpoint digest and the TLS public-key fingerprint. Recovery sends credentials
only to the approved origin with the recorded TLS key. It checks the recorded
view again before looking up the volume.

After an uncertain create, the operator uses GET requests against the
original VMS target. `VASTBlockPresenceVerified` means that VMS reports a
single record matching the original name, view and requested size in the
bound tenant. The Volume keeps its finalizer and its CSI handle stays unset
while the original create outcome is uncertain. An empty or incomplete
lookup also retains the finalizer. Volumes created without a verified VMS
target require manual investigation if their create outcome is uncertain.

`VASTBlockCreateUnresolved` records when the operator checkpointed the create.
For existing full checkpoints without that condition, the clock starts on the
first lookup reconcile. Once one hour has elapsed, a lookup that cannot verify
exact presence sets its reason to `ManualInvestigationRequired`. This
allows time for the original request and temporary outages to clear. The
threshold only changes the diagnostic. Retries continue every 30 seconds, and
exact presence remains visible through `VASTBlockPresenceVerified`.

For read-only triage, inspect the Volume conditions and correlate the original
request with the CSI controller's logs and approved VMS inventory. A
`VASTBlockTLSKeyMismatch` during lookup or pinned deletion means the trusted
leaf presented a different public key. Ask the storage administrator to
confirm the certificate change and original binding. Renewal with the same
key remains valid. Keep Volume status and finalizers intact during triage.

### Namespaces

- `OSAC_CLUSTER_ORDER_NAMESPACE` — namespace for ClusterOrder resources
  (optional).
- `OSAC_COMPUTE_INSTANCE_NAMESPACE` — namespace for ComputeInstance resources
  (optional).
- `OSAC_TENANT_NAMESPACE` — namespace for Tenant resources (optional).
- `OSAC_WORKLOAD_CLUSTER_NAMESPACE` — namespace of projected WorkloadCluster CRs.
  Helm sets this to the operator's release namespace.
- `OSAC_NETWORKING_NAMESPACE` — namespace for networking resources
  (VirtualNetwork, Subnet, SecurityGroup) (optional).

### Remote cluster

- `OSAC_REMOTE_CLUSTER_KUBECONFIG` — path to kubeconfig for the remote cluster
  used by Tenant, ComputeInstance, Storage, and Networking controllers
  (optional). Not supported when the ClusterOrder or BareMetalInstance
  controller is enabled.

### Job history

- `OSAC_MAX_JOB_HISTORY` — maximum number of job history entries to retain per
  resource (default: 10).

ComputeInstance provision job entries may include an optional `lastFailure`
checkpoint. It contains only a fixed reason and message, the failed attempt,
and when the operator observed it. The latest checkpoint survives retry
launches and controller restarts, and a new failure replaces it. Accepted
success, deletion cancellation, or a desired-configuration rerun clears it.
Older job entries have no checkpoint; OSAC does not infer historical failures
from their attempt count or operational message. This field is internal to the
ComputeInstance custom resource job status.

### Fulfillment service (gRPC)

- `OSAC_FULFILLMENT_SERVER_ADDRESS` — fulfillment service gRPC address
  (e.g. `fulfillment-internal-api:8001`). When unset, the Fulfillment client
  and installation setting check are disabled.
- `OSAC_FULFILLMENT_ISSUER_URL` — Keycloak realm issuer URL used for OIDC
  discovery and client-credentials token requests.
- `OSAC_FULFILLMENT_CLIENT_ID` and `OSAC_FULFILLMENT_CLIENT_SECRET` — Keycloak
  service-account credentials. When the fulfillment client is enabled, Helm
  reads these from the `fulfillment-controller-credentials` Secret by default
  (keys `client-id` and `client-secret`). The `osac-infra` chart provisions
  this Secret for bundled Keycloak. External Keycloak deployments must provide
  the same Secret contract for the configured `osac-controller` client.
- `OSAC_FULFILLMENT_ENDPOINT` — externally reachable fulfillment service gRPC
  address passed to tenant-cluster CSI provisioning (e.g.
  `fulfillment-api.example.com:443`).

When the operator is enabled, the umbrella chart renders
`osac-fulfillment-config` in the release namespace. It contains the Keycloak
issuer URL and, when configured, the externally reachable Fulfillment endpoint.
It also contains names and keys, but not credential values, for the
`fulfillment-controller-credentials` Secret used by installer AAP auth helpers.
The operator reads that same Secret for its OAuth client-credentials calls to
Fulfillment, and passes the non-secret endpoint and issuer to AAP provisioning
jobs that configure tenant-cluster CSI.
The `global.fulfillmentTrust.enabled` setting controls trust reconciliation
separately. The OSAC chart does not deploy the CSI meta-driver or create a hub
CSI credentials Secret; tenant CSI credentials are managed separately.

### LVMS development/CI volumes

The LVMS CSI path supports single-node development/CI environments and accepts
`ReadWriteOnce` and `ReadWriteOncePod`. Multi-node access modes are rejected.

The provisioner uses LVMS/TopoLVM's configured default device class by omitting
`LogicalVolume.spec.deviceClass`. OSAC's infrastructure chart configures `vg1`
with `default: true`. Preinstalled LVMS must have one device class marked
`default: true` in its `LVMCluster`; its name need not be `vg1`. This setting is
distinct from the Kubernetes default StorageClass annotation.

All OSAC local-tier CSI volumes use that default pool. Keep the default class
unchanged while these volumes exist. Device-class selection is not exposed in
the OSAC Volume API or tenant CSI StorageClass parameters. The legacy direct
TopoLVM path retains its explicit device-class configuration.

LogicalVolume resource names are generated by Kubernetes and recorded with
their UIDs in the Volume's vendor context. Normal retries resume that resource;
a retry without recorded context creates a new name rather than adopting an
existing CR or waiting for a terminating one. A crash before context is saved
can leave an untracked LogicalVolume; the volume-UID label and owner/tenant
annotations preserve its identity for cleanup.

### Controller enable flags

Each controller can be enabled or disabled. If none of these are set, all
controllers are enabled. If any flag is set, only the flagged controllers are
enabled.

- `OSAC_ENABLE_CLUSTER_CONTROLLER` — enable ClusterOrder controller
  (truthy/falsy).
- `OSAC_ENABLE_COMPUTE_INSTANCE_CONTROLLER` — enable ComputeInstance controller
  (truthy/falsy).
- `OSAC_ENABLE_TENANT_CONTROLLER` — enable Tenant controller (truthy/falsy).
- `OSAC_ENABLE_STORAGE_CONTROLLER` — enable Storage controller (truthy/falsy).
- `OSAC_ENABLE_VOLUME_CONTROLLER` — enable Volume controller (truthy/falsy).
- `OSAC_ENABLE_NETWORKING_CONTROLLER` — enable networking controllers
  (VirtualNetwork, Subnet, SecurityGroup) (truthy/falsy).
- `OSAC_ENABLE_BAREMETAL_INSTANCE_CONTROLLER` — enable BareMetalInstance
  controller (truthy/falsy).

### Fulfillment trust reconciliation

`OSAC_ENABLE_FULFILLMENT_TRUST_RECONCILER` registers the additional
ClusterOrder trust reconciler only when the ClusterOrder controller is enabled.
When `global.fulfillmentTrust.enabled` is true, it processes tenant-scoped
ClusterOrders in the configured ClusterOrder namespace; there is no per-order
opt-in annotation. Development and CI profiles can disable reconciliation
with `global.fulfillmentTrust.enabled`.
`global.fulfillmentTrust.tenantNamespace` sets the tenant CSI namespace
(`OSAC_FULFILLMENT_TRUST_TENANT_NAMESPACE`). An individual order must also have
the `osac.openshift.io/tenant` annotation. The reconciler reads `bundle.pem`
from the management namespace's `ca-bundle` ConfigMap and reports
`FulfillmentTrustReady` independently of the ordinary ClusterOrder controller.
Fulfillment-service and installer-hook TLS verification remains enabled even
when this trust feature flag is false.

For each eligible order, the reconciler follows its `ClusterReference` to the
HostedControlPlane kubeconfig Secret. The kubeconfig is used only in the
operator process to request short-lived tokens for the preinstalled observer,
publisher, and trust-sync service accounts. The admin kubeconfig and returned
tokens are never written to a management Secret, status field, or AAP job.
The observer verifies the exact CA ConfigMap and CSI rollout; the publisher
updates the admission service's bounded expected-bundle record; and the sync
identity applies only the approved ConfigMap and CSI pod-template hash. The
tenant admission webhook validates both writes. Tokens are renewed before
expiry, the expected record is refreshed on retries, obsolete bundle records
are revoked after rollout, and records expire automatically if cleanup cannot
reach a deleting cluster.

The tenant workload bootstrap must install the CSI trust admission chart with
the ClusterOrder UID and tenant annotations before trust can become ready. If
the trust identities, admission service, or a trust-enabled CSI controller are
not available, the reconciler reports a false condition and retries. It never
hands an admin kubeconfig to AAP. The separately published AAP trust-sync
template remains an optional manual repair mechanism and is not used by the
automatic reconciler.

See `config/samples/osac-config-secret.yaml` for a complete configuration
example.

## Console Proxy

The console proxy (`cmd/console-proxy/`) is an HTTPS/WebSocket server that
gives clients access to KubeVirt VM subresources (serial console, VNC) through
the OSAC API. It registers itself as a Kubernetes
[aggregated API server](https://kubernetes.io/docs/concepts/extend-kubernetes/api-extension/apiserver-aggregation/)
under `console.osac.openshift.io/v1alpha1` and exposes ComputeInstance
subresources:

```text
GET /apis/console.osac.openshift.io/v1alpha1/namespaces/{ns}/computeinstances/{name}/console
GET /apis/console.osac.openshift.io/v1alpha1/namespaces/{ns}/computeinstances/{name}/vnc
```

### Request flow

```text
Client (CLI / UI)
  |  gRPC bidirectional stream
  v
Fulfillment Service  (Console gRPC server, session manager)
  |  WebSocket (binary)
  v
Console Proxy  (aggregated API on the hub cluster)
  |  WebSocket (binary)
  v
KubeVirt  (VirtualMachineInstance console/VNC subresource)
```

On each request the proxy:

1. Looks up the OSAC `ComputeInstance` CR to find the backing KubeVirt VM name
   and namespace.
2. Resolves the kubeconfig for the cluster where the VM runs (see modes below).
3. Dials the upstream KubeVirt WebSocket at
   `subresources.kubevirt.io/v1/namespaces/{vmNS}/virtualmachineinstances/{vmName}/{subresource}`.
4. Accepts the client WebSocket upgrade and proxies binary data bidirectionally
   with `io.Copy`.

### VM cluster modes

The `--vm-cluster-mode` flag (env: `OSAC_CONSOLE_PROXY_VM_CLUSTER_MODE`)
controls how the proxy obtains the kubeconfig for the cluster that runs KubeVirt
VMs:

| Mode | Behavior |
|------|----------|
| `remote` | Reads a kubeconfig from a Secret labeled `osac.openshift.io/remote-cluster-kubeconfig` in the ComputeInstance's namespace. Use when VMs run on a dedicated cluster. |
| `local` | Uses the proxy's own in-cluster credentials. Use when VMs run on the same cluster as the proxy. |
| `auto` (default) | Tries `remote` first; falls back to `local` only when no matching Secret exists. Real config errors (parse failures, missing keys) are not masked. |

### Authentication and authorization

The proxy uses the standard Kubernetes aggregated-API auth delegation model:

- **Authentication** -- request-header authentication. The kube-apiserver
  front-proxy sets identity headers; the proxy validates them against the CA
  from the `kube-system/extension-apiserver-authentication` ConfigMap. CA and
  header configuration are watched dynamically and update without restart.
- **Authorization** -- each request triggers a `SubjectAccessReview` against the
  kube-apiserver. Allow decisions are cached for 5 minutes, deny decisions for
  30 seconds.

### Configuration

| Variable | Default | Description |
|----------|---------|-------------|
| `OSAC_CONSOLE_PROXY_PORT` | `8443` | HTTPS API server port |
| `OSAC_CONSOLE_PROXY_HEALTH_BIND_ADDRESS` | `:8081` | Health probe server address |
| `OSAC_CONSOLE_PROXY_TLS_CERT_FILE` | — | Path to TLS certificate |
| `OSAC_CONSOLE_PROXY_TLS_KEY_FILE` | — | Path to TLS private key |
| `OSAC_CONSOLE_PROXY_VM_CLUSTER_MODE` | `auto` | VM cluster resolution mode (`remote`, `local`, `auto`) |

### Deployment

The console proxy binary is built alongside the operator manager in the same
container image (`Containerfile`). It is deployed as a separate `Deployment` in
the `osac` namespace with its own `ServiceAccount`, `Service`, and TLS
`Certificate` (via cert-manager). An `APIService` resource registers it with the
kube-apiserver. Deployment manifests live in `config/console-proxy/` and are
consumed via `osac-installer`.

### Source layout

```text
cmd/console-proxy/main.go          # Entry point, CLI flags
internal/consoleproxy/
  server.go                        # HTTPS + health probe servers, routing
  auth.go                          # Delegated authn/authz
  subresource.go                   # WebSocket proxy handlers (console, VNC)
  config_resolver.go               # VM cluster kubeconfig resolution
  discovery.go                     # Kubernetes API discovery endpoints
  status.go                        # Error-to-Kubernetes-Status mapping
config/console-proxy/              # Kustomize deployment manifests
test/e2e/console_proxy_test.go     # E2E tests
```

## Getting Started

### Prerequisites

- go version v1.22.0+
- docker version 17.03+.
- kubectl version v1.11.3+.
- Access to a Kubernetes v1.11.3+ cluster.

### To Deploy on the cluster

**Build and push your image to the location specified by `IMG`:**

``` sh
make image-build image-push IMG=<some-registry>/osac-operator:tag
```

**NOTE:** This image ought to be published in the personal registry you
specified. And it is required to have access to pull the image from the working
environment. Make sure you have the proper permission to the registry if the
above commands don't work.

**Install the CRDs into the cluster:**

``` sh
make install
```

**Deploy the Manager to the cluster with the image specified by `IMG`:**

``` sh
make deploy IMG=<some-registry>/osac-operator:tag
```

> **NOTE**: If you encounter RBAC errors, you may need to grant yourself
> cluster-admin privileges or be logged in as admin.

**Create instances of your solution**

OSAC custom resources (ClusterOrder, ComputeInstance, Tenant, networking, …)
are provisioned and managed by the [fulfillment service](../fulfillment-service/),
not applied by hand — drive them through its API.

### To Uninstall

**Delete the instances (CRs) from the cluster:**

Delete resources through the fulfillment service that created them.

**Delete the APIs(CRDs) from the cluster:**

``` sh
make uninstall
```

**UnDeploy the controller from the cluster:**

``` sh
make undeploy
```

## Project Distribution

Following are the steps to build the installer and distribute this project to
users.

1.  Build the installer for the image built and published in the registry:

``` sh
make build-installer IMG=<some-registry>/osac-operator:tag
```

NOTE: The makefile target mentioned above generates an 'install.yaml' file in
the dist directory. This file contains all the resources built with Kustomize,
which are necessary to install this project without its dependencies.

2.  Using the installer

Users can just run kubectl apply -f <URL for YAML BUNDLE> to install the
project, i.e.:

``` sh
kubectl apply -f https://raw.githubusercontent.com/<org>/osac-operator/<tag or branch>/dist/install.yaml
```

## Contributing

// TODO(user): Add detailed information on how you would like others to
contribute to this project

**NOTE:** Run `make help` for more information on all potential `make` targets

More information can be found via the [Kubebuilder
Documentation](https://book.kubebuilder.io/introduction.html)

## License

Copyright 2025.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use
this file except in compliance with the License. You may obtain a copy of the
License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed
under the License is distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR
CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
