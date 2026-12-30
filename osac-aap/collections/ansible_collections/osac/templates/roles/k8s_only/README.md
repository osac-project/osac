# k8s_only

Fabric-less Kubernetes Manager for a k8s-only NetworkClass — one that has a
`k8sManager` but no `fabricManager` (no separate physical fabric to bridge
into).

## Why this role exists

The osac-operator dispatcher resolves every networking resource kind
(VirtualNetwork, Subnet, SecurityGroup, ExternalIPPool, ExternalIP,
ExternalIPAttachment) to a single manager name per NetworkClass, then triggers
the matching AAP job template, which in turn calls
`osac.templates.{{ implementation_strategy }}` for that one role. This means
whichever role a k8sManager resolves to must expose an entrypoint for every
resource kind it needs to handle.

`k8s_only` implements the generic Kubernetes Manager task contract for
VirtualNetwork, Subnet, SecurityGroup and NetworkAttachment directly. It
shares the `cudn_evpn` manager's ownership, baseline deny and NetworkPolicy
logic (`plugins/filter/cudn.py`), but its hub network is a plain Layer 2
ClusterUserDefinedNetwork on the cluster's default transport: no VTEP, VNI,
route targets or fabric readiness step.

`create_external_ip_pool` / `delete_external_ip_pool` own the MetalLB
`IPAddressPool` and `L2Advertisement`. `create_external_ip` /
`delete_external_ip` own one address-claim ConfigMap per ExternalIP.
`attach_external_ip` / `detach_external_ip` own one MetalLB `LoadBalancer`
Service per configured protocol, sharing the claimed address.

## Dispatcher contract

`k8s_only` is an explicit Kubernetes-only profile, not a substitute for a
unified fabric manager. The operator dispatcher permits the Kubernetes fallback
for VirtualNetwork, Subnet, SecurityGroup, and ExternalIP-family resources only
when the NetworkClass selects the manager named `k8s_only`. Other Kubernetes
managers are overlay bridges and still require a `fabricManager` for those
resources.

As a result, this profile provides Kubernetes-native behavior for VMaaS
deployments without a physical fabric; it does not provide fabric-wide ACLs,
IPAM, DNAT/SNAT, or bare-metal networking semantics.

## Task Files

| Task file | Implementation |
|---|---|
| `create_virtual_network.yaml` / `delete_virtual_network.yaml` | namespace + baseline deny |
| `create_subnet.yaml` / `delete_subnet.yaml` | one Layer 2 CUDN per VirtualNetwork, owned by one Subnet |
| `create_security_group.yaml` / `delete_security_group.yaml` | NetworkPolicy |
| `apply_network_attachment.yaml` / `delete_network_attachment.yaml` | VM binding to SecurityGroup policies |
| `create_external_ip_pool.yaml` / `delete_external_ip_pool.yaml` | MetalLB `IPAddressPool` + `L2Advertisement` |
| `create_external_ip.yaml` / `delete_external_ip.yaml` | address-claim ConfigMaps |
| `attach_external_ip.yaml` / `detach_external_ip.yaml` | one MetalLB `LoadBalancer` Service per protocol |

## Not yet implemented

**NATGateway** (`create_nat_gateway`/`delete_nat_gateway`) is not implemented
by this role yet — it will be added by OSAC-7851 once NATGateway support via
an OVN EgressIP CR is validated.
