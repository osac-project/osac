# csi-backends

Deploys vendor CSI controller pods for the OSAC CSI meta-driver. Each vendor
runs as a separate Deployment + Service exposing gRPC on port 50051.

## Prerequisites

Trident and Pure require secrets, and may require CRDs, created **before**
installing the chart. VAST requires no Secret.

### Trident (NetApp ONTAP)

Trident requires its CRDs (normally installed by the Trident operator) and a
TLS certificate secret for its internal REST API:

```bash
TMPDIR=$(mktemp -d)
openssl genrsa -out "$TMPDIR/caKey" 2048
openssl req -new -x509 -key "$TMPDIR/caKey" -sha256 -days 3650 -subj '/CN=trident-ca' -out "$TMPDIR/caCert"
openssl genrsa -out "$TMPDIR/serverKey" 2048
openssl req -new -key "$TMPDIR/serverKey" -subj '/CN=trident-csi-controller' -out "$TMPDIR/server.csr"
openssl x509 -req -in "$TMPDIR/server.csr" -CA "$TMPDIR/caCert" -CAkey "$TMPDIR/caKey" -CAcreateserial -out "$TMPDIR/serverCert" -days 3650 -sha256
openssl genrsa -out "$TMPDIR/clientKey" 2048
openssl req -new -key "$TMPDIR/clientKey" -subj '/CN=trident-client' -out "$TMPDIR/client.csr"
openssl x509 -req -in "$TMPDIR/client.csr" -CA "$TMPDIR/caCert" -CAkey "$TMPDIR/caKey" -CAcreateserial -out "$TMPDIR/clientCert" -days 3650 -sha256
openssl rand -hex 16 > "$TMPDIR/aesKey"

kubectl -n osac-csi-backends create secret generic trident-csi \
  --from-file=caKey="$TMPDIR/caKey" \
  --from-file=caCert="$TMPDIR/caCert" \
  --from-file=serverKey="$TMPDIR/serverKey" \
  --from-file=serverCert="$TMPDIR/serverCert" \
  --from-file=clientKey="$TMPDIR/clientKey" \
  --from-file=clientCert="$TMPDIR/clientCert" \
  --from-file=aesKey="$TMPDIR/aesKey"
rm -rf "$TMPDIR"
```

Trident also requires its CRDs installed (normally provided by the Trident
operator). Values:

```yaml
trident:
  enabled: true
  config:
    certsSecret: trident-csi
```

### VAST Data

The VAST controllers hold no VAST credential. The osac-operator sends each
tenant's tenant-admin credential and VAST tenant name with every request (see
[Credentials and multi-tenancy](#vast-credentials-and-multi-tenancy)), so the
chart needs no Secret for NFS. Values:

```yaml
vast:
  enabled: true
  protocols:
    block:
      enabled: true        # vast-csi-controller, --plugin block
    nfs:
      enabled: true        # vast-csi-controller-nfs, --plugin nfs
  config:
    mode: controller       # controller (controller-only) | controller_and_node
    caBundle:
      configMap: vms-ca    # in the chart namespace
      key: ca.crt
```

Both controllers verify the VMS certificate by default
(`vast.config.verifySsl: "true"`), and the driver image ships no CA
certificates. Put the PEM certificate of the CA that signed the VMS certificate
in a ConfigMap in the chart namespace and name it in `vast.config.caBundle`.
Without it every VMS request fails. The ConfigMap must exist before the pods
start, and the certificate must name the host or IP address in the VMS
endpoint. The OSAC AAP jobs set this themselves from the hub's `ca-bundle`; see
[VAST NFS storage on CLaaS clusters](../../../docs/storage/guides/claas-vast-nfs.md#vast-management-certificate).

The NFS controller never mounts `vast.config.credentialsSecret`: NFS create
and delete carry the tenant's credential, and the OSAC CSI controller never
sends attach or detach to it (its vendor controller map has no route to the NFS
controller). It also runs with `X_CSI_DISABLE_USAGE_STATS=true`; the driver's
usage report otherwise creates a record in each VAST tenant it serves, and VAST
then refuses to delete that tenant without force removal.

The block controller, including its optional `credentialsSecret` mount, is
unchanged; block attach credentials are
[OSAC-3278](https://redhat.atlassian.net/browse/OSAC-3278)'s. Known behaviour:
the block controller still sends the driver's usage report, so a VAST tenant it
has served cannot be deleted without force removal.

The VAST driver serves a **single plugin per process**, so the chart runs one
controller per enabled protocol: `vast-csi-controller` (Deployment and Service)
for block and `vast-csi-controller-nfs` for NFS. The plugin name is the protocol
key; this chart supports `block` and `nfs` (the image also accepts `cosi`). Both
protocols are disabled by default; enabling `vast` requires enabling at least
one protocol. The Services listen on port 50051
(`vast-csi-controller.osac-csi-backends.svc:50051` for block and
`vast-csi-controller-nfs.osac-csi-backends.svc:50051` for NFS; operator endpoint
keys `vast` and `vast/nfs`). Use
`mode: controller` for the vendor path: the operator issues only controller
RPCs, so node-side NVMe probes (which require the host FS at `/host`) are
skipped, avoiding the block plugin's CrashLoopBackOff under `controller_and_node`.

If your release used `vast.config.plugin`, prepare a complete values file that
keeps your custom settings and removes that key. Enable the protocols the release
uses. For NFS, set `vast.protocols.nfs.enabled: true` and configure the operator's
`vast/nfs` route to the new TLS Service.

On the first upgrade, pass `--reset-values -f migrated-values.yaml`. With
`--reuse-values`, Helm keeps the stored `vast.config.plugin` even when the file
omits it, and the chart rejects the upgrade.

#### VAST NFS CSI TLS

The NFS Service requires TLS 1.3 for gRPC on its configured port. HAProxy presents
the Service certificate, advertises ALPN `h2`, and forwards gRPC to VAST CSI on
pod loopback.
On OpenShift the Service requests a certificate for
`vast-csi-controller-nfs.<namespace>.svc` from the service CA.

The NFS NetworkPolicy allows connections from operator pods configured with a
`vast/nfs` route in the `osac` namespace. If the operator is installed in another
namespace, set `vast.protocols.nfs.networkPolicy.operatorNamespace` in this chart
to the operator's release namespace. When upgrading the charts separately,
upgrade the operator first so its pods have the label required by the policy.

On other clusters, create a Kubernetes TLS Secret in the chart namespace and
set `vast.protocols.nfs.tls.existingSecret` to its name. Use a certificate whose
DNS name matches the operator’s `vast/nfs` route. The operator needs the issuing
CA in its own namespace. See the [operator vendor controller settings][operator].
Update the serving Secret in place when renewing the certificate. HAProxy loads
the replacement without restarting the pod. If the new pair is invalid, HAProxy
keeps its previous certificate and logs the failed update. The operator still
validates the certificate on each new connection. For a CA change, add the new
root to the operator bundle before issuing the new leaf. Keep custom certificate
and key PEMs within the 24 KiB rotation payload limit.

The default image is a versioned Red Hat HAProxy build. For disconnected
installs, mirror the image and set `vast.protocols.nfs.haproxy.image.repository`
and `tag` to the mirrored reference. If you were testing the earlier Envoy chart,
move custom image or resource settings from `vast.protocols.nfs.envoy` to the
corresponding HAProxy values and use a HAProxy 3.0 image with Lua and OpenSSL
support.

[operator]: ../../../osac-operator/README.md

### Pure Storage

Pure runs **one controller per tenant**, so this chart deploys no Pure
workload. During tenant onboarding, AAP's `pure_storage` role renders a
`pure-csi-<tenant-hash>` Deployment and Service, a `px-pure-secret-<hash>`
carrying that tenant's Realm credential, a Secret-scoped Role/RoleBinding and a
per-tenant ClusterRoleBinding in `osac-csi-backends`, then records the
controller endpoint in the tenant's hub Secret. This chart owns only the
cluster-scoped `<release>-pure` ClusterRole those controllers bind to (the
release name is `osac-csi-backends`, so the ClusterRole is
`osac-csi-backends-pure`), and the tenant's own CRDs are installed separately.

Values:

```yaml
pure:
  enabled: true
```

## Provisioning volumes through a vendor controller

The Deployments this chart creates expose each vendor's raw CSI gRPC API on
port 50051. The caller is the osac-operator Volume reconciler: its
`VastVendorProvisioner`
(`../../../osac-operator/internal/controller/vast_vendor_provisioner.go`) dials
the controller for the volume's protocol and issues CSI `CreateVolume` and
`DeleteVolume`. Attach and detach never reach the NFS controller; see
[Credentials and multi-tenancy](#vast-credentials-and-multi-tenancy) for where
they go.

### VAST credentials and multi-tenancy

Each VAST tenant has its own tenant-admin account, and every request carries
that tenant's credential and name. Nothing here is cluster-admin:

- The operator puts `username`, `password` and `endpoint` (the VMS host) in the
  CSI `secrets` of every `CreateVolume` and `DeleteVolume`, with `tenant` set to
  the VAST tenant name. The driver sends `tenant` as the `X-Tenant-Name` header,
  so the call acts inside that tenant only. The VAST tenant name can differ
  from the OSAC tenant name.
- The values come from the tenant's storage configuration on the hub. Supplying
  them from the per-tenant record, including a VAST tenant name and view names
  that are not derived from the OSAC tenant, is the work of
  [OSAC-7839](https://redhat.atlassian.net/browse/OSAC-7839); until it lands
  the provisioner reads the hub Secret `vast-tenant-config-<tenant>` and sends
  the OSAC tenant name as the VAST tenant name, which works only when the CSP
  names the VAST tenant after the OSAC tenant.
- `endpoint` must be in `secrets`: the `X_CSI_VMS_HOST` setting does not apply
  to per-request credentials.
- A request with one tenant's credential cannot use another tenant's view
  policy: VAST answers "No 'viewpolicy' found" and creates nothing.
- NFS attach and detach need no credential when the OSAC CSI controller's
  `--vendor-controllers` map routes `vast/nfs` to `none`
  ([OSAC-7974](https://redhat.atlassian.net/browse/OSAC-7974)): the controller
  then answers them without calling a vendor controller. The CSIDriver keeps
  `attachRequired: true`, so without that route the attach of an NFS volume
  goes to the bare `vast` endpoint, the block controller. The VAST NFS node
  plugin, running with `X_CSI_ATTACH_REQUIRED=false`, builds the mount from
  `root_export` and `vip_pool_fqdn` in the volume context without calling VMS
  ([OSAC-7981](https://redhat.atlassian.net/browse/OSAC-7981)). The volume
  context therefore needs `vip_pool_fqdn`, not `vip_pool_name`: with a pool
  name the node plugin would have to call VMS.

Verified against the pinned `vastdataorg/csi:v2.6.8` image and VAST 5.4.1, with
two tenants, tenant-admin credentials only and no Secret mounted on the
controllers: NFS create, retry, publish and unpublish succeed; without
credentials, create and publish fail with "Could not find username".

### VAST NFS `CreateVolume` contract

| Field | Value |
|-------|-------|
| `name` | volume name |
| `capacity_range.required_bytes` | size in bytes |
| `volume_capabilities[0]` | `mount` with an empty `fs_type` (the driver rejects `fs_type=nfs`), access mode from the Volume |
| `parameters` | `root_export`, `view_policy` (the tenant's per-tier view policy), `vip_pool_fqdn`, optional `qos_policy` |
| `parameters.vip_pool_fqdn` | e.g. `pool.vast.example`. DNS name of the VIP pool serving the NFS mount. `vip_pool_fqdn_random_prefix` is a boolean that defaults to `true` when omitted: each mount then uses a random label under the FQDN, which needs wildcard DNS. Set it to `"false"` to mount the FQDN itself |
| `secrets` | `username`, `password`, `endpoint`, `tenant` |

`DeleteVolume` carries the vendor volume ID and the same `secrets`.

### CSP prerequisites for VAST

The CSP creates and configures these before a tenant's storage is used. OSAC
creates none of them and cannot verify the cluster-wide settings, so a missing
item shows up as a failed volume operation.

| Prerequisite | Why | If missing |
|--------------|-----|------------|
| Trash Folder Access enabled on the VAST cluster (VAST 5.4: Settings > Cluster > General). Observed on VAST 5.4.1: with the cluster setting on and a new tenant at its defaults, a tenant admin's `delete_folder` call succeeded (a direct API call on an empty directory, not through the driver); the API shows no per-tenant trash switch, only `trash_gid`. After enabling the cluster setting, restart the VAST NFS controller: per the v2.6.8 source, after one "trash folder disabled" refusal the driver stops using the trash API for an hour, for every tenant in that controller process | The driver deletes NFS volume data through the trash API. Its local-mount fallback reads one deletion view policy per controller process, which must be in the same tenant as the volume, so it cannot serve more than one tenant. VAST documents Trash Folder Access as required for multi-tenant CSI use ([About VAST CSI Driver](https://docs.vastdata.com/develop/docs/about-vast-csi-driver-2-6)) | NFS volume deletion fails and leaves the view and quota. Observed on the dev VAST with the cluster setting off (`enable_trash=False`): the vendor controller's DeleteVolume failed with a message naming `deletionViewPolicy`, and the view and quota stayed |
| A VAST tenant per OSAC tenant, with a tenant-admin account (Logical realm: create, view, edit, delete) | Every request authenticates as that tenant | Requests fail authentication |
| An NFS view policy (per tier, or one per tenant as in our runs), and optionally a QoS policy | The provisioner names them; it does not create them | Create fails with "No 'viewpolicy' found" |
| A VIP pool for the tenant (or per tier), with a mount address (a DNS name or an IP address) that the tenant's CLaaS workers can resolve and reach. The volume must be created with the vendor's random prefix off (`vip_pool_fqdn_random_prefix: "false"`; the vendor default is on), and then wildcard DNS is not needed. Set `"false"` in the create parameters only: in a hand-written PV's volume context, leave the key out, because the vendor node treats any value there, `"false"` included, as on (`vast_csi/plugins/nfs.py`, v2.6.8; observed with a test DNS zone, where it tried to mount from `<label>.<name>`). The reason the prefix must be off: with NFS attach off, the node builds a new random name on every publish, so a repeated publish of a mounted volume with the prefix on replaces the working mount, and leaves none if the new name does not resolve. Observed with the vendor NFS node and a test DNS zone, not VAST's DNS: with the prefix off, the node mounted from the bare name; with it on, the node mounted from `<label>.<name>`, and a process in its own mount namespace with private propagation (as a pod's container gets) that was already using the old mount kept using it (a Docker stand-in, not a real kubelet; later kubelet steps were not tested) | Nodes mount from `vip_pool_fqdn` without calling VMS | Pods cannot mount the volume |
| The view policy allows the NFS version the workers mount with. In our runs the first mount attempt failed with "mount(2): Operation not permitted" and fell back to NFSv3 (we infer the view refused NFSv4). NFSv3 needs `rpcbind` and `rpc.statd` on the worker ("rpc.statd is not running but is required for remote locking"), which the guest VAST NFS node is to provide ([OSAC-7981](https://redhat.atlassian.net/browse/OSAC-7981)) | Mount behavior on the workers | Mounts fail. With a view policy created with VAST's defaults (`nfs_root_squash=*`), root writes land as 65534 |
| NFS isolation between tenants: each tenant's VIP pool reachable only from that tenant's workers, and view-policy host rules restricted to that tenant's client addresses | A tenant is admin on its own CLaaS cluster and can NFS-mount any export it can reach without the OSAC CSI driver | With a reachable VIP pool and a view policy open to all hosts (the VAST default), another tenant's admin can mount the share read-write (shown with a credential-free vendor NFS node standing in for that tenant's worker; no write was attempted). Separate networks per tenant refused the cross-tenant mount. A host rule naming a different host refused the mount; a rule admitting one tenant's workers while refusing another's was not tested |

### Security notes for VAST

What crosses the network, and how:

| From | To | Carries | Transport |
|------|----|---------|-----------|
| osac-operator pod (its release namespace, on the hub) | VAST controller Services in `osac-csi-backends` (`vast-csi-controller-nfs` for NFS), port 50051 | CSI `CreateVolume`/`DeleteVolume` with the tenant's tenant-admin `username`, `password`, `endpoint` and `tenant` in `secrets`, on every call | gRPC over TCP, **plaintext**: the operator dials without TLS, and the vendor server listens only without TLS (`add_insecure_port` in `vast_csi/server.py`, v2.6.8 and v2.7.1) |
| VAST controllers | VMS management endpoint | REST calls authenticated with the request's credential | HTTPS; certificate checked when `vast.config.verifySsl` is `"true"` (the default) |

A pod that can reach port 50051 on the controller Services, or observe pod
traffic on the hub network, can read tenant-admin credentials. Each credential
is limited to one VAST tenant; none is cluster-admin. Ways to limit the
exposure with the vendor image as shipped:

- A NetworkPolicy in `osac-csi-backends` that admits port 50051 only from the
  osac-operator pods. This needs a CNI that enforces NetworkPolicy, as
  OVN-Kubernetes does. The chart does not create one.
- Encryption of pod-to-pod traffic on the hub network, for example
  OVN-Kubernetes IPsec on OpenShift.

TLS between the operator and the controllers would need a TLS-terminating proxy
in the controller pod (the vendor listening on a local socket only) and a
change to how the operator dials. Neither exists today.

## Registry authentication

If vendor images require private registry access (e.g. `registry.connect.redhat.com`
for Trident), create a pull secret and reference it:

```bash
kubectl -n osac-csi-backends create secret docker-registry pull-secret \
  --docker-server=registry.connect.redhat.com \
  --docker-username='<token-name>' \
  --docker-password='<token-value>'
```

```yaml
imagePullSecrets:
  - name: pull-secret
```
