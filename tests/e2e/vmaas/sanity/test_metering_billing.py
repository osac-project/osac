from __future__ import annotations

import contextlib
import hashlib
import itertools
import shlex
import time
from collections import Counter
from collections.abc import Iterator
from datetime import UTC, datetime, timedelta
from decimal import Decimal
from typing import Any

import pytest

from tests.e2e.core.grpc_client import PRIVATE_API, GRPCClient
from tests.e2e.core.helpers import (
    unique_name,
    wait_for_cr,
    wait_for_deletion,
    wait_for_grpc_removal,
    wait_for_grpc_security_group_ready,
    wait_for_grpc_subnet_ready,
    wait_for_grpc_virtual_network_ready,
    wait_for_provision,
    wait_for_restart,
    wait_for_running,
    wait_for_security_group_cr,
    wait_for_security_group_deletion,
    wait_for_security_group_ready,
    wait_for_subnet_cr,
    wait_for_subnet_deletion,
    wait_for_subnet_ready,
    wait_for_tenant_default_networking_ready,
    wait_for_tenant_deletion,
    wait_for_virtual_network_cr,
    wait_for_virtual_network_deletion,
    wait_for_virtual_network_ready,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.keycloak import get_jwt
from tests.e2e.core.keycloak_admin import (
    delete_user_by_username,
    get_admin_token,
    provision_organization_password_user,
    wait_for_organization,
)
from tests.e2e.core.metering import (
    HEARTBEAT_TYPE,
    MeteringCollector,
    billing_account_id,
    interval_seconds,
    net_intervals,
    net_usage_past_by_dimension,
    parse_time,
    usage_interval,
)
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import env, poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.vmaas.sanity.test_compute_instance_instance_type import medium_instance_type as medium_instance_type
from tests.e2e.vmaas.sanity.test_compute_instance_instance_type import (
    small_resize_instance_type as small_resize_instance_type,
)

pytestmark = pytest.mark.sanity

# A round ticks every 60s; heartbeats may need a few rounds to surface.
HEARTBEAT_TIMEOUT: int = 180

# A final piece has been observed 480s late; add the helper's 150s quiet
# window and one poll of slack.
BILLING_END_TIMEOUT: int = 900

# The recorded stamp and the heartbeat interval end come from different
# pods, each truncating to whole seconds: comparisons between the two allow
# one second, like the stop test's net-usage tolerance.
CR_STAMP_TOLERANCE = timedelta(seconds=1)

MANUAL_BILLING_ID: str = "manual-e2e-billing-id"


@pytest.fixture
def metering_project(grpc: GRPCClient) -> Iterator[str]:
    """A project the tier's billed resources are created in.

    Every resource carries its project as a heartbeat dimension, so creating
    the resources inside an explicit project makes the dimension present and
    its assertion a real attribution check.
    """
    name = unique_name("e2e-metering-project")
    project_id: str = grpc.create_project(name=name)
    yield name
    with contextlib.suppress(Exception):
        grpc.delete_project(project_id=project_id)


@pytest.fixture
def metering_network_attachment(
    grpc: GRPCClient, k8s_hub_client: K8sClient, metering_project: str
) -> Iterator[dict[str, object]]:
    """A network attachment inside the metering project.

    A compute instance's subnet reference resolves within the instance's
    project, so a VM created in the metering project needs networking from
    that project: the shared default networking lives outside it.
    """
    vn_id: str | None = None
    vn_cr_name: str | None = None
    subnet_id: str | None = None
    subnet_cr_name: str | None = None
    sg_id: str | None = None
    sg_cr_name: str | None = None
    try:
        vn_id = grpc.create_virtual_network(
            name=unique_name("e2e-metering-vn"), ipv4_cidr="172.31.0.0/16", project=metering_project
        )
        vn_cr_name = wait_for_virtual_network_cr(k8s=k8s_hub_client, uuid=vn_id)
        wait_for_virtual_network_ready(k8s=k8s_hub_client, name=vn_cr_name)
        wait_for_grpc_virtual_network_ready(grpc=grpc, vn_id=vn_id)

        subnet_id = grpc.create_subnet(
            name=unique_name("e2e-metering-subnet"),
            virtual_network=vn_id,
            ipv4_cidr="172.31.100.0/24",
            project=metering_project,
        )
        subnet_cr_name = wait_for_subnet_cr(k8s=k8s_hub_client, uuid=subnet_id)
        wait_for_subnet_ready(k8s=k8s_hub_client, name=subnet_cr_name)
        # The CR can report Ready while the fulfillment record is still pending;
        # the first VM creation fails with FailedPrecondition in that window.
        wait_for_grpc_subnet_ready(grpc=grpc, subnet_id=subnet_id)

        sg_id = grpc.create_security_group_with_rules(
            name=unique_name("e2e-metering-sg"),
            virtual_network=vn_id,
            ingress=[{"protocol": "PROTOCOL_ALL", "ipv4_cidr": "0.0.0.0/0"}],
            egress=[{"protocol": "PROTOCOL_ALL", "ipv4_cidr": "0.0.0.0/0"}],
            project=metering_project,
        )
        sg_cr_name = wait_for_security_group_cr(k8s=k8s_hub_client, uuid=sg_id)
        # The CR existing is not enough: the CR can be Ready and the fulfillment
        # record still PENDING until the controller feedback lands, and a VM
        # created against a PENDING security group is rejected.
        wait_for_security_group_ready(k8s=k8s_hub_client, name=sg_cr_name)
        wait_for_grpc_security_group_ready(grpc=grpc, sg_id=sg_id)
        yield {"subnet": subnet_id, "security_groups": [sg_id]}
    finally:
        with contextlib.suppress(Exception):
            if sg_id is not None:
                grpc.delete_security_group(sg_id=sg_id)
                wait_for_security_group_deletion(k8s=k8s_hub_client, name=sg_cr_name)
        with contextlib.suppress(Exception):
            if subnet_id is not None:
                grpc.delete_subnet(subnet_id=subnet_id)
                if subnet_cr_name is not None:
                    wait_for_subnet_deletion(k8s=k8s_hub_client, name=subnet_cr_name)
        with contextlib.suppress(Exception):
            if vn_id is not None:
                grpc.delete_virtual_network(vn_id=vn_id)
                if vn_cr_name is not None:
                    wait_for_virtual_network_deletion(k8s=k8s_hub_client, name=vn_cr_name)


def _create_vm(
    cli: OsacCLI,
    *,
    vm_template: str,
    network_attachment: dict[str, Any],
    instance_type: str | None = None,
    project: str | None = None,
) -> str:
    """Create a ComputeInstance and return its UUID; cleanup is the caller's
    from the moment the resource exists, before any wait can time out."""
    name = unique_name("e2e-metering")
    return cli.create_compute_instance(
        name=name,
        template=vm_template,
        network_attachments=[network_attachment],
        instance_type=instance_type,
        project=project,
    )


def _wait_for_running_vm(k8s: K8sClient, *, uuid: str) -> str:
    """Wait for the CR, provisioning and RUNNING; return the CR name."""
    ci_name: str = wait_for_cr(k8s=k8s, uuid=uuid)
    wait_for_provision(k8s=k8s, name=ci_name)
    wait_for_running(k8s=k8s, name=ci_name)
    return ci_name


def _fulfillment_transition(
    grpc: GRPCClient, *, uuid: str, state: str, description: str, retries: int, delay: int
) -> datetime:
    """Poll the fulfillment record until it reports state; return that state's transition time."""
    instance = poll_until(
        fn=lambda: grpc.get_compute_instance(ci_id=uuid),
        until=lambda inst: inst.get("object", {}).get("status", {}).get("state") == state,
        retries=retries,
        delay=delay,
        description=description,
        resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
        resource_id=uuid,
    )
    return parse_time(instance["object"]["status"]["stateTransitionTime"])


def _delete_vm(
    cli: OsacCLI, grpc: GRPCClient, k8s: K8sClient, *, uuid: str, ci_name: str | None, observe_stop: bool = False
) -> datetime | None:
    """Delete the VM and wait for its teardown.

    With observe_stop, return the billing stop: the fulfillment DELETING
    transition, which metering stops billing at. The CR's deletionTimestamp is
    not used: the operator dates DELETING from the CR's phase time on one path
    and from the deletion timestamp on another, so the CR stamp can disagree
    with the billed end. The record is archived once the teardown finishes, so
    the transition is read right after the delete request. Otherwise return None.
    """
    cli.delete_compute_instance(uuid=uuid)
    billing_stop = (
        _fulfillment_transition(
            grpc,
            uuid=uuid,
            state="COMPUTE_INSTANCE_STATE_DELETING",
            description=f"ComputeInstance {uuid} DELETING state in fulfillment",
            retries=60,
            delay=1,
        )
        if observe_stop
        else None
    )
    if ci_name is not None:
        wait_for_deletion(k8s=k8s, name=ci_name)
    wait_for_grpc_removal(grpc=grpc, uuid=uuid)
    return billing_stop


@pytest.mark.metering
def test_metering_heartbeat_envelope(
    cli: OsacCLI,
    grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    vm_template: str,
    metering_network_attachment: dict[str, object],
    metering: MeteringCollector,
    metering_project: str,
) -> None:
    """A RUNNING VM bills: heartbeats arrive well-formed and name the running instance type.

    The interval arithmetic itself (quantity equals the exact interval length,
    contiguity) is proven deterministically by the metering-service component
    suite; the deployed fact this test witnesses is that rounds keep arriving
    for a running VM, so a second typed heartbeat is required and nothing more.
    """
    uuid = _create_vm(
        cli, vm_template=vm_template, network_attachment=metering_network_attachment, project=metering_project
    )
    ci_name: str | None = None
    try:
        ci_name = _wait_for_running_vm(k8s_hub_client, uuid=uuid)
        # The running instance type lands 15-20 s after RUNNING, so early
        # heartbeats legitimately lack it: wait for the first heartbeat that
        # carries the dimension, as the resize scenario does, and verify that
        # event's envelope.
        heartbeat = metering.heartbeat_with_dimensions(
            uuid,
            {"instance_type": cli.default_instance_type},
            timeout=HEARTBEAT_TIMEOUT,
            resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
        )
        # verify_event checks the full envelope: CloudEvent type, source,
        # extensions, interval semantics, unit, precision, fixed-point quantity,
        # and the compute dimension set.
        metering.verify_event(heartbeat, resource_id=uuid)

        data = heartbeat["data"]
        assert data["meter"] == "compute", f"meter is {data['meter']!r}, want 'compute'"
        assert data["usage"]["unit"] == "second", f"unit is {data['usage']['unit']!r}"
        assert data["billing_dimensions"]["instance_type"] == cli.default_instance_type, (
            f"instance_type dimension is {data['billing_dimensions'].get('instance_type')!r}"
        )
        assert data["billing_dimensions"]["project"] == metering_project, (
            f"project dimension is {data['billing_dimensions'].get('project')!r}, want {metering_project!r}"
        )
        _, _, quantity = usage_interval(heartbeat)
        assert quantity > 0, f"quantity is not positive: {quantity}"

        # Billing continues while the VM runs: a second typed heartbeat arrives.
        # The early untyped heartbeat and its reversal count as events but not
        # as typed ones, so two typed heartbeats mean at least one full round
        # after the dimension landed.
        poll_until(
            fn=lambda: len(
                [
                    event
                    for event in metering.get_all_events(HEARTBEAT_TYPE, uuid)
                    if event["data"]["billing_dimensions"].get("instance_type") == cli.default_instance_type
                ]
            ),
            until=lambda count: count >= 2,
            retries=45,
            delay=10,
            description=f"two heartbeats of {uuid} on the {cli.default_instance_type} meter",
            resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
            resource_id=uuid,
        )
    finally:
        _delete_vm(cli, grpc, k8s_hub_client, uuid=uuid, ci_name=ci_name)


@pytest.mark.metering
def test_metering_stop_ends_billing(
    cli: OsacCLI,
    grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    k8s_virt_client: K8sClient,
    vm_template: str,
    metering_network_attachment: dict[str, object],
    metering: MeteringCollector,
    metering_project: str,
) -> None:
    """Stopping the VM ends its billing: a final partial interval arrives, then silence."""
    uuid = _create_vm(
        cli, vm_template=vm_template, network_attachment=metering_network_attachment, project=metering_project
    )
    ci_name: str | None = None
    try:
        ci_name = _wait_for_running_vm(k8s_hub_client, uuid=uuid)
        # Anchor on a heartbeat that carries the running instance type: early
        # heartbeats legitimately lack it until the fact lands.
        heartbeat = metering.heartbeat_with_dimensions(
            uuid,
            {"instance_type": cli.default_instance_type},
            timeout=HEARTBEAT_TIMEOUT,
            resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
        )
        metering.verify_event(heartbeat, resource_id=uuid)

        with k8s_hub_client.watch_phase_transition(resource="computeinstance", name=ci_name) as phase_snapshot:
            grpc.update_compute_instance_run_strategy(ci_id=uuid, run_strategy="Halted")
            vm_ns: str = k8s_hub_client.get_compute_instance_vm_namespace(name=ci_name)
            poll_until(
                fn=lambda: k8s_virt_client.get_vm_printable_status(name=ci_name, vm_namespace=vm_ns, checked=False),
                until=lambda status: status == "Stopped",
                retries=30,
                delay=10,
                description=f"{ci_name} VM stopped",
                resource_kind=WaitResourceKind.VIRTUAL_MACHINE,
                resource_id=ci_name,
            )

            # Wait for fulfillment to observe the stop. The metering boundary is the
            # CR's STOPPING phase, which precedes STOPPED: a VM stops billing when it
            # starts stopping. The watch was established before the halt, so a short
            # STOPPING phase cannot be missed.
            fulfillment_stopped_at = _fulfillment_transition(
                grpc,
                uuid=uuid,
                state="COMPUTE_INSTANCE_STATE_STOPPED",
                description=f"{ci_name} instance STOPPED in fulfillment",
                retries=30,
                delay=5,
            )
            phase_stamps = poll_until(
                fn=phase_snapshot,
                until=lambda stamps: "Stopped" in stamps,
                retries=30,
                delay=1,
                description=f"{ci_name} phase transition timestamps",
                resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
                resource_id=ci_name,
            )
            stopping_stamp = phase_stamps.get("Stopping", "")
            stopped_stamp = phase_stamps.get("Stopped", "")
            if stopping_stamp:
                stopped_at = parse_time(stopping_stamp)
            elif stopped_stamp:
                stopped_at = parse_time(stopped_stamp)
            else:
                stopped_at = fulfillment_stopped_at

        # The stop reaches metering through several steps: operator feedback, a
        # fulfillment status change, the event topic, the fold, and a round. A round
        # that runs before the stop is folded still sends a full interval, and the
        # real final partial interval can land several rounds later. The wait keeps
        # polling while the net end is below the recorded stop, so a late piece only
        # delays the anchor; its quiet window starts once the end reaches it.
        final_to = metering.wait_for_billing_end(
            uuid, deletion=stopped_at, timeout=BILLING_END_TIMEOUT, resource_kind=WaitResourceKind.COMPUTE_INSTANCE
        )

        # The net billing ends at the recorded stop, not at the round that
        # observed it: a round that ran before the stop was folded sends a full
        # interval and the negative correction that follows cancels its tail, so
        # the check is on net usage per dimension, not on the raw interval end.
        # A full second of tolerance covers the whole-second CR stamps.
        poll_until(
            fn=lambda: net_usage_past_by_dimension(metering.get_all_events(HEARTBEAT_TYPE, uuid), past=stopped_at),
            until=lambda nets: all(abs(net) <= 1 for net in nets.values()),
            retries=HEARTBEAT_TIMEOUT // 10,
            delay=10,
            description=f"net billing of {uuid} to end at the stop at {stopped_at}",
            resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
            resource_id=uuid,
        )

        # Past the final interval nothing more arrives: the meter stopped.
        metering.assert_no_events(HEARTBEAT_TYPE, resource_id=uuid, since=final_to.isoformat(), within=90)
    finally:
        _delete_vm(cli, grpc, k8s_hub_client, uuid=uuid, ci_name=ci_name)


@pytest.mark.metering
def test_metering_resize_splits_dimensions(
    cli: OsacCLI,
    grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    vm_template: str,
    metering_network_attachment: dict[str, object],
    metering: MeteringCollector,
    metering_project: str,
    small_resize_instance_type: str,
    medium_instance_type: str,
) -> None:
    """A resize splits usage across the two instance_type dimensions.

    The old meter stops at the transition, the new one starts there, the two
    never overlap, and the gap between them is exactly the restart: the VM
    bills nothing while STOPPING, STOPPED, or STARTING.
    """
    old_type = small_resize_instance_type
    new_type = medium_instance_type
    uuid: str | None = None
    ci_name: str | None = None
    try:
        uuid = _create_vm(
            cli,
            vm_template=vm_template,
            network_attachment=metering_network_attachment,
            instance_type=old_type,
            project=metering_project,
        )
        ci_name = _wait_for_running_vm(k8s_hub_client, uuid=uuid)
        metering.heartbeat_with_dimensions(
            uuid,
            {"instance_type": old_type},
            timeout=HEARTBEAT_TIMEOUT,
            resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
        )

        # Resize and restart, so the running instance type actually changes: the
        # billing dimension follows the type the VM runs, not the request.
        update = grpc.update_compute_instance_instance_type(ci_id=uuid, instance_type=new_type)
        assert update.get("warnings", []) == []
        poll_until(
            fn=lambda: k8s_hub_client.get_compute_instance_condition_status(
                name=ci_name, condition_type="RestartRequired", checked=False
            ),
            until=lambda status: status == "True",
            retries=60,
            delay=5,
            description=f"{ci_name} RestartRequired after resize",
            resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
            resource_id=ci_name,
        )
        previous_restart = k8s_hub_client.get_compute_instance_last_restarted_at(name=ci_name)
        restart_requested = datetime.now(tz=UTC)
        restart_ts = restart_requested.replace(microsecond=0).strftime("%Y-%m-%dT%H:%M:%SZ")
        grpc.update_restart(uuid=uuid, template=vm_template, timestamp=restart_ts)
        # Read the VM's state timeline through the API while it restarts: the
        # non-billable window opens when the phase first leaves Running.
        window_start = _observe_phase_leaves_running(k8s_hub_client, name=ci_name) or restart_requested
        wait_for_restart(k8s=k8s_hub_client, name=ci_name, initial=previous_restart, restart_ts=restart_ts)
        wait_for_running(k8s=k8s_hub_client, name=ci_name)
        poll_until(
            fn=lambda: k8s_hub_client.get_compute_instance_condition_status(
                name=ci_name, condition_type="RestartRequired", checked=False
            ),
            until=lambda status: status == "False",
            retries=60,
            delay=5,
            description=f"{ci_name} RestartRequired cleared after restart",
            resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
            resource_id=ci_name,
        )
        running_observed = datetime.now(tz=UTC)

        # The new meter starts: a heartbeat with the new dimension arrives.
        metering.heartbeat_with_dimensions(
            uuid, {"instance_type": new_type}, resource_kind=WaitResourceKind.COMPUTE_INSTANCE
        )

        def split_intervals() -> tuple[list, list]:
            events = metering.get_all_events(HEARTBEAT_TYPE, uuid)
            old = [e for e in events if e["data"]["billing_dimensions"].get("instance_type") == old_type]
            new = [e for e in events if e["data"]["billing_dimensions"].get("instance_type") == new_type]
            return net_intervals(old), net_intervals(new)

        # The old meter's tail correction is a separate event from the new
        # meter's first heartbeat and can arrive a round later: poll until the
        # nets are disjoint before asserting on them.
        old_intervals, new_intervals = poll_until(
            fn=split_intervals,
            until=lambda split: (
                bool(split[0])
                and bool(split[1])
                and max(to for _, to, _ in split[0]) <= min(start for start, _, _ in split[1])
            ),
            retries=HEARTBEAT_TIMEOUT // 10,
            delay=10,
            description=f"old meter of {uuid} to end before the new meter starts",
            resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
            resource_id=uuid,
        )
        assert old_intervals, "no heartbeat arrived on the old instance_type meter"
        assert new_intervals, "no heartbeat arrived on the new instance_type meter"

        # Each meter's own net intervals stay contiguous: nothing within one
        # meter's billing is lost or billed twice. A round that ran before the
        # resize was folded bills the old type past the transition and its
        # correction cancels the tail, so the raw intervals would look
        # noncontiguous and overlapping; the net does not.
        for label, intervals in (("old", old_intervals), ("new", new_intervals)):
            for previous, following in itertools.pairwise(intervals):
                assert following[0] == previous[1], (
                    f"the {label} meter's heartbeats are not contiguous: "
                    f"{previous[1].isoformat()} then {following[0].isoformat()}"
                )

        # Disjoint meters: everything the old meter billed ends before the new
        # meter's first interval starts, so no second is billed twice.
        old_end = max(to for _, to, _ in old_intervals)
        new_start = min(start for start, _, _ in new_intervals)
        assert old_end <= new_start, (
            f"the meters overlap: old meter billed until {old_end.isoformat()}, "
            f"new meter started at {new_start.isoformat()}"
        )

        # The gap between the meters is the restart, and only the restart: the
        # old meter billed until the restart actually stopped the VM, and the
        # whole gap fits inside the observed stop-to-running window, within
        # which the VM was STOPPING, STOPPED, or STARTING and billed nothing.
        assert old_end >= restart_requested, (
            f"the old meter stopped billing at {old_end.isoformat()}, before the restart was "
            f"requested at {restart_requested.isoformat()}: running time went unbilled"
        )
        gap = new_start - old_end
        window = running_observed - window_start
        assert gap <= window, (
            f"the billing gap {gap} between the meters exceeds the observed non-billable "
            f"window {window} ({window_start.isoformat()}..{running_observed.isoformat()}): "
            f"billable running time went unbilled"
        )

        # The old meter stopped: after the new meter's heartbeat, no further old
        # dimension heartbeats arrive within a full round past the split.
        time.sleep(90)
        events = metering.get_all_events(HEARTBEAT_TYPE, uuid)
        old_after = net_intervals(
            [event for event in events if event["data"]["billing_dimensions"].get("instance_type") == old_type]
        )
        assert all(to <= new_start for _, to, _ in old_after), (
            f"the old meter billed past the resize: net usage past {new_start.isoformat()}"
        )
    finally:
        if uuid is not None:
            with contextlib.suppress(Exception):
                _delete_vm(cli, grpc, k8s_hub_client, uuid=uuid, ci_name=ci_name)


def _observe_phase_leaves_running(k8s: K8sClient, *, name: str) -> datetime | None:
    """Sample the ComputeInstance phase until it first leaves Running.

    Returns the observation time, or None when the phase never left Running
    within the bounded window: a fast restart can slip between samples, and
    callers fall back to the restart request time.
    """
    deadline = time.monotonic() + 180
    while time.monotonic() < deadline:
        phase = k8s.get_compute_instance_phase(name=name, checked=False)
        if phase and phase != "Running":
            return datetime.now(tz=UTC)
        time.sleep(5)
    return None


@pytest.mark.metering
def test_metering_delete_ends_billing(
    cli: OsacCLI,
    grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    vm_template: str,
    metering_network_attachment: dict[str, object],
    metering: MeteringCollector,
    metering_project: str,
) -> None:
    """Deleting the VM bills the final partial interval exactly once, then stops.

    The billed life is internally consistent and complete: the typed heartbeats
    collapse into contiguous net intervals whose quantities equal their exact
    lengths, the last interval reaches the billing stop (the fulfillment DELETING
    transition, so the final partial interval is billed, not dropped), and
    nothing bills past it.
    """
    uuid = _create_vm(
        cli, vm_template=vm_template, network_attachment=metering_network_attachment, project=metering_project
    )
    ci_name: str | None = None
    try:
        ci_name = _wait_for_running_vm(k8s_hub_client, uuid=uuid)
        # Anchor on a heartbeat that carries the running instance type: early
        # heartbeats legitimately lack it until the fact lands.
        heartbeat = metering.heartbeat_with_dimensions(
            uuid,
            {"instance_type": cli.default_instance_type},
            timeout=HEARTBEAT_TIMEOUT,
            resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
        )
        metering.verify_event(heartbeat, resource_id=uuid)
        running_since, _, _ = usage_interval(heartbeat)

        billing_stop = _delete_vm(cli, grpc, k8s_hub_client, uuid=uuid, ci_name=ci_name, observe_stop=True)
        assert billing_stop is not None, "the VM's DELETING transition was not read before its record was archived"

        # A round skips its tick while the fold lags the event topic, so the final
        # partial piece can land several rounds after the billing stop. A round that
        # ticked before the stop was folded also sends a full interval whose
        # negative correction lands later. The wait keeps polling while the net end
        # is below the billing stop, so a late piece only delays the anchor; its
        # quiet window starts once the end reaches it.
        final_to = metering.wait_for_billing_end(
            uuid, deletion=billing_stop, timeout=BILLING_END_TIMEOUT, resource_kind=WaitResourceKind.COMPUTE_INSTANCE
        )

        # The billed life is exact: the typed heartbeats collapse into contiguous
        # net intervals, each billing exactly its length in seconds, so the total
        # equals the span from the first typed interval to the final one.
        typed = [
            event
            for event in metering.get_all_events(HEARTBEAT_TYPE, uuid)
            if event["data"]["billing_dimensions"].get("instance_type")
        ]
        net = net_intervals(typed)
        assert net, f"no typed heartbeats of {uuid} to assert the billed life on"
        for start, end, quantity in net:
            assert quantity == interval_seconds(start, end), (
                f"net interval {start}..{end} bills {quantity}, not its exact length"
            )
        for (_, previous_end, _), (start, _, _) in itertools.pairwise(net):
            assert start == previous_end, f"billed intervals are not contiguous: {previous_end} then {start}"
        billed_total = sum((quantity for _, _, quantity in net), Decimal(0))
        assert billed_total == interval_seconds(net[0][0], net[-1][1]), (
            f"the billed total {billed_total} does not equal the billed span {interval_seconds(net[0][0], net[-1][1])}"
        )
        assert net[-1][1] >= billing_stop - CR_STAMP_TOLERANCE, (
            f"the final interval ends at {net[-1][1]}, before the billing stop "
            f"at {billing_stop}: the partial final interval was dropped"
        )
        assert net[0][0] <= running_since, (
            f"billing starts at {net[0][0]}, after the first typed heartbeat at "
            f"{running_since}: the start of the billed life was dropped"
        )

        # Nothing bills past the billing stop: the final interval ends at that
        # instant, so the net usage past it is zero.
        poll_until(
            fn=lambda: net_usage_past_by_dimension(metering.get_all_events(HEARTBEAT_TYPE, uuid), past=billing_stop),
            until=lambda nets: all(abs(net) <= 1 for net in nets.values()),
            retries=HEARTBEAT_TIMEOUT // 10,
            delay=10,
            description=f"net billing of {uuid} to end at the billing stop",
            resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
            resource_id=uuid,
        )

        # Past the final interval nothing more arrives: the meter stopped.
        metering.assert_no_events(HEARTBEAT_TYPE, resource_id=uuid, since=final_to.isoformat(), within=120)
    except BaseException:
        with contextlib.suppress(Exception):
            _delete_vm(cli, grpc, k8s_hub_client, uuid=uuid, ci_name=ci_name)
        raise


def _spec_billing_id(spec: dict[str, Any]) -> str | None:
    """Read the billing id under the camelCase name grpcurl returns."""
    value = spec.get("externalBillingId")
    if value is None or value == "":
        return None
    return str(value)


def _tenant_object(private_grpc: GRPCClient, name: str) -> dict[str, Any]:
    tenant_id = private_grpc.find_tenant_id(name=name)
    assert tenant_id, f"private tenant {name} is missing"
    return private_grpc.call(service=f"{PRIVATE_API}.Tenants/Get", data={"id": tenant_id})["object"]


def _set_manual_external_billing_id(
    private_grpc: GRPCClient, tenant: dict[str, Any], billing_id: str | None
) -> dict[str, Any]:
    """Set or clear only the tenant's billing id by hand.

    The API accepts this write only while the tenant has no assignment. The
    update mask limits the write to that field, so domains, the break-glass
    secret reference and the finalizers stay as stored. A whole-object write
    would carry the finalizers read earlier, and the server rejects it with
    Aborted if a controller has changed them since.
    """
    spec = {} if billing_id is None else {"externalBillingId": billing_id}
    return private_grpc.call(
        service=f"{PRIVATE_API}.Tenants/Update",
        data={"object": {"id": tenant["id"], "spec": spec}, "updateMask": {"paths": ["spec.external_billing_id"]}},
    )["object"]


def _token_digest(token: str | None) -> str:
    """Digest an attribution token for messages, so failure output never prints the live token."""
    if token is None:
        return "none"
    return hashlib.sha256(token.encode()).hexdigest()[:12]


def _linkable_billing_accounts(private_grpc: GRPCClient) -> tuple[dict[str, Any], dict[str, Any]]:
    """Two unbound ACTIVE accounts whose attribution tokens are unique across the inventory."""
    provider = private_grpc.call(service=f"{PRIVATE_API}.BillingProviderStatuses/Get")["object"]
    if provider.get("state") != "BILLING_PROVIDER_STATE_AVAILABLE":
        pytest.skip(f"Prerequisite state missing: billing provider is {provider.get('state')}")
    current = private_grpc.list_with_filter(
        service=f"{PRIVATE_API}.TenantBillingAssignments/List", filter_expr="!has(this.status.effective_to_timestamp)"
    )
    bound = {item["spec"]["billingAccount"]["id"] for item in current}
    accounts = private_grpc.list_with_filter(service=f"{PRIVATE_API}.BillingAccounts/List", filter_expr="")
    # A shared token cannot name one account, and linking it fails as ambiguous:
    # only tokens unique across every account, in any state, identify one.
    token_counts = Counter(
        account["status"]["externalBillingAccountId"]
        for account in accounts
        if account.get("status", {}).get("externalBillingAccountId")
    )
    candidates = [
        account
        for account in accounts
        if account.get("status", {}).get("state") == "BILLING_ACCOUNT_STATE_ACTIVE"
        and account.get("status", {}).get("externalBillingAccountId")
        and token_counts[account["status"]["externalBillingAccountId"]] == 1
        and account["id"] not in bound
    ]
    if len(candidates) < 2:
        pytest.skip(
            f"Prerequisite state missing: needs two unbound ACTIVE billing accounts with distinct "
            f"attribution tokens, found {len(candidates)}"
        )
    return candidates[0], candidates[1]


def _assign_billing_account(
    private_grpc: GRPCClient, tenant: dict[str, Any], account: dict[str, Any], current: dict[str, Any] | None = None
) -> dict[str, Any]:
    """Link the tenant to the account, or move its current assignment to it, and return the assignment.

    Create and Update validate the provider-side match before they persist, so
    an assignment that is not CONNECTED means the account cannot serve the tenant.
    """
    spec = {"billing_account": {"id": account["id"]}}
    if current is None:
        response = private_grpc.call(
            service=f"{PRIVATE_API}.TenantBillingAssignments/Create",
            data={"object": {"metadata": {"name": unique_name("e2e-billing"), "tenant": tenant["id"]}, "spec": spec}},
        )
    else:
        response = private_grpc.call(
            service=f"{PRIVATE_API}.TenantBillingAssignments/Update",
            data={
                "object": {
                    "id": current["id"],
                    "metadata": {"name": current["metadata"]["name"], "tenant": tenant["id"]},
                    "spec": spec,
                },
                "updateMask": {"paths": ["spec.billing_account"]},
            },
        )
    assignment: dict[str, Any] = response["object"]
    status = assignment.get("status", {})
    state = status.get("connectionState")
    assert state == "TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_CONNECTED", (
        f"assignment of tenant {tenant['id']} to account {account['id']} is {state!r}, want CONNECTED: "
        f"{status.get('message', '')}"
    )
    return assignment


def _accounts_by_event_id(metering: MeteringCollector, resource_id: str) -> dict[str, str | None]:
    return {
        event["id"]: billing_account_id(event)
        for event in metering.get_all_events(HEARTBEAT_TYPE, resource_id)
        if event.get("id")
    }


def _wait_for_billing_account(
    metering: MeteringCollector,
    resource_id: str,
    account: str | None,
    *,
    excluding: set[str],
    timeout: int = HEARTBEAT_TIMEOUT,
) -> dict[str, Any]:
    """The first heartbeat of the resource whose billing account matches, skipping known ids."""

    def find() -> dict[str, Any] | None:
        for event in metering.get_all_events(HEARTBEAT_TYPE, resource_id):
            event_id = event.get("id", "")
            if event_id in excluding:
                continue
            if billing_account_id(event) == account:
                return event
        return None

    return poll_until(
        fn=find,
        until=lambda event: event is not None,
        retries=timeout // 10,
        delay=10,
        description=f"heartbeat of {resource_id} with external_billing_account_id digest {_token_digest(account)}",
        resource_kind=WaitResourceKind.HEARTBEAT,
        resource_id=resource_id,
    )


@pytest.mark.metering
def test_metering_external_billing_account_on_heartbeats(
    private_grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    vm_template: str,
    metering: MeteringCollector,
    fulfillment_address: str,
    namespace: str,
    keycloak_url: str,
    keycloak_realm: str,
    keycloak_client_id: str,
    keycloak_admin_password: str,
    jwt_password: str,
    networking_provisioning_enabled: bool,
    default_instance_type: str,
    default_disk_image: str,
    default_storage_tier: str,
) -> None:
    """Heartbeats carry ``external_billing_account_id`` only for a CONNECTED assignment to an ACTIVE account.

    The test creates a fresh tenant and JWT user, then links that tenant through
    the billing account and tenant assignment API. Four paths:

    - no link: a tenant without an assignment publishes heartbeats that omit ``external_billing_account_id``
    - manual value: a billing id set by hand on the unlinked tenant is not sent
    - linked: a CONNECTED assignment puts the account's token on later heartbeats
    - reassigned: moving to another account changes later heartbeats; earlier ones stay

    Tenant deletion closes the final assignment while retaining its billing
    history, so every run can use a new tenant.
    """
    first, second = _linkable_billing_accounts(private_grpc)
    first_token: str = first["status"]["externalBillingAccountId"]
    second_token: str = second["status"]["externalBillingAccountId"]

    tenant_name = unique_name("e2e-metering-billing-tenant")
    username = unique_name("e2e-metering-billing-user")
    metering.with_tenant(tenant_name)

    tenant_id: str | None = None
    original: dict[str, Any] | None = None
    tenant_grpc: GRPCClient | None = None
    tenant_cli: OsacCLI | None = None
    keycloak_user_may_exist = False
    uuid: str | None = None
    ci_name: str | None = None
    assignment: dict[str, Any] | None = None
    try:
        private_grpc.ensure_tenant(name=tenant_name)
        tenant_id = poll_until(
            fn=lambda: private_grpc.find_tenant_id(name=tenant_name),
            until=bool,
            retries=24,
            delay=2,
            description=f"private tenant {tenant_name}",
            resource_kind=WaitResourceKind.TENANT,
            resource_id=tenant_name,
        )
        original = private_grpc.call(service=f"{PRIVATE_API}.Tenants/Get", data={"id": tenant_id})["object"]
        wait_for_tenant_default_networking_ready(
            grpc=private_grpc,
            tenant_name=tenant_name,
            expected_reasons=None if networking_provisioning_enabled else {"ProvisioningDisabled"},
        )

        admin_token = get_admin_token(keycloak_url=keycloak_url, username="admin", password=keycloak_admin_password)
        org_id = wait_for_organization(
            keycloak_url=keycloak_url, admin_token=admin_token, org_name=tenant_name, timeout_seconds=120
        )
        keycloak_user_may_exist = True
        provision_organization_password_user(
            keycloak_url=keycloak_url,
            admin_token=admin_token,
            org_id=org_id,
            org_name=tenant_name,
            username=username,
            password=jwt_password,
        )

        tenant_grpc = GRPCClient(
            address=fulfillment_address,
            token_factory=lambda: get_jwt(
                keycloak_url=keycloak_url,
                realm=keycloak_realm,
                client_id=keycloak_client_id,
                username=username,
                password=jwt_password,
            ),
        )
        token_url = f"{keycloak_url.rstrip('/')}/realms/{keycloak_realm}/protocol/openid-connect/token"
        token_script = (
            f"curl -sk -X POST {shlex.quote(token_url)}"
            f" -d grant_type=password -d client_id={shlex.quote(keycloak_client_id)}"
            f" -d username={shlex.quote(username)} -d password={shlex.quote(jwt_password)}"
            " -d 'scope=openid organization'"
            " | python3 -c \"import sys,json;print(json.load(sys.stdin)['access_token'])\""
        )
        tenant_cli = OsacCLI(
            binary=env("OSAC_CLI_PATH", "osac"),
            address=f"https://{fulfillment_address.rsplit(':', 1)[0]}",
            token_script=token_script,
            namespace=namespace,
            default_instance_type=default_instance_type,
            default_disk_image=default_disk_image,
            default_storage_tier=default_storage_tier,
        )

        subnet_ids: list[str] = poll_until(
            fn=tenant_grpc.list_subnet_ids,
            until=lambda ids: len(ids) > 0,
            retries=60,
            delay=2,
            description=f"default subnet for {tenant_name}",
            retry_on_error=True,
            resource_kind=WaitResourceKind.TENANT,
            resource_id=tenant_name,
        )
        for subnet_id in subnet_ids:
            wait_for_grpc_subnet_ready(grpc=tenant_grpc, subnet_id=subnet_id)
        security_group_ids: list[str] = poll_until(
            fn=tenant_grpc.list_security_group_ids,
            until=lambda ids: len(ids) > 0,
            retries=60,
            delay=2,
            description=f"default security group for {tenant_name}",
            retry_on_error=True,
            resource_kind=WaitResourceKind.TENANT,
            resource_id=tenant_name,
        )
        for sg_id in security_group_ids:
            wait_for_grpc_security_group_ready(grpc=tenant_grpc, sg_id=sg_id)

        network_attachment: dict[str, object] = {"subnet": subnet_ids[0], "security_groups": security_group_ids}
        assert original is not None and tenant_cli is not None and tenant_grpc is not None

        uuid = _create_vm(tenant_cli, vm_template=vm_template, network_attachment=network_attachment)
        ci_name = _wait_for_running_vm(k8s_hub_client, uuid=uuid)
        omitted = metering.heartbeat_with_dimensions(
            uuid,
            {"instance_type": tenant_cli.default_instance_type},
            timeout=HEARTBEAT_TIMEOUT,
            resource_kind=WaitResourceKind.HEARTBEAT,
        )
        metering.verify_event(omitted, resource_id=uuid)
        assert billing_account_id(omitted) is None, (
            f"heartbeat named billing account digest {_token_digest(billing_account_id(omitted))} "
            "before the tenant had one"
        )

        seen = _accounts_by_event_id(metering, uuid)
        _set_manual_external_billing_id(private_grpc, original, MANUAL_BILLING_ID)
        stored = _spec_billing_id(_tenant_object(private_grpc, tenant_name).get("spec") or {})
        assert stored == MANUAL_BILLING_ID, f"private Get returned billing id {stored!r}, want {MANUAL_BILLING_ID!r}"
        manual = _wait_for_billing_account(metering, uuid, None, excluding=set(seen))
        metering.verify_event(manual, resource_id=uuid)
        assert billing_account_id(manual) is None, (
            f"heartbeat named billing account digest {_token_digest(billing_account_id(manual))} "
            "for a tenant with no assignment"
        )

        seen = _accounts_by_event_id(metering, uuid)
        assignment = _assign_billing_account(private_grpc, original, first)
        present = _wait_for_billing_account(metering, uuid, first_token, excluding=set(seen))
        metering.verify_event(present, resource_id=uuid)
        assert _token_digest(billing_account_id(present)) == _token_digest(first_token), (
            "heartbeat did not name the first assigned billing account"
        )

        published = _accounts_by_event_id(metering, uuid)
        assignment = _assign_billing_account(private_grpc, original, second, current=assignment)
        changed = _wait_for_billing_account(metering, uuid, second_token, excluding=set(published))
        metering.verify_event(changed, resource_id=uuid)
        assert _token_digest(billing_account_id(changed)) == _token_digest(second_token), (
            "heartbeat did not name the reassigned billing account"
        )

        still = _accounts_by_event_id(metering, uuid)
        for event_id, account in published.items():
            assert still.get(event_id) == account, (
                f"heartbeat {event_id} changed from digest {_token_digest(account)} "
                f"to digest {_token_digest(still.get(event_id))} "
                "after the tenant was reassigned"
            )
    finally:
        try:
            if assignment is None and original is not None:
                _set_manual_external_billing_id(private_grpc, original, _spec_billing_id(original.get("spec") or {}))
        finally:
            vm_removed = uuid is None
            try:
                if uuid is not None:
                    assert tenant_cli is not None and tenant_grpc is not None
                    _delete_vm(tenant_cli, tenant_grpc, k8s_hub_client, uuid=uuid, ci_name=ci_name)
                    vm_removed = True
            finally:
                if tenant_cli is not None:
                    tenant_cli.close()
                try:
                    if keycloak_user_may_exist:
                        cleanup_admin_token = get_admin_token(
                            keycloak_url=keycloak_url, username="admin", password=keycloak_admin_password
                        )
                        delete_user_by_username(
                            keycloak_url=keycloak_url, admin_token=cleanup_admin_token, username=username
                        )
                finally:
                    if tenant_id is not None and vm_removed:
                        private_grpc.call(service=f"{PRIVATE_API}.Tenants/Delete", data={"id": tenant_id})
                        wait_for_tenant_deletion(k8s=k8s_hub_client, name=tenant_name)
