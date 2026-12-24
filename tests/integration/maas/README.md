# MaaS WorkloadCluster integration tests

These tests run the real OSAC Fulfillment and operator stack on one Kind
cluster and a second Kind cluster that serves the ACM `ManagedCluster` API.
The ACM side uses the API schema and test objects, not ACM controllers. The
suite covers WorkloadCluster registration, projection, reconciliation and
status feedback across those boundaries.

From the repository root, install the prerequisites used by the setup script
(`go`, `make`, `helm`, `uv`, `kind`, `kubectl`, `oc`, `podman`, `jq`, and
`grpcurl`), then run:

```bash
tests/integration/maas/run-kind.sh --setup-only
tests/integration/maas/run-kind.sh
tests/integration/maas/run-kind.sh --cleanup-only
```

The CI integration job installs these tools and always runs cleanup. The setup
builds local Fulfillment and operator images and installs the dev profile; it
does not require ACM or external infrastructure.
