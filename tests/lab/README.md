# tests/lab: the E2E lab contract

Code that depends on the OSAC version under test lives in this repository, behind a versioned contract, so that
lab backends (osac-test-infra) call `python3 -m tests.lab <subcommand>` from an OSAC checkout instead of
duplicating OSAC-coupled logic. Runtime code here imports only the Python standard library.

## Versioning

Bump `CONTRACT_VERSION` only for a breaking change; additions keep the number.

## Subcommands

- `contract-version`: print the contract version.
- `image-values --images-json '{"<var>": "<image>"}'`: print the Helm values (JSON) that point a deployment at the
  given component images. Empty images are ignored; an unknown var or invalid JSON exits 2 with a message on stderr.
- `required-env SUITE`: print, space separated, the environment variables the suite needs (an empty line when it
  needs none). Suites: `vmaas bmaas stretched full caas storage metering references maas caas_networking maas_networking`. An unknown suite exits 2.
- `run-tests SUITE --reports DIR [--filter EXPR]`: run every pytest run of the suite from the repository root, with
  JUnit XML in `DIR`. Every run executes even after a failure; the exit code is the first non-zero one. `--filter` is
  a pytest `-k` expression (for `full` it is wrapped as `(EXPR) and <base filter>`). `vmaas` is one ordered module, so
  a filter on it exits 2. A test path listed in `suites.py` must exist (unit-tested), so no lab ever skips a missing
  file. A suite with no runs is a name the lab accepts whose tests do not exist yet; run-tests fails on it.

## Component list

`components.json` is the list of images a lab builds for an OSAC checkout: a plain JSON array whose entries carry
`var`, `image_key`, `containerfile`, `context` (null = the containerfile's directory), `build_type`,
`build_by_default` and `required_for_branch`. test-infra reads it with jq (build script) and Ansible, and
`tests/lab/images.py` maps each `var` to Helm values. Adding a component (a new entry plus its mapper in
`images.py`) is an additive change and does not bump `CONTRACT_VERSION`.
