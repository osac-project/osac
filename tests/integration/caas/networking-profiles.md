# CaaS networking integration checks

The CaaS environment uses one deployment path. `values/instance.yaml` and
`values/awx.yaml` hold the common configuration. The Netris and AgentlessNet
overrides enable provider networking. Small overlays select the supported
Kubernetes Manager and DNS variations without changing the deployment path.
The AgentlessNet base override disables VMaaS because it selects no Kubernetes
Manager; CaaS and BMaaS remain enabled.

| Profile | Fabric Manager | Kubernetes Manager | Endpoint DNS | CI selection |
|---|---|---|---|---|
| Default | Netris configured, provisioning disabled | `cudn_evpn` configured | RFC 2136 | CaaS regression, excluding managed endpoints |
| Netris | `netris` | `cudn_evpn` | RFC 2136 | Consumer suites and a separate managed-endpoint row |
| Netris without Kubernetes Manager | `netris` | none; VMaaS disabled | RFC 2136 | Networking smoke and managed endpoints |
| AgentlessNet | `agentless_net` | none; VMaaS disabled | RFC 2136 | Consumer suites and a separate managed-endpoint row |
| AgentlessNet with CUDN EVPN | `agentless_net` | `cudn_evpn`; VMaaS disabled | RFC 2136 | Networking smoke and managed endpoints |
| Netris with Route 53 | `netris` | `cudn_evpn` | Route 53 | Networking smoke and managed endpoints |

The `ocp_small` managed-endpoint case executes the production endpoint job and
DNS role with real AWX. The `ocp_ci_small` regression stays in the default
profile. The Route 53 fixture accepts the production AWS client protocol and
serves the resulting records through the same authoritative DNS interface used
by the endpoint readiness check. The installer rejects `k8s_only` and
`cudn_net`; they are rejection paths, not successful profile rows.
[The OSAC-7926 coverage inventory](managed-endpoint-coverage.md) maps scenario
IDs to the deployed production paths and records remaining gaps.

```sh
# Default environment: networking provisioning is disabled.
make -C tests/integration/caas prepare
make -C tests/integration/caas run TEST_SUITES="cluster networking shared bmaas"

# Netris-enabled endpoint and smoke environment on a dedicated Kind cluster.
make -C tests/integration/caas prepare EXTRA_VALUES=values/networking/netris.yaml
make -C tests/integration/caas run EXTRA_VALUES=values/networking/netris.yaml \
  TEST_SUITES="networking bmaas shared vmaas" GINKGO_LABEL_FILTER=caas-it
make -C tests/integration/caas run EXTRA_VALUES=values/networking/netris.yaml \
  TEST_SUITES='cluster networking' \
  GINKGO_LABEL_FILTER='caas-it && (networking-smoke || managed-endpoint)'

# AgentlessNet-enabled smoke environment.
make -C tests/integration/caas destroy
make -C tests/integration/caas prepare EXTRA_VALUES=values/networking/agentless-net.yaml
make -C tests/integration/caas run EXTRA_VALUES=values/networking/agentless-net.yaml \
  TEST_SUITES="networking shared bmaas" GINKGO_LABEL_FILTER=caas-it
make -C tests/integration/caas run EXTRA_VALUES=values/networking/agentless-net.yaml \
  TEST_SUITES='cluster networking' \
  GINKGO_LABEL_FILTER='caas-it && (networking-smoke || managed-endpoint)'

# Use the corresponding CI row's EXTRA_VALUES for the other profiles.
# Create a fresh dedicated cluster before changing a networking configuration.
```

For a concurrent local Kind cluster, use distinct loopback mappings and pass
`KIND_CONFIG` and `IT_AWX_PORT` to both `prepare` and `run`. The CaaS
test helper expects the Keycloak issuer on port 8443, so its TLS route must
remain reachable there from the test process.

Preparation generates random fixture credentials per Kind cluster and stores
them in mode-`0600` Helm values files under `.tmp/`. They are reused on reruns;
`destroy` removes them with the fixture workspace.

Use a fresh Kind cluster when changing the networking configuration because the
installed `NetworkClass` is immutable. `prepare` deploys the provider fixtures
as part of the environment; `run` exercises the selected configuration through
the networking Ginkgo suite. The default run also checks that disabled
provisioning creates tenant defaults without AWX manager jobs. The standard
runner accepts `cluster`, `networking`, `shared`, `bmaas`, and `vmaas`;
`make run` passes the Ginkgo label filter to every selected package. Consumer
cases use the installed NetworkClass to skip profiles they do not support.

Pull-request CI invokes the existing `it-caas` workflow with Docker for the
default regression, the existing Netris and AgentlessNet consumer suites, and
five managed-endpoint profile rows. The managed rows select both
`networking-smoke` and `managed-endpoint`; the default run excludes managed
endpoints. Ginkgo's per-suite `--fail-on-empty` makes an empty selected suite
fail. The consumer rows retain the Netris networking, BMaaS, shared, and VMaaS
coverage and AgentlessNet networking, shared, and BMaaS coverage. The Netris
consumer specs wait up to two minutes for the tenant `caas-it-compute-tier`
StorageClass mapping and fail with an actionable error if it is unavailable.
The complete service-by-manager matrix gate is tracked by
[OSAC-7927](https://redhat.atlassian.net/browse/OSAC-7927).

### Consumer suites (OSAC-7924)

Consumer coverage uses the same `make run` entrypoint as the cluster and
networking suites. Scenario identifiers are attached to test reports for
diagnostics; they do not control profile or suite selection.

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
- The Route 53 API and RFC 2136 DNS fixture records requests and serves the
  resulting records, without contacting an external DNS provider.
- The external IP pool seeded during preparation is a prerequisite for tenant
  default networking. Its readiness is not lifecycle evidence.

## Design references

- [Networking decisions](../../../docs/agent-context/networking-decisions.md)
- [VMaaS networking integration tests](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-1435-vmaas-networking/design.md#integration-tests)
- [CaaS networking integration tests](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-1436-caas-networking/design.md#integration-tests)
- [BMaaS networking integration tests](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-1437-bmaas-networking/design.md#integration-tests)
