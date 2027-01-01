# OSAC CSI Driver

> [!WARNING]
> Be mindful of the content you commit to this repository. Do not commit any
> material containing Red Hat confidential content, including information about
> future product development plans.

The OSAC CSI driver is an aggregating meta-driver that presents a single CSI
identity (`csi.osac.openshift.io`) to Kubernetes and routes storage requests to
vendor-specific CSI drivers (NetApp Trident, VAST, Pure Storage) based on
storage tier resolution from the OSAC fulfillment service.

## Architecture

The driver runs in two modes controlled by Kubernetes deployment topology:

- **Controller plugin** (Deployment): Handles `CreateVolume`, `DeleteVolume`,
  `ControllerPublishVolume`, and `ControllerUnpublishVolume` by resolving the
  storage tier via the fulfillment service and proxying to the appropriate
  vendor CSI controller.

- **Node plugin** (DaemonSet): Handles `NodeStageVolume`, `NodePublishVolume`,
  and related RPCs by routing to vendor node plugins based on the `osac.backend`
  and `osac.protocol` keys in the volume context set at creation time. Each
  volume's route is kept under `--node-state-dir`, so unstage and unpublish
  still reach the vendor after the node plugin restarts. Routes are recovered
  only for volumes whose route this driver version saved. A volume staged by an
  earlier version has no saved route: its unpublish unmounts the target locally
  without calling the vendor, and its unstage is a no-op, so drain volumes whose
  vendor implements node staging before upgrading.

Vendor socket and controller maps are keyed `<backend>/<protocol>` (for example
`vast/nfs`), with a bare `<backend>` key serving every protocol that has no
protocol-specific entry. The chart's default controller map sets
`vast/nfs=none`, which makes controller attach and detach a no-op for VAST NFS
while VAST block still goes to the `vast` controller.

A vendor socket or controller mapping must stay unchanged and available while
volumes routed to it are active, until they drain. Do not add a
protocol-specific key, such as `vast/nfs`, for a backend whose active volumes
use its bare key, in either map: node unstage and unpublish, and controller
unpublish, resolve the volume's backend and protocol against the current map,
so the new key redirects those volumes.

### Deployment modes

The `csi-driver` chart's `mode` value selects which half it installs:

| Mode | Installs | Where |
|------|----------|-------|
| `all` (default) | Controller Deployment, node DaemonSet, CSIDriver, vendor node plugins, both RBAC sets, and fulfillment trust when enabled | One cluster |
| `hubController` | Controller Deployment and its ServiceAccount only | The hosted cluster's control-plane namespace on the hub, with `namespace: ""` |
| `guestNode` | CSIDriver, node DaemonSet (`--node-only`), vendor node plugins, node RBAC and SCC, and the controller ClusterRole bound to ServiceAccount `osac-csi-hub-controller` | The hosted (guest) cluster, in `namespace` or else the Helm release namespace; set the hub release's `controller.guestNamespace` to the same namespace |

A hosted cluster uses a `hubController` release and a `guestNode` release,
following the HyperShift KubeVirt-CSI pattern. The hub controller calls the
fulfillment service in the hub cluster with the hub fulfillment ConfigMap and
credentials Secret; fulfillment trust is not used. Its `csi-provisioner` and
`csi-attacher` sidecars reach the guest API server through the kubeconfig in
`controller.guestKubeconfigSecret`, issued for `osac-csi-hub-controller`, and
hold their leader-election leases in `controller.guestNamespace`. The deployer
task that installs both releases creates that kubeconfig Secret.
`hubController` also requires `controller.tenant` and `controller.clusterID`
(the fulfillment Cluster id the controller records as each volume's owner),
and fails when
`controller.fulfillment.allowStub` is true. To verify fulfillment and its token
issuer against a private CA, set `controller.fulfillment.tls.useCABundle: true`
with `controller.fulfillment.tls.caBundle.configMap` and `key` naming a
ConfigMap in the release namespace; this cannot be combined with
`controller.fulfillment.tls.insecureSkipVerify`.

The guest holds no fulfillment credential: the node runs with `--node-only`.
The VAST NFS node plugin holds no VAST credential either; it reads everything
from the volume and publish context. A `guestNode` render fails when
`vendors.vast.config.credentialsSecret` is set.

The CSIDriver keeps `attachRequired: true`, so the hub attacher still creates a
VolumeAttachment for NFS volumes. The `vast/nfs=none` entry in
`controller.vendorControllers` makes that attach a no-op.

With `vendors.vast.enabled`, the block node DaemonSet `<fullname>-vast-node`
renders as before from `vendors.vast.config`. Setting
`vendors.vast.protocols.nfs.enabled` adds `<fullname>-vast-node-nfs`, with its
socket under `vendors.vast.node.socketPath` plus `-nfs`, host networking, and a
`csi-nfs-services` sidecar running statd and rpcbind. It runs as its own
ServiceAccount `<fullname>-vast-node-nfs` with its own SCC, so host networking
stays off in the shared node SCC. Both containers run privileged and as root,
as in the vendor chart: the plugin mounts NFS exports into kubelet pod
directories with Bidirectional mount propagation (`SYS_ADMIN` for mount(2)),
and the sidecar's rpcbind and rpc.statd bind privileged ports on the host
network. `allowPrivilegeEscalation` stays true because Kubernetes rejects
`privileged: true` without it. It never mounts
`vendors.vast.config.credentialsSecret`. The node DaemonSet's `--vendor-sockets`
then adds `vast/nfs=<socket>` to `node.vendorSockets`, unless that value already
has a `vast/nfs` entry. A `controller.vendorControllers` value supplied at
install replaces the chart default, so it must include `vast/nfs=none` when NFS
is enabled.

## Build

```bash
make build        # Build the binary
make test         # Run tests
make lint         # Run golangci-lint
make image-build  # Build container image
make image-push   # Push container image
```

## Configuration

| Flag | Default | Description |
|------|---------|-------------|
| `--csi-endpoint` | `unix:///csi/osac/csi.sock` | CSI endpoint this driver listens on |
| `--node-id` | (required) | Process startup node ID; NodeGetInfo uses `NODE_NAME` |
| `--driver-name` | `csi.osac.openshift.io` | CSI driver name |
| `--fulfillment-endpoint` | (empty, uses stub) | gRPC endpoint for the OSAC fulfillment service |
| `--fulfillment-client-id` | (empty) | OAuth2 client ID for fulfillment-service authentication |
| `--fulfillment-client-secret-file` | (empty) | Path to file containing the OAuth2 client secret |
| `--fulfillment-issuer-url` | (empty) | Keycloak issuer URL for `client_credentials` token exchange |
| `--fulfillment-ca-file` | (empty) | PEM CA bundle for verified fulfillment-service and OAuth TLS connections |
| `--grpc-insecure` | `false` | Skip TLS server certificate verification |
| `--vendor-sockets` | (empty) | Comma-separated `backend=socketpath` pairs for node routing; keys may be `backend/protocol` |
| `--vendor-controllers` | (empty) | Comma-separated `backend=endpoint` pairs for attach and detach; keys may be `backend/protocol`, and `none` makes attach a no-op |
| `--tenant` | (empty, tenant from the StorageClass) | The only tenant the controller acts for: it creates volumes for this tenant, rejects a StorageClass naming another one, and refuses volumes other tenants own. When empty, each StorageClass must set the `tenant` parameter; a volume request with neither is refused |
| `--node-state-dir` | (empty, routes kept in memory) | Directory where the node plugin keeps each volume's route across restarts |
| `--node-only` | `false` | Serve only the Identity and Node services; no fulfillment configuration is needed |
| `--cluster-id` | (empty) | Fulfillment Cluster id recorded as the owner of every volume this driver creates; when both this and `--tenant` are empty, the owner is resolved per volume from the PVC annotations (see [Volume ownership and scope](#volume-ownership-and-scope) below) |

### Volume ownership and scope

How the controller resolves a volume's owner is decided by its own
configuration; the owner never comes from request parameters:

- A **cluster-scoped** controller (`--cluster-id` or `--tenant` set — the
  CaaS deployments) records its cluster as the owner, or no owner when only
  `--tenant` is set. It never reads Kubernetes objects.
- A **VMaaS-target** controller (neither flag set) records the owning
  ComputeInstance resolved from the PVC's annotations. The AAP VM workflow
  stamps them on the DataVolume and CDI copies them onto the PVC:

  | Annotation | Meaning |
  |---|---|
  | `osac.openshift.io/compute-instance-id` | Fulfillment ComputeInstance id that owns the disk. **Required**: its absence fails `CreateVolume` — every PVC created against the VMaaS StorageClasses is a VM disk, so a missing annotation means the annotation chain broke |
  | `osac.openshift.io/project` | Fulfillment project name. Absent is valid and means the tenant default project |

  The tenant still comes from the StorageClass `tenant` parameter. The
  csi-provisioner sidecar supplies the PVC coordinates
  (`csi.storage.k8s.io/pvc/name` and `.../namespace`) via
  `--extra-create-metadata`; the PVC is read from the cluster the driver
  pod runs on. A crash retry adopts an existing volume only when its
  recorded owner matches the request's resolved owner.

The node DaemonSet supplies `NODE_NAME` from the Kubernetes downward API. The
LVMS socket is routed through the existing vendor socket map and defaults to
`/run/topolvm/csi-topolvm.sock`. An explicit `lvms` entry in `--vendor-sockets`
replaces that default; `OSAC_LVMS_NODE_SOCKET` takes precedence over both.
The chart leaves `node.lvmsNodeSocket` empty by default, so it preserves
`node.vendorSockets`. Set `node.lvmsNodeSocket` to supply an explicit environment
override. For custom paths, also align `node.lvmsNodeSocketDir` and
`node.lvmsNodeSocketHostPath` so the socket is accessible inside the container.

### Disabling fulfillment trust or rolling back

The trust admission webhook uses `failurePolicy: Fail` and rejects updates that
remove the `osac.openshift.io/fulfillment-trust-client` label while the webhook
is active. Before changing `global.fulfillmentTrust.enabled` from `true` to
`false`, or rolling back to a chart version without trust admission, remove the
CSI release's `ValidatingWebhookConfiguration` first. Find it with the CSI
release label and delete the `*-fulfillment-trust` resource:

```bash
CSI_RELEASE=your-csi-release
kubectl get validatingwebhookconfigurations \
  -l "app.kubernetes.io/instance=${CSI_RELEASE}" \
  -o custom-columns=NAME:.metadata.name
TRUST_WEBHOOK_NAME=copy-name-ending-in-fulfillment-trust-from-output
kubectl delete validatingwebhookconfiguration "$TRUST_WEBHOOK_NAME"
```

Delete only the `*-fulfillment-trust` resource shown for that release. Its name
uses the chart fullname plus `-fulfillment-trust`; the fullname defaults to
`<release>-csi-driver` unless the release name already contains `csi-driver` or
`fullnameOverride` is set. After deleting the webhook, upgrade or roll back the
CSI release normally.

## Troubleshooting

### An NFS PVC never mounts

Check the pod's events (`kubectl describe pod`) for the mount error.

- An `Unavailable` error (`"storage endpoint is not reachable; check network
  routing and DNS"`) means the worker node cannot reach the NFS storage
  endpoint on TCP 2049. Check tenant network routing to the storage endpoint
  and that DNS resolves it (including wildcard DNS `*.<fqdn>` when a random
  FQDN prefix is configured).
- A vendor `target is busy` error can also be a symptom of a timed-out NFS
  mount where the vendor plugin left a placeholder mount at the pod's target
  path. Check mounts on the worker node (`findmnt | grep <pod-uid>`) and
  verify storage network routing and DNS as above.

## License

Apache License 2.0. See [LICENSE](LICENSE).
