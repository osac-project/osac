# Category E: Mirroring AAP (Ansible Automation Platform) Images

- [Category E: Mirroring AAP (Ansible Automation Platform) Images](#category-e-mirroring-aap-ansible-automation-platform-images)
  - [Aim](#aim)
  - [Prerequisites](#prerequisites)
  - [Resources Required](#resources-required)
  - [ImageSetConfiguration Section](#imagesetconfiguration-section)
    - [Operator-managed images (NOT controlled by Helm)](#operator-managed-images-not-controlled-by-helm)
    - [Image Reference](#image-reference)
    - [OSAC AAP integration image](#osac-aap-integration-image)
    - [Execution environment images for playbooks](#execution-environment-images-for-playbooks)
  - [Execution Steps](#execution-steps)
    - [Step 2 — Verify IDMS includes AAP image references](#step-2--verify-idms-includes-aap-image-references)
    - [Step 3 — Verify mirror inventory *(Doc 1 scope ends here)*](#step-3--verify-mirror-inventory-doc-1-scope-ends-here)
  - [Known Gaps / Limitations](#known-gaps--limitations)

## Aim

Mirror Ansible Automation Platform controller and hub images, along with
their dependent Redis and PostgreSQL images, into a disconnected mirror
registry.

> **Relationship to the main guide**: this document covers AAP-specific
> mirroring details that extend the base `ImageSetConfiguration` from
> [README.md](README.md).  The AAP operator itself
> (`ansible-automation-platform-operator`) is mirrored as part of
> [mirroring-operators.md](mirroring-operators.md).  The `osac-aap` core
> image is mirrored as part of
> [mirroring-core-components.md](mirroring-core-components.md).

## Prerequisites

| Check | Command / evidence |
| ----- | ------------------ |
| Category B execution-environment inventory selected | Shared ISC `mirror.additionalImages` includes `ghcr.io/osac-project/osac-aap:0.4.0-rc.5` |
| Approved mirror authority, CA and read-access binding selected | Retain the approved inputs before mirroring; node transport is checked only after the full mirror at Category A Step 2c |

## Resources Required

| Resource | Minimum |
| -------- | ------- |
| Additional disk (mirror registry) | ~3 GiB for AAP operand images |
| Execution environment image(s) | Custom EE images used by OSAC playbooks, default: `ghcr.io/osac-project/osac-aap:0.4.0-rc.5` |

## ImageSetConfiguration Section

The AAP operator itself is mirrored in Phase 1A (see
[mirroring-operators.md](mirroring-operators.md)).
The selected AAP Operator bundle declares related image references; the catalog
is not proof that those images exist at the approved destination. The OSAC
subchart configures the `AnsibleAutomationPlatform` operand, bootstrap and OSAC
execution environment, but does not supply the vendor bundle or verify its images.

### Operator-managed images (NOT controlled by Helm)

The following images are managed by the AAP operator internally via
environment variables on the operator deployment.  They are **not**
configurable through OSAC Helm values:

| Image | Purpose | Operator image-selection metadata |
| ----- | ------- | --------------------------------- |
| Redis | Session cache and task queue for AAP controller | AAP operator env var `RELATED_IMAGE_REDIS` |
| PostgreSQL | Database for AAP controller and hub | AAP operator env var `RELATED_IMAGE_POSTGRES` |
| AAP Controller (awx-ee) | Default execution environment | `RELATED_IMAGE_EE` AAP operator env var |
| AAP Hub (galaxy-ng) | Automation content hub | AAP operator env var `RELATED_IMAGE_HUB` |

Selected OSAC execution-environment image to mirror: `ghcr.io/osac-project/osac-aap:0.4.0-rc.5`.

<!-- Moved to installation.md §5. Helm chart configuration parameters. See docs/guides/installation/disconnected/installation.md -->

Before the mirror run, record the source catalog index digest, package/channel,
selected CSV and bundle digest. Category A filters the source catalog to the
selected packages, so `oc-mirror` rebuilds the index and the mirrored digest
differs from the source digest. After the mirror run, review the rebuilt catalog
and record its index digest as the approved handoff value; retain the source
digest separately as source evidence. Review the selected bundle’s `relatedImages`
and the needed sidecar, init, operand and enabled execution-environment images.
`oc-mirror` collects declared related images, but catalog selection alone does
not prove coverage. If the approved inventory has gaps, add the missing
references to the same ISC’s `mirror.additionalImages` as needed. Before
handoff, match each required source reference to its usable destination and
retain evidence for that exact catalog and mirror run. Stop if evidence is
missing or if the bundle changed; do not infer first-install inputs from an
installed CSV.

### Image Reference

The following images are required for AAP integration (version tags are
specified in the ImageSetConfiguration below):

| Image | Registry | Purpose |
| ------------------------------- | ------- | ------------------------------ |
| `ghcr.io/osac-project/osac-aap` | ghcr.io | OSAC AAP integration component |
| `quay.io/openshift/origin-cli` | quay.io | EE image builds and Helm hooks |

### OSAC AAP integration image

The `osac-aap` image is included in the core components (Category B):

```yaml
  additionalImages:
    - name: ghcr.io/osac-project/osac-aap:0.4.0-rc.5
```

### Execution environment images for playbooks

OSAC playbooks run in Ansible execution environments (EE).  The default
EE image is bundled with the AAP operator, but custom EE images used by
OSAC automation must be mirrored separately:

```yaml
  additionalImages:
    # --- AAP execution environment images ---
    # Mirror any custom EE images used by OSAC playbooks.
    # The origin-cli image is used for building EE images:
    - name: quay.io/openshift/origin-cli:4.20.0
    - name: "ghcr.io/osac-project/osac-aap:0.4.0-rc.5"
```

## Execution Steps

<!-- Moved to operators.md §2. Install the Selected Operators. See docs/guides/installation/disconnected/operators.md -->

### Step 2 — Verify IDMS includes AAP image references

First complete Category A's
[joint IDMS/ITMS policy gate](mirroring-operators.md#2d-apply-generated-artifacts)
before any apply or handoff. Require `NeverContactSource` on every entry,
including the digest-pinned AAP images, not only on tagged images. Then review
the selected upstream references against their most-specific source mappings
and exact mirror content. An image-name grep is not policy or content
acceptance.

### Step 3 — Verify mirror inventory *(Doc 1 scope ends here)*

After the shared mirror run and Category A apply gate, before handoff:

- Retain Category A Step 2c's node-transport checkpoint result; do not require
  a node pull or applied mirror rules before composing the inventory.
- Verify the **Category B image** `ghcr.io/osac-project/osac-aap:0.4.0-rc.5`
  is present using its direct mirror reference in the approved administration-host
  mirror-read client context.
- Verify live IDMS/ITMS coverage for selected AAP images, using IDMS for digests
  and ITMS for tags, with nonempty mirrors and `NeverContactSource` on the
  most-specific matching source. Use the
  [live-rule acceptance check](README.md#live-core-image-mirror-rules) for the
  execution-environment image; review operator-related images from the selected
  catalog inventory in the same way.

Doc 1 covers mirror inventory and AAP catalog graph checks
only.  License secret creation, operator operand installation,
and AAP controller deployment belong in Doc 2.

```bash
# Verify AAP catalog entries are present in the mirrored catalog
oc get packagemanifest ansible-automation-platform-operator \
  -n openshift-marketplace -o jsonpath='{.status.channels[*].name}'
```

This command only proves that the package and the expected channel are present.
Before handoff, compare the live catalog reference, selected channel, CSV and
bundle digest with the approved evidence recorded before the mirror run (see
[Operator-managed images](#operator-managed-images-not-controlled-by-helm)):

```bash
approved_rebuilt_catalog_digest='<approved rebuilt catalog index digest recorded after mirroring>'
approved_channel='stable-2.6-cluster-scoped'
approved_csv='<CSV recorded before mirroring>'

catalog_image=$(oc get catalogsource redhat-operators -n openshift-marketplace \
  -o jsonpath='{.spec.image}')
if [[ "$catalog_image" == *@sha256:* ]]; then
  catalog_digest="${catalog_image##*@}"
else
  catalog_digest=$(oc image info --show-multiarch "$catalog_image" -o json |
    jq -r 'if type == "array" then .[0] else . end
      | (.listDigest | select(. != null and . != "")) // .digest')
fi
selected_csv=$(oc get packagemanifest ansible-automation-platform-operator \
  -n openshift-marketplace \
  -o jsonpath="{.status.channels[?(@.name==\"${approved_channel}\")].currentCSV}")

printf 'catalog: %s\ncatalog digest: %s\nchannel: %s -> CSV: %s\n' \
  "$catalog_image" "$catalog_digest" "$approved_channel" "$selected_csv"
if [[ -z "$catalog_digest" ]]; then
  echo "ERROR: could not resolve the mirrored catalog digest" >&2
  exit 1
fi
[[ "$catalog_digest" == "$approved_rebuilt_catalog_digest" ]] || {
  echo "ERROR: mirrored catalog index digest does not match approved evidence" >&2
  exit 1
}
[[ "$selected_csv" == "$approved_csv" ]] || {
  echo "ERROR: selected CSV does not match approved evidence" >&2
  exit 1
}
```

The script compares the live catalog index digest with the approved rebuilt
catalog digest; the source digest recorded before mirroring is provenance
evidence, not the handoff comparison value. If the live reference is tag-based,
`oc image info --show-multiarch` resolves it first. A different rebuilt catalog
index digest, channel, CSV or bundle digest stops the handoff; do not infer the
approved bundle identity from an installed CSV.

<!-- Moved to operators.md §2. Install the Selected Operators. See docs/guides/installation/disconnected/operators.md -->
<!-- Moved to installation.md §11.2 Other installation failures. See docs/guides/installation/disconnected/installation.md -->

<!-- Moved to installation.md §11.2 Other installation failures. See docs/guides/installation/disconnected/installation.md -->

## Known Gaps / Limitations

1. **Operator-managed images not configurable via Helm** — The Redis and
   PostgreSQL images used by the AAP operator are set via `RELATED_IMAGE_*`
   environment variables on the operator deployment.  These are part of the
   operator bundle and cannot be overridden through OSAC Helm values.
   Validate applicable IDMS/ITMS rules and usable destination content; the
   presence of a rule does not prove a pull will succeed.

2. **Custom execution environments** — If OSAC playbooks require custom
   execution environment images beyond the default EE bundled with the
   AAP operator, those images must be explicitly added to the
   `additionalImages` section of the `ImageSetConfiguration`.
