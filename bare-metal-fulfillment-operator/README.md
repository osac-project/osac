# Bare Metal Fulfillment Operator

Kubernetes operator for managing bare metal host pools in the [Open Sovereign AI
Cloud (OSAC)](https://github.com/osac-project) project.

## Description

Bare Metal Fulfillment Operator is part of the OSAC project. It watches the following custom
resources and reconciles them to their desired state:

- **BareMetalPool** (`bmp`, `bmpool`) — provisions pools of bare metal hosts
  organized by host type (e.g., GPU nodes, worker nodes). Each pool can specify
  the number of replicas needed per host type and apply configuration profiles
  with template parameters.

## Configuration

Configuration is supplied via environment variables (e.g. from a Secret mounted
into the manager deployment) and volume mounts. The following are supported:

### Inventory

The operator reads inventory configuration to gather information from backend
inventory systems.

**Configuration file:** `/etc/osac/inventory/inventory.yaml` (default)

The path can be overridden with the `OSAC_INVENTORY_CONFIG_PATH` environment variable.

**Example:**

```yaml
name: my-inventory
type: openstack
options:
  openstack:
    cloud: osac-project
hostClass: openstack
networkClass: openstack
```

**Fields:**
- `name` — identifier for this inventory backend
- `type` — inventory backend type (e.g., `openstack`)
- `options` — backend-specific configuration options
- `hostClass` — host management class to use
- `networkClass` — network class to use

**NICo example:**

```yaml
name: nico-inventory
type: nico
hostClass: nico
options:
  nico:
    url: https://nico-rest-api.nico.svc.cluster.local
    org: osac
    # Optional NICo site UUID for this installation.
    siteId: 60189e9c-7d12-438c-b9ca-6998d9c364b1
    credentials:
      tokenUrl: https://keycloak.example.com/realms/nico/protocol/openid-connect/token
      clientId: osac-nico
      clientSecret: <client-secret>
    # Required. Labels naming the machine pool dedicated to OSAC.
    machinePoolSelector:
      pool: osac
```

Set the private BareMetalInstanceType selector
`spec.host_label_selector.match_labels.instanceTypeId` to the NICo Instance Type UUID.
Each NICo Instance Type belongs to one site. With `siteId` empty, requests for
different types can use different sites the tenant has access to. Set `siteId`
to restrict discovery to one site for all types. BMF selects Ready, unassigned
Machines with every installation pool label and reads the Machine again before
writing its claim.
An existing owner can retry and release after a pool label changes. Dedicate
the pool to this BMF installation because NICo labels do not lock out other
consumers.

With `pool: osac`, a claimed Machine uses two of NICo's ten label pairs. The
second is `osac.openshift.io/bare-metal-instance-id`. A BareMetalPool-created
instance also writes `osac.openshift.io/bareMetalPoolId`. Each distinct profile
label, additional pool label and optional logical-port MAC map takes one slot.
The Instance Type UUID and default manager use no slots. BMF passes over Machines
that would exceed the limit.

This adapter covers inventory. Running the full operator with NICo also requires
a management backend. For inventory the NICo identity needs the tenant-admin
role and effective `targetedInstanceCreation` for the site.

For a live check, prepare a Ready NoDpu host using the
[Machine-a-Tron guide](https://github.com/kaponco/ncp-dsx-nico-deploy/blob/main/machine-a-tron-testing-guide.md).
On NICo v2.3.5, `dell_poweredge_r750` supports `dpu_per_host_count = 0`.
Enable the NICo REST API, assign the Machine to a NICo Instance Type, and give
it a dedicated test pool label. Create the test tenant’s allocation at that site,
then grant it `targetedInstanceCreation` there. Run the test from this component.

```bash
OSAC_NICO_SIMULATOR_CONFIG=/path/to/inventory.yaml \
OSAC_NICO_SIMULATOR_MACHINE_ID='MACHINE_ID' \
OSAC_NICO_SIMULATOR_TYPE_ID='INSTANCE_TYPE_UUID' \
go test ./internal/inventory -run '^TestNICoSimulatorInventory$' -count=1
```

### Logical port MAC mappings

IP discovery asks the inventory client for an administrator-supplied mapping
from OSAC logical port names to physical MAC addresses. Each key must match the
network attachment's `interface` and the catalog port name, as defined by the
[BMaaS networking design](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-1437-bmaas-networking/design.md).
Inventory backends provide these sources:

| Backend | Source | Value format |
|---------|--------|--------------|
| Metal3 | BareMetalHost annotation `osac.openshift.io/interface-macs` | JSON string |
| BCM | Device `extra_values["osac_interface_macs"]` | JSON object or JSON string |
| OpenStack | Ironic node `extra["osac_interface_macs"]` | JSON object |
| NICo | Machine label `osac.openshift.io/interface-macs` | JSON string |

For example, an object mapping is `{"data-0":"52:54:00:16:04:83"}`. For
string-valued BCM metadata, the equivalent device field is:

```json
{"extra_values":{"osac_interface_macs":"{\"data-0\":\"52:54:00:16:04:83\"}"}}
```

BCM returns an empty mapping when its extra value is absent, null, or an empty
string, or when an explicit empty object is configured.
Backends return an empty mapping when none is configured, and an error for
malformed data or backend failures. IP discovery retains its server-name lease
matching fallback when the requested logical port has no MAC or lookup fails.
Physical interface names and NIC ordering do not supply a logical mapping.

### Management

The operator reads management configuration to connect to backend management
systems for power control operations (e.g., Ironic for OpenStack bare metal).

**Configuration file:** `/etc/osac/management/management.yaml` (default)

The path can be overridden with the `OSAC_MANAGEMENT_CONFIG_PATH` environment variable.

**Example:**

```yaml
name: my-management
type: openstack
options:
  openstack:
    cloud: osac-project
```

**Fields:**
- `name` — identifier for this management backend
- `type` — management backend type (e.g., `openstack`)
- `options` — backend-specific configuration options
  - For `openstack` type: the `openstack` key contains cloud configuration
    following the [gophercloud clouds.yaml format](https://github.com/gophercloud/utils/blob/main/openstack/clientconfig/requests.go)

### Host Lock

The inventory package provides in-memory locking (`inventory.TryLock()` and
`inventory.Unlock()`) to coordinate host assignments and prevent race conditions
when claiming hosts within a single controller instance. Locks are automatically
released via deferred unlock calls.

### Profile

The operator provides host selection via labels (hostSelector) and additional
configuration to the BareMetalPool and each BareMetalInstance's host. Profiles are a
collection of workflows to be run when BareMetalPool and BareMetalInstance are created
and deleted. The inventory hosts that get selected by the profile will be
marked with profile labels in their backend.

**Configuration file:** `/etc/osac/profile/profile.yaml` (default)

The path can be overridden with the `OSAC_PROFILE_CONFIG_PATH` environment variable.

**Example:**

```yaml
- name: agentProvisioning
  hostSelector:
    managedBy: baremetal
    provisionState: available
  bareMetalPoolTemplate: private_network
  hostTemplate: agent_provision
  labels:
    profileName: agentProvisioning
  persistentLabels:
    managedBy: agent
    provisionState: active
```

**Fields:**
- `name` — name of the profile
- `hostSelector` — map of key/value pairs that determine which hosts this profile applies to
- `expectedTemplateParameters` — list of parameter names to validate input template parameters with
- `bareMetalPoolTemplate` — workflow executed when a BareMetalPool is created and deleted
- `hostTemplate` — workflow executed when a BareMetalInstance is created and deleted
- `labels` — labels to be applied in the inventory that will get deleted when the host's BareMetalInstance gets deleted
- `persistentLabels` — labels to be applied in the inventory that won't get deleted when the host's BareMetalInstance gets deleted

### Environment Variables

The following environment variables can be used to configure controller behavior:

#### Configuration Paths

- **`OSAC_INVENTORY_CONFIG_PATH`** — Path to the inventory configuration file. Default: `/etc/osac/inventory/inventory.yaml`
- **`OSAC_MANAGEMENT_CONFIG_PATH`** — Path to the management configuration file. Default: `/etc/osac/management/management.yaml`
- **`OSAC_PROFILE_CONFIG_PATH`** — Path to the profile configuration file. Default: `/etc/osac/profile/profile.yaml`

#### AAP Provisioning Provider

- **`OSAC_AAP_URL`** — AAP server URL. Optional at deploy time; injected post-install by `prepare-aap.sh`.
- **`OSAC_AAP_TOKEN`** — AAP authentication token. Optional at deploy time; injected post-install by `prepare-aap.sh`.
- **`OSAC_AAP_INSECURE_SKIP_VERIFY`** — skip TLS verification for AAP (default: `false`).
- **`OSAC_AAP_STATUS_POLL_INTERVAL`** — job status polling interval (default: `10s`). Duration string, e.g. `30s`, `1m`.

#### BareMetalPool Controller

- **`OSAC_HOST_DELETION_POLL_INTERVAL`** — Interval for polling host deletion status during BareMetalPool teardown. Default: `5s`

#### BareMetalInstance Controller

- **`OSAC_NO_FREE_HOSTS_POLL_INTERVAL`** — Requeue interval when no free hosts are available in the inventory. Default: `30s`
- **`OSAC_TRY_LOCK_FAIL_POLL_INTERVAL`** — Requeue interval when lock acquisition fails. Default: `1s`
- **`OSAC_BAREMETALINSTANCE_MAX_CONCURRENT_RECONCILES`** — The maximum amount of times the BareMetalInstance reconcile function can run concurrently. Default: `1`

**Example:**
```yaml
env:
  - name: OSAC_INVENTORY_CONFIG_PATH
    value: "/custom/path/inventory.yaml"
  - name: OSAC_HOST_DELETION_POLL_INTERVAL
    value: "10s"
  - name: OSAC_NO_FREE_HOSTS_POLL_INTERVAL
    value: "60s"
  - name: OSAC_TRY_LOCK_FAIL_POLL_INTERVAL
    value: "2s"
```

## Getting Started

### Prerequisites

- go version v1.25.0+
- docker version 17.03+.
- kubectl version v1.11.3+.
- Access to a Kubernetes v1.11.3+ cluster.

### To Deploy on the cluster

**Build and push your image to the location specified by `IMG`:**

``` sh
make image-build image-push IMG=<some-registry>/bare-metal-fulfillment-operator:tag
```

**NOTE:** This image ought to be published in the personal registry you
specified. And it is required to have access to pull the image from the working
environment. Make sure you have the proper permission to the registry if the
above commands don't work.

**Install the CRDs into the cluster:**

``` sh
make install
```

**Deploy the Manager to the cluster with the image specified by `IMG`:**

``` sh
make deploy IMG=<some-registry>/bare-metal-fulfillment-operator:tag
```

> **NOTE**: If you encounter RBAC errors, you may need to grant yourself
> cluster-admin privileges or be logged in as admin.

**Create instances of your solution**

BareMetalPool / BareMetalInstance resources are provisioned and managed by the
[fulfillment service](../fulfillment-service/), not applied by hand — drive them
through its API.

### To Uninstall

**Delete the instances (CRs) from the cluster:**

Delete resources through the fulfillment service that created them.

**Delete the APIs(CRDs) from the cluster:**

``` sh
make uninstall
```

**UnDeploy the controller from the cluster:**

``` sh
make undeploy
```

## Project Distribution

Following are the steps to build the installer and distribute this project to
users.

1.  Build the installer for the image built and published in the registry:

``` sh
make build-installer IMG=<some-registry>/bare-metal-fulfillment-operator:tag
```

NOTE: The makefile target mentioned above generates an 'install.yaml' file in
the dist directory. This file contains all the resources built with Kustomize,
which are necessary to install this project without its dependencies.

2.  Using the installer

Users can just run kubectl apply -f <URL for YAML BUNDLE> to install the
project, i.e.:

``` sh
kubectl apply -f https://raw.githubusercontent.com/<org>/bare-metal-fulfillment-operator/<tag or branch>/dist/install.yaml
```

## Contributing

// TODO(user): Add detailed information on how you would like others to
contribute to this project

**NOTE:** Run `make help` for more information on all potential `make` targets

More information can be found via the [Kubebuilder
Documentation](https://book.kubebuilder.io/introduction.html)

## License

Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use
this file except in compliance with the License. You may obtain a copy of the
License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed
under the License is distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR
CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.

### Provider-networking startup configuration

BMF reads `OSAC_ENABLE_NETWORKING_PROVISIONING` once at startup, independently
of AAP credential availability, and logs the loaded value. The default is now
`true` (previously `false`); empty or invalid input also defaults to `true`,
with a diagnostic for invalid input. Helm installations use the shared boolean
`global.networking.provisioningEnabled`. The removed `env.enableNetworkingProvisioning`
key is rejected. See the [shared configuration and upgrade guide](../osac-installer/docs/network-backend.md#shared-provider-networking-provisioning-setting)
for coordinated rollout and migration from mixed settings.
When `secretAPI.url` is set, BMF reads Fulfillment's saved installation value
through the authenticated private API before reconciliation. It exits if
Fulfillment cannot be reached or if the value differs. An empty URL selects
standalone mode, as used by the BMF integration suite. The chart mounts the Fulfillment client
credentials for this check even when NetBox is disabled. The CA bundle is
optional: set `secretAPI.caBundle.configMap` to a ConfigMap in the BMF namespace
when Fulfillment's certificate is not trusted by the system CA bundle. The OSAC
installer configures its shared `ca-bundle` ConfigMap explicitly.
For a standalone installation, set `secretAPI.issuerUrl` to the Keycloak
issuer reachable from the BMF pod and create the
`fulfillment-controller-credentials` Secret with `client-id` and
`client-secret` keys before starting BMF. The Secret volume is optional to
Kubernetes so a missing Secret produces a clear startup error; BMF still
refuses to reconcile without valid credentials.
