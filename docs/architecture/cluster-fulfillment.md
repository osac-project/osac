# Cluster Fulfillment

Cluster fulfillment is the process of provisioning OpenShift clusters on-demand
for tenants. OSAC uses a template-based approach that enables Cloud Service
Providers (CSPs) to offer standardized cluster configurations while maintaining
flexibility to customize the underlying infrastructure and deployment process.

## Overview

Cluster fulfillment in OSAC leverages Red Hat Advanced Cluster Management
(RHACM) to deploy OpenShift clusters using the Hosted Control Planes
architecture. This approach allows control plane components to run as pods on a
Management Cluster while worker nodes can run on bare metal servers or virtual
machines. By "hosting" control planes as pods on a management cluster, more
control planes can run on a given set of hardware, achiving better density and
resource utilization.

The cluster fulfillment workflow follows the general pattern described in the
[main architecture document](README.md#workflow), with specific implementations
for cluster provisioning:

1. A cluster request is submitted to the Fulfillment Service API
2. The Fulfillment Service schedules the request to a Management Cluster
3. The OSAC Controller on the Management Cluster processes the request and launches AAP job templates
4. Ansible Automation Platform executes the cluster provisioning workflow using template-based automation
5. Status is continuously synchronized back through the controller to the Fulfillment Service

## Components

### Fulfillment Service - Cluster API

The Fulfillment Service provides gRPC and REST APIs for managing cluster
lifecycle operations:

**Private API Operations** (`proto/private/osac/private/v1/clusters_service.proto`):
- `Create`: Request a new cluster deployment
- `Get`: Retrieve cluster details and status
- `List`: List all clusters for a tenant
- `Update`: Modify cluster configuration
- `Delete`: Request cluster deletion
- `Signal`: Indicate that something changed and may require reconciliation (gRPC only, no HTTP endpoint)

**Cluster Request Model** (`proto/private/osac/private/v1/cluster_type.proto`):

A cluster request includes:
- `template` or `catalog_item`: The provisioning template or published catalog offering
- `template_parameters`: A map of parameters specific to the selected template
- `node_sets`: A nonempty map of worker groups, keyed by node-set identifier, each containing:
  - `size`: Positive number of nodes in the set
  - Either `bare_metal.instance_type` (BareMetalInstanceType hardware profile) or
    `virtual_machine.instance_type` (InstanceType virtual-machine profile)

Specify node sets in your request, or use a catalog item that provides them. Cluster templates do
not supply node sets. Bare-metal workers must use BareMetalInstanceTypes from the shared tenant.
When attaching a network, each selected bare-metal type must have a fabric port.

**Public API Operations** (`proto/public/osac/public/v1/clusters_service.proto`):

The public API exposes tenant-facing operations at `/api/fulfillment/v1/clusters`:
- `List`: List clusters visible to the current tenant
- `Get`: Retrieve cluster details and status
- `Create`: Create a new cluster
- `Update`: Modify cluster configuration (partial updates via `FieldMask`)
- `Delete`: Delete a cluster
- `GetKubeconfig` / `GetKubeconfigViaHttp`: Retrieve the admin kubeconfig for a provisioned cluster (gRPC returns a string field; HTTP variant at `/api/fulfillment/v1/clusters/{id}/kubeconfig` returns YAML directly with `application/yaml` content type)
- `GetPassword` / `GetPasswordViaHttp`: Retrieve the admin password for a provisioned cluster (gRPC returns a string field; HTTP variant at `/api/fulfillment/v1/clusters/{id}/password` returns plain text)

The public API uses CEL-based filtering for List operations and supports optimistic locking on Update via the `lock` field.

**Cluster Status**:

The cluster status provides real-time information about the deployment:
- `state`: Overall cluster state (PROGRESSING, READY, FAILED)
- `conditions`: Detailed conditions tracking specific aspects of the cluster (PROGRESSING, READY, FAILED, DEGRADED)
- `api_url`: Kubernetes API endpoint for the provisioned cluster
- `console_url`: OpenShift web console URL
- `node_sets`: Current status of node sets (may differ from spec when changes are in progress)
- `hub`: The Management Cluster ID where the cluster is hosted (private API only)

### Management Cluster Scheduling

The Fulfillment Service implements a scheduling algorithm to select an
appropriate Management Cluster for each request
(`fulfillment-service/internal/controllers/cluster/cluster_reconciler_function.go`):

1. **Hub Selection**: Currently uses random selection from available Management Clusters. Future enhancements may consider:
   - Capacity and resource availability
   - Geographic or availability zone preferences
   - Load balancing across hubs
   - Tenant affinity rules

2. **ClusterOrder Creation**: Once a Management Cluster is selected, the Fulfillment Service creates a `ClusterOrder` custom resource in that Hub's configured namespace (not a tenant-specific namespace). This object contains:
   - The selected template ID
   - Template parameters
   - Node requests translated from the resolved node sets: `numberOfNodes` and
     `bareMetal.instanceType` (the selected shared BareMetalInstanceType name)
   - A Cluster ID label and a tenant annotation checked against the private authoritative Cluster

The ClusterOrder serves as the bridge between the Fulfillment Service and the
OSAC Controller running on the Management Cluster. Its worker controller fetches the authoritative
Cluster to derive tenant ownership, and creates worker BMIs through the fixed shared
`osac.templates.bm_host_provisioning` template with shared BMITs. The fulfillment BMI carries a
`cluster-order` correlation label and `owner-reference=ClusterOrder/<name>` annotation, and its
Kubernetes CR receives the tenant annotation and BMI UUID label, not the API owner-reference
annotation. Reuse, rebuild and deletion check the fetched BMI's tenant, expected name and
owner association; old
`system`-owned workers are not automatically adopted or deleted. BMI reconciliation currently
chooses its Hub independently: **same-Hub placement in multi-Hub deployments is not yet ensured**.

### OSAC Controller - ClusterOrder Processing

The OSAC Controller is a Kubernetes controller running on each Management
Cluster that reconciles ClusterOrder resources
(`osac-operator/internal/controller/clusterorder_controller.go`).

**ClusterOrder Custom Resource** (`osac-operator/api/v1alpha1/clusterorder_types.go`):

The ClusterOrder CRD spec defines:
- `templateID`: Identifies which cluster template to use
- `templateParameters`: JSON-encoded string of template-specific parameters
- `nodeRequests`: Array of node request objects, each with `bareMetal.instanceType` (selected
  BareMetalInstanceType name) and `numberOfNodes` (count)
- `pullSecret`: Credentials for container image repositories (optional, defaults to provider's)
- `sshKey.id`: Canonical fulfillment Secret ID of the cluster's registered SSH
  public key (optional, immutable, and defaults to the provider's). Key material
  is resolved by the operator only when launching provisioning jobs and creating
  bare-metal workers; it is never persisted in the ClusterOrder. The registered
  Secret's `public_key` value may hold one key or a bundle of up to 10
  OpenSSH public keys, one per line, at most 16 KiB total; every worker of the
  cluster authorizes every key of the bundle. An explicit reference replaces
  the provider default; keys are never merged across Secrets, and editing a
  registered Secret is not a key-rotation mechanism — already-provisioned
  workers keep the keys they booted with.
- `releaseImage`: OCP release image URL controlling the OpenShift version (optional, defaults to template's)
- `network`: Cluster networking configuration with `podCIDR` and `serviceCIDR` (optional)

The provider default the `sshKey.id` bullet falls back to is the `ssh_public_key`
entry of the deployment's cluster-credentials Secret. It accepts the same
bundle format; each non-blank line must be a complete OpenSSH public key:

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: default-cluster-credentials
  namespace: fulfillment-aap
stringData:
  ssh_public_key: |-
    ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIHPBQN+RDM8RDva2iiZjnuOYGGdFUI4t4bX1JefSZWgo admin@example.com
    ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABAAQCZeO8Rg30F9PI507edpoKStXLZA8NgArfKYb6PJbaxL1uJ7w9Yy1j ops@example.com
```

(`example.com` placeholder material; CRLF line endings are accepted and
normalized at parse time. The Secret's name and namespace are the cluster
settings defaults shown here; a deployment can pin its own.)

The ClusterOrder CRD status tracks:
- `phase`: Overall state (Progressing, Failed, Ready, Deleting)
- `conditions`: Detailed conditions (Accepted, Progressing, ControlPlaneAvailable, Available)
- `clusterReference`: References to the created namespace, HostedCluster, ServiceAccount, and RoleBinding
- `jobs`: Chronological history of provision and deprovision operations with job state, timestamps, and error details
- `desiredConfigVersion`: Hash of the current spec used to detect changes that require re-provisioning

**Reconciliation Loop**:

When a ClusterOrder is created or updated, the controller performs these steps:

1. **Status Initialization**: Sets the phase to "Progressing" and initializes status conditions

2. **Infrastructure Preparation**: Creates prerequisite Kubernetes objects:
   - **Namespace**: A dedicated namespace for the cluster (named after the cluster ID)
   - **ServiceAccount**: Identity for cluster-related automation
   - **RoleBindings**: RBAC permissions for the service account to manage cluster resources

3. **AAP Job Launch**: Launches the cluster provisioning workflow template via the AAP REST API:
   - The template receives the complete ClusterOrder specification in `ansible_eda.event.payload` format.
   - AAP runs a playbook that creates or updates all relevant k8s resources, including the HostedCluster and NodePool. See below for details.
   - The operator stores the AAP job ID in ClusterOrder status and polls until the job completes.

4. **HostedCluster Monitoring**: While the AAP job runs, the controller watches for a HostedCluster resource (created by the Ansible automation) and monitors its conditions:
   - Waits for the control plane to become available
   - Monitors that the cluster is not degraded
   - Tracks NodePool size

5. **Status Synchronization**: Continuously updates the ClusterOrder status based on the HostedCluster state, including:
   - Phase transitions (Progressing → Ready or Failed)
   - Condition updates
   - Cluster reference information (namespace, resource names)

6. **Deletion Handling**: When a ClusterOrder is deleted:
   - Launches the cluster deletion workflow template via the AAP REST API
   - Ensures all associated cluster resources are cleaned up
   - Uses finalizers to prevent premature deletion

### Ansible Automation Platform - Cluster Provisioning

AAP orchestrates cluster provisioning when the OSAC operator launches workflow templates.

**Cluster Templates in AAP:**

Templates are named with the configured prefix (for example, `osac-create-hosted-cluster` and `osac-delete-hosted-cluster`). The operator resolves template names from resource type and operation.

When launched, AAP runs the appropriate workflow template for cluster creation or deletion.

**Cluster Creation Playbook** (`osac-aap/playbook_osac_create_hosted_cluster.yml`):

The main cluster creation workflow consists of these phases:

1. **Infrastructure Preparation**:
   - Extracts template information from the ClusterOrder
   - Determines the working namespace
   - Acquires a cluster lock to ensure safe concurrent operations
   - Adds an infrastructure finalizer to the ClusterOrder to track cleanup

2. **Template Execution**:
   - Dynamically includes the selected cluster template's `install` tasks
   - Templates are Ansible roles located at a file path specified in the `osac_template_collections` variable
   - Each template provides a standardized interface while allowing customization of the underlying implementation

3. **Cluster Infrastructure Creation**:
   - Creates or updates a HostedCluster resource
   - Provisions worker nodes according to each `nodeRequests[].bareMetal.instanceType`
   - Configures networking, ingress, and external access

## Cluster Templates

Cluster templates are implemented as Ansible roles that define how clusters are
provisioned. Each template:

- Accepts standardized parameters (defined via role argument validation)
- Can customize cluster configuration, pre-installed software, and infrastructure details
- Implements an `install.yaml` tasks file that performs the provisioning
- Implements a `postinstall.yaml` tasks file that performs tasks such as cluster configuration or software installation
- Implements a `delete.yaml` tasks file that deletes resources associated with the cluster

**Template Metadata**:

Each template defines metadata that helps users understand the template and its
requirements:
- `title`: Human-readable name
- `description`: Explanation of what the template provides
- `parameters`: Provisioning inputs and defaults, without node sets or hardware selections

CSPs can create custom templates to offer differentiated cluster configurations, such as:
- Clusters with specific software pre-installed (monitoring, security tools, etc.)
- Different versions of OpenShift
- Specialized hardware configurations
- Compliance-specific settings

## Cluster Catalog Items

Cluster catalog items are the primary user-facing abstraction for ordering
clusters. A catalog item wraps an underlying cluster template with additional
controls that determine what end users see and can configure.

**Definition** (`proto/private/osac/private/v1/cluster_catalog_item_type.proto`):

A cluster catalog item includes:
- `title`: Human-friendly short description suitable for display in a UI or CLI
- `description`: Longer description in Markdown format
- `template`: Reference to the underlying cluster template ID
- `published`: Whether this item is visible in the public API (only published items appear in public List/Get responses)
- `metadata.tenant` and `metadata.project`: Ownership and visibility scope
- `fields`: Typed locked/editable policies, including a complete `node_sets` map

**Field Policies**:

Each typed policy controls a supported cluster field. A locked node-set map forbids a user-supplied
map; an editable default supplies a complete map only when the caller omits one. There is no merging
with template hardware. See [Catalog Items](../../fulfillment-service/docs/CATALOG_ITEMS.md#list-and-node-set-policies)
for policy semantics and reference scopes.

**APIs:**

Catalog items are managed through both private and public APIs:
- **Private API** (`fulfillment-service/proto/private/osac/private/v1/cluster_catalog_items_service.proto`): Full CRUD operations for admins, including tenant scoping and publication controls
- **Public API** (`fulfillment-service/proto/public/osac/public/v1/cluster_catalog_items_service.proto`): Read-only access for end users (List, Get) filtered to published items

**Relationship to Templates:**

Cluster templates define the infrastructure provisioning logic (Ansible roles and
parameters). Catalog items sit above templates in the
abstraction layer: they reference a template and add field-level access
controls, defaults, and validation that shape the end-user experience. Multiple
catalog items can reference the same underlying template with different field
configurations - for example, one catalog item might expose all parameters for
advanced users while another locks most fields to sensible defaults for
simplified ordering.

## Worker Node Provisioning

Worker nodes for hosted clusters can be provisioned in multiple ways depending
on the CSP's infrastructure:

**Bare Metal Workers**:
When worker nodes are provisioned on bare metal:
1. AAP consumes the selected `bareMetal.instanceType` from each ClusterOrder node request
   to select Agents and NodePools by `osac.openshift.io/instance_type` (value: BMIT name).
   Imported Agents must advertise that same BMIT name; provider-native `resource_class`
   values must be configured to match before import.
2. The template includes tasks to allocate physical servers from inventory
3. Network isolation is applied (L2/L3 networking, VLANs, etc.)
4. Nodes are joined to the hosted control plane

The registered SSH-key Secret (or the provider default when no reference is
set) travels to the workers as resolved key material: one key ships unchanged,
a bundle is rendered one entry per key. On Metal3 the provisioning tasks build
the per-key `public_keys` map for the worker's metadata (first key under the
historical `osac` name, the rest as `osac-2` .. `osac-N`). Registration,
admission, rendering, and per-identity login are proven by unit, Kind, and
Envtest tiers; the connected end-to-end evidence for the multi-key stack is
tracked separately under the OSAC-4843 live gates.


**Virtual Machine Workers**:
This workflow is still being created.

## Infrastructure Components

The cluster provisioning workflow integrates with several infrastructure components:

**Hosted Control Planes (Hypershift)**:
- Control plane components (API server, controller manager, scheduler, etcd) run as pods on the Management Cluster
- This architecture enables:
  - Faster cluster provisioning (no need to boot control plane nodes)
  - Lower resource overhead per cluster
  - Easier/faster upgrades and maintenance

**Networking**:
- Each cluster is deployed on an isolated Layer 2 network
- Ingress is configured on the tenant cluster worker nodes using MetalLB (`osac.service.metallb_ingress` role)
- External access is configured to expose the API and console endpoints
- Worker nodes are connected to the appropriate networks based on template configuration

**Storage**:
- At time of writing, OSAC code and default templates have no direct integration with storage providers. But the intent is for CSPs to interact with a storage provider of their choice from their templates
- Templates can be used to specify storage classes for persistent volumes
- Both local (software-defined storage) and remote storage backends are possible
- CSPs will be able to customize storage options per template
- The project will offer a more structured approach to storage integration in the future

**Identity and Access**:
- Each cluster can be configured with an identity provider
- RBAC configurations can be pre-applied by templates
- A default "kubeadmin" user is available for the end user to configure their cluster
- Default roles [are available](https://docs.redhat.com/en/documentation/openshift_container_platform/4.20/html/authentication_and_authorization/using-rbac#default-roles_using-rbac) to delegate cluster administration

## Status Tracking and Reporting

Cluster status flows through multiple levels:

1. **Hypershift HostedCluster Status**: The source of truth for control plane state
   - Tracks control plane availability
   - Reports degraded conditions
   - Provides version information

2. **ClusterOrder Status**: Maintained by the OSAC Controller
   - Aggregates HostedCluster and NodePool status
   - Tracks provisioning phase (Progressing/Ready/Failed/Deleting)
   - Includes detailed conditions for troubleshooting

3. **Fulfillment Service Cluster Status**: Synchronized from ClusterOrder
   - Provides tenant-facing status information
   - Includes API and console URLs when ready
   - Maintains conditions visible through the API

**ClusterOrder Conditions** (Kubernetes CRD):
- `Accepted`: The order has been accepted but work has not yet started
- `Progressing`: An update is in progress
- `ControlPlaneAvailable`: The cluster control plane is ready
- `Available`: The cluster is available

**Fulfillment Service Condition Types** (gRPC/REST API):
- `PROGRESSING`: The cluster is not completely ready yet
- `READY`: The cluster is ready to use
- `FAILED`: The cluster is unusable
- `DEGRADED`: The cluster is degraded (e.g., unable to allocate requested nodes)

## Cluster Deletion

When a cluster deletion is requested:

1. **Fulfillment Service**: Updates the ClusterOrder to trigger deletion
2. **OSAC Controller**: Detects deletion and:
   - Launches the cluster deletion workflow template via the AAP REST API
   - Sets ClusterOrder phase to "Deleting"
3. **Ansible Automation**: Executes the deletion playbook which:
   - Removes the HostedCluster resource
   - Deallocates worker nodes (shuts down VMs or releases bare metal)
   - Cleans up networking and storage resources
   - Removes the cluster namespace
4. **OSAC Controller**: Finalizes ClusterOrder deletion after all resources are cleaned up

### Bare-metal worker cleanup boundaries

The independent bare-metal worker reconciler uses one ownership-safe cleanup
path for failed-worker retry, failed/ordinary scale-down and parent deletion.
Scale-down persists `Unbinding` retirement intent first. Cleanup observes the
complete Agent namespace through an authoritative reader, rejects ambiguous or
malformed associations, waits for owner-driven detachment, then deletes a safe
Agent with UID/resourceVersion preconditions. It waits for actual old Agent
removal before requesting infrastructure deletion; it never clears Machine or
CAP-Agent hooks or decrements NodePool replicas to force a particular worker out.

Agent association is one scoped policy shared by phase projection, late binding
and cleanup. Each observation stages the union of the InfraEnv registration and
cluster-order selectors, deduplicated by Kubernetes UID, so a mixed population is
never truncated to one selector. Readiness and bound deletion use only a unique
compatible established worker-name binding; initial discovery matches an unbound
compatible Agent and an eligible BMI by inventory NIC MACs only when the match is
unique in both directions. An already-labelled or bound Agent is never a MAC
fallback, an incompatible candidate fails closed as an observable error, and
ambiguity or unreadable inventory never authorizes an Agent patch or deletion.

OSAC labels and approves the correlated Agent without setting
`spec.clusterDeploymentName`. CAP-Agent claims the unbound Agent and sets that
reference together with the Ignition settings. The ClusterDeployment has
`status.clusterReference.hostedClusterName` as its name and lives
in the hosted-control-plane namespace formed as
`status.clusterReference.namespace + "-" + hostedClusterName`, not the Agent's
namespace. OSAC accepts only this exact reference for an Agent already carrying
matching OSAC worker-name and cluster-order labels; it never uses the reference
alone to adopt an Agent by MAC. Foreign Agent namespaces, cluster/worker labels
and deployment references still fail closed. Observation and stale discovery do
not rewrite the CAP-Agent binding, and cleanup still requires owner-driven
detachment before deleting the Agent or its BMI.

A BMI Delete response is only a request. Deletion metadata causes a wait, and
only fresh Get NotFound confirms the recorded incarnation is absent. Until then,
retry retains the Failed phase and old ID; retirement retains the slot and ID.
Confirmed retry cleanup increments the attempt and sets a deadline once, clears
the old ID, attempt origin and ReadySince, and keeps the reserved name for a
distinct successor incarnation. Interrupted Create recovery checks current
ownership and liveness; foreign, ambiguous or deleting name-recovery candidates
cannot become replacements.

Each provisioning attempt has one durable registration clock.
`status.workers[].attemptStartedAt` is persisted with the reservation, and before
the `Create` of a legacy ID-less attempt or a due retry, then never refreshed by
an error, Get or re-observation. A pre-existing worker is migrated once from the
backing BareMetalInstance's creation timestamp when usable, otherwise from one
observation-time origin.

Replacing a reserved host is reserved for the one failure a replacement can fix:
the host never presented itself. The registration bound is evaluated in three
classes from durable status only.

| Situation | Clock | Bound | Result | Host replaced |
| --- | --- | --- | --- | --- |
| No Agent observed | `registrationDeadline`, derived from management publication, network handoff and API DNS publication | 30m | `Failed` / `AgentRegistrationTimeout` | yes |
| Agent observed, a binding prerequisite is unmet | none | none | stays `WaitingForAgent`, `WorkersStalled=True` with `BindingPrerequisiteUnmet:<reason>` | no |
| Prerequisites never observable | `attemptStartedAt` | 60m | stays `WaitingForAgent`, `WorkersStalled=True` with `PrerequisitesNotObservable` | no |

The registration deadline therefore starts only after the prerequisites are
observable, and no clock is derived from the parent ClusterOrder's age or a
failure timestamp, so a worker added to an old order and a retry attempt each get
their full interval. Once recorded, the deadline is monotonic: a later
prerequisite regression does not stop it counting. Non-CaaS (legacy) orders keep
the single 30m window from `attemptStartedAt`.

An observed Agent keeps the host because management publication, API DNS,
network proof, NMState and the registry probe are cluster-side gates that another
host cannot satisfy. The waiting worker records `stallReason` and `stalledSince`,
the ClusterOrder reports the `WorkersStalled` condition, and one warning event is
emitted, so a stalled worker is bounded and visible instead of silent. Binding
prerequisites are still evaluated on every pass, and an Agent that becomes
bindable after the bound is approved normally: the bound decides whether the host
is replaced, not whether a late registration is refused.
`readySince` is a continuous interval: entering Ready starts it, and every
demotion, failure or cleanup transition clears it, so the healthy-history reset
requires uninterrupted readiness.

Finalization never provisions. It recovers exact ID-less reservations in every
phase and retains the worker/finalizer if name ownership or absence is uncertain.
The finalizer is removed only after a fresh optimistic parent read confirms no
authoritative worker references remain. Full worker-status loss is not a supported
allocation-recovery contract.

Local Unit and R03-E1–E5 public Envtest traces verify these retention and
incarnation boundaries, including authoritative Agent observation and real API
UID-precondition rejection. They are not proof of deployed hardware release.
Sim-backed R03-C1 is explicitly skipped because the sim is slated for removal;
its added fixture has been removed and is not a local completion gate. The
pre-existing connected/R01 suites are preserved. Real fulfillment/Postgres
retention and name reuse have not been established by this refactor's local
checks, and no replacement deployed integration harness is required here.
Production deletion still has an archived-Cluster ownership lookup blocker;
a dedicated fix owner/ticket remains unresolved. Bound-worker remediation also
requires a supported owner mechanism, so the current implementation waits closed
and emits `WorkerCleanupBlocked`. Remaining deployed provider/drain/hardware
journeys are tracked under
[OSAC-4843](https://redhat.atlassian.net/browse/OSAC-4843); see
[testing boundaries](../INTEGRATION-TESTING.md#r03-unified-worker-cleanup-implementation-checkpoint).
CaaS remains a BMaaS consumer; this change does not alter DHCP, fabric port moves
or networking-attachment contracts.

### Bare-metal worker count semantics

`status.desiredWorkers`, `status.currentWorkers` and `status.readyWorkers`
describe one intent-and-evidence summary rather than the length of the worker
journal:

- `desiredWorkers` is the sum of the positive `numberOfNodes` values of the
  requested bare-metal node sets. It is the user's requested capacity, so it is
  visible before reservations, images or Agents exist, and it ignores retiring
  workers and surplus journal entries.
- `currentWorkers` counts retained requested slots that hold a verified
  BareMetalInstance identity in an active phase (Provisioning, WaitingForAgent,
  Binding or Ready). Identity-less reservations, `Failed`, retiring, surplus and
  non-bare-metal entries never count.
- `readyWorkers` is the `Ready` subset of `currentWorkers`, limited to the
  requested node-set membership.

Retention is partitioned per node set, so ready surplus in one node set cannot
compensate for a missing node set even when both share one instance type. An
observation that cannot be completed (for example a fulfillment-service outage)
retains the last-known summary and its `FulfillmentServiceUnavailable` condition
instead of publishing a fabricated zero. Parent readiness additionally requires
that `desiredWorkers` matches the current spec, so a summary that lags a spec
change cannot promote the order. The `osac_caas_worker_desired` gauge is derived
from spec requests; `osac_caas_worker_ready` uses the same retained eligibility
and keeps the provisioned instance type, so a hardware change does not relabel
existing capacity.

## Scalability and Performance

The cluster fulfillment system is designed for scale:

**Management Cluster Capacity**:
- Each Management Cluster can host a large number of hosted control planes
- Sizing depends on worker node density and control plane resource requirements

**Provisioning Throughput**:
- Multiple clusters can be provisioned concurrently on a single Management Cluster
- The cluster lock mechanism prevents resource conflicts
- AAP job polling provides visibility into long-running provisioning operations

**Horizontal Scaling**:
- Additional Management Clusters can be added to increase total capacity
- The Fulfillment Service load balances across available Management Clusters
- Each Management Cluster operates independently

## Customization and Extension

CSPs can customize cluster fulfillment in several ways:

**Custom Templates**: Create new Ansible role-based templates that:
- Pre-install required software or operators
- Apply specific security policies
- Configure clusters for specialized workloads (AI/ML, edge, etc.)
- Integrate with CSP-specific infrastructure

**Infrastructure Adapters**: Customize how worker nodes are provisioned:
- Integrate with different inventory systems
- Adapt to proprietary bare metal provisioning systems

**Workflow Extensions**: Add pre- or post-provisioning steps:
- Backup and disaster recovery setup
- Monitoring and observability configuration
- Compliance scanning and hardening

**Template Parameters**: Expose configuration options to end users:
- OpenShift version selection
- Add-on operator selection
- Resource quota settings
- Backup and retention policies

By leveraging the flexibility of Ansible and the declarative nature of
Kubernetes operators, OSAC's cluster fulfillment provides a powerful foundation
for CSPs to deliver OpenShift clusters as a service.
