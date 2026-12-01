# Networking consumer scenario matrix (OSAC-7924)

This matrix maps Kind/AWX **consumer** scenarios onto the profile list in
[`networking-profiles.json`](networking-profiles.json). Profile preparation
and manager fixtures are owned by OSAC-7925; CaaS endpoint/DNS scenarios are
owned by OSAC-7926; the CI gate is OSAC-7927.

Machine-readable scenario IDs live in
`internal/scenarios/matrix.go`. Success rows must name production networking
task entrypoints. Unqualified profiles are never success targets.
`caas-agentless-net` remains a blocking gap and is not claimed here.

Run after a profile is prepared:

```bash
make -C tests/integration/caas profile PROFILE=<name> NETWORKING_CONSUMER_SUITES=shared,bmaas,vmaas
# or against an already prepared cluster:
make -C tests/integration/caas consumer-suites NETWORKING_CONSUMER_SUITES=shared,bmaas
```

| Scenario ID | Package | Profiles | Expected | Entrypoints (summary) | Implementation |
|---|---|---|---|---|---|
| `shared-resource-lifecycle` | shared | `bmaas-netris`, `all-services-netris-cudn-evpn`, `networking-disabled` | success | Fabric shared-resource tasks | Task 3 (implemented; Kind profile run pending) |
| `shared-capability-rejection` | shared | `bmaas-netris`, `bmaas-agentless-net` | reject | FabricDomain / capability gates | Task 3 (implemented; Kind profile run pending) |
| `bmaas-standalone-lifecycle` | bmaas | `bmaas-netris`, `caas-bmaas-netris-no-vmaas`, `all-services-netris-cudn-evpn` | success | apply/delete NetworkAttachment, DHCP lease, EIP | Task 4 (implemented; Kind profile run pending) |
| `bmaas-agentless-lifecycle` | bmaas | `bmaas-agentless-net` | success | AgentlessNet attachment + fixture switch state | Task 4 (implemented; Kind profile run pending) |
| `bmaas-networking-disabled` | bmaas | `networking-disabled` | success | no manager jobs / ProvisioningDisabled | Task 4 (implemented; Kind profile run pending) |
| `vmaas-lifecycle` | vmaas | `vmaas-netris-cudn-evpn`, `all-services-netris-cudn-evpn` | success | K8s+Fabric NetworkAttachment with thin virt stub | Task 5 (implemented; Kind StorageClass mapping may block NETWORK_READY — not waived) |
| `vmaas-contract-rejection` | vmaas | `vmaas-agentless-cudn-evpn`, `vmaas-no-kubernetes-manager` | reject | installer / NetworkClass contract | Task 5 (implemented) |
| `cross-service-isolation` | shared | `all-services-netris-cudn-evpn` | success | concurrent BMI + ComputeInstance | Task 6 (implemented; Kind profile run pending) |

## Boundaries

- Real Fulfillment, operators/BMF, AWX, and production manager roles.
- External Netris / AgentlessNet / OVN / virt interfaces are mocked.
- Physical dataplane and guest SSH/ping remain e2e-only.
