# Mirroring AAP (Ansible Automation Platform) images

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
| Core-components image inventory selected | Shared ISC `mirror.additionalImages` includes `ghcr.io/osac-project/osac-aap:0.6.0` |
| Approved mirror authority, CA and read-access binding selected | Retain the approved inputs before mirroring; node transport is checked only after the full mirror at Step 2c of the OLM operator guide |

## Resources Required

| Resource | Minimum |
| -------- | ------- |
| Additional disk (mirror registry) | ~3 GiB for AAP operand images |
| Execution environment image(s) | Custom EE images used by OSAC playbooks, default: `ghcr.io/osac-project/osac-aap:0.6.0` |

## ImageSetConfiguration Section

The AAP operator itself is mirrored with the OLM operator packages (see
[mirroring-operators.md](mirroring-operators.md)).
The selected AAP Operator bundle declares related image references; the catalog
is not proof that those images exist at the approved destination. The OSAC
subchart configures the `AnsibleAutomationPlatform` operand, bootstrap and OSAC
execution environment, but does not supply the vendor bundle or verify its images.

### Operator-managed images

The following images are used by the AAP operator. The operator falls back to
its bundle defaults when the OSAC chart values are empty, and those defaults are
normally sufficient for a disconnected install because IDMS/ITMS maps their
registry paths to the mirror. Set the chart values only when the operands must
be pulled from a different reference:

| Image | Purpose | Operator image-selection metadata |
| ----- | ------- | --------------------------------- |
| Redis | Session cache and task queue for AAP controller | AAP operator env var `RELATED_IMAGE_REDIS` |
| PostgreSQL | Database for AAP controller and hub | AAP operator env var `RELATED_IMAGE_POSTGRES` |
| AAP Controller | Automation controller | AAP operator related image |
| Default execution environment (awx-ee) | Default EE for AAP jobs | `RELATED_IMAGE_EE` AAP operator env var |
| AAP Hub (galaxy-ng) | Automation content hub | AAP operator related image |

The installer exposes the CR image fields as
`aap.aap.instance.postgresImage`, `postgresImageVersion`, `redisImage`, and
`redisImageVersion`; rendering the `osac-aap` chart standalone uses
`aap.instance.postgresImage` and the same siblings. They are empty by default,
so the operator bundle defaults apply; each version value accepts `<tag>` or
`<tag>@sha256:<digest>`. Set each image and version as a pair; the chart fails
to render if only one is set. The `kube-rbac-proxy` sidecar is operator-managed
and has no CR field, so it must be covered by the mirror inventory and
IDMS/ITMS.

Selected OSAC execution-environment image to mirror: `ghcr.io/osac-project/osac-aap:0.6.0`.

Before the mirror run, record the source catalog index digest, package/channel,
selected CSV and bundle digest. The OLM operator guide filters the source catalog to the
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
| `ghcr.io/osac-project/osac-aap` | ghcr.io | OSAC Ansible execution environment |
| `quay.io/openshift/origin-cli` | quay.io | EE image builds and Helm hooks |

### OSAC execution-environment image

The `osac-aap` image is the OSAC Ansible execution environment. It is included in the core components (see the core-components guide):

```yaml
  additionalImages:
    - name: ghcr.io/osac-project/osac-aap:0.6.0
```

### Execution environment images for playbooks

OSAC playbooks run in Ansible execution environments (EE).  The AAP operator references a
default execution-environment image; custom EE images used by OSAC
automation must be mirrored separately:

```yaml
  additionalImages:
    # --- AAP execution environment images ---
    # Mirror any custom EE images used by OSAC playbooks.
    # The origin-cli image is used for building EE images:
    - name: quay.io/openshift/origin-cli:4.20.0
    - name: "ghcr.io/osac-project/osac-aap:0.6.0"
```

### AAP operand images to mirror explicitly

The selected AAP operator bundle lists its operand images in
`spec.relatedImages`. Catalog selection does not guarantee all of them. Three
are outside the AAP 2.6 image prefix and must be added to the same single
`mirror.additionalImages` list used by the other guides:

- `registry.redhat.io/rhel9/redis-6`
- `registry.redhat.io/rhel9/postgresql-15`
- `registry.redhat.io/openshift4/ose-kube-rbac-proxy-rhel9`

Read the **pinned CSV's** `relatedImages` from the approved catalog's
file-based catalog (FBC) and add each printed value to the ISC. The source
channel can move past the release pin, so do not read `currentCSVDesc` from the
channel head. The AAP operator does not need to be installed. Use the source
catalog before mirroring or the mirrored catalog after the apply gate. Set
`csv` to the pinned CSV from the product row; this release pins
`aap-operator.v2.6.0-0.1787258256`.

```bash
(
  set -euo pipefail
  catalog='<approved-catalog-image>'
  csv='aap-operator.v2.6.0-0.1787258256'
  tmp=$(mktemp -d) || exit 1
  trap 'rm -rf "$tmp"' EXIT
  oc image extract "$catalog" \
    --path="/configs/ansible-automation-platform-operator/catalog.json:$tmp" --confirm
  images=$(jq -r --arg csv "$csv" '
    select(.schema=="olm.bundle" and .name==$csv) | .relatedImages[].image
  ' "$tmp"/catalog.json)

  failed=0
  if [[ -z "$images" ]]; then
    echo "ERROR: no relatedImages found for ${csv}" >&2
    failed=1
  fi
  for repo in \
    registry.redhat.io/rhel9/redis-6 \
    registry.redhat.io/rhel9/postgresql-15 \
    registry.redhat.io/openshift4/ose-kube-rbac-proxy-rhel9; do
    if ! grep -qE "^${repo}(@|:)" <<< "$images"; then
      echo "ERROR: no relatedImage for ${repo}" >&2
      failed=1
    fi
  done
  printf '%s\n' "$images" | grep -E '^registry\.redhat\.io/(rhel9/(redis-6|postgresql-15)|openshift4/ose-kube-rbac-proxy-rhel9)(@|:)'
  (( failed == 0 ))
)
```

The printed values already include the tag and digest:

```yaml
  additionalImages:
    - name: registry.redhat.io/rhel9/redis-6:<tag>@sha256:<digest>
    - name: registry.redhat.io/rhel9/postgresql-15:<tag>@sha256:<digest>
    - name: registry.redhat.io/openshift4/ose-kube-rbac-proxy-rhel9:<tag>@sha256:<digest>
```

Re-extract these whenever the AAP operator channel, CSV, or bundle changes;
digests from a different build will not match.

`oc-mirror` strips the registry host, so the mirror paths are
`rhel9/redis-6`, `rhel9/postgresql-15`, and
`openshift4/ose-kube-rbac-proxy-rhel9`.

## Execution Steps

### Step 1 — Verify IDMS/ITMS includes AAP image references

First complete the OLM operator guide's
[joint IDMS/ITMS policy gate](mirroring-operators.md#2d-apply-generated-artifacts)
before any apply or handoff. Require `NeverContactSource` on every entry,
including the digest-pinned AAP images, not only on tagged images. Then review
the selected upstream references against their most-specific source mappings
and exact mirror content. An image-name grep is not policy or content
acceptance.

### Step 2 — Verify mirror inventory

After the shared mirror run and the OLM operator guide's apply gate, before handoff:

- Retain the node-transport checkpoint result from Step 2c of the OLM operator guide; do not require
  a node pull or applied mirror rules before composing the inventory.
- Verify the **core-components image** `ghcr.io/osac-project/osac-aap:0.6.0`
  is present using its direct mirror reference in the approved administration-host
  mirror-read client context.
- Verify live IDMS/ITMS coverage for selected AAP images, using IDMS for digests
  and ITMS for tags, with nonempty mirrors and `NeverContactSource` on the
  most-specific matching source. Use the
  [live-rule acceptance check](README.md#live-image-mirror-rules) for the
  execution-environment image; review operator-related images from the selected
  catalog inventory in the same way.

This guide covers mirror inventory and AAP catalog graph checks
only.  License secret creation, operator operand installation,
and AAP controller deployment belong in the disconnected installation guide.

```bash
# Verify AAP catalog entries are present in the mirrored catalog
oc get packagemanifest ansible-automation-platform-operator \
  -n openshift-marketplace -o jsonpath='{.status.channels[*].name}'
```

This command only proves that the package and the expected channel are present.
Before handoff, compare the live catalog reference, selected channel, CSV and
bundle digest with the approved evidence recorded before the mirror run (see
[Operator-managed images](#operator-managed-images)):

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

### Step 3 — Verify all AAP relatedImages at the mirror

Run this in bash after the mirror operation and before handoff. It reads the
pinned CSV's `relatedImages` from the mirrored catalog's FBC, normalizes
`tag@digest` to `repo@digest`, strips the source registry host, and fails closed
if the CSV has no `relatedImages`, one of the three off-prefix repos is absent,
or any image is missing at the approved mirror.

```bash
(
  set -euo pipefail
  mirror='<approved-mirror-authority>'
  authfile='<approved-mirror-read-authfile>'
  catalog='<approved-mirrored-catalog-image>'
  csv='aap-operator.v2.6.0-0.1787258256'
  tmp=$(mktemp -d) || exit 1
  trap 'rm -rf "$tmp"' EXIT
  oc image extract "$catalog" --registry-config "$authfile" \
    --path="/configs/ansible-automation-platform-operator/catalog.json:$tmp" --confirm
  images=$(jq -r --arg csv "$csv" '
    select(.schema=="olm.bundle" and .name==$csv) | .relatedImages[].image
  ' "$tmp"/catalog.json)
  failed=0
  if [[ -z "$images" ]]; then
    echo "ERROR: no relatedImages found for ${csv}" >&2
    failed=1
  fi
  for repo in \
    registry.redhat.io/rhel9/redis-6 \
    registry.redhat.io/rhel9/postgresql-15 \
    registry.redhat.io/openshift4/ose-kube-rbac-proxy-rhel9; do
    if ! grep -qE "^${repo}(@|:)" <<< "$images"; then
      echo "ERROR: no relatedImage for ${repo}" >&2
      failed=1
    fi
  done

  while IFS= read -r image; do
    [[ -z "$image" ]] && continue
    base=${image%%@*}
    if [[ "$base" != "$image" ]]; then
      if [[ "${base##*/}" == *:* ]]; then
        repo=${base%:*}
      else
        repo=$base
      fi
      ref="${repo}@${image#*@}"
    else
      ref=$image
    fi
    if [[ "$ref" =~ ^[^/]+[.:][^/]*/(.+)$ ]]; then
      path=${BASH_REMATCH[1]}
    else
      path=$ref
    fi
    if ! skopeo inspect --authfile "$authfile" \
        "docker://${mirror}/${path}" >/dev/null; then
      echo "MISSING: ${image}" >&2
      failed=1
    fi
  done <<< "$images"

  (( failed == 0 ))
)
```

This checks the current mirror. Disconnected acceptance also requires a fresh
mirror built only from the documented ISC; record that run separately.

## Known Gaps / Limitations

1. **Operator-managed images** — The AAP operator uses its `RELATED_IMAGE_*`
   defaults when the CR image fields are empty. The installer exposes
   `aap.aap.instance.postgresImage` / `postgresImageVersion` and
   `redisImage` / `redisImageVersion` (standalone chart: `aap.instance.*`) for
   cases where the operands must be pulled from a different reference; include
   the three off-prefix images in `additionalImages` regardless. Validate
   IDMS/ITMS rules and usable destination content; the presence of a rule does
   not prove a pull will succeed.

2. **Custom execution environments** — If OSAC playbooks require custom
   execution environment images beyond the default EE bundled with the
   AAP operator, those images must be explicitly added to the
   `additionalImages` section of the `ImageSetConfiguration`.
