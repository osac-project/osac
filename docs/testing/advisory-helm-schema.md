# Advisory Helm and schema checks

The advisory Helm/schema workflow reports chart lint, rendering, and strict schema validation findings. It is separate
from the required `CI` aggregate: findings, setup failures, and the scan deadline remain visible but do not fail or
delay `CI`.

## Scope

The path-scoped job runs when an existing `helm-*` filter matches or when its own script, UI values fixture, workflow,
or this guide changes. It:

- Runs `helm lint` and `helm template` directly on `osac-ui/charts/ui`, using
  `tools/fixtures/osac-ui-chart-ci-values.yaml` for both commands.
- Renders the operator and CRD charts, fulfillment service, AAP, CSI driver and backends, and metering component charts.
- Renders installer CI values and every profile's infrastructure and instance charts.
- Runs `kubeconform -strict` on the component and installer render set, using Kubernetes 1.30, OpenShift 4.17, and the
  pinned CRD catalog. The Kubernetes pass hands only Route and SecurityContextConstraints to the OpenShift pass; the
  OpenShift pass uses the pinned Kubernetes 1.30 schemas as fallback.
- Preflights every rendered YAML input for parse errors and duplicate mapping keys before schema results can be reported
  as clean. The same preflight is available to the later workload-policy scanner.
- Runs clean and known-bad fixtures for Helm lint, Kubernetes, OpenShift, CRD, and the exact Kubernetes-to-OpenShift
  handoff, plus a duplicate-key preflight fixture. A failed fixture marks the scan `INCOMPLETE`.

The existing required Helm lint and admission/integration coverage are unchanged. This job does not run KubeLinter or
Checkov; workload-policy comparison is a later rollout step. No schema is globally skipped. Kubeconform's verbose empty
YAML-document records are excluded from summary reconciliation only when all resource fields are empty and the record
has no validation errors.

## Pins

| Tool or schema source | Pin |
|---|---|
| Helm | 3.22.0 |
| PyYAML | 6.0.3 |
| Kubeconform | 0.8.0; release archive SHA-256 `9bc2bffbf71f261128533edaf912153948b7ff238f9a531ae6d34466ec287883` |
| Kubernetes schemas | `yannh/kubernetes-json-schema` commit `9680ca44334f09af1a899226a45d7ec49946998c` |
| OpenShift schemas | 4.17.0 standalone strict; Route SHA-256 `0fc3a2b26268d6e9e9a9ef36823a15cb30b58f4cb9286232d20cb4c83b7d8f63`; SecurityContextConstraints SHA-256 `39b5b6babdd2294a7c5f5d657561b3c736e4d428c702fa75ca70dc9da3acc06b` |
| CRD schemas | `datreeio/CRDs-catalog` commit `d2e317b7e8745be8edec578f8fab731be1a4a345` |

The Kubeconform release archive and OpenShift schema files are SHA-256 verified before use. Kubernetes and CRD schema
URLs use immutable source commits.

## Local commands

Use Helm 3.22.0 and Python with PyYAML 6.0.3. Prepare the same chart dependencies as CI, then run the complete advisory
scan or only its clean/known-bad fixtures:

```bash
make -C osac-installer helm-infra-deps helm-devstack-deps
(cd osac-installer && helm dependency build charts/osac/)
uv run --no-project --with PyYAML==6.0.3 python tools/advisory-helm-schema-checks.py
uv run --no-project --with PyYAML==6.0.3 python tools/advisory-helm-schema-checks.py --self-test-only
```

The script downloads the digest-pinned Kubeconform and OpenShift schema assets into `${RUNNER_TEMP:-/tmp}`. Both
commands exit successfully after reporting findings or incomplete setup; inspect the printed report and per-resource
output for scan state.

## Initial baseline

Baseline source: `origin/main` at `ebc43d422194aaec86cbfce6e69d2796dfa64163`, checked before this PR's changes. The
chart sources and values are unchanged by this PR. Helm 3.22.0 rendered 10 component/UI files and 22 installer files,
containing 2,756 Kubernetes objects. Direct UI lint passed. Kubeconform reported the following existing conditions on
each schema pass; the wrapper reports both passes as `INCOMPLETE` because these resources could not all be validated.

| Check | Results | Time |
|---|---|---:|
| UI lint and complete render set | UI lint passed; 32 files and 2,756 objects rendered | 19.57s |
| Kubeconform Kubernetes 1.30 | 2,502 valid, 0 invalid, 216 errors, 38 explicit OpenShift handoffs | 18.70s |
| Kubeconform OpenShift 4.17 | 2,540 valid, 0 invalid, 216 errors, 0 skipped | 14.16s |
| Helm and schema fixtures | All 6 checks passed: malformed Helm chart rejected; clean/bad Kubernetes, OpenShift, and CRD fixtures behaved as expected; exact Route handoff verified | about 3s |

The 216 errors in each schema pass comprise 10 resources with duplicate `apiVersion`/`kind` keys, 20 with duplicate
`control-plane` keys, 10 `AnsibleAutomationPlatform` resources with no matching pinned schema, and 176
`CustomResourceDefinition` resources with no matching pinned schema. The schema catalog does not provide schemas for
those two kinds at these pins, so the wrapper records them as incomplete instead of treating them as validated. The
shared preflight now also reports the duplicate-key inputs before either schema or workload-policy scans can report
`CLEAN`.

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
