from __future__ import annotations

import logging
import subprocess
from collections.abc import Iterator
from functools import partial
from typing import Any, ClassVar

import pytest

from tests.conformance.model import CreationPath, ObjectState
from tests.e2e.core.conformance import child_cleaner, track_automatic
from tests.e2e.core.failures import E2EFailure, Kind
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
    wait_for_external_ip_pool_deletion,
    wait_for_grpc_subnet_ready,
    wait_for_grpc_virtual_network_ready,
    wait_for_security_group_cr,
    wait_for_security_group_ready,
    wait_for_subnet_cr,
    wait_for_subnet_ready,
    wait_for_virtual_network_cr,
    wait_for_virtual_network_ready,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import CommandFailed, poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.networking.bmaas import bmi_ssh, guest_ssh
from tests.e2e.networking.teardown import (
    teardown_external_ip,
    teardown_external_ip_attachment,
    teardown_nat,
    teardown_sg,
    teardown_subnets,
    teardown_vnet,
    wait_owned_gone,
)
from tests.e2e.networking.vmaas import stack
from tests.e2e.networking.vmaas.stack import resolve_external_ip_pool

pytestmark = [pytest.mark.regression, pytest.mark.conformance_networking, pytest.mark.conformance_bmaas]

_NETRIS_BMI_RUNNING_RETRIES = 240
_DEFAULT_LABEL = "osac.openshift.io/default"
_LOG = logging.getLogger(__name__)

# Public API condition / state strings used by FR-8 / FR-12 assertions below.
_CONDITION_STATUS_TRUE = "CONDITION_STATUS_TRUE"
_NETWORK_READY = "BARE_METAL_INSTANCE_CONDITION_TYPE_NETWORK_READY"
_RUN_STRATEGY_ALWAYS = "BARE_METAL_INSTANCE_RUN_STRATEGY_ALWAYS"
_RUN_STRATEGY_HALTED = "BARE_METAL_INSTANCE_RUN_STRATEGY_HALTED"
_STATE_RUNNING = "BARE_METAL_INSTANCE_STATE_RUNNING"
_STATE_STOPPED = "BARE_METAL_INSTANCE_STATE_STOPPED"


def _require(state: dict[str, Any], *keys: str) -> None:
    missing = [k for k in keys if k not in state]
    if missing:
        pytest.skip(f"Prerequisite state missing: {', '.join(missing)}")


def _find_bmi_condition(response: dict[str, Any], condition_type: str) -> dict[str, Any]:
    """Return one status condition from a BareMetalInstances/Get response, or {} if absent."""
    for condition in response.get("object", {}).get("status", {}).get("conditions", []):
        if condition.get("type") == condition_type:
            return condition
    return {}


def _bmi_condition_status(grpc: GRPCClient, bmi_id: str, condition_type: str) -> str:
    """Fetch the BMI and return the status string of ``condition_type``, or "" if missing."""
    return _find_bmi_condition(grpc.get_baremetal_instance(bmi_id=bmi_id), condition_type).get("status", "")


def _wait_for_bmi_running_asserting_isolation_until_network_ready(
    *,
    grpc: GRPCClient,
    k8s: K8sClient,
    bmi_id: str,
    bmi_cr: str,
    bmi_name: str,
    bmh_namespace: str,
    retries: int = _NETRIS_BMI_RUNNING_RETRIES,
) -> None:
    """FR-8 (isolation-until-ready): wait for RUNNING while proving the tenant network is closed first.

    Distinct from ``test_10`` (post-Ready management-cluster ping). Here we sample the BMI
    while ``NETWORK_READY`` is still false and require that no tenant IP has been published
    yet — the guest must not be on the tenant fabric before handoff + IP discovery finish.
    The pre-ready sample uses one public API response for both readiness and tenant address.
    After RUNNING we also require ``NETWORK_READY`` and a BMH that has left ``provisioning``.
    """
    saw_pre_network_ready_without_tenant_ip = False

    def _sample() -> str:
        nonlocal saw_pre_network_ready_without_tenant_ip
        # Use one public API snapshot for state, readiness and the discovered tenant
        # address. Mixing the public readiness condition with a CR read can pair
        # values from different propagation points and fail a healthy deployment.
        response = grpc.get_baremetal_instance(bmi_id=bmi_id)
        status = response.get("object", {}).get("status", {})
        state = status.get("state", "")
        assert "FAILED" not in state, f"BareMetalInstance {bmi_name} ({bmi_id}) entered {state}"

        network_ready = _find_bmi_condition(response, _NETWORK_READY).get("status") == _CONDITION_STATUS_TRUE
        tenant_ip = next(
            (
                str(attachment.get("ipAddress", ""))
                for attachment in status.get("networkAttachmentStatuses", [])
                if attachment.get("primary") is True and attachment.get("ipAddress")
            ),
            "",
        )

        if not network_ready:
            assert not tenant_ip, (
                f"BMI {bmi_name} published tenant IP {tenant_ip} before public NETWORK_READY "
                f"FR-8 requires isolation from the tenant network until networking is ready"
            )
            saw_pre_network_ready_without_tenant_ip = True

        return state

    poll_until(
        fn=_sample,
        until=lambda state: state == _STATE_RUNNING,
        retries=retries,
        delay=10,
        description=(f"{bmi_name} RUNNING with FR-8 isolation-until-ready (no tenant IP while NETWORK_READY is false)"),
        resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
        resource_id=bmi_id,
    )

    assert saw_pre_network_ready_without_tenant_ip, (
        f"BMI {bmi_name} reached RUNNING without any pre-NETWORK_READY sample — "
        f"cannot prove FR-8 isolation-until-ready (poll may have started too late)"
    )

    network_ready_cond = _find_bmi_condition(grpc.get_baremetal_instance(bmi_id=bmi_id), _NETWORK_READY)
    assert network_ready_cond.get("status") == _CONDITION_STATUS_TRUE, (
        f"BMI {bmi_name} is RUNNING but NETWORK_READY is {network_ready_cond.get('status')!r} "
        f"(reason={network_ready_cond.get('reason')!r}, message={network_ready_cond.get('message')!r})"
    )

    ext_host = k8s.get_baremetal_instance_external_host_id(name=bmi_cr)
    assert "/" in ext_host, f"BMI {bmi_name} externalHostID {ext_host!r} is not namespace/name"
    bmh_name = ext_host.split("/", 1)[1]
    bmh_state = k8s.get_bmh_provisioning_state(name=bmh_name, bmh_namespace=bmh_namespace)
    assert bmh_state == "provisioned", (
        f"BMI {bmi_name} is RUNNING but BMH {bmh_name} is still in provisioning state "
        f"{bmh_state!r} — FR-8 expects the host off the provisioning workflow once ready"
    )


def _pool_external_ips(private_grpc: GRPCClient, pool_id: str) -> list[dict[str, Any]]:
    return [
        item
        for item in private_grpc.list_private_external_ips()
        if item.get("spec", {}).get("pool", {}).get("id") == pool_id
    ]


def _remaining_suite_external_ips(private_grpc: GRPCClient, external_ip_ids: set[str]) -> list[dict[str, Any]]:
    """ExternalIPs created by this suite that still exist, looked up one ID at a time.

    List returns one page, while an adopted pool can have more unrelated allocations than that
    page holds. Direct Get makes this check independent of list pagination and proves that every
    object this suite created is gone.
    """
    remaining: list[dict[str, Any]] = []
    for external_ip_id in sorted(external_ip_ids):
        try:
            item = private_grpc.get_private_external_ip(external_ip_id=external_ip_id).get("object", {})
        except CommandFailed as exc:
            output = f"{exc.stdout or ''}\n{exc.stderr or ''}".lower()
            if "not found" not in output and "notfound" not in output:
                raise
            continue
        if item:
            remaining.append(item)
    return remaining


def _is_default_external_ip(item: dict[str, Any]) -> bool:
    return (item.get("metadata", {}).get("labels") or {}).get(_DEFAULT_LABEL) == "true"


def _describe_external_ip(item: dict[str, Any]) -> str:
    metadata = item.get("metadata", {})
    return f"{metadata.get('name', '?')} ({item.get('id', '?')}, tenant {metadata.get('tenant', '?')})"


def _has_public_network_ready(grpc: GRPCClient, bmi_id: str, tenant_ip: str) -> bool:
    status = grpc.get_baremetal_instance(bmi_id=bmi_id).get("object", {}).get("status", {})
    network_ready = any(
        condition.get("type") == "BARE_METAL_INSTANCE_CONDITION_TYPE_NETWORK_READY"
        and condition.get("status") == "CONDITION_STATUS_TRUE"
        for condition in status.get("conditions", [])
    )
    discovered_primary_ip = any(
        attachment.get("primary") is True and attachment.get("ipAddress") == tenant_ip
        for attachment in status.get("networkAttachmentStatuses", [])
    )
    return network_ready and discovered_primary_ip


@pytest.fixture(scope="module", autouse=True)
def _guest_snapshot_source(k8s_hub_client: K8sClient, bmh_namespace: str) -> Iterator[None]:
    """Let a failure snapshot read the network state of the BMIs this class has recorded so far, and the hosts."""
    guest_ssh.register_guest_snapshot(
        "guests-bmaas",
        lambda: [TestBmaasNetworking.state[k] for k in ("bmi1", "bmi2", "bmi3") if k in TestBmaasNetworking.state],
    )
    guest_ssh.register_host_snapshot("guests-bmaas", k8s_hub_client.base_args(), bmh_namespace)
    yield
    guest_ssh.unregister_guest_snapshot("guests-bmaas")


class TestBmaasNetworking:
    state: ClassVar[dict[str, Any]] = {}

    @pytest.fixture(scope="class", autouse=True)
    def _cleanup_partial_conformance_run(self, request: pytest.FixtureRequest) -> Iterator[None]:
        cleaner = child_cleaner()
        if cleaner is not None:
            self.state.clear()
            grpc = request.getfixturevalue("grpc")
            k8s = request.getfixturevalue("k8s_hub_client")
            bmh_namespace = request.getfixturevalue("bmh_namespace")
        yield
        if cleaner is None:
            return

        # Earlier tests may have failed before reaching the ordered teardown.
        # Retry only IDs from this suite's state that it has not confirmed gone.
        live = {
            record.api_id
            for record in cleaner.records()
            if record.creation_path is CreationPath.E2E and record.state in (ObjectState.CREATED, ObjectState.FAILED)
        }
        state = self.state
        errors: list[str] = []
        steps = [
            (
                "ingress_attach_id",
                lambda: teardown_external_ip_attachment(grpc, k8s, state["ingress_attach_id"], "ingress"),
            ),
            ("ingress_eip_id", lambda: teardown_external_ip(grpc, k8s, state["ingress_eip_id"], "ingress")),
        ]
        for key, delete in steps:
            if state.get(key) in live:
                stack.run_stage([(key, delete)], errors)
        stack.run_stage(
            [
                (bmi["id"], partial(self._delete_bmi, grpc, k8s, bmh_namespace, bmi))
                for bmi in state.get("created_bmis", [])
                if bmi["id"] in live
            ],
            errors,
        )
        if live.intersection(state.get(key) for key in ("auto_attach_id", "auto_eip_id")):
            stack.run_stage(
                [("automatic ExternalIP", partial(self._confirm_auto_eip_garbage_collected, grpc, k8s))], errors
            )
        for label, keys, delete in (
            ("NATGateway", ("nat_id",), partial(teardown_nat, grpc, k8s, state)),
            ("NAT ExternalIP", ("nat_eip_id",), lambda: teardown_external_ip(grpc, k8s, state["nat_eip_id"], "NAT")),
            ("SecurityGroup", ("sg_id",), partial(teardown_sg, grpc, k8s, state)),
            (
                "Subnets",
                ("subnet_a_id", "subnet_b_id"),
                partial(
                    teardown_subnets,
                    grpc,
                    k8s,
                    {"sub_a_id": state.get("subnet_a_id"), "sub_b_id": state.get("subnet_b_id")},
                ),
            ),
            ("VirtualNetwork", ("vnet_id",), partial(teardown_vnet, grpc, k8s, state)),
        ):
            if live.intersection(state.get(key) for key in keys):
                stack.run_stage([(label, delete)], errors)
        if errors:
            raise RuntimeError("BMaaS networking cleanup failed: " + "; ".join(errors))

    # ── Phase 0: External IP Pool ─────────────────────────────────────

    def test_00_resolve_external_ip_pool(
        self,
        private_grpc: GRPCClient,
        k8s_hub_client: K8sClient,
        external_ip_pool_name: str,
        external_ip_pool_cidr: str,
    ) -> None:
        # The lab setup creates the routed pool before the tenants, because
        # their default-nat needs it. Normal E2E adopts it and creates it only
        # when missing; conformance validates the existing installation and
        # never creates shared pool capacity.
        pool = resolve_external_ip_pool(
            private_grpc=private_grpc,
            k8s_hub_client=k8s_hub_client,
            name=external_ip_pool_name,
            cidr=external_ip_pool_cidr,
            require_existing=stack.is_conformance_target(),
        )
        self.__class__.state.update(pool_id=pool["id"], pool_cr=pool["cr"], pool_owned=pool["owned"])
        print(f"ExternalIPPool {pool['id']} (created by this suite: {pool['owned']})")

    # ── Phase 1: Build the Network ──────────────────────────────────────

    def test_01_create_virtual_network(self, grpc: GRPCClient, k8s_hub_client: K8sClient, net_test_run_id: str) -> None:
        name = f"net-{net_test_run_id}"
        vnet_id = grpc.create_virtual_network(name=name, ipv4_cidr="172.20.0.0/16")
        if child_cleaner() is not None:
            self.state.update(vnet_id=vnet_id, vnet_name=name)
        self.__class__.state["vnet_id"] = vnet_id
        vnet_cr = wait_for_virtual_network_cr(k8s=k8s_hub_client, uuid=vnet_id)
        wait_for_virtual_network_ready(k8s=k8s_hub_client, name=vnet_cr)
        wait_for_grpc_virtual_network_ready(grpc=grpc, vn_id=vnet_id)

        self.__class__.state["vnet_cr"] = vnet_cr
        self.__class__.state["vnet_name"] = name

    def test_02_create_subnets(self, grpc: GRPCClient, k8s_hub_client: K8sClient, net_test_run_id: str) -> None:
        # vnet_cr is stored only after the network is ready.
        _require(self.state, "vnet_id", "vnet_cr")

        subnet_a_name = f"sub-a-{net_test_run_id}"
        subnet_a_id = grpc.create_subnet(
            name=subnet_a_name, virtual_network=self.state["vnet_id"], ipv4_cidr="172.20.1.0/24"
        )
        if child_cleaner() is not None:
            self.state["subnet_a_id"] = subnet_a_id
        subnet_a_cr = wait_for_subnet_cr(k8s=k8s_hub_client, uuid=subnet_a_id)
        wait_for_subnet_ready(k8s=k8s_hub_client, name=subnet_a_cr)
        wait_for_grpc_subnet_ready(grpc=grpc, subnet_id=subnet_a_id)

        subnet_b_name = f"sub-b-{net_test_run_id}"
        subnet_b_id = grpc.create_subnet(
            name=subnet_b_name, virtual_network=self.state["vnet_id"], ipv4_cidr="172.20.2.0/24"
        )
        if child_cleaner() is not None:
            self.state["subnet_b_id"] = subnet_b_id
        subnet_b_cr = wait_for_subnet_cr(k8s=k8s_hub_client, uuid=subnet_b_id)
        wait_for_subnet_ready(k8s=k8s_hub_client, name=subnet_b_cr)
        wait_for_grpc_subnet_ready(grpc=grpc, subnet_id=subnet_b_id)

        self.__class__.state.update(
            subnet_a_id=subnet_a_id, subnet_a_cr=subnet_a_cr, subnet_b_id=subnet_b_id, subnet_b_cr=subnet_b_cr
        )

    def test_03_create_security_group(self, grpc: GRPCClient, k8s_hub_client: K8sClient, net_test_run_id: str) -> None:
        # vnet_cr is stored only after the network is ready.
        _require(self.state, "vnet_id", "vnet_cr")

        sg_name = f"sg-{net_test_run_id}"
        sg_id = grpc.create_security_group_with_rules(
            name=sg_name,
            virtual_network=self.state["vnet_id"],
            ingress=[{"protocol": "PROTOCOL_ALL", "ipv4_cidr": "0.0.0.0/0"}],
            egress=[{"protocol": "PROTOCOL_ALL", "ipv4_cidr": "0.0.0.0/0"}],
        )
        if child_cleaner() is not None:
            self.state["sg_id"] = sg_id
        sg_cr = wait_for_security_group_cr(k8s=k8s_hub_client, uuid=sg_id)
        wait_for_security_group_ready(k8s=k8s_hub_client, name=sg_cr)

        self.__class__.state.update(sg_id=sg_id, sg_cr=sg_cr, sg_name=sg_name)

    def test_04_create_nat_gateway(self, grpc: GRPCClient, k8s_hub_client: K8sClient, net_test_run_id: str) -> None:
        _require(self.state, "vnet_name", "pool_id")

        nat_eip_name = f"nat-eip-{net_test_run_id}"
        nat_eip_id = grpc.create_external_ip(name=nat_eip_name, pool=self.state["pool_id"])
        self.__class__.state.update(nat_eip_id=nat_eip_id, nat_eip_name=nat_eip_name)
        nat_eip_cr = wait_for_external_ip_cr(k8s=k8s_hub_client, uuid=nat_eip_id)
        wait_for_external_ip_allocated(k8s=k8s_hub_client, name=nat_eip_cr)
        # The server accepts the NATGateway only once the API, not only the CR, says ALLOCATED.
        stack.wait_for_grpc_external_ip_allocated(grpc, nat_eip_id)

        nat_name = f"nat-{net_test_run_id}"
        nat_id = grpc.create_nat_gateway(
            name=nat_name, virtual_network_id=self.state["vnet_id"], external_ip_id=nat_eip_id
        )
        self.__class__.state.update(nat_id=nat_id, nat_name=nat_name)
        poll_until(
            fn=lambda: (
                grpc.call(service="osac.public.v1.NATGateways/Get", data={"id": nat_id})
                .get("object", {})
                .get("status", {})
                .get("state", "")
            ),
            until=lambda s: s in ("NAT_GATEWAY_STATE_READY", "Ready"),
            retries=30,
            delay=5,
            description=f"NATGateway {nat_name} to become Ready",
            resource_kind=WaitResourceKind.NAT_GATEWAY,
            resource_id=nat_id,
        )
        nat_cr_name = poll_until(
            fn=lambda: k8s_hub_client.get_nat_gateway_name(uuid=nat_id, checked=False),
            until=lambda name: name != "",
            retries=30,
            delay=5,
            description=f"NATGateway CR for {nat_name}",
            resource_kind=WaitResourceKind.NAT_GATEWAY,
            resource_id=nat_id,
        )
        assert k8s_hub_client.get_jsonpath(
            resource="natgateway", name=nat_cr_name, jsonpath="{.status.stateTransitionTime}"
        )

        self.__class__.state.update(
            nat_eip_id=nat_eip_id, nat_eip_cr=nat_eip_cr, nat_eip_name=nat_eip_name, nat_id=nat_id, nat_name=nat_name
        )

    def test_04b_invalid_interface_rejected(
        self,
        cli: OsacCLI,
        grpc: GRPCClient,
        k8s_hub_client: K8sClient,
        bmh_namespace: str,
        catalog_item_name: str,
        bmi_instance_type: str,
        bmi_network_interface: str,
        bmi_disk_image: str,
        net_ssh_key_secret: str,
        net_test_run_id: str,
    ) -> None:
        """AC-3: an unknown BMI network interface is rejected without creating a BMI."""
        _require(self.state, "subnet_a_id", "sg_id")

        # Keep the value DNS-label valid so the test exercises the real
        # instance-type lookup, not a generic label-validation error.
        invalid_interface = f"{bmi_network_interface}-does-not-exist"
        name = f"bmi-invalid-interface-{net_test_run_id}"
        leftovers: list[str] = []
        try:
            with pytest.raises(subprocess.CalledProcessError) as exc_info:
                cli.create_baremetal_instance(
                    name=name,
                    catalog_item=catalog_item_name,
                    instance_type=bmi_instance_type,
                    ssh_key=net_ssh_key_secret,
                    disk_image=bmi_disk_image,
                    network_attachments=[
                        f"subnet={self.state['subnet_a_id']},"
                        f"interface={invalid_interface},primary,security-groups={self.state['sg_id']}"
                    ],
                )
        finally:
            # Defensive cleanup: if a regression lets the invalid create succeed,
            # remove it before test_05 needs all three BMHs.
            leftovers = grpc.list_baremetal_instance_ids(filter_expr=f'this.metadata.name == "{name}"')
            for leftover_id in leftovers:
                cr_name = k8s_hub_client.get_baremetal_instance_name(uuid=leftover_id, checked=False)
                self._delete_bmi(
                    grpc,
                    k8s_hub_client,
                    bmh_namespace,
                    {"name": name, "id": leftover_id, "cr": cr_name or f"bmi-{leftover_id}"},
                )
            assert not leftovers, f"Rejected create left BareMetalInstance(s): {leftovers}"

        combined = (exc_info.value.stderr or "") + (exc_info.value.stdout or "")
        assert "InvalidArgument" in combined, f"Expected InvalidArgument, got: {combined.strip()}"
        assert invalid_interface in combined, f"Expected the invalid interface in the error, got: {combined.strip()}"
        assert "not found in instance type" in combined, (
            f"Expected a user-visible instance-type lookup error, got: {combined.strip()}"
        )

        # OSAC-9404 / Task E evidence: Netris does not expose an enforceable
        # fabric SecurityGroup binding-failure journey. Its create_security_group
        # and apply_network_attachment tasks are documented no-ops; Kubernetes
        # manager owns SecurityGroup enforcement. Do not create a false negative
        # test for that path on this manager.

    # ── Phase 2: Provision Servers ──────────────────────────────────────

    def test_05_create_three_bmis(
        self,
        cli: OsacCLI,
        grpc: GRPCClient,
        k8s_hub_client: K8sClient,
        catalog_item_name: str,
        auto_eip_catalog_item_name: str,
        bmi_instance_type: str,
        bmi_network_interface: str,
        bmi_disk_image: str,
        net_ssh_key_secret: str,
        bmh_namespace: str,
        net_test_run_id: str,
        bmh_ssh_hosts: dict[str, str],
    ) -> None:
        _require(self.state, "subnet_a_id", "subnet_b_id", "sg_id")

        subnet_a = self.state["subnet_a_id"]
        subnet_b = self.state["subnet_b_id"]
        sg = self.state["sg_id"]

        bmis: list[dict[str, str]] = []
        for i, (name_suffix, subnet_id) in enumerate([("bmi1", subnet_a), ("bmi2", subnet_a), ("bmi3", subnet_b)]):
            bmi_name = f"{name_suffix}-{net_test_run_id}"
            is_auto_eip = i == 2
            catalog = auto_eip_catalog_item_name if is_auto_eip else catalog_item_name
            bmi_id, _ = cli.create_baremetal_instance(
                name=bmi_name,
                catalog_item=catalog,
                instance_type=bmi_instance_type,
                ssh_key=net_ssh_key_secret,
                disk_image=bmi_disk_image,
                network_attachments=[
                    f"subnet={subnet_id},interface={bmi_network_interface},primary,security-groups={sg}"
                ],
                external_ip_attachment=is_auto_eip,
            )
            print("Created BMI")
            bmi = {"name": bmi_name, "id": bmi_id, "cr": f"bmi-{bmi_id}", "subnet": "a" if i < 2 else "b"}
            if is_auto_eip:
                bmi["auto_external_ip"] = "true"
            self.__class__.state.setdefault("created_bmis", []).append(bmi)
            bmis.append(bmi)

        for bmi in bmis:
            bmi["cr"] = wait_for_bmi_cr(k8s=k8s_hub_client, uuid=bmi["id"])
            print("BMI custom resource found")

        # BMI1 carries FR-8 isolation-until-ready (OSAC-9402 / Subtask C). BMI2/BMI3 keep the
        # plain RUNNING wait so this suite does not triple the mid-provision sampling cost.
        _wait_for_bmi_running_asserting_isolation_until_network_ready(
            grpc=grpc,
            k8s=k8s_hub_client,
            bmi_id=bmis[0]["id"],
            bmi_cr=bmis[0]["cr"],
            bmi_name=bmis[0]["name"],
            bmh_namespace=bmh_namespace,
            retries=_NETRIS_BMI_RUNNING_RETRIES,
        )
        print("BMI1 is RUNNING (FR-8 isolation-until-ready checked)")
        for bmi in bmis[1:]:
            wait_for_bmi_running(grpc=grpc, bmi_id=bmi["id"], retries=_NETRIS_BMI_RUNNING_RETRIES)
            print("BMI is RUNNING")

        for bmi in bmis:
            bmi["ip"] = poll_until(
                fn=lambda b=bmi: k8s_hub_client.get_baremetal_instance_tenant_ip(name=b["cr"]),
                until=lambda ip: ip != "",
                retries=60,
                delay=10,
                description=f"BMI {bmi['name']} tenant IP assignment",
                resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
                resource_id=bmi["cr"],
            )
            poll_until(
                fn=lambda b=bmi: _has_public_network_ready(grpc=grpc, bmi_id=b["id"], tenant_ip=b["ip"]),
                until=lambda ready: ready,
                retries=60,
                delay=5,
                description=f"{bmi['name']} public NETWORK_READY and DHCP address feedback",
                resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
                resource_id=bmi["id"],
            )

            ext_host = k8s_hub_client.get_baremetal_instance_external_host_id(name=bmi["cr"])
            bmi["bmh"] = ext_host.split("/", 1)[1]
            bmi["ssh_host"] = bmi_ssh.get_ssh_host(bmi["bmh"], bmh_ssh_hosts)
            print("BMI tenant IP and SSH host resolved")

        for bmi in bmis:
            if bmi["subnet"] == "a":
                assert bmi["ip"].startswith("172.20.1."), f"BMI {bmi['name']} IP {bmi['ip']} not in subnet A"
            else:
                assert bmi["ip"].startswith("172.20.2."), f"BMI {bmi['name']} IP {bmi['ip']} not in subnet B"

        # RUNNING comes about a minute after the host is powered back on, before sshd listens.
        bmi_ssh.wait_for_ssh_ready(bmis)
        for bmi in bmis:
            spec = grpc.get_baremetal_instance(bmi_id=bmi["id"]).get("object", {}).get("spec", {})
            instance_type = spec.get("instance_type", spec.get("instanceType", {}))
            assert instance_type.get("name") == bmi_instance_type, (
                f"BareMetalInstance {bmi['name']} has instance_type {instance_type.get('name')!r}, "
                f"expected {bmi_instance_type!r}"
            )
        self.__class__.state.update(bmi1=bmis[0], bmi2=bmis[1], bmi3=bmis[2])

    def test_05b_verify_auto_eip_on_bmi3(
        self, grpc: GRPCClient, private_grpc: GRPCClient, k8s_hub_client: K8sClient
    ) -> None:
        _require(self.state, "bmi3")
        bmi3 = self.state["bmi3"]

        def host_projection() -> str:
            status = (
                private_grpc.call(service=f"{PRIVATE_API}.BareMetalInstances/Get", data={"id": bmi3["id"]})
                .get("object", {})
                .get("status", {})
            )
            return str(status.get("external_host_name", status.get("externalHostName", "")))

        projected_host = poll_until(
            fn=host_projection,
            until=lambda value: value == bmi3["bmh"],
            retries=30,
            delay=5,
            description=f"Fulfillment host-name projection for BMI3 {bmi3['id']}",
            resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
            resource_id=bmi3["id"],
        )
        assert projected_host == bmi3["bmh"], (
            f"Fulfillment projected host name {projected_host!r}, expected {bmi3['bmh']!r}"
        )

        def find_auto_attachment() -> dict[str, Any] | None:
            attachments = grpc.call(service="osac.public.v1.ExternalIPAttachments/List")
            for item in attachments.get("items", []):
                bmi_ref = item.get("spec", {}).get("baremetalInstance", {}).get("id", "")
                if bmi_ref == bmi3["id"]:
                    return item
            return None

        attachment = poll_until(
            fn=find_auto_attachment,
            until=lambda a: a is not None,
            retries=60,
            delay=5,
            description="auto-created ExternalIPAttachment for BMI3",
            resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
            resource_id=bmi3["id"],
        )

        auto_attach_id = attachment["id"]
        assert track_automatic("ExternalIPAttachment", attachment, workload_id=bmi3["id"]), (
            "expected an ExternalIPAttachment owned by the workload controller"
        )
        if child_cleaner() is not None:
            self.state["auto_attach_id"] = auto_attach_id
            eip_id = attachment.get("spec", {}).get("externalIp", {}).get("id", "")
            assert eip_id, "Auto-created attachment has no ExternalIP reference"
            eip = private_grpc.get_private_external_ip(external_ip_id=eip_id)["object"]
            assert track_automatic("ExternalIP", eip, workload_id=bmi3["id"]), (
                "expected an ExternalIP owned by the workload controller"
            )
            self.state["auto_eip_id"] = eip_id
        auto_attach_cr = wait_for_external_ip_attachment_cr(k8s=k8s_hub_client, uuid=auto_attach_id)
        wait_for_external_ip_attachment_ready(k8s=k8s_hub_client, name=auto_attach_cr)
        auto_eip_ref = attachment.get("spec", {}).get("externalIp", {}).get("id", "")
        assert auto_eip_ref, "Auto-created attachment has no ExternalIP reference"

        eip_data = grpc.get_external_ip(external_ip_id=auto_eip_ref)
        auto_ext_addr = eip_data.get("object", {}).get("status", {}).get("address", "")
        assert auto_ext_addr, "Auto-created ExternalIP has no allocated address"
        _private_eip = poll_until(
            fn=lambda: private_grpc.get_private_external_ip(external_ip_id=auto_eip_ref)["object"],
            until=lambda item: (
                item["status"].get("attribution", {}).get("baremetalInstance", {}).get("id") == bmi3["id"]
                and bool(item["status"].get("attachmentTransitionTime"))
            ),
            retries=30,
            delay=5,
            description="auto-created ExternalIP attribution settlement for BMI3",
            resource_kind=WaitResourceKind.EXTERNAL_IP,
            resource_id=auto_eip_ref,
        )

        self.__class__.state.update(
            auto_attach_id=auto_attach_id, auto_eip_id=auto_eip_ref, auto_ext_addr=auto_ext_addr
        )
        print("BMI3 auto EIP and attachment resolved")

    # ── Phase 3: Connectivity Tests ─────────────────────────────────────

    def test_06_l2_arping_same_subnet(self) -> None:
        _require(self.state, "bmi1", "bmi2")
        bmi1 = self.state["bmi1"]
        bmi2 = self.state["bmi2"]

        poll_until(
            fn=lambda: bmi_ssh.arping(bmi1["ssh_host"], bmi2["ip"]),
            until=lambda ok: ok,
            retries=5,
            delay=10,
            description=f"L2 arping BMI1 ({bmi1['ip']}) → BMI2 ({bmi2['ip']})",
            resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
            resource_id=bmi1["id"],
        )

    def test_07_l3_ping_same_subnet(self) -> None:
        _require(self.state, "bmi1", "bmi2")
        bmi1 = self.state["bmi1"]
        bmi2 = self.state["bmi2"]

        poll_until(
            fn=lambda: bmi_ssh.ping(bmi1["ssh_host"], bmi2["ip"]),
            until=lambda ok: ok,
            retries=5,
            delay=10,
            description=f"L3 ping BMI1 ({bmi1['ip']}) → BMI2 ({bmi2['ip']})",
            resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
            resource_id=bmi1["id"],
        )

    def test_08_l3_ping_cross_subnet(self) -> None:
        _require(self.state, "bmi1", "bmi3")
        bmi1 = self.state["bmi1"]
        bmi3 = self.state["bmi3"]

        poll_until(
            fn=lambda: bmi_ssh.ping(bmi1["ssh_host"], bmi3["ip"]),
            until=lambda ok: ok,
            retries=5,
            delay=10,
            description=f"L3 ping BMI1 ({bmi1['ip']}) → BMI3 ({bmi3['ip']}) cross-subnet",
            resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
            resource_id=bmi1["id"],
        )

    def test_09_l2_arping_cross_subnet_fails(self) -> None:
        _require(self.state, "bmi1", "bmi3")
        bmi1 = self.state["bmi1"]
        bmi3 = self.state["bmi3"]

        # The probe helper requires a completion marker from the same SSH command.
        assert not bmi_ssh.arping(bmi1["ssh_host"], bmi3["ip"]), (
            f"arping from BMI1 ({bmi1['ip']}, subnet A) to BMI3 ({bmi3['ip']}, subnet B) "
            f"succeeded unexpectedly — different subnets should be different broadcast domains"
        )

    def test_10_tenant_isolation(self, mgmt_cluster_ip: str) -> None:
        _require(self.state, "bmi1")
        bmi1 = self.state["bmi1"]

        # The probe helper requires a completion marker from the same SSH command.
        assert not bmi_ssh.ping(bmi1["ssh_host"], mgmt_cluster_ip), (
            f"ping from BMI1 ({bmi1['ip']}) to management cluster ({mgmt_cluster_ip}) "
            f"succeeded unexpectedly — tenant isolation should prevent cross-VNet traffic"
        )

    def test_11_nat_gateway_egress(self) -> None:
        _require(self.state, "bmi1")
        bmi1 = self.state["bmi1"]

        poll_until(
            fn=lambda: bmi_ssh.curl_status(bmi1["ssh_host"], "https://quay.io"),
            until=lambda status: status == 200,
            retries=5,
            delay=15,
            description=f"NAT gateway egress curl quay.io (ssh_host={bmi1['ssh_host']}, tenant_ip={bmi1['ip']})",
            resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
            resource_id=bmi1["id"],
        )

    def test_12_external_ip_ingress(
        self, grpc: GRPCClient, private_grpc: GRPCClient, k8s_hub_client: K8sClient, net_test_run_id: str
    ) -> None:
        _require(self.state, "bmi1", "pool_id")
        bmi1 = self.state["bmi1"]

        eip_name = f"ingress-eip-{net_test_run_id}"
        eip_id = grpc.create_external_ip(name=eip_name, pool=self.state["pool_id"])
        self.__class__.state.update(ingress_eip_id=eip_id, ingress_eip_name=eip_name)
        eip_cr = wait_for_external_ip_cr(k8s=k8s_hub_client, uuid=eip_id)
        wait_for_external_ip_allocated(k8s=k8s_hub_client, name=eip_cr)
        # The server accepts the attachment only once the API, not only the CR, says ALLOCATED.
        stack.wait_for_grpc_external_ip_allocated(grpc, eip_id)

        attach_name = f"ingress-attach-{net_test_run_id}"
        attach_id = grpc.create_external_ip_attachment_bmi(
            name=attach_name, external_ip=eip_id, baremetal_instance=bmi1["id"]
        )
        self.__class__.state.update(ingress_attach_id=attach_id, ingress_attach_name=attach_name)
        attach_cr = wait_for_external_ip_attachment_cr(k8s=k8s_hub_client, uuid=attach_id)
        wait_for_external_ip_attachment_ready(k8s=k8s_hub_client, name=attach_cr)
        poll_until(
            fn=lambda: private_grpc.get_private_external_ip(external_ip_id=eip_id)["object"],
            until=lambda item: (
                item["status"].get("attribution", {}).get("baremetalInstance", {}).get("id") == bmi1["id"]
                and bool(item["status"].get("attachmentTransitionTime"))
            ),
            retries=30,
            delay=5,
            description="ingress ExternalIP attribution settlement",
            resource_kind=WaitResourceKind.EXTERNAL_IP,
            resource_id=eip_id,
        )

        eip_data = grpc.get_external_ip(external_ip_id=eip_id)
        ext_addr = eip_data.get("object", {}).get("status", {}).get("address", "")
        assert ext_addr, "ExternalIP has no allocated address"

        def _try_ssh_eip() -> str:
            try:
                return bmi_ssh.ssh_via_external_ip(ext_addr, timeout=10)
            except (subprocess.CalledProcessError, subprocess.TimeoutExpired):
                # bmi_ssh logs the command, exit status and output of every attempt.
                return ""

        poll_until(
            fn=_try_ssh_eip,
            until=lambda h: bool(h),
            retries=12,
            delay=20,
            description=f"SSH via external IP {ext_addr}",
            resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
            resource_id=bmi1["id"],
        )

        self.__class__.state.update(
            ingress_eip_id=eip_id,
            ingress_eip_cr=eip_cr,
            ingress_attach_id=attach_id,
            ingress_attach_cr=attach_cr,
            ingress_ext_addr=ext_addr,
        )

    def test_12b_halted_blocks_external_ip_ingress(
        self, grpc: GRPCClient, k8s_hub_client: K8sClient, bmh_namespace: str
    ) -> None:
        """FR-12 stopped+EIP: after Halt, SSH to the attached external IP must fail with a visible reason.

        Runs immediately after ``test_12`` (while the ingress EIP is still attached) and restores
        Always + powered-on so ``test_13`` teardown and later connectivity assumptions stay valid.
        """
        _require(self.state, "bmi1", "ingress_ext_addr")
        bmi1 = self.state["bmi1"]
        ext_addr = self.state["ingress_ext_addr"]
        bmh_name = bmi1["bmh"]

        # --- power off via Halted run strategy ---
        grpc.update_baremetal_instance_run_strategy(bmi_id=bmi1["id"], run_strategy=_RUN_STRATEGY_HALTED)
        poll_until(
            fn=lambda: k8s_hub_client.get_bmh_powered_on(name=bmh_name, bmh_namespace=bmh_namespace),
            until=lambda powered: powered == "false",
            retries=60,
            delay=5,
            description=f"BMI1 BMH {bmh_name} powered off after Halted (FR-12 stopped+EIP)",
            resource_kind=WaitResourceKind.BARE_METAL_HOST,
            resource_id=bmh_name,
        )
        poll_until(
            fn=lambda: grpc.get_baremetal_instance_state(bmi_id=bmi1["id"]),
            until=lambda state: state == _STATE_STOPPED,
            retries=60,
            delay=5,
            description=f"BMI1 {bmi1['id']} STOPPED after Halted",
            resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
            resource_id=bmi1["id"],
        )

        # --- ingress must fail while stopped; a successful probe is a classified regression ---
        try:
            bmi_ssh.ssh_via_external_ip(ext_addr, timeout=10)
        except (subprocess.CalledProcessError, subprocess.TimeoutExpired) as caught:
            reason = type(caught).__name__
            detail = getattr(caught, "stderr", None) or getattr(caught, "output", None) or str(caught)
            print(f"FR-12: SSH via external IP {ext_addr} failed as expected while BMI1 Halted ({reason}: {detail!s})")
        else:
            raise E2EFailure(
                Kind.ASSERTION,
                f"SSH via external IP {ext_addr} succeeded while BMI1 {bmi1['id']} is Halted/STOPPED; "
                f"FR-12 requires blocked ingress",
                ids={"bmi_id": bmi1["id"], "external_ip": ext_addr},
            )

        # --- restore Always so the ordered suite can continue ---
        grpc.update_baremetal_instance_run_strategy(bmi_id=bmi1["id"], run_strategy=_RUN_STRATEGY_ALWAYS)
        poll_until(
            fn=lambda: k8s_hub_client.get_bmh_powered_on(name=bmh_name, bmh_namespace=bmh_namespace),
            until=lambda powered: powered == "true",
            retries=60,
            delay=5,
            description=f"BMI1 BMH {bmh_name} powered on after Always restore",
            resource_kind=WaitResourceKind.BARE_METAL_HOST,
            resource_id=bmh_name,
        )
        poll_until(
            fn=lambda: grpc.get_baremetal_instance_state(bmi_id=bmi1["id"]),
            until=lambda state: state == _STATE_RUNNING,
            retries=60,
            delay=5,
            description=f"BMI1 {bmi1['id']} RUNNING after Always restore",
            resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
            resource_id=bmi1["id"],
        )
        # sshd can lag power-on; re-arm guest SSH before teardown deletes the EIP.
        bmi_ssh.wait_for_ssh_ready([bmi1])

    # ── Phase 4: Teardown ───────────────────────────────────────────────

    def test_13_delete_external_ip_attachment(self, grpc: GRPCClient, k8s_hub_client: K8sClient) -> None:
        if "ingress_attach_id" in self.state:
            teardown_external_ip_attachment(grpc, k8s_hub_client, self.state["ingress_attach_id"], "ingress")
        if "ingress_eip_id" not in self.state:
            pytest.skip("No ExternalIP or ExternalIPAttachment to delete")

        teardown_external_ip(grpc, k8s_hub_client, self.state["ingress_eip_id"], "ingress")

    def test_14_delete_bmis(
        self, cli: OsacCLI, grpc: GRPCClient, k8s_hub_client: K8sClient, bmh_namespace: str
    ) -> None:
        self._delete_bmis(cli, grpc, k8s_hub_client, bmh_namespace, self.state.get("created_bmis", []))

    def _delete_bmis(
        self, cli: OsacCLI, grpc: GRPCClient, k8s_hub_client: K8sClient, bmh_namespace: str, bmis: list[dict[str, str]]
    ) -> None:
        if child_cleaner() is not None:
            for bmi in bmis:
                self._delete_bmi(grpc, k8s_hub_client, bmh_namespace, bmi)
            return

        for bmi in bmis:
            if bmi.get("deleted"):
                continue
            cr_name = bmi.get("cr", f"bmi-{bmi['id']}")
            bmh_name = bmi.get("bmh")
            if not bmh_name:
                try:
                    external_host_id = k8s_hub_client.get_baremetal_instance_external_host_id(name=cr_name)
                except CommandFailed:
                    external_host_id = ""
                if "/" in external_host_id:
                    bmh_name = external_host_id.split("/", 1)[1]
            if bmh_name:
                bmi["bmh"] = bmh_name
            print("Deleting BMI...")
            cli.delete_baremetal_instance(uuid=bmi["id"])
            bmi["deleted"] = "true"

        for bmi in bmis:
            cr_name = bmi.get("cr", f"bmi-{bmi['id']}")
            wait_for_bmi_deletion(k8s=k8s_hub_client, name=cr_name)
            wait_for_bmi_grpc_removal(grpc=grpc, uuid=bmi["id"])
            bmh_name = bmi.get("bmh")
            if not bmh_name:
                try:
                    external_host_id = k8s_hub_client.get_baremetal_instance_external_host_id(name=cr_name)
                except CommandFailed:
                    external_host_id = ""
                if "/" in external_host_id:
                    bmh_name = external_host_id.split("/", 1)[1]
            if bmh_name:
                wait_for_bmh_available(k8s=k8s_hub_client, name=bmh_name, bmh_namespace=bmh_namespace)
                print("BMI deprovisioned, BMH available")
            else:
                print("BMI deprovisioned before a BMH was assigned")

    @staticmethod
    def _delete_bmi(grpc: GRPCClient, k8s: K8sClient, bmh_namespace: str, bmi: dict[str, str]) -> None:
        if bmi.get("deleted"):
            return
        identity = bmi["id"]
        cr_name = bmi["cr"]
        if not bmi.get("bmh"):
            cr = k8s.get_json_optional(resource="baremetalinstances.osac.openshift.io", name=cr_name)
            host_ref = (cr or {}).get("spec", {}).get("externalHostID", "")
            if "/" in host_ref:
                bmi["bmh"] = host_ref.split("/", 1)[1]

        def dependents_gone() -> bool:
            gone = k8s.is_absent_by_label(
                resource="baremetalinstance", label=f"osac.openshift.io/baremetalinstance-uuid={identity}"
            ) and (not bmi.get("auto_external_ip") or grpc.automatic_external_ips_absent(identity))
            return gone and (
                not bmi.get("bmh")
                or k8s.get_bmh_provisioning_state(name=bmi["bmh"], bmh_namespace=bmh_namespace)
                in ("available", "ready")
            )

        wait_owned_gone(
            grpc=grpc,
            description=f"BareMetalInstance {identity} gone",
            api_gone=lambda: grpc.resource_absent("BareMetalInstance", identity),
            cr_gone=dependents_gone,
            delete=lambda: grpc.delete_baremetal_instance(bmi_id=identity),
            resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
            resource_id=identity,
            retries=270,
            delay=10,
        )
        bmi["deleted"] = "true"

    def test_14b_verify_auto_eip_garbage_collected(self, grpc: GRPCClient, k8s_hub_client: K8sClient) -> None:
        if "auto_attach_id" not in self.state:
            pytest.skip("No auto EIP to verify")
        if child_cleaner() is not None:
            self._confirm_auto_eip_garbage_collected(grpc, k8s_hub_client)
            return

        poll_until(
            fn=lambda: self.state["auto_attach_id"] not in grpc.list_external_ip_attachment_ids(),
            until=lambda gone: gone is True,
            retries=30,
            delay=5,
            description="auto-created ExternalIPAttachment garbage collection",
            resource_kind=WaitResourceKind.EXTERNAL_IP_ATTACHMENT,
            resource_id=self.state["auto_attach_id"],
        )

        poll_until(
            fn=lambda: self.state["auto_eip_id"] not in grpc.list_external_ip_ids(),
            until=lambda gone: gone is True,
            retries=30,
            delay=5,
            description="auto-created ExternalIP garbage collection",
            resource_kind=WaitResourceKind.EXTERNAL_IP,
            resource_id=self.state["auto_eip_id"],
        )
        print("Auto EIP and attachment garbage collected after BMI3 deletion")

    def _confirm_auto_eip_garbage_collected(self, grpc: GRPCClient, k8s: K8sClient) -> None:
        for key, kind in (
            ("auto_attach_id", WaitResourceKind.EXTERNAL_IP_ATTACHMENT),
            ("auto_eip_id", WaitResourceKind.EXTERNAL_IP),
        ):
            if not (identity := self.state.get(key)):
                continue
            resource = kind.lower()
            wait_owned_gone(
                grpc=grpc,
                description=f"automatic {kind} {identity} garbage collection",
                api_gone=partial(grpc.resource_absent, kind, identity),
                cr_gone=partial(
                    k8s.is_absent_by_label, resource=resource, label=f"osac.openshift.io/{resource}-uuid={identity}"
                ),
                resource_kind=kind,
                resource_id=identity,
            )

    def test_14c_create_halted_bmi_handoff_then_stopped(
        self,
        cli: OsacCLI,
        grpc: GRPCClient,
        k8s_hub_client: K8sClient,
        catalog_item_name: str,
        bmi_instance_type: str,
        bmi_network_interface: str,
        bmi_disk_image: str,
        net_ssh_key_secret: str,
        bmh_namespace: str,
        net_test_run_id: str,
    ) -> None:
        """FR-12 create-time Halted: handoff still powers on for discovery, then the BMI settles Halted/STOPPED.

        Placed after ``test_14`` frees a BMH and before network teardown. Does **not** request
        auto-EIP: a Halted create must not attach an external IP while the instance is not
        Always/ready for ingress. Networking (subnet/SG) from earlier phases is still present.
        """
        _require(self.state, "subnet_a_id", "sg_id")

        bmi_name = f"halted-{net_test_run_id}"
        bmi_id, _ = cli.create_baremetal_instance(
            name=bmi_name,
            catalog_item=catalog_item_name,
            instance_type=bmi_instance_type,
            ssh_key=net_ssh_key_secret,
            disk_image=bmi_disk_image,
            run_strategy="Halted",
            network_attachments=[
                f"subnet={self.state['subnet_a_id']},interface={bmi_network_interface},"
                f"primary,security-groups={self.state['sg_id']}"
            ],
            external_ip_attachment=False,
        )
        print(f"Created Halted BMI {bmi_name} ({bmi_id}) — expecting handoff then STOPPED, no auto-EIP")
        halted_bmi = {"name": bmi_name, "id": bmi_id, "cr": f"bmi-{bmi_id}"}
        self.__class__.state.setdefault("created_bmis", []).append(halted_bmi)
        try:
            bmi_cr = wait_for_bmi_cr(k8s=k8s_hub_client, uuid=bmi_id)
            halted_bmi["cr"] = bmi_cr

            # Handoff + IP discovery must still complete (NETWORK_READY) even though run strategy is Halted.
            poll_until(
                fn=lambda: _bmi_condition_status(grpc, bmi_id, _NETWORK_READY),
                until=lambda status: status == _CONDITION_STATUS_TRUE,
                retries=_NETRIS_BMI_RUNNING_RETRIES,
                delay=10,
                description=(f"Halted BMI {bmi_name} NETWORK_READY after network handoff and IP discovery (FR-12)"),
                resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
                resource_id=bmi_id,
            )
            tenant_ip = poll_until(
                fn=lambda: k8s_hub_client.get_baremetal_instance_tenant_ip(name=bmi_cr),
                until=lambda ip: ip != "",
                retries=60,
                delay=10,
                description=f"Halted BMI {bmi_name} tenant IP after IP discovery",
                resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
                resource_id=bmi_cr,
            )
            assert tenant_ip.startswith("172.20.1."), (
                f"Halted BMI {bmi_name} tenant IP {tenant_ip} is not in subnet A (172.20.1.0/24)"
            )

            ext_host = k8s_hub_client.get_baremetal_instance_external_host_id(name=bmi_cr)
            assert "/" in ext_host, f"Halted BMI externalHostID {ext_host!r} is not namespace/name"
            bmh_name = ext_host.split("/", 1)[1]
            halted_bmi["bmh"] = bmh_name

            # After discovery, Halted must win: host powered off and API state STOPPED (not left RUNNING).
            poll_until(
                fn=lambda: k8s_hub_client.get_bmh_powered_on(name=bmh_name, bmh_namespace=bmh_namespace),
                until=lambda powered: powered == "false",
                retries=60,
                delay=5,
                description=f"Halted BMI BMH {bmh_name} powered off after NETWORK_READY",
                resource_kind=WaitResourceKind.BARE_METAL_HOST,
                resource_id=bmh_name,
            )
            poll_until(
                fn=lambda: grpc.get_baremetal_instance_state(bmi_id=bmi_id),
                until=lambda state: state == _STATE_STOPPED,
                retries=60,
                delay=5,
                description=f"Halted BMI {bmi_name} STOPPED after handoff/discovery",
                resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
                resource_id=bmi_id,
            )

            # No auto-EIP while create omitted --external-ip-attachment and instance is Halted.
            assert grpc.automatic_external_ips_absent(bmi_id), (
                f"Halted BMI {bmi_name} unexpectedly has an automatic ExternalIP or ExternalIPAttachment "
                f"— FR-12 forbids auto-EIP while not Always/ready"
            )
        finally:
            self._delete_bmis(cli, grpc, k8s_hub_client, bmh_namespace, [halted_bmi])
        print(f"Halted BMI {bmi_name} deprovisioned; BMH {halted_bmi.get('bmh', 'unknown')} available")

    def test_15_delete_nat_gateway(self, grpc: GRPCClient, k8s_hub_client: K8sClient) -> None:
        if "nat_eip_id" not in self.state:
            pytest.skip("No NAT ExternalIP to delete")

        if "nat_id" in self.state:
            if child_cleaner() is not None:
                teardown_nat(grpc, k8s_hub_client, self.state)
            else:
                grpc.delete_nat_gateway(nat_gateway_id=self.state["nat_id"])
                poll_until(
                    fn=lambda: (
                        self.state["nat_id"]
                        not in [
                            item["id"] for item in grpc.call(service="osac.public.v1.NATGateways/List").get("items", [])
                        ]
                    ),
                    until=lambda gone: gone is True,
                    retries=60,
                    delay=5,
                    description=f"NATGateway {self.state['nat_name']} deletion",
                    resource_kind=WaitResourceKind.NAT_GATEWAY,
                    resource_id=self.state["nat_id"],
                )

        teardown_external_ip(grpc, k8s_hub_client, self.state["nat_eip_id"], "NAT")

    def test_16_delete_security_group(self, grpc: GRPCClient, k8s_hub_client: K8sClient) -> None:
        if "sg_id" not in self.state:
            pytest.skip("No SecurityGroup to delete")

        teardown_sg(grpc, k8s_hub_client, {"sg_id": self.state["sg_id"], "vnet_name": self.state.get("vnet_name")})

    def test_17_delete_subnets(self, grpc: GRPCClient, k8s_hub_client: K8sClient) -> None:
        teardown_subnets(
            grpc,
            k8s_hub_client,
            {
                "sub_a_id": self.state.get("subnet_a_id"),
                "sub_b_id": self.state.get("subnet_b_id"),
                "vnet_name": self.state.get("vnet_name"),
            },
        )

    def test_18_delete_virtual_network(self, grpc: GRPCClient, k8s_hub_client: K8sClient) -> None:
        if "vnet_id" not in self.state:
            pytest.skip("No VirtualNetwork to delete")

        # Waits until the API record is gone too, so no single read right after the CR disappears decides it.
        teardown_vnet(
            grpc, k8s_hub_client, {"vnet_id": self.state["vnet_id"], "vnet_name": self.state.get("vnet_name")}
        )

    def test_19_delete_external_ip_pool(self, private_grpc: GRPCClient, k8s_hub_client: K8sClient) -> None:
        if "pool_id" not in self.state:
            pytest.skip("No ExternalIPPool to delete")

        pool_id = self.state["pool_id"]
        suite_eip_ids = {
            self.state[key] for key in ("nat_eip_id", "auto_eip_id", "ingress_eip_id") if self.state.get(key)
        }
        remaining_suite_eips = _remaining_suite_external_ips(private_grpc, suite_eip_ids)
        assert not remaining_suite_eips, (
            f"ExternalIPs created by this suite still exist: "
            f"{', '.join(_describe_external_ip(item) for item in remaining_suite_eips)}"
        )

        if not self.state.get("pool_owned"):
            assert pool_id in private_grpc.list_external_ip_pool_ids(), (
                f"ExternalIPPool {pool_id} disappeared; this suite adopted it and did not create it"
            )
            _LOG.info("Leaving adopted ExternalIPPool %s in place", pool_id)
            return

        holders = _pool_external_ips(private_grpc, pool_id)
        poll_until(
            fn=lambda: (
                int(private_grpc.get_external_ip_pool(pool_id=pool_id)["object"]["status"].get("allocated", 0)),
                len(_pool_external_ips(private_grpc, pool_id)),
            ),
            until=lambda counts: counts[0] == counts[1],
            retries=12,
            delay=5,
            description=f"ExternalIPPool {pool_id} allocation count to match its live ExternalIPs",
            resource_kind=WaitResourceKind.EXTERNAL_IP_POOL,
            resource_id=pool_id,
        )

        # Decide on the holders after the poll: a default ExternalIP can be
        # released or allocated while the allocation count settles.
        holders = _pool_external_ips(private_grpc, pool_id)
        other_holders = [item for item in holders if not _is_default_external_ip(item)]
        assert not other_holders, (
            f"ExternalIPPool {pool_id} is still held by: "
            f"{', '.join(_describe_external_ip(item) for item in other_holders)}"
        )
        if holders:
            assert pool_id in private_grpc.list_external_ip_pool_ids(), (
                f"ExternalIPPool {pool_id} disappeared while tenant default ExternalIPs still use it"
            )
            _LOG.warning(
                "Leaving ExternalIPPool %s in place because tenant default ExternalIPs still use it: %s",
                pool_id,
                ", ".join(_describe_external_ip(item) for item in holders),
            )
            return

        try:
            private_grpc.delete_external_ip_pool(pool_id=pool_id)
        except CommandFailed as exc:
            # Tenant default addresses can be allocated between the holder
            # check and delete. Keep the pool if that race is the only reason
            # the API rejected deletion.
            detail = f"{exc.stdout or ''} {exc.stderr or ''}"
            if "FailedPrecondition" not in detail:
                raise
            holders = _pool_external_ips(private_grpc, pool_id)
            other_holders = [item for item in holders if not _is_default_external_ip(item)]
            assert not other_holders, (
                f"ExternalIPPool {pool_id} is still held by: "
                f"{', '.join(_describe_external_ip(item) for item in other_holders)}"
            )
            if not holders:
                raise
            assert pool_id in private_grpc.list_external_ip_pool_ids(), (
                f"ExternalIPPool {pool_id} disappeared while tenant default ExternalIPs still use it"
            )
            _LOG.warning(
                "Leaving ExternalIPPool %s in place because tenant default ExternalIPs appeared during deletion: %s",
                pool_id,
                ", ".join(_describe_external_ip(item) for item in holders),
            )
            return
        wait_for_external_ip_pool_deletion(k8s=k8s_hub_client, name=self.state["pool_cr"])

        remaining = private_grpc.list_external_ip_pool_ids()
        assert pool_id not in remaining, "ExternalIPPool still in API after deletion"
