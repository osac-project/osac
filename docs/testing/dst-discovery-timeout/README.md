# VM create/delete extended-discovery evidence pack

Status: candidate behavior reproduced in simulation, not confirmed against real AAP.
This branch contains DST Tasks 1.01–1.03 and this evidence pack. Production behavior is unchanged.
Tasks 1.04 and 1.05 are not claimed complete.

- [Code and contract audit](audit.md)
- [Two-case deployment validation plan](validation-plan.md)
- [Message for the deployment owner](deployment-owner-request.md)
- [Portable simulation reproducer](reproduce.py)
- [Redacted simulation traces](simulation-traces.txt)

## Reproduce without AAP or a Kubernetes cluster

Prerequisites: Python 3, Git, and the Go toolchain declared by the repository.
Go dependencies must be available or downloadable. Clone this branch with the normal monorepo layout.
Run from the repository root:

```bash
python3 docs/testing/dst-discovery-timeout/reproduce.py --seed 17
python3 docs/testing/dst-discovery-timeout/reproduce.py --seed 17 --observe-finalizer
```

Both commands are expected to exit 1 at the recorded implementation.
Exit 2 means an unrelated/inconclusive execution failure. Exit 0 means the candidate no longer reproduces and needs investigation.
The script uses temporary Go overlays and does not edit source or run real infrastructure.
It checks source fragments and refuses to silently adapt if they change.
The diagnostic continuation disables only the earlier deprovision-start assertion. The finalizer oracle remains active.
These intentionally failing diagnostic runs are outside the normal passing test corpus and are not CI success checks.

The normal standalone Ginkgo command, from `osac-operator/`, is:

```bash
KUBEBUILDER_ASSETS=/nonexistent go test ./internal/controller \
  -run '^TestControllers$' -count=1 -args \
  -ginkgo.label-filter=computeinstance-dst -ginkgo.fail-on-empty \
  -dst-seed=17
```

The extended model accepts job 5001 at virtual time 0, loses its launch response, and restarts OSAC before requesting deletion.
Discovery hides the job for three minutes, while resource creation remains possible until 3m15s.
The first oracle fails at 2m1s when deprovision begins. The continuation fails at 2m2s when the ComputeInstance disappears.
No actual orphaned VM or real-AAP failure has been observed. The finalizer assertion stops the replay before late resource creation.

## Evidence boundary

The reconciler and task engine are production code. AAP, Kubernetes persistence, and guest progression are simulated in these commands.
Real API fidelity has separate Envtest coverage. That coverage does not establish AAP launch/commit/visibility guarantees.
The model does not execute the deployed Ansible workflow or custom hooks. Provider deletion fences must be validated separately.
No target Controller build or gateway configuration has been collected. No live fault injection has run.
No local AAP is created or started. The owner message is prepared for the user to send, not sent automatically.

## Checks executed for this package

- Portable deprovision replay, seed 17: expected exit 1 and the deprovision-start invariant marker.
- Portable finalizer continuation, seed 17: expected exit 1 and the finalizer invariant marker.
- Normal standalone DST suite, seed 17: passed with unavailable Envtest assets.
- The implementing agent previously reported full operator, focused Envtest, lint, and staged secret-scan passes through `e8715a802`.
- No real-AAP fault cases have run. Controller build, deployed route configuration, supported guarantees, and live correlated traces remain unavailable.
