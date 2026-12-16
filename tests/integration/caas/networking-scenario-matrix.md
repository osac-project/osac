# Networking consumer scenario matrix (OSAC-7924)

This matrix maps Kind/AWX **consumer** scenarios onto the current CaaS
networking configurations documented in
[`networking-profiles.md`](networking-profiles.md). Profile preparation and
manager fixtures are owned by OSAC-7925; CaaS endpoint/DNS scenarios are owned
by OSAC-7926; the full CI gate is OSAC-7927.

Machine-readable scenario IDs and current configuration names live in
`internal/scenarios/matrix.go`. Success rows must name production networking
task entrypoints. CI runs consumer scenarios with the Netris and AgentlessNet
overlays; VMaaS remains blocked on tenant StorageClass mapping.

Run after preparing the matching configuration:

```bash
# After preparing values/networking/netris.yaml:
NETWORKING_CONSUMER_SUITES=bmaas make -C tests/integration/caas consumer-suites
# After preparing values/networking/agentless-net.yaml:
NETWORKING_CONSUMER_SUITES=shared,bmaas make -C tests/integration/caas consumer-suites
```

| Scenario ID | Package | Profiles | Expected | Entrypoints (summary) | Implementation |
|---|---|---|---|---|---|
| `shared-resource-lifecycle` | shared | `netris`, `agentless-net`, `networking-disabled` | success | VirtualNetwork, Subnet and SecurityGroup create/delete | Task 3 (implemented; AgentlessNet CI coverage) |
| `shared-capability-rejection` | shared | `agentless-net` | reject | FabricDomain capability gate | Task 3 (implemented; AgentlessNet CI coverage) |
| `bmaas-standalone-lifecycle` | bmaas | `netris` | success | apply/delete NetworkAttachment and DHCP lease | Task 4 (implemented; Netris CI coverage) |
| `bmaas-agentless-lifecycle` | bmaas | `agentless-net` | success | AgentlessNet attachment + fixture switch state | Task 4 (implemented; AgentlessNet CI coverage) |
| `bmaas-networking-disabled` | bmaas | `networking-disabled` | success | no manager jobs / ProvisioningDisabled | Task 4 (implemented; Kind profile run pending) |
| `vmaas-lifecycle` | vmaas | `netris` | success | K8s+Fabric NetworkAttachment with thin virt stub; delete is observed through teardown | Task 5 (implemented; tenant StorageClass mapping blocks NETWORK_READY — not waived) |
| `cross-service-isolation` | shared | `netris` | success | concurrent BMI + ComputeInstance | Task 6 (implemented; Kind StorageClass mapping blocks VMaaS — not waived) |

## Entrypoint coverage (OSAC-7927 inventory)

Fabric tasks exercised by consumer scenarios above (Netris / AgentlessNet as
selected by the profile):

| Task | Scenarios |
|---|---|
| `create_virtual_network` / `delete_virtual_network` | `shared-resource-lifecycle`, `vmaas-lifecycle`, `cross-service-isolation` |
| `create_subnet` / `delete_subnet` | `shared-resource-lifecycle`, `vmaas-lifecycle`, `cross-service-isolation` |
| `create_security_group` / `delete_security_group` | `shared-resource-lifecycle`, `vmaas-lifecycle`, `cross-service-isolation` |
| `create_fabric_domain` | `shared-capability-rejection` (reject path) |
| `apply_network_attachment` / `delete_network_attachment` | `bmaas-*`, `vmaas-lifecycle`, `cross-service-isolation` |
| `query_dhcp_lease` | `bmaas-standalone-lifecycle`, `bmaas-agentless-lifecycle` |
| ExternalIPPool / ExternalIP / NATGateway create+delete | Profile prepare + tenant defaults (OSAC-7925); shared suite can extend |

CUDN EVPN Kubernetes tasks (when the profile selects `cudn_evpn`):

| Task | Scenarios |
|---|---|
| create/delete VirtualNetwork, Subnet, SecurityGroup | `shared-resource-lifecycle`, `vmaas-lifecycle` (via dual-manager jobs) |
| apply/delete NetworkAttachment | `vmaas-lifecycle`, `cross-service-isolation` |

### Blocking gaps (not waived)

- Kind VMaaS `NETWORK_READY` may Fail until tenant StorageClass mapping exists
  for requested tiers; the thin virt stub is present and must not be counted as
  a pass when storage blocks address discovery.
- Rejected VMaaS manager combinations are outside the current consumer runner;
  the full profile matrix remains tracked by OSAC-7927.
- The networking-disabled and cross-service scenarios are catalogued but are
  not selected by the current networking consumer CI rows.

## Boundaries

- Real Fulfillment, operators/BMF, AWX, and production manager roles.
- External Netris / AgentlessNet / OVN / virt interfaces are mocked
  (including the thin Kind virt/address stub for VMaaS).
- Physical dataplane and guest SSH/ping remain e2e-only.
