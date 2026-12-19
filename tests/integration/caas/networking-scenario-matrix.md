# Networking consumer scenario matrix (OSAC-7924)

This matrix maps Kind/AWX **consumer** scenarios onto the current CaaS
networking configurations documented in
[`networking-profiles.md`](networking-profiles.md). Profile preparation and
manager fixtures are owned by OSAC-7925; CaaS endpoint/DNS scenarios are owned
by OSAC-7926; the full CI gate is OSAC-7927.

Scenario identifiers are attached to test reports; the suites determine
applicability from the installed NetworkClass and available service
configuration. Success rows name production networking task entrypoints. The
Netris CI job selects `networking bmaas`; the AgentlessNet CI job selects
`networking shared bmaas`. Neither job selects `vmaas`, and the Netris job does
not select `shared`. VMaaS and cross-service coverage therefore require
explicit suite selection and a Netris profile with `cudn_evpn` plus the tenant
StorageClass mapping described below.

Run after preparing the matching configuration:

```bash
# After preparing values/networking/netris.yaml:
make -C tests/integration/caas run EXTRA_VALUES=values/networking/netris.yaml TEST_SUITES="networking bmaas"
# After preparing values/networking/agentless-net.yaml:
make -C tests/integration/caas run EXTRA_VALUES=values/networking/agentless-net.yaml TEST_SUITES="networking shared bmaas"
# To include VMaaS and cross-service coverage, the Netris setup must resolve
# cudn_evpn and provide the tenant mapping for caas-it-compute-tier:
make -C tests/integration/caas run EXTRA_VALUES=values/networking/netris.yaml TEST_SUITES="networking bmaas shared vmaas"
```

| Scenario ID | Package | Profiles | Expected | Entrypoints (summary) | Implementation |
|---|---|---|---|---|---|
| `shared-resource-lifecycle` | shared | `netris`, `agentless-net`, `networking-disabled` | success | VirtualNetwork, Subnet and SecurityGroup create/delete | implemented; default and AgentlessNet CI coverage |
| `shared-capability-rejection` | shared | `agentless-net` | reject | FabricDomain capability gate | implemented; AgentlessNet CI coverage |
| `bmaas-standalone-lifecycle` | bmaas | `netris` | success | apply/delete NetworkAttachment and DHCP lease | implemented; Netris CI coverage |
| `bmaas-agentless-lifecycle` | bmaas | `agentless-net` | success | AgentlessNet attachment + fixture switch state | implemented; AgentlessNet CI coverage |
| `bmaas-networking-disabled` | bmaas | `networking-disabled` | success | no manager jobs / ProvisioningDisabled | implemented; default CaaS CI coverage |
| `vmaas-lifecycle` | vmaas | `netris` + `cudn_evpn` | success | K8s+Fabric NetworkAttachment with thin virt stub; delete is observed through teardown | opt-in via `TEST_SUITES` including `vmaas`; requires the tenant mapping for `caas-it-compute-tier`; current Netris CI does not select this suite |
| `cross-service-isolation` | shared | `netris` + `cudn_evpn` | success | concurrent BMI + ComputeInstance | opt-in via `TEST_SUITES` including `shared`; requires the tenant mapping for `caas-it-compute-tier`; current Netris CI does not select this suite |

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

- For the supported Netris + `cudn_evpn` pair, VMaaS and cross-service specs
  wait up to two minutes for the tenant and its resolved
  `caas-it-compute-tier` StorageClass mapping, then fail with the missing
  prerequisite if it is unavailable. The thin virt stub is present and must not
  be counted as a pass when storage blocks address discovery. Unsupported
  manager pairs remain skipped.
- Rejected VMaaS manager combinations are outside the current consumer runner;
  the full profile matrix remains tracked by OSAC-7927.

## Boundaries

- Real Fulfillment, operators/BMF, AWX, and production manager roles.
- External Netris / AgentlessNet / OVN / virt interfaces are mocked
  (including the thin Kind virt/address stub for VMaaS).
- Physical dataplane and guest SSH/ping remain e2e-only.
