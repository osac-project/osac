# VAST NFS storage on CLaaS clusters

How a VAST-backed NFS StorageTier reaches a tenant's hosted (CLaaS) cluster,
what happens between a PersistentVolumeClaim and a mounted share, and where to
look when a step fails.

"Hub" is the management cluster. "Hosted cluster" is the tenant's CLaaS
cluster. The Cloud Provider Admin (CSP) works on the hub and on VAST. The
tenant works on the hosted cluster only.

## Who does what

```mermaid
flowchart LR
    subgraph vast [VAST, prepared by the CSP]
        policy[VAST tenant, tenant-admin account,<br/>VIP pool, NFS view policy]
        share[One view, quota and directory<br/>per volume]
    end
    subgraph hub [Hub]
        api[Fulfillment API<br/>backend, tier, tenant VAST settings]
        op[osac-operator]
        ctrl[OSAC CSI controller<br/>one per hosted cluster]
        vendor[VAST NFS controller]
    end
    subgraph hosted [Hosted cluster]
        sc[StorageClass<br/>osac-TENANT-TIER]
        pvc[PVC, PV, pods]
        node[OSAC CSI node plugin<br/>VAST NFS node plugin]
    end
    pvc -- claim --> ctrl
    ctrl -- create Volume --> api
    api --> op
    op -- tenant credential --> vendor
    vendor -- create and delete --> share
    node -- NFS mount, no credential --> share
```

| Responsibility | Where | Uses the tenant's VAST credential |
|---|---|---|
| Hold the tenant's VAST settings and credential | Hub, SecretsService | Stores it |
| Create and delete the share (view, quota, directory) | Hub: operator and VAST NFS controller | Yes, sent with each request |
| Turn a PVC into an OSAC Volume | Hub: OSAC CSI controller for that cluster | No |
| Create the StorageClass | Hub automation, writing to the hosted cluster | No |
| Mount the share into a pod | Hosted cluster: OSAC CSI and VAST NFS node plugins | No |

No VAST credential is placed on the hosted cluster. The StorageClass and the
PV carry no secret.

## Setup

### On VAST

The CSP prepares a VAST tenant, a tenant-admin account, a VIP pool with a
DNS name, and an NFS view policy, and turns on trash folder access. The
[CSP prerequisites](claas-vast-file-prerequisites.md) list each item, how to
check it, and [what to hand over](claas-vast-file-prerequisites.md#what-to-hand-over-to-osac).

### In OSAC

Finish these steps before the tenant creates a cluster. A CLaaS cluster gets
the storage tiers that are ready when it is installed. A VAST NFS tier whose
tenant Secret is missing or invalid is skipped and is not added to that cluster
later. A tier added later applies to new clusters only. If no tier is ready, the
cluster waits and installs its storage once at least one is.
[Check that the tenant is ready](#check-that-the-tenant-is-ready) first.

All of these are done by the CSP. The `osac` CLI steps use the private API,
through the `fulfillment-internal-api` route, as the `admin` ServiceAccount in
the OSAC namespace:

```shell
OSAC_TOKEN=$(oc create token admin -n <osac-namespace> --duration 8h) \
  osac login --address fulfillment-internal-api-<osac-namespace>.<cluster domain>:443 --private
```

The public `fulfillment-api` route answers these calls with `Unimplemented`.
For more on admin access, see the
[tenant identity guide](../../guides/tenant-identity-and-access-guide.md#flow-0--session-exports).

| Step | How |
|---|---|
| Register the VAST StorageBackend with its management endpoint | [StorageBackend](../concepts/storagebackend.md) |
| Create an NFS StorageTier on that backend | [StorageTier](../concepts/storagetier.md) |
| Add the CA that signed the VAST management certificate | [VAST management certificate](#vast-management-certificate) |
| Only when quota enforcement is on: give the tenant its limits right after you create it | [Quota limits](#quota-limits) |
| Supply the tenant's VAST settings and credential | [VAST NFS preparation for CLaaS](tenant-onboarding.md#vast-nfs-preparation-for-claas) |
| Turn on the CSI install and VAST NFS | [OSAC values](#osac-values) |

The tenant's settings are one Secret per OSAC tenant and backend, named
`<tenant>--<backend>`. Use placeholders like the ones in the onboarding
guide; never put a real password in a file you keep.

### OSAC values

Add this to the values file of the `osac` chart and upgrade the release:

```yaml
operator:
  # Launch the CSI install job for each Ready ClusterOrder.
  csiInstall:
    enabled: true
```

Nothing else turns VAST on. When the tenant has a VAST NFS tier, the cluster
storage job adds the VAST NFS controller to the shared `csi-backends` release
on the hub and the VAST NFS node plugin to the hosted cluster.

Set `operator.vendorControllers` key `vast/nfs` to the controller's address only
if `csi-backends` runs outside the `osac-csi-backends` namespace.

### Quota limits

Quota enforcement is off by default (`global.quota.enabled: false`). When it
is on, a dimension with no tenant limit and no default limit has a limit of 0,
and every volume is refused with `FailedPrecondition`, reason
`QUOTA_EXCEEDED`. Give the tenant two limits, one for the number of volumes
and one for the tier's capacity in GiB. Save as `quota.yaml`:

```yaml
"@type": type.googleapis.com/osac.private.v1.QuotaLimit
metadata:
  name: acme-storage-volumes
  tenant: acme
spec:
  dimension: storage.volumes
  value: 10
  scope: QUOTA_SCOPE_TENANT
---
"@type": type.googleapis.com/osac.private.v1.QuotaLimit
metadata:
  name: acme-storage-gold-gib
  tenant: acme
spec:
  dimension: storage.gold.gib
  value: 100
  scope: QUOTA_SCOPE_TENANT
```

```shell
osac create -f quota.yaml
```

Each limit prints `Created quotalimit with name '...' and identifier '...'`.

The tenant's clusters need their own limits in the same form, such as
`network.virtual_networks`, `caas.control_planes` and
`bare_metal.instances.<instance type>`. Create all of them right after
`osac create tenant`. OSAC creates the tenant's default network soon after the
tenant, and if `network.virtual_networks` has no limit yet, it may not try
again for a long time. Until then, `osac create cluster` fails with
`subnet is required and no tenant default subnet is available`. Before the
tenant orders a cluster, check that `default-ipv4` is `READY`:

```shell
osac --tenant <tenant> get subnet
```

To set a dimension for every tenant instead, use the QuotaDefaultLimits API
(`/api/private/v1/quota_default_limits`).

### VAST management certificate

The VAST NFS controller checks the certificate of the VAST management endpoint
against the hub's `ca-bundle` ConfigMap. Two things must hold:

- `ca-bundle` contains the CA that signed the certificate. Add it as described
  in [Adding CA roots to the shared bundle at runtime](../../guides/installation/helm-deployment-guide.md#adding-ca-roots-to-the-shared-bundle-at-runtime).
  Public CAs are not in `ca-bundle` by default, so add the root for a publicly
  signed certificate too.
- The certificate names the host in the StorageBackend's endpoint. If the
  endpoint is an IP address, the certificate needs that address as a subject
  alternative name. The certificate that VAST ships with has none.

Add the CA before the tenant creates a cluster. The cluster storage job copies
`ca-bundle` to the controller, and OSAC does not refresh the copy when the
bundle changes. If you add a CA later, relaunch the last
`<prefix>-create-tenant-cluster-storage` job of a cluster with a VAST NFS tier
in AAP. The running controller trusts the new CA a minute or two after the job
finishes, without a restart, and claims that were Pending because of it then
bind by themselves.

For a test appliance without a usable certificate, you can turn the check off:
enable `aap.instanceGroups.storageFulfillment` and set
`VAST_VALIDATE_CERTS: "false"` in its `config`. The hub then sends the tenant's
VAST credential to whatever answers at the endpoint, so do not do this in
production.

### Check that the tenant is ready

A new tenant can show as not ready for a few minutes after you supply its VAST
settings, while OSAC reads them and sets up the tenant's other storage. Wait
for it on the hub:

```shell
oc -n <osac-namespace> wait tenant/<tenant> --for=condition=StorageBackendReady --timeout=900s
```

It prints `tenant.osac.openshift.io/<tenant> condition met`. If it times out,
the list below shows which backend is not ready.

The Tenant lists each storage backend with its ID, provider, readiness and a
message:

```shell
oc -n <osac-namespace> get tenant <tenant> \
  -o jsonpath='{range .status.storageBackends[*]}{.name}{"\t"}{.provider}{"\t"}{.ready}{"\t"}{.message}{"\n"}{end}'
```

Every VAST backend must show `true`. The first column is the ID that
`osac create storagebackend` printed. When one shows `false`, the message says
what is missing. Check only the tenant you prepared: the built-in `shared` and
`system` tenants have no VAST Secret, so they show `false`.

The `StorageBackendReady` condition sums this up. It is `True` only when every
backend is ready:

```shell
oc -n <osac-namespace> get tenant <tenant> \
  -o jsonpath='{.status.conditions[?(@.type=="StorageBackendReady")].status}{"\n"}'
```

### Network

| From | To | Why |
|---|---|---|
| Hub | VAST management endpoint, HTTPS | Create and delete shares |
| Hosted cluster workers | The mount address in `endpoints.data`: TCP 2049 (NFS), TCP 111 (rpcbind), and TCP and UDP 20048 (NFSv3 mount) | Mount the share |
| Hosted cluster workers | DNS that resolves the mount address, when it is a name | Mount the share |

Workers never call the VAST management endpoint.

## How a tier becomes a StorageClass

```mermaid
sequenceDiagram
    participant CO as ClusterOrder
    participant O as osac-operator
    participant A as AAP
    participant H as Hub
    participant G as Hosted cluster
    CO->>O: Phase is Ready
    O->>A: CSI install job
    A->>G: OSAC CSI node plugin, CSIDriver
    A->>H: OSAC CSI controller for this cluster
    A-->>O: job succeeded
    O->>CO: CSIDriverReady is True
    O->>A: cluster storage job, with the tenant's tiers
    A->>H: VAST NFS controller, when not already there
    A->>G: VAST NFS node plugin
    A->>G: StorageClass osac-TENANT-TIER
    A-->>O: job succeeded
    O->>CO: ClusterStorageReady is True
```

The storage job waits for `CSIDriverReady` and for at least one ready tier. It
installs the tiers that are ready at that point and skips the rest.
`ClusterStorageReady` becomes `True` without the skipped tiers, and its message
names them:

```text
tiers that were not ready when storage was installed were skipped: "gold"
```

The StorageClass names only the tier and nothing about VAST. The tenant comes
from the cluster's OSAC CSI controller, which serves only that tenant:

```yaml
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata:
  name: osac-acme-gold
  labels:
    osac.openshift.io/managed-by: osac-csi-driver
provisioner: csi.osac.openshift.io
parameters:
  osac.tier: gold
reclaimPolicy: Delete
volumeBindingMode: Immediate
allowVolumeExpansion: false
```

## Lifecycle of a volume

```mermaid
sequenceDiagram
    participant T as Tenant
    participant G as Hosted cluster
    participant C as OSAC CSI controller (hub)
    participant F as Fulfillment API and operator (hub)
    participant V as VAST NFS controller (hub)
    participant S as VAST
    T->>G: Create PVC
    G->>C: CreateVolume (tier, tenant)
    C->>F: Create Volume
    F->>V: CreateVolume with the tenant's credential
    V->>S: View, quota, directory
    F-->>C: Volume available
    C-->>G: PV with volume id, root_export, mount address
    Note over G: PVC is Bound
    T->>G: Create pod
    G->>S: Node plugins mount the share, no credential
    T->>G: Delete PVC
    G->>C: DeleteVolume
    C->>F: Delete Volume
    F->>V: DeleteVolume with the tenant's credential
    V->>S: Remove view, quota, directory
    Note over G: PV is removed
```

- The OSAC CSI controller refuses a StorageClass that names a tenant other
  than the cluster's.
- The share is `<root_export>/<volume id>` on the mount address. Both come
  from the tenant's VAST settings.
- Attach does nothing for NFS. The OSAC CSI node plugin hands the mount to
  the VAST NFS node plugin.

## Example: ReadWriteMany across two workers

Run as any user of the hosted cluster who can create a project. The cluster
needs at least two workers. Replace the StorageClass name.

```shell
oc new-project nfs-demo
```

Save as `nfs-demo.yaml`:

```yaml
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: shared
  namespace: nfs-demo
spec:
  accessModes: ["ReadWriteMany"]
  storageClassName: osac-acme-gold
  resources:
    requests:
      storage: 1Gi
---
apiVersion: v1
kind: Pod
metadata:
  name: writer
  namespace: nfs-demo
  labels:
    app: nfs-demo-writer
  annotations:
    openshift.io/required-scc: restricted-v2
spec:
  securityContext:
    runAsNonRoot: true
    seccompProfile:
      type: RuntimeDefault
  containers:
    - name: c
      image: docker.io/library/busybox:1.36
      command: ["sh", "-c", "echo hello-from-writer > /data/demo.txt && sync && sleep 3600"]
      securityContext:
        allowPrivilegeEscalation: false
        capabilities:
          drop: ["ALL"]
      readinessProbe:
        exec:
          command: ["test", "-s", "/data/demo.txt"]
      volumeMounts:
        - name: data
          mountPath: /data
  volumes:
    - name: data
      persistentVolumeClaim:
        claimName: shared
---
apiVersion: v1
kind: Pod
metadata:
  name: reader
  namespace: nfs-demo
  annotations:
    openshift.io/required-scc: restricted-v2
spec:
  # Run on a different worker than the writer.
  affinity:
    podAntiAffinity:
      requiredDuringSchedulingIgnoredDuringExecution:
        - labelSelector:
            matchLabels:
              app: nfs-demo-writer
          topologyKey: kubernetes.io/hostname
  securityContext:
    runAsNonRoot: true
    seccompProfile:
      type: RuntimeDefault
  containers:
    - name: c
      image: docker.io/library/busybox:1.36
      command: ["sleep", "3600"]
      securityContext:
        allowPrivilegeEscalation: false
        capabilities:
          drop: ["ALL"]
      volumeMounts:
        - name: data
          mountPath: /data
  volumes:
    - name: data
      persistentVolumeClaim:
        claimName: shared
```

Both pods run as an ordinary non-root user: the `required-scc` annotation keeps
them in `restricted-v2` even when a cluster admin creates them.

Bind the claim, then read on one worker what the other wrote. Both pods can show
a `FailedScheduling` event until the claim binds, and the writer a
`Readiness probe failed` event until it has written the file.

```shell
oc apply -f nfs-demo.yaml
oc -n nfs-demo wait pvc/shared --for=jsonpath='{.status.phase}'=Bound --timeout=120s
oc -n nfs-demo wait pod/writer pod/reader --for=condition=Ready --timeout=300s
oc -n nfs-demo get pods -o wide
oc -n nfs-demo exec reader -- cat /data/demo.txt
```

Expected: the pods are on different nodes, and the reader prints
`hello-from-writer`. The mount inside either pod is the share:

```shell
oc -n nfs-demo exec reader -- grep ' /data ' /proc/mounts
# <mount address>:<root_export>/<volume id> /data nfs rw,...
```

### Check the tenant and tier (CSP)

Get the volume id from the PV, as a cluster admin of the hosted cluster:

```shell
PV=$(oc -n nfs-demo get pvc shared -o jsonpath='{.spec.volumeName}')
oc get pv "$PV" -o jsonpath='{.spec.csi.volumeAttributes.osac\.volume-id}{"\n"}'
```

On the hub, the Volume with that name shows the tier, and its annotation shows
the tenant. Use the namespace where the operator keeps Volumes:

```shell
oc -n <osac-namespace> get vol <volume id> -o wide
oc -n <osac-namespace> get vol <volume id> \
  -o jsonpath='{.metadata.annotations.osac\.openshift\.io/tenant}{"\n"}'
```

On VAST, read the view and the quota at `<root_export>/<volume id>` with the
tenant-admin account from the
[CSP prerequisites](claas-vast-file-prerequisites.md#verifying-the-prerequisites)
(`curl` prompts for the password):

```shell
curl --fail -u '<tenant-admin-username>' -H 'X-Tenant-Name: <vast-tenant-name>' \
  "https://<vms-address>/api/v1/views/?path=<root_export>/<volume id>"
curl --fail -u '<tenant-admin-username>' -H 'X-Tenant-Name: <vast-tenant-name>' \
  "https://<vms-address>/api/v1/quotas/?path=<root_export>/<volume id>"
```

Expected: one view whose `tenant_name` is the VAST tenant from the tenant's
settings and whose `policy` is its `view_policy`, and one quota whose
`hard_limit` is the claim size in bytes. Add `--cacert <ca-file>` if VMS uses a
private certificate authority.

### Delete and confirm cleanup

As the user who created the project:

```shell
oc -n nfs-demo delete pod writer reader
oc -n nfs-demo delete pvc shared
```

Expected: `oc get pv "$PV"`, as a cluster admin, says the PV is not found. As the CSP, the Volume is gone from the hub,
and both VAST queries above return `[]`:

```shell
oc -n <osac-namespace> get vol <volume id>
```

Then remove the project with
`oc delete projects.project.openshift.io nfs-demo`.

Delete all PVCs before you delete the cluster; otherwise their volumes are left
behind in OSAC and on VAST.

## Where to look

Tenant checks run on the hosted cluster. Provider checks run on the hub or on
VAST.

| Question | Who | Check |
|---|---|---|
| Is the CSI driver installed for this cluster? | CSP | `oc -n <osac-namespace> get cord -l osac.openshift.io/clusterorder-uuid=<cluster id> -o jsonpath='{.items[0].status.conditions}'`, condition `CSIDriverReady`. The cluster id is in the ID column of `osac get clusters`. Job history is in `status.csiInstallJobs` |
| Is the StorageClass ready? | CSP | Same command, condition `ClusterStorageReady`. Job history is in `status.clusterStorageJobs` |
| Is the StorageClass there? | Tenant | `oc get storageclass -l osac.openshift.io/managed-by=osac-csi-driver` |
| Why is my claim Pending? | Tenant | `oc describe pvc <name>`. Events come from `csi.osac.openshift.io` |
| Why did provisioning fail? | CSP | `oc -n <osac-namespace> get vol`, then `oc describe vol <name>`: condition `VendorProvisioned`. Then the `vast-csi-controller-nfs` logs in `osac-csi-backends` |
| Why does my pod not start? | Tenant | `oc describe pod <name>`, `FailedMount` events |
| Are the node plugins running? | Tenant | `oc -n osac-csi get daemonset` |
| Did cleanup finish? | Tenant | `oc get pv <name>` returns not found |
| Did cleanup finish on the backend? | CSP | `oc -n <osac-namespace> get vol <volume id>` returns not found, and VAST has no view at the path |

Common failures:

| Symptom | Cause | Who fixes it |
|---|---|---|
| Tenant `StorageBackendReady=False`, reason `VASTNFSPreparationNotReady` | A `<tenant>--<backend>` Secret is missing or invalid | CSP: [create it](tenant-onboarding.md#vast-nfs-preparation-for-claas) before the tenant creates a cluster |
| `ClusterStorageReady=False`, reason `CSIDriverInstallPending` or `CSIDriverInstallFailed` | The CSI install job has not finished, or failed | CSP: read the `CSIDriverReady` message, then the `osac-install-cluster-csi` job output in AAP |
| A tier has no StorageClass, and `ClusterStorageReady=True` | The condition message lists the tier as skipped: its Secret was not ready when the cluster was installed. If the message does not list it, the tier was added later | CSP: [check the tenant](#check-that-the-tenant-is-ready) and fix the Secret. Only new clusters get the tier |
| A tier has no StorageClass, and `ClusterStorageReady=False` with message `tier "<tier>" has no StorageClass` | The storage job failed for that tier's backend | CSP: read the `osac-create-tenant-cluster-storage` job output in AAP |
| Storage job fails at "Fail if the CSIDriver object is absent" | The CSI driver is not on the hosted cluster | CSP: check `CSIDriverReady` |
| Claim Pending, `ProvisioningFailed` with `InvalidArgument` naming the tenant | The StorageClass names a tenant other than the cluster's | Tenant: use the StorageClass OSAC created |
| Claim Pending, `ProvisioningFailed` with `NotFound: storage tier "<tier>" not found` | The StorageClass names a tier that does not exist in OSAC | Tenant: use a StorageClass that OSAC created. CSP if that one fails too: check that the tier still exists |
| Claim Pending, `ProvisioningFailed` with `volume provisioning failed` | OSAC refused the volume, for example over quota, or the backend could not create it. The claim event does not say which | CSP: check the Volume on the hub. If there is none, read the log of that cluster's OSAC CSI controller |
| Claim Pending, `ProvisioningFailed` with `DeadlineExceeded`, and `CERTIFICATE_VERIFY_FAILED` in the `vast-csi-controller-nfs` log | The controller does not trust the VAST management certificate, or it does not name the endpoint's host | CSP: see [VAST management certificate](#vast-management-certificate) |
| Pod stuck, `FailedMount` with `connection refused` on a `csi.vast.vastdata.com-nfs` socket | The VAST NFS node plugin is not running on that worker | Tenant: `oc -n osac-csi get daemonset`. CSP if it stays down |
| Pod stuck, `FailedMount` with `Unavailable`, "storage endpoint is not reachable" | The worker cannot reach or resolve the mount address | CSP: fix routing or DNS. See [driver troubleshooting](../../../osac-csi-driver/README.md#troubleshooting) |

## Updating the OSAC CSI driver on an existing cluster

OSAC installs the driver once per cluster, so an existing cluster keeps its
driver version when you upgrade OSAC. To move a cluster to the version of the
upgraded OSAC, the CSP reruns that cluster's CSI install job in AAP.

Find the job on the hub:

```shell
oc -n <osac-namespace> get cord -l osac.openshift.io/clusterorder-uuid=<cluster id> \
  -o jsonpath='{.items[0].status.csiInstallJobs[-1:].jobID}{"\n"}'
```

In AAP, open that job of the `<prefix>-install-cluster-csi` template
(`osac-install-cluster-csi` by default) and relaunch it. The relaunch reuses
the cluster's own inputs. It updates the OSAC CSI controller on the hub and the
node release on the hosted cluster together, keeps the VAST NFS node plugin,
and leaves mounted volumes in place. The operator does not track a relaunched
job; check its result in AAP.

AAP deletes job records after 120 days by default. If the record is gone, launch
the template with the cluster's current inputs: the ClusterOrder and the hosted
cluster's admin kubeconfig. Run this with access to the hub. It keeps the
kubeconfig in a private temporary directory, deletes it at the end, and prints
only the new job's ID:

```shell
(
  set -eo pipefail
  umask 077
  NS=<osac-namespace>
  CLUSTER_ID=<cluster id>
  AAP=https://<aap-host>/api/controller/v2
  TEMPLATE=osac-install-cluster-csi

  DIR=$(mktemp -d)
  trap 'rm -rf "$DIR"' EXIT

  CO=$(oc -n "$NS" get cord -l osac.openshift.io/clusterorder-uuid="$CLUSTER_ID" -o name)
  [ -n "$CO" ] || { echo "No ClusterOrder for $CLUSTER_ID" >&2; exit 1; }
  oc -n "$NS" get "$CO" -o json > "$DIR/clusterorder.json"
  HC=$(jq -er '.status.clusterReference.hostedClusterName' "$DIR/clusterorder.json")
  HCP_NS=$(jq -er '.status.clusterReference.namespace' "$DIR/clusterorder.json")-$HC
  SECRET=$(oc -n "$HCP_NS" get hostedcontrolplane "$HC" -o jsonpath='{.status.kubeConfig.name}')
  KEY=$(oc -n "$HCP_NS" get hostedcontrolplane "$HC" -o jsonpath='{.status.kubeConfig.key}')
  oc -n "$HCP_NS" extract "secret/$SECRET" --keys="$KEY" --to=- > "$DIR/kubeconfig" 2> /dev/null

  jq -n --slurpfile co "$DIR/clusterorder.json" --rawfile kubeconfig "$DIR/kubeconfig" \
    '{extra_vars: {osac_job_vars: {resource: $co[0], admin_kubeconfig: $kubeconfig}}}' \
    > "$DIR/launch.json"
  printf 'Authorization: Bearer ' > "$DIR/auth"
  oc -n "$NS" extract secret/osac-aap-api-token --keys=token --to=- >> "$DIR/auth" 2> /dev/null

  ID=$(curl -fsS -H @"$DIR/auth" "$AAP/job_templates/?name=$TEMPLATE" | jq -er '.results[0].id')
  curl -fsS -H @"$DIR/auth" -H 'Content-Type: application/json' \
    -d @"$DIR/launch.json" "$AAP/job_templates/$ID/launch/" | jq -er '.id'
)
```

Add `--cacert <ca-file>` to both `curl` commands if AAP uses a private
certificate authority.

Do not upgrade the node release on the hosted cluster by itself. It must match
the controller on the hub.

## Limits

- NFS only. VAST block tiers are not offered on CLaaS clusters.
- Network isolation between tenants is the CSP's to set up on VAST and on the
  network. A tenant is cluster admin on its own hosted cluster.
- OSAC keeps tenants apart, not the clusters of one tenant. A static PV that
  names a volume of another cluster of the same tenant can mount that volume,
  and with `reclaimPolicy: Delete` deleting the PV deletes the volume.

## See also

- [Tenant storage onboarding](tenant-onboarding.md)
- [Storage control plane](../architecture/control-plane.md)
- [OSAC CSI driver](../../../osac-csi-driver/README.md)
- [csi-backends chart](../../../osac-csi-driver/charts/csi-backends/README.md)
