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
| `conformance_non_blocking` | a failure is reported in `tests[]` but never fails a check; tests are blocking by default |

A non-blocking settings check:

```python
import pytest

@pytest.mark.conformance_netris
@pytest.mark.conformance_non_blocking
def test_netris_settings_are_present() -> None:
    ...
```

A blocking test that counts toward both `generic` and `vm` (no classification marker needed):

```python
@pytest.mark.conformance_generic
@pytest.mark.conformance_vmaas
def test_vm_lifecycle() -> None:
    ...
```

- A test with no classification marker is blocking.
- A test with several selector markers counts toward every selected profile
  whose selectors match it.
- Markers are registered in `pyproject.toml`. An unregistered marker only
  produces a `PytestUnknownMarkWarning` in the child run.
- Test IDs in the plan and the report are the canonical pytest node IDs, for
  example `networking/test_netris_settings.py::test_netris_settings_are_present`.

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
```

`generic` always applies, even when the configuration does not name it. The
plan is the deduplicated union of the selected profiles' selectors.

## Run configuration

```yaml
# /config/conformance.yaml
osacRelease: "0.0.1"
profiles: [netris]
target:
  namespace: osac-e2e-ci                     # defaults to osac
  kubeconfig: /config/hub.kubeconfig         # target installation kubeconfig
  apiURL: https://fulfillment-internal-api-osac-e2e-ci.example
  tokenFile: /config/admin-token             # bearer token for apiURL
```

`tokenFile` is a path inside the container, not a value, so the credential
stays out of the configuration file.

## Commands

```sh
python3 -m tests.conformance list
python3 -m tests.conformance run
python3 -m tests.conformance run --plan /results/conformance-plan.yaml
```

`list` computes the plan and writes it to the results directory. `run` executes
a plan, computing one first when `--plan` is not given. Both exit 2 on a
configuration error before any test runs or when the releases disagree.

## Release agreement

`list` and `run` refuse to start unless the same OSAC release appears in all
three places:

| Value | Read from |
|---|---|
| `osacRelease` | `conformance.yaml` |
| installed release | the deployed `osac` umbrella Helm chart version in `target.namespace` |
| suite image release | `OSAC_CONFORMANCE_SUITE_IMAGE_RELEASE`, else the `org.osac.conformance.release` image label, else the image tag |

When any pair disagrees, `list` and `run` print both values and exit 2; `run`
writes no report and `list` writes no plan. This catches an image built from
`main` running against an older install even when `osacRelease` matches the
chart: the image tag or label does not. If the installed release cannot be
determined - the namespace has no deployed `osac` Helm release, has more than
one, or the kubeconfig cannot list secrets - both commands exit 2 with a
diagnostic naming the cause (kubectl's error text when it cannot list secrets).

The check reads the release from a Helm Secret, so the kubeconfig - or the
ServiceAccount of an in-cluster job - needs `get` and `list` on `secrets` in
`target.namespace`. Nothing else in the suite requires that permission. A
`forbidden` error names this requirement in the diagnostic.

Only Helm's Secret driver is read. An install made with `HELM_DRIVER=configmap`
has no release Secret, so the check reports no deployed release.

The image build stamps the label:

```sh
podman build --build-arg OSAC_RELEASE=0.0.1 \
  -f tests/conformance/Containerfile -t osac-conformance:0.0.1 .
```

An image run by digest has no tag, so set the label at build time or pass the
release explicitly:

```sh
podman run --rm -e OSAC_CONFORMANCE_SUITE_IMAGE_RELEASE=0.0.1 ...
```

With no container runtime socket, neither the label nor the tag is readable, so
an in-cluster `list` or `run` must set
`OSAC_CONFORMANCE_SUITE_IMAGE_RELEASE`.

### Skipping the release check

`--skip-release-check` runs `list` and `run` without comparing `osacRelease`,
the installed release, and the suite image release. Use it only for
development, for example to run a suite image built from `main` against the
release installed on a development host. The command prints a warning, and the
results may be wrong because the suite was not built for that OSAC release.

Both refusal paths mention the flag: a mismatch, and a target whose release
cannot be read. That way the operator knows the option exists when the check
stops a run that was deliberately meant to cross releases.

## Running the image

The operator pulls the suite image; it does not build it. The image reference is
`ghcr.io/osac-project/osac-conformance:<release>`, and the release matches the
`osacRelease` in the configuration.

### Step 1: Create the run directory

```sh
mkdir -p conformance-run/config conformance-run/results
cd conformance-run
```

### Step 2: Create the configuration

Write `config/conformance.yaml`:

```yaml
osacRelease: "0.0.1"
profiles: [netris]
target:
  namespace: osac-e2e-ci
  kubeconfig: /config/hub.kubeconfig
  apiURL: https://fulfillment-internal-api-osac-e2e-ci.example
  tokenFile: /config/admin-token
```

The two target paths are container paths. Put the files they name under
`config/`:

```sh
cp ~/.kube/config config/hub.kubeconfig
kubectl create token <service-account> -n osac-e2e-ci --duration=12h > config/admin-token
```

### Step 3: Pull and run the image

```sh
IMAGE=ghcr.io/osac-project/osac-conformance:0.0.1
podman pull "$IMAGE"
digest=$(podman image inspect --format '{{.Digest}}' "$IMAGE")

podman run --rm --userns=keep-id:uid=1001,gid=1001 \
  -e OSAC_CONFORMANCE_SUITE_IMAGE_DIGEST="$digest" \
  -e OSAC_CONFORMANCE_SUITE_IMAGE_RELEASE=0.0.1 \
  -v "$PWD/config:/config:ro" -v "$PWD/results:/results" \
  "$IMAGE" run
```

Passing the digest explicitly means no container runtime socket is needed for
the digest; the command also passes the release so the release check does not
depend on the image tag or label.

Notes:

- Rootful podman: drop `--userns=keep-id:uid=1001,gid=1001` and run
  `chown -R 1001:0 results` first.
- SELinux: append `:Z` to both `-v` mounts.
- Docker: `docker pull "$IMAGE"` and resolve the digest with
  `docker image inspect --format '{{index .RepoDigests 0}}' "$IMAGE"`, passing
  the part after `@`. Pass the same
  `-e OSAC_CONFORMANCE_SUITE_IMAGE_RELEASE=0.0.1` to `docker run`.

### Step 4: Read the results

```sh
cat results/conformance-report.yaml
cat results/junit.xml
less results/conformance.log
```

- `conformance-plan.yaml`: the tests the run selected.
- `conformance-report.yaml`: verdict, checks and per-test results.
- `junit.xml`: the same results in CI format.
- `conformance.log`: the timestamped live log.
- `tests/`: per-test evidence.
- `diagnostics/`: the redacted diagnostics bundle.

Exit codes: `0` conformant, `1` in progress, `2` configuration error before any
test ran or a release disagreement.

### Building from source (developers only)

Operators do not build the image. To exercise a local change, build and tag it
with `-t <name>:<tag>`, then use that reference as `IMAGE` in Step 3 without
pulling:

```sh
podman build --build-arg OSAC_RELEASE=0.0.1 \
  -f tests/conformance/Containerfile -t osac-conformance:0.0.1 .
IMAGE=osac-conformance:0.0.1
```

A `:dev` tag is fine as long as the image was built with
`--build-arg OSAC_RELEASE=<release>` (the label is preferred over the tag). If
the label is absent, pass `OSAC_CONFORMANCE_SUITE_IMAGE_RELEASE=<release>`.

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

## Report shape

The report has these top-level keys:

```text
osacRelease, suiteImageDigest, releaseCheckSkipped, selectors, profiles,
tests, checks, leftovers, complete, result
```

`selectors`, `profiles` and `tests` describe the run's selection, not the whole
catalog. `profiles[]` contains only the profiles the run selected, plus
`generic`, which always applies; a selected profile with no planned tests is
reported `required: false` and `skip`.
