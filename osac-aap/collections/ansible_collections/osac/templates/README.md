# OSAC Templates Ansible Collection

[![License](https://img.shields.io/badge/License-Apache%202.0-blue.svg)](https://opensource.org/licenses/Apache-2.0)

Base templates for OSAC (Open Sovereign AI Cloud) Fulfillment Services solution,
providing automated provisioning of OpenShift clusters and virtual machines on OpenShift
Virtualization.

## Overview

The `osac.templates` collection provides ready-to-use templates for deploying
infrastructure on OpenShift through the OSAC fulfillment service system. Templates are
defined as Ansible roles with metadata that enables self-service provisioning via the
OSAC [fulfillment service](https://github.com/osac-project/fulfillment-service).

## Features

- **Cluster Templates**: Deploy complete OpenShift clusters with customizable configurations
- **VM Templates**: Provision virtual machines on OpenShift Virtualization with cloud-init support
- **Storage Provider Roles**: Provision storage backends for OSAC tenants and manage K8s StorageClasses

## Installation

This collection is maintained as part of the [osac-aap](https://github.com/osac-project/osac) mono-repo (under `osac-aap/`) and is automatically available when working within that repository.

### For Development

When working within the `osac-aap/` directory of the mono-repo, the collection is automatically available from the `collections/` directory. No installation is required.

### For System-wide Installation

To install the collection system-wide from source:

```bash
git clone https://github.com/osac-project/osac
cd osac/osac-aap/collections/ansible_collections/osac/templates
ansible-galaxy collection build
ansible-galaxy collection install osac-templates-*.tar.gz
```

## Available Templates

### Add-on Operator Templates

The collection publishes the OpenShift AI operator bundle and its supported
operator dependencies for HyperShift clusters:

- `openshift_ai`, `authorino`, `pipelines`, `serverless`, and `servicemesh`
- `amd_gpu` and `nvidia_gpu`, with their Node Feature Discovery and KMM dependencies
- `node_feature_discovery`, `kmm`, and `lso`

These roles create the operator namespace, any required OperatorGroup, and the
OLM Subscription, then wait for the InstallPlan and ClusterServiceVersion to
complete successfully. ClusterCatalogItems can compose the published templates
into the desired operator set. Operator-specific configuration resources are not
created by this phase.

### Cluster Templates

#### `ocp_small`
Minimal OpenShift cluster configuration.

Worker configuration comes from the Cluster request or its catalog item:

- Node count for each node set
- BareMetalInstanceType for each node set

The template does not provide worker defaults.

**Cluster credentials:**
- `spec_defaults.pull_secret_secret`: Reference to a platform-managed pull Secret
- `spec_defaults.ssh_key`: Reference to a platform-managed SSH-key Secret

### VM Templates

#### `ocp_virt_vm`
Virtual machine template for OpenShift Virtualization: **Linux and Windows** guests use the same template ID. Linux is the default. Windows is selected when any of the following is true (in order): role var `guest_os_family: windows` (e.g. extra vars), annotation `osac.openshift.io/guest-os-family: windows` on the `ComputeInstance`, or the referenced DiskImage resource has `guest_os_family: GUEST_OS_FAMILY_WINDOWS`. **Windows requires** a DiskImage pointing at **your** Windows container disk (golden image or registry path you maintain); this template does not ship a default. Windows uses sysprep / CloudBase-Init paths, Hyper-V domain defaults, and matching delete cleanup.

**Parameters:**

| Parameter | Type | Default | Description |
|-----------|------|---------|-------------|
| `guest_os_family` | string | `linux` | `linux` or `windows` — overrides inference when set before the role runs |
| `exposed_ports` | string | "22/tcp" (linux) / "3389/tcp" (windows) | Comma-separated ports (e.g., "22/tcp,80/tcp") |

The following are read from the `ComputeInstance` spec:

| Spec Field | Description |
|-----------|-------------|
| `spec.vcpus` | Number of vCPUs |
| `spec.memoryGiB` | Memory allocation in GiB |
| `spec.bootDisk.sizeGiB` | Root disk size in GiB |
| `spec.diskImage` | DiskImage reference (name or id) |
| `spec.runStrategy` | VM run strategy (Always, Halted, etc.) |
| `spec.sshKey` | SSH public key for VM access |
| `spec.userDataSecretRef.name` | Management-cluster staging Secret for inline user data |
| `spec.userDataFulfillmentSecretRef.id` | Canonical OSAC Secret ID for a direct Fulfillment read |
| `spec.additionalDisks` | Additional data disks |

The ComputeInstance create job reuses the Secret in the VM namespace when it
matches the ComputeInstance and its `spec.userDataFulfillmentSecretRef.id`.
When the job needs to create that copy, it uses the protected Fulfillment
Secret reader credential and checks that the source belongs to the
ComputeInstance tenant. Deleting the Fulfillment Secret leaves the local copy
available. If the job needs a fresh copy after deletion, provisioning fails.
Inline user data uses the staging Secret named in `spec.userDataSecretRef.name`.
Submit ComputeInstances through Fulfillment so it validates tenant access and
canonicalizes the reference before projection to Kubernetes. After rotating the
reader credential, verify a fresh operator-driven ComputeInstance create with
Secret-backed user data.

**Windows-specific behavior** (when guest OS resolves to `windows`): hostname via sysprep unattend.xml (15-character NetBIOS limit), enhanced Hyper-V enlightenments and clock policy, SATA sysprep CD-ROM, optional CloudBase-Init user-data secret, 900s ready wait.

## Usage

Templates are deployed through the OSAC fulfillment service, not directly via
ansible-playbook. The OSAC orchestrator handles template selection, parameter
validation, and lifecycle management.

## Template Development

### Creating a New Cluster Template

1. Create a new role directory under `roles/`:
   ```bash
   mkdir -p roles/my_cluster_template/{tasks,defaults,meta}
   ```

2. Define template metadata, spec defaults, and parameters in `roles/my_cluster_template/meta/osac.yaml`:
   ```yaml
   title: My Cluster Template
   description: Description of what this template provides

   template_type: cluster

   spec_defaults:
     pull_secret_secret:
       name: shared-pull-secret
     ssh_key:
       name: shared-ssh-key
       tenant: shared
     network:
       pod_cidr: 10.128.0.0/14
       service_cidr: 172.30.0.0/16
     version:
       name: 4-22-0

   parameters:
     - name: my_param
       title: My Parameter
       description: What this parameter controls
       type: string
       required: true
   ```

   All `spec_defaults` fields are optional. `pull_secret_secret` and `ssh_key`
   are Secret references, not inline secret data. Use `version.name` to
   reference `ClusterVersion.metadata.name`: for example, `4-22-0` refers to a
   ClusterVersion whose `spec.version` is `4.22.0`. Use `version.id` instead
   when you want to reference the ClusterVersion by its canonical API ID.
   Fulfillment resolves the release image from the selected ClusterVersion, so
   `release_image` is no longer part of the template contract.

3. Implement provisioning tasks in `roles/my_cluster_template/tasks/install.yaml`.

   Cluster templates receive worker configuration through `ClusterOrder.spec.nodeRequests`.
   Each entry contains:

   - `numberOfNodes`: Requested worker count
   - `bareMetal.instanceType`: Selected BareMetalInstanceType name

4. Implement cleanup tasks in `roles/my_cluster_template/tasks/delete.yaml`

The referenced Secret must be created by a platform administrator in the `shared` tenant before
the template is published. Pull Secrets must store the registry credentials in the
`.dockerconfigjson` data key. Tenant users can consume a shared pull Secret through a published
cluster template, but only platform administrators and controllers can retrieve or mutate its data.

### Creating a New ComputeInstance Template

ComputeInstance templates define all metadata, spec defaults, and parameters in a
single file: `meta/osac.yaml`.

1. Create a new role directory under `roles/`:
   ```bash
   mkdir -p roles/my_vm_template/{tasks,meta}
   ```

2. Define template metadata, spec defaults, and parameters in `roles/my_vm_template/meta/osac.yaml`:
   ```yaml
   title: My VM Template
   description: Description of what this template provides
   template_type: compute_instance

   spec_defaults:
     # vcpus/memory_gib are reserved (removed); instance_type is the sole,
     # mandatory way to size a ComputeInstance. Set spec_defaults.instance_type
     # here to give the template a default, or omit it to require callers to
     # always pass instance_type explicitly.
     boot_disk:
       size_gib: 10
     disk_image: "fedora"
     run_strategy: "Always"

   parameters:
     - name: my_param
       title: My Parameter
       description: What this parameter controls
       type: string
       required: false
       default: "some_default"
       validation:
         pattern: '^[a-z]+$'
   ```

3. Implement provisioning tasks in `roles/my_vm_template/tasks/create.yaml`
4. Implement cleanup tasks in `roles/my_vm_template/tasks/delete.yaml`

See roles/ocp_virt_vm for more examples

### Creating a New Storage Provider Role

Storage provider roles use a tier-based dispatch model: osac-operator resolves storage tiers
from the Tier API and passes them via the `osac_job_vars.storage_tier_definitions`
extra_var, each tier declares its provider, and the service-layer dispatcher
(`osac.service.storage_provider`) groups tiers by provider and dispatches to each provider's
template role with the filtered tier subset.

1. Create role structure. The role **MUST** be named `{provider}_storage` (e.g.,
   `vast_storage`, `lvms_storage`). The dispatcher at `osac.service.storage_provider`
   resolves the role name in `tasks/_resolve_provider_role.yaml`, which falls back to
   `osac.templates.{{ provider }}_storage` (see "Dispatcher pattern" for the full order,
   including the `caas` target and the `netapp` mapping). Using a different naming
   pattern will cause a runtime role-not-found error.
   ```bash
   mkdir -p roles/my_provider_storage/{tasks,defaults,meta}
   ```

2. Define storage provider metadata in `roles/my_provider_storage/meta/osac.yaml`:
   ```yaml
   name: my-provider-storage
   title: My Storage Provider
   description: >
     Provisions storage resources for OSAC tenants. Describe what the role
     creates and the credentials it manages.
   template_type: storage_provider
   implementation_strategy: my_provider
   capabilities:
     supported_protocols:
       - nfs
       - block
     provisioning_targets:
       - vmaas
       # Add caas only when this provider implements guest-cluster provisioning.
   ```

3. Implement the four required action task files. Each receives `_provider_tiers`
   (filtered tier subset for this provider) and `_provider_backend_connections`
   via `vars:` from the dispatcher:
   - `tasks/setup.yaml` — provision or claim storage backend resources per tier.
     Must set `storage_provider_tenant_config` output fact (dict).
   - `tasks/ensure_storage_class.yaml` — K8s StorageClass provisioning per tier.
     Must set `storage_provider_storage_class_names` (list of SC entries, one per tier).
     Must apply `osac.openshift.io/tenant`, `osac.openshift.io/storage-tier`, and
     `osac.openshift.io/storage-provider` labels. Exception: `osac_csi_storage`
     StorageClasses on CaaS guest clusters carry only the
     `osac.openshift.io/managed-by: osac-csi-driver` label and the `osac.tier`
     parameter (see the OSAC CSI provider specifics below).
   - `tasks/teardown_cluster_storage.yaml` — remove cluster-side K8s resources
     (StorageClasses, VolumeSnapshotClasses, CSI Secrets/configs).
   - `tasks/teardown_backend.yaml` — remove or release backend resources and hub
     lifecycle Secrets.

4. **Credential isolation:** Admin credentials (e.g., VAST VMS admin) must NEVER
   appear in tenant-namespace K8s Secrets. Provider roles must create per-tenant
   data-plane credentials and use only those in CSI Secrets. Admin credentials
   arrive via the `storage_provider_backend_connections` extra_var (resolved by
   osac-operator from the Tier API and keyed by `backend_id`) — there is no
   env-var or K8s Secret fallback for admin credentials.

5. **Provisioning targets:** Each provider declares only the targets it implements
   via `meta/osac.yaml`. On `caas`, `lvms_storage` installs LVMS on the guest cluster and
   creates per-tenant StorageClasses; every other provider is served by `osac_csi_storage`
   unless it is listed in `storage_provider_guest_native_providers` (see "Dispatcher
   pattern"). A new provider that runs its own CSI driver on guest clusters must be added to
   that list to keep its own role on `caas`.
   HCP-level targets (`hcp_control_plane`, `hcp_worker_root`, `hcp_data_plane`)
   are defined but not yet implemented by any provider.

**CaaS provisioning targets:** `caas` is served by the `lvms_storage` provider
(OSAC-3234) and, for all other providers, by `osac_csi_storage`.
`hcp_control_plane`, `hcp_worker_root`, and `hcp_data_plane` remain
unimplemented — they are defined in the provisioning target enum for future
network-attached storage providers that serve HCP worker nodes directly.

**Configuration:** Storage tiers arrive via the `osac_job_vars.storage_tier_definitions`
extra_var, populated by osac-operator from the Tier API:

```json
[
  {"name": "default", "protocol": "nfs", "provider": "vast", "backend_id": "be-001",
   "qos_limits": {"static_limits": {"max_reads_bw_mbps": 100, "max_writes_bw_mbps": 100}}},
  {"name": "high-performance", "protocol": "block", "provider": "vast", "backend_id": "be-001",
   "qos_limits": {"static_limits": {"max_reads_bw_mbps": 500, "max_writes_bw_mbps": 500}}}
]
```

Backend connection details (endpoint, username, password) are resolved separately and
passed via the `storage_provider_backend_connections` extra_var, keyed by `backend_id`.

**Tier fields:**

| Field | Required | Description |
|-------|----------|-------------|
| `name` | yes | DNS-label tier name (used in StorageClass naming) |
| `protocol` | yes | `nfs` or `block` |
| `provider` | yes | Provider name (e.g., `vast`) |
| `backend_id` | provider-dependent | Key into `storage_provider_backend_connections` for this tier's backend credentials (required by providers that resolve credentials this way, e.g. VAST) |
| `qos_policy` | n/a — derived, ignored if set by the caller | QoS policy name (creates STATIC mode policy on VMS), always derived from the tier name (`<name>-qos`). Any caller-supplied value is discarded, never used |
| `qos_limits` | no | Dict merged into QoS POST body (e.g., `static_limits`, `static_total_limits`). A tier opts out of `qos_policy` derivation unless `qos_limits.static_limits` sets a positive `max_reads_bw_mbps` or `max_writes_bw_mbps` |

**QoS limits:** When a tier has a derived `qos_policy` (see above), the role creates a QoS
policy via REST API (`POST /api/qospolicies/`). The `qos_limits` dict is merged directly into
the POST body, so its keys must match VMS API fields. Real VMS rejects STATIC mode without at
least one limit — always include `qos_limits.static_limits` for a tier that should get QoS
enforcement.

**Dispatcher pattern:** `osac.service.storage_provider` validates inputs (tier list,
provider allowlist, protocol allowlist, provisioning target enum, max tier count) then
dispatches each provider to the role chosen by `tasks/_resolve_provider_role.yaml`, via a
`_dispatch_provider.yaml` wrapper (Ansible does not support `loop:` on `include_role`).

The resolver reads the provider name (hyphens read as underscores) and the
`storage_provider_provisioning_target` input (`vmaas` or `caas`, default `vmaas`; any other
value is refused). It picks the role in this order:

1. Target `caas`, action `ensure_storage_class` or `teardown_cluster_storage`, and the
   provider is not in `storage_provider_guest_native_providers` (default `[lvms]`):
   `osac_csi_storage`. The list is compared after hyphens are read as underscores and a
   trailing `_storage` is removed, so `lvms`, `lvms_storage` and `lvms-storage` all count
   as guest-native. Backend `setup` and `teardown_backend` fall through to rules 2 to 4.
2. Provider `netapp`, for every action: `osac_csi_storage`.
3. Provider name already ends in `_storage`: that role.
4. Otherwise: `{provider}_storage`.

On `vmaas` only rules 2 to 4 apply, so existing VMaaS routing is unchanged. Before the
resolver runs, a `vmaas` `ensure_storage_class` or `teardown_cluster_storage` dispatch fails
for a provider outside `storage_provider_vmaas_supported_providers` (default
`[vast, lvms, pure]`), naming the provider and its gap (netapp: the API accepts it only
with `cspManaged: true`). Backend `setup` and
`teardown_backend` are not affected. On `caas`, every
tier (nfs or block) of a non-guest-native provider routes to `osac_csi_storage`. On `caas`,
VAST block tiers are refused after all other StorageClasses are created (reason
`vast_block_unsupported_on_caas`, no StorageClass for them). VAST NFS tiers are refused the
same way when the tenant cluster has no VAST NFS node plugin (reason
`vast_nfs_plugin_not_installed`). Every other tier, including those on other VAST backends,
still gets its StorageClass, and netapp and pure block tiers are unaffected. This covers
CLaaS (ClusterOrder) storage only.

**VAST provider specifics:** The `vast_storage` role creates per-tenant VMS managers
(TENANT_ADMIN user type) with random passwords via REST API (`POST /api/managers/`).
The vendored `vastdata.vms` collection has no module for managers, roles, QoS policies,
or API tokens — these 4 resources use `ansible.builtin.uri` directly. Per-tenant
credentials are stored in a hub-cluster Secret and used in CSI Secrets. Password
rotation requires teardown + re-provisioning.

**VAST without admin credentials (tenant-credentials-only mode):** A backend runs in
this mode only when its entry in `storage_backend_connections` is a mapping with a
non-blank `endpoint` and a blank `username` and a blank `password`. Blank means missing,
null or an empty string; there is no trimming, so whitespace counts as present. Any other
incomplete shape, such as only one of the two credentials, a null or string entry, `{}` or a blank
endpoint, is not this mode and fails the "missing one or more of endpoint,
username, password" validation. In this mode `setup` and `teardown_backend` make no VAST
calls, do not run the OLM-based vendor CSI operator install (`ensure_csi_operator.yaml`)
and write no hub Secret. `setup` reports `tenant_credentials_only: true` in its tenant
config. `ensure_storage_class` is not supported in this mode: it creates VMS views,
policies and QoS with admin credentials. It fails with "VAST backend '<id>' has no admin
credentials (tenant-credentials-only mode); StorageClass provisioning is not supported
without admin credentials." before any hub Secret read or VAST call, and records reason
`storage_class_unsupported_without_admin_credentials` in `osac_storage_provider_failures`.
The dispatcher's hub vendor CSI controller step (`ensure_csi_backends.yaml`, off by
default) is not affected by this mode: the hub VAST CSI controller is what the OSAC CSI
volume path uses.

- The mode is selected by missing credentials, so credentials that resolve empty (or
  renamed keys) imitate it. Check what the operator passes if a backend unexpectedly
  skips VAST work.
- Limitation: this mode is not reachable through the API today: fulfillment-service
  refuses a non-CSP storage backend without admin credentials ("credentials are required
  for OSAC-managed storage backends"). It stays dormant until the API accepts a non-CSP
  backend without admin credentials, which is expected under OSAC-7839. When it becomes
  reachable, readiness for these backends has to come from the per-tenant record, because
  a backend in this mode writes no hub Secret.
- `setup` and `teardown_backend` first read the hub Secret
  (`<prefix><tenant>-<backend_id>`) through the Kubernetes API, so the role needs hub
  access even without admin credentials. They refuse, and fail the job, when an
  admin-flow hub Secret exists (the VAST objects it records need admin credentials) or
  when it cannot be read. Both record a failure in `osac_storage_provider_failures`
  (reasons `admin_flow_leftovers_without_credentials` and `hub_secret_unreadable`).
  The dispatcher's `ignore_errors` does not catch failures raised inside the included
  role files, so a refusal in `teardown_backend` fails the teardown job and stops that
  tenant's remaining backends. A refusal in `setup` also stops the tenant's remaining
  backends, because the dispatcher's setup loop has no rescue.
- The leftovers check relies on the hub Secret. VAST objects left without a Secret are
  not detected: a failed admin-flow rollback (which deletes the Secret before the VAST
  cleanup) or a job killed before the Secret write.
- `teardown_backend` must not be dispatched with a guest kubeconfig: the hub Secret
  lookup would miss and the teardown would report nothing to remove.

**NetApp provider specifics (`netapp_storage`):** The `netapp_storage` role serves
OSAC-managed NetApp ONTAP block tiers on VMaaS through NetApp Trident (`ontap-san`
driver). It never calls the ONTAP API itself: Trident on the target cluster does,
and Trident must already be installed there. The role writes no hub Secret.

The role does not prepare worker nodes. Before any workload attaches a volume, the
target cluster's workers must be prepared for the SAN transport in
`netapp_storage_san_type`. For `fcp` and `iscsi`, Trident fails the attach when
`multipathd` is not running or `find_multipaths` is `yes` or `smart` (NetApp's
worker node preparation sets `find_multipaths no` in `/etc/multipath.conf`); `fcp`
also needs FC switch zoning between the worker and SVM WWPNs. The role's own steps
(`TridentBackendConfig` binding, `StorageClass` creation) and volume provisioning
succeed without this, so missing node preparation first shows up when a VM or pod
attaches a disk. The
[NetApp provider page](../../../../../docs/storage/providers/netapp.md#worker-node-preparation)
has the failure messages, an example MachineConfig for the multipath
configuration, and the per-node check.

No OSAC workflow calls this role yet. Three separate changes gate it: the service
dispatcher routes the `netapp` product key to `osac_csi_storage`, osac-operator does
not send `tenant_preparation` or `provider_config`, and the API accepts a `netapp`
StorageBackend only with `cspManaged: true` (`netapp_requires_csp_managed`).

Each dispatched `backend_id` uses exactly one of two modes, selected by its
`storage_provider_backend_connections` entry:

- **Dedicated-SVM mode (`tenant_preparation`):** the tenant is assigned a
  storage-administrator-prepared SVM. `ensure_storage_class` creates, on the target
  cluster, a per-tenant CSI `Secret` and `TridentBackendConfig` (one labeled virtual
  pool per tier, `useREST: true`) in the Trident namespace and one `StorageClass` per
  tier. A call may name only some of the tenant's tiers (VM creation dispatches just
  the tiers that have no `StorageClass` yet): it adds or updates the virtual pools of
  the tiers it names and keeps every other pool on the `TridentBackendConfig`, in the
  same position. Pools are removed only when `teardown_cluster_storage` deletes the
  `TridentBackendConfig`. The API server rejects the write (HTTP 409) when another
  run for the same tenant and backend changed the object after this call read it;
  the call then reads it again and retries, and fails after five rejected writes.
  Expected input:
  ```yaml
  storage_provider_backend_connections:
    <backend_id>:
      endpoint: https://<cluster-mgmt-lif>     # fallback management endpoint
      tenant_preparation:
        provider_config:
          svm: <prepared SVM name>              # required
          username: <SVM runtime account>       # required, used by Trident
          password: <SVM runtime password>      # required, used by Trident
          management_lif: <svm-mgmt-lif>        # SVM's own management LIF
          qos_policies:                         # tier name -> policy group
            <tier name>: <existing QoS policy group on the SVM>
  ```
  `managementLIF` must match the credential scope: an SVM-scoped account (for
  example `vsadmin`) authenticates only through that SVM's management LIF, so supply
  `management_lif`; the backend `endpoint` (cluster management LIF) is used only when
  `management_lif` is absent, which suits cluster-scoped accounts.
  Trident verifies the management LIF's TLS certificate against
  `TridentBackendConfig.trustedCACertificate`, which the role fills from the
  cluster trust bundle (`/etc/ca-bundle/bundle.pem`, the trust-manager `ca-bundle`
  ConfigMap mounted in the storage-operations and compute-instance-operations
  instance groups, where `ensure_storage_class` runs). To trust an ONTAP
  CA, add it as a Secret (key `ca.crt`) labeled `osac.openshift.io/ca-bundle:
  additional` in the cert-manager namespace. Verification is standard TLS, so the
  certificate must carry a SAN matching `management_lif` (an IP SAN when the LIF is
  an address); a Common-Name-only certificate is rejected even when trusted.
  `NETAPP_VALIDATE_CERTS=false` omits `trustedCACertificate`, and Trident then skips
  certificate verification; it is an explicit opt-out for lab endpoints only.
  ONTAP QoS policy groups are created by a cluster administrator, belong to one SVM,
  and are only referenced by name from Trident virtual pools; Trident does not check
  they exist until it provisions a volume. A tier that requests bandwidth QoS
  (non-zero `qos_limits.static_limits`) must therefore have a `qos_policies` entry,
  or `setup`/`ensure_storage_class` fail. Create those policy groups non-shared
  (`-is-shared false`); ONTAP enforces a single combined MB/s ceiling, not separate
  read and write limits.
- **Shared-TBC mode (`provider_config.profiles`):** the tenant consumes virtual pools
  of a customer-managed `TridentBackendConfig` shared by several tenants. Expected
  input: `storage_provider_backend_connections[backend_id].provider_config.profiles`
  (`[{name, shared: {tbc_namespace, tbc_name}}]`) and, per tier,
  `provider_config.{profile, pool_selector}`. `ensure_storage_class` reads the
  referenced `TridentBackendConfig` and fails unless it can be read, is `Bound`, and
  uses `ontap-san` with a supported `sanType`, so the credentials the job uses on the
  target cluster need `get` on `tridentbackendconfigs` in `tbc_namespace`. It then
  creates per-tenant per-tier `StorageClass`es with `parameters.selector` and
  `parameters.storagePools: "<backendName>:.*"`; the pin keeps a class from matching
  equally labeled pools on another Trident backend. It never creates or deletes
  customer TBCs or Secrets. Bandwidth QoS belongs to the customer's virtual pools, so
  tiers with non-zero `qos_limits.static_limits` are rejected.

In both modes, the direct `netapp_storage` role looks up each requested
StorageClass by name and provisions only the missing classes. It leaves classes
found by that lookup as they are, regardless of their labels or parameters.
After backend provisioning, the role reads every requested name again
before publishing `storage_provider_storage_class_names`. If any are absent,
the role fails and lists their names. The service dispatcher's `netapp` route
uses `osac_csi_storage`.

`teardown_cluster_storage` removes only OSAC-managed resources
(`app.kubernetes.io/managed-by=osac-aap`) and refuses to remove anything while a
PersistentVolume or PersistentVolumeClaim still uses one of the tenant's
StorageClasses. `teardown_backend` leaves the prepared SVM, accounts, and QoS policy
groups untouched.

**OSAC CSI provider specifics (`osac_csi_storage`):** The role creates and deletes
per-tier StorageClasses on a CaaS tenant cluster and nothing else. It requires the
OSAC CSI driver to be registered there already (a `CSIDriver` named
`osac_csi_driver_name`); without it `ensure_storage_class` fails and records the
reason `csi_driver_not_registered` in `osac_storage_provider_failures`. It places no
credentials on the cluster, and its StorageClasses do not allow volume expansion.
`ensure_storage_class` creates no StorageClass, and does not fail, for two kinds of VAST
tier:

- VAST block tiers, reason `vast_block_unsupported_on_caas`.
- VAST NFS tiers when the tenant cluster has no VAST NFS node plugin, that is, no
  DaemonSet labelled `osac_csi_vast_nfs_node_label` in `osac_csi_driver_namespace`, reason
  `vast_nfs_plugin_not_installed`. Only the DaemonSet's existence is checked, not its
  readiness.

The `storage_provider` dispatcher fails once after every provider backend pair was handled.
The message names the refused tiers, and `osac_storage_provider_failures` gets one entry per
reason with its tiers and backend IDs.
Each StorageClass carries only the label `osac.openshift.io/managed-by: osac-csi-driver`
and only the parameter `osac.tier: <tier>`. The guest cluster belongs to one tenant,
so the CSI controller serving it must be started with `--tenant` (the `hubController`
mode that `osac.service.cluster_csi_install` installs). A controller without
`--tenant` refuses to create volumes from these classes rather than guess a tenant.
`ensure_storage_class` leaves an existing StorageClass of the same name untouched and
logs that it skipped it, so classes created with the older label and parameter set
keep working without a patch to their immutable parameters.
`teardown_cluster_storage` deletes every StorageClass on the guest cluster labeled
`osac.openshift.io/managed-by=osac-csi-driver` and leaves other StorageClasses alone.
Installing the driver is a separate entry point, `tasks_from: install_driver`, with
`uninstall_driver` as its counterpart; the StorageClass actions do not call either.
Callers map `osac_job_vars.fulfillment_endpoint` and
`osac_job_vars.fulfillment_issuer_url` to the top-level vars `fulfillment_endpoint`
and `fulfillment_issuer_url` that `install_driver` reads.
`install_driver` accepts `osac_csi_driver_extra_values`, a dict merged recursively
over the computed Helm values. The caller's values win, and a list replaces the
computed list instead of merging. The caller fills it only from playbook or operator
job vars, never from tenant-controlled input and never with a VAST credential.
The caller's values win except for four keys, which change only through their own
role variables: `driverName` (`osac_csi_driver_name`), `namespace`
(`osac_csi_driver_namespace`), `controller.fulfillment.credentials.secretName`
(`osac_csi_driver_credentials_secret_name`) and
`controller.fulfillment.tls.insecureSkipVerify`
(`osac_csi_driver_fulfillment_tls_insecure`). Extra values that change one of them
fail the render with a message naming the key path, not the value.
The per-cluster install job (`osac.service.cluster_csi_install`, enabled with the
operator's `OSAC_CSI_INSTALL_ENABLED`) calls `install_driver` with `mode: guestNode`
for the guest node release; it installs the controller on the hub in `hubController`
mode with the tenant set. `uninstall_driver` has
no caller, and none is needed today: fulfillment-service refuses to delete a tenant
while it still has clusters (`rejectDeleteWhileResourcesExist` in
`fulfillment-service/internal/servers/private_tenants_server.go`), and deleting a
cluster removes its guest cluster.

**Block encryption (`vast_storage` only; `osac_csi_storage` has no block-encryption
handling):** When `spec.blockEncryptionPassphrase` is provided in the Tenant CR
event payload, the passphrase is persisted to the hub Secret during `setup` and used by
the `vast_storage` `ensure_storage_class` to populate the CSI Secret's `passphrase` field and set
`hostEncryption: "true"` on block-protocol StorageClasses. On CSI Secret recreation,
`ensure_storage_class` reads the passphrase from the hub Secret so it survives the
original event. NFS encryption is managed at the VAST cluster level and is not
controlled per-StorageClass.

**Legacy StorageClass migration:** Tenants provisioned before the multi-tier refactor
have single-tier StorageClasses (e.g., `vast-nfs-{tenant}`). The refactored code creates
new multi-tier-named StorageClasses (e.g., `vast-nfs-{tenant}-default`) alongside legacy
ones. Existing PVCs continue to reference legacy names; new workloads use tier-specific
names.

## Architecture

Templates integrate with OSAC through a well-defined interface:

### Cluster Template Lifecycle
1. OSAC creates a dedicated namespace for the cluster
2. Template receives `cluster_order` and `template_parameters` variables
3. OSAC delegates to template id role for provisioning
4. OSAC monitors cluster status and provides kubeconfig access
5. On deletion, template cleans up all resources

### ComputeInstance Template Lifecycle
1. OSAC creates a dedicated namespace for the ComputeInstance
2. OSAC receives `compute_instance` and `template_parameters` variables
3. OSAC delegeates to template id role for provisioning
4. OSAC assigns floating IP and configures port forwarding
5. On deletion, template removes all resources in order

### Storage Provider Lifecycle
1. Operator creates Org CR, triggering `{{ aap_prefix }}-create-org` AAP job
2. `setup` provisions VAST resources per tier (tenant, views)
3. Per-tenant VAST user created with random password (admin creds never leave AAP)
4. Tenant config + per-tenant credentials persisted to hub-cluster K8s Secret
5. VIP pool is pre-configured globally by infra admins (not provisioned per-tenant)
6. At VM creation, JIT `ensure_storage_class` checks if all tiers' StorageClasses exist (short-circuit)
7. If absent, reads per-tenant creds from hub Secret, creates CSI Secret with tenant creds + per-tier StorageClasses
8. On tenant deletion (`{{ aap_prefix }}-delete-org`), `teardown` reads stored config, deletes per-tier resources + per-tenant user
9. Teardown validates provider type, handles legacy single-tier Secrets, gates hub Secret deletion on cleanup success

The steps above describe the VAST provider on the hub (`vmaas`). For a ClusterOrder, the
cluster-storage playbooks pass `storage_provider_provisioning_target: caas`, so the dispatcher
resolves each tier's provider with the order in "Dispatcher pattern" above. A `vast` tier on a
ClusterOrder is therefore served by `osac_csi_storage`: `ensure_storage_class` creates an OSAC CSI
StorageClass on the guest cluster, reads no hub Secret and makes no VAST calls, and
`teardown_cluster_storage` removes that StorageClass. The OSAC CSI driver must already be
installed on the guest.

## Dependencies

### Runtime Dependencies
- `osac.service` collection (for cluster templates and storage provider dispatcher)
- `kubernetes.core` collection (for VM templates and storage K8s resource management)
- `vastdata.vms` collection v1.2.0 (for VAST storage provider, vendored)
- `osac.esi` collection (for floating IP management)

### Environment Requirements
- OpenShift 4.x cluster with cluster-admin access
- OpenShift Virtualization operator (for VM templates)
- OSAC orchestrator and fulfillment service

## Contributing

Contributions are welcome! Please ensure all templates:
- Include comprehensive `meta/osac.yaml` metadata
- Define parameters in `meta/osac.yaml`
- Implement both create and delete operations
- Follow Ansible best practices
- Include descriptive variable names and comments

## License

Apache License 2.0 - See [LICENSE](LICENSE) for details.

## Support

- **Issues**: https://github.com/osac-project/osac/issues
- **Documentation**: https://github.com/osac-project/osac
- **Repository**: https://github.com/osac-project/osac

## Author

Jason Kary <jkary@redhat.com>
