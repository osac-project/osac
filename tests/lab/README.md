# tests/lab: the E2E lab contract

Code that depends on the OSAC version under test lives in this repository, behind a versioned contract, so that
lab backends (osac-test-infra) call `python3 -m tests.lab <subcommand>` from an OSAC checkout instead of
duplicating OSAC-coupled logic. Runtime code here imports only the Python standard library.

## Versioning

Bump `CONTRACT_VERSION` only for a breaking change; additions keep the number.

## Subcommands

- `contract-version`: print the contract version.
