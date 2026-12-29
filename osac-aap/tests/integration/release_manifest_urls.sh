#!/bin/bash
# Read by setup_test_env.sh and the prepare-aap-manifests action.
# shellcheck disable=SC2034

KUBEVIRT_OPERATOR_URL=https://github.com/kubevirt/kubevirt/releases/download/v1.1.0/kubevirt-operator.yaml
KUBEVIRT_CR_URL=https://github.com/kubevirt/kubevirt/releases/download/v1.1.0/kubevirt-cr.yaml
CDI_OPERATOR_URL=https://github.com/kubevirt/containerized-data-importer/releases/download/v1.58.0/cdi-operator.yaml
CDI_CR_URL=https://github.com/kubevirt/containerized-data-importer/releases/download/v1.58.0/cdi-cr.yaml
OLM_CRDS_URL=https://github.com/operator-framework/operator-lifecycle-manager/releases/download/v0.25.0/crds.yaml
# main on 2026-12-16; serves the hco.kubevirt.io/v1 API the tests use.
HCO_CRD_URL=https://raw.githubusercontent.com/kubevirt/hyperconverged-cluster-operator/16f250b8c96855c207cd92ed0ad9473378b118c6/deploy/crds/hco00.crd.yaml
SNAPSHOT_CRD_BASE_URL=https://raw.githubusercontent.com/kubernetes-csi/external-snapshotter/v8.5.0/client/config/crd
VOLUMESNAPSHOTCLASS_CRD_URL=${SNAPSHOT_CRD_BASE_URL}/snapshot.storage.k8s.io_volumesnapshotclasses.yaml
VOLUMESNAPSHOT_CRD_URL=${SNAPSHOT_CRD_BASE_URL}/snapshot.storage.k8s.io_volumesnapshots.yaml
VOLUMESNAPSHOTCONTENT_CRD_URL=${SNAPSHOT_CRD_BASE_URL}/snapshot.storage.k8s.io_volumesnapshotcontents.yaml

# CI caches these by file name, so the names must be unique.
# shellcheck disable=SC2034  # used by .github/actions/prepare-aap-manifests
RELEASE_MANIFEST_URLS=(
  "$KUBEVIRT_OPERATOR_URL"
  "$KUBEVIRT_CR_URL"
  "$CDI_OPERATOR_URL"
  "$CDI_CR_URL"
  "$OLM_CRDS_URL"
  "$HCO_CRD_URL"
  "$VOLUMESNAPSHOTCLASS_CRD_URL"
  "$VOLUMESNAPSHOT_CRD_URL"
  "$VOLUMESNAPSHOTCONTENT_CRD_URL"
)

# Usage: download_release_manifest URL FILE
download_release_manifest() {
  if ! curl --fail --location --silent --show-error --remove-on-error \
    --connect-timeout 10 --max-time 60 \
    --retry 10 --retry-max-time 180 --retry-all-errors \
    --output "$2" "$1" || [ ! -s "$2" ]; then
    echo "ERROR: failed to download $1" >&2
    return 1
  fi
}
