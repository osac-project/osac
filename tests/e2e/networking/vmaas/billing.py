"""Billing journeys of the Netris VMaaS suite. `test_vmaas_networking.py` runs them on its own resources.

They send no traffic. Each one needs the metering echo adapter and skips without it (`billing_metering`).

ExternalIP allocation: the allocation meter bills an ExternalIP while it is ALLOCATED and through
DELETING until it is physically deleted (osac-metering ``0001-meters.yaml``),
with the dimensions pool, ip_family and attached. The state time of DELETING is
the time the delete was accepted, so a delete must neither erase the life
billed before it nor reverse it with a negative heartbeat.

NATGateway: the NAT gateway is the only billed resource whose dimensions are two
references (its virtual network and its external IP), and references render
by name in heartbeats, so this journey pins reference-based attribution.
"""

from __future__ import annotations

import contextlib
import logging
from datetime import UTC, datetime, timedelta
from decimal import Decimal
from typing import Any
from uuid import uuid4

from tests.e2e.core.grpc_client import PUBLIC_API, GRPCClient
from tests.e2e.core.helpers import (
    wait_for_external_ip_allocated,
    wait_for_external_ip_attachment_cr,
    wait_for_external_ip_attachment_ready,
    wait_for_external_ip_cr,
    wait_for_external_ip_deletion,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.metering import (
    CR_STAMP_TOLERANCE,
    HEARTBEAT_TYPE,
    MeteringCollector,
    assert_contiguous_exact_seconds,
    assert_dimension_sets_disjoint,
    assert_exact_contiguous_life,
    delete_recording_timestamp,
    parse_time,
    usage_interval,
)
from tests.e2e.core.runner import poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.networking.teardown import (
    ResourceRemovalWindow,
    teardown_external_ip,
    teardown_external_ip_attachment,
    teardown_nat,
)
from tests.e2e.networking.vmaas import stack

_LOG = logging.getLogger(__name__)

RELEASE_STAMP_TOLERANCE = timedelta(minutes=2)

HEARTBEAT_TIMEOUT: int = 300


def external_ip_bills_allocation_through_deletion(
    *,
    metering: MeteringCollector,
    grpc: GRPCClient,
    private_grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    pool: dict[str, Any],
) -> None:
    """An ALLOCATED ExternalIP bills per interval with the allocation meter's
    dimensions; deletion bills the final partial interval up to the recorded
    deletion, then ends billing, and no negative heartbeat reverses billing
    from before the deletion."""
    pool_name: str = private_grpc.get_external_ip_pool(pool_id=pool["id"])["object"]["metadata"]["name"]
    eip_name = f"billing-eip-{uuid4().hex[:8]}"

    eip_response: dict[str, Any] = grpc.call(
        service=f"{PUBLIC_API}.ExternalIPs/Create",
        data={"object": {"metadata": {"name": eip_name}, "spec": {"pool": {"id": pool["id"]}}}},
    )
    eip_id: str = eip_response["object"]["id"]
    pool.setdefault("suite_eip_ids", set()).add(eip_id)
    # Resolve the CR before any delete can remove it: the deletion assertions
    # below need its recorded deletion timestamp.
    eip_cr_name = wait_for_external_ip_cr(k8s=k8s_hub_client, uuid=eip_id)
    release_window: ResourceRemovalWindow | None = None
    initial_cr_present: datetime | None = None
    try:
        wait_for_external_ip_allocated(k8s=k8s_hub_client, name=eip_cr_name)

        heartbeat = metering.heartbeat_with_dimensions(
            eip_id,
            {"pool": pool_name, "attached": "false"},
            timeout=HEARTBEAT_TIMEOUT,
            resource_kind=WaitResourceKind.EXTERNAL_IP,
        )
        # The ExternalIP was created without a project, so its heartbeats must
        # carry no project dimension.
        metering.expect_no_project()
        metering.verify_event(heartbeat, resource_id=eip_id)

        data = heartbeat["data"]
        assert data["meter"] == "allocation", f"meter is {data['meter']!r}, want 'allocation'"
        assert data["usage"]["unit"] == "second", f"unit is {data['usage']['unit']!r}"
        assert data["billing_dimensions"]["pool"] == pool_name
        assert data["billing_dimensions"]["ip_family"] == "ipv4"
        assert data["billing_dimensions"]["attached"] == "false"

        poll_until(
            fn=lambda: len(metering.get_all_events(HEARTBEAT_TYPE, eip_id)),
            until=lambda count: count >= 2,
            retries=HEARTBEAT_TIMEOUT // 10,
            delay=10,
            description=f"two heartbeats of ExternalIP {eip_id}",
            resource_kind=WaitResourceKind.EXTERNAL_IP,
            resource_id=eip_id,
        )
        events = sorted(
            metering.get_all_events(HEARTBEAT_TYPE, eip_id), key=lambda event: event["data"]["usage"]["from"]
        )
        assert_contiguous_exact_seconds(events, "ExternalIP")
    finally:
        cr_check_started = datetime.now(UTC)
        if k8s_hub_client.is_present(resource="externalip", name=eip_cr_name):
            initial_cr_present = cr_check_started
        deletion_recorded = delete_recording_timestamp(
            k8s_hub_client,
            resource="externalip",
            cr_name=eip_cr_name,
            delete=lambda: grpc.delete_external_ip(external_ip_id=eip_id),
            resource_kind=WaitResourceKind.EXTERNAL_IP,
        )
        try:
            release_window = teardown_external_ip(
                grpc, k8s_hub_client, eip_id, "billing ExternalIP", initial_cr_present=initial_cr_present
            )
        except Exception as exc:
            # Preserve a failure from the test body; a successful test will
            # fail below if cleanup never confirms release.
            _LOG.warning("billing ExternalIP %s release was not confirmed: %s", eip_id, exc)

    assert deletion_recorded is not None, (
        "the ExternalIP CR never got a deletion timestamp, so no deletion time was recorded"
    )

    assert release_window is not None, "the ExternalIP API record and CR were not both observed gone"

    # Allocation stays billable while the provider releases the address. The
    # shared check waits for the net interval and bounds it against confirmed
    # teardown instead of the earlier CR deletion request.
    billing_end = _wait_for_allocation_billing_end(
        metering,
        resource_id=eip_id,
        resource_name="ExternalIP",
        deletion=deletion_recorded,
        release_window=release_window,
    )

    # The whole life stays billed: the heartbeats collapse into contiguous net
    # intervals, each billing exactly one second per second, and the last one
    # reaches the recorded deletion. A life that were erased would leave
    # nothing to assert on.
    all_events = metering.get_all_events(HEARTBEAT_TYPE, eip_id)
    assert_exact_contiguous_life(
        all_events, multiplier=Decimal(1), deletion=deletion_recorded, label=f"heartbeats of ExternalIP {eip_id}"
    )

    # A negative heartbeat may only cancel billing past the deletion (the tail
    # of a round that ticked before the fold consumed the deletion). One that
    # starts before the deletion reverses billing the ExternalIP earned.
    for event in all_events:
        start, end, quantity = usage_interval(event)
        if quantity < 0:
            assert start >= deletion_recorded - CR_STAMP_TOLERANCE, (
                f"a negative heartbeat {start}..{end} ({quantity}) reverses billing from before the "
                f"deletion at {deletion_recorded}"
            )

    # Nothing bills past the end, and past the final interval nothing more
    # arrives: the meter stopped.
    metering.assert_no_events(HEARTBEAT_TYPE, eip_id, since=billing_end.isoformat(), within=120)


def external_ip_attach_detach_reattach(
    *,
    metering: MeteringCollector,
    pool_id: str,
    external_ip: tuple[str, str],
    ci1_uuid: str,
    ci2_uuid: str,
    attachments: list[str],
    grpc: GRPCClient,
    private_grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    ip_project: str,
) -> None:
    """An address attached, detached and reattached keeps its address and
    attribution, and the attached and unattached meters bill disjoint spans."""
    pool_name = private_grpc.get_external_ip_pool(pool_id=pool_id)["object"]["metadata"]["name"]
    ip_id, ip_cr_name = external_ip

    assert pool_id in private_grpc.list_external_ip_pool_ids()
    assert ip_id in grpc.list_external_ip_ids()
    wait_for_external_ip_allocated(k8s=k8s_hub_client, name=ip_cr_name)
    # The IP's heartbeats carry the project it was created in, so the
    # project dimension is a real attribution check.
    metering.expect(HEARTBEAT_TYPE, resource_id=ip_id, resource_kind=WaitResourceKind.EXTERNAL_IP, timeout=180)
    metering.verify()
    allocated = metering.get_event(HEARTBEAT_TYPE, resource_id=ip_id, resource_kind=WaitResourceKind.EXTERNAL_IP)
    assert allocated["data"]["meter"] == "allocation", f"meter is {allocated['data']['meter']!r}, want 'allocation'"
    # References render by name in heartbeats: the pool dimension is the pool's
    # name, the same contract as the instance_type dimension.
    assert allocated["data"]["billing_dimensions"]["pool"] == pool_name
    assert allocated["data"]["billing_dimensions"]["ip_family"] == "ipv4"
    assert allocated["data"]["billing_dimensions"]["attached"] == "false"
    assert allocated["data"]["billing_dimensions"]["project"] == ip_project, (
        f"project dimension is {allocated['data']['billing_dimensions'].get('project')!r}, want {ip_project!r}"
    )

    # --- Attach ExternalIP to ComputeInstance 1 ---
    att_id: str = grpc.create_external_ip_attachment(
        name=f"test-att-{uuid4().hex[:8]}", external_ip=ip_id, compute_instance=ci1_uuid
    )
    attachments.append(att_id)
    att_cr_name: str = wait_for_external_ip_attachment_cr(k8s=k8s_hub_client, uuid=att_id)
    wait_for_external_ip_attachment_ready(k8s=k8s_hub_client, name=att_cr_name)

    private_ip_obj = poll_until(
        fn=lambda: private_grpc.get_private_external_ip(external_ip_id=ip_id)["object"],
        until=lambda item: (
            item["status"].get("attribution", {}).get("computeInstance", {}).get("id") == ci1_uuid
            and bool(item["status"].get("attachmentTransitionTime"))
        ),
        retries=30,
        delay=5,
        description="ExternalIP attribution settlement",
        resource_kind=WaitResourceKind.EXTERNAL_IP,
        resource_id=ip_id,
    )
    ip_obj = grpc.get_external_ip(external_ip_id=ip_id)
    assert ip_obj["object"]["status"].get("attached") is True
    attached_ip_address: str = ip_obj["object"]["status"]["address"]
    assert attached_ip_address, "ExternalIP should have an allocated address"
    assert private_ip_obj["status"]["attribution"]["computeInstance"]["id"] == ci1_uuid
    assert private_ip_obj["status"].get("attachmentTransitionTime")
    # The settled attachment is a dimension change, so the attached meter
    # starts billing: a heartbeat arrives with the attached dimensions.
    attached_event = metering.heartbeat_with_dimensions(
        ip_id, {"attached": "true"}, delay=5, resource_kind=WaitResourceKind.EXTERNAL_IP
    )
    assert attached_event is not None, "no heartbeat with the attached dimensions arrived"

    # --- Detach (delete attachment) ---
    # Waits for the API record too: it outlives the CR, and the server refuses a new attachment while it exists.
    teardown_external_ip_attachment(grpc, k8s_hub_client, att_id, "billing")

    poll_until(
        fn=lambda: grpc.get_external_ip(external_ip_id=ip_id)["object"]["status"].get("attached"),
        until=lambda v: v is not True,
        retries=30,
        delay=5,
        description=f"ExternalIP {ip_id} detached",
        resource_kind=WaitResourceKind.EXTERNAL_IP,
        resource_id=ip_id,
    )
    # Detaching is another dimension change: the unattached meter bills again. The
    # window starts at the attached heartbeat's interval end, so the check cannot be
    # satisfied by the unattached heartbeats from before the attachment.
    assert attached_event is not None
    attached_to = parse_time(str(attached_event["data"]["usage"]["to"]))
    detached_event = metering.heartbeat_with_dimensions(
        ip_id, {"attached": "false"}, after=attached_to, delay=5, resource_kind=WaitResourceKind.EXTERNAL_IP
    )
    assert detached_event is not None, "no heartbeat with the detached dimensions arrived"
    detached_to = parse_time(str(detached_event["data"]["usage"]["to"]))

    # --- Re-attach same IP to ComputeInstance 2 ---
    att2_id: str = grpc.create_external_ip_attachment(
        name=f"test-att-{uuid4().hex[:8]}", external_ip=ip_id, compute_instance=ci2_uuid
    )
    attachments.append(att2_id)
    att2_cr_name: str = wait_for_external_ip_attachment_cr(k8s=k8s_hub_client, uuid=att2_id)
    wait_for_external_ip_attachment_ready(k8s=k8s_hub_client, name=att2_cr_name)
    second_private_ip = poll_until(
        fn=lambda: private_grpc.get_private_external_ip(external_ip_id=ip_id)["object"],
        until=lambda item: (
            item["status"].get("attribution", {}).get("computeInstance", {}).get("id") == ci2_uuid
            and bool(item["status"].get("attachmentTransitionTime"))
        ),
        retries=30,
        delay=5,
        description="reattached ExternalIP attribution settlement",
        resource_kind=WaitResourceKind.EXTERNAL_IP,
        resource_id=ip_id,
    )
    assert second_private_ip["status"]["attribution"]["computeInstance"]["id"] == ci2_uuid
    reattached_event = metering.heartbeat_with_dimensions(
        ip_id, {"attached": "true"}, after=detached_to, delay=5, resource_kind=WaitResourceKind.EXTERNAL_IP
    )
    assert reattached_event is not None, "no heartbeat with the reattached dimensions arrived"

    ip_obj = grpc.get_external_ip(external_ip_id=ip_id)
    assert ip_obj["object"]["status"]["address"] == attached_ip_address, (
        "Re-attached ExternalIP should keep the same address"
    )

    # The attached and unattached meters are disjoint: the net intervals each
    # dimension set bills never overlap, so no second is billed on both during
    # a transition. A wrong attachment transition time bills both meters over
    # the same span, which the per-phase existence checks above cannot see.
    assert_dimension_sets_disjoint(metering.get_all_events(HEARTBEAT_TYPE, ip_id), label=f"ExternalIP {ip_id}")

    # --- Cleanup: delete the attachment and the ExternalIP ---
    # The server refuses to delete an ExternalIP while an attachment record exists.
    teardown_external_ip_attachment(grpc, k8s_hub_client, att2_id, "billing")

    grpc.delete_external_ip(external_ip_id=ip_id)
    wait_for_external_ip_deletion(k8s=k8s_hub_client, name=ip_cr_name)
    poll_until(
        fn=lambda: ip_id not in grpc.list_external_ip_ids(),
        until=lambda v: v is True,
        retries=30,
        delay=5,
        description=f"ExternalIP {ip_id} removal from API",
        resource_kind=WaitResourceKind.EXTERNAL_IP,
        resource_id=ip_id,
    )


def nat_gateway_bills_allocation(
    *,
    metering: MeteringCollector,
    grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    virtual_network: str,
    virtual_network_id: str,
    pool: dict[str, Any],
) -> None:
    """A READY gateway bills per interval with its references as dimensions.
    Allocation remains billable through provider cleanup and ends after release."""
    tag = uuid4().hex[:8]
    eip_name = f"billing-nat-eip-{tag}"

    eip_response: dict[str, Any] = grpc.call(
        service=f"{PUBLIC_API}.ExternalIPs/Create",
        data={"object": {"metadata": {"name": eip_name}, "spec": {"pool": {"id": pool["id"]}}}},
    )
    eip_id: str = eip_response["object"]["id"]
    pool.setdefault("suite_eip_ids", set()).add(eip_id)
    eip_cr_name = wait_for_external_ip_cr(k8s=k8s_hub_client, uuid=eip_id)
    nat_id: str | None = None
    nat_cr_name: str | None = None
    release_window: ResourceRemovalWindow | None = None
    initial_cr_present: datetime | None = None
    try:
        wait_for_external_ip_allocated(k8s=k8s_hub_client, name=eip_cr_name)
        # The server accepts the NATGateway only once the API, not only the CR, says ALLOCATED.
        stack.wait_for_grpc_external_ip_allocated(grpc, eip_id)

        nat_name = f"billing-nat-{tag}"
        nat_id = grpc.create_nat_gateway(name=nat_name, virtual_network_id=virtual_network_id, external_ip_id=eip_id)
        poll_until(
            fn=lambda: (
                grpc.call(service=f"{PUBLIC_API}.NATGateways/Get", data={"id": nat_id})
                .get("object", {})
                .get("status", {})
                .get("state", "")
            ),
            until=lambda state: state in ("NAT_GATEWAY_STATE_READY", "Ready"),
            retries=60,
            delay=5,
            description=f"NATGateway {nat_name} READY",
            resource_kind=WaitResourceKind.NAT_GATEWAY,
            resource_id=nat_id,
        )
        # Resolve the CR before any delete can remove it: the deletion
        # assertions below need its recorded deletion timestamp.
        nat_cr_name = poll_until(
            fn=lambda: k8s_hub_client.get_nat_gateway_name(uuid=nat_id, checked=False),
            until=lambda name: name != "",
            retries=30,
            delay=5,
            description=f"NATGateway CR for {nat_name}",
            resource_kind=WaitResourceKind.NAT_GATEWAY,
            resource_id=nat_id,
        )

        heartbeat = metering.heartbeat_with_dimensions(
            nat_id,
            {"virtual_network": virtual_network},
            timeout=HEARTBEAT_TIMEOUT,
            resource_kind=WaitResourceKind.NAT_GATEWAY,
        )
        # The gateway was created without a project, so its heartbeats must
        # carry no project dimension: the engine emits only the facts a
        # resource carries, and one that names a project is misattributed.
        metering.expect_no_project()
        metering.verify_event(heartbeat, resource_id=nat_id)

        data = heartbeat["data"]
        assert data["meter"] == "allocation", f"meter is {data['meter']!r}, want 'allocation'"
        assert data["usage"]["unit"] == "second", f"unit is {data['usage']['unit']!r}"
        assert data["billing_dimensions"]["virtual_network"] == virtual_network
        assert data["billing_dimensions"]["external_ip"] == eip_name

        poll_until(
            fn=lambda: len(metering.get_all_events(HEARTBEAT_TYPE, nat_id)),
            until=lambda count: count >= 2,
            retries=HEARTBEAT_TIMEOUT // 10,
            delay=10,
            description=f"two heartbeats of NATGateway {nat_id}",
            resource_kind=WaitResourceKind.NAT_GATEWAY,
            resource_id=nat_id,
        )
        events = sorted(
            metering.get_all_events(HEARTBEAT_TYPE, nat_id), key=lambda event: event["data"]["usage"]["from"]
        )
        assert_contiguous_exact_seconds(events, "NATGateway")
    finally:
        if nat_id is not None:
            cr_check_started = datetime.now(UTC)
            if nat_cr_name is not None and k8s_hub_client.is_present(resource="natgateway", name=nat_cr_name):
                initial_cr_present = cr_check_started
        deletion_recorded = (
            _delete_nat_gateway(grpc, k8s_hub_client, nat_id=nat_id, cr_name=nat_cr_name)
            if nat_id is not None
            else None
        )
        if nat_id is not None:
            try:
                # Capture the CR removal window while waiting for API and CR cleanup.
                release_window = teardown_nat(
                    grpc, k8s_hub_client, {"nat_id": nat_id}, initial_cr_present=initial_cr_present
                )
            except Exception as exc:
                _LOG.warning("billing NATGateway %s release was not confirmed: %s", nat_id, exc)
        try:
            teardown_external_ip(grpc, k8s_hub_client, eip_id, "billing NAT")
        except Exception as exc:
            # Raising here would hide the failure of the test body; the pool accounting of the teardown test
            # still fails on a leaked address.
            _LOG.warning("billing NAT ExternalIP %s cleanup failed: %s", eip_id, exc)

    if nat_id is not None:
        assert deletion_recorded is not None, (
            "the NATGateway CR was never deleted, so no deletion timestamp was recorded"
        )
        assert release_window is not None, "the NATGateway API object and CR were not both observed gone"

        # Allocation remains billable while finalizers release the gateway.
        billing_end = _wait_for_allocation_billing_end(
            metering,
            resource_id=nat_id,
            resource_name="NATGateway",
            deletion=deletion_recorded,
            release_window=release_window,
        )

        # The billed life is exact: the heartbeats collapse into contiguous net
        # intervals, each billing exactly one second per second, and the last
        # interval reaches the recorded deletion.
        assert_exact_contiguous_life(
            metering.get_all_events(HEARTBEAT_TYPE, nat_id),
            multiplier=Decimal(1),
            deletion=deletion_recorded,
            label=f"heartbeats of NATGateway {nat_id}",
        )

        # Nothing bills past the end, and past the final interval nothing more
        # arrives: the meter stopped.
        metering.assert_no_events(HEARTBEAT_TYPE, nat_id, since=billing_end.isoformat(), within=120)


def _wait_for_allocation_billing_end(
    metering: MeteringCollector,
    *,
    resource_id: str,
    resource_name: str,
    deletion: datetime,
    release_window: ResourceRemovalWindow,
) -> datetime:
    """Wait for allocation billing to settle around the provider-release observation window."""
    billing_end = metering.wait_for_billing_end(resource_id, deletion=deletion, late_meters={"allocation"})
    last_cr_present = release_window.last_cr_present
    assert last_cr_present is not None, f"{resource_name} CR was never observed present before release"
    assert billing_end >= last_cr_present - CR_STAMP_TOLERANCE, (
        f"{resource_name} allocation billing ended at {billing_end.isoformat()} before the CR was "
        f"last observed present at {last_cr_present.isoformat()}"
    )
    assert billing_end <= release_window.first_cr_absent + RELEASE_STAMP_TOLERANCE, (
        f"{resource_name} allocation billed until {billing_end.isoformat()}, more than "
        f"{RELEASE_STAMP_TOLERANCE} after the CR was first observed absent at "
        f"{release_window.first_cr_absent.isoformat()}"
    )
    return billing_end


def _delete_nat_gateway(grpc: GRPCClient, k8s: K8sClient, *, nat_id: str, cr_name: str | None) -> datetime | None:
    """Request gateway deletion and return the timestamp recorded on its CR.

    None when the gateway never had a CR to watch: the cleanup path after a failed setup.
    """
    if cr_name is None:
        with contextlib.suppress(Exception):
            grpc.delete_nat_gateway(nat_gateway_id=nat_id)
        return None
    return delete_recording_timestamp(
        k8s,
        resource="natgateway",
        cr_name=cr_name,
        delete=lambda: grpc.delete_nat_gateway(nat_gateway_id=nat_id),
        resource_kind=WaitResourceKind.NAT_GATEWAY,
    )
