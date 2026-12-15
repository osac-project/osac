# Manual Tests for Pure Storage FlashBlade Integration

This directory contains manual test playbooks for Pure Storage FlashBlade integration with OSAC.

Deployed VMaaS E2E coverage derived from these playbooks is documented in
[Pure FlashBlade VMaaS E2E coverage](../../../../docs/testing/pure-vmaas-e2e-testplan.md).

## Overview

The Pure Storage integration follows a **Realm pool** model where:
- Realms are pre-provisioned on FlashBlade and registered in a pool
- Tenants check out available Realms on setup, claiming the Realm with a
  `coordination.k8s.io/v1` Lease named `pure-realm-claim-<realm>` so two
  concurrent setups cannot take the same Realm
- Realms are released back to the pool on teardown, which deletes the claim
  Lease as well as the tenant's hub Secret
- The CSI driver dynamically creates filesystems on-demand when PVCs are provisioned

### Known limitation: one active Realm per CSI controller

PX-CSI 26.2.2 does not read the per-request Secret that a StorageClass names.
Every `CreateVolume` is provisioned with the `pure.json` the driver loaded
from the watched Secret `osac-csi/px-pure-secret`, and `PureSecretWatcher`
hot-reloads that file when the Secret changes. One controller therefore
serves one Realm at a time, and the request itself carries no tenant or
Realm identity. The per-tenant `pure-csi-secret-*` Secrets that
`ensure_storage_class` creates are not consulted for provisioning.

What the tests in this directory show:

- A PVC whose StorageClass names the Realm currently loaded in
  `px-pure-secret` provisions normally.
- A PVC whose StorageClass names a different Realm stays `Pending` with
  `ProvisioningFailed` (`NFS server <realm>::nfs-server does not match any
  endpoints defined in the px-pure-secret`). It is rejected, not rerouted;
  see step 1b of `test_pure_realm_switch.yml`.
- The check compares the endpoint value, not the tenant identity. A
  StorageClass that names an endpoint present in the loaded `pure.json`
  (for example a shared, non-Realm-qualified NFS endpoint) would be
  provisioned against whatever Realm is loaded.

Until request-level Realm support exists, treat each controller as
single-Realm: serialize credential updates (or run one controller per
Realm) and expect another tenant's PVC to fail, not silently move, while a
different Realm is loaded. The switch play keeps
`osac-csi/px-pure-secret`, `osac-csi/pure-csi-credentials` and
`osac-csi-backends/pure-csi-credentials` in sync because the startup mount
and the watched copy must agree.

## Prerequisites

1. **Environment Variables:**
   ```bash
   # Namespace that holds the realm pool and the per-tenant hub Secrets, and
   # where the operator runs. The operator chart resolves its own
   # OSAC_STORAGE_CONFIG_NAMESPACE from the pod namespace, and the per-tenant
   # controller NetworkPolicy only admits osac-csi plus that namespace, so the
   # two must match. `osac` is the install namespace on the kind cluster;
   # standalone AAP deployments default to `osac-system`.
   export OSAC_STORAGE_CONFIG_NAMESPACE="osac"
   export KUBECONFIG="${HOME}/.kube/config"
   # The array certificate is not issued for the management IP, so tenant
   # setup fails with HTTP -1 unless verification is off.
   export PURE_VALIDATE_CERTS=false
   ```

2. **Kubernetes Cluster:**
   - Cluster must be accessible (e.g., kind cluster `osac-test`)
   - The namespace in `OSAC_STORAGE_CONFIG_NAMESPACE` must exist; the
     operator, when a test uses it, must run in that same namespace

3. **Pure CSI Driver:**
   - For the role-driven tests below, install the OSAC CSI driver: the
     StorageClasses they create use `provisioner: csi.osac.openshift.io`.
   - A standalone, driver-only installation (manifests in `pure-csi-manifests/`,
     provisioner `pxd.portworx.com`) is documented in
     [`pure-csi-driver-installation.md`](pure-csi-driver-installation.md). It
     does not serve the role-driven StorageClasses; use it only for direct
     `pxd.portworx.com` PVC tests.

4. **Fulfillment control plane:**
   - The role-driven sample StorageClass sends `tier=default`. A fresh
     fulfillment database has no such tier, so the resolver rejects the PVC
     with `storage tier "default" not found`.
   - Register an active Pure NFS StorageTier (for example `default`), associate
     it with the Pure StorageBackend, and run the operator with Pure enabled.
     Installing the OSAC CSI driver alone does not establish these
     prerequisites. See
     [`docs/storage/concepts/storagetier.md`](../../../../docs/storage/concepts/storagetier.md)
     and
     [`docs/storage/guides/tenant-onboarding.md`](../../../../docs/storage/guides/tenant-onboarding.md).

5. **FlashBlade Access Tokens:**
   - **Storage Admin Token** - for Realm provisioning (array-wide admin with realm creation permissions)
   - **Realm Admin Token** - for tenant operations (realm-scoped token with NFS export/filesystem permissions)

## Test Playbooks

### 1. Realm Provisioning Tests (Storage Admin Token Required)

These tests require a **storage admin token** with array-wide permissions to create Realms.

#### `test_pure_realm_role.yml`
Tests the `osac.service.pure_realm` role for Realm provisioning.

```bash
# Edit realms.yaml with your configuration first
vi tests/manual/pure/realms.yaml

# Set storage admin token
export PUREFB_API="T-your-storage-admin-token"
export PUREFB_URL="https://10.3.11.50"

ansible-playbook tests/manual/pure/test_pure_realm_role.yml
```

**Tests:**
- Realm provisioning on FlashBlade (requires storage admin permissions)
- NFS server and export policy creation
- Kubernetes Secret creation with realm-scoped token
- Idempotency

**Output:**
- Realm credential Secret: `pure-realm-<realm-name>` (contains realm admin token)

This playbook calls the role directly and does **not** publish
`pure-realm-pool`. Publish the pool with
`playbook_osac_provision_pure_realms.yml` (see the setup flow below) before any
tenant test runs, or `pure_storage/tasks/setup.yaml` fails on a missing pool
ConfigMap.

---

### 2. Tenant Workflow Tests (Realm Admin Token)

These tests use the **realm admin token** stored in the Realm credential Secret (created by Realm provisioning). No environment variables needed - credentials are read from Kubernetes Secrets.

#### `test_pure_setup.yml`
Tests tenant setup: Realm checkout and hub Secret creation.

```bash
ansible-playbook tests/manual/pure/test_pure_setup.yml
```

**Tests:**
- Realm pool validation
- Available Realm selection: each candidate is claimed with a server-side
  applied Lease, and a candidate already claimed by another run is skipped
- Hub Secret creation with tenant-to-Realm allocation
- Idempotency (reuses same Realm on re-run, re-claiming it is a no-op)

**Prerequisites:**
- Realm pool ConfigMap exists: `pure-realm-pool`
- At least one Realm credential Secret exists

**Output:**
- Hub Secret: `pure-tenant-config-test-pure-tenant`
- Lease: `pure-realm-claim-<realm>` holding the tenant-to-Realm claim
- Labels: `osac.openshift.io/pure-realm`, `osac.openshift.io/tenant`

If every candidate is claimed, setup fails with the conflicting Realm names.
`kubectl get leases -l osac.openshift.io/pure-realm-claim=true` shows who holds
each Realm; a Lease left behind by a run that never wrote its hub Secret has to
be deleted by hand before that Realm is claimable again.

---

#### `test_pure_ensure_sc.yml`
Tests StorageClass and CSI Secret creation.

```bash
ansible-playbook tests/manual/pure/test_pure_ensure_sc.yml
```

**Tests:**
- CSI Secret creation with FlashBlade credentials
- StorageClass creation per tier (default, fast)
- Correct provisioner (`csi.osac.openshift.io`)
- OSAC routing tier plus tenant, provider, backend and tier labels

**Prerequisites:**
- `test_pure_setup.yml` completed successfully
- Hub Secret exists

**Output:**
- StorageClasses: `pure-nfs-test-pure-tenant-default-e57bff1f`, `pure-nfs-test-pure-tenant-fast-e4063361`
- CSI Secret: `pure-csi-secret-64387a00a509b29f`

---

#### `test_pure_realm_switch.yml`
Proves that rewriting the controller's watched Secret retargets subsequent
provisioning. Two tenants are onboarded through the real AAP dispatcher
(`storage_provider_action: setup`, so the pool hands each one a Realm), and
the play then creates StorageClasses directly with the standalone driver's
provisioner (`pxd.portworx.com`), because this experiment exercises the shared
standalone controller rather than the production per-tenant controller model.
The play provisions under tenant A's Realm,
switches the watched `pure.json` to tenant B's Realm and provisions again,
then switches back and provisions a third volume, checking through each
Realm's own token that every filesystem landed where the loaded config
pointed. The CSI volume name `pvc-<PVC UID>` embedded in each filesystem name makes
the placement check independent of the driver's own reporting.

Between the first two steps the play also runs a cross-tenant check: while
the controller is still loaded with tenant A's Realm, it creates a PVC in
tenant B's namespace with tenant B's StorageClass. That request is rejected
with `ProvisioningFailed` because the class's `pure_nfs_server` belongs to
tenant B's Realm and the driver only knows the endpoints in the `pure.json`
it has loaded. The step asserts the PVC stays Pending, that the error is
reported to the tenant, and that no filesystem appears in either Realm.

Requires the standalone Pure CSI driver and at least two free Realms in
`pure-realm-pool` for the same FlashBlade; both are claimed for the run and
released on teardown. The play removes its own resources, runs
`teardown_cluster_storage` and `teardown_backend` for both tenants, and
restores the controller to `pure_switch_restore_realm`.
`-e pure_switch_cleanup_only=true` runs only that cleanup.

```bash
ansible-playbook tests/manual/pure/test_pure_realm_switch.yml
```

---

### 3. Teardown Tests

#### `test_pure_teardown_cluster_storage.yml`
Tests cluster-side resource cleanup.

```bash
ansible-playbook tests/manual/pure/test_pure_teardown_cluster_storage.yml
```

**Tests:**
- StorageClass deletion (by label selector)
- CSI Secret deletion
- Idempotency
- Hub Secret preservation (backend resources untouched)

**What it deletes:**
- StorageClasses for the tenant
- CSI Secret in tenant namespace

**What it does NOT delete:**
- Hub Secret (Realm allocation)
- PVCs (user responsibility)
- FlashBlade filesystems (deleted when PVCs are deleted)

---

#### `test_pure_teardown_backend.yml`
Tests backend resource cleanup and Realm release.

```bash
ansible-playbook tests/manual/pure/test_pure_teardown_backend.yml
```

**Tests:**
- Hub Secret deletion
- Realm release back to pool
- Idempotency

**What it deletes:**
- Hub Secret (`pure-tenant-config-<tenant>`)
- Claim Lease (`pure-realm-claim-<realm>`), which returns the Realm to the pool

**What it does NOT delete:**
- Realm itself (stays in pool for reuse)
- Realm credential Secret
- FlashBlade filesystems
- Cluster-side resources (StorageClasses, CSI Secret)

---

### 4. Post-Provisioning Realm Authentication Check

#### `test_flashblade_auth.yml`
Verifies that the Realm-scoped token written by Realm provisioning still
authenticates and can list filesystems. It reads the token from the Realm
credential Secret, not from `PUREFB_API`/`PUREFB_URL`, so it only works after
the Realm exists - on a clean cluster the Secret lookup fails.

```bash
ansible-playbook tests/manual/pure/test_flashblade_auth.yml
```

**Playbook variables:**
- `test_namespace` (default `osac-system`) - namespace holding the Secret
- `test_realm_secret` (default `pure-realm-danni-test-1`) - Realm credential
  Secret to read

**Tests:**
- Reads `mgmt_endpoint`, `api_token` and `realm_name` from the Secret
- FlashBlade API authentication with the Realm-scoped token
- Filesystem listing inside the Realm
- Certificate verification stays on unless `PURE_VALIDATE_CERTS=false`

---

### 5. Operator -> Vendor Controller Test (Real Realm)

#### `test_pure_operator_volume.yml`
Exercises the operator's provisioning path with no fulfillment-service and no
Volume API. It imports `test_pure_setup.yml`, creates a `Volume` CR directly,
stamps `status.provider: pure` / `status.protocol: NFS` (the
fulfillment-service does that in production), and lets
`PureVendorProvisioner` dial the per-tenant Portworx controller recorded in
the hub Secret.

```bash
ansible-playbook tests/manual/pure/test_pure_operator_volume.yml
```

**Path under test:**

`Volume` CR -> `VolumeReconciler` -> `PureVendorProvisioner` ->
per-tenant `pure-csi-<hash>` controller in `osac-csi-backends` -> filesystem
in the tenant's real Realm.

**Not involved:** fulfillment-service, Volume API, OSAC CSI driver,
`csi.osac.openshift.io` StorageClasses, PVCs, kubelet.

**Prerequisites:**
- `OSAC_STORAGE_CONFIG_NAMESPACE` exported with the operator's own namespace
  (`osac` on the kind cluster); the realm pool `pure-realm-pool` and the realm
  credential Secrets live there too
- Realm pool `pure-realm-pool` in that namespace and at least one free Realm
- An operator image built from this branch; it must contain
  `PureVendorProvisioner`, which `ghcr.io/osac-project/osac-operator:latest`
  from main does not
- The play rewrites one operator env var when `pure_operator_configure=true`
  (the default): `OSAC_VENDOR_CONTROLLERS` gains `pure=none`. It prints the
  previous value for manual restoration and never reverts it itself.
- It does not touch `OSAC_STORAGE_CONFIG_NAMESPACE`: instead it fails early
  when the operator resolves a config namespace different from the exported
  one, and it does not patch any NetworkPolicy.

**Tests (current expectation):**
- Hub Secret `pure-tenant-config-test-pure-tenant` carries every field the
  operator reads
- The operator and the storage config namespace are the same
- The per-tenant controller is available
- The operator registers the Pure route and dials that controller
- The `Volume` reaches `Failed` with the vendor's claim error, and the play
  asserts that exact message
- Deleting the CR completes and leaves nothing behind on the backend

**Expected limitation, not a test failure:**
The Portworx Pure driver refuses a `CreateVolume` that does not name a
`PersistentVolumeClaim` it can read with its own Kubernetes client. The
per-tenant controller runs on the hub, while a CLaaS volume's claim lives on
the guest cluster, so no such claim exists where the driver looks and the
call fails with `failed to get PVC: resource name may not be empty`.
`pure_operator_expect_claim_limitation` (default `true`) records this as
expected behaviour and keeps the run green. The assertion still fails when
the failure is a different one - unreachable controller, missing Secret, no
Pure route - so a regression is not masked.

Once the operator can provision without a hub-side claim, set
`-e pure_operator_expect_claim_limitation=false`; the play then requires a
`Ready` Volume and a real filesystem in the Realm, and additionally verifies
`DeleteVolume` through the finalizer.

**Output:**
- Volume phase, provider, protocol and vendor volume id
- On success, the filesystem name in the tenant Realm
- On failure, the `VendorProvisioned` condition message;
  `ProviderNotImplemented` additionally means the operator image lacks the
  Pure provisioner

**Notes:**
- `spec.sizeGiB` is created through `kubectl apply` so it stays an integer.
- The per-tenant controller needs its ClusterRole to grant `purevolumes` in
  apiGroup `storage.purestorage.com` (as the `csi-backends` chart renders it).
  An older ClusterRole using `purestorage.com` blocks `PureVolume` creation.
- Cross-Realm isolation with two tenants and two Realms is covered separately
  by `test_pure_realm_switch.yml`.

---

## Complete Test Workflow

### Setup Flow

```bash
# 1. Provision Realms and publish the Realm pool (one-time setup).
#    Only this playbook writes the pure-realm-pool ConfigMap that tenant
#    setup checks out from; the role-only test above does not.
#    -e fb_url passes the endpoint selected in PUREFB_URL, which otherwise
#    loses to the fb_url value stored in realms.yaml.
export PUREFB_API="T-your-storage-admin-token"
export PUREFB_URL="https://10.3.11.50"
ansible-playbook playbook_osac_provision_pure_realms.yml \
  -e pure_realms_config_path="${PWD}/tests/manual/pure/realms.yaml" \
  -e fb_url="${PUREFB_URL}"

# The `osac-system` namespace used below is the standalone-AAP default.
# Substitute the value of OSAC_STORAGE_CONFIG_NAMESPACE when it differs (a
# kind install with the OSAC operator runs in `osac`).

# 2. Tenant onboarding
ansible-playbook tests/manual/pure/test_pure_setup.yml

# 3. Create StorageClasses
ansible-playbook tests/manual/pure/test_pure_ensure_sc.yml

# 4. Create test PVC and pod
kubectl apply -f - <<EOF
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: pure-test-pvc
  namespace: osac-system
spec:
  accessModes: [ReadWriteOnce]
  storageClassName: pure-nfs-test-pure-tenant-default-e57bff1f
  resources:
    requests:
      storage: 1Gi
---
apiVersion: v1
kind: Pod
metadata:
  name: pure-test-pod
  namespace: osac-system
spec:
  containers:
  - name: busybox
    image: busybox:latest
    command: ["sh", "-c", "echo 'hello' > /data/test.txt && sleep 3600"]
    volumeMounts:
    - name: data
      mountPath: /data
  volumes:
  - name: data
    persistentVolumeClaim:
      claimName: pure-test-pvc
EOF
```

### Operator Path (No Fulfillment)

```bash
# Drive operator -> vendor controller against a real Realm.
# Imports test_pure_setup.yml; needs no fulfillment-service and no Volume API.
ansible-playbook tests/manual/pure/test_pure_operator_volume.yml
```

### Teardown Flow

```bash
# 1. Delete PVCs and pods (triggers CSI driver filesystem deletion)
kubectl -n osac-system delete pod pure-test-pod
kubectl -n osac-system delete pvc pure-test-pvc

# 2. Remove cluster-side resources
ansible-playbook tests/manual/pure/test_pure_teardown_cluster_storage.yml

# 3. Release Realm back to pool
ansible-playbook tests/manual/pure/test_pure_teardown_backend.yml
```

**Important:** Always delete pods before PVCs. PVCs stuck in `Terminating` state are waiting for pods to be deleted due to the `kubernetes.io/pvc-protection` finalizer.

---

## Verification

### Check Realm Pool

```bash
kubectl get configmap pure-realm-pool -n osac-system -o jsonpath='{.data.PURE_REALM_POOL}' | jq
```

### Check Realm Credential Secret

Each Realm has its own Secret, named `pure-realm-<realm-name>`.

```bash
kubectl get secret pure-realm-<realm-name> -n osac-system -o yaml
```

### Check Tenant Allocation

```bash
# Hub Secret (after setup)
kubectl get secret pure-tenant-config-test-pure-tenant -n osac-system -o yaml

# StorageClasses (after ensure_sc)
kubectl get storageclass -l osac.openshift.io/tenant=test-pure-tenant

# CSI Secret (after ensure_sc)
kubectl get secret pure-csi-secret-64387a00a509b29f -n osac-system
```

### Verify PVC Provisioning

```bash
# Check PVC status
kubectl -n osac-system get pvc pure-test-pvc

# Check PV details
kubectl get pv

# Check CSI driver logs
kubectl -n osac-csi-backends logs deploy/pure-csi-controller -c pure-csi-driver --tail=50

# Verify data in pod
kubectl -n osac-system exec pure-test-pod -- cat /data/test.txt
kubectl -n osac-system exec pure-test-pod -- df -hT /data
```

---

## Configuration Files

### `realms.yaml`
Defines Realm configuration for provisioning tests. Edit this file with your FlashBlade parameters:

```yaml
pure_realm_name: "danni-test-1"
pure_realm_config:
  api_token: "{{ lookup('env', 'PUREFB_API') }}"
  mgmt_endpoint: "10.3.11.50"
  nfs_endpoint: "10.7.0.11"
```

---

## Clean Up

**Warning:** These operations delete resources. Only run them if you understand the impact.

```bash
# Delete all tenant resources
kubectl delete storageclass -l osac.openshift.io/tenant=test-pure-tenant
kubectl delete secret -n osac-system -l osac.openshift.io/tenant=test-pure-tenant

# Delete Realm pool (affects all tenants!)
# kubectl delete configmap pure-realm-pool -n osac-system

# Delete Realm credential Secret (breaks tenant workflows!)
# kubectl delete secret pure-realm-<realm-name> -n osac-system
```

**Note:** Do NOT delete Realms from the FlashBlade array manually. Use proper teardown procedures to release them back to the pool.
