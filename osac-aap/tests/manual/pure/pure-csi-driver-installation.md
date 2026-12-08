# Pure CSI Driver Installation Guide

Standalone Pure CSI (Portworx `px-pure-csi-driver` 26.2.2) installation for local kind cluster.

**OSAC meta-driver is NOT used.** No `osac-csi-driver` (meta) controller, no
`csi.osac.openshift.io` CSIDriver. The Pure controller runs with the
provisioner/attacher sidecars the meta-driver would otherwise host.

This guide covers CSI driver installation only. For StorageClass and Secret creation per tenant, see the AAP playbooks in [`README.md`](README.md).

## Environment

- kind cluster `osac-test`, node `osac-test-control-plane` (k8s v1.35.0,
  containerd 2.2.0, Debian 12), no taints.

## Manifests

The installation manifests are in `pure-csi-manifests/`:

| File | Contents |
|---|---|
| `00-namespaces.yaml` | `osac-csi`, `osac-csi-backends` |
| `05-purevolumes-crd.yaml` | `purevolumes.storage.purestorage.com` (Namespaced, v1alpha1, preserve-unknown-fields) |
| `06-storagenodeinitiators-crd.yaml` | `storagenodeinitiators.storage.purestorage.com` (**Cluster-scoped**, preserve-unknown-fields) |
| `20-controller.yaml` | SA/ClusterRole/Binding + `pure-csi-controller` Deployment: driver (`--plugin=controller --mode=standalone`, unix socket) + `csi-provisioner` + `csi-attacher` |
| `30-node.yaml` | SA/ClusterRole/Binding + ConfigMaps (`multipath`, `mountshim`) + `osac-csi` NetworkPolicy + `pure-csi-node` DaemonSet: driver (`--plugin=node --mode=standalone`) + `csi-liveness-probe` (CSI `Probe` behind `/healthz`) + `csi-node-driver-registrar` |
| `40-csidriver.yaml` | CSIDriver `pxd.portworx.com` registration |

`30-node.yaml` documents one scoped security-policy exception: the
`pure-csi-node` container runs privileged as root with `hostPID`/`hostNetwork`
to mount host filesystems and enter the host mount namespace via `nsenter`. The
registrar and liveness-probe sidecars run unprivileged. Do not replicate the
exception for other workloads.

## Installation Steps

```bash
cd tests/manual/pure/pure-csi-manifests

# 1. Create namespaces
kubectl apply -f 00-namespaces.yaml

# 2. Apply CRDs
kubectl apply -f 05-purevolumes-crd.yaml -f 06-storagenodeinitiators-crd.yaml

# 3. Create the FlashBlade credential Secret in both namespaces.
#    The controller mounts the whole Secret; the node plugin mounts its
#    pure.json key. Both workloads read the same Secret name.
#    The block runs in a subshell: mktemp creates the file owner-only (0600)
#    and the EXIT trap deletes it as soon as the block ends, including when a
#    Secret creation fails.
(
pure_file="$(mktemp)"
trap 'rm -f "$pure_file"' EXIT
cat > "$pure_file" <<'EOF'
{"FlashBlades":[{"MgmtEndPoint":"<mgmt-endpoint>","NFSEndPoint":"<nfs-endpoint>","APIToken":"<realm-token>","Realm":"<realm>"}]}
EOF
for ns in osac-csi osac-csi-backends; do
  kubectl -n "$ns" create secret generic pure-csi-credentials \
    --from-file=pure.json="$pure_file"
done
)

# 4. Deploy controller
kubectl apply -f 20-controller.yaml

# 5. Deploy node DaemonSet
kubectl apply -f 30-node.yaml

# 6. Register CSIDriver
kubectl apply -f 40-csidriver.yaml
```

## Credential Secrets

The driver cannot start without its FlashBlade credentials. Three Secrets are
involved, and all of them carry the same `pure.json`:

| Secret | Namespace | Consumer |
|---|---|---|
| `px-pure-secret` | `osac-csi` | Controller; the driver watches this Secret |
| `pure-csi-credentials` | `osac-csi` | Node DaemonSet volume mount |
| `pure-csi-credentials` | `osac-csi-backends` | Controller volume mount |

Each `FlashBlades` entry **must** set `Realm`. With a Realm-scoped token and no
`Realm`, the driver requests an array-scope filesystem name, which the array
rejects with `Operation not permitted`; creating it with an array-admin token
instead puts the filesystem outside the Realm. With `Realm` set, the driver
prefixes names with `<realm>::` and the filesystem is created inside the Realm.

Build the JSON from the Realm credential Secret (it never prints the token):

```bash
REALM=danni-test-1
PURE_JSON=$(kubectl -n osac-system get secret pure-realm-$REALM -o json |
  jq -c --arg r "$REALM" '{FlashBlades:[{
    MgmtEndPoint:(.data.mgmt_endpoint|@base64d),
    NFSEndPoint:(.data.nfs_endpoint|@base64d),
    APIToken:(.data.api_token|@base64d),
    Realm:$r}]}')

kubectl -n osac-csi create secret generic px-pure-secret \
  --from-literal=pure.json="$PURE_JSON" --dry-run=client -o yaml | kubectl apply -f -
kubectl -n osac-csi create secret generic pure-csi-credentials \
  --from-literal=pure.json="$PURE_JSON" --dry-run=client -o yaml | kubectl apply -f -
kubectl -n osac-csi-backends create secret generic pure-csi-credentials \
  --from-literal=pure.json="$PURE_JSON" --dry-run=client -o yaml | kubectl apply -f -

kubectl -n osac-csi-backends rollout restart deploy/pure-csi-controller
```

Keep the three Secrets in sync when the Realm or its token changes. The
controller hot-reloads `osac-csi/px-pure-secret` through `PureSecretWatcher`,
so it does not need a restart after that Secret changes;
`test_pure_realm_switch.yml` exercises that path. The startup-mounted
`pure-csi-credentials` copies are read when a pod starts, so restart the pods
that mount them when those copies change.

## Node Prerequisites (kind clusters only)

For kind nodes, multipath-tools may need to be installed (only needed if `PURE_FLASHARRAY_SAN_TYPE=ISCSI` is set, which is NOT the case for FlashBlade NFS):

```bash
kubectl -n osac-csi run nodeinstall --rm -i --restart=Never \
  --image=debian:bookworm-slim --overrides='{"spec":{"containers":[{"name":"c",
  "image":"debian:bookworm-slim","command":["chroot","/host","/bin/bash","-c",
  "apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq multipath-tools"],
  "volumeMounts":[{"name":"h","mountPath":"/host"}],"securityContext":{"privileged":true}}],
  "volumes":[{"name":"h","hostPath":{"path":"/"}}]}}'
```

The node should already have util-linux `mount` and `mount.nfs` (nfs-common).

## Verification

After installation, verify the driver is running:

```bash
# Check CSI driver registration
kubectl get csidriver | grep pxd.portworx.com

# Check controller pods
kubectl -n osac-csi-backends get pods

# Check node pods
kubectl -n osac-csi get pods

# Verify CSI driver is registered on nodes
kubectl get csinode <node-name> -o jsonpath='{.spec.drivers[*].name}'
```
