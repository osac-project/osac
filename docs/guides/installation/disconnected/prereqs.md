# OSAC Disconnected Installation Prerequisites

- [OSAC Disconnected Installation Prerequisites](#osac-disconnected-installation-prerequisites)
  - [1. Execution and input contract](#1-execution-and-input-contract)
    - [Evidence contract](#evidence-contract)
    - [Pre-handoff node transport checkpoint](#pre-handoff-node-transport-checkpoint)
  - [2. Consume the mirror handoff](#2-consume-the-mirror-handoff)
  - [3. Registry access and bounded configuration](#3-registry-access-and-bounded-configuration)
    - [3.1 Node transport and representative image diagnostic](#31-node-transport-and-representative-image-diagnostic)
    - [3.2 Approved Pod-network diagnostic](#32-approved-pod-network-diagnostic)
    - [3.3 Trust and authentication correction — unresolved consumer mapping](#33-trust-and-authentication-correction--unresolved-consumer-mapping)
  - [4. Select providers and record production contracts](#4-select-providers-and-record-production-contracts)
    - [4.1 Mandatory metering provider checkpoint](#41-mandatory-metering-provider-checkpoint)
  - [5. Prepare the release chart and values](#5-prepare-the-release-chart-and-values)
  - [6. Handoff and worked flow](#6-handoff-and-worked-flow)
    - [Secret-key acceptance reference](#secret-key-acceptance-reference)

> [!IMPORTANT]
> This is the installation prerequisites guide for OSAC **0.6.0** on OpenShift **4.22**. The normal sequence is the selected-profile [mirroring handoff](README.md), then §2 and the rest of this guide, then [AAP Git source handoff](aap-git-source.md), then [operators and shared infrastructure](operators.md). While mirroring is in progress, after the full mirror and before catalog application, the mirror administrator may invoke just the [pre-handoff node transport checkpoint](#pre-handoff-node-transport-checkpoint); this does not start the remaining prerequisite work. [installation.md](installation.md) owns the OSAC Helm release.

This guide specifies disconnected inputs and acceptance gates. It does not install operators, shared services, provider operands, or the OSAC release. Use the canonical guides for configuration semantics; use the actual downloaded 0.6.0 chart for schema, defaults, images, and rendered consumers. Do not copy a different release's image inventory or version table.

| Canonical reference | Responsibility retained there |
| --- | --- |
| [Customer installation guide](../customer-install-guide.md) | OSAC configuration and platform lifecycle |
| [Helm deployment guide](../helm-deployment-guide.md) | Prerequisite architecture and standard installation concepts |
| [Kafka configuration](../kafka-configuration.md) | Broker, connection, TLS/SASL, ACL, and rotation contracts |
| [Secrets management configuration](../secrets-management-configuration.md) | Vault/OpenBao roles, policies, claims, credentials, and rotation |

The dependency and infrastructure charts remain reference implementations: do not install or render them as customer prerequisites. BMaaS and CaaS provisioning are outside this workflow.

This workflow covers Core + VMaaS, including the shared Core components. **Core-only support is TBD for OSAC 0.6.0.** The released chart rejects values with all service tiers disabled.

## 1. Execution and input contract

Use a secured administration host with cluster-admin access. Standard OpenShift, OLM, certificate, registry, and Helm operations are assumed knowledge. Prepare approved clients before the disconnected window; service-specific probes need their canonical clients.

Keep values, endpoint identities, discovery documents, renders, credentials, and checkpoints in owner-only private runtime storage outside source control. Disable tracing, history, recording, and command-output collection on every participating host. Discard raw command stdout/stderr at source; export only allowlisted completion metadata. A private owner review, not copied logs, handles failure.

> [!WARNING]
> One administrator owns shared mutations across all hosts. Local file locks do not serialize other hosts. Existing trust and pull-secret updates must preserve unrelated entries and submit server-enforced resourceVersion preconditions. Conflicts require a fresh read, merge, and review; never force ownership or replay stale writes.

### Evidence contract

Validation is manual and evidence-based. Record the exact inputs, observed identities, and result of each printed check separately in protected runtime evidence. A result covers only that observation; it does not certify the whole preparation workflow or a consistent snapshot across resources. The actual **0.6.0** chart, its schema, and the commands in this guide are the validation surface; no companion toolkit is used. Missing, stale, ambiguous, or malformed evidence is failure, not a skip. No gate creates an operator, approves an InstallPlan, or repairs the mirror workflow.

| Private input | Required value or source |
| --- | --- |
| `OSAC_CHART_REF`, `OSAC_CHART_VERSION` | `oci://ghcr.io/osac-project/charts/osac`, `0.6.0` |
| `OSAC_NAMESPACE` | `osac`, or the approved consistent release namespace |
| `MIRROR_WORKSPACE` | Original oc-mirror workspace; ISC at its recorded authoritative location |
| `MIRROR_HOST` | Exact registry authority including port; never substring matching |
| `MIRROR_CA_FILE`, `MIRROR_AUTH_FILE` | Approved CA path; owner-readable authfile containing only the exact mirror entry and read-only credentials |
| `CATALOG_SOURCE`, `CATALOG_NAMESPACE` | `redhat-operators`, `openshift-marketplace` |
| `VALUES_FILE`, `OSAC_CHART_DIR` | Protected `values-osac.yaml` and exact path to the downloaded/extracted `0.6.0` chart |
| Approved service inputs | Endpoint, namespace, credential/CA references, and owner evidence; no credential bytes in handoffs |

### Pre-handoff node transport checkpoint

This shared diagnostic is first invoked during mirroring, after the selected inventory has been fully mirrored and before generated catalog resources are applied. The prerequisites guide later reuses the same checkpoint under [§3.1](#31-node-transport-and-representative-image-diagnostic) for a fresh node-transport observation, for example after node replacement or a relevant trust/authentication change. It is not entry into §2 or the rest of this preparation guide. Do not run it before the mirror contains its approved debug image, and do not install operators, HCO/CDI or OSAC to obtain a diagnostic context.

Use only the execution/privacy/authorization rules in §1 and these independent inputs: the exact approved `MIRROR_HOST`, an approved existing `NODE_DEBUG_NAMESPACE`, and `NODE_DEBUG_IMAGE` as a **direct mirror reference** already present in the selected mirrored inventory. An upstream reference that needs not-yet-applied IDMS/ITMS rewriting is not usable here. The node/debug-image clients' required trust and mirror-read credential bindings must already be prepared by their authorized owners under the approved site contract. Their preparation is not an output of §2 or the later §3 diagnostics. If that contract is unresolved or the image/context is unusable, stop with the responsible owner; do not select a CA/proxy/CDI mechanism, weaken TLS, use a public fallback or upload bastion write credentials.

Node debugging creates privileged diagnostic resources; use it only under the existing administrator/probe authorization and private-output policy. Review the nonempty applicable node set and keep its identities in the private run record. New/replaced nodes require a fresh observation; this list is not a lock or continuing guarantee.

```bash
: "${MIRROR_HOST:?Set the approved registry authority}"
: "${NODE_DEBUG_IMAGE:?Set the approved mirror-resident debug image}"
: "${NODE_DEBUG_NAMESPACE:?Set the approved diagnostic namespace}"
NODES=$(oc --request-timeout=30s get nodes -o name) || exit 1
test -n "$NODES" || exit 1
for NODE in $NODES; do
  oc --request-timeout=30s debug "$NODE" --to-namespace="$NODE_DEBUG_NAMESPACE" --image="$NODE_DEBUG_IMAGE" -- chroot /host sh -c '
    code=$(curl --connect-timeout 10 --max-time 30 -sS -o /dev/null -w "%{http_code}" "https://$1/v2/") || exit 1
    case "$code" in 200|401) exit 0 ;; *) exit 1 ;; esac
  ' sh "$MIRROR_HOST" >/dev/null 2>&1 || {
    printf 'FAIL node-registry-transport\n' >&2
    exit 1
  }
done
```

**Why:** this checks the chosen node HTTP client's transport/TLS result. HTTP 200/401 is not registry authorization, selected-image availability, kubelet pull-secret usability, or CDI-client trust proof. Do not parse the entire `oc debug` output as an HTTP code; the HTTP result is evaluated inside the node command. Apply an owner-reviewed overall operation deadline in addition to the bounded HTTP/API calls, and handle interrupted diagnostic cleanup by recorded identity.

Keep the observed node identities, registry authority, time and individual result in the existing protected run context; no new receipt or compound `H6: pass` is produced. Return to the mirroring guide's next step after the observation. The HTTP result does not verify mirror authentication; selected-image pulls and later actual importer-client acceptance remain separate observations.

## 2. Consume the mirror handoff

The mirroring workflow owns one ISC and workspace lineage, registry population, and generated-resource application. Missing inventory, mirror content, mappings, or package visibility returns to the mirroring workflow; do not create replacement resources here. Complete the mirror handoff before entering this section, §2, "Consume the mirror handoff". The unnumbered [Pre-handoff node transport checkpoint](#pre-handoff-node-transport-checkpoint) is a subsection of §1, "Execution and input contract", and may be invoked independently from the mirroring guide's Step 2c under its existing owner-approved inputs and privacy rules. Do not require completion of this section or the later §3, "Registry access and bounded configuration", to produce the input for that early invocation.

| Handoff item | OSAC-specific requirement |
| --- | --- |
| Generated IDMS documents | Every generated ImageDigestMirrorSet identity and exact digest rule, across all files/documents, with NCS enforced on every entry before apply/handoff; same policy quality required as ITMS |
| Generated ITMS documents | Every generated ImageTagMirrorSet identity and exact tag rule, across all files/documents, with NCS enforced on every entry before apply/handoff; required by this handoff |
| Generated CatalogSource | The exact mirror-handoff object selected by kind: `redhat-operators` in `openshift-marketplace`, with its reviewed mirror image; do not infer its filename |
| Generated ClusterCatalog | The exact mirror-handoff object selected by kind; use the reviewed identity from the same generation, not an arbitrary live object or a guessed filename |
| `signature-configmap.yaml` — only when the ISC selects OCP platform releases | For the documented workflow, a nonempty `mirror.platform.channels` selects H-5. Require the exact selected release payload digests and matching generated and applied ConfigMap identity from that ISC/workspace generation. If the ISC omits platform mirroring, record not applicable; do not require or reuse a signature ConfigMap. |
| ISC and workspace | Original configuration, selected inventory, generated files, and incremental lineage |
| Selected AAP bundle | Approved catalog digest, package/channel, CSV and bundle digest, and usable destination evidence for its selected related images, including needed sidecar/init/operand images and enabled EE inputs; see [AAP image mirroring](mirroring-aap.md) |
| Affected pools | Explicit pool names and expected current generations from the change owner |
| VMaaS source selection | Selected upstream containerdisk repositories and exact tags, intended mirror references and coverage/exact-tag review in the organization's existing records; no mandated filename, serialization or export |

**Shared Core prerequisite — all IDMS and ITMS entries must disable source fallback.**
The mirror owner must patch every entry in every generated document of **both** kinds to
`mirrorSourcePolicy: NeverContactSource` **before apply or handoff**, including
replacing an explicit `AllowContactingSource`. Both kinds must pass validation
before **either** is applied; a failure in one is not permission to apply the
other. The oc-mirror 4.22
[IDMS generator](https://github.com/openshift/oc-mirror/blob/7860a5e7f0707a3d8d8729586e8313a41983008d/internal/pkg/clusterresources/clusterresources.go#L498-L525)
and [ITMS generator](https://github.com/openshift/oc-mirror/blob/7860a5e7f0707a3d8d8729586e8313a41983008d/internal/pkg/clusterresources/clusterresources.go#L126-L153)
do not set this field. The
[IDMS API default](https://github.com/openshift/api/blob/f94a02c852f17a74216c277542c391b2c851d6ce/config/v1/types_image_digest_mirror_set.go#L136-L140)
and [ITMS API default](https://github.com/openshift/api/blob/f94a02c852f17a74216c277542c391b2c851d6ce/config/v1/types_image_tag_mirror_set.go#L119-L127)
permit source fallback. Missing or unsafe policy returns to the mirror owner,
not an in-place repair in this prerequisite guide.

Run this standalone Bash check with jq against the live handoff state before
dependent installation. The handoff provides the expected IDMS and ITMS
identities; require each one to be present and nonempty. Reject failed reads,
malformed/empty data, missing or empty entry arrays or mirror lists, and any
policy other than NCS. Emit PASS only after **both** kinds succeed; no partial
result certifies the handoff:

```bash
(
set -euo pipefail
# Space-separated resource names from the approved handoff.
EXPECTED_IDMS='<handoff-idms-names>'
EXPECTED_ITMS='<handoff-itms-names>'
[ -n "${EXPECTED_IDMS//[[:space:]]/}" ] || { echo "MISSING: expected IDMS names" >&2; exit 1; }
[ -n "${EXPECTED_ITMS//[[:space:]]/}" ] || { echo "MISSING: expected ITMS names" >&2; exit 1; }

for resource in imagedigestmirrorsets.config.openshift.io \
  imagetagmirrorsets.config.openshift.io; do
  case "$resource" in
    imagedigestmirrorsets.config.openshift.io)
      kind=ImageDigestMirrorSet
      field=imageDigestMirrors
      expected=$EXPECTED_IDMS
      ;;
    imagetagmirrorsets.config.openshift.io)
      kind=ImageTagMirrorSet
      field=imageTagMirrors
      expected=$EXPECTED_ITMS
      ;;
  esac
  MIRROR_JSON=$(oc get "$resource" --request-timeout=30s -o json) || exit 1
  live_names=$(printf '%s\n' "$MIRROR_JSON" | jq -r '.items[].metadata.name') || exit 1
  for name in $expected; do
    printf '%s\n' "$live_names" | grep -Fqx -- "$name" || {
      echo "MISSING: ${kind}/${name}" >&2
      exit 1
    }
  done
  printf '%s\n' "$MIRROR_JSON" | jq -se --arg kind "$kind" --arg field "$field" '
    def nonempty_string: type == "string" and length > 0;
    length == 1 and (.[0] |
      (.items | type == "array" and length > 0) and
      all(.items[];
        .kind == $kind and
        (.spec[$field] | type == "array" and length > 0) and
        all(.spec[$field][];
          (.source | nonempty_string) and
          (.mirrors | type == "array" and length > 0) and
          all(.mirrors[]; nonempty_string) and
          .mirrorSourcePolicy == "NeverContactSource")))
  ' >/dev/null || exit 1
done
printf '%s\n' 'PASS: every expected IDMS/ITMS identity is present and every live entry has NeverContactSource'
)
```

This checks policy only, not selected-image coverage or availability. For
VMaaS, manually match each selected **upstream** repository against `source`
(not mirror destinations) using exact or `/`-boundary prefixes and the
**most-specific** source across all ITMS objects. Evaluate wildcard-host rules
using the [API semantics](https://github.com/openshift/api/blob/f94a02c852f17a74216c277542c391b2c851d6ce/config/v1/types_image_tag_mirror_set.go#L44-L65).
Review all entries for the effective source, including merged destinations;

a safe parent cannot hide an unsafe or empty child. For example,
`quay.io/team/disk` does not cover `quay.io/team/disk-evil`.
Replace the matched source prefix with the mirror prefix, preserve the
repository suffix and **exact selected tag**, and verify that tag's manifest
and expected image/platform content with the approved mirror-read client.
A namespace or `/v2/` response alone is insufficient. Missing mappings or
tags block handoff. Apply the same most-specific source review to digest
selections against IDMS and read the exact selected mirror digest, using the
[IDMS semantics](https://github.com/openshift/api/blob/f94a02c852f17a74216c277542c391b2c851d6ce/config/v1/types_image_digest_mirror_set.go#L44-L65).
Neither all-entry policy check proves selected tag or digest availability.

**Digest-pinned additional images:** the policy check above does not prove that
`oc-mirror` generated a mapping for every `additionalImages` entry. A
digest-pinned additional image can be absent from the generated
`ImageDigestMirrorSet`; in particular, the OSAC `db-init` hook pulls
`quay.io/sclorg/postgresql-18-c10s@sha256:...`. Without a mapping the hook
falls back to `quay.io` and stalls in `ImagePullBackOff`.

Verify that a safe exact or most-specific parent source mapping covers the
image in the reviewed IDMS state:

```bash
(
  set -o pipefail
  mapping=$(oc --request-timeout=30s get idms -o json | jq -re --arg s "quay.io/sclorg/postgresql-18-c10s" '
    def source_matches($s; $src):
      if ($src | startswith("*.")) then
        ($s | split("/") | .[0]) as $host
        | ($src[1:]) as $suffix
        | ($host | endswith($suffix)) and (($host | length) > ($suffix | length))
      else
        ($s == $src) or ($s | startswith($src + "/"))
      end;
    [ .items[] | .spec.imageDigestMirrors[]? |
      select(source_matches($s; .source)) |
      {source, mirrors, mirrorSourcePolicy} ]
    | (map(.source | length) | max) as $len
    | map(select((.source | length) == $len))
    | select(length > 0
             and all(.[];
               .mirrorSourcePolicy == "NeverContactSource"
               and (.mirrors | type == "array" and length > 0)))
    | "\(.[0].source) -> \(map(.mirrors[]) | unique | join(","))"
  ') || {
    echo "MISSING: safe IDMS mapping for quay.io/sclorg/postgresql-18-c10s" >&2
    exit 1
  }
  printf 'effective IDMS mapping: %s\n' "$mapping"
)
```

The check matches literal sources, `/`-boundary prefixes and wildcard hosts
(`*.example.com`), selects the longest matching source, and requires every entry
for that source to use `NeverContactSource` with a nonempty mirror list, then
prints the union of their mirror destinations. A matching source is necessary
but not sufficient: substitute the matched source with each printed mirror
destination, preserve the repository suffix and exact selected digest, and
verify the resulting reference against any configured destination with the
approved mirror-read client (see the mirroring guides). For a wildcard source,
substitute the matched host, not the literal `*.` pattern: source `*.io` with
mirror `mirror.internal/cache` maps `quay.io/sclorg/postgresql-18-c10s` to
`mirror.internal/cache/sclorg/postgresql-18-c10s`.

If no safe mapping covers it, stop and return the exact IDMS identity, generated workspace
lineage and missing source to the mirror owner. The owner applies the change to
the reviewed IDMS with a server-enforced precondition; do not patch a live IDMS
from this prerequisite role:

```bash
(
  set -euo pipefail
  IDMS_NAME='<reviewed-idms-name>'
  MIRROR_PG='<mirror-registry>/sclorg/postgresql-18-c10s'
  oc get idms "$IDMS_NAME" -o json |
    jq --arg m "$MIRROR_PG" '
      .spec.imageDigestMirrors += [{
        "source": "quay.io/sclorg/postgresql-18-c10s",
        "mirrors": [$m],
        "mirrorSourcePolicy": "NeverContactSource"
      }] | del(.status)' |
    oc replace -f - || {
      echo "ERROR: IDMS replace failed; re-read and re-review before retrying" >&2
      exit 1
    }

  # Re-run the source check after the write and stop on failure.
  oc get idms "$IDMS_NAME" -o json |
    jq -e --arg s "quay.io/sclorg/postgresql-18-c10s" \
      --arg m "$MIRROR_PG" \
      'any(.spec.imageDigestMirrors[]?;
           .source == $s and
           .mirrorSourcePolicy == "NeverContactSource" and
           any(.mirrors[]?; . == $m))' >/dev/null || {
      echo "ERROR: reviewed quay.io/sclorg/postgresql-18-c10s mapping missing after replace" >&2
      exit 1
    }
)
```

Wait for the machine config pools to converge before the OSAC installation:

```bash
oc wait mcp --all --for=condition=Updated --timeout=30m
```

Record the IDMS identity/resourceVersion, owner approval, the exact change and
the observed `Updated` condition in the handoff evidence; a version match alone
does not prove the digest mapping. A stale `oc replace` fails with a conflict;
re-read and re-review rather than forcing.

The platform/network prerequisites are assumed to provide approved egress
restrictions; network-egress testing is outside this workflow. NCS is a
matching-image fallback policy, **not a firewall**. Do not replace it with
`blockedRegistries`: [MCO](https://github.com/openshift/machine-config-operator/blob/6ee7ec8468a63d46e5fecb4a60244357b1b2a6ad/pkg/controller/container-runtime-config/helpers.go#L760-L815)
maintains both transport and image-policy blocking, which can reject the
logical source reference even with mirrors configured. IDMS/ITMS policy does not prove
CDI import routing; retain `installation.md`'s separate CDI acceptance gate.

Check default-source isolation:

```bash
oc get operatorhub cluster -o json | jq -e '.spec.disableAllDefaultSources == true'
```

Expected local result: `true`. An online default source is not a substitute for missing mirror content.

Review the handed-off resource identities and record the adjacent observations separately:

Retain both generated mirror-set types for every profile. Determine release-signature applicability from the same reviewed ISC and workspace generation, not file presence. oc-mirror produces the ConfigMap only from matching OCP release-payload signatures; catalogs and generic `additionalImages` do not produce it. For a platform-selected run, reject missing, stale or mismatched payload evidence before proceeding and return it to the mirror workflow. For a non-platform run, do not test for or apply H-5. This does not waive the separate OSAC Helm publisher signature check. For the corresponding dependent steps, require the exact CatalogSource name/namespace/image and its `READY` state, and each generated ClusterCatalog's `Serving=True` condition with reason `Available`, using separate resource checks. OLM Classic PackageManifest visibility does not prove ClusterCatalog readiness or vice versa. These observations do not produce a combined mirror-handoff identity/content/policy/lineage certificate.

**Regenerated mirror policies — mirror change owner:** first enforce NCS on every generated IDMS and ITMS entry and validate both kinds before any apply, as required above. Regeneration of `idms-oc-mirror.yaml` or `itms-oc-mirror.yaml` is not itself an instruction to change live cluster configuration. Before applying regenerated output, the mirror/change owner compares the intended patched object identities, source-to-mirror rules and policies with the approved live configuration. An existing `AllowContactingSource` or absent live policy does not satisfy this handoff.

- **Application is required before dependent use** when an intended generated object/rule is missing or the approved selected references require a new or changed mapping, destination or policy.
- **Do not introduce a policy change merely because output was regenerated.** If the intended generated identities and effective rules already match the approved live state for all selected consumers, retain the fresh artifacts and the owner's no-change review.
- **Unapproved change is not optional success.** If a required update is disruptive or cannot be applied in the current window, stop the dependent installation and return to the change owner.

For OpenShift 4.22, creating an IDMS does not drain or reboot nodes, while creating an ITMS does. Other mirror-policy modifications/deletions can disrupt nodes. Review the actual effective registry change and the product's documented exceptions rather than claiming every regenerated file reboots nodes or every IDMS update is nondisruptive.

Check affected-pool convergence:

For each affected pool, record its current state separately: unpaused, observedGeneration=current generation, Updated=True, updatedMachineCount=machineCount, unavailable/degraded counts zero, and Degraded=False. See the [OpenShift 4.22 mirror-set behavior](https://github.com/openshift/openshift-docs/blob/enterprise-4.22/modules/images-configuration-registry-mirror.adoc). Consume the completed rollout; do not reapply policies here.

| Package visibility | Required channel | Selection |
| --- | --- | --- |
| `openshift-cert-manager-operator` | `stable-v1` | Shared Core |
| `ansible-automation-platform-operator` | `stable-2.6-cluster-scoped` | Shared Core |
| `amq-streams` | `stable` | Shared Core package coverage; the mandatory same-cluster Strimzi metering capability is required independently of the Fulfillment Kafka selection; AMQ Streams is the accepted production Kafka provider — select it in §4.1 and install or adopt it once in [operators.md §2](operators.md#2-install-the-selected-operators) |
| `kubevirt-hyperconverged`, `lvms-operator`, `metallb-operator` | Selected approved mirror channels | Additional VMaaS coverage; package presence does not select installation |

Check the selected packages and channels:

The mirrored cert-manager catalog entry, selected OLM bundle and its images must be available before operator installation. Require the selected CSV to declare ownership of `bundles.trust.cert-manager.io`; the [published Operator 1.19.2 bundle](https://github.com/openshift/cert-manager-operator/blob/22755dbe9e996e27c7881539b3fd24a87198ec9c/bundle/manifests/cert-manager-operator.clusterserviceversion.yaml) does so. [operators.md](operators.md#trust-manager-release-contract) verifies the installed CSV and established CRD before a separately reviewed, CRD-free trust-manager runtime and the first Bundle. Package visibility alone is not evidence that this CRD is installed.

Record the source observation for each selected PackageManifest separately. Each must match both `status.catalogSource=redhat-operators` and `status.catalogSourceNamespace=openshift-marketplace`. Operator namespaces, scopes, CSV pins, and Manual approval belong to the single product table in `operators.md`, not a second table here.

Consume the mirror owner's image inventory for the exact selected operator bundles/CSVs and their dependencies. Include **all applicable CSV deployment container images, sidecars and init-container images**, as well as related-image/`RELATED_IMAGE` selectors and the selected operand/helper images. In particular, include the selected CSV's `ose-kube-rbac-proxy-rhel9` sidecar reference when present; a list containing only the AAP operator images is not sufficient.

## 3. Registry access and bounded configuration

Use the exact approved registry authority in `MIRROR_HOST` (including port) and the separately reviewed DNS name in `MIRROR_DNS_NAME`; do not derive an IPv6/DNS identity by splitting on a colon. Diagnostic images, target nodes, namespaces and public CA paths must be reviewed for this release before use. These are adjacent observations, not a compound registry-readiness certificate.

| Parameter | Contract |
| --- | --- |
| Registry access | Approved DNS, hostname and chain validation; no `-k`, public image fallback or credential-bearing URL |
| Mirror credentials | Approved mirror-read binding; never the bastion mirror-write authfile or an OpenShift API token |
| Shared authentication | Preserve unrelated `openshift-config/pull-secret` entries and existing ownership; a present key is not successful authentication |
| Node diagnostic image | `NODE_DEBUG_IMAGE`: approved direct mirror reference compatible with node debugging, as required by the shared pre-handoff checkpoint; no implicit public-image fallback |
| Pod diagnostic fixture | `PROBE_NAMESPACE`, `PROBE_IMAGE`, `PROBE_CA_FILE`: approved existing namespace, mirror-resident fixture with `sleep`, `getent`, `curl`, and an already available public CA file inside that fixture |

### 3.1 Node transport and representative image diagnostic

For a fresh node-transport observation, use the single [pre-handoff node transport checkpoint](#pre-handoff-node-transport-checkpoint) above under its existing authority and private-output policy. Recheck after node replacement or a relevant trust/authentication change; the earlier observation is not continuing readiness. At this point the mirror handoff, applied mirror policies and affected-pool observations are available, so the representative original-reference pull below remains a separate post-handoff diagnostic.

For one reviewed original tag/digest reference from the selected image inventory, repeat the representative node pull in its approved context; neither a random registry image nor a future workload is a substitute:

```bash
oc --request-timeout=30s debug "${PULL_NODE:?Set the reviewed node resource}" --to-namespace="${NODE_DEBUG_NAMESPACE:?}" --image="${NODE_DEBUG_IMAGE:?}" -- chroot /host crictl pull "${SELECTED_PULL_IMAGE:?Set the exact selected reference}" >/dev/null 2>&1 || {
  printf 'FAIL selected-node-image-pull\n' >&2
  exit 1
}
```

**Why:** a node-runtime diagnostic does not by itself exercise a future Pod's credential injection or CDI's separate HTTP client. Bind the node, exact original reference, mirror policy and result privately; stop on failure rather than switching to a public image. Raw runtime output remains private.

### 3.2 Approved Pod-network diagnostic

For a fresh installation use an approved **existing** probe namespace/context; do not install HCO/CDI/OSAC merely to obtain a future importer Pod. If that future consumer network is not available yet, this generic diagnostic cannot attest it: perform actual importer-client acceptance after product/platform preparation in `installation.md`. The approved fixture CA path below checks that fixture only; it does not configure or settle the production trust mechanism.

Create a fresh server-named Pod only with explicit probe authority. Do not adopt another run's fixed `mirror-network-check` Pod. The approved fixture must provide the tools and CA path below and satisfy site Pod policy; do not loosen policy or add credentials to make it start.

```bash
set -o pipefail
: "${PROBE_NAMESPACE:?Set the approved existing namespace}"
: "${PROBE_IMAGE:?Set the approved mirror-resident fixture}"
: "${PROBE_CA_FILE:?Set the approved CA path already in the fixture}"
: "${MIRROR_DNS_NAME:?Set the approved registry DNS name}"
: "${PROBE_RUN_ID:?Set the approved unique run label value}"
PROBE_JSON=$(jq -n --arg ns "$PROBE_NAMESPACE" --arg image "$PROBE_IMAGE" --arg run "$PROBE_RUN_ID" '{apiVersion:"v1",kind:"Pod",metadata:{generateName:"osac-mirror-network-",namespace:$ns,labels:{"osac-mirror-probe-run":$run}},spec:{automountServiceAccountToken:false,restartPolicy:"Never",containers:[{name:"check",image:$image,command:["sleep","600"]}]}}' | oc --request-timeout=30s create -f - -o json) || exit 1
PROBE_NAME=$(printf '%s\n' "$PROBE_JSON" | jq -er '.metadata.name | select(type == "string" and length > 0)') || exit 1
PROBE_UID=$(printf '%s\n' "$PROBE_JSON" | jq -er '.metadata.uid | select(type == "string" and length > 0)') || exit 1
```

Record the reviewed run-label value before create; it must be unique to this run and satisfy site label policy. If create fails or its response is lost, the write outcome is unknown: stop, recover matching objects with the owner under that recorded run label, and do not blindly retry or delete by prefix. Record namespace/name/UID and the reviewed fixture context in the existing private run record **before** the next block. Persistence failure stops probe execution and requires owner recovery of this newly created identity. The sleep duration bounds the fixture process, not API-object retention. Coordinate all writers; a UID recheck is an observation, not an atomic exec/cleanup lock.

```bash
oc --request-timeout=30s wait pod/"$PROBE_NAME" -n "$PROBE_NAMESPACE" --for=condition=Ready --timeout=2m >/dev/null || exit 1
CURRENT_PROBE_UID=$(oc --request-timeout=30s get pod "$PROBE_NAME" -n "$PROBE_NAMESPACE" -o jsonpath='{.metadata.uid}') || exit 1
test "$CURRENT_PROBE_UID" = "$PROBE_UID" || exit 1
oc --request-timeout=30s exec -n "$PROBE_NAMESPACE" "$PROBE_NAME" -c check -- getent hosts "$MIRROR_DNS_NAME" >/dev/null 2>&1 || exit 1
HTTP_CODE=$(oc --request-timeout=30s exec -n "$PROBE_NAMESPACE" "$PROBE_NAME" -c check -- curl --connect-timeout 10 --max-time 30 --cacert "$PROBE_CA_FILE" -sS -o /dev/null -w '%{http_code}' "https://${MIRROR_HOST:?}/v2/") || exit 1
case "$HTTP_CODE" in 200|401) : ;; *) printf 'FAIL probe-registry-transport\n' >&2; exit 1 ;; esac
```

**Why:** DNS and trusted transport from this fixture are not image-pull authorization or proof that a different importer has the same mounts, CA, egress or credentials. Inspect scheduling/readiness failures under the private owner policy. On success **or failure**, the owner removes only this recorded Pod using a reviewed server-enforced UID delete precondition; no unguarded name-only deletion, namespace deletion or adopted-resource cleanup is prescribed here. Do not claim automated cleanup: this template leaves that separately authorized identity-bound step with the owner.

### 3.3 Trust and authentication correction — unresolved consumer mapping

> [!WARNING]
> **Q-0003 is unresolved.** The removed reference uses `proxy/cluster.spec.trustedCA`; this branch describes `image.config.openshift.io/cluster.spec.additionalTrustedCA.name`. Neither text establishes a single qualified CA-delivery contract for both CRI-O node pulls and CDI importer HTTP clients. Do not infer equivalence, pick one as a fallback, patch either reference, or disable TLS to pass these diagnostics. The site/product owners must approve the exact consumer, object/field/namespace, public CA material and current reconciliation behavior first.

Once that contract is approved, the existing change owner performs only the reviewed bounded trust/authentication repair. Preserve unrelated CA/auth entries; protect ConfigMap/Secret and reference writes with server-enforced version/identity preconditions. A conflict requires a fresh read, merge and review, never force ownership or a stale payload with a newer version. No CA/proxy mutation command or insecure default is selected by this receiving patch. Reuse §2's affected-pool observation for the actual approved change; do not reapply generated mirroring policies here or replace it with an unqualified all-pools wait.

For an unauthorized result, distinguish transport challenge from an authenticated selected-image pull. Review the approved exact mirror-read binding privately; do not print Secret bodies or treat an auth key's presence as success. Missing manifest/blob/repository or failed redirection returns the exact selected reference and original lineage to the mirror workflow. DNS, trust and authentication stay with this prerequisite owner. Recheck the relevant actual consumer after owner correction; no blanket `PASS registry` or future-consumer readiness is inferred from a generic probe.

## 4. Select providers and record production contracts

These are **installation selections**, not seven invented Helm values. Persist the original names for the downstream consumer; parse the selection file as data, never source it into a shell.

| Selection field | Allowed value and chart relationship |
| --- | --- |
| `profile` | `core-vmaas`; no independent Helm key |
| `enable_vmaas` | `true`; must equal `global.services.vmaas.enabled` |
| `with_lvms` | Explicit boolean; true installs LVMS later, only with VMaaS; not an `osac` chart key |
| `with_metallb` | Explicit boolean; true installs MetalLB later, only with VMaaS; not an `osac` chart key |
| `kafka_provider` | `external` or `in-cluster` for Fulfillment Kafka; `kafka.enabled` false or true respectively. Neither option disables mandatory metering or its same-cluster Strimzi User/Topic Operators; see §4.1 |
| `storage_class` | Approved dynamic class; not a global per-PVC Helm override |
| `LOADBALANCER_PROVIDER` | `existing` with `with_metallb=false`, or `metallb` with `with_metallb=true`; protected site input |

For `core-vmaas`, set `global.services.vmaas.enabled=true`, `global.services.caas.enabled=false`, `global.services.bmaas.enabled=false` and `global.services.maas.enabled=false`. Mirroring optional packages does not authorize consuming disks or installing another load-balancer provider.

| Production dependency | Required private contract and readiness |
| --- | --- |
| PostgreSQL | Approved host/port/database, TLS CA and client identity, backup/restore owner evidence; authenticated temporary-table test returns count `1` |
| Database URL | Released shape: `postgres://<user>@<host>:5432/<database>?sslmode=verify-full&sslrootcert=<mounted-ca>&sslcert=<mounted-cert>&sslkey=<mounted-key>`; actual paths from render |
| Database consumers | `dbInit.host`, `service.database.connection[]`; URL Secret key `url`; exact mounted keys/names come from rendered consumers |
| External Kafka | Fulfillment bootstrap **and advertised broker** addresses, canonical TLS/SASL/ACL completion, credential and CA references; `service.kafka.connection[]` and `service.certs.caBundle`. Skipping its broker installation does not skip the separate metering Strimzi requirement. |
| In-cluster Kafka | Intended Fulfillment `osac-kafka` namespace/cluster, storage selection and mirror-resident operand images; broker/user/ACL checks deferred to `operators.md`, never reported passed early. Mandatory metering capability is an additional post-setup requirement under §4.1. |
| Mandatory metering | For every profile, an approved same-cluster Strimzi User/Topic Operator capability, actual metering coordinates/RBAC/client inputs, stable deployment identity and database configuration from the canonical metering guide; AMQ Streams is the accepted production provider, with the per-site coordinates/RBAC/client inputs owner-approved. Run §4.1 only after provider setup, before Helm; no provider or namespace default is selected here. |
| Vault/OpenBao | Approved HTTPS `service.vault.endpoint`, namespace/mount/role/issuer/audience and Secret/CA references from the canonical secrets guide |
| Production identity | Approved exact HTTPS issuer/hosts; discovery issuer equality, authorization/token/JWKS endpoints and nonempty signing keys; approved client/role evidence |
| Dynamic storage | Existing provider: actual bound PVC **and consuming workload write/read**; LVMS selected: device approval now, live provider test in `operators.md` |
| LoadBalancer | Existing provider: allocation plus client traffic from required networks; MetalLB selected: approved non-overlapping pool now, live test in `operators.md` |

No passwords, tokens, private keys, or credential-bearing URLs belong in selection/completion files. Endpoint identities stay private. Verify expected Secret **keys**, not merely nonempty Secret data. Do not pre-create OSAC-chart-owned database URL Secrets or Certificate outputs; external PostgreSQL does not disable those chart writers or the db-init contract.

Check selection consistency and applicable production contracts:

Record the provider selections and each applicable canonical check result separately. Only the explicit in-cluster Kafka/LVMS/MetalLB live gates may be deferred to `operators.md`; external dependencies must already pass their canonical contracts. Deferred is not ready, and file existence alone is not owner verification. Storage Pending/WaitForFirstConsumer is not successful provisioning.

Check identity without sending credentials to unapproved endpoints:

Record each applicable canonical identity check separately; a single observation does not establish the complete identity-service contract. Approve HTTPS scheme and exact hosts before discovery/JWKS requests or credential POST; reject userinfo, unexpected query/fragment and redirects. Match the same approved issuer across the OSAC clients and Vault contract. Missing roles/claims return to the identity/service owner, not a demonstration fixture.

### 4.1 Mandatory metering provider checkpoint

Metering is a mandatory shared Core component in the OSAC **0.6.0** Core + VMaaS profile. AMQ Streams (Strimzi) is therefore a **mandatory prerequisite for OSAC installation**: the `osac-metering` subchart is an unconditional chart dependency (no `condition` key in `Chart.yaml`) and always renders a `KafkaUser` CR (`kafka.strimzi.io/v1`, SCRAM-SHA-512) and two `KafkaTopic` CRs (`kafka.strimzi.io/v1` — `osac.metering.inference` and its dead-letter topic, 3 partitions, 1 replica, 30-day retention). There is no `metering.enabled` toggle — metering is always active. Without a running Strimzi Entity Operator, the `KafkaUser` and `KafkaTopic` CRs sit unreconciled and metering fails silently. `kafka_provider` and `kafka.enabled` select the Fulfillment Kafka path; `external`/`false` does not suppress metering's `KafkaUser`/`KafkaTopic` resources or its required same-cluster Strimzi User Operator and Topic Operator. Use the [canonical metering configuration](../kafka-configuration.md#metering); Fulfillment credentials do not configure metering.

> **Resolved — production Strimzi/metering provider (formerly Q-0012): AMQ Streams is the accepted production Kafka provider for OSAC.** Do not substitute an unapproved provider or adopt a temporary configuration to pass the checkpoint. For each deployment, the Kafka/platform owners still approve the actual metering broker/cluster coordinates, same-cluster User/Topic Operator ownership and watch scope, served `kafka.strimzi.io/v1` APIs, credential-access RBAC, CA/authentication and availability/retention/recovery contract; those site bindings are per-deployment approvals, not an open product decision. For the reference AMQ Streams installation, retain channel `stable`, Manual approval and the exact resolved-release compatibility review in `operators.md`; a running Pod or floating channel alone is not that review.

This checkpoint does not create a Namespace, OperatorGroup, Subscription or broker and does not approve an InstallPlan. Record the required provider during prerequisite selection. [Operators §2](operators.md#2-install-the-selected-operators) owns the one authorized install/adopt and Manual approval path. After that provider is installed or approved for adoption, confirm the current served `v1` APIs, actual watched namespaces and credential access for the selected metering broker; then run the bounded role observations below before Helm.

**What OSAC metering expects from the Kafka cluster.** The chart defaults assume TLS + SCRAM-SHA-512; verify the Kafka cluster configuration is compatible:

- TLS enabled — the metering deployment mounts a CA bundle through
  `KAFKA_TLS_CA_CERT`. The selected bundle must include the CA that issued the
  Kafka listener certificate (the Strimzi cluster CA when it issued the
  listener); the shared OSAC CA is not sufficient on its own. See
  `metering.certs.caBundle.configMap` in the canonical metering configuration.
- SCRAM-SHA-512 authentication — the chart creates a `KafkaUser` with this mechanism; the metering deployment reads `KAFKA_SASL_USERNAME` and `KAFKA_SASL_PASSWORD_FILE`.
- Two topics reconciled by the Topic Operator — `osac.metering.inference` and its dead-letter topic.

If the Kafka cluster uses a different authentication mechanism or does not support SCRAM-SHA-512, adjust the cluster accordingly; there is no metering opt-out.

> Recorded reference evidence (prerequisite installation, 2026-10-31, deviations.md #3): the reference disconnected deployment installed `amqstreams.v3.2.2-5` on channel `stable` in namespace `osac-kafka` with OwnNamespace scope, a mirrored CatalogSource that retained the `redhat-operators` name, and resourceVersion-preconditioned InstallPlan approval. That historical record does not pin the current CSV or qualify a different site.

**Ordering:** declare this required capability during prerequisite selection, but run the live observations below only **after** the chosen AMQ Streams/Strimzi provider has been installed or owner-approved for adoption through operator setup, and **before** the OSAC Helm install. The in-cluster Kafka live-gate deferral above includes this mandatory Strimzi capability even when Fulfillment Kafka is external; the external Fulfillment service must still satisfy its own earlier canonical contract. A deferred metering check is required-post-setup, not ready or skipped. Do not require future metering `KafkaUser`/`KafkaTopic` objects, credential-copy outputs or an OSAC workload to perform this checkpoint; those generated objects stay owned by the OSAC Helm release. `installation.md` §2 calls this checkpoint after preparation.

In the same approved Kubernetes cluster as OSAC, have the provider owner resolve the exact current Pod name, namespace, UID and container for **each** operator role from the approved current workload/ownership and watch-scope contract. The two roles may share a Pod; do not require two separate Deployments. The `METERING_USER_OPERATOR_*` and `METERING_TOPIC_OPERATOR_*` parameters below are protected diagnostic inputs, not Helm values. Do not select a first list item, match a name substring or substitute an arbitrary healthy container. Until those site bindings are approved, stop the dependent Helm installation; filling parameter names is not provider approval.

```bash
set -o pipefail
oc --request-timeout=30s get pod "${METERING_USER_OPERATOR_POD:?Resolve the approved User Operator Pod}" -n "${METERING_USER_OPERATOR_NAMESPACE:?}" -o json | jq -e --arg uid "${METERING_USER_OPERATOR_POD_UID:?}" --arg container "${METERING_USER_OPERATOR_CONTAINER:?}" '(.metadata.uid == $uid) and (.metadata.deletionTimestamp == null) and (.status.phase == "Running") and any(.spec.containers[]?; .name == $container) and any(.status.containerStatuses[]?; .name == $container and .ready == true and (.state.running | type == "object"))' || exit 1
oc --request-timeout=30s get pod "${METERING_TOPIC_OPERATOR_POD:?Resolve the approved Topic Operator Pod}" -n "${METERING_TOPIC_OPERATOR_NAMESPACE:?}" -o json | jq -e --arg uid "${METERING_TOPIC_OPERATOR_POD_UID:?}" --arg container "${METERING_TOPIC_OPERATOR_CONTAINER:?}" '(.metadata.uid == $uid) and (.metadata.deletionTimestamp == null) and (.status.phase == "Running") and any(.spec.containers[]?; .name == $container) and any(.status.containerStatuses[]?; .name == $container and .ready == true and (.state.running | type == "object"))' || exit 1
```

Expected local result for each independent read: `true` and exit status zero. Missing inputs, failed/denied API reads, a changed UID, a terminating/non-Running Pod or a missing/non-ready/non-running selected container stop the dependent install; use the responsible provider owner, not a public fallback, broader permissions or automatic InstallPlan approval. Keep only approved per-check metadata outside protected runtime context.

**Why:** these observations establish only that the owner-qualified User and Topic Operator containers are currently running/ready in the intended cluster. They do not prove watch-scope correctness, successful user/topic reconciliation, broker authentication, metering collection or reporting. Keep the site's owner/API/RBAC/client contract separate, re-review replacement Pods after rescheduling, and complete actual functional metering acceptance in `installation.md` §7.2 after OSAC installation; separate reads are not a locked snapshot.

## 5. Prepare the release chart and values

The chart-delivery path is a controlled connected workstation/bastion with approved tunnel/VPN access to the disconnected API. Pull the published OCI chart there; do not use a repository checkout as the release artifact, push the chart into Quay Mirror, or assume oc-mirror v2 mirrors it. Cluster workloads must not fetch public registries or GitHub. Use a fresh chart staging directory; verify/adopt an existing approved chart instead of overwriting it on retry.

```bash
helm pull oci://ghcr.io/osac-project/charts/osac --version 0.6.0 --untar --untardir .
```

Expected: successful pull and extracted `osac/` chart. Registry login is not required for this public chart.

```bash
yq -e '.version == "0.6.0"' osac/Chart.yaml
```

Expected local result: `true`. **Chart acceptance:** Before rendering or handoff, require successful signature verification of the pulled chart's exact OCI digest and approved OSAC publisher identity per the [repository chart-signature guidance](https://github.com/osac-project/osac/blob/37a47700819b4a1e4e51057dd503630f05a426e2/README.md). Retain the verified digest/result in existing private integrity state, bound to the complete chart/dependency contents actually used. A version match or local checksum alone is insufficient; failed verification or changed/unbound chart contents block use.

```bash
helm show values ./osac
```

Expected local result: released defaults. Initialize the protected `VALUES_FILE` only when absent, using a no-clobber workflow; never truncate an existing approved file. Edit values through the canonical contracts; subsequent corrections modify values, not rendered manifests.

| Values delta | OSAC 0.6.0 requirement |
| --- | --- |
| `cliImage`, `aap.bootstrap.cliImage` | Merge `{cliImage: "<approved-mirror-cli-ref>", aap: {bootstrap: {cliImage: "<approved-mirror-cli-ref>"}}}` into protected `$VALUES_FILE`, preserving other `aap` keys; these independent settings otherwise retain Origin `4.20.0` defaults. Do not rely on a root-only or transient `--set` override. |
| CLI-specific acceptance before Helm | Review each rendered CLI consumer and its exact mirror lineage/availability; perform a fresh cluster pull and non-mutating required-tool smoke test in an approved existing probe context. Pull success alone does not prove script compatibility. |
| CLI failure | Unpullable images block hook startup; missing/incompatible tools fail bootstrap/token scripts and can block or time out Helm hooks. Stop on failed preflight, correct approved values or the mirror/tool contract, then rerun both gates; do not bypass hooks. |
| `aap.configAsCode.eeImage`, component images | Exact selected-chart references plus proven mirrored content; never derive component versions from umbrella version |
| `aap.configAsCode.projectGitUri`, `projectGitBranch` | [aap-git-source.md](aap-git-source.md) supplies the internal full-monorepo handoff and exact commit from the actual chart; mirroring the EE does not deliver Git content |
| `service.database.connection[]`, `service.kafka.connection[]`, `service.vault.*` | Preserve canonical structured sources, Secret keys, CA references and rendered ownership |
| `service.auth.controllerCredentials[]`, `service.idp.credentials[]`, `ui.auth.serviceAccount.credentialsSecret` | Governed per-consumer identity references; no invented operator OIDC credential array |
| Storage | Canonical default StorageClass behavior; explicit selection does not imply every PVC consumes a new `storage_class` value |
| Image redirection | Retain released upstream references where correct IDMS/ITMS applies; no `global.imageRegistry` key exists |

For this Core + VMaaS procedure, set these three keys under `global.networking` in the protected `values-osac.yaml` referenced by `$VALUES_FILE`. Replace any copied sample settings for these keys and preserve the other values. Helm uses the settings in this file over its chart defaults.

```yaml
global:
  networking:
    provisioningEnabled: false
    k8sManager: cudn_evpn
    fabricManager: "<site-fabric-manager-registration>"
```

Before linting, replace the placeholder with a name accepted by the RC.5 chart that matches the site's Fabric Manager registration ConfigMap. Keep that name in the protected file. When adapting the supplied example, retain `aap.instanceGroups.networkFulfillment.enabled=false`, which the chart accepts with provisioning off.

Set this mode at first installation. It turns off OSAC network provisioning jobs while `global.services.vmaas.enabled` stays `true`. Verify live VM and network behavior during deployment acceptance. Use the same complete `$VALUES_FILE` for linting, rendering, and installation.

Create or adopt `$OSAC_NAMESPACE` and wait for it to be Active before rendering;
the render-time preflight and the namespace-scoped release resources require it.

```bash
oc get namespace "$OSAC_NAMESPACE" -o name >/dev/null 2>&1 ||
  oc create namespace "$OSAC_NAMESPACE"
oc wait namespace/"$OSAC_NAMESPACE" \
  --for=jsonpath='{.status.phase}'=Active --timeout=2m
```

For an adopted namespace, record its owner and existing labels/annotations; do
not overwrite them.

```bash
helm lint ./osac --values "$VALUES_FILE"
```

Expected: no lint errors.

```bash
helm template osac ./osac --namespace "$OSAC_NAMESPACE" --values "$VALUES_FILE" > rendered-osac.yaml
```

Expected: protected nonempty render. Do not require global server-side dry-run: operator APIs/webhooks do not yet exist, and the OSAC installation adds additional CRDs.

Review the rendered consumers against the selected services and approved values, including unresolved placeholders and embedded credentials, and record those observations separately. Review normal containers, sidecars and init containers; retain the separate selected-bundle/CSV image review in §2, because the OSAC render and a `RELATED_IMAGE` environment-variable listing do not by themselves enumerate every operator deployment image. Stop the dependent step on an unresolved placeholder, embedded credential or selected-consumer mismatch. Use the mirror handoff's selected inventory, intended tag/ITMS or digest/IDMS mappings and exact mirror references when reviewing each image. Return an observed missing image, mapping discrepancy or unavailable destination to the mirror owner with the exact reference; a render or registry-prefix observation does not certify exhaustive inventory, policy specificity, availability or provenance. Retain the shared Core IDMS and ITMS `NeverContactSource` requirement. The CDI import path remains a separate VMaaS acceptance gate. Record each direct-mirror override, including CLI, with its approved original and mirror references in the private inputs. These narrower observations do not waive approved image/source provenance or mirror-only requirements.

## 6. Handoff and worked flow

Review the individual check results and outstanding work with the change owner. Retain the existing private inputs and keep allowlisted check metadata separate; do not turn them into an installation-wide success receipt or require an atomic generation marker. A failure or interruption can leave work and records incomplete: record what was observed, stop the dependent step and recheck live state before resuming. A past record is not continuing readiness or authorization.

| Artifact | Consumer and boundary |
| --- | --- |
| `prerequisite-selection.env` | Protected, data-only selections; retain explicit fields and consistent approved inputs |
| `prereqs-completion.txt` | Private `profile`, `enable_vmaas`, `with_lvms`, `with_metallb`, `kafka_provider`, `storage_class`, `chart_version=0.6.0`, original `values_sha256` |
| `prereqs-artifacts.sha256` and private input state | Retain the original values/render, approved chart identity and protected `OSAC_CHART_DIR` path (consume unchanged in `aap-git-source.md`), plus mirror-workflow lineage and owner/resource references for review and resume, not audit export. A checksum comparison observes local bytes against an already approved record; it is not provenance, live-readiness or cross-resource consistency proof. |
| Fresh prerequisite audit directory | Only schema-versioned allowlisted outcomes, timestamp, release/selections and approved configuration checksums; never endpoints, raw logs, source paths, credential-derived hashes or private input files |

For Core + VMaaS with enterprise storage/network and external Kafka, select `core-vmaas`, `enable_vmaas=true`, both `with_*` fields false, the approved storage class, and `kafka_provider=external`. The administrator sees each fixed gate result and retains exact private bindings; the record agrees with values before `operators.md` begins.

If the workload PVC cannot bind or write, record the failed storage observation and stop its dependent work; do not mark that check successful. The storage owner corrects the existing provider, or approves an explicit with-LVMS selection change and its deferred live test. Regenerate affected selection/render checks; never install both providers opportunistically. If a rendered image is missing, return to the mirror workflow's same lineage rather than substituting a public image. If another administrator changes trust/pull credentials, the stale write must fail and be re-reviewed.

Remove only this run's approved temporary objects using recorded UID/ownership preconditions; never delete a shared namespace or adopted resource. Retain private runtime inputs through the OSAC installation and acceptance window, then dispose under the site's secret-media policy. Continue to [AAP Git source handoff](aap-git-source.md) with the reviewed prerequisite handoff, then to [operators and shared infrastructure](operators.md) with its validated Git handoff; deliberate later values edits preserve the original prerequisite digest and require a new approved checkpoint, not an overwritten past record.

### Secret-key acceptance reference

| Consumer | Required released key contract |
| --- | --- |
| Cluster registry authentication | `openshift-config/pull-secret`: `.dockerconfigjson`; exact mirror entry validated privately |
| PostgreSQL connection | URL source key `url`; client TLS mount keys and producer ownership resolved from the actual render |
| Default Kafka connection | `fulfillment-service-kafka`: `brokers`, `user`, `password`; external sources may remap keys through the canonical structured connection contract |
| Distributed trust | `ca-bundle` ConfigMap key `bundle.pem`; full approved certificate-set verification belongs to `operators.md` |
| AAP license | Selected manifest Secret key `license.zip`; prepared/verified in `operators.md`, not a prerequisite to catalog visibility |

This table describes consumers, not permission to create their inputs now. Final in-cluster Kafka credentials and database Certificate/Secret outputs remain owned by the OSAC Helm release; adopt or prepare only the separately governed prerequisite inputs identified by the rendered ownership contract.
