# Roles and API permissions

A Role defines what someone can do through the OSAC API. Each Role contains
permission rules. A rule names an API service and the methods it allows on
that service. See [Role bindings](ROLEBINDINGS.md) for how Fulfillment
assigns those permissions to users and managed service accounts.

An API service groups operations on a type of object or a feature. The
public API is the interface tenants use to work with OSAC. For example,
its `osac.public.computeinstances` service handles virtual machines. The
`get` permission allows reading one instance by ID, and `list` allows
querying a collection of visible instances. Where a service offers them,
`create`, `update`, and `delete` allow creating an object, changing its
writable fields, and requesting its removal.

## Read a permission rule

A manifest is a YAML description of an API object. In a Role manifest,
`spec.permissions` is the list of rules. Each entry contains one `service`
and a nonempty list of `methods`. In this guide, dotted notation such as
`osac.public.computeinstances.get` names a single permission. Write it in
the manifest as the service `osac.public.computeinstances` and the method
`get`.

```yaml
spec:
  permissions:
    - service: osac.public.computeinstances
      methods: [get]
```

The grant covers retrieving a compute instance by ID.
Fulfillment also checks whether the caller can access the specific instance under
tenant, project, and object-level rules.

## Default roles

OSAC ships Roles for common tenant and cloud provider workflows.

### Workload roles

On deployments that include the shared workload role catalog (OSAC-7589),
each workload Role grants access to one public API service.

- Viewer roles grant `get` and `list`.
- Editor roles grant `create`, `delete`, `get`, `list`, and `update`.

| Viewer | Editor | Service |
| --- | --- | --- |
| `bare-metal-instance-viewer` | `bare-metal-instance-editor` | `osac.public.baremetalinstances` |
| `cluster-viewer` | `cluster-editor` | `osac.public.clusters` |
| `compute-instance-viewer` | `compute-instance-editor` | `osac.public.computeinstances` |
| `volume-viewer` | `volume-editor` | `osac.public.volumes` |

OSAC seeds these Roles in the `shared` tenant. Tenant administrators can
reference them from bindings in their own tenant on deployments that
authorize users from live RoleBindings (OSAC-8870).

### Tenant and cloud provider roles

| Role | Purpose |
| --- | --- |
| `tenant-user` | Baseline access for ordinary users, including writes to supported workloads. |
| `tenant-reader` | Read-only access to supported public resources within the user's tenant scope. |
| `tenant-admin` | Manages tenant users, roles, projects, and supported resources. |
| `tenant-idp-manager` | Manages tenant identity providers and RoleBindings. Tenant break-glass accounts receive this Role. |
| `cloud-provider-reader` | Read-only access to supported public resources within the user's provider scope. |
| `cloud-provider-admin` | Deployment-wide administration. See [Role assignments](AUTH.md#role-assignments) for Keycloak-based assignments and [Role bindings](ROLEBINDINGS.md#how-assignments-take-effect) for live assignments. |
| `cloud-provider-idp-manager` | Provider-wide identity-provider management and user and RoleBinding lookup for the system break-glass account. |

Managed service accounts accept the predefined `tenant-automation`,
`tenant-admin`, and `tenant-idp-manager` Roles, plus `osac-csi-driver` in
`system`. Fulfillment applies account-specific limits to these grants. See
[Role assignments](AUTH.md#role-assignments).

## Create a custom Role

Use a custom Role when you need a set of permissions tailored to a task.
This example grants `osac.public.computeinstances.get`.

```bash
TENANT='<tenant-name>'

osac create --tenant "$TENANT" -f - <<EOF_ROLE
"@type": type.googleapis.com/osac.public.v1.Role
metadata:
  name: compute-instance-getter
  tenant: "$TENANT"
spec:
  permissions:
    - service: osac.public.computeinstances
      methods: [get]
EOF_ROLE
```

On deployments with live RoleBinding authorization for users (OSAC-8870),
use the Role's `metadata.name` to
[assign it to a User](ROLEBINDINGS.md#assign-a-role-to-a-user).

## Public permission catalog

The catalog derives these names from the public protobuf descriptors.
Capabilities and JSON Web Key Set are anonymous services and are excluded,
as is gRPC health.

| Service | Methods |
| --- | --- |
| `osac.public.addonoperators` | `get`, `list` |
| `osac.public.baremetalinstancecatalogitems` | `create`, `delete`, `get`, `list`, `update` |
| `osac.public.baremetalinstances` | `create`, `delete`, `get`, `list`, `update` |
| `osac.public.baremetalinstancetemplates` | `create`, `delete`, `get`, `list`, `update` |
| `osac.public.baremetalinstancetypes` | `get`, `list` |
| `osac.public.clustercatalogitems` | `create`, `delete`, `get`, `list`, `update` |
| `osac.public.clusters` | `create`, `delete`, `get`, `list`, `update` |
| `osac.public.clustertemplates` | `create`, `delete`, `get`, `list`, `update` |
| `osac.public.clusterversions` | `create`, `delete`, `get`, `list`, `update` |
| `osac.public.computeinstancecatalogitems` | `create`, `delete`, `get`, `list`, `update` |
| `osac.public.computeinstances` | `create`, `delete`, `get`, `list`, `update` |
| `osac.public.computeinstancetemplates` | `create`, `delete`, `get`, `list`, `update` |
| `osac.public.consoleproxy` | `connect` |
| `osac.public.consolesessions` | `create` |
| `osac.public.diskimages` | `create`, `delete`, `get`, `list`, `update` |
| `osac.public.documents` | `get`, `list` |
| `osac.public.events` | `watch` |
| `osac.public.externalipattachments` | `create`, `delete`, `get`, `list` |
| `osac.public.externalippools` | `get`, `list` |
| `osac.public.externalips` | `create`, `delete`, `get`, `list` |
| `osac.public.fabricdomains` | `create`, `delete`, `get`, `list` |
| `osac.public.identityproviders` | `create`, `delete`, `get`, `list`, `update` |
| `osac.public.instancetypes` | `create`, `delete`, `get`, `list`, `update` |
| `osac.public.natgateways` | `create`, `delete`, `get`, `list` |
| `osac.public.notifications` | `create`, `delete`, `get`, `list`, `update` |
| `osac.public.notificationsubscriptiondeliveries` | `get`, `list` |
| `osac.public.notificationsubscriptions` | `create`, `delete`, `get`, `list`, `update` |
| `osac.public.projectmemberships` | `create`, `delete`, `get`, `list`, `update` |
| `osac.public.projects` | `create`, `delete`, `get`, `list`, `update` |
| `osac.public.quotadefaultlimits` | `create`, `delete`, `get`, `list`, `update` |
| `osac.public.quotalimitrequests` | `create`, `delete`, `get`, `list`, `update` |
| `osac.public.quotalimits` | `create`, `delete`, `get`, `list`, `update` |
| `osac.public.quotathresholds` | `create`, `delete`, `get`, `list`, `update` |
| `osac.public.quotausage` | `get` |
| `osac.public.rolebindings` | `create`, `delete`, `get`, `list`, `update` |
| `osac.public.roles` | `create`, `delete`, `get`, `list`, `update` |
| `osac.public.secrets` | `create`, `delete`, `get`, `list`, `update` |
| `osac.public.securitygroups` | `create`, `delete`, `get`, `list`, `update` |
| `osac.public.selfsubjectaccessreviews` | `create` |
| `osac.public.selfsubjectrulesreviews` | `create` |
| `osac.public.serviceaccounts` | `create`, `delete`, `get`, `list`, `regeneratesecret`, `update` |
| `osac.public.storagetiers` | `get`, `list` |
| `osac.public.subnets` | `create`, `delete`, `get`, `list` |
| `osac.public.tenants` | `create`, `delete`, `get`, `list`, `update` |
| `osac.public.users` | `create`, `delete`, `get`, `list`, `update` |
| `osac.public.virtualnetworks` | `create`, `delete`, `get`, `list` |
| `osac.public.volumes` | `create`, `delete`, `get`, `list`, `update` |

Some permissions allow actions specific to a service. For example,
`osac.public.events.watch` allows streaming events.

Tenant and object-level access checks still apply after the method is
authorized. Some services also depend on which
[service tiers are enabled](../../docs/features/OSAC-4683-per-service-enablement.md#service-to-component-mapping).

Project operations also require the applicable built-in administrator or
project membership checks.

### Wildcards

Permissions accept a subset of wildcards.

| Field | Value | Selects |
| --- | --- | --- |
| `service` | `"*"` | All cataloged services, public and private |
| `service` | `osac.public.*` | All cataloged public services |
| `service` | `osac.private.*` | All cataloged private services |
| `methods` | `["*"]` | All cataloged methods of the selected service |

For example, a `spec` that gives permissions to all methods for the `osac.public.clusters`
service looks like:

```yaml
spec:
  permissions:
    - service: osac.public.clusters
      methods: ["*"]
```

Delegating a wildcard requires both the permissions it expands to today and
a covering wildcard rule in the caller's grants for that tenant. For example,
delegating `osac.public.*` with `[get, list]` requires a service wildcard that
covers the public API and includes those methods. Delegating `methods: ["*"]`
requires a covering method wildcard.
