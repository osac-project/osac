# Advisory CI quality checks

The separate, non-required `Advisory linters` workflow runs three
repository-wide static checks during OSAC-8745 baseline cleanup. Findings
appear in the logs and workflow summary. Setup or scan errors appear as
`INCOMPLETE`. Fast-track pull requests and merge-queue entries skip the scan
unless the emergency `CI_GATING_ENABLED=false` override is set. When the scan
is skipped, the job summary reports `SKIPPED` so a green check is not mistaken
for a completed scan.

## Scope and exclusions

| Check | Inputs | Configuration |
|---|---|---|
| ShellCheck | Tracked first-party shell files, including scripts with shell shebangs and installer/dev/test scripts | `--severity=warning`; findings below warning are omitted |
| actionlint | Every tracked `.yml` and `.yaml` workflow under `.github/workflows/` | Pinned ShellCheck is passed explicitly, so inline workflow shell is checked |
| Hadolint | Every tracked first-party file named `Containerfile` or `Containerfile.*`, including installer chart, dev, and test builds | Pinned release defaults; all reported levels are retained |

Vendored or generated inputs are excluded: `osac-aap/vendor/`,
`osac-aap/charts/`, and
`osac-aap/execution-environment/ansible-builder-scripts/`. Hadolint scans
first-party installer build files under `osac-installer/charts/`. The advisory
runner enumerates tracked files directly, so its installer Containerfile
coverage does not change the global `.pre-commit-config.yaml` exclusion or
expand the required all-files pre-commit run. There are no linter suppressions
or rule allowlists in this advisory setup.

## Pins and local commands

`tools/advisory-linters.py` uses Python 3 and Git. Its first run needs network
access to download the Linux x86_64 release assets. It verifies the pinned
SHA-256 digests, verifies extracted binary digests, and checks each tool's
reported version. Binaries are cached in a user-owned directory under
`RUNNER_TEMP`, `XDG_CACHE_HOME`, or `~/.cache`, in that order. Symlinked cache
directories and caches writable by other users are rejected.

| Tool | Pinned release asset | Release asset SHA-256 |
|---|---|---|
| ShellCheck `0.11.0` | [Linux x86_64 tarball](https://github.com/koalaman/shellcheck/releases/download/v0.11.0/shellcheck-v0.11.0.linux.x86_64.tar.xz) | `8c3be12b05d5c177a04c29e3c78ce89ac86f1595681cab149b65b97c4e227198` |
| actionlint `1.7.12` | [Linux amd64 tarball](https://github.com/rhysd/actionlint/releases/download/v1.7.12/actionlint_1.7.12_linux_amd64.tar.gz) | `8aca8db96f1b94770f1b0d72b6dddcb1ebb8123cb3712530b08cc387b349a3d8` |
| Hadolint `2.16.1` | [Linux x86_64 binary](https://github.com/hadolint/hadolint/releases/download/v2.16.1/hadolint-Linux-x86_64) | `a61d39d96e6567f80066a978f37374116392ebae7024f1e09130eb1c96402244` |

From the repository root on Linux x86_64, run the same command used by CI:

```bash
python3 tools/advisory-linters.py
```

The runner first checks clean and known-bad temporary fixtures, then scans all
tracked inputs in scope. To run only the fixture checks:

```bash
python3 tools/advisory-linters.py --self-test-only
```

The runner returns zero for findings and a nonzero exit status for setup,
fixture, or scan failures. CI allows eight minutes for the runner and reports
failures and timeouts as `INCOMPLETE`.

## Initial baseline

Captured from `origin/main` at
`ebc43d422194aaec86cbfce6e69d2796dfa64163` on 2026-12-17, using the pins above
on Linux x86_64. Durations measure the scans only, excluding downloads and
fixture checks.

| Tool | Inputs | Findings | Files with findings | Scan time |
|---|---:|---:|---:|---:|
| ShellCheck | 107 | 33 | 21 | 19.135s |
| actionlint | 68 | 52 | 7 | 4.641s |
| Hadolint | 17 | 44 | 16 | 0.424s |

The ShellCheck rerun found 33 findings in 21 files; Jira's initial estimate was
28 findings in 16 files. This document records the fresh scan at the SHA above, captured after fetching `origin/main`.
The per-finding output remains available in CI logs, and every run reports its
own counts and timing.

### ShellCheck baseline breakdown

By rule:

| Rule | Findings |
|---|---:|
| SC1007 | 8 |
| SC1090 | 1 |
| SC2034 | 13 |
| SC2088 | 1 |
| SC2128 | 2 |
| SC2148 | 1 |
| SC2155 | 2 |
| SC2164 | 1 |
| SC2174 | 1 |
| SC2178 | 1 |
| SC2188 | 2 |

By file:

| File | Findings |
|---|---:|
| `osac-aap/tests/integration/release_manifest_urls.sh` | 4 |
| `osac-aap/tests/integration/run_tests.sh` | 1 |
| `osac-aap/tests/integration/setup_test_env.sh` | 1 |
| `osac-installer/charts/osac-devstack/files/configure-awx.sh` | 1 |
| `osac-installer/charts/osac-devstack/files/install-virt.sh` | 1 |
| `osac-installer/charts/osac-infra/files/hooks/ensure-mcp-exchange-secret.sh` | 1 |
| `osac-installer/scripts/dev-full/install-awx.sh` | 2 |
| `osac-installer/scripts/dev-full/install-virt-node-setup.sh` | 1 |
| `osac-installer/scripts/dev-full/install-virt.sh` | 1 |
| `osac-installer/scripts/dev-full/kind-load-image.sh` | 1 |
| `osac-installer/scripts/dev-full/kind-runtime.sh` | 2 |
| `osac-installer/scripts/nightly-charts.sh` | 1 |
| `osac-installer/scripts/oc.sh` | 1 |
| `osac-installer/scripts/test-bmf-handoff.sh` | 3 |
| `osac-installer/scripts/test-fulfillment-auth.sh` | 3 |
| `osac-installer/scripts/test-ingress-driver-offline.sh` | 1 |
| `osac-installer/scripts/test-input-validation.sh` | 3 |
| `tests/e2e/maas/test-demo-env-safety.sh` | 1 |
| `tools/common.sh` | 2 |
| `tools/my-dashboard.sh` | 1 |
| `tools/test/statusline-osac-ai-skills-smoke.sh` | 1 |

### actionlint baseline breakdown

By check kind:

| Kind | Findings |
|---|---:|
| action | 7 |
| expression | 1 |
| runner-label | 17 |
| shellcheck | 26 |
| syntax-check | 1 |

By file:

| File | Findings |
|---|---:|
| `.github/workflows/check-pull-request.yaml` | 1 |
| `.github/workflows/flake-report.yml` | 1 |
| `.github/workflows/graphify-brain-refresh.yaml` | 1 |
| `.github/workflows/osac-build-and-publish.yaml` | 35 |
| `.github/workflows/osac-promote-to-prod.yaml` | 6 |
| `.github/workflows/publish-image.yaml` | 1 |
| `.github/workflows/tests.yml` | 7 |

### Hadolint baseline breakdown

By rule:

| Rule | Findings |
|---|---:|
| DL3002 | 4 |
| DL3003 | 13 |
| DL3007 | 4 |
| DL3008 | 2 |
| DL3015 | 1 |
| DL3040 | 1 |
| DL3041 | 6 |
| DL3045 | 1 |
| DL3059 | 6 |
| DL3062 | 1 |
| DL4006 | 3 |
| SC2016 | 1 |
| SC3014 | 1 |

By file:

| File | Findings |
|---|---:|
| `bare-metal-fulfillment-operator/Containerfile` | 1 |
| `fulfillment-service/Containerfile` | 3 |
| `osac-aap/Containerfile` | 11 |
| `osac-csi-driver/Containerfile` | 1 |
| `osac-installer/charts/osac-devstack/Containerfile.cli-tools` | 3 |
| `osac-installer/scripts/dev-full/Containerfile.arm64-cli` | 3 |
| `osac-installer/scripts/dev-full/Containerfile.fedora-arm64` | 2 |
| `osac-installer/scripts/dev-full/Containerfile.topolvm-lvmd` | 1 |
| `osac-metering/adapters/Containerfile.echo-adapter` | 2 |
| `osac-metering/adapters/Containerfile.m360-adapter` | 2 |
| `osac-metering/metering-service/Containerfile` | 2 |
| `osac-operator/Containerfile` | 1 |
| `osac-ui/Containerfile` | 3 |
| `osac-ui/apps/e2e-tests/container/Containerfile` | 4 |
| `tests/conformance/Containerfile` | 4 |
| `tests/integration/caas/Containerfile` | 1 |
