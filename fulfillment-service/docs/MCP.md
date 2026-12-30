# MCP tools

The Fulfillment MCP server exposes bounded, typed resource discovery and
supported writes. It does not provide a generic RPC proxy, method-name
dispatch, reflection, or direct Kubernetes access. Every request is
authenticated as the MCP caller and the public Fulfillment API remains the
authorization boundary.

## Supported resources

`list_resources` supports the baseline compute and networking prerequisites,
public exposure resources, the provider-managed `external_ip_pool`, `project`,
`secret_reference`, catalog item summaries for ComputeInstance, Cluster, and
BareMetalInstance offerings, and template summaries for all three offering
families.

`get_resource` accepts only:

- `compute_instance_catalog_item`
- `cluster_catalog_item`
- `bare_metal_instance_catalog_item`
- `compute_instance_template`
- `cluster_template`
- `bare_metal_instance_template`
- `instance_type`
- `disk_image`
- `storage_tier`
- `project`
- `virtual_network`
- `subnet`
- `security_group`
- `external_ip`
- `external_ip_pool`
- `external_ip_attachment`
- `nat_gateway`
- `compute_instance`

Secret references are list-only: MCP returns the reference's ID, name, and
type, and never Secret bytes, credentials, tokens, provider data, or the
underlying Secret object.

`get_resource_outcome` accepts every resource type advertised by
`list_resources`, including list-only Secret references. It returns a stable
normalized envelope with:

- `resource` (`type`, `id`, `version`)
- `lifecycle_state`
- `conditions`
- `timing` (`observed_at`, plus public transition times where available)
- `facts`
- `unknowns`
- `next_actions`

The tool performs the allowlisted public Get as the signed-in caller for every
resource type with a safe Get projection. A list-only type returns an explicit
unknown outcome and never invents readiness. Missing, private-only,
provider-pending, or stale evidence is named in `unknowns`; API acceptance is
never mapped to infrastructure readiness. The projection includes only public
API fields and omits sensitive hardware details, tokens, Secret bytes, raw
provider payloads, and private conditions.

Get-backed networking outcomes include only safe public observations and
relationships: CIDRs, parent references, ExternalIP address and attachment
state, ExternalIPAttachment target and address, and NATGateway references.
For SecurityGroups, requested and enforced rule counts are separate. A READY
group carrying the fixed `Updating` status marker is reported as `updating`
with both enforced counts unknown. A READY group without that marker can
represent a stored-only rule update, so current readiness and both enforced
counts remain unknown. Unknown, pending, updating, and failed outcomes provide
a safe investigative `next_actions` entry and never expose provider messages
or direct the caller to repeat a write.

A fresh transport session or replacement MCP pod reconstructs the same outcome
from current public Fulfillment state. The tool does not use a pod-local plan,
task, grant, operation, or write-record cache. `timing.observed_at` is the MCP
call time and can change between otherwise identical outcomes; compare it
separately or ignore it when checking outcome stability.

ComputeInstance status does not yet expose a value identifying the spec version
it observed. Until that freshness contract exists, `get_resource_outcome` does
not present ComputeInstance lifecycle state or readiness conditions as current;
it names `readiness_freshness` in `unknowns`.

`timing.state_transition_time` and `timing.last_restarted_at` are still
reported because the public API documents those timestamps as the authoritative
times of the observed state transition and restart. They describe the recorded
event, not whether the recorded state matches the current spec.

When Fulfillment returns the missing-Secret validation error recognized by the
MCP mapper, typed write tools return the shared `not_found` safe-error
envelope. The result names the missing Secret reference and directs the caller
to the existing `/secrets/create` wizard. Other missing-Secret failures retain
their public API error mapping. MCP never accepts or returns Secret bytes, and
the current typed write schemas do not consume a Secret reference. Create the
Secret in the wizard, update the owning configuration outside MCP when it must
point to that new Secret, and then retry the original typed write. A direct
reference-consuming write boundary is owned by OSAC-5861.

List requests use the explicit `filter` field and bounded pagination. The
default page size is 50, the maximum is 100, and negative offsets or invalid
page sizes are rejected before a public API call.

List and Get results use the same narrow resource summary projection. A
summary can contain only an ID, DNS-safe name, version, deterministic state,
and, where applicable, a typed reference kind or a template's owning tenant.
It never returns free-text titles or descriptions, annotations, status messages,
credentials, provider data, or raw protobuf JSON.

## Write diagnostics

Every supported write exchanges the signed-in caller's MCP token once for an
osac-api token and forwards only that token to the public Fulfillment API.
The MCP edge generates a fresh random `request_id` before dispatch and returns
it in every success and error envelope. A successful result also includes the
public resource ID when the API supplies one; a rejected or early-failed write
does not invent a resource or provider outcome.

Each write emits one sanitized structured diagnostic containing only the
request ID, tool, action, timestamp, duration, and immediate gRPC code. MCP
logs, traces, and metrics do not contain bearer tokens, raw or derived caller
identities, tenant or resource IDs, Secret bytes, prompts, or unrestricted
request and response bodies.

Given the caller-facing request ID and resource ID, an authorized operator can
inspect the matching MCP diagnostic and then follow the resource through
existing Fulfillment status, reconciler, Kubernetes CR, and provider
diagnostics. The immediate gRPC result records API acceptance or rejection,
not provisioning readiness. MCP diagnostics are not durable write-history
records. Calls to Fulfillment follow the core
[audit logging](../../docs/features/audit-logging.md) behavior and delivery
limits; `metadata.creator` remains create-only.

## Supported network writes

`create_network_resource` creates exactly one `virtual_network`, `subnet`, or
`security_group` through the existing public Create API as the MCP caller. It
accepts only the typed fields for the selected resource, requires canonical
IPv4 CIDRs, and rejects edit-shaped input containing an existing resource ID
with `unsupported_in_place` before any public mutation. The error identifies
the immutable fields and the resource types that block deletion:

| Resource | Immutable fields named by the error | Delete dependencies |
| --- | --- | --- |
| `virtual_network` | `metadata.name`, `spec.ipv4_cidr` | Subnets, SecurityGroups, NATGateways, FabricDomains |
| `subnet` | `metadata.name`, `spec.virtual_network`, `spec.ipv4_cidr` | ComputeInstances, Clusters, BaremetalInstances |
| `security_group` | `metadata.name`, `spec.virtual_network` | ComputeInstances, Clusters, BaremetalInstances |

To replace a resource, omit `id` from a separate create call and use the new
ID returned by Create. Each create, workload creation or attachment, and
delete is a separate write for host review. Existing workload network
attachments are immutable; create a replacement workload to use a different
attachment. Never infer deletion of the old resource from an edit request.
The public SecurityGroups Update API supports replacing the full ingress and
egress rule lists, but MCP does not expose that operation.

Tenant default network resources cannot be deleted individually; Fulfillment
removes them only with the Tenant.

Subnet and SecurityGroup creation passes the named parent VirtualNetwork to
the public Create call. A missing or inaccessible parent is rejected there
and returns a named prerequisite error without creating a dependent resource.
NetworkClass remains provider-managed and is never exposed as a tenant write.
SecurityGroup creation accepts at most 100 rules in total across
`ingress_rules` and `egress_rules`, with the same per-direction schema limit.

`delete_network_resource` deletes exactly one explicitly named eligible
network resource: VirtualNetwork, Subnet, SecurityGroup, ExternalIP,
ExternalIPAttachment, or NATGateway. Deletion is never inferred from a
replacement. It does not cascade: a parent with active dependents returns a
conflict and remains available for inspection, and callers must remove
dependents before a separate delete call.

`expose_network_resource` creates exactly one `external_ip`,
`external_ip_attachment`, or `nat_gateway` through the existing public Create
API as the MCP caller. ExternalIP allocation selects an existing
provider-managed ExternalIPPool discovered with the read-only public List/Get
API; MCP does not create or edit pools. An
ExternalIPAttachment is inbound DNAT and requires one ComputeInstance, Cluster,
or BareMetalInstance target, with `api` or `ingress` required for Cluster
targets. A NATGateway is outbound SNAT and requires a VirtualNetwork and an
ExternalIP. The typed input rejects edit-shaped IDs, ambiguous targets, and
fields from another resource variant before dispatch. Missing or inaccessible
dependencies return a named safe prerequisite error, and the public API remains
the authorization and dependency boundary.

## Registry extension contract

A resource-family task extends the registry in
`internal/cmd/service/start/mcpserver/resource_registry.go` by adding:

1. A typed `ResourceType` constant.
2. A registry entry that references only explicitly supported public List or
   Get clients.
3. A projection that returns the minimum caller-safe fields. Do not serialize
   a generic object when a summary or field redaction is required.
4. Unit and component-integration coverage for caller authorization, explicit
   filters, pagination bounds, supported and unsupported methods, and no
   mutation on rejection.

Omit the `get` function when the public API has no safe Get path. The
`get_resource` input schema lists only resource types with a registered Get
adapter, so clients reject list-only types during schema validation. The shared
handler still returns the `invalid_request` safe-error envelope without calling
Fulfillment if a request for an unsupported type reaches it.

Registry entries must not add arbitrary method names, reflection, arbitrary
request messages, in-place edits, or unbounded pagination. If a family lacks
the required public List or Get path, keep it out of the registry and document
the missing contract.

`check_connection` gets `caller.tenants` from the public `Tenants.List` API with
the caller's forwarded API token. It includes up to ten assignable tenant names
and excludes the reserved shared tenant; `permission_summary_truncated` is true
when the list or its method checks are incomplete. The method-specific
`permission_summary` comes from public SelfSubjectAccessReviews for each
included tenant. Tenant visibility does not grant those methods, and the summary
is a point-in-time check rather than a guarantee for later requests.

## ComputeInstance lifecycle tools

`set_compute_instance_power` accepts an instance ID, current version, and a
`start` or `stop` action. It maps the action to the existing public
`run_strategy` field, sends only `spec.run_strategy` with an optimistic
version lock, and returns the public response ID, version, state, and run
strategy. A no-op follows the public Update response rather than applying a
separate MCP special case.

`restart_compute_instance` accepts an instance ID and current version,
generates the restart timestamp at the MCP edge, sends only
`spec.restart_requested_at` with an optimistic version lock, and returns the
accepted timestamp. The tool is annotated destructive because a restart
interrupts work; delete remains a separate typed tool. Both lifecycle tools
forward the caller's exchanged token and rely on the public API for tenant and
method authorization.

## Project write tools

`create_project` creates a Project through the public Projects/Create API as
the signed-in caller. It accepts the hierarchical `name`, optional `title`,
and optional `description`; tenant, creator, identity, hierarchy, and
membership attribution remain controlled by Fulfillment. Project results expose
only the agent-safe identity fields (`id`, `name`, `version`, and `state`);
free-text fields are accepted as input but are not echoed into model context.

`update_project` accepts only `title` and `description`. Each supplied field is
sent with an exact `spec.title` or `spec.description` mask, and all identity,
tenant, hierarchy, membership, status, and unselected fields remain unchanged.
The public Projects Update wrapper does not provide an atomic stale-version
precondition, so the tool does not set `lock` or accept a version. Concurrent
or later updates to the same field use last-write-wins behavior. A Project
manager or tenant administrator can update within the existing public API
permissions; an ordinary member or caller from another tenant receives the
safe authorization error.

## Catalog offering write tools

`create_catalog_offering` supports only the `compute_instance`, `cluster`, and
`bare_metal_instance` offering families through their public Create APIs. It
accepts the offering `kind`, DNS-safe `name`, optional `title`, optional
`description`, immutable `template_id`, and optional `template_tenant`;
Fulfillment assigns offering tenant and Project scope from the signed-in
caller. Omit `template_tenant` for a template in the caller's tenant, or set it
to `shared` when using a shared template. New offerings are always unpublished
so publication cannot be hidden inside Create.

`update_catalog_offering` accepts only `title` and `description`. It sends an
exact field mask with the caller-supplied current `metadata.version` and
`lock=true`, so a stale version returns the safe conflict envelope. Templates,
tenant scope, Project scope, field policies, and template-parameter policies
are intentionally not editable through this tool.

Use `list_resources` or `get_resource` to retrieve the current version of a
catalog offering before retrying an update or publication after a stale-version
conflict. These tools return only the offering ID, name, version, and
publication state.

Use `list_resources` or `get_resource` with `compute_instance_template`,
`cluster_template`, or `bare_metal_instance_template` to discover a template
before creating an offering. Pass the summary's `id` and `tenant` as
`template_id` and `template_tenant` to `create_catalog_offering`.

`publish_catalog_offering` is a separate destructive-hinted tool. It sends only
the `published` field with the current version and `lock=true`; Fulfillment
rechecks catalog policy and dependencies before making the offering visible.
`delete_catalog_offering` is also a separate destructive-hinted tool and sends
only the selected kind and ID.

All four tools forward the signed-in caller's exchanged API token. Existing
public authorization and tenancy remain authoritative; policy, dependency,
stale-version, and cross-tenant failures return bounded safe errors without
upstream detail. Results expose only the offering family, ID, name, version,
publication state, and public policy warnings.
