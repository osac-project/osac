from __future__ import annotations

import json
import os
import re
import subprocess
import time
from collections.abc import Callable
from typing import Any, TypeVar

from tests.conformance.model import ObjectState
from tests.e2e.core.conformance import child_cleaner, finish, grpc_status, track_create
from tests.e2e.core.runner import poll_until, run, run_unchecked
from tests.e2e.core.sanitize import register_endpoint
from tests.e2e.core.wait_kinds import WaitResourceKind

PUBLIC_API: str = "osac.public.v1"
PRIVATE_API: str = "osac.private.v1"
DEFAULT_HOST_LABEL_SELECTOR = {"osac.openshift.io/host-type": "default"}

# A generous default limit for the quota dimensions the E2E suite touches.
# When quota enforcement is enabled, a dimension with no default has limit 0,
# so every type, tier or GPU resource this suite creates also sets its
# dimension's default, or the tenant's first create with it is refused.
QUOTA_DEFAULT_VALUE: int = 10_000

_T = TypeVar("_T")


def default_host_network_ports() -> list[dict[str, Any]]:
    """The ports of a host type that a test creates without naming any.

    A lab whose hosts have other interfaces names its fabric one in OSAC_BMI_NETWORK_INTERFACE.
    """
    interface = os.environ.get("OSAC_BMI_NETWORK_INTERFACE", "").strip()
    if interface:
        return [{"name": interface, "role": "fabric", "type": "Ethernet", "speed": "100Gbps"}]
    return [
        {"name": "ens5", "role": "fabric", "type": "Ethernet", "speed": "10Gbps"},
        {"name": "ens4", "role": "management", "type": "Ethernet", "speed": "10Gbps"},
    ]


def host_quota_dimension(instance_type: str) -> str:
    """The quota dimension a bare-metal host of ``instance_type`` counts against.

    A host counts against bare_metal.instances.<type>. When quota enforcement is
    enabled, a tenant's first host of the type is refused without a default or
    limit of that dimension.
    """
    return f"bare_metal.instances.{instance_type}"


def quota_limit_name(dimension: str) -> str:
    """The DNS-1123 name of a quota limit or default of ``dimension``.

    The private server derives a name from the dimension when the caller sends
    none, but the gateway validates the object before the handler runs, so the
    caller must send one. The same dimension always gets the same name, so a
    repeated run updates the row it left behind instead of adding one.
    """
    base = re.sub(r"[^a-z0-9]+", "-", dimension.lower()).strip("-")[:54].rstrip("-")
    return f"limit-{base}" if base else "limit"


def _retry_transport(call: Callable[[], _T], what: str, *, retries: int = 10, delay: int = 5) -> _T:
    """Run one private-API call, retrying the transient transport failure it can hit.

    OSAC-3553: the first call after `helm --wait` returns can fail with
    `code = Unavailable` or a refused connection before the route converges.
    Retry only those; any other error still fails fast. The two error shapes are
    matched differently: a completed RPC prints grpcurl's `Code: <Name>` block,
    while a transport failure prints the Go status string
    `code = Unavailable desc = ...` -- see
    tests/e2e/vmaas/sanity/external_ip/conftest.py.
    """
    for attempt in range(retries):
        try:
            return call()
        except subprocess.CalledProcessError as e:
            output = (e.stdout or "") + (e.stderr or "")
            if attempt < retries - 1 and ("Unavailable" in output or "connection refused" in output.lower()):
                time.sleep(delay)
                continue
            raise RuntimeError(f"Failed to {what}: {output}") from e
    raise RuntimeError(f"Failed to {what}: gave up after {retries} attempts")


def _metadata(*, name: str, tenant: str | None = None, project: str | None = None) -> dict[str, str]:
    meta: dict[str, str] = {"name": name}
    if tenant:
        meta["tenant"] = tenant
    if project:
        meta["project"] = project
    return meta


class GRPCClient:
    def __init__(
        self, *, address: str, token: str = "", token_factory: Callable[[], str] | None = None, token_ttl: float = 60.0
    ) -> None:
        if token_ttl < 0:
            raise ValueError("token_ttl must not be negative")
        register_endpoint(address)
        self.address: str = address
        self._static_token: str = token
        self._token_factory: Callable[[], str] | None = token_factory
        self._token_ttl: float = token_ttl
        self._cached_token: str = ""
        self._cached_at: float = 0.0

    @property
    def token(self) -> str:
        if self._token_factory is not None:
            now = time.monotonic()
            if not self._cached_token or (now - self._cached_at) >= self._token_ttl:
                self._cached_token = self._token_factory()
                self._cached_at = now
            return self._cached_token
        return self._static_token

    def _build_args(
        self, *, service: str, data: dict[str, Any] | None = None, emit_defaults: bool = False
    ) -> list[str]:
        """Build grpcurl arguments, optionally retaining proto3 defaults in JSON responses."""
        args: list[str] = ["grpcurl", "-insecure", "-H", f"Authorization: Bearer {self.token}"]
        if emit_defaults:
            args.append("-emit-defaults")
        if data is not None:
            args.extend(["-d", json.dumps(data)])
        args.extend([self.address, service])
        return args

    def call(
        self, *, service: str, data: dict[str, Any] | None = None, timeout: int = 300, emit_defaults: bool = False
    ) -> dict[str, Any]:
        """Call an RPC without changing default JSON encoding for existing callers."""
        __tracebackhide__ = True  # the frame's data is the request payload
        return json.loads(
            run(*self._build_args(service=service, data=data, emit_defaults=emit_defaults), timeout=timeout)
        )

    def create_resource(self, kind: str, *, data: dict[str, Any], api: str = PUBLIC_API) -> str:
        """Create a resource explicitly owned by an E2E fixture."""
        name = data["object"].get("metadata", {}).get("name", kind)
        return track_create(
            kind,
            name,
            lambda: self.call(service=f"{api}.{kind}s/Create", data=data)["object"]["id"],
            lambda value: value,
        )

    def resource_absent(self, kind: str, identity: str, *, api: str = PUBLIC_API) -> bool:
        """Confirm absence by ID rather than assuming a List response is complete."""
        try:
            self.call(service=f"{api}.{kind}s/Get", data={"id": identity})
        except subprocess.CalledProcessError as exc:
            if grpc_status(exc, "NotFound"):
                return True
            raise
        return False

    def automatic_external_ips_absent(self, workload_id: str) -> bool:
        """Check the controller's dependents by the exact ID of a workload we created."""
        owner_filter = (
            'this.metadata.creator == "system" && this.metadata.labels["osac.openshift.io/auto-created"] == "true" && '
            f'this.metadata.labels["osac.openshift.io/auto-created-for"] == {json.dumps(workload_id)}'
        )
        return all(
            not self.list_with_filter(service=f"{PUBLIC_API}.{kind}/List", filter_expr=owner_filter)
            for kind in ("ExternalIPAttachments", "ExternalIPs")
        )

    def _confirm_deletion(self, kind: WaitResourceKind, identity: str, *, api: str = PUBLIC_API) -> None:
        if child_cleaner() is None:
            return
        try:
            poll_until(
                fn=lambda: self.resource_absent(kind, identity, api=api),
                until=bool,
                retries=60,
                delay=2,
                description=f"{kind} {identity} API deletion",
                resource_kind=kind,
                resource_id=identity,
                retry_on_error=True,
            )
        except TimeoutError:
            finish(kind, identity, ObjectState.FAILED)
            raise
        finish(kind, identity)

    def create_compute_instance(
        self,
        *,
        catalog_item: str,
        subnet_ids: list[str],
        name: str | None = None,
        boot_disk_storage_tier: str | None = None,
    ) -> str:
        attachments = [{"subnet": {"id": sid}} for sid in subnet_ids]
        spec: dict[str, Any] = {"catalog_item": {"id": catalog_item}, "network_attachments": attachments}
        if boot_disk_storage_tier is not None:
            spec["boot_disk"] = {"storage_tier": {"name": boot_disk_storage_tier}}
        obj: dict[str, Any] = {"spec": spec}
        if name is not None:
            obj["metadata"] = {"name": name}
        response: dict[str, Any] = self.call(service=f"{PUBLIC_API}.ComputeInstances/Create", data={"object": obj})
        return response["object"]["id"]

    def update_compute_instance_run_strategy(self, *, ci_id: str, run_strategy: str) -> dict[str, Any]:
        return self.call(
            service=f"{PUBLIC_API}.ComputeInstances/Update",
            data={
                "object": {"id": ci_id, "spec": {"run_strategy": run_strategy}},
                "updateMask": {"paths": ["spec.run_strategy"]},
            },
        )

    def update_compute_instance_instance_type(
        self, *, ci_id: str, instance_type: str, instance_type_tenant: str = "shared"
    ) -> dict[str, Any]:
        return self.call(
            service=f"{PUBLIC_API}.ComputeInstances/Update",
            data={
                "object": {
                    "id": ci_id,
                    "spec": {"instance_type": {"id": instance_type, "tenant": instance_type_tenant}},
                },
                "updateMask": {"paths": ["spec.instance_type"]},
            },
        )

    def delete_compute_instance(self, *, ci_id: str) -> None:
        self.call(service=f"{PUBLIC_API}.ComputeInstances/Delete", data={"id": ci_id})

    def list_compute_instance_ids(self) -> list[str]:
        response: dict[str, Any] = self.call(service=f"{PUBLIC_API}.ComputeInstances/List")
        return [item["id"] for item in response.get("items", [])]

    def get_compute_instance(self, *, ci_id: str) -> dict[str, Any]:
        return self.call(service=f"{PUBLIC_API}.ComputeInstances/Get", data={"id": ci_id})

    def get_hub(self, *, hub_id: str) -> dict[str, Any]:
        return self.call(service=f"{PRIVATE_API}.Hubs/Get", data={"id": hub_id})

    def find_hub_by_name(self, *, name: str) -> dict[str, Any] | None:
        response = _retry_transport(
            lambda: self.call(
                service=f"{PRIVATE_API}.Hubs/List",
                data={"filter": f"this.metadata.name == {json.dumps(name)}", "limit": 1},
            ),
            f"list Hub '{name}'",
        )
        return next(iter(response.get("items", [])), None)

    def find_workloadcluster(self, *, filter_expr: str) -> dict[str, Any] | None:
        response = _retry_transport(
            lambda: self.call(service=f"{PRIVATE_API}.WorkloadClusters/List", data={"filter": filter_expr, "limit": 1}),
            "list WorkloadClusters",
        )
        return next(iter(response.get("items", [])), None)

    def update_restart(self, *, uuid: str, template: str, timestamp: str) -> dict[str, Any]:
        return self.call(
            service=f"{PUBLIC_API}.ComputeInstances/Update",
            data={
                "object": {"id": uuid, "spec": {"template": {"name": template}, "restart_requested_at": timestamp}},
                "updateMask": {"paths": ["spec.restart_requested_at"]},
            },
        )

    # VirtualNetwork operations

    def create_virtual_network(
        self, *, name: str, ipv4_cidr: str, tenant: str | None = None, project: str | None = None
    ) -> str:
        return self.create_resource(
            "VirtualNetwork",
            data={
                "object": {
                    "metadata": _metadata(name=name, tenant=tenant, project=project),
                    "spec": {"ipv4_cidr": ipv4_cidr},
                }
            },
        )

    def get_virtual_network(self, *, vn_id: str) -> dict[str, Any]:
        return self.call(service=f"{PUBLIC_API}.VirtualNetworks/Get", data={"id": vn_id})

    def list_virtual_network_ids(self) -> list[str]:
        response: dict[str, Any] = self.call(service=f"{PUBLIC_API}.VirtualNetworks/List")
        return [item["id"] for item in response.get("items", [])]

    def delete_virtual_network(self, *, vn_id: str) -> None:
        self.call(service=f"{PUBLIC_API}.VirtualNetworks/Delete", data={"id": vn_id})

    # Subnet operations

    def create_subnet(
        self, *, name: str, virtual_network: str, ipv4_cidr: str, tenant: str | None = None, project: str | None = None
    ) -> str:
        return self.create_resource(
            "Subnet",
            data={
                "object": {
                    "metadata": _metadata(name=name, tenant=tenant, project=project),
                    "spec": {"virtual_network": {"id": virtual_network}, "ipv4_cidr": ipv4_cidr},
                }
            },
        )

    def get_subnet(self, *, subnet_id: str) -> dict[str, Any]:
        return self.call(service=f"{PUBLIC_API}.Subnets/Get", data={"id": subnet_id})

    def list_subnet_ids(self) -> list[str]:
        response: dict[str, Any] = self.call(service=f"{PUBLIC_API}.Subnets/List")
        return [item["id"] for item in response.get("items", [])]

    def delete_subnet(self, *, subnet_id: str) -> None:
        self.call(service=f"{PUBLIC_API}.Subnets/Delete", data={"id": subnet_id})

    def call_unchecked(
        self, *, service: str, data: dict[str, Any] | None = None, timeout: int = 300
    ) -> tuple[str, int]:
        __tracebackhide__ = True
        return run_unchecked(*self._build_args(service=service, data=data), timeout=timeout)

    def get_quota_default(self, *, dimension: str) -> dict[str, Any] | None:
        """The default limit of one dimension, or None when it has none."""
        items = self.list_with_filter(
            service=f"{PRIVATE_API}.QuotaDefaultLimits/List", filter_expr=f'this.spec.dimension == "{dimension}"'
        )
        return items[0] if items else None

    def set_quota_default(self, *, dimension: str, value: int = QUOTA_DEFAULT_VALUE) -> str:
        """Set the default limit of one quota dimension for every tenant and return its id.

        Creates the default, or replaces its value when the dimension already
        has one. Defaults belong to no tenant, so this needs the private (cloud
        provider admin) identity.
        """
        return self.upsert_quota_limit(dimension=dimension, value=value)

    def upsert_quota_limit(
        self, *, dimension: str, value: int = QUOTA_DEFAULT_VALUE, tenant: str = "", project: str = ""
    ) -> str:
        """Create or replace one quota limit row and return its id.

        With no tenant the row is the dimension's default for every tenant. With
        a tenant it is that tenant's override, or the project's own limit when a
        project is named; only the private (cloud provider admin) identity may
        set either. Replacing the value of a row a prior run left behind keeps
        repeated runs convergent, and a create that loses a race to another
        xdist worker seeding the same row is treated as that row's update. The
        id lets a caller delete the row it created, or put back the value it
        changed.
        """
        name = quota_limit_name(dimension)
        if tenant:
            service = "QuotaLimits"
            filter_expr = f'this.metadata.tenant == "{tenant}" && this.spec.dimension == "{dimension}"'
            metadata: dict[str, str] = {"name": name, "tenant": tenant}
            if project:
                metadata["project"] = project
            spec: dict[str, Any] = {
                "dimension": dimension,
                "value": str(value),
                "scope": "QUOTA_SCOPE_PROJECT" if project else "QUOTA_SCOPE_TENANT",
            }
            object_: dict[str, Any] = {"metadata": metadata, "spec": spec}
        else:
            service = "QuotaDefaultLimits"
            filter_expr = f'this.spec.dimension == "{dimension}"'
            object_ = {"metadata": {"name": name}, "spec": {"dimension": dimension, "value": str(value)}}

        def find() -> dict[str, Any] | None:
            rows = self.list_with_filter(service=f"{PRIVATE_API}.{service}/List", filter_expr=filter_expr)
            return next((row for row in rows if ((row.get("metadata") or {}).get("project") or "") == project), None)

        def replace(object_id: str) -> str:
            self.call(
                service=f"{PRIVATE_API}.{service}/Update",
                data={
                    "object": {"id": object_id, "spec": {"value": str(value)}},
                    "updateMask": {"paths": ["spec.value"]},
                },
            )
            return object_id

        existing = find()
        if existing:
            return replace(str(existing["id"]))
        try:
            response = self.call(service=f"{PRIVATE_API}.{service}/Create", data={"object": object_})
        except subprocess.CalledProcessError as e:
            output = (e.stdout or "") + (e.stderr or "")
            # Another worker seeded the same row between the list and the create.
            if not re.search(r"Code:\s*AlreadyExists", output):
                raise
            seeded = find()
            if seeded is None:
                raise
            return replace(str(seeded["id"]))
        return str(response["object"]["id"])

    def delete_quota_default(self, *, default_id: str) -> None:
        self.call(service=f"{PRIVATE_API}.QuotaDefaultLimits/Delete", data={"id": default_id})

    # Cluster operations

    def list_cluster_ids(self) -> list[str]:
        response: dict[str, Any] = self.call(service=f"{PUBLIC_API}.Clusters/List")
        return [item["id"] for item in response.get("items", [])]

    def get_cluster(self, *, cluster_id: str) -> dict[str, Any]:
        return self.call(service=f"{PUBLIC_API}.Clusters/Get", data={"id": cluster_id})

    def get_cluster_condition_status(self, *, cluster_id: str, condition_type: str) -> str:
        cluster = self.get_cluster(cluster_id=cluster_id)
        conditions: list[dict[str, Any]] = cluster.get("object", {}).get("status", {}).get("conditions", [])
        for condition in conditions:
            if condition.get("type") == condition_type:
                return condition.get("status", "")
        return ""

    # SecurityGroup operations

    def create_security_group(self, *, name: str, virtual_network: str) -> str:
        response: dict[str, Any] = self.call(
            service=f"{PUBLIC_API}.SecurityGroups/Create",
            data={"object": {"metadata": {"name": name}, "spec": {"virtual_network": {"id": virtual_network}}}},
        )
        return response["object"]["id"]

    def get_security_group(self, *, sg_id: str) -> dict[str, Any]:
        return self.call(service=f"{PUBLIC_API}.SecurityGroups/Get", data={"id": sg_id})

    def list_security_group_ids(self) -> list[str]:
        response: dict[str, Any] = self.call(service=f"{PUBLIC_API}.SecurityGroups/List")
        return [item["id"] for item in response.get("items", [])]

    def delete_security_group(self, *, sg_id: str) -> None:
        self.call(service=f"{PUBLIC_API}.SecurityGroups/Delete", data={"id": sg_id})

    def create_security_group_with_rules(
        self,
        *,
        name: str,
        virtual_network: str,
        ingress: list[dict[str, Any]] | None = None,
        egress: list[dict[str, Any]] | None = None,
        tenant: str | None = None,
        project: str | None = None,
    ) -> str:
        spec: dict[str, Any] = {"virtual_network": {"id": virtual_network}}
        if ingress is not None:
            spec["ingress"] = ingress
        if egress is not None:
            spec["egress"] = egress
        return self.create_resource(
            "SecurityGroup",
            data={"object": {"metadata": _metadata(name=name, tenant=tenant, project=project), "spec": spec}},
        )

    def update_security_group_rules(
        self, *, sg_id: str, ingress: list[dict[str, Any]], egress: list[dict[str, Any]]
    ) -> dict[str, Any]:
        """Replace both rule lists; the public API clears a list that is omitted."""
        return self.call(
            service=f"{PUBLIC_API}.SecurityGroups/Update",
            data={"object": {"id": sg_id, "spec": {"ingress": ingress, "egress": egress}}},
        )

    # Console operations

    def create_console_session(
        self, *, resource_type: str, resource_id: str, console_type: str, client_id: str = ""
    ) -> dict[str, Any]:
        data: dict[str, Any] = {
            "object": {"resourceType": resource_type, "resourceId": resource_id, "type": console_type}
        }
        if client_id:
            data["object"]["clientId"] = client_id
        response: dict[str, Any] = self.call(service=f"{PUBLIC_API}.ConsoleSessions/Create", data=data)
        return response["object"]

    # Tenant operations

    def ensure_tenant(self, *, name: str, retries: int = 10, delay: int = 5) -> None:
        """Create a tenant if it does not exist, retrying the first-call transport failure.

        AlreadyExists is idempotent success; every other error fails fast.
        """

        def create() -> None:
            try:
                self.call(service=f"{PRIVATE_API}.Tenants/Create", data={"object": {"metadata": {"name": name}}})
            except subprocess.CalledProcessError as e:
                output = (e.stdout or "") + (e.stderr or "")
                if re.search(r"Code:\s*AlreadyExists", output):
                    return
                raise

        _retry_transport(create, f"create tenant '{name}'", retries=retries, delay=delay)

    def find_tenant_id(self, *, name: str) -> str:
        """Return the tenant UUID for ``name``, or empty string if it is missing."""
        items = self.list_with_filter(
            service=f"{PRIVATE_API}.Tenants/List", filter_expr=f'this.metadata.name == "{name}"'
        )
        if not items:
            items = []
            offset = 0
            while True:
                response: dict[str, Any] = self.call(
                    service=f"{PRIVATE_API}.Tenants/List", data={"offset": offset, "limit": 100}
                )
                page = response.get("items", [])
                items.extend(item for item in page if item.get("metadata", {}).get("name") == name)
                offset += len(page)
                if not page or offset >= int(response.get("total", 0)):
                    break
        return str(items[0]["id"]) if items and items[0].get("id") else ""

    def get_tenant_by_name(self, *, name: str) -> dict[str, Any] | None:
        """Get a private Tenant by its exact metadata name.

        List supports CEL filtering but does not provide a direct name lookup;
        resolve the ID first, then use Get for the full status conditions.
        """
        response: dict[str, Any] = self.call(
            service=f"{PRIVATE_API}.Tenants/List", data={"filter": f"this.metadata.name == {json.dumps(name)}"}
        )
        matches = [tenant for tenant in response.get("items", []) if tenant.get("metadata", {}).get("name") == name]
        if not matches:
            return None
        if len(matches) > 1:
            raise RuntimeError(f"Found multiple Fulfillment tenants named '{name}'")

        tenant_id = matches[0].get("id")
        if not tenant_id:
            raise RuntimeError(f"Fulfillment tenant '{name}' has no ID")
        tenant_response: dict[str, Any] = self.call(service=f"{PRIVATE_API}.Tenants/Get", data={"id": tenant_id})
        return tenant_response.get("object")

    # ExternalIPPool operations (private API only)

    def create_external_ip_pool(self, *, name: str, cidrs: list[str], ip_family: str = "IP_FAMILY_IPV4") -> str:
        response: dict[str, Any] = self.call(
            service=f"{PRIVATE_API}.ExternalIPPools/Create",
            data={"object": {"metadata": _metadata(name=name), "spec": {"cidrs": cidrs, "ip_family": ip_family}}},
        )
        return response["object"]["id"]

    def get_external_ip_pool(self, *, pool_id: str) -> dict[str, Any]:
        return self.call(service=f"{PRIVATE_API}.ExternalIPPools/Get", data={"id": pool_id})

    def list_external_ip_pool_ids(self) -> list[str]:
        response: dict[str, Any] = self.call(service=f"{PRIVATE_API}.ExternalIPPools/List")
        return [item["id"] for item in response.get("items", [])]

    def delete_external_ip_pool(self, *, pool_id: str) -> None:
        self.call(service=f"{PRIVATE_API}.ExternalIPPools/Delete", data={"id": pool_id})

    # ExternalIP operations (public API)

    def create_external_ip(self, *, name: str, pool: str, tenant: str | None = None, project: str | None = None) -> str:
        return self.create_resource(
            "ExternalIP",
            data={
                "object": {
                    "metadata": _metadata(name=name, tenant=tenant, project=project),
                    "spec": {"pool": {"id": pool}},
                }
            },
        )

    def get_external_ip(self, *, external_ip_id: str) -> dict[str, Any]:
        return self.call(service=f"{PUBLIC_API}.ExternalIPs/Get", data={"id": external_ip_id})

    def get_private_external_ip(self, *, external_ip_id: str) -> dict[str, Any]:
        return self.call(service=f"{PRIVATE_API}.ExternalIPs/Get", data={"id": external_ip_id})

    def list_private_external_ips(self) -> list[dict[str, Any]]:
        """Every live ExternalIP of every tenant, with labels and pool, through the private API."""
        return self.call(service=f"{PRIVATE_API}.ExternalIPs/List").get("items", [])

    def list_external_ip_ids(self) -> list[str]:
        response: dict[str, Any] = self.call(service=f"{PUBLIC_API}.ExternalIPs/List")
        return [item["id"] for item in response.get("items", [])]

    def delete_external_ip(self, *, external_ip_id: str) -> None:
        self.call(service=f"{PUBLIC_API}.ExternalIPs/Delete", data={"id": external_ip_id})

    # ExternalIPAttachment operations (public API)

    def create_external_ip_attachment(self, *, name: str, external_ip: str, compute_instance: str) -> str:
        return self.create_resource(
            "ExternalIPAttachment",
            data={
                "object": {
                    "metadata": {"name": name},
                    "spec": {"external_ip": {"id": external_ip}, "compute_instance": {"id": compute_instance}},
                }
            },
        )

    def get_external_ip_attachment(self, *, attachment_id: str) -> dict[str, Any]:
        return self.call(service=f"{PUBLIC_API}.ExternalIPAttachments/Get", data={"id": attachment_id})

    def list_external_ip_attachment_ids(self) -> list[str]:
        response: dict[str, Any] = self.call(service=f"{PUBLIC_API}.ExternalIPAttachments/List")
        return [item["id"] for item in response.get("items", [])]

    def delete_external_ip_attachment(self, *, attachment_id: str) -> None:
        self.call(service=f"{PUBLIC_API}.ExternalIPAttachments/Delete", data={"id": attachment_id})

    def create_external_ip_attachment_bmi(
        self, *, name: str, external_ip: str, baremetal_instance: str, tenant: str | None = None
    ) -> str:
        return self.create_resource(
            "ExternalIPAttachment",
            data={
                "object": {
                    "metadata": _metadata(name=name, tenant=tenant),
                    "spec": {"external_ip": {"id": external_ip}, "baremetal_instance": {"id": baremetal_instance}},
                }
            },
        )

    # ClusterCatalogItem operations

    def create_cluster_catalog_item(
        self,
        *,
        name: str,
        template: str,
        published: bool = True,
        fields: dict[str, Any] | None = None,
        tenant: str | None = None,
        api: str = PUBLIC_API,
    ) -> str:
        obj: dict[str, Any] = {
            "metadata": _metadata(name=name, tenant=tenant),
            "title": name,
            "template": {"name": template, "shared": True},
            "published": published,
        }
        if fields is not None:
            obj["fields"] = fields
        response: dict[str, Any] = self.call(service=f"{api}.ClusterCatalogItems/Create", data={"object": obj})
        return response["object"]["id"]

    def get_cluster_catalog_item(self, *, catalog_item_id: str) -> dict[str, Any]:
        return self.call(service=f"{PUBLIC_API}.ClusterCatalogItems/Get", data={"id": catalog_item_id})

    def list_cluster_catalog_item_ids(self, *, published_only: bool = False) -> list[str]:
        response: dict[str, Any] = self.call(
            service=f"{PUBLIC_API}.ClusterCatalogItems/List",
            data={"filter": "this.published"} if published_only else {},
        )
        return [item["id"] for item in response.get("items", [])]

    def update_cluster_catalog_item(self, *, catalog_item_id: str, **fields: Any) -> dict[str, Any]:  # noqa: ANN401
        if not fields:
            raise ValueError("update_cluster_catalog_item requires at least one field to update")
        obj: dict[str, Any] = {"id": catalog_item_id, **fields}
        data: dict[str, Any] = {"object": obj, "update_mask": {"paths": list(fields.keys())}}
        return self.call(service=f"{PUBLIC_API}.ClusterCatalogItems/Update", data=data)

    def delete_cluster_catalog_item(self, *, catalog_item_id: str, api: str = PUBLIC_API) -> None:
        self.call(service=f"{api}.ClusterCatalogItems/Delete", data={"id": catalog_item_id})

    # ComputeInstanceCatalogItem operations

    def create_compute_instance_catalog_item(
        self,
        *,
        name: str,
        template: str,
        published: bool = True,
        fields: dict[str, Any] | None = None,
        api: str = PUBLIC_API,
    ) -> str:
        obj: dict[str, Any] = {
            "metadata": {"name": name},
            "title": name,
            "template": {"name": template, "tenant": "shared"},
            "published": published,
        }
        if fields is not None:
            obj["fields"] = fields
        response: dict[str, Any] = self.call(service=f"{api}.ComputeInstanceCatalogItems/Create", data={"object": obj})
        return response["object"]["id"]

    def get_compute_instance_catalog_item(self, *, catalog_item_id: str) -> dict[str, Any]:
        return self.call(service=f"{PUBLIC_API}.ComputeInstanceCatalogItems/Get", data={"id": catalog_item_id})

    def list_compute_instance_catalog_item_ids(self, *, published_only: bool = False) -> list[str]:
        response: dict[str, Any] = self.call(
            service=f"{PUBLIC_API}.ComputeInstanceCatalogItems/List",
            data={"filter": "this.published"} if published_only else {},
        )
        return [item["id"] for item in response.get("items", [])]

    def update_compute_instance_catalog_item(self, *, catalog_item_id: str, **fields: Any) -> dict[str, Any]:  # noqa: ANN401
        if not fields:
            raise ValueError("update_compute_instance_catalog_item requires at least one field to update")
        obj: dict[str, Any] = {"id": catalog_item_id, **fields}
        data: dict[str, Any] = {"object": obj, "update_mask": {"paths": list(fields.keys())}}
        return self.call(service=f"{PUBLIC_API}.ComputeInstanceCatalogItems/Update", data=data)

    def delete_compute_instance_catalog_item(self, *, catalog_item_id: str, api: str = PUBLIC_API) -> None:
        self.call(service=f"{api}.ComputeInstanceCatalogItems/Delete", data={"id": catalog_item_id})

    # InstanceType operations (private API only)

    def create_instance_type(
        self, *, name: str, vcpus: int, memory_gib: int, description: str = "", gpu: dict[str, Any] | None = None
    ) -> str:
        spec: dict[str, Any] = {"vcpus": vcpus, "memory_gib": memory_gib, "description": description}
        if gpu is not None:
            spec["gpu"] = gpu
        response: dict[str, Any] = self.call(
            service=f"{PRIVATE_API}.InstanceTypes/Create", data={"object": {"metadata": {"name": name}, "spec": spec}}
        )
        # A VM of a GPU type counts against compute.gpu.<resource>, a dimension
        # named by the GPU resource, not by the type: vcpus and memory_gib are
        # the type's only fixed dimensions.
        if gpu is not None and gpu.get("resource_name"):
            self.set_quota_default(dimension=f"compute.gpu.{gpu['resource_name']}")
        return response["object"]["id"]

    def get_instance_type(self, *, name: str) -> dict[str, Any]:
        return self.call(service=f"{PRIVATE_API}.InstanceTypes/Get", data={"id": name})

    def list_instance_type_names(self) -> list[str]:
        names: list[str] = []
        page_token: str = ""
        while True:
            data: dict[str, Any] | None = {"pageToken": page_token} if page_token else None
            response: dict[str, Any] = self.call(service=f"{PRIVATE_API}.InstanceTypes/List", data=data)
            names.extend(item["metadata"]["name"] for item in response.get("items", []))
            page_token = response.get("nextPageToken", "")
            if not page_token:
                break
        return names

    def update_instance_type(self, *, name: str, state: str) -> dict[str, Any]:
        return self.call(
            service=f"{PRIVATE_API}.InstanceTypes/Update",
            data={"object": {"id": name, "spec": {"state": state}}, "updateMask": {"paths": ["spec.state"]}},
        )

    def delete_instance_type(self, *, name: str) -> None:
        self.call(service=f"{PRIVATE_API}.InstanceTypes/Delete", data={"id": name})

    # ClusterVersion operations (private API only)

    def create_cluster_version(
        self,
        *,
        version: str,
        image: str,
        disk_image: str | None = None,
        enabled: bool = True,
        is_default: bool = False,
        state: str = "CLUSTER_VERSION_STATE_ACTIVE",
    ) -> dict[str, str]:
        spec: dict[str, Any] = {
            "version": version,
            "image": image,
            "enabled": enabled,
            "is_default": is_default,
            "state": state,
        }
        if disk_image is not None:
            spec["disk_image"] = {"id": disk_image}
        response: dict[str, Any] = self.call(
            service=f"{PRIVATE_API}.ClusterVersions/Create", data={"object": {"spec": spec}}
        )
        cluster_version: dict[str, Any] = response["object"]
        return {"id": cluster_version["id"], "name": cluster_version["metadata"]["name"]}

    def get_cluster_version(self, *, version_id: str) -> dict[str, Any]:
        return self.call(service=f"{PRIVATE_API}.ClusterVersions/Get", data={"id": version_id})

    def list_cluster_version_ids(self) -> list[str]:
        response: dict[str, Any] = self.call(service=f"{PRIVATE_API}.ClusterVersions/List")
        return [item["id"] for item in response.get("items", [])]

    def update_cluster_version(self, *, version_id: str, **fields: Any) -> dict[str, Any]:  # noqa: ANN401
        if not fields:
            raise ValueError("update_cluster_version requires at least one field to update")
        return self.call(
            service=f"{PRIVATE_API}.ClusterVersions/Update",
            data={
                "object": {"id": version_id, "spec": dict(fields)},
                "updateMask": {"paths": [f"spec.{k}" for k in fields]},
            },
        )

    def delete_cluster_version(self, *, version_id: str) -> None:
        self.call(service=f"{PRIVATE_API}.ClusterVersions/Delete", data={"id": version_id})

    def ensure_cluster_version(self, *, version: str, image: str, disk_image: str | None = None) -> dict[str, str]:
        """Create a cluster version or reuse one with the same release image and worker disk."""
        try:
            return self.create_cluster_version(version=version, image=image, disk_image=disk_image)
        except subprocess.CalledProcessError as e:
            output = (e.stdout or "") + (e.stderr or "")
            if not re.search(r"Code:\s*AlreadyExists", output):
                raise RuntimeError(f"Failed to create cluster version '{version}': {output}") from e
        response: dict[str, Any] = self.call(service=f"{PRIVATE_API}.ClusterVersions/List")
        for item in response.get("items", []):
            spec = item.get("spec", {})
            if spec.get("version") == version:
                actual_disk_id = (spec.get("diskImage") or {}).get("id")
                if actual_disk_id != disk_image or spec.get("image") != image:
                    raise RuntimeError(f"Cluster version '{version}' has a different worker disk or release image")
                return {"id": item["id"], "name": item["metadata"]["name"]}
        raise RuntimeError(f"Cluster version '{version}' reported AlreadyExists but not found in list")

    def ensure_disk_image(
        self, *, name: str, source_ref: str, source_type: str, sha256_digest: str | None = None
    ) -> str:
        """Create a disk image or reuse one with the same source and checksum."""
        try:
            return self.create_disk_image(
                name=name, source_ref=source_ref, source_type=source_type, sha256_digest=sha256_digest
            )
        except subprocess.CalledProcessError as e:
            output = (e.stdout or "") + (e.stderr or "")
            if not re.search(r"Code:\s*AlreadyExists", output):
                raise RuntimeError(f"Failed to create disk image '{name}': {output}") from e
        response: dict[str, Any] = self.call(service=f"{PRIVATE_API}.DiskImages/List")
        for item in response.get("items", []):
            if item.get("metadata", {}).get("name") == name:
                spec = item["spec"]
                actual = (spec.get("sourceType"), spec.get("sourceRef"), spec.get("sha256Digest"))
                if actual != (source_type, source_ref, sha256_digest):
                    raise RuntimeError(f"Disk image '{name}' has a different source or checksum")
                return item["id"]
        raise RuntimeError(f"DiskImage '{name}' reported AlreadyExists but not found in list")

    # BareMetalInstanceType operations (private API)
    def create_bare_metal_instance_type(
        self,
        *,
        name: str,
        cores: int = 4,
        threads_per_core: int = 1,
        memory_gb: int = 16,
        architecture: str = "amd64",
        network_ports: list[dict[str, Any]] | None = None,
        host_label_selector: dict[str, str] | None = None,
        description: str = "CI bare-metal worker profile",
        tenant: str = "shared",
    ) -> str:
        """Create a BareMetalInstanceType via the private API."""
        selector = host_label_selector or DEFAULT_HOST_LABEL_SELECTOR
        ports = network_ports or default_host_network_ports()
        obj: dict[str, Any] = {
            "metadata": {"name": name, "tenant": tenant},
            "spec": {
                "hardware": {
                    "cpu": {"cores": cores, "threads_per_core": threads_per_core, "architecture": architecture},
                    "memory": {"total_gb": memory_gb},
                    "network_ports": ports,
                },
                "description": description,
                "host_label_selector": {"match_labels": selector},
            },
        }
        response: dict[str, Any] = self.call(
            service=f"{PRIVATE_API}.BareMetalInstanceTypes/Create", data={"object": obj}
        )
        # A BMI of this type counts against bare_metal.instances.<name>, a
        # dimension named by the type, so a type the suite creates must also
        # make its dimension quotable.
        self.set_quota_default(dimension=host_quota_dimension(name))
        return response["object"]["id"]

    def ensure_bare_metal_instance_type(
        self,
        *,
        name: str,
        cores: int = 4,
        threads_per_core: int = 1,
        memory_gb: int = 16,
        architecture: str = "amd64",
        network_ports: list[dict[str, Any]] | None = None,
        host_label_selector: dict[str, str] | None = None,
        description: str = "CI bare-metal worker profile",
        tenant: str = "shared",
    ) -> str:
        """Create a BareMetalInstanceType, tolerating AlreadyExists left behind by a prior run."""
        try:
            return self.create_bare_metal_instance_type(
                name=name,
                cores=cores,
                threads_per_core=threads_per_core,
                memory_gb=memory_gb,
                architecture=architecture,
                network_ports=network_ports,
                host_label_selector=host_label_selector,
                description=description,
                tenant=tenant,
            )
        except subprocess.CalledProcessError as e:
            output = (e.stdout or "") + (e.stderr or "")
            if not re.search(r"Code:\s*AlreadyExists", output):
                raise RuntimeError(f"Failed to create bare metal instance type '{name}': {output}") from e
        response: dict[str, Any] = self.call(service=f"{PRIVATE_API}.BareMetalInstanceTypes/List")
        for item in response.get("items", []):
            if item.get("metadata", {}).get("name") == name:
                # A type left behind by a prior run needs its dimension's
                # default just the same; the create path set it already.
                self.set_quota_default(dimension=host_quota_dimension(name))
                return item["id"]
        raise RuntimeError(f"BareMetalInstanceType '{name}' reported AlreadyExists but not found in list")

    # BareMetalInstance operations (public API)

    def create_baremetal_instance(
        self,
        *,
        name: str,
        catalog_item: str,
        subnet_id: str,
        security_group_id: str,
        ssh_key: str,
        tenant: str,
        disk_image: str | None = None,
        instance_type: str | None = None,
        user_data: str | None = None,
        auto_external_ip_attachment: bool = False,
        interface: str = "eth9",
        api: str = PRIVATE_API,
    ) -> str:
        spec: dict[str, Any] = {
            "catalog_item": {"name": catalog_item, "shared": True},
            "ssh_key": {"name": ssh_key},
            "run_strategy": "BARE_METAL_INSTANCE_RUN_STRATEGY_ALWAYS",
            "network_attachments": [
                {
                    "subnet": {"id": subnet_id},
                    "interface": interface,
                    "primary": True,
                    "security_groups": [{"id": security_group_id}],
                }
            ],
        }
        if auto_external_ip_attachment:
            spec["auto_external_ip_attachment"] = True
        if disk_image:
            spec["disk_image"] = {"name": disk_image, "shared": True}
        if instance_type:
            # BareMetalInstanceType lives in shared; LocalReference has no shared
            # field in proto, but the JSON mapping accepts it for name lookup.
            spec["instance_type"] = {"name": instance_type, "shared": True}
        if user_data:
            spec["user_data_source"] = {"inline": user_data}
        try:
            response: dict[str, Any] = self.call(
                service=f"{api}.BareMetalInstances/Create",
                data={"object": {"metadata": _metadata(name=name, tenant=tenant), "spec": spec}},
            )
        except subprocess.CalledProcessError as e:
            detail = re.sub(r"Bearer \S+", "Bearer [REDACTED]", (e.output or e.stderr or str(e)).strip())
            raise RuntimeError(f"BareMetalInstances/Create {name} tenant={tenant}: {detail}") from None
        return response["object"]["id"]

    def list_baremetal_instance_ids(self, *, filter_expr: str | None = None) -> list[str]:
        data: dict[str, Any] | None = {"filter": filter_expr} if filter_expr else None
        response: dict[str, Any] = self.call(service=f"{PUBLIC_API}.BareMetalInstances/List", data=data)
        return [item["id"] for item in response.get("items", [])]

    def get_baremetal_instance(self, *, bmi_id: str) -> dict[str, Any]:
        return self.call(service=f"{PUBLIC_API}.BareMetalInstances/Get", data={"id": bmi_id})

    def get_baremetal_instance_state(self, *, bmi_id: str) -> str:
        response: dict[str, Any] = self.get_baremetal_instance(bmi_id=bmi_id)
        return response.get("object", {}).get("status", {}).get("state", "")

    def update_baremetal_instance_run_strategy(self, *, bmi_id: str, run_strategy: str) -> dict[str, Any]:
        return self.call(
            service=f"{PUBLIC_API}.BareMetalInstances/Update",
            data={
                "object": {"id": bmi_id, "spec": {"run_strategy": run_strategy}},
                "updateMask": {"paths": ["spec.run_strategy"]},
            },
        )

    def update_baremetal_instance_restart_trigger(self, *, bmi_id: str, restart_trigger: int) -> dict[str, Any]:
        return self.call(
            service=f"{PUBLIC_API}.BareMetalInstances/Update",
            data={
                "object": {"id": bmi_id, "spec": {"restart_trigger": restart_trigger}},
                "updateMask": {"paths": ["spec.restart_trigger"]},
            },
        )

    def delete_baremetal_instance(self, *, bmi_id: str) -> None:
        self.call(service=f"{PUBLIC_API}.BareMetalInstances/Delete", data={"id": bmi_id})

    def create_baremetal_instance_type(
        self, *, name: str, fabric_port: str, host_label_selector: dict[str, str] | None = None
    ) -> str:
        """Create a BareMetalInstanceType via the private API."""
        selector = host_label_selector or DEFAULT_HOST_LABEL_SELECTOR
        response = self.call(
            service=f"{PRIVATE_API}.BareMetalInstanceTypes/Create",
            data={
                "object": {
                    "metadata": {"name": name, "tenant": "shared"},
                    "spec": {
                        "hardware": {
                            "cpu": {"cores": 4, "architecture": "amd64", "threads_per_core": 2},
                            "memory": {"total_gb": 8},
                            "network_ports": [
                                {"name": fabric_port, "role": "fabric", "type": "Ethernet", "speed": "10Gbps"}
                            ],
                        },
                        # Selector keys are backend-dependent: metal3 matches BMH
                        # labels (osac.openshift.io/host-type); netbox queries device
                        # custom fields as cf_<key>, so keys must be valid custom-field
                        # names there.
                        "host_label_selector": {"match_labels": selector},
                    },
                }
            },
        )
        # A BMI of this type counts against bare_metal.instances.<name>, so a
        # type the suite creates must also make its dimension quotable.
        self.set_quota_default(dimension=host_quota_dimension(name))
        return response["object"]["id"]

    def delete_baremetal_instance_type(self, *, type_id: str) -> None:
        self.call(service=f"{PRIVATE_API}.BareMetalInstanceTypes/Delete", data={"id": type_id})

    # BareMetalInstanceCatalogItem operations

    def create_baremetal_instance_catalog_item(
        self,
        *,
        name: str,
        title: str,
        description: str,
        template: str,
        fields: dict[str, Any] | None = None,
        api: str = PUBLIC_API,
    ) -> str:
        """Create a published BareMetalInstanceCatalogItem.

        ``template`` is sent as a typed shared reference ``{"name": ..., "shared": true}`` (OSAC-1330),
        matching Cluster/ComputeInstance catalog item creates.
        """
        obj: dict[str, Any] = {
            "metadata": {"name": name},
            "title": title,
            "description": description,
            "template": {"name": template, "shared": True},
            "published": True,
        }
        if fields is not None:
            obj["fields"] = fields
        response: dict[str, Any] = self.call(
            service=f"{api}.BareMetalInstanceCatalogItems/Create", data={"object": obj}
        )
        return response["object"]["id"]

    def delete_baremetal_instance_catalog_item(self, *, item_id: str, api: str = PUBLIC_API) -> None:
        self.call(service=f"{api}.BareMetalInstanceCatalogItems/Delete", data={"id": item_id})

    # DiskImage operations

    def create_disk_image(
        self,
        *,
        source_ref: str,
        architecture: list[str] | None = None,
        source_type: str = "SOURCE_TYPE_REGISTRY",
        sha256_digest: str | None = None,
        guest_os_family: str = "GUEST_OS_FAMILY_LINUX",
        name: str | None = None,
        api: str = PUBLIC_API,
    ) -> str:
        spec: dict[str, Any] = {
            "source_type": source_type,
            "source_ref": source_ref,
            "guest_os_family": guest_os_family,
            "architecture": architecture or ["ARCHITECTURE_AMD64"],
        }
        if sha256_digest is not None:
            spec["sha256_digest"] = sha256_digest
        obj: dict[str, Any] = {"spec": spec}
        if name is not None:
            obj["metadata"] = {"name": name}
        return self.create_resource("DiskImage", api=api, data={"object": obj})

    def get_disk_image(self, *, disk_image_id: str) -> dict[str, Any]:
        return self.call(service=f"{PUBLIC_API}.DiskImages/Get", data={"id": disk_image_id})

    def list_disk_image_ids(self, *, filter_expr: str | None = None) -> list[str]:
        data: dict[str, Any] | None = {"filter": filter_expr} if filter_expr else None
        response: dict[str, Any] = self.call(service=f"{PUBLIC_API}.DiskImages/List", data=data)
        return [item["id"] for item in response.get("items", [])]

    def update_disk_image_lifecycle(
        self, *, disk_image_id: str, lifecycle: str, api: str = PUBLIC_API
    ) -> dict[str, Any]:
        return self.call(
            service=f"{api}.DiskImages/Update",
            data={
                "object": {"id": disk_image_id, "spec": {"lifecycle": lifecycle}},
                "updateMask": {"paths": ["spec.lifecycle"]},
            },
        )

    def delete_disk_image(self, *, disk_image_id: str, api: str = PUBLIC_API) -> None:
        self.call(service=f"{api}.DiskImages/Delete", data={"id": disk_image_id})
        self._confirm_deletion(WaitResourceKind.DISK_IMAGE, disk_image_id, api=api)

    # ComputeInstance creation with explicit DiskImage (public API)

    def create_compute_instance_with_disk_image(
        self,
        *,
        template: str,
        disk_image_name: str,
        subnet_ids: list[str],
        security_group_ids: list[str] | None = None,
        instance_type: str | None = None,
        name: str | None = None,
        boot_disk_storage_tier: str | None = None,
    ) -> dict[str, Any]:
        attachments = [{"subnet": {"id": sid}} for sid in subnet_ids]
        if security_group_ids:
            for attachment in attachments:
                attachment["security_groups"] = [{"id": sg_id} for sg_id in security_group_ids]
        spec: dict[str, Any] = {
            "template": {"name": template, "tenant": "shared"},
            "disk_image": {"name": disk_image_name},
            "network_attachments": attachments,
        }
        if instance_type is not None:
            spec["instance_type"] = {"name": instance_type, "tenant": "shared"}
        if boot_disk_storage_tier is not None:
            spec["boot_disk"] = {"storage_tier": {"name": boot_disk_storage_tier}}
        obj: dict[str, Any] = {"spec": spec}
        if name is not None:
            obj["metadata"] = {"name": name}
        return self.call(service=f"{PUBLIC_API}.ComputeInstances/Create", data={"object": obj})

    # ComputeInstanceTemplate operations (private API)

    def create_compute_instance_template(
        self, *, template_id: str, name: str, title: str, description: str, spec_defaults: dict[str, Any] | None = None
    ) -> str:
        # template_id is mandatory on purpose: it is written verbatim into the
        # osac-operator ComputeInstance CR's spec.templateID, which the CRD
        # validates against ^[a-zA-Z_][a-zA-Z0-9._]*$. Leaving it empty makes the
        # server assign a UUIDv7 (hyphens + leading digit) that the CRD rejects at
        # admission, so the CR is never created. Real templates are published by
        # AAP with a dotted/underscored id (e.g. "osac.templates.ocp_virt_vm");
        # callers must follow that pattern.
        obj: dict[str, Any] = {
            "id": template_id,
            "metadata": {"name": name},
            "title": title,
            "description": description,
        }
        if spec_defaults is not None:
            obj["spec_defaults"] = spec_defaults
        response: dict[str, Any] = self.call(
            service=f"{PRIVATE_API}.ComputeInstanceTemplates/Create", data={"object": obj}
        )
        return response["object"]["id"]

    def delete_compute_instance_template(self, *, template_id: str) -> None:
        self.call(service=f"{PRIVATE_API}.ComputeInstanceTemplates/Delete", data={"id": template_id})

    def get_compute_instance_template(self, *, template_id: str) -> dict[str, Any]:
        return self.call(service=f"{PRIVATE_API}.ComputeInstanceTemplates/Get", data={"id": template_id})

    # Generic filtered list

    def list_with_filter(self, *, service: str, filter_expr: str) -> list[dict[str, Any]]:
        response: dict[str, Any] = self.call(service=service, data={"filter": filter_expr})
        return response.get("items", [])

    # NATGateway operations (public API)

    def create_nat_gateway(
        self, *, name: str, virtual_network_id: str, external_ip_id: str, tenant: str | None = None
    ) -> str:
        return self.create_resource(
            "NATGateway",
            data={
                "object": {
                    "metadata": _metadata(name=name, tenant=tenant),
                    "spec": {"virtual_network": {"id": virtual_network_id}, "external_ip": {"id": external_ip_id}},
                }
            },
        )

    def delete_nat_gateway(self, *, nat_gateway_id: str) -> None:
        self.call(service=f"{PUBLIC_API}.NATGateways/Delete", data={"id": nat_gateway_id})

    # RoleBinding operations (public API)

    def create_role_binding(self, *, name: str, role_name: str, user_names: list[str] | None = None) -> str:
        spec: dict[str, Any] = {"role": {"name": role_name}}
        if user_names:
            spec["users"] = [{"name": u} for u in user_names]
        response: dict[str, Any] = self.call(
            service=f"{PUBLIC_API}.RoleBindings/Create", data={"object": {"metadata": {"name": name}, "spec": spec}}
        )
        return response["object"]["id"]

    def get_role_binding(self, *, role_binding_id: str) -> dict[str, Any]:
        return self.call(service=f"{PUBLIC_API}.RoleBindings/Get", data={"id": role_binding_id})

    def delete_role_binding(self, *, role_binding_id: str) -> None:
        self.call(service=f"{PUBLIC_API}.RoleBindings/Delete", data={"id": role_binding_id})

    # ProjectMembership operations (public API)

    def create_project_membership(
        self, *, name: str, user_names: list[str], role: str = "PROJECT_MEMBERSHIP_ROLE_VIEWER"
    ) -> str:
        response: dict[str, Any] = self.call(
            service=f"{PUBLIC_API}.ProjectMemberships/Create",
            data={
                "object": {
                    "metadata": {"name": name},
                    "spec": {"role": role, "users": [{"name": u} for u in user_names]},
                }
            },
        )
        return response["object"]["id"]

    def delete_project_membership(self, *, membership_id: str) -> None:
        self.call(service=f"{PUBLIC_API}.ProjectMemberships/Delete", data={"id": membership_id})

    # NetworkClass operations (private API only)

    def list_network_classes(self) -> list[dict[str, Any]]:
        response: dict[str, Any] = self.call(service=f"{PRIVATE_API}.NetworkClasses/List")
        return response.get("items", [])

    # StorageBackend operations (private API)

    def create_storage_backend(
        self,
        *,
        name: str,
        provider: str,
        csp_managed: bool = False,
        endpoint: str = "",
        username: str = "",
        password: str = "",
    ) -> str:
        """Register a storage backend and return its id.

        A failure here carries the password in the request grpcurl echoes, so callers that
        report it must redact it (see tests.e2e.storage.setup.ensure_storage_backend_and_tiers).
        """
        __tracebackhide__ = True
        spec: dict[str, Any] = {
            "description": "E2E test storage backend",
            "provider": provider,
            "csp_managed": csp_managed,
        }
        if endpoint:
            spec["endpoint"] = endpoint
        if username or password:
            spec["credentials"] = {"username": username, "password": password}
        response: dict[str, Any] = self.call(
            service=f"{PRIVATE_API}.StorageBackends/Create", data={"object": {"metadata": {"name": name}, "spec": spec}}
        )
        return response["object"]["id"]

    def delete_storage_backend(self, *, backend_id: str) -> None:
        self.call(service=f"{PRIVATE_API}.StorageBackends/Delete", data={"id": backend_id})

    # StorageTier operations (private API)

    def get_storage_tier(self, *, name: str) -> dict[str, Any]:
        response: dict[str, Any] = self.call(
            service=f"{PRIVATE_API}.StorageTiers/List", data={"filter": f'this.metadata.name == "{name}"'}
        )
        items = response.get("items", [])
        if not items:
            raise ValueError(f"StorageTier '{name}' not found")
        return items[0]

    def list_storage_backends(self) -> list[dict[str, Any]]:
        response: dict[str, Any] = self.call(service=f"{PRIVATE_API}.StorageBackends/List")
        return response.get("items", [])

    def create_storage_tier(self, *, name: str, backend_id: str, protocol: str = "STORAGE_PROTOCOL_BLOCK") -> str:
        response: dict[str, Any] = self.call(
            service=f"{PRIVATE_API}.StorageTiers/Create",
            data={
                "object": {
                    "metadata": {"name": name},
                    "spec": {
                        "description": "E2E test storage tier",
                        "protocol": protocol,
                        "backends": [{"backend_id": backend_id}],
                    },
                }
            },
        )
        # A volume on this tier counts against storage.<name>.gib, a dimension
        # named by the tier, so a tier the suite creates must also make its
        # dimension quotable.
        self.set_quota_default(dimension=f"storage.{name}.gib")
        return response["object"]["id"]

    def delete_storage_tier(self, *, tier_id: str) -> None:
        self.call(service=f"{PRIVATE_API}.StorageTiers/Delete", data={"id": tier_id})

    # Project operations (public API)

    def create_project(self, *, name: str, parent_project_id: str | None = None) -> str:
        obj: dict[str, Any] = {"metadata": {"name": name}}
        if parent_project_id is not None:
            obj["spec"] = {"parent_project": {"id": parent_project_id}}
        return self.create_resource("Project", data={"object": obj})

    def get_project(self, *, project_id: str) -> dict[str, Any]:
        return self.call(service=f"{PUBLIC_API}.Projects/Get", data={"id": project_id})

    def list_project_ids(self) -> list[str]:
        response: dict[str, Any] = self.call(service=f"{PUBLIC_API}.Projects/List")
        return [item["id"] for item in response.get("items", [])]

    def delete_project(self, *, project_id: str) -> None:
        self.call(service=f"{PUBLIC_API}.Projects/Delete", data={"id": project_id})
        self._confirm_deletion(WaitResourceKind.PROJECT, project_id)
