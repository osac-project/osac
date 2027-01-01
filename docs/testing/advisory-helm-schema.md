# Advisory Helm, schema, and workload-policy checks

The separate, non-required advisory workflow reports chart lint, rendering, strict schema validation, and workload-policy
findings. Findings, setup failures, and the scan deadline remain visible outside the required `CI` workflow.

## Scope

The path-scoped workflow runs when an existing `helm-*` filter matches or when its own script, UI values fixture, workflow,
or this guide changes. It:

- Runs `helm lint` and `helm template` directly on `osac-ui/charts/ui`, using
  `tools/fixtures/osac-ui-chart-ci-values.yaml` for both commands.
- Uses the existing Helm workflow to select the operator and CRD charts, fulfillment service, AAP, CSI driver and
  backends, and metering component charts.
- Runs the existing Helm workflow's installer render steps for CI values and profile infrastructure and instance charts.
  Captures each render's YAML separately for validation.
- Runs `kubeconform -strict` on the component and installer render set, using Kubernetes 1.30, OpenShift 4.17, and the
  pinned CRD catalog. The Kubernetes pass hands only Route and SecurityContextConstraints to the OpenShift pass; the
  OpenShift pass uses the pinned Kubernetes 1.30 schemas as fallback.
- Supplies checksum-verified local **partial field overlays** for the exact `apiextensions.k8s.io/v1`
  CustomResourceDefinition and `aap.ansible.com/v1alpha1` GVKs. The overlays constrain selected fields from the
  Kubernetes 1.30 and versioned Ansible Automation Platform 2.6 API references; they are not complete API schemas.
  Both schema passes remain `INCOMPLETE` while these overlays are used, even when Kubeconform accepts every resource.
  The report labels their coverage `PARTIAL`, and a fixture exercises currently accepted gaps in CRD
  `openAPIV3Schema.properties` and AAP `spec.redis.replicas`. Missing or changed schema assets also keep the pass
  `INCOMPLETE`.
- Preflights every rendered YAML input for parse errors and duplicate mapping keys before schema results can be reported
  as clean. The same preflight is shared with the workload-policy scanners.
- Runs KubeLinter v0.8.3 and the pinned Checkov 3.4.14 image against the same rendered component/UI directory. Both
  default policy bundles remain report-only; malformed or duplicate-key input makes both scanner results `INCOMPLETE`.
- Runs clean and known-bad fixtures for Helm lint, Kubernetes, OpenShift, ServiceMonitor, both explicit schema
  overlays, the exact Kubernetes-to-OpenShift handoff, KubeLinter, and Checkov. A partial-coverage fixture proves that a clean underlying
  result for the known nested-field gaps is reported as `INCOMPLETE`. YAML preflight fixtures cover raw and
  loader-resolved duplicate keys, repeated merge directives, and a valid single merge. Duplicate-key and graph-dropped
  Checkov fixtures pass real preflight and coverage results through the production report function and verify it
  reports `INCOMPLETE`; a failed fixture also marks the scan `INCOMPLETE`.

The existing required Helm lint and admission/integration coverage are unchanged; these report-only scanners do not
replace or alter them. No schema is globally skipped. Kubeconform's verbose empty
YAML-document records are excluded from summary reconciliation only when all resource fields are empty and the record
has no validation errors.

## Pins

| Tool or schema source | Pin |
|---|---|
| Helm | 3.22.0 |
| PyYAML | 6.0.3 |
| Kubeconform | 0.8.0; release archive SHA-256 `9bc2bffbf71f261128533edaf912153948b7ff238f9a531ae6d34466ec287883` |
| KubeLinter | 0.8.3; release binary SHA-256 `618d299a3e2839c8ca9d86fce0db617be0fba41f0fecbbbfb7fbf1c04299fae1` |
| Checkov | 3.4.14; pinned image digest `sha256:88a33c2e04916457842d798cba680a7e1aaaec265235a272e2308a68d94caaee` |
| Kubernetes schemas | `yannh/kubernetes-json-schema` commit `9680ca44334f09af1a899226a45d7ec49946998c` |
| OpenShift schemas | 4.17.0 standalone strict; Route SHA-256 `0fc3a2b26268d6e9e9a9ef36823a15cb30b58f4cb9286232d20cb4c83b7d8f63`; SecurityContextConstraints SHA-256 `39b5b6babdd2294a7c5f5d657561b3c736e4d428c702fa75ca70dc9da3acc06b` |
| Kubernetes CustomResourceDefinition partial overlay | `apiextensions.k8s.io/v1`; recursive schema and conversion fields from Kubernetes `v1.30.0`; SHA-256 `144de9d2165754442935587697cd7eb162f3e0104543c9cc5f1cd1a178b859db` |
| AnsibleAutomationPlatform partial overlay | `aap.ansible.com/v1alpha1`; API and Redis replicas and the database Secret name from the versioned [AAP 2.6 API reference](https://docs.redhat.com/en/documentation/red_hat_ansible_automation_platform/2.6/reference-ansibleautomationplatform__aap_ansible_com_v1alpha1_); SHA-256 `3ca652153cd5ba8d648888f10bc0aac740fb69c42c5c75f5b41d99541f33d0bc` |
| Other CRD schemas | `datreeio/CRDs-catalog` commit `d2e317b7e8745be8edec578f8fab731be1a4a345` |

The Kubeconform release archive, OpenShift schema files, and local schema overlays are SHA-256 verified before use.
Kubernetes and CRD schema URLs use immutable source commits. The CRD overlay derives its recursive schema and
conversion definitions from the [Kubernetes v1.30.0 OpenAPI document](https://raw.githubusercontent.com/kubernetes/kubernetes/v1.30.0/api/openapi-spec/v3/apis__apiextensions.k8s.io__v1_openapi.json)
and represents the schema-or-boolean and schema-or-array unions described by the v1 API.

## Local commands

Run on Linux amd64 with Bash, jq, Helm 3.22.0, and Python with PyYAML 6.0.3. Prepare the same chart dependencies as CI,
then run the complete advisory scan or only its clean/known-bad fixtures:

```bash
make -C osac-installer helm-infra-deps
(cd osac-installer && helm dependency build charts/osac/)
uv run --no-project --with PyYAML==6.0.3 python tools/advisory-helm-schema-checks.py
uv run --no-project --with PyYAML==6.0.3 python tools/advisory-helm-schema-checks.py --self-test-only
```

The script downloads the pinned Kubeconform and OpenShift schema assets into a private temporary directory. It keeps
fixtures and rendered files in the same per-run workspace and removes the workspace on exit. Inspect the printed
report and resource output for findings or incomplete checks.

## Initial baseline

Baseline source: `origin/main` at `ebc43d422194aaec86cbfce6e69d2796dfa64163`. Helm 3.22.0 rendered 10 component/UI
files and 22 installer files containing 2,756 Kubernetes objects. Direct UI lint passed. The table shows the results for
each schema pass. Both passes report `INCOMPLETE` when validation cannot cover every rendered resource.

| Check | Results | Time |
|---|---|---:|
| UI lint and complete render set | UI lint passed; 32 files and 2,756 objects rendered | 19.57s |
| Kubeconform Kubernetes 1.30 | 2,502 valid, 0 invalid, 216 errors, 38 explicit OpenShift handoffs | 18.70s |
| Kubeconform OpenShift 4.17 | 2,540 valid, 0 invalid, 216 errors, 0 skipped | 14.16s |
| Helm and schema fixtures | All 6 checks passed: malformed Helm chart rejected; clean/bad Kubernetes, OpenShift, and CRD fixtures behaved as expected; exact Route handoff verified | about 3s |

The baseline's 216 errors in each schema pass comprised 10 resources with duplicate `apiVersion`/`kind` keys, 20 with
duplicate `control-plane` keys, 10 `AnsibleAutomationPlatform` resources, and 176 `CustomResourceDefinition`
resources. The local overlays allow Kubeconform to process the latter two groups, but their partial field coverage does
not establish complete API validation. Duplicate-key inputs remain visible to schema and workload-policy scans through
the shared loader-resolved preflight; any such input keeps the corresponding scan `INCOMPLETE`.

For scanner scope, pins, fixture expectations, and report states, see the
[advisory workload-policy guide](advisory-workload-policy.md).

Per-file error counts are the same in each schema pass:

| Render file | Resources with errors |
|---|---:|
| `components/bare-metal-fulfillment-operator-operator-crds.yaml` | 1 |
| `components/bare-metal-fulfillment-operator-operator.yaml` | 3 |
| `components/osac-aap-aap.yaml` | 1 |
| `components/osac-operator-operator-crds.yaml` | 15 |
| `installer/installer-ci-bundled-postgres.yaml` | 20 |
| `installer/installer-ci-default.yaml` | 20 |
| `installer/installer-ci-full.yaml` | 20 |
| `installer/installer-ci-no-aap.yaml` | 19 |
| `installer/profile-bmaas-ci-osac.yaml` | 20 |
| `installer/profile-bmaas-netbox-ci-osac.yaml` | 20 |
| `installer/profile-caas-ci-osac.yaml` | 20 |
| `installer/profile-dev-osac.yaml` | 20 |
| `installer/profile-full-ci-osac.yaml` | 20 |
| `installer/profile-vmaas-ci-osac.yaml` | 17 |

## Schema overlay verification

Using the saved baseline render set above (no chart rerender was available in this local environment), Kubeconform 0.8.0
accepted all 176 rendered `apiextensions.k8s.io/v1` CustomResourceDefinitions and all 10 rendered
`aap.ansible.com/v1alpha1` resources with the local overlays: 186 valid, 0 invalid, and 0 schema errors in about
17 seconds. This only demonstrates acceptance under selected overlay fields, not full API validation. The overlays
still accept unrecognized schema type names and unvalidated AAP resource requirements. A fixture verifies that those
gaps keep the result `INCOMPLETE`. Negative fixtures cover CRD scope, root and nested `required` fields, conversion
strategy, AAP logging, API and Redis replica counts, and the database Secret name. The shared preflight fixtures
reject raw and loader-resolved duplicate keys, repeated merge keys, and invalid calendar scalars; the scalar fixture
also verifies later inputs are scanned and the production Kubeconform report remains `INCOMPLETE` without losing
earlier rows.
