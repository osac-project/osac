# OSAC conformance suite core

The suite entry point is `osac-conformance`. It reads the run configuration,
expands the selected profiles from the shipped catalog into selectors, computes
a plan, runs it through the test tree's pytest adapter, applies the named
checks, and writes `conformance-report.yaml` and `junit.xml` to the results
directory.

```text
profiles -> selectors -> tests -> results -> report
```

## Marking a test

Selection is declared with pytest markers. A test joins a profile by carrying
the marker named by one of that profile's selectors. The classification marker
says whether a failure can fail a check.

| Marker | Meaning |
|---|---|
| `conformance_generic` | selected by the `generic` selector, which always applies |
| `conformance_vmaas` | selected by the `vmaas` selector (`vm` profile) |
| `conformance_bmaas` | selected by the `bmaas` selector (`baremetal` profile) |
| `conformance_caas` | selected by the `caas` selector (`cluster` profile) |
| `conformance_netris` | selected by the `netris` selector (`netris` profile) |
| `conformance_networking` | selected by the `networking` selector (`networking` profile) |
| `conformance_non_blocking` | a failure is reported in `tests[]` but never fails a check; tests are blocking by default |

A non-blocking settings check:

```python
import pytest


@pytest.mark.conformance_netris
@pytest.mark.conformance_non_blocking
def test_netris_settings_are_present() -> None: ...
```

A blocking test that counts toward both `generic` and `vm` (no classification marker needed):

```python
@pytest.mark.conformance_generic
@pytest.mark.conformance_vmaas
def test_vm_lifecycle() -> None: ...
```

- A test with no classification marker is blocking.
- A test with several selector markers counts toward every selected profile
  whose selectors match it.
- Markers are registered in `pyproject.toml`. An unregistered marker only
  produces a `PytestUnknownMarkWarning` in the child run.
- Test IDs in the plan and the report are the canonical pytest node IDs, for
  example `conformance/tests/networking/test_netris_settings.py::test_netris_settings_are_present`.

## Catalog

The catalog ships with the image and is not operator-editable. The operator
cannot add, change or remove selectors or profiles:

```yaml
# catalog.yaml
selectors:
  - id: generic
    type: marker
    markers: [conformance_generic]
  - id: vmaas
    type: marker
    markers: [conformance_vmaas]
  - id: bmaas
    type: marker
    markers: [conformance_bmaas]
  - id: caas
    type: marker
    markers: [conformance_caas]
  - id: netris
    type: marker
    markers: [conformance_netris]
  - id: networking
    type: marker
    markers: [conformance_networking]

profiles:
  - id: generic
    selectors: [generic]
  - id: vm
    selectors: [vmaas]
  - id: baremetal
    selectors: [bmaas]
  - id: cluster
    selectors: [caas]
  - id: netris
    selectors: [netris]
  - id: networking
    selectors: [networking]
```

`generic` always applies, even when the configuration does not name it. The
plan is the deduplicated union of the selected profiles' selectors.

## Building from source (developers only)

A local build is a diagnostic for a local change. It is not support evidence:
it has no published digest and does not stand in for the release's suite image.

Build from the repository root, passing the release installed on the target as
`OSAC_RELEASE`. `<release>` below is the `version` in the target's
`osac-release-info` ConfigMap:

```sh
podman build --build-arg OSAC_RELEASE=<release> \
  -f tests/conformance/Containerfile -t osac-conformance:dev .
```

The runtime image installs its OS packages from `rpms.lock.yaml`. Regenerate
that lockfile with `rpm-lockfile-prototype` whenever `rpms.in.yaml`,
`ubi.repo`, or the runtime stage's base image changes. During the image build,
`install-rpms.py` downloads each pinned RPM and verifies its SHA-256 checksum
before installing the complete closure with `rpm`.

The Red Hat base images are digest-pinned intentionally because this is a
release artifact. This is an exception to the repository's normal
floating-tag policy for Red Hat images.

Then run from the prepared run directory, which holds `config/`. Use a fresh
per-run results directory each time, not the parent `results/` directory:

```sh
mkdir -p results
run_dir=$(mktemp -d results/run-XXXXXX)
podman run --rm --userns=keep-id:uid=1001,gid=1001 \
  -e OSAC_CONFORMANCE_SUITE_IMAGE_RELEASE=<release> \
  -v "$PWD/config:/config:ro,Z" \
  -v "$PWD/$run_dir:/results:Z" \
  osac-conformance:dev run
```

Mounting the parent `results/` directory, or reusing a previous per-run
directory, makes the suite see a non-empty results directory and exit `2`
without a report.
A local build has no registry digest, so `suiteImageDigest` is empty unless
you set `OSAC_CONFORMANCE_SUITE_IMAGE_DIGEST`.

A target whose chart predates `osac-release-info` has no installed release to
pass, so the checked commands above cannot be used against it. Build from the
repository root without `OSAC_RELEASE`:

```sh
podman build -f tests/conformance/Containerfile -t osac-conformance:dev .
```

Then, from the prepared run directory, use a fresh per-run results directory as
above and run with `--skip-release-check`, leaving out the
`OSAC_CONFORMANCE_SUITE_IMAGE_RELEASE` override:

```sh
mkdir -p results
run_dir=$(mktemp -d results/run-XXXXXX)
podman run --rm --userns=keep-id:uid=1001,gid=1001 \
  -v "$PWD/config:/config:ro,Z" \
  -v "$PWD/$run_dir:/results:Z" \
  osac-conformance:dev run --skip-release-check
```

The skipped check accepts an empty suite image release, so the image needs no
`org.osac.conformance.release` label. A run with `--skip-release-check` reports
`unverified` and exits `1` even when every test passes.

## Harness tests

The runner's own unit tests live in `tests/conformance/unit/` and need no target
installation:

```sh
uv sync
uv run pytest -q tests/conformance/unit
```

CI runs them on changes under `tests/conformance/`, the shared E2E helpers they
import (`tests/e2e/core/`) and the root `pyproject.toml`, and the scheduled unit
run includes them. They are not shipped in the suite image.

## Release agreement

`list` and `run` compare the version in the target namespace's
`osac-release-info` ConfigMap with the suite image release before any test
runs. The configuration does not declare a release; the verified installed
version is what the report records. They exit `2` on a disagreement. The
operator-facing details, including the ConfigMap permission and the
development-only `--skip-release-check` escape hatch, are in the
[running guide](../../docs/guides/conformance/running-the-conformance-suite.md#release-agreement).

## Running the suite

The provider-facing configuration reference, run commands, image reference,
exit codes, report, and evidence layout are in
[docs/guides/conformance/running-the-conformance-suite.md](../../docs/guides/conformance/running-the-conformance-suite.md).

This README covers the test tree: how tests are marked and selected, the
catalog, and how to build the image from source.
