# CaaS networking integration checks

The CaaS environment uses one deployment path. `values/instance.yaml` and
`values/awx.yaml` hold the common configuration. The only networking overrides
are `values/networking/netris.yaml` and
`values/networking/agentless-net.yaml`.
The AgentlessNet override disables VMaaS because that configuration has no
Kubernetes Manager; CaaS and BMaaS remain enabled for its smoke test.

```sh
# Default environment: networking provisioning is disabled.
make -C tests/integration/caas prepare
make -C tests/integration/caas run

# Netris-enabled smoke environment.
make -C tests/integration/caas destroy
make -C tests/integration/caas prepare EXTRA_VALUES=values/networking/netris.yaml
make -C tests/integration/caas run EXTRA_VALUES=values/networking/netris.yaml TEST_SUITES=networking

# AgentlessNet-enabled smoke environment.
make -C tests/integration/caas destroy
make -C tests/integration/caas prepare EXTRA_VALUES=values/networking/agentless-net.yaml
make -C tests/integration/caas run EXTRA_VALUES=values/networking/agentless-net.yaml TEST_SUITES=networking
```

Preparation generates one random test password per Kind cluster and stores it
in a mode-`0600` Helm values file under `.tmp/`. It is reused on reruns and
`destroy` removes it with the fixture workspace.

Use a fresh Kind cluster when changing the networking configuration because the
installed `NetworkClass` is immutable. `prepare` deploys the provider fixtures
as part of the environment; `run` exercises the selected configuration through
the networking Ginkgo suite. The default run also checks that disabled
provisioning creates tenant defaults without AWX manager jobs.

Pull-request CI invokes the existing `it-caas` workflow with Docker for the
default regression and for each networking override. The two enabled runs
select the `networking-smoke` spec. The suite checks manager dispatch, AWX job
execution, fake provider state, and natural resource cleanup. The Netris run
also selects BMaaS consumer coverage; the AgentlessNet run selects shared and
BMaaS consumer coverage. VMaaS lifecycle coverage remains gated on a tenant
StorageClass mapping. The complete service-by-manager matrix gate is tracked by
[OSAC-7927](https://redhat.atlassian.net/browse/OSAC-7927).

### Consumer suites (OSAC-7924)

After preparing the matching values override, run its Kind/AWX consumer
packages with `NETWORKING_CONSUMER_SUITES=shared,bmaas make -C
tests/integration/caas consumer-suites`. Scenario IDs, entrypoint mapping, and
blocking gaps are tracked in the
[`networking-scenario-matrix.md`](networking-scenario-matrix.md).

## Fixture boundaries

- The providers chart deploys the Netris fake behind an HTTPS Service. The
  networking test reads its recorded state through a local port-forward.
- AgentlessNet state is initialized once inside the Kind node and mounted into
  AWX workers through the bootstrap chart. Netris stores its fake controller
  state in the same node-local directory, so pod recreation preserves provider
  state. `destroy` removes both states with the cluster. The tests inspect
  provider records by the API IDs of the tenant they create and delete.
- The local CUDN and VTEP APIs and simulator provide the status boundary needed
  by the test. They do not run OVN traffic or prove VTEP dataplane allocation.
- For VMaaS consumer coverage, the thin virt simulator synthesizes a Running
  VMI with a tenant address from the Subnet overlay range. It does not provide
  a KubeVirt control plane or model guest dataplane.
- The external IP pool seeded during preparation is a prerequisite for tenant
  default networking. Its readiness is not lifecycle evidence.

## Design references

- [Networking decisions](../../../docs/agent-context/networking-decisions.md)
- [VMaaS networking integration tests](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-1435-vmaas-networking/design.md#integration-tests)
- [CaaS networking integration tests](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-1436-caas-networking/design.md#integration-tests)
- [BMaaS networking integration tests](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-1437-bmaas-networking/design.md#integration-tests)
