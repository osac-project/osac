#!/bin/bash
set -e

# Get the directory where this script is located
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
export KUBECONFIG="${SCRIPT_DIR}/kubeconfig-osac-test"

# shellcheck source-path=SCRIPTDIR
source "${SCRIPT_DIR}/release_manifest_urls.sh"

# shellcheck source-path=SCRIPTDIR
source "${SCRIPT_DIR}/mock_process_helpers.sh"

# PID files can outlive an interrupted run. Stop the mock each one still names
# before starting a replacement; do not discard a record for a process that is
# still running, or the next port check will meet the old process.
stop_stale_mocks() {
  local pair pid_file expected pid rc
  for pair in ".mock_vms_pid:mock_vms_server.py" \
              ".mock_vms_pid_b:mock_vms_server.py" \
              ".mock_flashblade_pid:mock_flashblade_server.py"; do
    pid_file="${SCRIPT_DIR}/${pair%%:*}"
    expected="${pair#*:}"
    [ -f "${pid_file}" ] || continue
    pid=$(cat "${pid_file}")
    echo "Stopping leftover mock from an earlier run (PID: ${pid})..."
    rc=0
    stop_mock_process "${pid}" "${expected}" "leftover mock" || rc=$?
    if [ "${rc}" -eq 1 ]; then
      echo "ERROR: leftover mock (PID ${pid}) is still running; refusing to start another" >&2
      exit 1
    fi
    rm -f "${pid_file}"
  done
}

stop_stale_mocks

cleanup_started_mocks() {
  local pair pid_file expected pid
  for pair in ".mock_vms_pid:mock_vms_server.py" \
              ".mock_vms_pid_b:mock_vms_server.py" \
              ".mock_flashblade_pid:mock_flashblade_server.py"; do
    pid_file="${SCRIPT_DIR}/${pair%%:*}"
    expected="${pair#*:}"
    [ -f "${pid_file}" ] || continue
    pid=$(cat "${pid_file}")
    if stop_mock_process "${pid}" "${expected}" "mock started by this run"; then
      rm -f "${pid_file}"
    fi
  done
}
# set -e is active; an ERR trap stops the mocks this script started when setup
# fails before the test runner can take over. A successful exit keeps them.
trap cleanup_started_mocks ERR

apply_release_manifest() {
  local manifest="$1"
  if [ -n "${OSAC_AAP_MANIFEST_DIR:-}" ]; then
    manifest="${OSAC_AAP_MANIFEST_DIR}/${manifest##*/}"
  fi
  kubectl apply -f "$manifest"
}

echo "=== Setting up test environment ==="

# 0. Delete existing cluster if it exists
echo "Cleaning up any existing test cluster..."
kind delete cluster --name osac-test 2>/dev/null || true

# 0.5. Verify project Python dependencies
echo "Verifying project Python dependencies..."
uv run python -c "import kubernetes, openstack"

# 1. Create kind cluster
echo "Creating kind cluster..."
kind create cluster --name osac-test --wait 5m

# 1.5. Export kubeconfig to dedicated file
echo "Exporting kubeconfig to dedicated file..."
kind export kubeconfig --name osac-test --kubeconfig "${SCRIPT_DIR}/kubeconfig-osac-test"
echo "Kubeconfig exported to: ${SCRIPT_DIR}/kubeconfig-osac-test"

# 2. Install OSAC CRDs
echo "Installing OSAC CRDs..."
REPO_ROOT="$(cd "${SCRIPT_DIR}/../../.." && pwd)"
kubectl apply -f "${REPO_ROOT}/osac-operator/config/crd/bases/"

# 2.1. Install external CRDs needed by workflows
echo "Installing KubeVirt operator..."
apply_release_manifest "$KUBEVIRT_OPERATOR_URL"

echo "Waiting for KubeVirt operator to be ready..."
kubectl wait --for=condition=Available --timeout=120s -n kubevirt deployment/virt-operator || echo "KubeVirt operator not ready yet"

echo "Installing KubeVirt CR to trigger CRD creation..."
apply_release_manifest "$KUBEVIRT_CR_URL"

echo "Waiting for VirtualMachine CRD to be created..."
timeout 60 bash -c 'until kubectl get crd virtualmachines.kubevirt.io 2>/dev/null; do echo "Waiting for VirtualMachine CRD..."; sleep 2; done' || {
  echo "Timeout waiting for VirtualMachine CRD" >&2
  exit 1
}
kubectl wait --for=condition=Established --timeout=60s crd/virtualmachines.kubevirt.io

echo "Installing CDI operator for DataVolume support..."
apply_release_manifest "$CDI_OPERATOR_URL"

echo "Waiting for CDI operator to be ready..."
kubectl wait --for=condition=Available --timeout=120s -n cdi deployment/cdi-operator || echo "CDI operator not ready yet"

echo "Installing CDI CR to trigger DataVolume CRD creation..."
apply_release_manifest "$CDI_CR_URL"

echo "Waiting for DataVolume CRD to be created..."
timeout 60 bash -c 'until kubectl get crd datavolumes.cdi.kubevirt.io 2>/dev/null; do echo "Waiting for DataVolume CRD..."; sleep 2; done' || {
  echo "Timeout waiting for DataVolume CRD" >&2
  exit 1
}
kubectl wait --for=condition=Established --timeout=60s crd/datavolumes.cdi.kubevirt.io

# 2.2. Scale down all deployments (keep CRs and CRDs)
echo "Scaling down all KubeVirt and CDI deployments to save resources..."
kubectl scale deployment -n kubevirt --all --replicas=0 || echo "Could not scale kubevirt deployments"
kubectl scale deployment -n cdi --all --replicas=0 || echo "Could not scale cdi deployments"

echo "Waiting for pods to terminate..."
kubectl wait --for=delete pod --all -n kubevirt --timeout=60s 2>/dev/null || echo "Some kubevirt pods still terminating"
kubectl wait --for=delete pod --all -n cdi --timeout=60s 2>/dev/null || echo "Some cdi pods still terminating"

# Scaled-to-0 deployments leave these APIServices registered but unreachable, which
# breaks cluster-wide discovery and can wedge any later namespace delete forever.
echo "Removing stale KubeVirt/CDI APIServices to keep namespace discovery healthy..."
kubectl delete apiservice v1.subresources.kubevirt.io v1alpha3.subresources.kubevirt.io v1beta1.upload.cdi.kubevirt.io --ignore-not-found 2>/dev/null || echo "Could not remove one or more stale APIServices"

# Scaled-to-0 virt-api also leaves MutatingWebhookConfigurations and
# ValidatingWebhookConfigurations pointing at the unreachable
# virt-api.kubevirt.svc service.  Any VMI or DataVolume creation
# hits these stale webhooks and gets HTTP 500 "connection refused".
# Remove them so tests can create synthetic VMI fixtures directly.
# Only KubeVirt/CDI register webhooks on this dedicated Kind
# cluster, so --all is safe and avoids hard-coding version-specific
# webhook configuration names.
echo "Removing stale KubeVirt/CDI admission webhooks (virt-api is scaled down)..."
kubectl delete mutatingwebhookconfigurations --all --ignore-not-found 2>/dev/null || echo "Could not remove one or more mutating webhook configurations"
kubectl delete validatingwebhookconfigurations --all --ignore-not-found 2>/dev/null || echo "Could not remove one or more validating webhook configurations"

echo "KubeVirt and CDI deployments scaled down. CRs and CRDs remain available for testing."

echo "Installing OLM CRDs..."
kubectl apply -f https://github.com/operator-framework/operator-lifecycle-manager/releases/download/v0.25.0/crds.yaml 2>/dev/null || echo "OLM CRDs may already exist or URL changed"

echo "Installing RHACM CRDs (ManagedCluster)..."
kubectl apply -f https://raw.githubusercontent.com/stolostron/managedcluster-import-controller/main/deploy/crds/cluster.open-cluster-management.io_managedclusters.yaml 2>/dev/null || echo "RHACM CRDs may already exist or URL changed"

echo "Installing HyperConverged CRD (OpenShift Virtualization / CNV)..."
kubectl apply --server-side -f https://raw.githubusercontent.com/kubevirt/hyperconverged-cluster-operator/main/deploy/crds/hco00.crd.yaml 2>/dev/null || echo "HyperConverged CRD may already exist or URL changed"

echo "Waiting for HyperConverged CRD to be established..."
kubectl wait --for=condition=Established crd/hyperconvergeds.hco.kubevirt.io --timeout=60s || echo "Timeout waiting for HyperConverged CRD"

# 3. Create test namespaces
echo "Creating test namespaces..."
kubectl create namespace osac-system || true
kubectl create namespace osac-workflows-test || true
kubectl create namespace cluster-test-cluster-work || true
kubectl create namespace computeinstance-test-vm-work || true
kubectl create namespace computeinstance-test-vm-gpu-work || true
kubectl create namespace test-subnet || true
kubectl create namespace openshift-cnv || true

# ClusterOrder fixtures use the role's provider-default lookup instead of
# carrying pull-secret material inline. Generate an unreachable-registry
# placeholder at runtime; tests override cluster creation before an image pull.
echo "Creating fake provider-default credentials for integration tests..."
test_credentials_dir="$(mktemp -d)"
python3 - "${test_credentials_dir}/pull_secret" <<'PY'
import base64
import json
import secrets
import sys

auth = base64.b64encode(f"fixture:{secrets.token_urlsafe(32)}".encode()).decode()
with open(sys.argv[1], "w", encoding="utf-8") as pull_secret_file:
    json.dump({"auths": {"fixture.invalid": {"auth": auth}}}, pull_secret_file)
PY
printf '%s' 'fixture-ssh-public-key' >"${test_credentials_dir}/ssh_public_key"
kubectl create secret generic cluster-credentials \
  --namespace default \
  --from-file=pull_secret="${test_credentials_dir}/pull_secret" \
  --from-file=ssh_public_key="${test_credentials_dir}/ssh_public_key" \
  --dry-run=client -o yaml | kubectl apply -f -
rm -rf "${test_credentials_dir}"

# 4. Create minimal HyperConverged CR for GPU passthrough tests
echo "Creating HyperConverged CR for GPU passthrough tests..."
# Created via v1, matching the version the ocp_virt_vm role's GPU passthrough
# task prefers (and falls back from) and the version the test itself reads
# through in baseline.yml. Creating through v1beta1 while reading/patching
# through v1 lets the CRD's structural defaulting populate the object under
# one version's schema and validate it under the other's on the next write.
kubectl apply -f - <<HCEOF
apiVersion: hco.kubevirt.io/v1
kind: HyperConverged
metadata:
  name: kubevirt-hyperconverged
  namespace: openshift-cnv
spec: {}
HCEOF

# 5. Apply test fixtures
# Note: computeinstance-defaults-test.yaml is intentionally omitted — it has no required
# spec fields (tests defaults merging) and is read from file by tests via lookup().
echo "Applying test fixtures..."
kubectl apply -f "${SCRIPT_DIR}/fixtures/clusterorder-test.yaml"
kubectl apply -f "${SCRIPT_DIR}/fixtures/computeinstance-test.yaml"
kubectl apply -f "${SCRIPT_DIR}/fixtures/computeinstance-with-gpu-test.yaml"

# 5.1. Apply storage test fixtures and CRDs (conditional)
if [ "${STORAGE_TESTS_ENABLED:-}" = "true" ]; then
  echo "Installing VolumeSnapshot CRDs for storage tests..."
  kubectl apply -f https://raw.githubusercontent.com/kubernetes-csi/external-snapshotter/v8.5.0/client/config/crd/snapshot.storage.k8s.io_volumesnapshotclasses.yaml 2>/dev/null || echo "VolumeSnapshotClass CRD may already exist"
  kubectl apply -f https://raw.githubusercontent.com/kubernetes-csi/external-snapshotter/v8.5.0/client/config/crd/snapshot.storage.k8s.io_volumesnapshots.yaml 2>/dev/null || echo "VolumeSnapshot CRD may already exist"
  kubectl apply -f https://raw.githubusercontent.com/kubernetes-csi/external-snapshotter/v8.5.0/client/config/crd/snapshot.storage.k8s.io_volumesnapshotcontents.yaml 2>/dev/null || echo "VolumeSnapshotContent CRD may already exist"

  echo "Applying storage test fixtures..."
  kubectl apply -f "${SCRIPT_DIR}/fixtures/storage/" || true

  echo "Creating fake VAST CSIDrivers (short-circuits OLM installation in tests)..."
  kubectl apply -f - <<CSIEOF
apiVersion: storage.k8s.io/v1
kind: CSIDriver
metadata:
  name: csi.vastdata.com
spec:
  attachRequired: false
---
apiVersion: storage.k8s.io/v1
kind: CSIDriver
metadata:
  name: block.csi.vastdata.com
spec:
  attachRequired: true
CSIEOF

  echo "Creating fake OSAC and Pure CSIDrivers (short-circuits driver installation in tests)..."
  kubectl apply -f - <<PURECSIEOF
apiVersion: storage.k8s.io/v1
kind: CSIDriver
metadata:
  name: csi.osac.openshift.io
spec:
  attachRequired: false
  podInfoOnMount: false
---
apiVersion: storage.k8s.io/v1
kind: CSIDriver
metadata:
  name: pxd.portworx.com
spec:
  attachRequired: true
  podInfoOnMount: false
PURECSIEOF

  # Generate self-signed TLS cert for mock VMS server
  echo "Generating TLS certificate for mock VMS server..."
  mkdir -p "${SCRIPT_DIR}/certs"
  openssl req -x509 -newkey rsa:2048 \
    -keyout "${SCRIPT_DIR}/certs/mock.key" \
    -out "${SCRIPT_DIR}/certs/mock.pem" \
    -days 1 -nodes -subj "/CN=127.0.0.1" \
    -addext "subjectAltName=DNS:localhost,IP:127.0.0.1" 2>/dev/null

  # Start mock VMS server for storage integration tests (TLS required by vastdata.vms modules)
  echo "Starting mock VMS server (TLS)..."
  python3 "${SCRIPT_DIR}/mock_vms_server.py" 18443 \
    --tls --cert "${SCRIPT_DIR}/certs/mock.pem" --key "${SCRIPT_DIR}/certs/mock.key" &
  MOCK_VMS_PID=$!
  echo "${MOCK_VMS_PID}" > "${SCRIPT_DIR}/.mock_vms_pid"

  # Wait for mock server to be ready
  SERVER_READY=0
  for i in $(seq 1 10); do
    if curl -sk --max-time 2 https://127.0.0.1:18443/api > /dev/null 2>&1; then
      echo "Mock VMS server ready on port 18443 (PID: ${MOCK_VMS_PID})"
      SERVER_READY=1
      break
    fi
    sleep 1
  done
  if [ "${SERVER_READY}" -eq 0 ]; then
    echo "ERROR: First mock VMS server failed to become ready on port 18443"
    exit 1
  fi

  # Second mock VMS server: a SEPARATE VAST array, for the multi-backend tests.
  # Two backends of one tenant are two distinct arrays in production, each with
  # its own object store (same tenant name, same per-tenant manager username).
  # Sharing one mock would make the second backend's manager creation collide
  # with the first's and mask exactly the per-backend isolation under test.
  echo "Starting second mock VMS server (TLS) for multi-backend tests..."
  python3 "${SCRIPT_DIR}/mock_vms_server.py" 18445 \
    --tls --cert "${SCRIPT_DIR}/certs/mock.pem" --key "${SCRIPT_DIR}/certs/mock.key" &
  MOCK_VMS_PID_B=$!
  echo "${MOCK_VMS_PID_B}" > "${SCRIPT_DIR}/.mock_vms_pid_b"

  SERVER_READY_B=0
  for i in $(seq 1 10); do
    # Check that port 18445 is owned by our mock process and responds successfully
    PORT_OWNER=$(lsof -ti :18445 2>/dev/null || true)
    if [ "${PORT_OWNER}" = "${MOCK_VMS_PID_B}" ] && \
       curl -sk --max-time 2 -o /dev/null -w '%{http_code}' https://127.0.0.1:18445/api 2>/dev/null | grep -q '^2'; then
      echo "Second mock VMS server ready on port 18445 (PID: ${MOCK_VMS_PID_B})"
      SERVER_READY_B=1
      break
    fi
    sleep 1
  done
  if [ "${SERVER_READY_B}" -eq 0 ]; then
    echo "ERROR: Second mock VMS server failed to become ready on port 18445"
    exit 1
  fi

  # Start the mock FlashBlade server used by the pure_storage_setup target.
  echo "Starting mock FlashBlade server (TLS)..."
  python3 "${SCRIPT_DIR}/mock_flashblade_server.py" --port 18444 \
    --tls --cert "${SCRIPT_DIR}/certs/mock.pem" --key "${SCRIPT_DIR}/certs/mock.key" &
  MOCK_FLASHBLADE_PID=$!
  echo "${MOCK_FLASHBLADE_PID}" > "${SCRIPT_DIR}/.mock_flashblade_pid"

  SERVER_READY_FB=0
  for i in $(seq 1 10); do
    # Check that port 18444 is owned by our mock process and responds successfully
    PORT_OWNER=$(lsof -ti:18444 2>/dev/null || true)
    if [ "${PORT_OWNER}" = "${MOCK_FLASHBLADE_PID}" ] && \
       curl -sk --max-time 2 -o /dev/null -w '%{http_code}' https://127.0.0.1:18444/_calls 2>/dev/null | grep -q '^2'; then
      echo "Mock FlashBlade server ready on port 18444 (PID: ${MOCK_FLASHBLADE_PID})"
      SERVER_READY_FB=1
      break
    fi
    sleep 1
  done
  if [ "${SERVER_READY_FB}" -eq 0 ]; then
    echo "ERROR: Mock FlashBlade server failed to become ready on port 18444"
    exit 1
  fi

  # Create storage test namespace and ConfigMap
  kubectl create namespace test-tenant-ns || true

  # Per-tenant Pure controller fixture: setup.yaml now creates a Deployment and
  # Service in osac-csi-backends and waits for the controller to become ready.
  kubectl create namespace osac-csi-backends || true
  kubectl -n osac-csi-backends create serviceaccount pure-vendor-sa || true

  # The driver's controller-runtime cache watches PersistentVolumes and other
  # cluster-scoped resources at startup. The csi-backends chart normally owns
  # this RBAC, but this fixture installs no chart, so mirror its ClusterRole
  # (osac-csi-driver/charts/csi-backends/templates/pure-controller.yaml) and the
  # namespace-scoped Secret role here. Without it the controller never starts.
  kubectl apply -f - <<'EOF'
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: osac-tests-pure-vendor
rules:
  - apiGroups: ["purestorage.com"]
    resources: ["purevolumes", "puresnapshots", "storagenodeinitiators"]
    verbs: ["get", "list", "watch", "create", "update", "patch", "delete"]
  - apiGroups: [""]
    resources: ["persistentvolumes"]
    verbs: ["get", "list", "watch", "create", "update", "patch", "delete"]
  - apiGroups: [""]
    resources: ["persistentvolumeclaims"]
    verbs: ["get", "list", "watch", "update"]
  - apiGroups: ["storage.k8s.io"]
    resources: ["storageclasses"]
    verbs: ["get", "list", "watch"]
  - apiGroups: ["storage.k8s.io"]
    resources: ["volumeattachments"]
    verbs: ["get", "list", "watch", "update", "patch"]
  - apiGroups: ["storage.k8s.io"]
    resources: ["volumeattachments/status"]
    verbs: ["patch"]
  - apiGroups: ["storage.k8s.io"]
    resources: ["csinodes"]
    verbs: ["get", "list", "watch"]
  - apiGroups: [""]
    resources: ["nodes"]
    verbs: ["get", "list", "watch"]
  - apiGroups: [""]
    resources: ["events"]
    verbs: ["list", "watch", "create", "update", "patch"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: osac-tests-pure-vendor
subjects:
  - kind: ServiceAccount
    name: pure-vendor-sa
    namespace: osac-csi-backends
roleRef:
  kind: ClusterRole
  name: osac-tests-pure-vendor
  apiGroup: rbac.authorization.k8s.io
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: osac-tests-pure-vendor-secrets
  namespace: osac-csi-backends
rules:
  - apiGroups: [""]
    resources: ["secrets"]
    verbs: ["get", "list", "watch"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: osac-tests-pure-vendor-secrets
  namespace: osac-csi-backends
subjects:
  - kind: ServiceAccount
    name: pure-vendor-sa
    namespace: osac-csi-backends
roleRef:
  kind: Role
  name: osac-tests-pure-vendor-secrets
  apiGroup: rbac.authorization.k8s.io
EOF

# Write storage-test environment values for run_tests.sh (Make runs each recipe line
# in a separate shell). Test credentials are generated per setup run so integration
# fixtures retain placeholder-password behavior without committing credential-shaped
# literals to task files.
OSAC_TEST_VAST_PASSWORD="$(openssl rand -hex 16)"
OSAC_TEST_TENANT_PASSWORD="$(openssl rand -hex 16)"
OSAC_TEST_NETAPP_RUNTIME_PASSWORD="$(openssl rand -hex 16)"
OSAC_TEST_OAUTH_CLIENT_ID="osac-test-$(openssl rand -hex 8)"
OSAC_TEST_OAUTH_CLIENT_SECRET="$(openssl rand -hex 16)"
OSAC_TEST_ENCRYPTION_PASSPHRASE="$(openssl rand -hex 16)"
OSAC_TEST_API_TOKEN="$(openssl rand -hex 24)"
cat > "${SCRIPT_DIR}/.storage_env" <<ENVEOF
export VAST_VIP_POOL_SUPERNET="10.0.0.0/24"
export VAST_VALIDATE_CERTS="false"
export OSAC_TEST_VAST_PASSWORD="${OSAC_TEST_VAST_PASSWORD}"
export OSAC_TEST_TENANT_PASSWORD="${OSAC_TEST_TENANT_PASSWORD}"
export OSAC_TEST_NETAPP_RUNTIME_PASSWORD="${OSAC_TEST_NETAPP_RUNTIME_PASSWORD}"
export OSAC_TEST_OAUTH_CLIENT_ID="${OSAC_TEST_OAUTH_CLIENT_ID}"
export OSAC_TEST_OAUTH_CLIENT_SECRET="${OSAC_TEST_OAUTH_CLIENT_SECRET}"
export OSAC_TEST_ENCRYPTION_PASSPHRASE="${OSAC_TEST_ENCRYPTION_PASSPHRASE}"
export OSAC_TEST_API_TOKEN="${OSAC_TEST_API_TOKEN}"
ENVEOF

  # Set up a local, TLS-trusted OCI registry hosting the csi-driver chart at two
  # test versions. This keeps role-level tests deterministic and independent of
  # the umbrella-owned csi-backends release.
  # Plain HTTP is not viable: the vendored kubernetes.core.helm module (pinned 5.2.0)
  # has no plain_http or insecure-skip-tls-verify parameter at all, and Helm's own OCI
  # client special-cases localhost/127.0.0.1 to force plain HTTP regardless of TLS config.
  # localtest.me resolves to 127.0.0.1 without /etc/hosts changes.
  echo "Setting up local TLS OCI registry for csi_driver_install tests..."

  CSI_DRIVER_TEST_REGISTRY_HOST="localtest.me"
  CSI_DRIVER_TEST_REGISTRY_PORT="5500"
  CSI_DRIVER_TEST_REGISTRY_REPO="oci://${CSI_DRIVER_TEST_REGISTRY_HOST}:${CSI_DRIVER_TEST_REGISTRY_PORT}/csi-driver-test"
  # Prefer the same container tool kind itself would use (KIND_EXPERIMENTAL_PROVIDER),
  # falling back to whichever of docker/podman is actually installed.
  if [ -n "${KIND_EXPERIMENTAL_PROVIDER:-}" ]; then
    CSI_DRIVER_TEST_CONTAINER_TOOL="${KIND_EXPERIMENTAL_PROVIDER}"
  elif command -v docker > /dev/null 2>&1; then
    CSI_DRIVER_TEST_CONTAINER_TOOL="docker"
  else
    CSI_DRIVER_TEST_CONTAINER_TOOL="podman"
  fi

  # This whole section is best-effort: it must never abort the rest of setup. The
  # playbook wiring tests do not need the registry because they stub the Helm install.
  # Only Debian/Ubuntu's system trust store is supported today, matching CI. If setup
  # is skipped, the role-level test uses the published osac-csi-driver/v0.0.1 chart.
  if [ -d /usr/local/share/ca-certificates ]; then
    echo "Generating a local CA and server certificate for ${CSI_DRIVER_TEST_REGISTRY_HOST}..."
    openssl req -x509 -newkey rsa:2048 -nodes -days 1 \
      -keyout "${SCRIPT_DIR}/certs/registry-ca.key" \
      -out "${SCRIPT_DIR}/certs/registry-ca.pem" \
      -subj "/CN=osac-test-registry-ca" 2>/dev/null

    openssl req -newkey rsa:2048 -nodes \
      -keyout "${SCRIPT_DIR}/certs/registry.key" \
      -out "${SCRIPT_DIR}/certs/registry.csr" \
      -subj "/CN=${CSI_DRIVER_TEST_REGISTRY_HOST}" 2>/dev/null

    echo "subjectAltName=DNS:${CSI_DRIVER_TEST_REGISTRY_HOST}" > "${SCRIPT_DIR}/certs/registry.ext"

    openssl x509 -req -in "${SCRIPT_DIR}/certs/registry.csr" \
      -CA "${SCRIPT_DIR}/certs/registry-ca.pem" -CAkey "${SCRIPT_DIR}/certs/registry-ca.key" \
      -CAcreateserial -out "${SCRIPT_DIR}/certs/registry.pem" \
      -days 1 -extfile "${SCRIPT_DIR}/certs/registry.ext" 2>/dev/null
    chmod 0600 "${SCRIPT_DIR}/certs"/*.key 2>/dev/null || true

    echo "Installing the local CA into the system trust store..."
    sudo cp "${SCRIPT_DIR}/certs/registry-ca.pem" /usr/local/share/ca-certificates/osac-test-registry-ca.crt
    sudo update-ca-certificates > /dev/null

    echo "Starting local OCI registry (TLS) on port ${CSI_DRIVER_TEST_REGISTRY_PORT}..."
    "${CSI_DRIVER_TEST_CONTAINER_TOOL}" rm -f osac-test-csi-registry > /dev/null 2>&1 || true
    "${CSI_DRIVER_TEST_CONTAINER_TOOL}" run -d --name osac-test-csi-registry \
      -p "127.0.0.1:${CSI_DRIVER_TEST_REGISTRY_PORT}:5000" \
      -v "${SCRIPT_DIR}/certs:/certs:ro" \
      -e REGISTRY_HTTP_TLS_CERTIFICATE=/certs/registry.pem \
      -e REGISTRY_HTTP_TLS_KEY=/certs/registry.key \
      ghcr.io/distribution/distribution:3 > /dev/null

    echo "Waiting for local OCI registry to be ready..."
    CSI_DRIVER_TEST_REGISTRY_READY="false"
    for i in $(seq 1 10); do
      if curl -sf "https://${CSI_DRIVER_TEST_REGISTRY_HOST}:${CSI_DRIVER_TEST_REGISTRY_PORT}/v2/" > /dev/null 2>&1; then
        echo "Local OCI registry ready on ${CSI_DRIVER_TEST_REGISTRY_HOST}:${CSI_DRIVER_TEST_REGISTRY_PORT}"
        CSI_DRIVER_TEST_REGISTRY_READY="true"
        break
      fi
      sleep 1
    done

    if [ "${CSI_DRIVER_TEST_REGISTRY_READY}" = "true" ]; then
      echo "Packaging and pushing the csi-driver chart at versions 0.1.0 and 0.1.1..."
      CSI_DRIVER_CHARTS_DIR="${REPO_ROOT}/osac-csi-driver/charts"
      CSI_DRIVER_CHART_PKG_DIR="${SCRIPT_DIR}/.csi_driver_chart_pkgs"
      rm -rf "${CSI_DRIVER_CHART_PKG_DIR}"
      mkdir -p "${CSI_DRIVER_CHART_PKG_DIR}"

      for version in 0.1.0 0.1.1; do
        helm package "${CSI_DRIVER_CHARTS_DIR}/csi-driver" --version "${version}" --app-version "${version}" \
          -d "${CSI_DRIVER_CHART_PKG_DIR}"
        helm push "${CSI_DRIVER_CHART_PKG_DIR}/csi-driver-${version}.tgz" "${CSI_DRIVER_TEST_REGISTRY_REPO}"
      done

      # Append to the same env file consumed by run_tests.sh (Make runs each recipe line in
      # a separate shell) so the csi_driver_install role-level test uses this deterministic
      # local chart instead of depending on GHCR network access.
      cat >> "${SCRIPT_DIR}/.storage_env" <<ENVEOF
export CSI_DRIVER_INSTALL_TEST_REGISTRY="${CSI_DRIVER_TEST_REGISTRY_REPO}"
ENVEOF
    else
      echo "WARNING: Local OCI registry was not ready after 10 attempts; skipping chart push and leaving CSI_DRIVER_INSTALL_TEST_REGISTRY unset."
    fi
  else
    echo "No supported CA trust store found (expected /usr/local/share/ca-certificates on Debian/Ubuntu, which is what CI runs on) -- skipping local OCI registry setup. csi_driver_install's role-level test will use the published GHCR chart if accessible; every other STORAGE_TESTS_ENABLED test is unaffected."
  fi
fi
echo "=== Test environment ready ==="
