# Disconnected Mirroring Documentation

Guides for mirroring OSAC images and dependencies into a
disconnected (air-gapped) mirror registry.

> **Baseline**: This guide targets OSAC v0.6.0 on OpenShift Container
> Platform 4.22.

> **Network model**: "Disconnected" here means no public internet access. It
> does not require a physically isolated network: the cluster may reach an
> internal mirror registry, DNS, NTP, and other intranet services, including
> over a company VPN. IDMS/ITMS remains the primary OpenShift mirror
> mechanism; `global.imageRegistry` is optional.

OSAC disconnected installation requires mirroring container images from
multiple upstream registries into a local mirror registry. All mirroring uses
**`oc-mirror` v2** with an `ImageSetConfiguration` that defines operators (via
catalog mirroring) and additional images (via the `additionalImages` section).

This guide covers mirroring only. It ends after the mirror registry is
populated, the generated cluster resources are applied, and the handoff checks
pass. Operator and OSAC installation are covered by the separate disconnected
installation guide.

## Mirroring guides

The guides contribute inventory to one authoritative `imageset-config.yaml`;
they do not define independent mirror runs. Use the same ISC and `oc-mirror`
workspace for the dry run, full mirror, and incremental updates.

| Guide | What it covers |
| ----- | -------------- |
| [Mirroring OLM operators](mirroring-operators.md) | Core and VMaaS operator packages, catalog mirroring, and the generated mirror resources |
| [Mirroring core components](mirroring-core-components.md) | The single consolidated `additionalImages` inventory for OSAC dependencies and core services, plus metering |
| [Mirroring VMaaS images](mirroring-vmaas.md) | Deployment-specific VM containerdisk images |
| [Mirroring BMaaS images](mirroring-bmaas.md) | The BMaaS fulfillment operator image and the hub release's Metal3/Ironic images |
| [Mirroring AAP images](mirroring-aap.md) | AAP operator-related images, the OSAC AAP image, and custom execution environments |
| [Mirroring CaaS images](mirroring-caas.md) | CaaS boundary and out-of-scope note |

Operator package selection:

- **Core** (always): `openshift-cert-manager-operator`,
  `ansible-automation-platform-operator`, and `amq-streams`.
- **VMaaS** (when `global.services.vmaas.enabled: true`):
  `kubevirt-hyperconverged`, `lvms-operator`, and `metallb-operator`.
- **BMaaS** adds no OLM operator package. Every BMaaS inventory backend
  (Metal3, NetBox, or BCM) uses Metal3 management, and the hub OCP release
  payload provides the Metal3 and Ironic images.

Core component images are listed in
[Mirroring core components](mirroring-core-components.md). Do not create a
separate ISC or workspace for a service-specific guide; add its images to the
single selected inventory and run the canonical mirror commands once.

## Disconnected installation guides

After the mirror handoff, continue with the installation sequence:

| Guide | What it covers |
| ----- | -------------- |
| [Prerequisites](prereqs.md) | Release chart and values, mirror handoff consumption, IDMS/ITMS coverage, trust and provider inputs |
| [AAP Git source](aap-git-source.md) | Internal Git publication and the exact commit pin |
| [Operators and shared infrastructure](operators.md) | OLM operators, CA/trust, external services, AAP |
| [Install OSAC](installation.md) | Helm install and acceptance |

## How mirroring works

1. Compose one `ImageSetConfiguration` from the operator packages and the
   `additionalImages` entries for the selected services.
2. Run `oc-mirror --v2 --dry-run` on the connected bastion and inspect the
   output for truncated package graphs.
3. Run the full mirror with the same workspace lineage.
4. Apply the generated IDMS/ITMS and catalog resources on the disconnected
   cluster, then wait for the MachineConfigPools to converge.
5. Complete the [mirror handoff checklist](#mirror-handoff-checklist) before
   installation.

The generated mirror resources must set `mirrorSourcePolicy:
NeverContactSource` on every IDMS and ITMS entry before they are applied or
handed off. The check in
[Mirroring OLM operators](mirroring-operators.md#2d-apply-generated-artifacts)
performs the joint IDMS/ITMS policy gate.

## Key principles

1. **One authoritative ISC and workspace lineage.** All images are mirrored
   through a single `ImageSetConfiguration`; the guides contribute entries
   to it and link back to the canonical execution block.
2. **IDMS/ITMS at the node level.** OpenShift resolves mirrored images through
   `ImageDigestMirrorSet` (digests) and `ImageTagMirrorSet` (tags). The
   guides verify policy coverage, mirror content, and the actual consumer
   path where it differs.
3. **One CatalogSource name.** All operator Subscriptions use
   `source: redhat-operators`; the mirrored CatalogSource must be named
   `redhat-operators` in `openshift-marketplace`.
4. **OCI Helm charts are delivered separately.** `oc-mirror` v2 cannot pull
   OCI-format charts from a registry or pass Helm values. On an
   internet-connected workstation, pull the chart archive with
   `helm pull oci://ghcr.io/osac-project/charts/osac --version 0.6.0` and
   deliver it to the disconnected site. If the final 0.6.0 chart is not
   published, use the approved pre-release version and record the exact tag.
5. **No implicit image fallback.** Do not rely on a public registry when a
   mirror is expected; verify the direct mirror reference before handoff.
6. **Optional Helm registry override (0.6.0 charts).** OpenShift disconnected
   installations use IDMS/ITMS. For standalone or non-OpenShift installations,
   the 0.6.0 OSAC Helm charts accept `global.imageRegistry`; it is empty by
   default and, when set, replaces the registry host while preserving the
   repository path, tag, and digest. Earlier charts require setting each image
   repository explicitly.

## Quick reference

| What to mirror | How | Guide |
| -------------- | --- | ----- |
| OLM operator catalogs | `operators` section in the ISC | [OLM operators](mirroring-operators.md) |
| Dependency and core images | `additionalImages` in the ISC | [Core components](mirroring-core-components.md) |
| Metering service and optional M360 adapter | `additionalImages` in the ISC | [Core components](mirroring-core-components.md) |
| VM containerdisks | `additionalImages` in the ISC | [VMaaS images](mirroring-vmaas.md) |
| BMF image and hub release Metal3/Ironic | `additionalImages` plus the platform release payload | [BMaaS images](mirroring-bmaas.md) |
| AAP-related and execution-environment images | AAP catalog and `additionalImages` | [AAP images](mirroring-aap.md) |
| OCI Helm charts | Connected workstation, not `oc-mirror` | [Core components](mirroring-core-components.md) |

## Mirror handoff checklist

Complete this checklist before installation. A failed check stops the handoff
and returns the issue to the responsible mirror, access, or trust owner.

- [ ] All selected operator package manifests are visible.
- [ ] Every generated IDMS and ITMS entry has
      `mirrorSourcePolicy: NeverContactSource` before apply and handoff.
- [ ] The joint IDMS/ITMS policy gate in
      [Mirroring OLM operators](mirroring-operators.md#2d-apply-generated-artifacts)
      passes for both kinds before either is applied.
- [ ] For each selected Core image, the applied live rule of the applicable
      kind (ITMS for tags, IDMS for digests) has a most-specific matching
      source, nonempty mirrors, and `NeverContactSource`.
- [ ] If VMaaS is selected, the selected upstream containerdisk repositories
      and exact tags are retained and their most-specific source coverage
      passes. CDI import acceptance remains separate.
- [ ] If BMaaS is selected, the BMF image is present at its direct mirror
      reference and its live-rule check passes. The hub release payload
      includes the Metal3 and Ironic images for every BMaaS inventory backend.
- [ ] Representative selected-image pulls from the populated mirror succeed
      using read-only mirror credentials and direct mirror references.
- [ ] The ISC and workspace metadata are archived for incremental updates.

### Live image mirror rules

Run this read-only **Bash** check after applying the generated mirror resources
and before handoff, using **Mike Farah yq v4** and **jq**. Use the exact ISC
from the mirror run. It checks every selected `mirror.additionalImages`
reference, including Core and optional images, against live rules of its own
kind only. Registry, namespace, and repository sources match at path
boundaries; wildcard registry sources match subdomains. Select the
most-specific source before checking mirrors and policy, so an unsafe child
cannot be hidden by a safe parent. All equally specific matching entries must
pass. Empty inventories, missing coverage, and failed reads stop the check.
This verifies policy coverage, not mirror content, node convergence, or pull
success.

```bash
set -euo pipefail
rule_work=$(mktemp -d)
trap 'rm -rf "$rule_work"' EXIT
yq -o=json '.' imageset-config.yaml | jq -e '
  .mirror.additionalImages |
  if type == "array" and length > 0 and
     all(.[]; .name | type == "string" and length > 0)
  then . else error("selected additionalImages inventory is required") end
' > "$rule_work/images.json"
oc get imagetagmirrorset -o json > "$rule_work/tags.json"
oc get imagedigestmirrorset -o json > "$rule_work/digests.json"

jq -er '.[].name' "$rule_work/images.json" > "$rule_work/references"
while IFS= read -r image_ref; do
  if [[ "$image_ref" == *@* ]]; then
    source_repo=${image_ref%@*}
    if [[ "${source_repo##*/}" == *:* ]]; then
      source_repo=${source_repo%:*}
    fi
    rule_kind=imageDigestMirrors
    rule_file="$rule_work/digests.json"
  else
    [[ "${image_ref##*/}" == *:* ]] || {
      echo "ERROR: explicit tag or digest required: $image_ref" >&2
      exit 1
    }
    source_repo=${image_ref%:*}
    rule_kind=imageTagMirrors
    rule_file="$rule_work/tags.json"
  fi
  jq -e --arg repository "$source_repo" --arg kind "$rule_kind" '
    def matches_source($source):
      if ($source | startswith("*.")) then
        ($repository | split("/")[0] | endswith($source[1:]))
      else $repository == $source or
        ($repository | startswith($source + "/")) end;
    [.items[].spec[$kind][]? |
      select(.source | type == "string" and length > 0) |
      select(matches_source(.source))] |
    if length == 0 then false
    else (map(.source | ltrimstr("*") | length) | max) as $specificity |
      [.[] | select((.source | ltrimstr("*") | length) == $specificity)] |
      all(.[];
        (.mirrors | type == "array" and length > 0) and
        all(.mirrors[]; type == "string" and length > 0) and
        .mirrorSourcePolicy == "NeverContactSource")
    end
  ' "$rule_file" >/dev/null || {
    echo "ERROR: live $rule_kind coverage/policy failed: $image_ref" >&2
    exit 1
  }
  printf 'OK: %s live mirror policy\n' "$image_ref"
done < "$rule_work/references"
```
