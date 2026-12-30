"""Cross-tenant BMaaS + Netris networking (OSAC-5444).

What is new here (not covered by test_bmaas_networking.py)
---------------------------------------------------------
- Flow 14: tenant1 ↔ tenant2 BMI L3 isolation (separate VPCs / EVPN domains).
- Dual-tenant stacks: vnet/subnet/SG/NAT per tenant, auto-EIP on both tenants,
  NAT egress + ingress DNAT, optional SG deny, owned-resource cleanup.

What is intentionally NOT re-tested (already in test_bmaas_networking.py)
-------------------------------------------------------------------------
- Flow 11: same tenant, same subnet — L2 arping + L3 ping succeed
  (test_06_l2_arping_same_subnet, test_07_l3_ping_same_subnet).
- Flow 12: same tenant, different subnets — L3 ping succeeds, L2 arping fails
  (test_08_l3_ping_cross_subnet, test_09_l2_arping_cross_subnet_fails).

Why a separate suite
--------------------
Cross-tenant needs a second VPC and BMI (extra host time). Keeping it out of the
single-tenant networking job avoids duplicating Flow 11/12 cost on every run.
"""

from __future__ import annotations

import base64
import os
import subprocess
from collections.abc import Iterator
from typing import Any, ClassVar

import pytest

from tests.e2e.core.grpc_client import PRIVATE_API, GRPCClient
from tests.e2e.core.helpers import (
    wait_for_bmh_available,
    wait_for_bmi_cr,
    wait_for_bmi_deletion,
    wait_for_bmi_grpc_removal,
    wait_for_bmi_running,
    wait_for_external_ip_allocated,
    wait_for_external_ip_attachment_cr,
    wait_for_external_ip_attachment_ready,
    wait_for_external_ip_cr,
    wait_for_external_ip_pool_cr,
    wait_for_external_ip_pool_grpc_ready,
    wait_for_external_ip_pool_ready,
    wait_for_grpc_virtual_network_ready,
    wait_for_security_group_cr,
    wait_for_security_group_ready,
    wait_for_subnet_cr,
    wait_for_subnet_ready,
    wait_for_virtual_network_cr,
    wait_for_virtual_network_ready,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.runner import poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.networking.bmaas import bmi_ssh, guest_ssh
from tests.e2e.networking.teardown import (
    FABRIC_RETRIES,
    teardown_nat,
    teardown_nat_eip,
    teardown_sg,
    teardown_subnets,
    teardown_vnet,
    wait_owned_gone,
)

pytestmark = pytest.mark.regression

_NETRIS_BMI_RUNNING_RETRIES = 240
_SSH_ICMP_INGRESS = [
    {"protocol": "PROTOCOL_TCP", "port_from": 22, "port_to": 22, "ipv4_cidr": "0.0.0.0/0"},
    {"protocol": "PROTOCOL_ICMP", "ipv4_cidr": "0.0.0.0/0"},
]
_ALL_EGRESS = [{"protocol": "PROTOCOL_ALL", "ipv4_cidr": "0.0.0.0/0"}]


def _require(state: dict[str, Any], *keys: str) -> None:
    missing = [k for k in keys if k not in state]
    if missing:
        pytest.skip(f"Prerequisite state missing: {', '.join(missing)}")


def _disk_image_from_catalog_item(item: dict[str, Any]) -> str:
    fields = item.get("fields") or {}
    policy = fields.get("diskImage") or fields.get("disk_image") or {}
    locked = policy.get("locked") or {}
    editable = policy.get("editable") or {}
    default = editable.get("defaultValue") or editable.get("default_value") or {}
    return str(locked.get("name") or default.get("name") or "").strip()


def _catalog_disk_image_name(grpc: GRPCClient, catalog_name: str) -> str:
    """Return the disk image named by this catalog item, or an empty string."""
    items = grpc.call(service=f"{PRIVATE_API}.BareMetalInstanceCatalogItems/List").get("items") or []
    for item in items:
        meta_name = str((item.get("metadata") or {}).get("name") or "")
        if meta_name != catalog_name:
            continue
        return _disk_image_from_catalog_item(item)
    return ""


def _bmi_disk_image(grpc: GRPCClient, catalog_name: str, configured_disk_image: str) -> str | None:
    """Disk image to set on the BMI when the catalog item does not already have one.

    The catalog item's disk image is applied by the reconciler (OSAC-4894).
    The BMI leaves that field unset. The configured name is sent only for a
    catalog item that names none.
    """
    if _catalog_disk_image_name(grpc, catalog_name):
        return None
    return configured_disk_image or None


def _sg_deny_workaround() -> bool:
    return os.environ.get("OSAC_SG_DENY_WORKAROUND", "") == "1"


def _create_bmi(
    grpc: GRPCClient,
    *,
    name: str,
    catalog: str,
    subnet_id: str,
    security_group_id: str,
    ssh_key: str,
    tenant: str,
    disk_image: str | None,
    user_data: str,
    auto_eip: bool,
    instance_type: str | None = None,
) -> str:
    """Create a BMI. If auto_eip, set spec.auto_external_ip_attachment unless the catalog locks it."""
    kwargs: dict[str, Any] = {
        "name": name,
        "catalog_item": catalog,
        "subnet_id": subnet_id,
        "security_group_id": security_group_id,
        "ssh_key": ssh_key,
        "tenant": tenant,
        "disk_image": disk_image,
        "user_data": user_data,
        "instance_type": instance_type,
    }
    if not auto_eip:
        return grpc.create_baremetal_instance(**kwargs)
    try:
        return grpc.create_baremetal_instance(**kwargs, auto_external_ip_attachment=True)
    except RuntimeError as exc:
        detail = str(exc)
        if "InvalidArgument" not in detail:
            raise
        return grpc.create_baremetal_instance(**kwargs)


def _teardown_owned_resources(state: dict[str, Any], grpc: GRPCClient, k8s: K8sClient, bmh_namespace: str) -> None:
    """Delete only IDs recorded in ``state``. Safe on a partial run."""
    if state.get("_teardown_done"):
        return
    errors: list[BaseException] = []

    def _phase(fn) -> None:  # noqa: ANN001
        try:
            fn()
        except Exception as exc:  # noqa: BLE001 — keep remaining teardown phases
            errors.append(exc)

    if "ingress_attach_id" in state:
        aid = state["ingress_attach_id"]
        _phase(
            lambda: wait_owned_gone(
                description=f"ingress attachment {aid} gone",
                api_gone=lambda: aid not in grpc.list_external_ip_attachment_ids(),
                cr_gone=lambda: k8s.get_external_ip_attachment_name(uuid=aid, checked=False) == "",
                delete=lambda: grpc.delete_external_ip_attachment(attachment_id=aid),
                resource_kind=WaitResourceKind.EXTERNAL_IP_ATTACHMENT,
                resource_id=aid,
            )
        )
    if "ingress_eip_id" in state:
        eip_id = state["ingress_eip_id"]
        _phase(
            lambda: wait_owned_gone(
                description=f"ingress EIP {eip_id} gone",
                api_gone=lambda: eip_id not in grpc.list_external_ip_ids(),
                cr_gone=lambda: k8s.get_external_ip_name(uuid=eip_id, checked=False) == "",
                delete=lambda: grpc.delete_external_ip(external_ip_id=eip_id),
                resource_kind=WaitResourceKind.EXTERNAL_IP,
                resource_id=eip_id,
            )
        )

    for key in ("t2_b", "t1_a"):
        bmi = state.get(key) or {}
        auto_attach_id = bmi.get("auto_attach_id")
        auto_eip_id = bmi.get("auto_eip_id")
        if auto_attach_id:
            _phase(
                lambda aid=auto_attach_id, k=key: wait_owned_gone(
                    description=f"{k} auto-EIP attachment gone",
                    api_gone=lambda: aid not in grpc.list_external_ip_attachment_ids(),
                    cr_gone=lambda: k8s.get_external_ip_attachment_name(uuid=aid, checked=False) == "",
                    delete=lambda: grpc.delete_external_ip_attachment(attachment_id=aid),
                    resource_kind=WaitResourceKind.EXTERNAL_IP_ATTACHMENT,
                    resource_id=aid,
                )
            )
        if auto_eip_id:
            _phase(
                lambda eid=auto_eip_id, k=key: wait_owned_gone(
                    description=f"{k} auto-EIP gone",
                    api_gone=lambda: eid not in grpc.list_external_ip_ids(),
                    cr_gone=lambda: k8s.get_external_ip_name(uuid=eid, checked=False) == "",
                    delete=lambda: grpc.delete_external_ip(external_ip_id=eid),
                    resource_kind=WaitResourceKind.EXTERNAL_IP,
                    resource_id=eid,
                )
            )

    bmis = list(state.get("bmis") or [])
    for bmi in bmis:
        try:
            grpc.delete_baremetal_instance(bmi_id=bmi["id"])
        except Exception:  # noqa: BLE001 — already gone
            pass
    for bmi in bmis:

        def _wait_bmi(target: dict[str, Any] = bmi) -> None:
            if target.get("cr"):
                wait_for_bmi_deletion(k8s=k8s, name=target["cr"])
            wait_for_bmi_grpc_removal(grpc=grpc, uuid=target["id"])
            if target.get("bmh"):
                wait_for_bmh_available(k8s=k8s, name=target["bmh"], bmh_namespace=bmh_namespace)

        _phase(_wait_bmi)

    for secret in state.get("ssh_keys") or []:
        _phase(
            lambda item=secret: grpc.call(
                service=f"{PRIVATE_API}.Secrets/Delete", data={"id": item["id"]}
            )
        )

    stacks = [net for net in (state.get("t1_net"), state.get("t2_net")) if net]
    for net in stacks:
        _phase(lambda n=net: teardown_nat(grpc, k8s, n))
    for net in stacks:
        _phase(lambda n=net: teardown_nat_eip(grpc, k8s, n))
    for net in stacks:
        _phase(lambda n=net: teardown_sg(grpc, k8s, n))
    for net in stacks:
        _phase(lambda n=net: teardown_subnets(grpc, k8s, n))
    for net in stacks:
        _phase(lambda n=net: teardown_vnet(grpc, k8s, n))

    if state.get("pool_owned") and state.get("pool_id"):
        pool_id = state["pool_id"]

        def _wait_pool() -> None:
            try:
                grpc.delete_external_ip_pool(pool_id=pool_id)
            except Exception:  # noqa: BLE001 — already gone
                pass
            wait_owned_gone(
                description=f"ExternalIPPool {pool_id} gone",
                api_gone=lambda: pool_id not in grpc.list_external_ip_pool_ids(),
                cr_gone=lambda: k8s.get_external_ip_pool_name(uuid=pool_id, checked=False) == "",
                retries=FABRIC_RETRIES,
                resource_kind=WaitResourceKind.EXTERNAL_IP_POOL,
                resource_id=pool_id,
            )

        _phase(_wait_pool)
    if errors:
        raise RuntimeError(f"{len(errors)} teardown phase(s) failed: {errors[0]}") from errors[0]
    state["_teardown_done"] = True


class TestCrossTenantBmaasNetworking:
    state: ClassVar[dict[str, Any]] = {}

    @pytest.fixture(scope="class", autouse=True)
    @classmethod
    def _owned_resource_finalizer(
        cls, private_grpc: GRPCClient, k8s_hub_client: K8sClient, bmh_namespace: str
    ) -> Iterator[None]:
        guest_ssh.register_guest_snapshot("guests-bmaas-cross-tenant", lambda: list(cls.state.get("bmis") or []))
        yield
        guest_ssh.unregister_guest_snapshot("guests-bmaas-cross-tenant")
        _teardown_owned_resources(cls.state, private_grpc, k8s_hub_client, bmh_namespace)

    def test_00_resolve_tenants(self, private_grpc: GRPCClient) -> None:
        """Reuse session tenants (ensure_tenants: tenant1/tenant2). Do not create or delete them."""
        t1, t2 = "tenant1", "tenant2"
        for name in (t1, t2):
            assert name != "shared"
            assert private_grpc.find_tenant_id(name=name)
        self.__class__.state.update(t1=t1, t2=t2)

    def test_01_resolve_external_ip_pool(
        self, private_grpc: GRPCClient, k8s_hub_client: K8sClient, net_test_run_id: str, external_ip_pool_cidr: str
    ) -> None:
        def _cidrs(item: dict[str, Any]) -> list[str]:
            spec = item.get("spec") or {}
            return [str(c) for c in (spec.get("cidrs") or [])]

        def _state(item: dict[str, Any]) -> str:
            return str((item.get("status") or {}).get("state") or "")

        def _adopt(item: dict[str, Any], *, owned: bool) -> None:
            pool_id = str(item.get("id") or "")
            assert pool_id
            print(
                f"Reusing ExternalIPPool {pool_id} name={(item.get('metadata') or {}).get('name')} state={_state(item)}"
            )
            self.__class__.state.update(pool_id=pool_id, pool_owned=owned)
            if _state(item) in ("EXTERNAL_IP_POOL_STATE_READY", "Ready"):
                return
            pool_cr = wait_for_external_ip_pool_cr(k8s=k8s_hub_client, uuid=pool_id)
            wait_for_external_ip_pool_ready(k8s=k8s_hub_client, name=pool_cr)
            wait_for_external_ip_pool_grpc_ready(private_grpc=private_grpc, pool_id=pool_id)
            self.__class__.state["pool_cr"] = pool_cr

        listed = private_grpc.call(service="osac.private.v1.ExternalIPPools/List").get("items") or []
        ready = next(
            (item for item in listed if item.get("id") and _state(item) in ("EXTERNAL_IP_POOL_STATE_READY", "Ready")),
            None,
        )
        matching = next((item for item in listed if item.get("id") and external_ip_pool_cidr in _cidrs(item)), None)
        if ready is not None:
            _adopt(ready, owned=False)
            return
        if matching is not None:
            _adopt(matching, owned=False)
            return

        pool_name = f"xt-pool-{net_test_run_id}"
        try:
            pool_id = private_grpc.create_external_ip_pool(name=pool_name, cidrs=[external_ip_pool_cidr])
        except subprocess.CalledProcessError as exc:
            output = (exc.output or "") + (getattr(exc, "stderr", None) or "")
            if "AlreadyExists" not in output and "already exists" not in output.lower():
                raise RuntimeError(f"ExternalIPPools/Create failed: {output}") from exc
            listed = private_grpc.call(service="osac.private.v1.ExternalIPPools/List").get("items") or []
            matching = next((item for item in listed if item.get("id") and external_ip_pool_cidr in _cidrs(item)), None)
            if matching is None:
                matching = next((item for item in listed if item.get("id")), None)
            if matching is None:
                raise RuntimeError(f"ExternalIPPools/Create AlreadyExists but List is empty: {output}") from exc
            _adopt(matching, owned=False)
            return
        self.__class__.state.update(pool_id=pool_id, pool_owned=True)
        pool_cr = wait_for_external_ip_pool_cr(k8s=k8s_hub_client, uuid=pool_id)
        wait_for_external_ip_pool_ready(k8s=k8s_hub_client, name=pool_cr)
        wait_for_external_ip_pool_grpc_ready(private_grpc=private_grpc, pool_id=pool_id)
        self.__class__.state["pool_cr"] = pool_cr

    def test_02_create_tenant_networks(
        self, private_grpc: GRPCClient, k8s_hub_client: K8sClient, net_test_run_id: str
    ) -> None:
        _require(self.state, "t1", "t2", "pool_id")
        for key, cidr_base in (("t2", "172.21"), ("t1", "172.22")):
            tenant = self.state[key]
            vnet_name = f"{key}-net-{net_test_run_id}"
            net: dict[str, Any] = {"tenant": tenant, "vnet_name": vnet_name, "cidr_base": cidr_base}
            self.__class__.state[f"{key}_net"] = net
            net["vnet_id"] = private_grpc.create_virtual_network(
                name=vnet_name, ipv4_cidr=f"{cidr_base}.0.0/16", tenant=tenant
            )
            net["vnet_cr"] = wait_for_virtual_network_cr(k8s=k8s_hub_client, uuid=net["vnet_id"])
            wait_for_virtual_network_ready(k8s=k8s_hub_client, name=net["vnet_cr"])
            wait_for_grpc_virtual_network_ready(grpc=private_grpc, vn_id=net["vnet_id"])
            net["sub_a_id"] = private_grpc.create_subnet(
                name=f"{key}-sa-{net_test_run_id}",
                virtual_network=net["vnet_id"],
                ipv4_cidr=f"{cidr_base}.1.0/24",
                tenant=tenant,
            )
            net["sub_b_id"] = private_grpc.create_subnet(
                name=f"{key}-sb-{net_test_run_id}",
                virtual_network=net["vnet_id"],
                ipv4_cidr=f"{cidr_base}.2.0/24",
                tenant=tenant,
            )
            net["sub_a_cr"] = wait_for_subnet_cr(k8s=k8s_hub_client, uuid=net["sub_a_id"])
            net["sub_b_cr"] = wait_for_subnet_cr(k8s=k8s_hub_client, uuid=net["sub_b_id"])
            wait_for_subnet_ready(k8s=k8s_hub_client, name=net["sub_a_cr"])
            wait_for_subnet_ready(k8s=k8s_hub_client, name=net["sub_b_cr"])
            net["sg_id"] = private_grpc.create_security_group_with_rules(
                name=f"{key}-sg-{net_test_run_id}",
                virtual_network=net["vnet_id"],
                ingress=_SSH_ICMP_INGRESS,
                egress=_ALL_EGRESS,
                tenant=tenant,
            )
            net["sg_cr"] = wait_for_security_group_cr(k8s=k8s_hub_client, uuid=net["sg_id"])
            wait_for_security_group_ready(k8s=k8s_hub_client, name=net["sg_cr"])
            nat_eip_name = f"{key}-nat-eip-{net_test_run_id}"
            net["nat_eip_name"] = nat_eip_name
            net["nat_eip_id"] = private_grpc.create_external_ip(
                name=nat_eip_name, pool=self.state["pool_id"], tenant=tenant
            )
            net["nat_eip_cr"] = wait_for_external_ip_cr(k8s=k8s_hub_client, uuid=net["nat_eip_id"])
            wait_for_external_ip_allocated(k8s=k8s_hub_client, name=net["nat_eip_cr"])
            net["nat_id"] = private_grpc.create_nat_gateway(
                name=f"{key}-nat-{net_test_run_id}",
                virtual_network_id=net["vnet_id"],
                external_ip_id=net["nat_eip_id"],
                tenant=tenant,
            )
            poll_until(
                fn=lambda nid=net["nat_id"]: (
                    private_grpc.call(service="osac.public.v1.NATGateways/Get", data={"id": nid})
                    .get("object", {})
                    .get("status", {})
                    .get("state", "")
                ),
                until=lambda s: s in ("NAT_GATEWAY_STATE_READY", "Ready"),
                retries=45,
                delay=5,
                description=f"NATGateway for {tenant}",
                resource_kind=WaitResourceKind.NAT_GATEWAY,
                resource_id=net["nat_id"],
            )
            net["nat_cr"] = poll_until(
                fn=lambda nid=net["nat_id"]: k8s_hub_client.get_nat_gateway_name(uuid=nid, checked=False),
                until=lambda name: name != "",
                retries=30,
                delay=2,
                description=f"NATGateway CR for {tenant}",
                resource_kind=WaitResourceKind.NAT_GATEWAY,
                resource_id=net["nat_id"],
            )

    def test_03_create_bmis(
        self,
        private_grpc: GRPCClient,
        k8s_hub_client: K8sClient,
        catalog_item_name: str,
        auto_eip_catalog_item_name: str,
        net_ssh_public_key: str,
        net_test_run_id: str,
        bmh_ssh_hosts: dict[str, str],
        bmi_user_data: str,
        bmi_instance_type: str,
        configured_bmi_disk_image: str,
    ) -> None:
        _require(self.state, "t2_net", "t1_net")
        t2 = self.state["t2_net"]
        t1 = self.state["t1_net"]
        specs = [
            (
                "t2_a",
                "t2a",
                t2["tenant"],
                catalog_item_name,
                t2["sub_a_id"],
                t2["sg_id"],
                False,
                t2["cidr_base"] + ".1.",
            ),
            (
                "t2_b",
                "t2b",
                t2["tenant"],
                auto_eip_catalog_item_name,
                t2["sub_b_id"],
                t2["sg_id"],
                True,
                t2["cidr_base"] + ".2.",
            ),
            (
                "t1_a",
                "t1a",
                t1["tenant"],
                auto_eip_catalog_item_name,
                t1["sub_a_id"],
                t1["sg_id"],
                True,
                t1["cidr_base"] + ".1.",
            ),
        ]
        ssh_keys_by_tenant: dict[str, str] = {}
        ssh_keys: list[dict[str, str]] = list(self.__class__.state.get("ssh_keys") or [])
        for index, tenant in enumerate(dict.fromkeys((t1["tenant"], t2["tenant"])), start=1):
            existing = next((item for item in ssh_keys if item["tenant"] == tenant), None)
            if existing is None:
                secret_name = f"cross-tenant-bmi-key-{net_test_run_id}-{index}"
                response = private_grpc.call(
                    service=f"{PRIVATE_API}.Secrets/Create",
                    data={
                        "object": {
                            "metadata": {"name": secret_name, "tenant": tenant},
                            "type": "SECRET_TYPE_SSH_PUBLIC_KEY",
                            "data": {"public_key": base64.b64encode(net_ssh_public_key.encode()).decode()},
                        }
                    },
                )
                existing = {"id": response["object"]["id"], "name": secret_name, "tenant": tenant}
                ssh_keys.append(existing)
                self.__class__.state["ssh_keys"] = ssh_keys
            ssh_keys_by_tenant[tenant] = existing["name"]
        bmis: list[dict[str, Any]] = list(self.__class__.state.get("bmis") or [])
        for key, name_prefix, tenant, catalog, subnet, sg, auto_eip, ip_prefix in specs:
            name = f"{name_prefix}-{net_test_run_id}"
            bmi_id = _create_bmi(
                private_grpc,
                name=name,
                catalog=catalog,
                subnet_id=subnet,
                security_group_id=sg,
                ssh_key=ssh_keys_by_tenant[tenant],
                tenant=tenant,
                disk_image=_bmi_disk_image(private_grpc, catalog, configured_bmi_disk_image),
                user_data=bmi_user_data,
                auto_eip=auto_eip,
                instance_type=bmi_instance_type,
            )
            assert tenant != "shared"
            rec = {
                "key": key,
                "name": name,
                "id": bmi_id,
                "tenant": tenant,
                "ip_prefix": ip_prefix,
                "auto_eip": auto_eip,
            }
            bmis.append(rec)
            self.__class__.state[key] = rec
            self.__class__.state["bmis"] = bmis
        for bmi in bmis:
            bmi["cr"] = wait_for_bmi_cr(k8s=k8s_hub_client, uuid=bmi["id"])
            wait_for_bmi_running(grpc=private_grpc, bmi_id=bmi["id"], retries=_NETRIS_BMI_RUNNING_RETRIES)
            bmi["ip"] = poll_until(
                fn=lambda b=bmi: k8s_hub_client.get_baremetal_instance_tenant_ip(name=b["cr"]),
                until=lambda ip: ip != "",
                retries=60,
                delay=10,
                description=f"tenant IP for {bmi['name']}",
                resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
                resource_id=bmi["cr"],
            )
            assert bmi["ip"].startswith(bmi["ip_prefix"]), bmi["ip"]
            ext_host = k8s_hub_client.get_baremetal_instance_external_host_id(name=bmi["cr"])
            bmi["bmh"] = ext_host.split("/", 1)[1]
            bmi["ssh_host"] = bmi_ssh.get_ssh_host(bmi["bmh"], bmh_ssh_hosts)
        by_key = {b["key"]: b for b in bmis}
        self.__class__.state.update(t2_a=by_key["t2_a"], t2_b=by_key["t2_b"], t1_a=by_key["t1_a"], bmis=bmis)

    def test_04_verify_auto_eip(self, private_grpc: GRPCClient) -> None:
        _require(self.state, "t2_b", "t1_a")
        for key in ("t2_b", "t1_a"):
            bmi = self.state[key]

            bmi_id = bmi["id"]

            def find(target: str = bmi_id) -> dict[str, Any] | None:
                attachments = private_grpc.call(service="osac.public.v1.ExternalIPAttachments/List")
                for item in attachments.get("items", []):
                    spec = item.get("spec", {})
                    bmi_ref = (spec.get("baremetalInstance") or spec.get("baremetal_instance") or {}).get("id", "")
                    if bmi_ref == target:
                        return item
                return None

            attachment = poll_until(
                fn=find,
                until=lambda a: a is not None,
                retries=60,
                delay=5,
                description=f"auto-EIP {key}",
                resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
                resource_id=bmi_id,
            )
            eip_id = (
                attachment.get("spec", {}).get("externalIp") or attachment.get("spec", {}).get("external_ip") or {}
            ).get("id", "")
            assert eip_id
            bmi["auto_attach_id"] = attachment["id"]
            bmi["auto_eip_id"] = eip_id

    @staticmethod
    def _subnet_gateway(tenant_ip: str) -> str:
        """Netris V-Net gateway is .1 on the BMI's /24 (e.g. 172.21.1.2 → 172.21.1.1)."""
        return tenant_ip.rsplit(".", 1)[0] + ".1"

    def test_05_cross_tenant_isolation(self) -> None:
        """Flow 14: tenant1 ↔ tenant2 BMI traffic must fail (separate VPCs).

        Precondition: each BMI can reach its own subnet gateway so a failed
        cross-tenant ping is isolation, not a dead tenant NIC.

        Same-tenant same-subnet (Flow 11) and same-tenant cross-subnet (Flow 12)
        are covered by test_bmaas_networking — do not re-assert them here.
        """
        _require(self.state, "t2_a", "t1_a")
        t2_a = self.state["t2_a"]
        t1_a = self.state["t1_a"]
        t2_gw = self._subnet_gateway(t2_a["ip"])
        t1_gw = self._subnet_gateway(t1_a["ip"])

        poll_until(
            fn=lambda: guest_ssh.ping(t2_a["ssh_host"], t2_gw),
            until=lambda ok: ok,
            retries=12,
            delay=5,
            description=f"tenant2 BMI reachable to own GW {t2_gw} (from {t2_a['ip']})",
            resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
            resource_id=t2_a["id"],
        )
        poll_until(
            fn=lambda: guest_ssh.ping(t1_a["ssh_host"], t1_gw),
            until=lambda ok: ok,
            retries=12,
            delay=5,
            description=f"tenant1 BMI reachable to own GW {t1_gw} (from {t1_a['ip']})",
            resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
            resource_id=t1_a["id"],
        )

        assert not guest_ssh.ping(t2_a["ssh_host"], t1_a["ip"]), (
            f"ping tenant2 ({t2_a['ip']}) → tenant1 ({t1_a['ip']}) succeeded — cross-tenant traffic must be blocked"
        )
        assert not guest_ssh.ping(t1_a["ssh_host"], t2_a["ip"]), (
            f"ping tenant1 ({t1_a['ip']}) → tenant2 ({t2_a['ip']}) succeeded — cross-tenant traffic must be blocked"
        )

    def test_06_nat_egress_and_ingress_dnat(
        self, private_grpc: GRPCClient, k8s_hub_client: K8sClient, net_test_run_id: str
    ) -> None:
        _require(self.state, "t2_a", "pool_id", "t2")
        t2_a = self.state["t2_a"]
        poll_until(
            fn=lambda: guest_ssh.curl_status(t2_a["ssh_host"], "https://quay.io"),
            until=lambda status: status == 200,
            retries=5,
            delay=15,
            description="NAT egress",
            resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
            resource_id=t2_a["id"],
        )
        eip_name = f"xt-ing-{net_test_run_id}"
        eip_id = private_grpc.create_external_ip(name=eip_name, pool=self.state["pool_id"], tenant=self.state["t2"])
        self.__class__.state["ingress_eip_id"] = eip_id
        eip_cr = wait_for_external_ip_cr(k8s=k8s_hub_client, uuid=eip_id)
        wait_for_external_ip_allocated(k8s=k8s_hub_client, name=eip_cr)
        attach_id = private_grpc.create_external_ip_attachment_bmi(
            name=f"xt-ing-att-{net_test_run_id}",
            external_ip=eip_id,
            baremetal_instance=t2_a["id"],
            tenant=self.state["t2"],
        )
        self.__class__.state["ingress_attach_id"] = attach_id
        attach_cr = wait_for_external_ip_attachment_cr(k8s=k8s_hub_client, uuid=attach_id)
        wait_for_external_ip_attachment_ready(k8s=k8s_hub_client, name=attach_cr)
        ext_addr = (
            private_grpc.get_external_ip(external_ip_id=eip_id).get("object", {}).get("status", {}).get("address", "")
        )
        assert ext_addr

        def _try_ssh() -> str:
            try:
                return guest_ssh.ssh_via_external_ip(ext_addr)
            except subprocess.CalledProcessError:
                return ""

        poll_until(
            fn=_try_ssh,
            until=lambda h: bool(h),
            retries=12,
            delay=20,
            description=f"SSH via {ext_addr}",
            resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
            resource_id=t2_a["id"],
        )
        self.__class__.state.update(
            ingress_eip_id=eip_id, ingress_eip_cr=eip_cr, ingress_attach_id=attach_id, ingress_attach_cr=attach_cr
        )

    def test_07_security_group_deny(self, private_grpc: GRPCClient) -> None:
        """ICMP deny after dropping ICMP from the SG. OSAC-4888: set OSAC_SG_DENY_WORKAROUND=1 to skip."""
        _require(self.state, "t2_net", "t2_a", "t2_b")
        t2_net = self.state["t2_net"]
        t2_a = self.state["t2_a"]
        t2_b = self.state["t2_b"]
        poll_until(
            fn=lambda: guest_ssh.ping(t2_a["ssh_host"], t2_b["ip"]),
            until=lambda ok: ok,
            retries=12,
            delay=5,
            description="ICMP allowed before SG deny",
            resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
            resource_id=t2_a["id"],
        )
        private_grpc.update_security_group_rules(
            sg_id=t2_net["sg_id"],
            ingress=[{"protocol": "PROTOCOL_TCP", "port_from": 22, "port_to": 22, "ipv4_cidr": "0.0.0.0/0"}],
            egress=_ALL_EGRESS,
        )
        try:
            poll_until(
                fn=lambda: not guest_ssh.ping(t2_a["ssh_host"], t2_b["ip"]),
                until=lambda ok: ok,
                retries=8,
                delay=5,
                description="ICMP blocked after SG deny",
                resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
                resource_id=t2_a["id"],
            )
        except TimeoutError:
            if _sg_deny_workaround():
                pytest.skip("OSAC_SG_DENY_WORKAROUND=1: OSAC-4888 deny not enforced")
            raise

    def test_08_delete_owned_resources(
        self, private_grpc: GRPCClient, k8s_hub_client: K8sClient, bmh_namespace: str
    ) -> None:
        """Delete only objects this class created (IDs in self.state).

        Networking teardown is reverse of test_02, by kind across both tenants:
        NAT → NAT EIP → SG → subnets → VNet. VNets are last. Adopted
        ExternalIPPool (pool_owned=False) is left in place. The class autouse
        finalizer runs the same path if this test is skipped by ``-x``.
        """
        _teardown_owned_resources(self.state, private_grpc, k8s_hub_client, bmh_namespace)
