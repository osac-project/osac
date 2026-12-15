#!/usr/bin/env bash
# Fail before infrastructure install when the stable LVMS disk ID is missing
# or resolves to the OS disk (OSAC-8349).
#
# Expected ID comes from cluster-tool's DISK_SERIAL_LVMS ("osac-lvms-data") on
# virtio-scsi SNO clones: /dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_osac-lvms-data
set -euo pipefail

EXPECTED_ID="${LVMS_DISK_BY_ID:-/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_osac-lvms-data}"
OS_SERIAL="${LVMS_OS_DISK_SERIAL:-osac-root}"

if ! command -v oc >/dev/null; then
  echo "ERROR: oc is required to verify the LVMS disk ID" >&2
  exit 1
fi

NODE="$(oc get nodes -o jsonpath='{.items[0].metadata.name}')"
if [[ -z "${NODE}" ]]; then
  echo "ERROR: no OpenShift node found to verify the LVMS disk ID" >&2
  exit 1
fi

echo "Verifying LVMS disk ID ${EXPECTED_ID} on node ${NODE}..."

# Run inside the node so we see the guest's real /dev tree.
oc debug "node/${NODE}" --quiet -- \
  chroot /host env EXPECTED_ID="${EXPECTED_ID}" OS_SERIAL="${OS_SERIAL}" \
  bash -c '
set -euo pipefail

echo "=== guest block devices ==="
lsblk -o NAME,SIZE,TYPE,MOUNTPOINT,SERIAL,MODEL || true
echo "=== /dev/disk/by-id ==="
ls -l /dev/disk/by-id/ || true

if [[ ! -e "${EXPECTED_ID}" ]]; then
  echo "ERROR: expected LVMS disk ID missing: ${EXPECTED_ID}" >&2
  echo "Install cannot continue: refusing to fall back to another disk." >&2
  exit 1
fi

resolved="$(readlink -f "${EXPECTED_ID}")"
echo "Resolved ${EXPECTED_ID} -> ${resolved}"

root_source="$(findmnt -n -o SOURCE / || true)"
if [[ -z "${root_source}" ]]; then
  echo "ERROR: could not determine the root filesystem device" >&2
  exit 1
fi
root_pk="$(lsblk -no PKNAME "${root_source}" 2>/dev/null | head -1 || true)"
if [[ -z "${root_pk}" ]]; then
  root_disk="${root_source}"
else
  root_disk="/dev/${root_pk}"
fi
root_real="$(readlink -f "${root_disk}")"
echo "Root filesystem ${root_source} is on ${root_real}"

if [[ "${resolved}" == "${root_real}" ]]; then
  echo "ERROR: LVMS disk ID ${EXPECTED_ID} resolves to the OS disk (${root_real})" >&2
  exit 1
fi

serial="$(lsblk -no SERIAL "${resolved}" 2>/dev/null | head -1 | tr -d "[:space:]" || true)"
if [[ -n "${serial}" && "${serial}" == "${OS_SERIAL}" ]]; then
  echo "ERROR: LVMS disk ID ${EXPECTED_ID} has OS serial ${OS_SERIAL}" >&2
  exit 1
fi

echo "LVMS disk ID OK: ${EXPECTED_ID} -> ${resolved} (not OS disk ${root_real})"
'
