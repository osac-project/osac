# Upgrade a Cluster with Cluster-as-a-Service

Use one request to select an OpenShift target version for a whole Cluster-as-a-Service (CaaS) cluster. OSAC upgrades the hosted control plane first and then upgrades the participating node pools automatically. You do not submit a separate upgrade request for a node pool.

This guide is for tenant users who can update clusters. It assumes that the `osac` CLI is installed and that you are logged in with `osac login`.

## Before you begin

- Select a cluster in a state that accepts an upgrade.
- Choose an available [ClusterVersion](../../fulfillment-service/docs/CAAS.md#manage-cluster-versions). The target must be a newer semantic version than the current cluster version and cannot be more than three minor versions newer. The catalog target must be an existing, enabled ClusterVersion with a disk image attached. Deleted, disabled, and obsolete targets are rejected; enabled deprecated targets are allowed.
- Do not start another target while an upgrade is active. OSAC rejects a new upgrade attempt until the active attempt finishes.
- Review workload disruption safeguards before large node-pool changes. For example, a PodDisruptionBudget can prevent safe pod eviction until enough replicas are healthy. See [Pod disruption budgets](https://kubernetes.io/docs/concepts/workloads/pods/disruptions/#pod-disruption-budgets).

## How a whole-cluster upgrade works

`Cluster.spec.version` is the only tenant-selected upgrade target. It selects the version for the control plane and every participating node set. The public node-set contract has no tenant-selectable desired version field; node-set status exposes only the read-only `observed_version`.

When OSAC accepts an upgrade request:

1. It records one aggregate attempt in `Cluster.status.upgrade_history`.
2. It upgrades the hosted control plane first.
3. After the control plane reaches the target, OSAC schedules the node pools that were selected for the attempt.
4. Each node pool reports its observed version independently.
5. The attempt becomes `SUCCEEDED` when the control plane and all participating node pools report the target.

OSAC rejects a new version target while an upgrade attempt is active. Other cluster changes, such as scaling or removing a node set, may still be accepted. A new target can be selected only after the aggregate attempt reaches `SUCCEEDED`; `TIMED_OUT` does not restore upgrade-request availability.

## Request an upgrade with the CLI

Set the cluster and target identifiers, then run:

```bash
CLUSTER="<cluster-id-or-name>"
TARGET="<catalog-version-name-or-semantic-version>"
osac upgrade cluster "$CLUSTER" --version "$TARGET"
```

`--version` accepts a ClusterVersion catalog name or an OpenShift semantic version. The CLI resolves both with the same rules used during cluster creation. Selecting the currently stored target again does not start a new attempt.

Do not use `osac edit` to change `spec.version`. It opens the full current resource and sends a mask for changed fields, but changing a nested ClusterVersion reference produces a partial-reference mask such as `spec.version.name`, which OSAC rejects. Use `osac upgrade cluster`, which sends the complete `spec.version` mask.

## Request an upgrade with the API

Use a generated gRPC client to call `osac.public.v1.Clusters/Update`. The following field values are language-independent; use your client’s generated request type to set them:

```yaml
object:
  id: "<cluster-id>"
  metadata:
    version: <current-metadata-version>
  spec:
    version:
      name: "4-18-0"
update_mask:
  paths:
    - spec.version
lock: true
```

Replace `<current-metadata-version>` with the numeric version from the fetched cluster. For an upgrade-only request, use a mask containing only `spec.version`. If an update also changes other fields, include the complete `spec.version` path alongside the other valid paths, but never use a descendant such as `spec.version.name`.

The REST endpoint `PATCH /api/fulfillment/v1/clusters/{id}` exists for cluster updates, but do not use it to select this nested version reference. The REST gateway infers a leaf mask such as `spec.version.name` from the JSON body, and OSAC rejects that partial-reference mask for an upgrade.

### Full-object updates

A direct gRPC `Clusters.Update` request whose `update_mask` is omitted replaces the full object. Use that mode only when a field mask cannot be sent:

1. Get the latest cluster.
2. Copy the complete object.
3. Change only `spec.version`.
4. Preserve `metadata`, `spec.node_sets`, and every other editable field.
5. Do not supply output-only status values.
6. Preferably enable `lock` and retain the current `metadata.version` so a concurrent update is rejected instead of overwritten.

## Request an upgrade from the console

1. Open the cluster list and select the cluster to view its details.
2. In the cluster version controls, choose **Upgrade cluster**.
3. Select one target version for the whole cluster.
4. Submit the request and monitor the same control-plane and node-set progress exposed by the CLI and API.

Do not set a separate target for a node set. The console submits the whole-cluster target through `Cluster.spec.version`.

## Monitor progress and history

Run:

```bash
osac describe cluster "$CLUSTER"
```

The output includes the current control-plane version, each node set's current version, and the aggregate upgrade history. The following example shows the fields that matter during an upgrade:

```text
Control Plane Current Version: 4.17.0

Node Sets:
    Name    Size  Current Version
    workers 3     4.17.0

Upgrade History:
    Source  Target  State        Accepted At            Last Transition        Message
    4.17.0  4.18.0  PROGRESSING  2026-12-15T09:00:00Z  2026-12-15T09:02:00Z  Control plane upgrade in progress
```

The API exposes the same information in the Cluster status:

- `status.observed_version`: the version currently observed on the hosted control plane.
- `status.node_sets[<name>].observed_version`: the version currently observed on one node set.
- `status.upgrade_history`: one aggregate entry per whole-cluster attempt, newest first. OSAC retains the newest 100 attempts.

Each history entry records:

- `source_version`: the control-plane version observed when the attempt was accepted.
- `target_version`: the whole-cluster target.
- `accepted_time`: when OSAC accepted the request.
- `state_transition_time`: when the attempt entered its current state.
- `state`: the aggregate state.
- `message`: the current explanation, including the first timed-out participant when a timeout is reported.

| State | Meaning |
|-------|---------|
| `UNSPECIFIED` | No upgrade state has been reported. Accepted attempts begin in `PENDING`. |
| `PENDING` | The request was accepted, but progress has not been observed yet. |
| `PROGRESSING` | The control plane, one or more node pools, or both are upgrading. |
| `TIMED_OUT` | The current phase exceeded its expected duration. This is a nonterminal warning; observation continues. |
| `SUCCEEDED` | The control plane and all participating node pools reached the target. |

## Interpret timeouts and errors

There is no public `FAILED` upgrade state. OSAC reports no terminal failure signal: HyperShift continues working toward version convergence, and every known condition that can block completion can be remediated by you, automatically, or by an SRE. `TIMED_OUT` is therefore a warning for the same attempt, which can still reach `SUCCEEDED`. Only success is terminal.

When an attempt is `TIMED_OUT`:

- OSAC continues observing progress.
- The history message names the first participant that timed out.
- A node set whose `observed_version` remains below the target is still lagging.
- OSAC does not create a replacement attempt.
- The attempt does not become `SUCCEEDED` until every participating node pool and the control plane reach the target.
- A new version target cannot be selected while the timed-out attempt remains active.

The following categories are common, representative examples, not an exhaustive diagnostic procedure.

| Category | Typical examples | General remediation |
|----------|------------------|---------------------|
| Slow but progressing | Network transfers, release-image downloads, or workload eviction are slower than expected. | Keep monitoring, verify network and registry health, and wait while OpenShift reports continued progress. |
| Workload disruption constraints | A PodDisruptionBudget blocks safe eviction, or an unhealthy workload cannot be relocated safely. | Restore workload health, ensure enough healthy replicas, or temporarily adjust disruption safeguards with the workload owner's approval. |
| Image or registry availability | The release image was not published, is unreachable, credentials are wrong, or the registry is degraded. | Have the platform or registry owner restore access, correct credentials, and verify that the referenced image is pullable. |
| Infrastructure and capacity | Nodes are unhealthy, capacity is insufficient, storage or networking dependencies are degraded, or OpenShift operators are unstable. | Restore the affected infrastructure and operator health before expecting upgrade progress. |
| Unexplained platform errors | The history message or OpenShift diagnostics show an error without an obvious tenant-side cause. | Contact support with the cluster ID, target version, aggregate history, and affected component. Do not cancel or start another attempt. |

After you, automatic recovery, or an SRE removes the blocker, HyperShift continues the same attempt toward `SUCCEEDED`. Do not submit another target while the current attempt is active.

For deeper OpenShift diagnostics, see [Performing a cluster update](https://docs.openshift.com/container-platform/latest/updating/updating_a_cluster/updating-cluster.html), [Troubleshooting a cluster update](https://docs.redhat.com/en/documentation/openshift_container_platform/4.18/html/updating_clusters/troubleshooting-a-cluster-update), [Image pull secrets](https://docs.redhat.com/en/documentation/openshift_container_platform/4.18/html/images/managing-images#using-image-pull-secrets), and [Registry](https://docs.openshift.com/container-platform/latest/registry/registry-overview.html).

## Recovery and limitations

- If the control plane cannot complete its upgrade, OSAC does not start node-pool work for that attempt.
- Node-pool progress is independent after node pools are scheduled. One node-pool error does not stop the other participating node pools.
- A running upgrade cannot be cancelled.
- Removing a participating node set during an active upgrade drops it from further participation in that attempt. OSAC later removes its stale live status entry. There is no public `NodeSetRemoved` state.
- Do not submit a separate node-set version upgrade. Node pools inherit the whole-cluster target and are scheduled automatically after control-plane success.

For the broader CaaS workflow, see the [Cluster-as-a-Service User Guide](../../fulfillment-service/docs/CAAS.md).
