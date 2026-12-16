# Prepare OSAC Operators and Shared Infrastructure

- [Prepare OSAC Operators and Shared Infrastructure](#prepare-osac-operators-and-shared-infrastructure)
  - [1. Entry Contract](#1-entry-contract)
    - [Private state and safe records](#private-state-and-safe-records)
    - [Resume](#resume)
  - [2. Install the Selected Operators](#2-install-the-selected-operators)
    - [One OLM pattern](#one-olm-pattern)
      - [Install the Selected OLM Operators](#install-the-selected-olm-operators)
    - [Namespace preparation](#namespace-preparation)
    - [Operator acceptance prerequisites](#operator-acceptance-prerequisites)
  - [3. Shared Certificates, Trust and Credentials](#3-shared-certificates-trust-and-credentials)
    - [Dependency order](#dependency-order)
    - [cert-manager initialization](#cert-manager-initialization)
    - [trust-manager release contract](#trust-manager-release-contract)
    - [Issuer and trust distribution](#issuer-and-trust-distribution)
    - [Runtime Secret and ConfigMap contracts](#runtime-secret-and-configmap-contracts)
  - [4. Production Services and AAP Inputs](#4-production-services-and-aap-inputs)
    - [Identity, PostgreSQL and Vault/OpenBao](#identity-postgresql-and-vaultopenbao)
    - [Kafka](#kafka)
    - [AAP Git source handoff](#aap-git-source-handoff)
    - [AAP instance boundary and production TLS](#aap-instance-boundary-and-production-tls)
    - [Known Limitation — AAP Communication Security](#known-limitation--aap-communication-security)
  - [5. VMaaS Operands](#5-vmaas-operands)
    - [LVMS](#lvms)
    - [MetalLB](#metallb)
    - [OpenShift Virtualization](#openshift-virtualization)
    - [CDI registry-consumer preparation](#cdi-registry-consumer-preparation)
  - [6. Completion, Troubleshooting and Day 2](#6-completion-troubleshooting-and-day-2)
    - [Seven responsibility outcomes](#seven-responsibility-outcomes)
    - [Worked flow and failure recovery](#worked-flow-and-failure-recovery)
    - [Day-2 boundaries](#day-2-boundaries)
    - [Existing-site DiskImage inventory — after OSAC installation](#existing-site-diskimage-inventory--after-osac-installation)

This is the operator and shared-infrastructure guide for OSAC **0.6.0**. Complete the [mirroring handoff](README.md), [installation prerequisites](prereqs.md) and [AAP Git source handoff](aap-git-source.md) first, in that order. This guide prepares the prerequisite installation; [installation.md](installation.md) owns the OSAC Helm release and post-install acceptance.

This procedure prepares Core + VMaaS, including the shared Core components. BMaaS and CaaS provisioning are outside this procedure. Mirroring an operator package does not select it for installation.

Use the [customer installation guide](../customer-install-guide.md) for OSAC configuration semantics and the [Helm deployment guide](../helm-deployment-guide.md) for component responsibilities. Their connected-cluster downloads, development fixtures and internal-chart installation commands are not the disconnected deployment procedure.

> Do not install the internal dependency or infrastructure charts. Use their release source only as reference. Production PostgreSQL, Keycloak and Vault/OpenBao remain customer-managed services.
>
> Validation in this guide is manual and evidence-based. The actual **0.6.0** chart, its schema, and the commands below are the validation surface; no companion toolkit is used.

## 1. Entry Contract

Continue in the protected administration context from `prereqs.md`. One change owner coordinates mutations across all administration hosts; local locks alone do not exclude a remote administrator.

Set `NS="$OSAC_NAMESPACE"` from the protected prerequisite value; `$NS` is the same release namespace, not an independent input.

| Input | Required value or contract |
| --- | --- |
| OSAC chart | Actual downloaded `osac` chart, version `0.6.0` |
| Release source | Approved checkout of `osac/v0.6.0`, with Git provenance |
| OSAC namespace | `$OSAC_NAMESPACE`, `osac` in examples; use the namespace bound by prerequisites |
| Values | Existing protected `values-osac.yaml`; never regenerate defaults over it |
| Selection | `profile`, `enable_vmaas`, `with_lvms`, `with_metallb`, `kafka_provider`, `storage_class` |
| Profile | `core-vmaas` with `enable_vmaas=true` and `global.services.vmaas.enabled=true` |
| Kafka | `external` or `in-cluster`; must agree with `kafka.enabled` |
| Other service tiers | `global.services.bmaas.enabled=false`, `global.services.caas.enabled=false`, `global.services.maas.enabled=false` |
| Optional providers | LVMS and MetalLB only when selected for VMaaS |
| `LOADBALANCER_PROVIDER` | Same protected site input as prerequisites: `existing` when `with_metallb=false`, `metallb` when `with_metallb=true`; MetalLB selection requires VMaaS |
| Catalog | `redhat-operators` in `openshift-marketplace`, from the mirror handoff |
| CLI images | Both `cliImage` and `aap.bootstrap.cliImage` from protected prerequisite values; exact mirror-resident references and script compatibility validated there |
| AAP EE | Effective `aap.configAsCode.eeImage` from released defaults plus site values |
| AAP Git handoff | Protected `aap-git-handoff.txt` from the installation prerequisites; same run/chart, returned internal URL, full source commit, auth/trust and egress confirmation |
| Private state | Same run identity, cluster UID, chart tree, selections and approved values checkpoint |
| Evidence record | Protected manual record of exact identities, inputs, observations, and pass/fail results |

The independent `cliImage` and `aap.bootstrap.cliImage` settings both default to `quay.io/openshift/origin-cli:4.20.0`; set and validate both through the prerequisite contract for the target OpenShift minor. Neither changing an image name nor reaching its registry establishes mirror coverage.

The AAP EE must support the selected Git/probe operations. Resolve and verify its exact image before any storage or source probe uses it.

**Entry review** — use the existing prerequisite record and approved post-Git values checkpoint to identify the intended selections, chart, namespace and cluster. Retain the original values digest and record each applicable input comparison separately; these observations do not bind live resources into one consistent snapshot. Consume the same-run Git handoff and recheck endpoint/ref readiness before resource creation. Missing inputs or unreviewed changes stop the dependent operation.

**Catalog gate** — compare exact source identity and image with the archived generated CatalogSource, not a hostname substring.

```bash
oc --request-timeout=30s get catalogsource redhat-operators -n openshift-marketplace -o json | jq -e --arg image "$EXPECTED_CATALOG_IMAGE" '.metadata.name == "redhat-operators" and .metadata.namespace == "openshift-marketplace" and .spec.image == $image and .status.connectionState.lastObservedState == "READY"'
```

Expected: `true`. `$EXPECTED_CATALOG_IMAGE` comes from the approved mirror-handoff artifact, including its tag or digest.

The mirroring workflow owns IDMS/ITMS, both generated catalog identities, signature evidence when platform releases are selected, and image availability. The prerequisites guide owns DNS, mirror trust, read-only pull credentials and MCP convergence. Return failures to that owning boundary; never enable an online catalog to bypass them.

### Private state and safe records

- Preserve the prerequisite output boundary: no tracing, terminal recording or raw-output collection, including on the source workstation and bastion.

- Keep values, renders, endpoint documents, CA material, credential input files, inventory and checkpoints private. Export only validated allowlisted audit metadata.

- Read expected command results below only in the approved private review context; they are not permission to export command output.

- Record fixed gate/service identifiers, UTC, bounded duration, exit status, and an enumerated failure class without arbitrary messages or private inputs.

- Never save Secret bodies, tokens, credential-derived hashes or third-party Job logs in audit evidence.

### Resume

Resume from the retained run, not a new directory. Review the recorded chart, cluster, namespace, prerequisite inputs and selections separately. Compare the local values bytes with the approved snapshot digest; that comparison restores input context, not a common live-resource snapshot.

A changed values digest requires private full-diff, fresh-render and image/Secret-contract review before an explicitly approved checkpoint update.

Missing/corrupt state is not authorization to initialize over it. A valid checkpoint restores context only: recheck live readiness and ownership before continuing the first unverified stage.

## 2. Install the Selected Operators

### One OLM pattern

Use the [OpenShift operator installation procedure](https://docs.redhat.com/en/documentation/openshift_container_platform/4.22/html/operators/user-tasks). Apply this pattern once per selected OLM row below; do not duplicate it for each product.

1. Inspect existing Namespace, OperatorGroup and Subscription ownership. Adopt only an owner-approved compatible installation; do not create a competing OperatorGroup or use force-conflict takeover.

2. Verify the package, channel and any explicit CSV pin in the approved mirrored catalog. Record the resolved CSV where no fixed pin is specified.

3. Create or adopt the Namespace with the exact product-specific metadata in [Namespace preparation](#namespace-preparation), then the correctly scoped OperatorGroup; server-validate the Subscription before applying it.

4. For Manual approval, follow that exact Subscription's `status.installPlanRef`. Review every dependency CSV, bundle and image against the mirrored inventory. Before approval or acceptance of an adopted installation, satisfy the AAP security and selected AMQ compatibility prerequisites below.

5. Approve only the reviewed plan using server-enforced UID/resourceVersion preconditions. Preserve the original reviewed UID through all later reads and waits; a name alone is insufficient.

6. Require that same plan to reach `Complete`, then its intended installed CSV to reach `Succeeded`, followed by the APIs required to be served and operand gates.

7. An already completed adopted Manual plan is recorded and verified, not approved again. A different plan at final acceptance stays unapproved pending a separate lifecycle review.

All OLM rows use `source: redhat-operators` and `sourceNamespace: openshift-marketplace`. `startingCSV` is an initial selection, not a permanent upgrade lock.

#### Install the Selected OLM Operators

| Operator | Namespace | Channel | CSV Pin | Approval Strategy | CatalogSource | Notes |
| --- | --- | --- | --- | --- | --- | --- |
| cert-manager | `cert-manager-operator` | `stable-v1` | None specified; record resolved CSV | Automatic | `redhat-operators` | Package/Subscription `openshift-cert-manager-operator`; use the recommended AllNamespaces installation mode for cert-manager Operator 1.15.0 and later; see the scope note below |
| MetalLB | `metallb-system` | `stable` | None specified; record resolved CSV | Automatic | `redhat-operators` | Package/Subscription `metallb-operator`; OwnNamespace; only with MetalLB |
| LVMS | `openshift-storage` | `stable-<cluster-major.minor>` | None specified; record resolved CSV | Automatic | `redhat-operators` | Package/Subscription `lvms-operator`; OwnNamespace; only with LVMS |
| AMQ Streams | `osac-kafka` (reference; actual namespace provider-defined) | `stable` | No `startingCSV` in the reference; review resolved CSV | Manual for a new reference install | `redhat-operators` | Package/Subscription `amq-streams`; OwnNamespace reference; required metering capability in both Fulfillment Kafka modes |
| AAP | `ansible-aap` | `stable-2.6-cluster-scoped` | `aap-operator.v2.6.0-0.1787258256` | Manual, exact pin | `redhat-operators` | Package `ansible-automation-platform-operator`; Subscription `dev-ansible-automation-platform`; AllNamespaces |
| OpenShift Virtualization / VMaaS | `openshift-cnv` | `stable` | None specified; record resolved CSV | Automatic | `redhat-operators` | Package/Subscription `kubevirt-hyperconverged`; OperatorGroup `kubevirt-hyperconverged-group` with `spec.targetNamespaces: [openshift-cnv]`; OwnNamespace; VMaaS only |

> trust-manager is a required non-OLM runtime — see §3 "trust-manager release contract" below.

### Namespace preparation

Create or adopt the OSAC release namespace before preparing the release trust
ConfigMap, prerequisite Secrets or any operator namespace block. The render-time
preflight requires the namespace to exist before Helm renders;
`--create-namespace` alone is too late.

```bash
oc get namespace "$OSAC_NAMESPACE" -o name >/dev/null 2>&1 ||
  oc create namespace "$OSAC_NAMESPACE"
oc wait namespace/"$OSAC_NAMESPACE" \
  --for=jsonpath='{.status.phase}'=Active --timeout=2m
```

For an adopted namespace, record its owner and existing labels/annotations; do
not overwrite them.

Before installing each selected operator, run only its namespace block below after the ownership review in the OLM pattern. The product-specific labels and annotations match the Namespace templates under `osac-installer/charts/osac-deps/templates/` at [`osac/v0.6.0`](https://github.com/osac-project/osac/tree/osac/v0.6.0/osac-installer/charts/osac-deps/templates). These are explicit administrator-managed resources, not an instruction to install the `osac-deps` or `osac-infra` Helm charts. Do not copy the common Helm release-tracking labels from `osac-deps.labels` onto these manually managed namespaces.

| Product | Namespace | Product-specific labels | Product-specific annotations | Release template |
| --- | --- | --- | --- | --- |
| OpenShift Virtualization / VMaaS | `openshift-cnv` | `openshift.io/cluster-monitoring: "true"` | `workload.openshift.io/allowed: management` | `cnv.yaml` |
| MetalLB | `metallb-system` | `openshift.io/cluster-monitoring: "true"` | `workload.openshift.io/allowed: management` | `metallb.yaml` |
| AAP | `ansible-aap` | `openshift.io/cluster-monitoring: "true"` | None | `aap.yaml` |
| LVMS | `openshift-storage` | `openshift.io/cluster-monitoring: "true"` | None | `lvms.yaml` |
| cert-manager operator | `cert-manager-operator` | None | None | `cert-manager.yaml` |
| cert-manager operands | `cert-manager` | None | None | `cert-manager.yaml` |
| AMQ Streams | `osac-kafka` | None | None | `amq-streams.yaml` |

Do not propagate the monitoring label or management annotation to other rows. For an adopted namespace, compare these product-specific keys with the table and obtain owner approval before reconciling any difference; `oc apply` does not remove existing extra metadata. Kubernetes-added labels are outside this comparison. Stop on any failed command before installing the operator or its operands.

**OpenShift Virtualization — VMaaS only:**

```bash
oc create namespace openshift-cnv --dry-run=client -o yaml | oc apply -f -
oc label namespace openshift-cnv openshift.io/cluster-monitoring='true' --overwrite
oc annotate namespace openshift-cnv workload.openshift.io/allowed=management --overwrite
```

**MetalLB — only when selected:**

```bash
oc create namespace metallb-system --dry-run=client -o yaml | oc apply -f -
oc label namespace metallb-system openshift.io/cluster-monitoring='true' --overwrite
oc annotate namespace metallb-system workload.openshift.io/allowed=management --overwrite
```

**AAP:**

```bash
oc create namespace ansible-aap --dry-run=client -o yaml | oc apply -f -
oc label namespace ansible-aap openshift.io/cluster-monitoring='true' --overwrite
```

**LVMS — only when selected:**

```bash
oc create namespace openshift-storage --dry-run=client -o yaml | oc apply -f -
oc label namespace openshift-storage openshift.io/cluster-monitoring='true' --overwrite
```

**cert-manager — operator and operand namespaces:**

```bash
oc create namespace cert-manager-operator --dry-run=client -o yaml | oc apply -f -
oc create namespace cert-manager --dry-run=client -o yaml | oc apply -f -
```

**AMQ Streams — new reference namespace, for either Fulfillment Kafka mode:**

```bash
oc create namespace osac-kafka --dry-run=client -o yaml | oc apply -f -
```

trust-manager reuses the `cert-manager` namespace prepared above. The upstream release chart rendered in the trust-manager release contract below declares no Namespace; do not create a separate trust-manager namespace or add product-specific metadata for it.

### Operator acceptance prerequisites

> **CVE-2026-75884:** This AAP CSV is the last release before the CVE fix; the pin is accepted as source-correct for OSAC 0.6.0.
> Source correctness is not security approval. No automatic pin change is authorized; monitor for a patched CSV.

**AAP security prerequisite** — before approving its Manual plan or accepting an adopted installation, require a recorded security-owner disposition in protected runtime evidence. Continuing with this pin requires an explicit, acknowledged risk-acceptance exception for CVE-2026-75884, bound to the exact CSV, reviewed bundle/image digests and verified CSV-to-image mapping. Missing, denied or deferred authorization blocks approval and acceptance; a patch decision returns to the release/security owners rather than silently changing the pin. Recheck this authorization and mapping at final acceptance; this guide does not grant an exception.

**AMQ compatibility prerequisite — all profiles.** Before approving a new Manual plan or accepting an adopted provider, the operator and Kafka owners record the exact mirrored catalog, resolved AMQ CSV/bundle, supported OLM installation mode, and actual User/Topic Operator watch namespaces and credential-access RBAC for the target metering broker. The reference `osac-deps` installation has an OperatorGroup in `osac-kafka` with `spec.targetNamespaces: [osac-kafka]` (OwnNamespace), an `amq-streams` Subscription in the same namespace on `stable`, Manual approval, and no `startingCSV`. Use this reference only if the selected CSV and actual site layout support it. Do not assume AllNamespaces or change a compatible adopted provider to match the example. Use the single [OLM procedure above](#one-olm-pattern); only its authorized owner approves the reviewed plan. A floating channel is not compatibility evidence.

With external Fulfillment Kafka, Core + VMaaS still requires cert-manager, AAP, standalone trust-manager and the approved AMQ Streams provider for metering. Adopt compatible installations rather than installing duplicates. MCE is not installed by this guide. The VMaaS product identity here is the source's OpenShift Virtualization/CNV, not multicluster engine.

For AllNamespaces, use an OperatorGroup with `spec: {}` and no `spec.targetNamespaces` restriction. For OwnNamespace, `spec.targetNamespaces` contains exactly the installation namespace. For cert-manager Operator 1.15.0 and later, follow the product-recommended AllNamespaces installation path in `cert-manager-operator`. The OwnNamespace setting in the internal `osac-deps` reference is an OLM installation-mode difference; do not describe it as proof that cert-manager cannot issue or manage certificates cluster-wide. Reuse an owner-approved compatible existing OperatorGroup; do not create a competing group or change an existing installation's scope without its owner's reviewed migration procedure.

**Package gate** — set `$PACKAGE`, `$CHANNEL` and `$CSV_PIN` from the product row. This observation checks package/channel visibility in the intended mirrored catalog, not whether a moving channel head equals the selected initial CSV.

```bash
(set -o pipefail; oc --request-timeout=30s get packagemanifest "${PACKAGE:?Set the selected package}" -n openshift-marketplace -o json | jq -e --arg package "$PACKAGE" --arg channel "${CHANNEL:?Set the selected channel}" '.metadata.name == $package and .status.catalogSource == "redhat-operators" and .status.catalogSourceNamespace == "openshift-marketplace" and any(.status.channels[]?; .name == $channel)') || exit 1
```

Expected: `true`. For AAP, a later channel head is not by itself a failure. The approved `aap-operator.v2.6.0-0.1787258256` bundle and its required images must still be available in the approved catalog/mirror. Set that exact `startingCSV` and `installPlanApproval: Manual`, review the complete referenced InstallPlan and current security disposition, and approve only the reviewed plan under the existing identity/precondition rules.

**Manual-plan gate** — use the frozen, reviewed plan UID, CSV set, bundle set, and Subscription specification from private inputs, including the AAP security authorization/verified mapping and the AMQ resolved-CSV/v1 compatibility decision above. Missing authorization, mapping, or selected compatibility evidence blocks approval and acceptance. This gate performs no approval or mutation.

**AAP installed-pin observation — after the approved plan completes:** set `$SUB=dev-ansible-automation-platform`, `$OPERATOR_NAMESPACE=ansible-aap` and `$CSV_PIN=aap-operator.v2.6.0-0.1787258256` from the reviewed product row. Check that the intended Subscription remains Manual, retains that `startingCSV`, and reports the same exact `status.installedCSV`:

```bash
(set -o pipefail; oc --request-timeout=30s get subscription "${SUB:?Set the reviewed Subscription}" -n "${OPERATOR_NAMESPACE:?Set the reviewed operator namespace}" -o json | jq -e --arg sub "$SUB" --arg ns "$OPERATOR_NAMESPACE" --arg pin "${CSV_PIN:?Set the approved AAP pin}" '.metadata.name == $sub and .metadata.namespace == $ns and .spec.name == "ansible-automation-platform-operator" and .spec.channel == "stable-2.6-cluster-scoped" and .spec.source == "redhat-operators" and .spec.sourceNamespace == "openshift-marketplace" and .spec.installPlanApproval == "Manual" and .spec.startingCSV == $pin and .status.installedCSV == $pin') || exit 1
```

Expected: `true`. A missing/different installed CSV fails this observation even when the channel head is newer.

**CSV gate** — `$CSV` is the intended CSV identified by the reviewed Subscription in `$OPERATOR_NAMESPACE`.

```bash
(set -o pipefail; oc --request-timeout=30s get csv "${CSV:?Set the intended installed CSV}" -n "${OPERATOR_NAMESPACE:?Set the reviewed operator namespace}" -o json | jq -e '.status.phase == "Succeeded"') || exit 1
```

Expected: `true`. Also require the Subscription to identify this intended CSV; a copied CSV elsewhere is not evidence.

**AAP related-image inspection** — use the same recorded `$CSV` and `$OPERATOR_NAMESPACE`, not a namespace-wide grep or a guessed AAP namespace. First satisfy the existing CSV/API and Subscription identity observations; inspect the selected bundle/CSV image selectors in the private context:

```bash
(set -o pipefail; oc --request-timeout=30s get csv "$CSV" -n "$OPERATOR_NAMESPACE" -o json | jq -er --arg csv "$CSV" 'if .metadata.name != $csv or .status.phase != "Succeeded" then error("unexpected CSV identity or phase") else [.spec.install.spec.deployments[]?.spec.template.spec.containers[]?.env[]? | select(.name | startswith("RELATED_IMAGE")) | {name,value}] | if length > 0 and all(.[]; (.value | type) == "string" and (.value | length) > 0) then .[] | "\(.name)=\(.value)" else error("unqualified related-image layout") end end') || exit 1
```

**Why:** these are the intended CSV's declared selectors, not evidence of effective IDMS resolution, registry availability or a successful operand pull. Compare them with the approved bundle/image inventory. Missing or different packaging layout stops for operator-owner review; it is not proof that the registry itself is unsafe. Keep output private. Reuse the existing Succeeded/API checks instead of adding the removed name-grep validation a second time.

**Subscription identity gate** — for every selected operator, verify row-specific scope, source, channel, approval mode, expected CSV, and preserved plan identity. An empty inventory is failure, not success.

**API gate** — run once for each required CRD below.

```bash
oc --request-timeout=30s wait crd/"$CRD" --for=condition=Established --timeout=10m
```

Expected: `<CRD> condition met`.

| Selection | Required CRDs |
| --- | --- |
| cert-manager initialization | `certmanagers.operator.openshift.io` |
| cert-manager consumers | `certificates.cert-manager.io` |
| trust-manager | `bundles.trust.cert-manager.io` |
| AAP | `ansibleautomationplatforms.aap.ansible.com` |
| Mandatory metering (all profiles) | `kafkausers.kafka.strimzi.io`, `kafkatopics.kafka.strimzi.io` |
| In-cluster Fulfillment Kafka | `kafkas.kafka.strimzi.io`, `kafkanodepools.kafka.strimzi.io`, `kafkausers.kafka.strimzi.io` |
| LVMS | `lvmclusters.lvm.topolvm.io` |
| MetalLB | `metallbs.metallb.io`, `ipaddresspools.metallb.io`, `l2advertisements.metallb.io` |
| VMaaS | `hyperconvergeds.hco.kubevirt.io` |

For metering in every profile, check served `v1` for `kafkausers.kafka.strimzi.io` and `kafkatopics.kafka.strimzi.io`; if local Fulfillment Kafka is selected, also check `kafkas.kafka.strimzi.io` and `kafkanodepools.kafka.strimzi.io`. The approved AMQ compatibility decision does not waive these checks or authorize substituting an older API.

```bash
oc --request-timeout=30s get crd "$KAFKA_CRD" -o json | jq -e 'any(.spec.versions[]; .name == "v1" and .served == true)'
```

Expected: `true` for each selected Kafka CRD.

## 3. Shared Certificates, Trust and Credentials

### Dependency order

```mermaid
flowchart TD
  H["Prerequisites, AAP Git handoff, selected profile and mirror proof"] --> O["Selected OLM subscriptions / exact Manual plans"]
  O --> C["CertManager CR; controllers and webhook ready"]
  C --> T["Release trust-manager; serving certificate, endpoints, injected CA"]
  T --> B["Approved signer and Bundle; exact trust-set match"]
  O --> S["Selected storage ready before PVC consumers"]
  S --> K["Kafka owner provisions/adopts broker if selected"]
  B --> I["Adopt identity/database/Vault; required credentials"]
  I --> G["Recheck Git handoff and immutable chart commit; AAP license"]
  K --> F["Repeat live gates, final render and private checkpoint"]
  G --> F
  F --> P["installation.md: OSAC Helm install and actual client acceptance"]
```

Prepare selected storage before workloads that consume it. A successful apply or a numeric hook weight does not establish dependency readiness.

### cert-manager initialization

After its API exists, create/adopt only this OSAC-relevant initialization CR:

```yaml
apiVersion: operator.openshift.io/v1alpha1
kind: CertManager
metadata:
  name: cluster
spec:
  managementState: Managed
```

**Controller gate** — repeat the single command for `cert-manager`, `cert-manager-webhook` and `cert-manager-cainjector`.

```bash
oc --request-timeout=30s rollout status deployment/"$CERT_MANAGER_DEPLOYMENT" -n cert-manager --timeout=10m
```

Expected: the selected Deployment successfully rolled out.

**Webhook endpoint gate**:

```bash
oc --request-timeout=30s get endpoints cert-manager-webhook -n cert-manager -o json | jq -e 'any(.subsets[]?; (.addresses // [] | length) > 0)'
```

Expected: `true`. Do not create dependent Certificates while this fails.

### trust-manager release contract

The selected cert-manager OLM bundle must provide `bundles.trust.cert-manager.io`. Set `CERT_MANAGER_CSV` to the intended installed CSV identified by the reviewed cert-manager Subscription. Verify its declared ownership and the established CRD before installing the runtime:

```bash
(set -o pipefail; oc --request-timeout=30s get csv "${CERT_MANAGER_CSV:?Set the intended installed cert-manager CSV}" -n cert-manager-operator -o json | jq -e '.status.phase == "Succeeded" and any(.spec.customresourcedefinitions.owned[]?; .name == "bundles.trust.cert-manager.io")') || exit 1
oc --request-timeout=30s wait crd/bundles.trust.cert-manager.io --for=condition=Established --timeout=10m || exit 1
```

A failed observation stops this step; do not install a replacement CRD. The [published cert-manager Operator 1.19.2 bundle](https://github.com/openshift/cert-manager-operator/blob/22755dbe9e996e27c7881539b3fd24a87198ec9c/bundle/manifests/cert-manager-operator.clusterserviceversion.yaml) declares this ownership; do not assume every version on `stable-v1` has the same contract.

For this procedure, OLM is the sole lifecycle owner of that CRD. Install only the separately reviewed trust-manager runtime resources: ServiceAccount, RBAC, serving Issuer/Certificate, Deployment, Service and validating webhook. Exclude all CRDs from runtime installation and upgrades; upstream v0.20.0 exposes [`crds.enabled`](https://github.com/cert-manager/trust-manager/blob/de34e5e7625a65c0f051c0571279d4e1802c50bd/deploy/charts/trust-manager/values.yaml) for this separation. Confirm the selected runtime and operator combination with their owners; matching API names alone do not prove compatibility or product support. A compatible existing controller may be adopted with its owner's approval. Do not enable an operator-managed trust-manager runtime alongside the separately installed controller.

Prepare the runtime-only manifest from the official [upstream v0.20.0 chart archive](https://charts.jetstack.io/charts/trust-manager-v0.20.0.tgz), following upstream's [Helm installation model](https://cert-manager.io/docs/trust/trust-manager/). The [v0.20.0 release](https://github.com/cert-manager/trust-manager/releases/tag/v0.20.0) has no pre-rendered manifest asset. Download and verify the archive on the connected preparation host, then transfer it through the reviewed disconnected artifact process. With Helm 3, render the local archive without installing a Helm release or contacting the cluster. The trust-package override retains the exact image pin in the release table below; it is not a compatibility or support certification.

```bash
curl --fail --location --output trust-manager-v0.20.0.tgz https://charts.jetstack.io/charts/trust-manager-v0.20.0.tgz || exit 1
printf '%s\n' 'a5043d5970eec1548d027f7f6e8779d6bea12eda8e4736cbe6c174c3139059a0  trust-manager-v0.20.0.tgz' | sha256sum --check - || exit 1
helm template trust-manager ./trust-manager-v0.20.0.tgz --namespace cert-manager --set crds.enabled=false --set-string defaultPackageImage.tag=20250419-deb12u2.0 > trust-manager-runtime.yaml || exit 1
```

The download requires connected access; the local render can run after transfer on the disconnected host. Keep the default RBAC and cert-manager-backed webhook certificate settings. Disabling `crds.enabled` omits only the `CustomResourceDefinition` document; retain every other rendered document unchanged, including both Services, all RBAC, and the serving Issuer, Certificate and webhook. Expect 13 runtime documents and no CRD or Namespace document with these values. This local rendering is not a cluster deletion operation: never delete the live CRD or the existing `cert-manager` Namespace. Review the rendered manifest, image coverage and provenance before applying its resources in the dependency order below.

| Component | Release reference |
| --- | --- |
| Controller | `quay.io/jetstack/trust-manager:v0.20.0` |
| Trust package | `quay.io/jetstack/trust-pkg-debian-bookworm:20250419-deb12u2.0` |
| Trust namespace | `cert-manager` |
| Serving Certificate | `cert-manager/trust-manager` |
| Serving Secret | `cert-manager/trust-manager-tls`, `tls.crt`, `tls.key` |
| Deployment / Service | `cert-manager/trust-manager` |
| Admission configuration | `ValidatingWebhookConfiguration/trust-manager` |

Both exact images require mirror-handoff evidence. The dependency chain is the operator-provided CRD, runtime foundation and serving certificate, controller/endpoints and webhook with injected CA, then the Bundle CR and CA distribution. Do not install a second trust-manager to repair an adopted instance.

**Release-manifest gate**:

Record the owner-approved runtime manifest identity, its CRD exclusion, the selected operator CSV and the separate image observations in the existing protected inputs; neither manifest nor image observations alone certify complete release provenance or image coverage.

**Serving-certificate gate**:

```bash
oc --request-timeout=30s wait certificate/trust-manager -n cert-manager --for=condition=Ready --timeout=10m
```

Expected: `certificate.cert-manager.io/trust-manager condition met`.

**Controller gate**:

```bash
oc --request-timeout=30s rollout status deployment/trust-manager -n cert-manager --timeout=10m
```

Expected: Deployment successfully rolled out.

**Webhook endpoint gate**:

```bash
oc --request-timeout=30s get endpoints trust-manager -n cert-manager -o json | jq -e 'any(.subsets[]?; (.addresses // [] | length) > 0)'
```

Expected: `true`.

**Webhook CA structural preflight**:

```bash
oc --request-timeout=30s get validatingwebhookconfiguration trust-manager -o json | jq -e '(.webhooks | length > 0) and all(.webhooks[]; (.clientConfig.caBundle // "" | length) > 0)'
```

Expected: `true`. This proves only that CA data is present, not that the webhook's serving certificate is trusted.

**Manual webhook certificate gate** — use approved certificate clients and the existing protected service inputs and owner evidence. Complete this gate before the first Bundle, when adopting an existing installation, and after serving-certificate or injected-CA rotation; final acceptance requires current evidence.

1. Bind the live `trust.cert-manager.io` entry in `ValidatingWebhookConfiguration/trust-manager` to the approved release or owner-approved adopted configuration. The release Service is `cert-manager/trust-manager`, port `443` to `6443`, with path `/validate-trust-cert-manager-io-v1alpha1-bundle`; its expected certificate DNS SAN is `trust-manager.cert-manager.svc`. Retain the approved matching rules and fail-closed admission configuration; never switch to `Ignore`, exclude requests, or bypass admission to pass this gate.
2. Privately decode that entry's exact current `clientConfig.caBundle` and parse its PEM certificates. Bind its trust anchors and issuing chain to the approved service CA references and owner evidence, not merely matching issuer names. The [pinned release](https://github.com/cert-manager/trust-manager/blob/v0.20.0/deploy/charts/trust-manager/templates/certificate.yaml) uses the self-signed `Issuer/cert-manager/trust-manager` for `Certificate/cert-manager/trust-manager`; its approved self-signed serving anchor is distinct from the OSAC distribution CA below. Do not substitute `default-ca` or an unrelated system trust store.
3. Through approved service access, obtain the certificate chain currently served by **each** ready backend selected by the Service; require a nonempty ready-backend set. Bind each to the approved Certificate, Secret `cert-manager/trust-manager-tls` and Deployment `/tls` mount. Inspect only public certificates, never `tls.key`. A Secret's `tls.crt`, Certificate `Ready`, or rollout alone does not prove which certificate is currently served. Using **only the exact live webhook CA bundle** as trust anchors, verify signatures/chain, current validity, TLS server-authentication purpose and the actual Service DNS SAN above (not CN-only fallback or SNI alone). Disable default trust-path/store fallback and require verification errors to produce nonzero failure; for example, OpenSSL `s_client` requires `-verify_return_error`, not just printed verification warnings. Follow the approved client's [certificate verification semantics](https://docs.openssl.org/3.5/man1/openssl-verification-options/).
4. Keep the owner-reviewed identity, exact bundle/served-chain binding and successful verification evidence in existing protected service evidence; export only already-allowlisted outcomes. Record the named certificate-check results separately against the current approved material; do not convert them into a whole-stage pass or an unchanged cross-resource snapshot. Missing, malformed, stale, unapproved, mismatched or unverifiable evidence blocks Bundle creation/adoption and final acceptance. After rotation, repeat the applicable verification rather than reusing old observations. Do not regenerate a CA or weaken validation to repair a failure.

This read-only certificate verification is not an admission probe or proof of API-server network reachability. A successful dry-run that skips a webhook or ignores its failure is not substitute evidence; retain [Kubernetes webhook matching and TLS requirements](https://kubernetes.io/docs/reference/access-authn-authz/extensible-admission-controllers/).

### Issuer and trust distribution

Adopt the approved enterprise CA-backed issuer where available. A new OSAC-local CA requires explicit CA-owner approval; never regenerate an existing `default-ca` to clear a readiness failure.

The [0.6.0 CA template](https://github.com/osac-project/osac/blob/osac/v0.6.0/osac-installer/charts/osac-infra/templates/ca-issuer.yaml) is gated by `caIssuer.enabled`. When enabled, Helm bootstraps the self-signed Issuer, CA Certificate and CA-backed ClusterIssuer shown below; cert-manager creates and reconciles the Certificate's `cert-manager/default-ca` Secret. That Secret holds this deployment's self-signed signing CA and private key, not a Red Hat CA bundle. Its `ca.crt` is the public trust source; `tls.crt` and `tls.key` support signing. The private key must never be distributed in a trust bundle.

These internal-chart resources are source references, not authorization to install `osac-infra` in this disconnected procedure. Each fragment belongs to the named resource; these are field references, not a multi-document apply file. With `caIssuer.enabled=false`, the internal chart creates neither this CA chain nor its Bundle hook; the approved external issuer and public-trust distribution must be supplied separately.

```yaml
# Issuer cert-manager/selfsigned-issuer
spec:
  selfSigned: {}

# Certificate cert-manager/default-ca-cert
spec:
  isCA: true
  commonName: default-ca
  secretName: default-ca
  privateKey:
    algorithm: RSA
    size: 4096
  issuerRef:
    name: selfsigned-issuer
    kind: Issuer

# ClusterIssuer default-ca
spec:
  ca:
    secretName: default-ca

```

Bind `service.certs.issuerRef` to the selected issuer's exact kind/name. This reference procedure supports CA-Secret-backed issuers only; other providers need a separately reviewed public-signer adapter and issuance gate.

The signer Secret namespace for a ClusterIssuer must match the controller's configured cluster-resource namespace; the reference uses `cert-manager`. A namespaced Issuer uses the release namespace.

**Selected issuer gate** — run only the branch matching the exact `service.certs.issuerRef.kind` and name in the reviewed values; do not infer scope from the current kubeconfig namespace.

For a **namespaced Issuer**, set `ISSUER_RESOURCE=issuer/<selected-name>` and use the prerequisite-bound `$OSAC_NAMESPACE`:

```bash
oc --request-timeout=30s wait "$ISSUER_RESOURCE" -n "$OSAC_NAMESPACE" --for=condition=Ready --timeout=10m
```

For a **ClusterIssuer**, set `ISSUER_RESOURCE=clusterissuer/<selected-name>`; do not add a namespace flag:

```bash
oc --request-timeout=30s wait "$ISSUER_RESOURCE" --for=condition=Ready --timeout=10m
```

Expected: the selected issuer condition is met in its bound namespace or cluster scope. Missing, mismatched or unsupported kind/name blocks progress; do not retry against a same-name issuer in another scope.

The [0.6.0 Bundle hook](https://github.com/osac-project/osac/blob/osac/v0.6.0/osac-installer/charts/osac-infra/files/hooks/apply-ca-bundle.sh), also gated by `caIssuer.enabled` in its [Job template](https://github.com/osac-project/osac/blob/osac/v0.6.0/osac-installer/charts/osac-infra/templates/hooks/apply-ca-bundle.yaml), reads `ca.crt` from the `default-ca` **Secret** in the cert-manager source namespace (here `cert-manager`). Trust-manager publishes the public certificates as `bundle.pem` in the target `ca-bundle` ConfigMaps. It never distributes `tls.key`.

For **0.6.0**, the target selector is `namespaceSelector.matchExpressions` on the standard `kubernetes.io/metadata.name` label, with `operator: In` and values from `RELEASE_NAMESPACE`, `OSAC_NAMESPACE` and, when configured, `KEYCLOAK_NAMESPACE`. Bind these to the approved infrastructure release, OSAC and applicable Keycloak namespaces; do not invent a consumer opt-in label. The YAML below illustrates the default `osac`/`osac` bindings, not an additional apply step. The actual approved namespace values and rendered Bundle name remain authoritative.

```yaml
apiVersion: trust.cert-manager.io/v1alpha1
kind: Bundle
metadata:
  name: ca-bundle
spec:
  sources:
    - secret:
        name: default-ca
        key: ca.crt
  target:
    configMap:
      key: bundle.pem
    namespaceSelector:
      matchExpressions:
        - key: kubernetes.io/metadata.name
          operator: In
          values:
            - osac
            - osac
```

The pinned hook can also add `useDefaultCAs: true` when `USE_DEFAULT_CAS=true` (bound to `keycloak.route.publicIngress`); under that same flag, if the OpenShift `router-ca` is accessible and nonempty, it copies the public ingress CA into `cert-manager/ingress-ca` and includes that Secret's `ca.crt`. These are conditional sources, not a general aggregation mechanism for external service roots. Review the effective sources rather than assuming the minimal example is the complete trust set.

> **Additional CA sources in the release reference:** The pinned hook also selects Secrets in the cert-manager source namespace labeled `osac.openshift.io/ca-bundle: additional` and uses their public `ca.crt` entries. The minimal Bundle example above omits that source. Verify the effective source set with the trust owner before adopting or creating a Bundle; the label is not authorization to add arbitrary roots. Kafka, Vault and Netris trust remain separate component contracts.

**Trust ownership gate** — reject a foreign source/target or another Bundle whose namespace-name selector would compete for the same target ConfigMaps. Review the actual source namespace, Secret keys, conditional sources and target namespace names before creating or adopting the Bundle.

Evidence result: `trust-ownership: pass`. Do not relabel namespaces to expand the chart's trust distribution scope.

**Bundle gate** — current generation, not a stale `Synced` condition:
Set `CA_BUNDLE_NAME` to the approved rendered `certs.caBundle.configMap` value before running this check.

```bash
: "${CA_BUNDLE_NAME:?Set CA_BUNDLE_NAME to the approved rendered certs.caBundle.configMap value}"
oc --request-timeout=30s get bundle "$CA_BUNDLE_NAME" -o json | jq -e '.metadata.generation as $g | any(.status.conditions[]?; .type == "Synced" and .status == "True" and .observedGeneration == $g)'
```

Expected: `true`.

**Trust-set observations** — use the approved owner procedure to check exact equality of the approved/distributed certificate-fingerprint sets and selected-signer membership. Record each result with the issuer/Secret/target identities actually observed; separate reads do not prove those resources remained unchanged throughout verification.

A failed set-equality or signer-membership check, or missing or unapproved certificates, blocks the affected consumers. PEM presence alone is not acceptance; retain the separate comparison and signer observations rather than a compound `signer-bundle: pass`.

**Lifecycle and rotation** — Helm bootstraps the CA Certificate and issuers; cert-manager reconciles certificate issuance, renewal and the resulting Secret; trust-manager maintains the published public bundle as its configured sources change. For eligible tenant clusters with fulfillment trust enabled, OSAC's [FulfillmentTrustReconciler](https://github.com/osac-project/osac/blob/osac/v0.6.0/osac-operator/internal/controller/fulfillment_trust_controller.go) reads the management bundle, synchronizes tenant trust and verifies convergence. This is not a blanket update to every tenant's system trust store or to independent component trust.

Automated certificate renewal is not an operational CA-root rollover procedure. Ordinary leaf renewal under an unchanged root does not change the trust set. Replacing a root requires overlapping old and new public roots and verified client convergence before removing the old root; follow the [CA bundle rotation design](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-5343-cross-cluster-authentication-and-tls-trust-for-tenant-cluster-workloads/design.md#ca-bundle-rotation). For 0.6.0, the trust owner reviews the effective Bundle sources, including any approved label-selected sources, before relying on root overlap. This lifecycle description does not authorize rotation as a readiness repair or assign operational rollover ownership.

### Runtime Secret and ConfigMap contracts

Examples below use release name/namespace `osac`. The actual chart plus approved values render is authoritative, including name overrides and independent credential roles.

| Resource | Keys / value contract | Owner / installation step |
| --- | --- | --- |
| `cert-manager/default-ca` Secret | Deployment self-signed signing CA: public source `ca.crt`, signer `tls.crt` and private `tls.key`; not a Red Hat CA bundle | cert-manager reconciles `default-ca-cert`; approved local-CA path gated by `caIssuer.enabled`; never distribute key |
| `$NS/ca-bundle` ConfigMap | `bundle.pem`, synchronized approved public trust set; targets selected by namespace name | trust-manager Bundle controller, prerequisite installation |
| `$NS/fulfillment-controller-credentials` | `client-id=osac-controller`, `client-secret` from identity owner | Required when selected by `service.auth.controllerCredentials[]` |
| Identity-administration credential source | Actual `service.idp.credentials[]` names/keys; example may share controller credentials | Identity owner; distinct role even if keys match |
| `$NS/osac-ui-backend-credentials` | `client-secret` for governed `osac-ui-backend`; reference creation also supplies `client-id` | `ui.auth.serviceAccount.credentialsSecret`, prerequisite installation |
| `$NS/config-as-code-manifest-ig` | Only `license.zip`, exact approved ZIP; label `osac.openshift.io/project=osac-aap` | External license input, prerequisite installation; override via `aap.configAsCode.manifestSecret` |
| `$NS/osac-vault-credentials` | `client-secret`, dedicated canonical Vault client | Canonical secrets guide example; site may override |
| `$NS/vault-ca-bundle` ConfigMap | `bundle.pem`, approved Vault serving CA | Canonical secrets guide example; site may use shared trusted pool |
| `$NS/external-kafka` ConfigMap | Explicit `service.kafka.connection[].configMap`: `name=external-kafka`, `brokers`→`brokers`, `user`→`user` (`key`→`param`) | External Kafka example; `kafka.enabled=false`; no automatic wiring |
| `$NS/external-kafka-credentials` Secret | Explicit `service.kafka.connection[].secret`: `name=external-kafka-credentials`, `password`→`password` (`key`→`param`) | External Kafka example; no automatic wiring |
| `$NS/fulfillment-service-kafka` | `brokers`, `user`, `password` | In-cluster default destination; OSAC-chart-owned |
| `$NS/osac-db-config` | `url` with rendered host/database and verify-full connection | OSAC Helm-owned; do not pre-create |
| `$NS/osac-db-client-cert` | Rendered client-certificate output, including required `tls.crt`/`tls.key` and configured projected keys | OSAC-chart Certificate-owned; do not pre-create |
| `$NS/osac-db-init-cert` | Bootstrap Certificate output; `tls.crt`, `tls.key`, `ca.crt` consumed by db-init | OSAC-chart hook Certificate-owned |
| Conditional `osac-db-metering-*` | Rendered URL/client-certificate contracts when metering enabled | OSAC-chart writers; not prerequisite probe inputs |

The operator's Fulfillment connection uses `operator.fulfillment.serverAddress` and its configured CA. It reads the client ID and client secret from `operator.fulfillment.credentials` (`secretName`, `clientIdKey`, `clientSecretKey`). It does not read `operator.fulfillment.tokenFile`.

**Consumer review** — use the current render and the table above to review each required external name/key, optional reference and potential OSAC-chart writer collision separately. Stop the dependent operation on a missing required input or unresolved ownership conflict; this review is not an exhaustive certificate of the complete consumer graph.

Record the individual input observations and leave chart-generated outputs explicitly `deferred-osac-install`. Do not create an unused standard Secret to satisfy a guessed name.

Existing credentials require owner-approved adoption/rotation; do not overwrite a newer live credential from an old local file. Verify protected bytes without printing them. Do not change global Certificate garbage-collection policy merely to satisfy a verifier.

## 4. Production Services and AAP Inputs

### Identity, PostgreSQL and Vault/OpenBao

Use the canonical guides rather than duplicating service provisioning:

- Identity: the [customer installation guide](../customer-install-guide.md) and the prerequisite realm/client handoff. Adopt production Keycloak; do not import demo users or reset their passwords.

- PostgreSQL: the actual released chart's database render and prerequisite database-owner approval. The OSAC Helm release still creates its URL Secrets and client/bootstrap Certificates for external PostgreSQL.

- Vault/OpenBao: [Secrets Management Configuration](../secrets-management-configuration.md) owns namespace, JWT claims, roles/policies, credentials, trust, verification and rotation. No initialization/unseal/backup procedure is reproduced here.

**Identity gate** — exact HTTPS issuer and approved endpoint hostnames, discovery/JWKS, governed client authentication, role mapping and namespace-workload connectivity.

Record each applicable canonical identity observation separately; cleanup of temporary token inputs is required on failure as well as success. A token alone does not prove authorization.

**Keycloak Route — reference/adopted setup only:** production Keycloak remains a governed customer-managed prerequisite; this note does not instruct customers to install the internal infrastructure chart or add its server-management fields to the `osac` umbrella values. If the identity owner used the approved 0.6.0 reference implementation, its Route renders only when both `keycloak.enabled=true` and the render capabilities include `route.openshift.io/v1`. For an approved offline render of that reference, supply the target cluster's reviewed Route API capability and inspect the emitted Route; setting a hostname or `publicIngress` alone does not establish that a Route exists. `keycloak.route.publicIngress=true` selects `reencrypt`; false selects `passthrough`.

For a selected `reencrypt` Route, complete the following before accepting routed identity checks:

1. The identity/PKI owner identifies the actual Route, hostname, backend Service and certificate chain currently served by Keycloak. Obtain the approved **public backend-CA chain**; do not substitute the frontend ingress CA or access a signer private key merely to obtain public material.
2. Check `spec.tls.destinationCACertificate`. In 0.6.0, `patch-keycloak-route` is additionally gated on `caIssuer.enabled` (as well as enabled Keycloak and public ingress). When the prerequisite installation separately owns the issuer and `caIssuer.enabled=false`, the helper is absent: the authorized Route owner must manually set `spec.tls.destinationCACertificate` to the reviewed backend-CA chain. Read the live Route's UID/resourceVersion and submit a reviewed JSON Patch with those identity/version tests in the same request, preserving unrelated Route fields and the intended `reencrypt`/Service binding. A conflict requires a fresh read and review, not a stale retry or permission expansion.
3. Read back the exact destination public chain; verify the intended Route/host/service and admission state, router-to-backend TLS, and hostname/chain-validated issuer discovery from the required client contexts.

**Database gate** — confirm rendered `dbInit.host`, database names, subjects and signer, including bootstrap `postgres` authorization and verify-full TLS.

Record the rendered database-field observations separately from the database owner's compatibility and bootstrap-authorization decision; a field check is not functional database acceptance. If the provider disallows the unconditional bootstrap, stop with chart/database owners; pre-provisioning an application database does not remove the hook.

**Vault handoff gate**:

Record the canonical service-owner handoff and each rendered credential/CA-reference observation separately. A nonempty evidence file is not owner verification, and these records do not prove the future OSAC client's successful Vault connection.

### Kafka

[Kafka Configuration](../kafka-configuration.md) owns broker requirements, listeners, TLS/SASL, advertised addresses, ACLs, connection values, verification, rotation and troubleshooting. Do not copy its listener or ACL schema here.

- External Fulfillment Kafka: consume the prerequisite canonical-service handoff and do not create Fulfillment’s local broker or probe user. Set umbrella `kafka.enabled: false` with the approved `service.kafka.connection` inputs. AMQ Streams installation/adoption remains required for metering, which has its own `metering.kafka` connection.

- In-cluster: after storage readiness, the Kafka owner supplies approved complete broker/NodePool operands and verifies every broker/operator/helper image against the mirror handoff. The canonical listener example assumes an existing broker; it is not a complete new-cluster manifest. Use the single AMQ install/adopt procedure in §2 for both Fulfillment modes. The mandatory metering requirements and read-only checkpoint are in [prereqs.md §4.1](prereqs.md#41-mandatory-metering-provider-checkpoint).

- Reference coordinates are `osac-kafka/osac-kafka`; retain any approved override in `kafka.clusterNamespace` and `kafka.clusterName`.

- For in-cluster Kafka, the prerequisite probe identity is unique `prereq-kafka-$RUN_ID`, with its recorded UID and canonical permission contract. Final fulfillment KafkaUser/password/destination Secret remain owned by the OSAC Helm release.

**In-cluster Kafka gate — before OSAC installation:**

- `Kafka.spec.kafka.authorization.type` is `simple`. The chart's
  `KafkaUser` uses simple ACLs; without this the user stays `NotReady` with
  `Simple authorization ACL rules are configured but not supported in the Kafka
  cluster configuration`.
- The broker listener CA is in the fulfillment trust bundle (`ca-bundle`), or
  the listener certificate is signed by the OSAC CA. Otherwise fulfillment
  fails with `x509: certificate signed by unknown authority`.
- The temporary probe identity `prereq-kafka-$RUN_ID` can authenticate to the
  TLS listener and exercise the canonical topic/group ACLs. Do not require the
  final `fulfillment-service` KafkaUser before installation; the OSAC Helm
  release creates it, and [installation.md §7](installation.md#7-verifying-the-installation)
  checks it after the release is installed.

See [Kafka configuration](../kafka-configuration.md) for the listener, ACL,
certificate-trust, and rotation details.

**Broker gate** — in-cluster only:

```bash
oc --request-timeout=30s get kafka "$KAFKA_CLUSTER_NAME" -n "$KAFKA_CLUSTER_NAMESPACE" -o json | jq -e '(.status.observedGeneration == .metadata.generation) and any(.status.conditions[]?; .type == "Ready" and .status == "True")'
```

Expected: `true`.

**Kafka functional gate** — selected-provider DNS, bootstrap and advertised-broker TLS, SCRAM authentication, canonical topic/group authorization and reviewed execution context.

Record each applicable canonical Kafka check separately, including its selected provider and execution context; do not combine them into a whole-stage Kafka-readiness certificate. Operator CSV readiness alone is not broker or client readiness. For in-cluster Kafka, retire only the recorded temporary probe identity through owner-approved UID-preconditioned cleanup.

For the mandatory metering provider observations, run [Mandatory metering provider checkpoint — prereqs.md §4.1](prereqs.md#41-mandatory-metering-provider-checkpoint) after the approved provider setup and before the OSAC Helm installation. This reference names the prerequisite guide's section, not an unnumbered subsection of this file. Keep its existing role-container observations unchanged; actual metering function remains post-install acceptance in `installation.md`.

### AAP Git source handoff

Complete [aap-git-source.md](aap-git-source.md) before this guide. Insert the returned Git URL into the values below, retaining the full chart-derived commit. Consume the protected Git handoff at entry and recheck endpoint/ref readiness at final acceptance; server publication and repair remain with the Git administrator. Actual AAP project synchronization remains post-install acceptance. For a production HTTPS Git source, confirm the AAP control-plane execution environment trusts the Git server CA before accepting project synchronization; the OSAC `ca-bundle` and `aap.configAsCode.eeImage` do not cover the project-update clone.

### AAP instance boundary and production TLS

Do not create `AnsibleAutomationPlatform/osac-aap` here. With instance creation enabled, the OSAC chart creates it in `$NS`, not the operator namespace `ansible-aap`.

Use the URL returned by the Git administrator and the unchanged full chart-derived commit from [aap-git-source.md](aap-git-source.md). Retain those reviewed values; merge the remaining AAP deltas below without replacing other existing values:

```yaml
aap:
  configAsCode:
    projectGitUri: <approved-internal-git-url>
    projectGitBranch: <full-40-character-chart-derived-commit>
    manifestSecret: config-as-code-manifest-ig
    manifest:
      create: false
operator:
  aap:
    url: <https://approved-aap-controller-host/api/controller>
    insecureSkipVerify: "false"
```

The string `"false"` is deliberate for the 0.6.0 template. The shipped default is `"true"`; Bundle readiness does not by itself configure AAP HTTP-client trust. Do not invent an unconsumed AAP CA values key or use Fulfillment gRPC trust as proof of AAP HTTP trust.

**AAP input gate** — exact approved ZIP, Secret ownership/label, pinned operator/API, Git source and rendered explicit HTTPS/verification settings.

Record the listed AAP input observations separately; they are not an aggregate delivery or runtime-readiness result. The OSAC acceptance must additionally prove the actual operator-to-AAP HTTPS request validates hostname and serving chain, plus bootstrap/project-sync revision. An unavailable trust mechanism blocks that acceptance; do not restore skip-verification.

### Known Limitation — AAP Communication Security

> **Warning:** AAP API communication is currently insecure by default. The
> default Helm chart values set `operator.aap.insecureSkipVerify` and
> `bmf.env.aapInsecureSkipVerify` to `"true"` for the OSAC Operator and the
> Bare Metal Fulfillment Operator, respectively. The AAP endpoint defaults
> to plaintext HTTP (`http://osac-aap/api/controller`).

Even when `insecureSkipVerify` is set to `"false"`, the AAP client uses the
operating system's default certificate store (Go `x509.SystemCertPool`),
not the OSAC shared CA bundle distributed by trust-manager at
`/etc/ca-bundle/bundle.pem`. The Fulfillment CA configuration does not
configure AAP client trust, and there is no chart value to supply a custom
CA certificate for the AAP connection. Setting `"false"` therefore works only
when the AAP route certificate chains to a CA in that operating system store;
otherwise the client cannot validate the route and the request fails.

This known gap affects AAP-consuming components across the platform,
including both operators. Work is being tracked to provide configurable
CA trust for all AAP API clients and cert-manager-issued TLS certificates
for the AAP endpoint.

Until these gaps are resolved, treat AAP communication as insecure.
Deployers in security-sensitive or disconnected environments should
account for this limitation when evaluating their trust boundaries.

## 5. VMaaS Operands

Skip new storage or LoadBalancer provider installation when an approved existing provider is selected for that role. The LoadBalancer gate applies to the selected existing provider or to MetalLB. Use the product procedures for standard setup, not a second OSAC-specific installation recipe.

### LVMS

The storage owner approves unused devices and any per-node selection. Never consume all available disks or change the cluster default StorageClass implicitly.

```yaml
# LVMCluster openshift-storage/lvms-cluster: selected reference fields
spec:
  storage:
    deviceClasses:
      - name: vg1
        default: true
        deviceSelector:
          paths:
            - <approved-unused-block-device-path>
        thinPoolConfig:
          name: thin-pool-1
          sizePercent: 90
          overprovisionRatio: 10
```

These reference sizing values are not production capacity approval. The storage owner must accept device layout, usable capacity and oversubscription for the site's workload.

**Storage gate** — selected StorageClass, current provider rollout, disposable 1Gi RWO PVC plus actual write-test consumer; handles `WaitForFirstConsumer`.

Evidence result: `storage: pass`; PVC `Bound` and write-test Pod `Succeeded`. A Pending claim alone is not evidence of failure or success. Retain the agreed class in values; the reference class is `lvms-vg1`.

### MetalLB

The network owner approves a non-overlapping address range and L2 suitability. BGP sites use their reviewed peer/advertisement design instead of this L2 field reference.

```yaml
# MetalLB metallb-system/metallb: no OSAC-specific spec fields
# IPAddressPool metallb-system/osac-address-pool
spec:
  addresses:
    - <approved-first-address-last-address>
  autoAssign: true
  avoidBuggyIPs: true

# L2Advertisement metallb-system/osac-l2-advertisement
spec:
  ipAddressPools:
    - osac-address-pool
```

**LoadBalancer gate** — use the same protected `$LOADBALANCER_PROVIDER` input and `with_metallb` relationship as `prereqs.md`; an unset, unknown or inconsistent value blocks progress.

| `$LOADBALANCER_PROVIDER` | Required branch before the gate |
| --- | --- |
| `existing` | Requires `with_metallb=false`; adopt the approved existing provider and create no MetalLB resources. Recheck allocation and client traffic. |
| `metallb` | Requires `with_metallb=true` and VMaaS enabled; first verify the selected MetalLB operator and owner-approved operands, then test allocation and client traffic. |
| `none` | No provider is declared. Do not install MetalLB automatically or report `loadbalancer: pass`. Stop the dependent preparation/installation until the service and network owners resolve the selected profile's LoadBalancer requirement and record an explicitly supported selection and acceptance contract. |

Both branches require current provider readiness, disposable Service address allocation and successful traffic from the administration and intended consumer networks, using a site-approved protocol/fixture. Installing MetalLB is not a substitute for a failed existing-provider test.

Evidence result: `loadbalancer: pass`; allocation without client traffic is insufficient. Keep actual endpoint addresses private. Record the selected provider's proof in `configure-metallb` even when no MetalLB is installed; do not use a profile-disabled skip for a declared `existing` provider.

For example, `with_metallb=false` selects `LOADBALANCER_PROVIDER=existing`: the administrator checks the existing provider, not a new MetalLB installation. If client traffic fails, stop and return to the network/provider owner, then repeat this gate; do not silently switch providers.

### OpenShift Virtualization

```yaml
apiVersion: hco.kubevirt.io/v1beta1
kind: HyperConverged
metadata:
  name: kubevirt-hyperconverged
  namespace: openshift-cnv
spec:
  enableCommonBootImageImport: false
```

**HyperConverged gate**:

```bash
oc --request-timeout=30s get hyperconverged kubevirt-hyperconverged \
  -n openshift-cnv -o json |
jq -e '
  .metadata.generation as $generation |
  .status.conditions as $conditions |
  if ($generation | type) != "number" or ($conditions | type) != "array" then
    false
  else
    ($generation >= 1 and $generation == ($generation | floor)) and
    ([
      {type: "Available", status: "True"},
      {type: "Degraded", status: "False"},
      {type: "Progressing", status: "False"},
      {type: "ReconcileComplete", status: "True"}
    ] |
    all(.[];
      . as $required |
      any($conditions[]?;
        .type == $required.type and
        .status == $required.status and
        .observedGeneration == $generation
      )
    ))
  end
'
```

Expected: `true`. For target OpenShift 4.22, require all four expected statuses, including `ReconcileComplete=True`, with each condition's `observedGeneration` equal to the present, positive integer `.metadata.generation`. Missing conditions, missing/invalid generation evidence, stale generations or unexpected statuses block progress. The [4.22 installation verification](https://docs.redhat.com/en/documentation/openshift_container_platform/4.22/html/virtualization/installing) describes the status checks; generation matching is scoped to the target 4.22 controller.

### CDI registry-consumer preparation

Use the selected Virtualization product's approved namespace, exact CDI object name/UID and owner-reviewed controller selector. Do not select `.items[0]`, assume a resource called `cdi`, or substitute a similarly named object. Keep the HCO preparation above and common-boot-image selection unchanged. Before any diagnostic, record the intended identities privately; an observed Pod list is not ownership or continuing readiness proof.

```bash
(set -o pipefail; oc --request-timeout=30s get pods -n "${VIRT_NAMESPACE:?Set the approved namespace}" -l "${CDI_OPERATOR_SELECTOR:?Set the reviewed selector}" -o json | jq -e '(.items | length > 0) and all(.items[]; .metadata.deletionTimestamp == null and any(.status.conditions[]?; .type == "Ready" and .status == "True"))') || exit 1
oc --request-timeout=30s get cdi "${CDI_NAME:?Set the reviewed CDI name}" -o jsonpath='{.metadata.uid}{"\n"}{.metadata.resourceVersion}{"\n"}' || exit 1
```

**Why:** this observes the owner-bound controller set and resource identity only. It does not prove importer trust, selected image access, tenant authorization, effective image redirection, or a VM lifecycle. A missing/ambiguous set stops for the Virtualization owner. For controller image-pull errors use §6's selected-operator failure route; per-VM virt-launcher/importer failures and actual DataVolume/VMI/service acceptance belong to `installation.md`, after the platform exists.

> [!WARNING]
> **Q-0003 remains unresolved:** do not execute the removed direct CDI insecureRegistries patch or select proxy/image-config CA wiring from this subsection. A site/product owner must establish the supported HCO/CDI configuration surface and actual consumer CA/authentication contract. TLS-disable settings are not a temporary or default answer. This receiving text intentionally does not offer an executable mutation path until that decision is qualified.

If the approved future procedure modifies a shared registry array, preserve the removed CAS safety contract: read the exact object's UID, opaque resourceVersion and existing list together; build the owner-reviewed merge preserving unrelated entries; submit the captured resourceVersion as a server-enforced write precondition; stop on any error. On conflict, re-read, re-merge and re-review the entire intended change. Never attach a freshly fetched version to a stale list, force ownership, or treat a post-write UID check as an atomic precondition. Q-0003 must also determine whether a direct CDI write is permitted or the change belongs in HCO-managed desired state; no alternative is selected here.

The prerequisite diagnostic methods are in `prereqs.md` §3. Actual importer/VM acceptance is a post-install responsibility in `installation.md`, not a condition requiring live OSAC/DiskImages during first mirroring or prerequisite preparation. Remove the old back-reference to a deleted mirror-workflow runtime recipe and do not restore its unpublished compound `PASS cdi` claim. No new companion validator is introduced.

## 6. Completion, Troubleshooting and Day 2

### Seven responsibility outcomes

These are manual responsibilities, not Jobs to install from the reference charts. Equal hook weights do not imply dependencies may be skipped.

| Weight | Responsibility | Required outcome |
| --- | --- | --- |
| 10 | `configure-kafka` | Canonical selected-provider client proof; external provider records no broker installation |
| 10 | `configure-metallb` | `$LOADBALANCER_PROVIDER=existing`: existing-provider allocation/client proof without MetalLB installation; `metallb`: selected VMaaS MetalLB readiness plus allocation/client proof |
| 12 | `apply-ca-bundle` | Current Bundle and exact signer/trust-set acceptance |
| 15 | `wait-keycloak` | Adopted issuer/endpoints, namespace connectivity and owner-approved roles |
| 16 | `keycloak-set-passwords` | `skipped-production-fixture`; no demo password reset |
| 17 | `create-creds` | Governed controller credential identity, keys and authentication |
| 19 | `create-ui-backend-creds` | Governed backend credential identity/keys and identity-owner approval |

Classify each inventory entry as `guide-created`, `adopted` or `temporary`. Record the exact UID for each Kubernetes object entry; for direct administrator actions, use the existing run identity or protected owner-evidence reference instead. Record any missing or failed active responsibility and stop its dependent work, including the OSAC installation when that responsibility is a prerequisite; do not treat the ledger as an all-or-nothing completion certificate. Do not fabricate Job identities or UIDs for direct administrator actions.

**End-of-preparation review** — review the selected-resource observations, owned-workload rollouts, original Manual-plan identities, trust/source observations, latest values/render/image/Secret reviews and responsibility entries separately. Recheck the live object needed by the next dependent operation; these checks do not establish a common snapshot or one combined final result. Require the recorded security-owner acknowledged exception for the pinned AAP CSV and its verified CSV-to-image mapping, and the recorded AMQ resolved-CSV/v1 compatibility decision and applicable served-v1 API checks for both Fulfillment modes. Recheck the metering User and Topic Operator path in all profiles and the additional local-broker APIs where selected. Missing or no-longer-applicable evidence stops the dependent operation, including for adopted installations.

Do not infer readiness from file existence, namespace-wide counts or old replicas alone, and do not issue a whole-stage `final: pass`.

**Handoff** — after change-owner review, retain the existing private inputs and responsibility records; keep allowlisted check metadata separate. Their retention/publication is not an atomic unit and has no new generation-marker requirement.

Record failed reads, missing inputs, unresolved placeholders and failed active checks without relabeling them as success. An interruption may leave completed operations alongside incomplete records; review the retained context and recheck the next dependency before resuming. Checkpoint, inventories and sensitive runtime inputs stay private through the OSAC installation and acceptance window.

### Worked flow and failure recovery

A Core + VMaaS site selects external Fulfillment Kafka and existing storage and LoadBalancer providers. The administrator verifies entry/catalog, installs or adopts cert-manager and pinned Manual AAP, then verifies standalone trust-manager. The administrator installs or adopts the approved AMQ provider for metering and completes its checkpoint. They complete the OpenShift Virtualization checks and verify the existing providers. This selection skips LVMS, MetalLB and the local Fulfillment broker branch.

If Bundle creation is rejected because trust-manager has no webhook endpoints, the administrator stops before credential consumers. In the private review context, they check the serving Certificate, Deployment rollout, endpoint addresses and injected CA using the gates above. The owner repairs only that failed dependency, rechecks it, then reapplies only the reviewed Bundle. They do not delete the CA, disable admission or replay credential creation.

If AAP resolves a different InstallPlan or CSV, leave it unapproved. Compare the exact live Subscription and plan with the reviewed snapshot. A missing intended bundle returns to the mirror workflow; a wrong Subscription remains with this guide. A UID/resourceVersion conflict requires a fresh review, never removal of the precondition.

| Symptom | First boundary / next action |
| --- | --- |
| Catalog/package/image missing | mirror owner; repair authoritative inventory and repeat handoff |
| DNS, CA, mirror authentication, MCP convergence | Prerequisite owner; do not proceed to operator repair |
| Pending Manual plan | Change owner reviews exact referenced UID, CSVs, bundles and images |
| CSV/API failure | Selected operator owner; inspect private Subscription/plan/CSV conditions and controller state |
| Subscription `UpgradePending` | Review the exact Subscription conditions and referenced InstallPlan against the frozen UID/CSV/bundle review; do not automatically approve a replacement plan or rewrite every Subscription |
| Selected operator Pod `ImagePullBackOff` | Bind the failed container and exact image to the intended CSV/deployment; missing content returns to the mirror workflow, while DNS/TLS/read-credential failure returns to prereqs.md §3; never use a public-image fallback |
| Required CRD missing before operand creation | Stop that dependent step; repeat the selected API observation in §2 and dependency order in §3, then resume only the reviewed operation; do not install internal charts or treat a namespace-wide Succeeded count as readiness |
| Admission/webhook failure | Certificate, controller rollout, endpoint and CA-injection gates |
| PVC/probe Pending | Storage owner; distinguish missing consumer from scheduling/provisioning failure |
| Allocated LB address but no traffic | Network owner; provider/client-path evidence, not a second provider |
| Git timeout / different SHA | Return to [aap-git-source.md](aap-git-source.md): network/egress owner or Git publisher respectively |
| Database bootstrap denied | Database/chart owners reconcile host, subject, signer and authorization |
| AAP TLS/client failure after Helm | Post-install actual-client trust owner; do not bypass verification |

Raw logs/events and third-party Job output remain private under their owners' diagnostic policy. Retained safe stage records must distinguish timeout, authentication, certificate, source-absence, stale-identity and readiness failures without exposing raw messages.

### Day-2 boundaries

- Follow [aap-git-source.md](aap-git-source.md) for source publication and release updates. Preserve the server and immutable refs for later fulfillment; OSAC uninstall does not authorize deleting this source, external services, CA roots or storage.

- Recheck trust-set equality after CA rotation and verify each actual consumer; a synchronized ConfigMap alone does not establish client adoption.

- Treat changed values as reviewed checkpoints, not edits to the original prerequisite digest. Repeat final render, image coverage and Secret-consumer review.

- Later Manual InstallPlans remain unapproved until a separate supported lifecycle review. Automatic rows can resolve newer catalog content; record the installed version and review catalog updates accordingly.

- Changing `startingCSV` or reapplying old YAML is not an operator downgrade/rollback procedure. Do not prescribe unvalidated differential mirroring, operand downgrade, data migration or database rollback here.

- Remove only successfully verified disposable probes by recorded identity under approved cleanup. Never delete a shared namespace, adopted workload or final OSAC credential as cleanup.

- The OSAC installation must prove chart-generated Secrets/Certificates, database initialization, actual OSAC-to-Kafka/Vault integration, AAP bootstrap, synchronized project commit and operator-to-AAP authenticated TLS before acceptance.

### Existing-site DiskImage inventory — after OSAC installation

This optional discovery procedure runs only after an existing OSAC deployment, the matching authenticated CLI and the approved tenant/API access are available. It is not a first-install mirror-inventory producer or a requirement for this guide's prerequisite completion. For a first installation, the mirroring workflow consumes an independently approved selected-source inventory before any OSAC instance exists. Runtime DiskImage replacement and VM acceptance remain in `installation.md`.

Use the reviewed tenant rather than assuming every resource in `shared` is selected for a mirror run. Confirm the target release's CLI/JSON shape before using the removed reference fields `spec.source_type` and `spec.source_ref`; the following reference expects a JSON array. Missing/changed shape stops for the API/product owner, not a guessed schema conversion.

```bash
(
  umask 077
  set -o noclobber
  osac get diskimages --tenant "${DISCOVERY_TENANT:?Set the approved tenant}" -o json > "${DISKIMAGE_DISCOVERY_JSON:?Set a fresh private output path}"
) || exit 1
```

Review individual resources with the matching CLI (`osac describe diskimage ID|NAME` is the removed reference syntax; replace `ID|NAME` with one approved identifier, not a shell pipeline). Keep the original returned identities, resource selection and complete source references in the protected record. The optional candidate export below is not the approved selected-source handoff:

```bash
(
  umask 077
  set -o noclobber
  jq -e 'type == "array" and length > 0' "${DISKIMAGE_DISCOVERY_JSON:?}" >/dev/null &&
  jq '[.[] | select(.spec.source_type == "SOURCE_TYPE_REGISTRY") | .spec.source_ref] | if length > 0 and all(.[]; type == "string" and length > 0) then . else error("no qualified registry-source candidates") end' "$DISKIMAGE_DISCOVERY_JSON" > "${DISKIMAGE_SOURCE_CANDIDATES_JSON:?Set a fresh private candidate output path}"
) || exit 1
```

**Why:** full references retain explicit tag/digest lineage. Do not silently strip transport/tag/digest into a file that a downstream consumer expects to contain original selected references. The normalized original-upstream tag-repository set for an ITMS observation is a separate derived contract, not this discovery export. The source API shape/tenant selection and both producer/consumer file contracts must be reconciled before any handoff.

A failed command may leave a partial new output: mark it invalid and do not reuse it as success or overwrite a previous approved record. The mirror owner reviews the selected exact references and any requested inventory change against the same authoritative ISC/workspace lineage. This discovery does not update the ISC, policies, values or live DiskImages, and does not authorize concurrent mirror runs or a public-image fallback.
