# ExternalIP DNS contract fixture

Local contract tests for the ExternalIP DNS publisher against a real
authoritative BIND9 (OSAC-9156). One fixture, one publisher, one zone:
publish a protected Service's allocation, withdraw it, republish the same
FQDN through a replacement allocation, and clean up — with an unrelated
writer's records required to survive every step.

The fixture pins the evaluated publisher source
(`sigs.k8s.io/external-dns` replaced by the OpenShift fork commit
`dcf21fb2300736122b156d0977d34cf4ec7f9779`, the source reference feeding
the `ext-dns-optr-1-3-rhel-9` operand pipeline) and uses its real Service
source, TXT registry, sync policy, controller and RFC 2136 provider. Only
Kubernetes is faked: allocation Services are staged into an in-memory
cluster. Image digests are not evaluated here; source selection alone
cannot establish binary provenance.

## Running

From the repository root:

```sh
make -C tests/contract/externalip-dns test-unit  # no named required
make -C tests/contract/externalip-dns test-bind  # live contract checks
```

`test-bind` requires a real `named` binary on `PATH` or at `BIND9_BIN`
(macOS: `brew install bind`; Fedora/RHEL: `dnf install bind`). It runs
uncached and verbose, verifies the required live tests actually ran, and
preserves the `go test` exit status. Live tests sit behind the `bindlive`
build tag, so `test-unit` never needs a binary.

## What it proves

- `suite/TestWithdrawalFirst` — the withdrawal-first lifecycle: a fresh
  allocation is absent; an unannotated protected Service stays absent;
  the annotated original publishes the exact singleton IPv4 plus both
  ownership markers; withdrawal is observed as authoritative absence of
  the A record and both markers *before* the replacement exists; the
  replacement reuses the same FQDN, IPv4 and publisher through a new
  allocation with a distinct Service name and UID, and both markers name
  the replacement; final withdrawal reaches authoritative absence with
  no direct DNS repair. Every released state runs under the CI polling
  rule (30-second monotonic deadline, one reconciliation plus one
  complete direct sample per serial pass, late samples rejected), and
  the accepted RFC 2136 UPDATE operations from publication through
  cleanup are inspected. The test ends by printing a report with the
  lifecycle outcome, per-checkpoint pass counts, elapsed times, last
  answers and errors, the BIND version, the resolved source revision,
  and the registry prefix and TXT options.
- `suite/TestRejectedStates` — in disposable runs: a corrupted marker
  owner and a removed marker are each rejected precisely before any
  repair; a shortened deadline expires with actionable diagnostics; a
  responder without the AA bit can never prove absence.
- Smaller suites prove the building blocks: isolated disposable servers
  (`bind`), scoped signed access, independent marker-name derivation
  (`txtexpect`), the polling rule (`poll`), the recorded Service feed and
  traced exchanges (`publisher`), and the complete-sample checker
  (`suite/Check`).

## Isolation

Every `bind.Server` runs `named` in the foreground on `127.0.0.1` with a
private directory, high port, zone, journal and ephemeral HMAC-SHA256
key. Updates and transfers are restricted to that key; recursion, IPv6
listeners and control channels are disabled. `Stop` kills the process
group and removes only the files the server owns. Nothing touches a
shared cluster or lab, and no credentials are logged.

## Reuse

The `bind`, `txtexpect` and `poll` packages have no external-dns imports
(`poll` also has no Kubernetes imports) and are usable independently —
including by CaaS (OSAC-7938) tests that need a real authority,
independent TXT-name derivation, or a serial deadline-bounded polling
rule. The existing BIND provisioning was reviewed first (OSAC-2281 /
OSAC-7921): the Ansible driver provisions through AAP and the Python
double is a protocol fake, so neither can serve as the real
authoritative DNS this contract requires — that is the necessary
duplication explained here. The suite and publisher packages are
fixture-specific and not intended for reuse.

## Remaining qualification

This fixture delivers the withdrawal-first variant only. The
replacement-only timing with retained-TXT evidence is OSAC-9161; wiring
both into routine CI is OSAC-9162; live Infoblox qualification is out of
scope. TC-D6-03 is therefore only partially covered by this module and
must not be marked passed from it alone.
