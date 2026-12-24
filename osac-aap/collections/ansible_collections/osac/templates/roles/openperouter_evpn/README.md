# openperouter_evpn: OSAC Kubernetes Manager for secondary VM interfaces

`osac.templates.openperouter_evpn` is the Kubernetes Manager for secondary-role
VirtualNetworks on network type `evpn`. OSAC runs each task through
`playbook_osac_network_task.yml` with `osac_job_vars`; the role publishes
`osac_error` with `set_stats`. See the
[manager design](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-6121-openperouter-evpn-k8s-manager-networking/design.md).

**Not usable yet.** Every task checks its input, its cluster and the
prerequisites below, and then succeeds without creating or removing anything.
No registration selects the role, and none may until the tasks have their bodies.

## Cluster and credential

A task acts only on the cluster named by `osac_job_vars.cluster.id`, with the
kubeconfig file `/var/run/secrets/osac/clusters/<id>`. The kubeconfig must
authenticate as the service account `osac-remote-access`; its namespace is the
OSAC namespace on that cluster. The job pod's own service account is never used.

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
| An `Underlay` in `openperouter-system` selects every node labelled `kubevirt.io/schedulable: "true"`, and the node's `RouterNodeConfigurationStatus` exists and reports no underlay failure | `OpenPERouter underlay is not ready on cluster <id>: node <node>` |
| `NodeNetworkConfigurationPolicy` (`nmstate.io/v1`) is served | `NMState is not installed on cluster <id>` |
| `MultiNetworkPolicy` (`k8s.cni.cncf.io/v1beta1`) is served and `network.operator.openshift.io/cluster` has `useMultiNetworkPolicy: true` | `MultiNetworkPolicy is not enabled on cluster <id>` |

## Task input

An input OSAC never sends fails as final. Every task checks its identity:
`cluster.id`, `tenant`, `resource` and, except for the VirtualNetwork tasks,
`virtual_network`. The other checks depend on the task; delete tasks have none.

| Input | Checked by |
|---|---|
| `vm_services` is `dhcp: kubernetes` or `none` with `default_route: false` | `create_subnet`, `apply_network_attachment` |
| `network_segment.type` is `evpn` | `create_subnet`; `apply_network_attachment` when the input has a segment |
| `network_segment.l2_vni` is a VNI | `create_subnet` |
| The VirtualNetwork has `status.l3Vni` | `create_virtual_network`, `create_subnet` |

## Tests

- Unit: `tests/unit/test_openperouter_evpn_role.py` (filters and role files) and
  `test_openperouter_evpn_playbook.py` (the role through Ansible, no cluster).
- Kind: `tests/integration/targets/openperouter_evpn`. Fixture CRDs, statuses
  and a small controller stand in for OpenPERouter, NMState, KubeVirt and
  OVN-Kubernetes, so it proves nothing about their behavior.
