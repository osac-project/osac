# Category D: Mirroring BMaaS Images

## WIP

## Aim

Mirror the BMaaS-specific `bare-metal-fulfillment-operator` image. When the
selected BMaaS backend uses the Bare Metal Operator (`bmf.metal3.enabled` or
`bmf.netbox.enabled`), also verify that the Metal3 and Ironic images from the
hub OCP release payload are present. BMaaS does not use the assisted installer
or its MCE images; those belong to CaaS cluster installation.

> **Relationship to the main guide**: this document covers the BMaaS-specific
> image inventory that extends the base `ImageSetConfiguration` from
> [README.md](README.md). The `bare-metal-fulfillment-operator` core image is
> covered in [mirroring-core-components.md](mirroring-core-components.md).
> The Bare Metal Operator and Ironic ship with the hub OCP cluster when the
> selected backend uses them; OSAC does not install them.

## Prerequisites

| Check | Command / evidence |
| ----- | ------------------ |
| Conditional Category B inventory included for BMaaS | Shared ISC `mirror.additionalImages` includes the selected `ghcr.io/osac-project/bare-metal-fulfillment-operator` image |
| BMaaS enabled in OSAC Helm values | `global.services.bmaas.enabled: true` in values file |
| BMaaS backend selected | `bmf.metal3.enabled`, `bmf.netbox.enabled`, or `bmf.bcm.enabled` is set in the values file; the Metal3/Ironic checks apply only to the Metal3 or NetBox backends |
| Hub OCP release payload mirrored | Required when `bmf.metal3.enabled` or `bmf.netbox.enabled` is true; the platform release mirror includes the Metal3 and Ironic images |
| `yq` v4 and `jq` on the administration host | `yq --version` (Mike Farah yq v4) and `jq --version` |

<!-- HOLD — awaiting BMaaS Doc 2 qualification; proposed target prereqs.md §BMaaS network diagnostics. See docs/guides/installation/disconnected/prereqs.md -->

The mirroring handoff retains the selected mirror authority, CA and
read-access binding plus approved mirror reachability observations.
BMaaS provisioning-network qualification is separate and remains on hold.

## Resources Required

| Resource | Minimum |
| -------- | ------- |
| Additional disk (mirror registry) | No separate BMaaS image set; the `bare-metal-fulfillment-operator` image is counted in Category B |

<!-- HOLD — awaiting BMaaS Doc 2 qualification; proposed target prereqs.md §BMaaS provisioning network. See docs/guides/installation/disconnected/prereqs.md -->

## ImageSetConfiguration Section

No BMaaS-specific `additionalImages` entry is required beyond the
`bare-metal-fulfillment-operator` image already listed in Category B. The
Metal3 agent and Ironic images are part of the hub OCP release payload and are
mirrored when the platform release is mirrored.

### Image Reference

| Image | Registry | Purpose |
| ----- | -------- | ------- |
| `ghcr.io/osac-project/bare-metal-fulfillment-operator` | ghcr.io | BMaaS fulfillment operator (Category B) |

Do not add assisted-installer or assisted-image-service images for BMaaS.
Those images are used by MCE for CaaS cluster installation, not by bare-metal
provisioning.

## Execution Steps

### Step 1 — Confirm the hub release payload is mirrored

When the selected backend uses the Bare Metal Operator (`bmf.metal3.enabled`
or `bmf.netbox.enabled`) and the shared ISC selects platform release mirroring
through `mirror.platform.channels`, the Metal3 and Ironic images are mirrored
with the hub OCP release payload only when the selected channel range includes
the running hub release version and the selected architecture matches the hub.
Select the hub's release channel and architecture; a range for another
release or architecture mirrors a different payload and leaves the required
images absent. No separate BMaaS mirror run is required for a matching
selection. If the hub release is mirrored by another mechanism, confirm that
its payload includes those images before handoff. A BCM-only backend does not
require the Metal3 or Ironic images.

### Step 2 — Apply IDMS/ITMS (disconnected cluster)

Use Category A's canonical
[Step 2](mirroring-operators.md#step-2--apply-generated-cluster-resources-disconnected-cluster),
which runs Steps 2a–2d in order, not a direct apply of raw IDMS/ITMS files.
Every entry in every generated document of both
kinds must use `NeverContactSource` before apply or handoff, including an
explicit `AllowContactingSource` replacement. Complete validation of both
kinds before either is applied. An absent ITMS is legitimate only when the
selected inventory needs no tag-based mappings; malformed or empty entry
arrays in an existing document are not an optional-file skip. No
BMaaS-specific mirror rules are required beyond the shared rules; the
`bare-metal-fulfillment-operator` image is covered by the Category B
inventory.

### Step 3 — Verify the BMF image and Metal3 CRDs

Verify the `bare-metal-fulfillment-operator` image at its direct mirror
reference using the approved administration-host mirror-read client context,
and require its live-rule coverage and `NeverContactSource` using the
[live-rule acceptance check](README.md#live-core-image-mirror-rules).

When the selected backend uses the Bare Metal Operator (`bmf.metal3.enabled`
or `bmf.netbox.enabled`), also confirm that the hub release payload's Metal3
and Ironic images are present in the mirror. Run this check only when no
cluster update is in progress: during an update, the CVO can move Metal3 and
Ironic to target-release images by runlevel before the rollout completes. If
an update is in progress, finish it or verify both the running and target
release payload references before handoff.

If the hub release was mirrored by another mechanism, set `RELEASE_IDMS_FILE`
to the applicable release IDMS. If the release image itself is not present in
the running cluster history, also set `HUB_RELEASE_MIRROR_PULLSPEC` to its
direct mirror pullspec. The check uses Mike Farah `yq` v4 and `jq`.

```bash
set -euo pipefail

progressing=$(oc get clusterversion version \
  -o jsonpath='{.status.conditions[?(@.type=="Progressing")].status}')
[ "$progressing" = "False" ] || {
  echo "ERROR: a cluster update is in progress; finish it before this check" >&2
  exit 1
}

if [ -n "${HUB_RELEASE_MIRROR_PULLSPEC:-}" ]; then
  hub_release=$HUB_RELEASE_MIRROR_PULLSPEC
else
  hub_release=$(oc get clusterversion version -o json |
    jq -er '[.status.history[] | select(.state == "Completed")][0].image') || {
    echo "ERROR: no completed hub release found" >&2
    exit 1
  }
fi

release_idms_file=${RELEASE_IDMS_FILE:-}
if [ -n "$release_idms_file" ]; then
  idms_file=$release_idms_file
else
  idms_file=$(find oc-mirror-workspace/working-dir/cluster-resources \
    -name 'idms-*.yaml' -print -quit)
fi
test -s "$idms_file" || {
  echo "ERROR: release IDMS file not found; set RELEASE_IDMS_FILE" >&2
  exit 1
}

release_images=$(oc adm release info --idms-file "$idms_file" "$hub_release" --pullspecs |
  awk 'NF >= 2 && $1 ~ /ironic|metal3|baremetal/ && $2 !~ /^(SPEC|From:)$/ { print $1, $2 }') || {
  echo "ERROR: could not list hub release images" >&2
  exit 1
}
[ -n "$release_images" ] || {
  echo "ERROR: no Metal3/Ironic references found in the hub release" >&2
  exit 1
}

mirror_pullspec() {
  local pullspec=$1 source digest
  [[ "$pullspec" == *@* ]] || return 1
  source=${pullspec%@*}
  digest=${pullspec##*@}
  yq -o=json '.' "$idms_file" | jq -ers --arg source "$source" --arg digest "$digest" '
    [ .[] | .spec.imageDigestMirrors[] ] as $entries
    | [ $entries[]
        | . as $entry
        | select($source == $entry.source or ($source | startswith($entry.source + "/")))
        | {len: ($entry.source | length), entry: $entry} ]
    | sort_by(-.len) as $matches
    | if ($matches | length) == 0 then
        [ $entries[].mirrors[] ] as $all_mirrors
        | if any($all_mirrors[]; . as $m | ($source == $m or ($source | startswith($m + "/"))))
          then $source + "@" + $digest
          else empty
          end
      else
        $matches[0].entry as $best
        | if any($best.mirrors[]; . as $m | ($source == $m or ($source | startswith($m + "/"))))
          then $source + "@" + $digest
          else $best.mirrors[0] + ($source[($best.source | length):]) + "@" + $digest
          end
      end
  '
}

while read -r name pullspec; do
  [ -n "$pullspec" ] || continue
  mirror_ref=$(mirror_pullspec "$pullspec") || {
    echo "ERROR: no mirror mapping for $name ($pullspec)" >&2
    exit 1
  }
  oc image info --show-multiarch "$mirror_ref" >/dev/null || {
    echo "ERROR: missing mirrored image $name ($mirror_ref)" >&2
    exit 1
  }
done <<< "$release_images"
```

The check selects the most-specific matching IDMS source rule first. If the
component is already under that rule's mirror destination it probes it
directly; otherwise it maps the upstream reference through that rule. Either
way it probes the direct mirror pullspec, so an upstream-reachable
administration host cannot mask a missing mirror image. A missing image means
the platform channel or architecture selection did not cover the hub release,
or the external release mapping is incomplete; correct the selection or
mapping and re-mirror before handoff.

When `bmf.metal3.enabled` or `bmf.netbox.enabled` is true, the BMaaS install
preflight requires the `baremetalhosts.metal3.io` CRD and a `Provisioning`
resource with `spec.watchAllNamespaces: true`. OSAC does not install the Bare
Metal Operator.

<!-- HOLD — awaiting BMaaS Doc 2 qualification; proposed target prereqs.md §BMaaS mirrored-agent diagnostics. See docs/guides/installation/disconnected/prereqs.md -->

### BMaaS inventory scope

> **Scope note**: Doc 1 retains only BMaaS mirror inventory and
> mirroring-artifact verification. BMaaS runtime procedures are removed;
> any Doc 2 installation coverage awaits separate qualification.
> The `bare-metal-fulfillment-operator` image pin is conditional on BMaaS
> selection (`global.services.bmaas.enabled: true`). Metal3 and Ironic images
> are owned by the hub OCP release when the selected backend uses them, not by
> OSAC.

<!-- HOLD — awaiting BMaaS Doc 2 qualification; proposed target operators.md §BMaaS AgentServiceConfig. See docs/guides/installation/disconnected/operators.md -->

<!-- HOLD — awaiting BMaaS Doc 2 qualification; proposed target operators.md §BMaaS BMC Secret and BareMetalHost setup. See docs/guides/installation/disconnected/operators.md -->

## Mirroring artifact checks

After the shared mirror run and Category A apply gate, verify the selected
`bare-metal-fulfillment-operator` image is present at its direct mirror
reference using the approved administration-host mirror-read client context.
Before handoff, require its live, reference-kind-specific mirror coverage and
`NeverContactSource` using the
[live-rule acceptance check](README.md#live-core-image-mirror-rules).
This operator is a Category B `additionalImages` entry, not an OLM package.

<!-- HOLD — awaiting BMaaS Doc 2 qualification; proposed target operators.md §BMaaS operator and operand diagnostics. See docs/guides/installation/disconnected/operators.md -->

<!-- HOLD — awaiting BMaaS Doc 2 qualification; proposed target operators.md §BMaaS host and AgentServiceConfig diagnostics. See docs/guides/installation/disconnected/operators.md -->

<!-- HOLD — awaiting BMaaS Doc 2 qualification; proposed target installation.md §BMaaS post-install diagnostics. See docs/guides/installation/disconnected/installation.md -->

<!-- HOLD — awaiting BMaaS Doc 2 qualification; proposed target operators.md §BMaaS runtime troubleshooting. See docs/guides/installation/disconnected/operators.md -->
<!-- HOLD — awaiting BMaaS Doc 2 qualification; proposed target installation.md §BMaaS post-install troubleshooting. See docs/guides/installation/disconnected/installation.md -->

## Known Gaps / Limitations

1. **Metal3/Ironic images come from the hub release when selected** — They are
   required only for the Metal3 or NetBox backends, not for a BCM-only
   deployment. Ensure the hub OCP release payload was mirrored when one of
   those backends is selected; otherwise BMaaS provisioning cannot pull the
   Ironic images.

2. **BMaaS WIP** — Runtime qualification and full installation procedures
   remain deferred to Doc 2.
