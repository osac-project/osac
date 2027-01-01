# openperouter_evpn: OSAC Kubernetes Manager for secondary VM interfaces

`osac.templates.openperouter_evpn` is the Kubernetes Manager for secondary-role
VirtualNetworks on network type `evpn`. OSAC runs each task through
`playbook_osac_network_task.yml` with `osac_job_vars`; the role publishes
`osac_result` or `osac_error` with `set_stats`. See the
[manager design](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-6121-openperouter-evpn-k8s-manager-networking/design.md).

**Not usable yet.** No registration selects the role.

## What a task creates

| Resource | Object | Content |
|---|---|---|
| VirtualNetwork | `L3VNI` `osac-vn-<ID>` in `openperouter-system` | VRF `osac-<l3_vni>` on every VM-capable node, route targets `0:<l3_vni>` |
| Subnet | `L2VNI` `osac-sn-<ID>` in `openperouter-system` | The Subnet's gateway in that VRF and the OVS bridge `br-hs-<l2_vni>` |
| | `NodeNetworkConfigurationPolicy` `osac-sn-<ID>` | Maps the physical network `osac-sn-<ID>` to the bridge |
| | `ClusterUserDefinedNetwork` `osac-sn-<ID>` | Localnet network for the namespaces labelled `subnet.osac.openshift.io/<ID>`. With `dhcp: kubernetes` it assigns the addresses of `overlay_ipv4_cidrs` except the gateway; with `dhcp: none` it assigns none |
| SecurityGroup | `ConfigMap` `osac-sg-<ID>` in the OSAC namespace on the cluster | `rules`, the `ingress` and `egress` of a MultiNetworkPolicy as canonical JSON, and `hash`, their SHA-256 |
| NetworkAttachment, in the VM's namespace | `MultiNetworkPolicy` `osac-baseline-deny-<Subnet ID>`, shared by the Subnet's VMs | Denies everything on the Subnet's network. The annotation `osac.openshift.io/attached-compute-instances` lists those VMs |
| | `MultiNetworkPolicy` `osac-sg-<SecurityGroup ID>`, shared by the group's VMs | The group's rules for the pods of those VMs, on the networks of its VirtualNetwork they are attached to |
| | The namespace label `subnet.osac.openshift.io/<Subnet ID>: "true"` | OVN-Kubernetes then creates the `NetworkAttachmentDefinition` `osac-sn-<Subnet ID>` |

- **Create** checks every object before it writes one. A foreign object with the
  name, or an owned one that differs from the input, is a final error and is not
  changed; only the rules of a SecurityGroup may differ. Missing ownership metadata and the namespace selector are restored.
  `create_subnet` also needs the VirtualNetwork's own `L3VNI`, and creates the
  policy only once the `NodeNetworkState` of every VM-capable node has the bridge,
  because NMState rejects a mapping to a missing bridge and soon gives up on it.
- **Ready** means that the network has `NetworkCreated`, that the policy is
  `Available` with an enactment of its current generation on every VM-capable
  node, and that no such node lists the VNI in the `failedResources` of its
  `RouterNodeConfigurationStatus`, reports an underlay failure, or is not `Ready`
  as a whole (`Ready` False with no failed resource, for example when the
  underlay's device is missing). A `Degraded` policy is retryable, but NMState
  does not try again until an administrator deletes the policy. A VNI with
  `ValidationFailed` is final. OpenPERouter reports only failures, so a node that
  has not seen a VNI yet looks ready.
- **`create_security_group`** is also the rule update. It replaces the `data` of
  the ConfigMap, then the rules and the annotation `osac.openshift.io/rules-hash`
  of every MultiNetworkPolicy that names the group as its owner, in all
  namespaces. Attachments make those copies, so a group without one needs no
  Subnet, network or VM. Their members and `policy-for` are kept: a copy that
  changed since it was read is read and written again, up to five times. When a
  copy fails, the others still get the new rules and the error is retryable. A
  policy that names the group but belongs to another manager, tenant or
  VirtualNetwork is a final error, and then no copy is written.
- **`delete_security_group`** removes the copies, then the ConfigMap. A ConfigMap
  of someone else with the name, or a policy as above, is a final error and
  nothing is removed.
- **`delete_subnet`** removes leftover namespace labels and MultiNetworkPolicies,
  the network, the mapping, the policy and the `L2VNI`, in that order, each after
  the one before is gone. Deleting a policy leaves its mapping on the nodes, so
  the policy first sets the mapping `absent`; when the policy is missing but the
  `L2VNI` exists, it is created again for that. Without the NMState API the task
  fails as retryable and keeps the `L2VNI`. A policy that names the Subnet but
  another manager, tenant or VirtualNetwork is a final error.
- **`apply_network_attachment`** needs the VM's namespace, which the primary
  interface's manager created, with the tenant's label, and the three objects of
  the Subnet. It lists the VM in the baseline deny, then adds it to the copy of
  each SecurityGroup, and only then labels the namespace and waits for the
  network. It returns `vm_attachment: {namespace, network}`. The policies are set
  again when they differ. It never reads the VM.
- **`delete_network_attachment`** removes the VM from the baseline deny and from
  every copy of the VirtualNetwork's groups, also one the input does not name,
  and deletes a copy without VMs. When no VM of the Subnet is left in the
  namespace, it removes the label, waits until the network is gone and deletes
  the baseline deny. When another VM is added meanwhile, it keeps the baseline
  deny and sets the label again. It never deletes the namespace, and it succeeds
  when the namespace is gone or nothing was attached.
- **Shared policies.** Tasks of several VMs and rule updates change the same
  policies. Every write is for the version that was read; after a conflict the
  policy is read and written again, up to five times, and then the error is
  retryable. A policy of someone else with the name is a final error.
- **Waits** are 5 minutes for an object to get ready and 10 minutes for one to be
  gone. A timeout is retryable.

## Cluster and credential

VMs run only on the hub, so every task acts on the hub with the job's default
credential, like `cudn_evpn` and `k8s_only`: the job pod's service account, or
the kubeconfig in `K8S_AUTH_KUBECONFIG` when the job pods run elsewhere. It must
be a service account; its namespace is the OSAC namespace.

`osac_job_vars.cluster.id` is required and names the hub in messages, but does
not select a credential yet. VMs on other clusters need the per-cluster
kubeconfig of the network manager contract (section 4.12), which arrives with
OSAC-7305. `tasks/_start.yaml` is the only place that chooses it.

## Cluster prerequisites

`create_virtual_network`, `create_subnet` and `apply_network_attachment` check
every row, in this order, before they change anything. `create_security_group`
checks only the last one; delete tasks check none. The first unmet row fails
the task as retryable with its message.

| Prerequisite | Message |
|---|---|
| `ClusterUserDefinedNetwork` (`k8s.ovn.org/v1`) is served | `ClusterUserDefinedNetwork is not available on cluster <id>` |
| `IPAMClaim` (`k8s.cni.cncf.io/v1alpha1`) is served and a MutatingWebhookConfiguration has the webhook `ipam-claims.k8s.cni.cncf.io` of the KubeVirt IPAM extensions | `KubeVirt IPAM extensions are not installed on cluster <id>` |
| A MutatingWebhookConfiguration has the webhook `mutatevirtualmachines.kubemacpool.io`, and its namespace selector does not require `allocate` | `KubeMacPool does not assign VM MAC addresses on cluster <id>` |
| `L3VNI`, `L2VNI`, `Underlay` and `RouterNodeConfigurationStatus` (`network.openperouter.io/v1alpha1`) are served | `OpenPERouter is not installed on cluster <id>` |
| An `Underlay` in `openperouter-system` selects every node labelled `kubevirt.io/schedulable: "true"`, and the node's `RouterNodeConfigurationStatus` exists and reports no underlay failure and no failure of the whole node | `OpenPERouter underlay is not ready on cluster <id>: node <node>` |
| `NodeNetworkConfigurationPolicy` (`nmstate.io/v1`) is served | `NMState is not installed on cluster <id>` |
| `MultiNetworkPolicy` (`k8s.cni.cncf.io/v1beta1`) is served and `network.operator.openshift.io/cluster` has `useMultiNetworkPolicy: true` | `MultiNetworkPolicy is not enabled on cluster <id>` |

## Task input

An input OSAC never sends fails as final. Every task checks its identity:
`cluster.id`, `tenant`, `resource` and, except for the VirtualNetwork tasks,
`virtual_network`. The other checks depend on the task.

| Input | Checked by |
|---|---|
| `vm_services` is `dhcp: kubernetes` or `none` with `default_route: false` | `create_subnet`, `apply_network_attachment` |
| `network_segment.type` is `evpn` | `create_subnet`; `apply_network_attachment` when the input has a segment |
| `network_segment.l2_vni` is a VNI | `create_subnet` |
| `network_attachment.interface.type` is `overlay` and `vm_namespace` is set; a delete without `vm_namespace` succeeds, because its apply was refused | `apply_network_attachment` |
| `target`, `network_attachment.subnet` and `security_group_ids` are API IDs | `apply_network_attachment`, `delete_network_attachment` with a `vm_namespace` |
| The Subnet's CIDR, `ipam.gateway_ipv4` and, for `dhcp: kubernetes`, `ipam.overlay_ipv4_cidrs`; the addresses outside them fit in 25 `excludeSubnets` entries | `create_subnet` |
| Every rule is `tcp`, `udp` with a port range, or `all`, for an IPv4 CIDR; `icmp` is refused | `create_security_group` |
| The VirtualNetwork has `status.l3Vni` | `create_virtual_network`, `create_subnet` |

## Tests

- Unit: `tests/unit/test_openperouter_evpn_role.py` (filters and role files) and
  `test_openperouter_evpn_playbook.py` (the role through Ansible, no cluster).
- Kind: `tests/integration/targets/openperouter_evpn`. Fixture CRDs, statuses
  and two small controllers stand in for OpenPERouter, NMState, KubeVirt and
  OVN-Kubernetes, so it proves nothing about their behavior.
