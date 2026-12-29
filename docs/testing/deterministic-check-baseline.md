# Deterministic check baseline

[OSAC-8747](https://redhat.atlassian.net/browse/OSAC-8747) cleans up
findings reproduced on `main` at `138e54a669464dc33fb5b2f0b1198334ce5608e3`.
The runs used the advisory versions and fixtures from
[#3249](https://github.com/osac-project/osac/pull/3249),
[#3250](https://github.com/osac-project/osac/pull/3250) and
[#3252](https://github.com/osac-project/osac/pull/3252).

## Local results

| Check | Baseline | Cleanup result |
| --- | --- | --- |
| ShellCheck 0.11.0 | 30 findings across 104 inputs | 0 findings. Known-bad shell and embedded shell fixtures detected. |
| actionlint 1.7.12 | 54 findings across 70 workflows | 0 findings. Known-bad workflow detected. |
| Hadolint 2.16.1 | 45 findings across 17 Containerfiles | 0 findings. Known-bad Containerfile detected. |
| Helm 3.22.0 and rendered YAML preflight | Four duplicate keys in three BMF templates | 35 rendered files with 3,210 objects and zero malformed documents or duplicate keys. The three corrected BMF objects matched the previously parsed objects. |
| Kubeconform 0.8.0 | Partial CRD and AAP schemas | Zero invalid resources and zero schema errors after the cleanup. Kubernetes 1.30 validated 3,168 objects and handed off 42 to the OpenShift pass. OpenShift 4.17 validated 3,210 objects. Both reports remain `INCOMPLETE` because of the partial overlays. |
| Buf 1.50.0 | No public API breakage | No breakage against the recorded `main` revision. The known-bad fixture detected a same-package rename. |
| CSI `make test` | No test failures | Unit and sanity tests passed. |

KubeLinter 0.8.3 passed its fixtures and reported 72 findings across 152
component objects. The Checkov image could not start locally because Podman
could not create its user namespace. Both workload policy checks remain
advisory. The two Kubeconform coverage gaps are listed below and stay visible
in every schema report.

## Scoped exceptions

The proposed review date for every row is **2027-01-26**. Reviewers are the
owning teams in [CODEOWNERS](../../CODEOWNERS).

| Rule | File and scope | Rationale | Review owner |
| --- | --- | --- | --- |
| ShellCheck `SC2034` | [release_manifest_urls.sh](../../osac-aap/tests/integration/release_manifest_urls.sh), release manifest URL declarations | The integration setup script and the prepare-aap-manifests action source the declarations. | @osac-project/maintainers |
| ShellCheck `SC2034` | [nightly-charts.sh](../../osac-installer/scripts/nightly-charts.sh), `NIGHTLY_CI_OVERLAY_VALUES` | The release workflow reads the value after sourcing the helper. | @osac-project/wg-infra |
| actionlint `syntax-check` | [check-pull-request.yaml](../../.github/workflows/check-pull-request.yaml), the exact diagnostic for job-level `cache-mode` | GitHub supports `cache-mode: read` to restrict this job to cache reads. | @osac-project/wg-infra |
| actionlint `action` | [tests.yml](../../.github/workflows/tests.yml), the missing-ref diagnostic for the `$/` references to `prepare-caas-crds`, `prepare-helm-infra`, and `prepare-helm-devstack` | GitHub resolves these actions from the workflow's own repository and commit. | @osac-project/wg-infra |
| Hadolint `DL3002` | [AAP Containerfile](../../osac-aap/Containerfile), the base stage's `USER` | Build stages install packages as root. The final stage runs as UID 1000. | @osac-project/maintainers |
| Hadolint `DL3002` | [UI Containerfile](../../osac-ui/Containerfile), the dependency and proxy builder stages' `USER` | Build stages install dependencies and compile the proxy. The production stage runs as UID 1001. | @osac-project/wg-ui |
| Hadolint `DL3002` | [Conformance Containerfile](../../tests/conformance/Containerfile), the Python builder's `USER` | The builder installs Python dependencies under the build directory. Runtime stages run as UID 1001. | @osac-project/maintainers |
| Hadolint `DL3041` | [AAP Containerfile](../../osac-aap/Containerfile), compiler and Git installation | Konflux resolves the RPMs through the [existing lock file](../../osac-aap/rpms.lock.yaml). | @osac-project/maintainers |
| Hadolint `DL3041` | [ARM64 CLI](../../osac-installer/scripts/dev-full/Containerfile.arm64-cli) and [Fedora ARM64](../../osac-installer/scripts/dev-full/Containerfile.fedora-arm64), one package install per file | The selected distributions supply architecture-matched packages and updates. | @osac-project/maintainers |
| Hadolint `DL3041` | [UI E2E Containerfile](../../osac-ui/apps/e2e-tests/container/Containerfile), the DNF and Git installation | The preparation stage uses packages and updates from UBI. | @osac-project/wg-qe |
| Hadolint `DL3041` | [Conformance Containerfile](../../tests/conformance/Containerfile), the `iproute` and `openssh-clients` installations | The runtime utilities come from the UBI package repositories. | @osac-project/maintainers |
| Hadolint `DL3008` | [Devstack CLI](../../osac-installer/charts/osac-devstack/Containerfile.cli-tools) and [TopoLVM](../../osac-installer/scripts/dev-full/Containerfile.topolvm-lvmd), one APT install per file | The selected distributions supply the packages and their updates. | @osac-project/maintainers |
| ShellCheck via Hadolint `SC2016` | [Fedora ARM64](../../osac-installer/scripts/dev-full/Containerfile.fedora-arm64), the `virt-customize` invocation | The nested guest shell expands the loop variables. | @osac-project/maintainers |
| Kubeconform partial schema | `apiextensions.k8s.io/v1` `CustomResourceDefinition` and `aap.ansible.com/v1alpha1` `AnsibleAutomationPlatform` | The pinned overlays validate selected fields. Complete version-matched schemas are required before these resources can be marked fully validated. | @osac-project/wg-infra |

The actionlint rules are limited to the cited paths and diagnostic text in
[.github/actionlint.yaml](../../.github/actionlint.yaml).
See the [GitHub Actions workflow syntax](https://docs.github.com/en/actions/reference/workflows-and-actions/workflow-syntax)
for the two supported workflow constructs.
