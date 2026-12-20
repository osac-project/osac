# Upgrade a Cluster with Cluster-as-a-Service

Use one request to select an OpenShift target version for a whole Cluster-as-a-Service (CaaS) cluster. OSAC upgrades the hosted control plane first. Then OSAC upgrades the participating node pools automatically.

This guide is for tenant users who can update clusters. Install the `osac` CLI. Log in with `osac login`.

## Before you begin

- Select a cluster with a ready control plane, ready workers, and observed current versions.
- Review workload disruption safeguards before large node-pool changes. In-place node upgrades evict and relocate pods. A PodDisruptionBudget can block progress if the cluster has too few nodes to keep workloads available. See [Pod disruption budgets](https://kubernetes.io/docs/concepts/workloads/pods/disruptions/#pod-disruption-budgets).

## Choose a target version

OSAC accepts a target when:

- It is a newer OpenShift semantic version than the current cluster version.
- It is no more than three minor versions newer.
- It resolves to an enabled [ClusterVersion](../../fulfillment-service/docs/CAAS.md#manage-cluster-versions) with a release image.
- Its catalog state is ACTIVE or DEPRECATED.

You can select a target by ClusterVersion catalog name or OpenShift semantic version. Selecting the currently stored target again leaves the current upgrade unchanged.

OSAC rejects:

- The same version or an older version.
- A target more than three minor versions newer.
- A missing, disabled, obsolete, or image-less ClusterVersion.

## During an upgrade

- You can monitor progress and history.
- You can make other cluster changes that do not change the target version.
- You cannot select a new target until the current upgrade reaches `SUCCEEDED`.
- You cannot cancel a running upgrade.
- A `TIMED_OUT` upgrade remains active.
- The control plane upgrades first. OSAC schedules node pools after the control plane reaches the target.
- If you delete a participating node set during an upgrade, OSAC stops including it in the upgrade. The aggregate status reflects the remaining participants.
- If you add a node set during an upgrade, OSAC creates it with the target version. The new node set does not participate in the upgrade.

## How a whole-cluster upgrade works

`Cluster.spec.version` sets the version for the control plane and every participating node set. OSAC applies the same target to the control plane and all participating node pools.

When OSAC accepts an upgrade request:

1. It records one aggregate progress entry in `Cluster.status.upgrade_history`.
2. It upgrades the hosted control plane first.
3. After the control plane reaches the target, OSAC schedules the participating node pools.
4. Each node pool reports its observed version independently.
5. OSAC marks the upgrade as `SUCCEEDED` when the control plane and all participating node pools reach the target.

You can select a new target after the current upgrade reaches `SUCCEEDED`. A `TIMED_OUT` upgrade remains active.

## Request an upgrade with the CLI

Run the commands from any directory where the `osac` executable is available. Set the cluster and target identifiers, then run:

```bash
CLUSTER="<cluster-id-or-name>"
TARGET="<catalog-version-name-or-semantic-version>"
osac upgrade cluster "$CLUSTER" --version "$TARGET"
```

OSAC accepts the request and returns immediately. Monitor the upgrade with `osac describe cluster`.

`--version` accepts a ClusterVersion catalog name or an OpenShift semantic version. The CLI resolves both with the same rules that it uses during cluster creation. Selecting the currently stored target again leaves the current upgrade unchanged.

## Request an upgrade with the API

### REST

Send `PATCH` with an explicit `update_mask` query parameter:

```http
PATCH /api/fulfillment/v1/clusters/$CLUSTER_ID?update_mask=spec.version&lock=true
Content-Type: application/json

{
  "metadata": {
    "version": <current-metadata-version>
  },
  "spec": {
    "version": {
      "name": "4-18-0"
    }
  }
}
```

Replace `<current-metadata-version>` with the numeric version from the latest cluster. The query parameter must name the complete `spec.version` field. This tells OSAC to replace the whole ClusterVersion reference.

### Generated gRPC client

You can send the same request with a generated `osac.public.v1.Clusters/Update` client. Set these request fields:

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

For an upgrade-only request, use a mask that contains only `spec.version`. If an update also changes other fields, include the complete `spec.version` path with the other valid paths.

### Full-object updates

A direct gRPC `Clusters.Update` request without an `update_mask` replaces the full object. Use this method only when your client cannot send a field mask:

1. Get the latest cluster.
2. Copy the complete object.
3. Change only `spec.version`.
4. Preserve `metadata`, `spec.node_sets`, and every other editable field.
5. Omit output-only status values.
6. Enable `lock` and retain the current `metadata.version` so that OSAC rejects a concurrent update instead of overwriting it.

The OSAC console submits the same whole-cluster target through `Cluster.spec.version`.

## Monitor progress and history

Run:

```bash
osac describe cluster "$CLUSTER"
```

The output shows the current control-plane version, the current version of each node set, and the aggregate upgrade history. The following example shows the fields that matter during an upgrade:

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
- `status.upgrade_history`: one aggregate entry per whole-cluster upgrade, newest first. OSAC retains the newest 100 upgrades.

Each history entry records:

- `source_version`: the control-plane version observed when OSAC accepted the request.
- `target_version`: the whole-cluster target.
- `accepted_time`: when OSAC accepted the request.
- `state_transition_time`: when the upgrade entered its current state.
- `state`: the aggregate state.
- `message`: a short status note for the current upgrade. It names the first component that timed out when the state is `TIMED_OUT`. It is empty after the upgrade reaches `SUCCEEDED`.

| State | Meaning |
|-------|---------|
| `UNSPECIFIED` | No upgrade is in progress. |
| `PENDING` | OSAC accepted the request and is preparing the upgrade. |
| `PROGRESSING` | OSAC is upgrading the control plane, or the control plane is complete and OSAC is upgrading the node pools. |
| `TIMED_OUT` | The upgrade is taking longer than expected. OSAC continues monitoring. |
| `SUCCEEDED` | The control plane and all participating node pools reached the target. |

## Interpret timeouts and errors

A timeout or an error does not end the upgrade. OSAC keeps monitoring the cluster and continues to work toward the target.

When an upgrade is `TIMED_OUT`:

- OSAC continues to monitor progress.
- The history message names the first component that timed out.
- A node set whose `observed_version` remains below the target is still upgrading.
- The upgrade becomes `SUCCEEDED` only after every participating node pool and the control plane reach the target.

The following reasons are common, representative examples, not an exhaustive diagnostic procedure.

| Reason | Examples | Remediation |
|--------|----------|-------------|
| Slow progress | Large release-image download, slow network transfer, or gradual workload eviction | Continue monitoring. Verify network and registry health. Contact the platform owner if progress remains slow. |
| Workload disruption safeguards | A PodDisruptionBudget blocks eviction, or the cluster has too few nodes to keep workloads available during in-place node drains | Restore workload health. Add node capacity, or ask the workload owner to adjust disruption safeguards temporarily so nodes can drain and the upgrade can continue. |
| Image or registry availability | The release image is missing, unreachable, or uses wrong credentials. The registry is unhealthy. | Ask the registry or platform owner to restore access, correct credentials, and verify that the image can be pulled. |
| Infrastructure and capacity | Nodes are unhealthy, capacity is insufficient, storage or network dependencies are unhealthy, or OpenShift operators are unstable | Ask the infrastructure owner or SRE to restore health and capacity. |
| Platform error | OSAC or OpenShift reports an error without an obvious tenant-side cause | Collect the cluster ID, target version, aggregate history, and affected component. Contact support or SRE. |

After you, automatic recovery, or an SRE resolves the blocker, OSAC continues the same upgrade.

For deeper OpenShift diagnostics, see [Performing a cluster update](https://docs.openshift.com/container-platform/latest/updating/updating_a_cluster/updating-cluster.html), [Troubleshooting a cluster update](https://docs.redhat.com/en/documentation/openshift_container_platform/4.18/html/updating_clusters/troubleshooting-a-cluster-update), [Image pull secrets](https://docs.redhat.com/en/documentation/openshift_container_platform/4.18/html/images/managing-images#using-image-pull-secrets), and [Registry](https://docs.openshift.com/container-platform/latest/registry/registry-overview.html).

## Recovery and limitations

- If the control plane does not finish its upgrade, the node pools stay at the current version.
- Node pools progress independently after OSAC schedules them. An error on one node pool does not stop the other participating node pools.
- You cannot cancel a running upgrade.
- If you delete a participating node set during an upgrade, OSAC stops including it and later clears its stale status entry.
- Each node pool uses the whole-cluster target.

For the broader CaaS workflow, see the [Cluster-as-a-Service User Guide](../../fulfillment-service/docs/CAAS.md).
