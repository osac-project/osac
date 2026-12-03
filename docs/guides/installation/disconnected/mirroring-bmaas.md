# Category D: Mirroring BMaaS Images

## WIP

## Aim

Mirror the BMaaS-specific `bare-metal-fulfillment-operator` image and verify
that the Metal3 and Ironic images required by BMaaS are present from the hub
OCP release payload. BMaaS does not use the assisted installer or its MCE
images; those belong to CaaS cluster installation.

> **Relationship to the main guide**: this document covers the BMaaS-specific
> image inventory that extends the base `ImageSetConfiguration` from
> [README.md](README.md). The `bare-metal-fulfillment-operator` core image is
> covered in [mirroring-core-components.md](mirroring-core-components.md).
> The Bare Metal Operator and Ironic ship with the hub OCP cluster; OSAC does
> not install them.

## Prerequisites

| Check | Command / evidence |
| ----- | ------------------ |
| Conditional Category B inventory included for BMaaS | Shared ISC `mirror.additionalImages` includes the selected `ghcr.io/osac-project/bare-metal-fulfillment-operator` image |
| BMaaS enabled in OSAC Helm values | `global.services.bmaas.enabled: true` in values file |
| Hub OCP release payload mirrored | The platform release mirror includes the Metal3 and Ironic images used by the Bare Metal Operator |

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

When the shared ISC selects platform release mirroring through
`mirror.platform.channels`, the Metal3 and Ironic images are mirrored with the
hub OCP release payload only when the selected channel range includes the
running hub release version and the selected architecture matches the hub.
Select the hub's release channel and architecture; a range for another
release or architecture mirrors a different payload and leaves the required
images absent. No separate BMaaS mirror run is required for a matching
selection. If the hub release is mirrored by another mechanism, confirm that
its payload includes those images before handoff.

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

Also confirm that the hub release payload's Metal3 and Ironic image references
are present in the mirror. Run this check only when no cluster update is in
progress: during an update, the CVO can move Metal3 and Ironic to target-release
images by runlevel before the rollout completes. If an update is in progress,
finish it or verify both the running and target release payload references
before handoff.

```bash
progressing=$(oc get clusterversion version \
  -o jsonpath='{.status.conditions[?(@.type=="Progressing")].status}')
[ "$progressing" = "False" ] || {
  echo "ERROR: a cluster update is in progress; finish it before this check" >&2
  exit 1
}
hub_release=$(oc get clusterversion version -o json |
  jq -er '[.status.history[] | select(.state == "Completed")][0].image') || {
  echo "ERROR: no completed hub release found" >&2
  exit 1
}
idms_file=$(find oc-mirror-workspace/working-dir/cluster-resources \
  -name 'idms-*.yaml' -print -quit)
test -n "$idms_file" || {
  echo "ERROR: generated IDMS file not found" >&2
  exit 1
}
oc adm release info --idms-file "$idms_file" "$hub_release" --pullspecs |
  grep -Ei 'ironic|metal3|baremetal'
```

A missing reference means the platform channel or architecture selection did
not cover the hub release; correct the selection and re-mirror before handoff.

The BMaaS install preflight requires the `baremetalhosts.metal3.io` CRD and a
`Provisioning` resource with `spec.watchAllNamespaces: true`. OSAC does not
install the Bare Metal Operator.

<!-- HOLD — awaiting BMaaS Doc 2 qualification; proposed target prereqs.md §BMaaS mirrored-agent diagnostics. See docs/guides/installation/disconnected/prereqs.md -->

### BMaaS inventory scope

> **Scope note**: Doc 1 retains only BMaaS mirror inventory and
> mirroring-artifact verification. BMaaS runtime procedures are removed;
> any Doc 2 installation coverage awaits separate qualification.
> The `bare-metal-fulfillment-operator` image pin is conditional on BMaaS
> selection (`global.services.bmaas.enabled: true`). Metal3 and Ironic images
> are owned by the hub OCP release, not by OSAC.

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

1. **Metal3/Ironic images come from the hub release** — They are not part of
   the OSAC `additionalImages` inventory. Ensure the hub OCP release payload
   was mirrored; otherwise BMaaS provisioning cannot pull the Ironic images.

2. **BMaaS WIP** — Runtime qualification and full installation procedures
   remain deferred to Doc 2.
