from __future__ import annotations

import base64
import ipaddress
import json
import logging
import os
import re
import subprocess
import tempfile
import time
from collections.abc import Callable, Iterator
from contextlib import contextmanager
from dataclasses import dataclass
from typing import Any
from uuid import uuid4

import pytest

from tests.e2e.caas.readiness_diagnostics import snapshot_cluster_readiness
from tests.e2e.core.grpc_client import PRIVATE_API, GRPCClient, host_quota_dimension
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import CommandTimedOut, StuckState, poll_until, run_unchecked
from tests.e2e.core.sanitize import sanitize_obj, sanitize_text
from tests.e2e.core.wait_kinds import WaitResourceKind

logger = logging.getLogger(__name__)

_POOL_READY_STATE = "EXTERNAL_IP_POOL_STATE_READY"
_SUBNET_READY_STATE = "SUBNET_STATE_READY"
_VIRTUAL_NETWORK_READY_STATE = "VIRTUAL_NETWORK_STATE_READY"
_SECURITY_GROUP_READY_STATE = "SECURITY_GROUP_STATE_READY"
# grpcurl adds 64 to gRPC status codes when exiting after a failed RPC.
_GRPCURL_NOT_FOUND_EXIT_CODE = 64 + 5
_BMI_RUNNING_RETRIES = 180
_BMI_RUNNING_DELAY = 10
# Initial check plus thirty retries: fifteen minutes of scheduled waits after
# hub Ready. Guests settle slowly on shared lab hardware, and an operator that
# degrades late (insights reports only after five failed uploads) must still be
# attributed to the operator rather than to a generic timeout.
_WORKLOAD_HEALTH_RETRIES = 31
_WORKLOAD_HEALTH_DELAY = 30
# Every ClusterOperator the guest reports must satisfy all of these.
_CLUSTER_OPERATOR_CONDITIONS = {"Available": "True", "Progressing": "False", "Degraded": "False"}
# Node provider IDs come from CAP-Agent, which sets them when the Agent finishes
# installing, so they are observable before ClusterOperator health settles.
_AGENT_PROVIDER_ID_PREFIX = "agent://"
_NODE_PROVIDER_ID_RETRIES = 11
_NODE_PROVIDER_ID_DELAY = 30
# CVO bubbles its conditions up to the HostedCluster, and a fresh one reports the
# install as failing and progressing, so allow it to settle before asserting.
_HOSTED_CLUSTER_VERSION_RETRIES = 21
_HOSTED_CLUSTER_VERSION_DELAY = 30
# CVO's own view of the install, as HyperShift splits it across two resources:
# the HostedCluster gains Succeeding but never records Failing, which only the
# HostedControlPlane publishes. Both are read, since neither alone is complete.
_HOSTED_CLUSTER_VERSION_CONDITIONS = {
    "ClusterVersionSucceeding": "True",
    "ClusterVersionAvailable": "True",
    "ClusterVersionProgressing": "False",
}
_HOSTED_CONTROL_PLANE_VERSION_CONDITIONS = {"ClusterVersionFailing": "False"}
# Bring-up happens in long, mostly silent steps: Agents register, install, then
# the workers join. Each step gets its own budget and its own log line so a run
# reads as named phases instead of undifferentiated polling. Assisted Service
# assigns a worker's host during installation, so registration alone is not
# binding progress and the install state is the only evidence a run is moving.
_WORKER_AGENT_RETRIES = 61
_WORKER_AGENT_DELAY = 10
# 2026-12-01: widened for the parallel vcluster lab (9 concurrent runs).
# The hosted control plane, external-access DNS and agent install chain
# measured ~27 min under that load (control plane 38 pods + AAP queue
# serialization); the single-run budget of ~20 min timed out healthy
# orders. 300 retries x 10s ~= 50 min.
_WORKER_INSTALL_RETRIES = 300
_WORKER_INSTALL_DELAY = 10
_WORKER_AGGREGATE_RETRIES = 120
_WORKER_AGGREGATE_DELAY = 10
# 2026-12-04: the VM operation budgets were widened ~1.5x for the loaded
# 9-slot vcluster lab (up to 3-4 vmaas suites x 4 pytest workers at once).
# Under that load healthy-but-slow operations landed just past the previous
# budgets and failed their waits: VM Running ~955s (budget was ~900s), VM
# deletion ~715-763s and VM Provisioned ~676s (both budgets were ~600s).
# Only these three VM budgets move; unrelated waits keep their values.
_VM_PROVISIONED_RETRIES = 180
_VM_RUNNING_RETRIES = 135
_VM_DELETION_RETRIES = 180
# Stall diagnostics run only on an already-failing test, so every one of
# their reads carries this short timeout instead of run()'s default.
_STALL_READ_TIMEOUT_S = 15


def unique_name(prefix: str) -> str:
    return f"{prefix}-{uuid4().hex[:8]}"


def fulfillment_users_for_username(
    grpc: GRPCClient, *, username: str, limit: int | None = None
) -> list[dict[str, Any]]:
    """List Fulfillment users matching an exact username."""
    data: dict[str, Any] = {"filter": f"this.spec.username == {json.dumps(username)}"}
    if limit is not None:
        data["limit"] = limit
    response = grpc.call(service=f"{PRIVATE_API}.Users/List", data=data)
    users = []
    for item in response.get("items") or []:
        if not isinstance(item, dict):
            continue
        user = item.get("object", item)
        spec = user.get("spec") if isinstance(user, dict) else None
        if isinstance(spec, dict) and spec.get("username") == username:
            users.append(user)
    return users


def get_bmi_instance_type_from_template(grpc: GRPCClient, *, template_name: str) -> str | None:
    response = grpc.call(
        service=f"{PRIVATE_API}.BareMetalInstanceTemplates/List",
        data={"filter": f'this.metadata.name == "{template_name}"'},
    )
    template = next(
        (item for item in response.get("items", []) if item.get("metadata", {}).get("name") == template_name), None
    )
    if template is None:
        raise RuntimeError(f"BareMetalInstanceTemplate {template_name!r} was not found")

    instance_type_ref = template.get("instance_type") or template.get("instanceType")
    if instance_type_ref is None:
        return None
    if not isinstance(instance_type_ref, dict):
        raise RuntimeError(f"BareMetalInstanceTemplate {template_name!r} has an invalid instance_type reference")

    instance_type_name = instance_type_ref.get("name")
    if isinstance(instance_type_name, str) and instance_type_name:
        return instance_type_name

    instance_type_id = instance_type_ref.get("id")
    if not isinstance(instance_type_id, str) or not instance_type_id:
        raise RuntimeError(
            f"BareMetalInstanceTemplate {template_name!r} has an instance_type reference without a name or id"
        )

    type_response = grpc.call(service=f"{PRIVATE_API}.BareMetalInstanceTypes/Get", data={"id": instance_type_id})
    instance_type_name = type_response.get("object", {}).get("metadata", {}).get("name")
    if not isinstance(instance_type_name, str) or not instance_type_name:
        raise RuntimeError(f"BareMetalInstanceType {instance_type_id!r} has no metadata.name")
    return instance_type_name


def bmi_instance_type_for_tests(
    grpc: GRPCClient, *, template_name: str, configured: str, host_selector: dict[str, str] | None = None
) -> Iterator[str]:
    """Yield a quotable BareMetalInstanceType name for BMaaS tests.

    Every path sets the dimension's quota default: a BMI of the type counts
    against bare_metal.instances.<name>, and quota is enforced in the request
    path, so the tenant's first BMI of the type is refused without a default.
    """
    if configured:
        grpc.set_quota_default(dimension=host_quota_dimension(configured))
        yield configured
        return

    from_template = get_bmi_instance_type_from_template(grpc, template_name=template_name)
    if from_template:
        grpc.set_quota_default(dimension=host_quota_dimension(from_template))
        yield from_template
        return

    name = unique_name("e2e-bmi-type")
    # The created path sets its default inside create_baremetal_instance_type.
    type_id = grpc.create_baremetal_instance_type(name=name, host_label_selector=host_selector, fabric_port="data-0")
    try:
        yield name
    finally:
        grpc.delete_baremetal_instance_type(type_id=type_id)


def allocate_worker_subnet(prefix: int = 24) -> ipaddress.IPv4Network:
    """Allocate a non-overlapping subnet for the current pytest-xdist worker."""
    worker_id = os.environ.get("PYTEST_XDIST_WORKER", "gw0")
    worker_num = int(worker_id.removeprefix("gw")) if worker_id.startswith("gw") else 0

    if not hasattr(allocate_worker_subnet, "_counters"):
        allocate_worker_subnet._counters = {}

    counter = allocate_worker_subnet._counters.get(prefix, 0)
    allocate_worker_subnet._counters[prefix] = counter + 1

    if prefix == 24:
        if worker_num >= 4:
            raise RuntimeError(f"Worker {worker_id} is outside the reserved /24 address space")
        if counter >= 32:
            raise RuntimeError(f"Worker {worker_id} exhausted /24 address space (counter={counter})")
        return ipaddress.IPv4Network(f"172.27.{worker_num * 32 + counter}.0/24")

    if prefix == 30:
        third_octet = 128 + worker_num * 32 + (counter // 64)
        if third_octet > 255:
            raise RuntimeError(f"Worker {worker_id} exhausted /30 address space (counter={counter})")
        return ipaddress.IPv4Network(f"172.27.{third_octet}.{(counter % 64) * 4}/30")

    raise NotImplementedError(f"Prefix /{prefix} not supported")


def grpc_error_message(exc: subprocess.CalledProcessError) -> str:
    combined = (exc.stderr or "") + (exc.stdout or "")
    match = re.search(r"Message:\s*(.+)", combined)
    return match.group(1).strip() if match else ""


def assert_grpc_rejected(exc_info: pytest.ExceptionInfo[subprocess.CalledProcessError], code: str) -> None:
    exc = exc_info.value
    combined: str = (exc.stderr or "") + (exc.stdout or "")
    assert re.search(rf"Code:\s*{code}", combined), f"Expected gRPC {code}, got: {combined.strip()}"


def assert_grpc_method_unavailable(
    exc_info: pytest.ExceptionInfo[subprocess.CalledProcessError], *, service: str, method: str
) -> None:
    """Assert that grpcurl cannot invoke a method absent from a public service descriptor."""
    exc = exc_info.value
    combined: str = (exc.stderr or "") + (exc.stdout or "")
    descriptor_error = f'service "{service}" does not include a method named "{method}"'
    assert descriptor_error in combined, f"Expected {service}/{method} to be unavailable, got: {combined.strip()}"


def assert_grpc_field_violation(
    exc_info: pytest.ExceptionInfo[subprocess.CalledProcessError], *, field_path: str
) -> None:
    assert_grpc_rejected(exc_info, "InvalidArgument")
    exc = exc_info.value
    combined: str = (exc.stderr or "") + (exc.stdout or "")
    assert field_path in combined, (
        f"Expected FieldViolation containing '{field_path}' in error output, got: {combined.strip()}"
    )


def wait_for_cr(*, k8s: K8sClient, uuid: str) -> str:
    return poll_until(
        fn=lambda: k8s.get_compute_instance_name(uuid=uuid, checked=False),
        until=lambda v: v != "",
        retries=30,
        delay=2,
        description=f"CR for {uuid} to appear",
        resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
        resource_id=uuid,
    )


def wait_for_provision(*, k8s: K8sClient, name: str) -> None:
    poll_until(
        fn=lambda: k8s.get_compute_instance_condition_status(name=name, condition_type="Provisioned", checked=False),
        until=lambda v: v == "True",
        retries=_VM_PROVISIONED_RETRIES,
        delay=5,
        description=f"{name} Provisioned condition",
        resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
        resource_id=name,
    )


def wait_for_running(*, k8s: K8sClient, name: str) -> None:
    poll_until(
        fn=lambda: k8s.get_compute_instance_phase(name=name, checked=False),
        until=lambda v: v == "Running",
        retries=_VM_RUNNING_RETRIES,
        delay=10,
        description=f"{name} Running",
        resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
        resource_id=name,
    )


def wait_for_vmi_ip(*, k8s: K8sClient, vmi_namespace: str, compute_instance_name: str) -> str:
    return poll_until(
        fn=lambda: k8s.get_vmi_ip(
            vmi_namespace=vmi_namespace, compute_instance_name=compute_instance_name, checked=False
        ),
        until=lambda v: v != "",
        retries=60,
        delay=5,
        description=f"VMI IP for {compute_instance_name} to be set",
        resource_kind=WaitResourceKind.VIRTUAL_MACHINE_INSTANCE,
        resource_id=compute_instance_name,
    )


def wait_for_restart(*, k8s: K8sClient, name: str, initial: str, restart_ts: str) -> None:
    poll_until(
        fn=lambda: k8s.get_compute_instance_last_restarted_at(name=name),
        until=lambda v: v != "" and v != initial and v >= restart_ts,
        retries=30,
        delay=10,
        description=f"{name} lastRestartedAt update",
        resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
        resource_id=name,
    )


def wait_for_new_vmi(*, k8s: K8sClient, vmi_namespace: str, compute_instance_name: str, initial_timestamp: str) -> str:
    return poll_until(
        fn=lambda: k8s.get_vmi_creation_timestamp(
            vmi_namespace=vmi_namespace, compute_instance_name=compute_instance_name
        ),
        until=lambda timestamp: timestamp != "" and timestamp != initial_timestamp,
        retries=60,
        delay=5,
        description=f"{compute_instance_name} VMI recreation",
        retry_on_error=True,
        resource_kind=WaitResourceKind.VIRTUAL_MACHINE_INSTANCE,
        resource_id=compute_instance_name,
    )


def wait_for_deletion(*, k8s: K8sClient, name: str) -> None:
    poll_until(
        fn=lambda: k8s.is_absent(resource="computeinstances.osac.openshift.io", name=name),
        until=lambda v: v is True,
        # Gone only on an exact NotFound; a failed read is retried, never taken as gone.
        retry_on_error=True,
        retries=_VM_DELETION_RETRIES,
        delay=5,
        description=f"{name} deletion",
        resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
        resource_id=name,
    )


def wait_for_grpc_removal(*, grpc: GRPCClient, uuid: str) -> None:
    """Wait for Get on the exact compute instance ID to return NotFound."""

    def instance_is_absent() -> bool:
        try:
            grpc.get_compute_instance(ci_id=uuid)
        except subprocess.CalledProcessError as exc:
            if exc.returncode == _GRPCURL_NOT_FOUND_EXIT_CODE:
                return True
            raise
        return False

    poll_until(
        fn=instance_is_absent,
        until=lambda gone: gone is True,
        retries=30,
        delay=2,
        description=f"ComputeInstance {uuid} API deletion",
        resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
        resource_id=uuid,
    )


def delete_instance_type_if_present(*, grpc: GRPCClient, name: str) -> None:
    """Delete a test InstanceType, tolerating cleanup after an earlier delete."""
    try:
        grpc.delete_instance_type(name=name)
    except subprocess.CalledProcessError as exc:
        output = ((exc.stdout or "") + (exc.stderr or "")).lower()
        if "not found" not in output:
            raise


def wait_for_virtual_network_cr(*, k8s: K8sClient, uuid: str) -> str:
    return poll_until(
        fn=lambda: k8s.get_virtual_network_name(uuid=uuid, checked=False),
        until=lambda v: v != "",
        retries=30,
        delay=2,
        description=f"VirtualNetwork CR for {uuid} to appear",
        resource_kind=WaitResourceKind.VIRTUAL_NETWORK,
        resource_id=uuid,
    )


def wait_for_virtual_network_ready(*, k8s: K8sClient, name: str) -> None:
    poll_until(
        fn=lambda: k8s.get_ready_condition(resource="virtualnetwork", name=name, checked=False),
        until=lambda v: v == "True",
        retries=60,
        delay=5,
        description=f"{name} VirtualNetwork Ready",
        resource_kind=WaitResourceKind.VIRTUAL_NETWORK,
        resource_id=name,
    )


def wait_for_virtual_network_deletion(*, k8s: K8sClient, name: str) -> None:
    poll_until(
        fn=lambda: k8s.is_absent(resource="virtualnetworks.osac.openshift.io", name=name),
        until=lambda v: v is True,
        # Gone only on an exact NotFound; a failed read is retried, never taken as gone.
        retry_on_error=True,
        retries=120,
        delay=5,
        description=f"{name} VirtualNetwork deletion",
        resource_kind=WaitResourceKind.VIRTUAL_NETWORK,
        resource_id=name,
    )


def wait_for_subnet_cr(*, k8s: K8sClient, uuid: str) -> str:
    return poll_until(
        fn=lambda: k8s.get_subnet_name(uuid=uuid, checked=False),
        until=lambda v: v != "",
        retries=30,
        delay=2,
        description=f"Subnet CR for {uuid} to appear",
        resource_kind=WaitResourceKind.SUBNET,
        resource_id=uuid,
    )


def wait_for_subnet_ready(*, k8s: K8sClient, name: str) -> None:
    poll_until(
        fn=lambda: k8s.get_ready_condition(resource="subnets.osac.openshift.io", name=name, checked=False),
        until=lambda v: v == "True",
        retries=60,
        delay=5,
        description=f"{name} Subnet Ready",
        resource_kind=WaitResourceKind.SUBNET,
        resource_id=name,
    )


def wait_for_grpc_virtual_network_ready(*, grpc: GRPCClient, vn_id: str) -> None:
    """Poll the gRPC API until the VirtualNetwork state is READY.

    The CR can report Ready before the database has the controller feedback; a Subnet or SecurityGroup
    created in that window is rejected with FailedPrecondition.
    """

    def _state() -> str:
        try:
            vn = grpc.get_virtual_network(vn_id=vn_id)
        except subprocess.CalledProcessError:
            return ""
        return vn.get("object", {}).get("status", {}).get("state", "")

    poll_until(
        fn=_state,
        until=lambda v: v == _VIRTUAL_NETWORK_READY_STATE,
        retries=60,
        delay=2,
        description=f"VirtualNetwork {vn_id} gRPC READY",
        resource_kind=WaitResourceKind.VIRTUAL_NETWORK,
        resource_id=vn_id,
    )


def wait_for_grpc_subnet_ready(*, grpc: GRPCClient, subnet_id: str) -> None:
    """Poll the gRPC API until the subnet state is READY.

    The K8s CR status may report Ready before the fulfillment-service database
    has been updated by the controller feedback loop.  Polling via gRPC closes
    this race so that subsequent resource creation referencing the subnet does
    not hit FailedPrecondition.
    """

    def _state() -> str:
        try:
            subnet = grpc.get_subnet(subnet_id=subnet_id)
        except subprocess.CalledProcessError:
            return ""
        return subnet.get("object", {}).get("status", {}).get("state", "")

    poll_until(
        fn=_state,
        until=lambda v: v == _SUBNET_READY_STATE,
        retries=60,
        delay=2,
        description=f"Subnet {subnet_id} gRPC READY",
        resource_kind=WaitResourceKind.SUBNET,
        resource_id=subnet_id,
    )


def wait_for_grpc_security_group_ready(*, grpc: GRPCClient, sg_id: str) -> None:
    """Poll the gRPC API until the security group state is READY.

    Same race as wait_for_grpc_subnet_ready: the K8s CR status reports Ready
    before the fulfillment-service database reflects it. A ComputeInstance
    created against a still-PENDING security group is rejected with
    FailedPrecondition.
    """

    def _state() -> str:
        try:
            sg = grpc.get_security_group(sg_id=sg_id)
        except subprocess.CalledProcessError:
            return ""
        return sg.get("object", {}).get("status", {}).get("state", "")

    poll_until(
        fn=_state,
        until=lambda v: v == _SECURITY_GROUP_READY_STATE,
        retries=60,
        delay=2,
        description=f"SecurityGroup {sg_id} gRPC READY",
        resource_kind=WaitResourceKind.SECURITY_GROUP,
        resource_id=sg_id,
    )


def wait_for_subnet_deletion(*, k8s: K8sClient, name: str) -> None:
    poll_until(
        fn=lambda: k8s.is_absent(resource="subnets.osac.openshift.io", name=name),
        until=lambda v: v is True,
        # Gone only on an exact NotFound; a failed read is retried, never taken as gone.
        retry_on_error=True,
        retries=120,
        delay=5,
        description=f"{name} Subnet deletion",
        resource_kind=WaitResourceKind.SUBNET,
        resource_id=name,
    )


def wait_for_external_ip_pool_cr(*, k8s: K8sClient, uuid: str) -> str:
    return poll_until(
        fn=lambda: k8s.get_external_ip_pool_name(uuid=uuid, checked=False),
        until=lambda v: v != "",
        retries=30,
        delay=1,
        description=f"ExternalIPPool CR for {uuid} to appear",
        resource_kind=WaitResourceKind.EXTERNAL_IP_POOL,
        resource_id=uuid,
    )


def wait_for_external_ip_pool_ready(*, k8s: K8sClient, name: str) -> None:
    poll_until(
        fn=lambda: k8s.get_ready_condition(resource="externalippool", name=name, checked=False),
        until=lambda v: v == "True",
        retries=60,
        delay=5,
        description=f"{name} ExternalIPPool Ready",
        resource_kind=WaitResourceKind.EXTERNAL_IP_POOL,
        resource_id=name,
    )


def wait_for_external_ip_pool_grpc_ready(*, private_grpc: GRPCClient, pool_id: str) -> None:
    """Poll the private gRPC API until the pool state is READY.

    The K8s CR status may report Ready before the fulfillment-service database
    has been updated by the controller feedback loop.  Polling via gRPC closes
    this race so that subsequent ExternalIP creation does not hit
    FailedPrecondition.
    """

    def _state() -> str:
        try:
            pool = private_grpc.get_external_ip_pool(pool_id=pool_id)
        except subprocess.CalledProcessError:
            return ""
        return pool.get("object", {}).get("status", {}).get("state", "")

    poll_until(
        fn=_state,
        until=lambda v: v == _POOL_READY_STATE,
        retries=30,
        delay=2,
        description=f"ExternalIPPool {pool_id} gRPC READY",
        resource_kind=WaitResourceKind.EXTERNAL_IP_POOL,
        resource_id=pool_id,
    )


def wait_for_external_ip_pool_deletion(*, k8s: K8sClient, name: str) -> None:
    poll_until(
        fn=lambda: k8s.is_absent(resource="externalippools.osac.openshift.io", name=name),
        until=lambda v: v is True,
        # Gone only on an exact NotFound; a failed read is retried, never taken as gone.
        retry_on_error=True,
        retries=120,
        delay=5,
        description=f"{name} ExternalIPPool deletion",
        resource_kind=WaitResourceKind.EXTERNAL_IP_POOL,
        resource_id=name,
    )


def wait_for_external_ip_cr(*, k8s: K8sClient, uuid: str) -> str:
    return poll_until(
        fn=lambda: k8s.get_external_ip_name(uuid=uuid, checked=False),
        until=lambda v: v != "",
        retries=30,
        delay=1,
        description=f"ExternalIP CR for {uuid} to appear",
        resource_kind=WaitResourceKind.EXTERNAL_IP,
        resource_id=uuid,
    )


def wait_for_external_ip_allocated(*, k8s: K8sClient, name: str) -> None:
    poll_until(
        fn=lambda: k8s.get_ready_condition(resource="externalip", name=name, checked=False),
        until=lambda v: v == "True",
        retries=60,
        delay=5,
        description=f"{name} ExternalIP Allocated",
        resource_kind=WaitResourceKind.EXTERNAL_IP,
        resource_id=name,
    )


def wait_for_external_ip_deletion(*, k8s: K8sClient, name: str) -> None:
    """Wait for the exact ExternalIP to be absent; a failed read is retried, never taken as gone."""
    poll_until(
        fn=lambda: k8s.is_absent(resource="externalips.osac.openshift.io", name=name),
        until=lambda v: v is True,
        # Gone only on an exact NotFound; a failed read is retried, never taken as gone.
        retry_on_error=True,
        retries=120,
        delay=5,
        description=f"{name} ExternalIP deletion",
        resource_kind=WaitResourceKind.EXTERNAL_IP,
        resource_id=name,
    )


def wait_for_external_ip_grpc_removal(*, private_grpc: GRPCClient, external_ip_id: str) -> None:
    """Wait until the saved ExternalIP ID returns the exact gRPC NotFound code."""

    def _is_removed() -> bool:
        try:
            response = private_grpc.get_private_external_ip(external_ip_id=external_ip_id)
        except subprocess.CalledProcessError as exc:
            output = f"{exc.stdout or ''}\n{exc.stderr or ''}"
            if re.search(r"(?m)^\s*Code:\s*NotFound\s*$", output):
                return True
            raise

        actual_id = response.get("object", {}).get("id", "")
        assert actual_id == external_ip_id, f"Private ExternalIP Get for {external_ip_id!r} returned ID {actual_id!r}"
        return False

    poll_until(
        fn=_is_removed,
        until=lambda v: v is True,
        retries=120,
        delay=5,
        description=f"ExternalIP {external_ip_id} gRPC removal",
        resource_kind=WaitResourceKind.EXTERNAL_IP,
        resource_id=external_ip_id,
    )


def wait_for_external_ip_attachment_cr(*, k8s: K8sClient, uuid: str) -> str:
    return poll_until(
        fn=lambda: k8s.get_external_ip_attachment_name(uuid=uuid, checked=False),
        until=lambda v: v != "",
        retries=30,
        delay=1,
        description=f"ExternalIPAttachment CR for {uuid} to appear",
        resource_kind=WaitResourceKind.EXTERNAL_IP_ATTACHMENT,
        resource_id=uuid,
    )


def wait_for_external_ip_attachment_ready(*, k8s: K8sClient, name: str) -> None:
    poll_until(
        fn=lambda: k8s.get_ready_condition(resource="externalipattachment", name=name, checked=False),
        until=lambda v: v == "True",
        retries=60,
        delay=5,
        description=f"{name} ExternalIPAttachment Ready",
        resource_kind=WaitResourceKind.EXTERNAL_IP_ATTACHMENT,
        resource_id=name,
    )


def wait_for_external_ip_attachment_deletion(*, k8s: K8sClient, name: str) -> None:
    poll_until(
        fn=lambda: k8s.is_absent(resource="externalipattachments.osac.openshift.io", name=name),
        until=lambda v: v is True,
        # Gone only on an exact NotFound; a failed read is retried, never taken as gone.
        retry_on_error=True,
        retries=120,
        delay=5,
        description=f"{name} ExternalIPAttachment deletion",
        resource_kind=WaitResourceKind.EXTERNAL_IP_ATTACHMENT,
        resource_id=name,
    )


# NATGateway helpers


def wait_for_nat_gateway_ready(*, k8s: K8sClient, name: str) -> None:
    poll_until(
        fn=lambda: k8s.get_ready_condition(resource="natgateway", name=name, checked=False),
        until=lambda status: status == "True",
        retries=30,
        delay=5,
        description=f"NATGateway {name} to become Ready",
        resource_kind=WaitResourceKind.NAT_GATEWAY,
        resource_id=name,
    )


def wait_for_nat_gateway_deletion(*, k8s: K8sClient, name: str) -> None:
    poll_until(
        fn=lambda: k8s.is_absent(resource="natgateways.osac.openshift.io", name=name),
        until=lambda v: v is True,
        # Gone only on an exact NotFound; a failed read is retried, never taken as gone.
        retry_on_error=True,
        retries=120,
        delay=5,
        description=f"{name} NATGateway deletion",
        resource_kind=WaitResourceKind.NAT_GATEWAY,
        resource_id=name,
    )


def wait_for_cluster_order_cr(*, k8s: K8sClient, uuid: str) -> str:
    return poll_until(
        fn=lambda: k8s.get_cluster_order_name(uuid=uuid, checked=False),
        until=lambda v: v != "",
        retries=30,
        delay=2,
        description=f"ClusterOrder CR for {uuid} to appear",
        retry_on_error=True,
        resource_kind=WaitResourceKind.CLUSTER_ORDER,
        resource_id=uuid,
    )


def wait_for_cluster_progressing(*, k8s: K8sClient, name: str) -> None:
    poll_until(
        fn=lambda: k8s.get_cluster_order_phase(name=name, checked=False),
        until=lambda v: v == "Progressing",
        # One transient reconcile error plus the controller's requeue backoff
        # can hold a healthy order at '' for well over the previous 120s
        # budget (2026-12-04 loop: an order sat at '' for >160s while a later
        # order progressed in 1s). 120 retries x 2s = 4 min.
        retries=120,
        delay=2,
        description=f"{name} ClusterOrder Progressing phase",
        retry_on_error=True,
        resource_kind=WaitResourceKind.CLUSTER_ORDER,
        resource_id=name,
    )


def wait_for_cluster_order_event_reasons(
    *, k8s: K8sClient, name: str, reasons: set[str], stop_reasons: set[str] | None = None
) -> dict[str, dict[str, Any]]:
    observed_events: dict[str, dict[str, Any]] = {}

    def _observed_events() -> dict[str, dict[str, Any]]:
        observed_events.update(
            {event["reason"]: event for event in k8s.get_cluster_order_events(name=name) if event.get("reason")}
        )
        return observed_events

    stop_reasons = stop_reasons or set()
    return poll_until(
        fn=_observed_events,
        until=lambda observed: reasons.issubset(observed) or bool(stop_reasons & observed.keys()),
        retries=480,
        delay=15,
        description=f"{name} ClusterOrder provisioning events",
        retry_on_error=True,
        resource_kind=WaitResourceKind.CLUSTER_ORDER,
        resource_id=name,
    )


def assert_cluster_order_events(
    *, events: dict[str, dict[str, Any]], expected: dict[str, tuple[str, str, str]]
) -> None:
    missing = set(expected) - set(events)
    assert not missing, f"Missing ClusterOrder lifecycle events: {sorted(missing)}; observed: {sorted(events)}"
    for reason, (event_type, action, message) in expected.items():
        event = events[reason]
        assert event.get("type") == event_type, f"Expected {event_type} event for {reason}: {event}"
        assert event.get("action") == action, f"Expected {action} action for {reason}: {event}"
        assert message in event.get("message", ""), f"Expected message for {reason}: {event}"


def assert_cluster_order_lifecycle_events(*, k8s: K8sClient, name: str) -> None:
    expected_events = {
        "Created": ("Normal", "Created", "ClusterOrder created"),
        "PreparingInfrastructure": ("Normal", "Provisioning", "Preparing Infrastructure"),
        "ControlPlaneStarting": ("Normal", "Provisioning", "Control Plane Starting"),
        "Ready": ("Normal", "Ready", "ClusterOrder is ready"),
    }
    if k8s.get_cluster_order_status(name=name).get("nodeSets"):
        expected_events["WorkersJoining"] = ("Normal", "Provisioning", "Workers Joining")

    events = {event["reason"]: event for event in k8s.get_cluster_order_events(name=name) if event.get("reason")}
    assert_cluster_order_events(events=events, expected=expected_events)


def assert_cluster_order_deleting_event(*, k8s: K8sClient, name: str) -> None:
    events = wait_for_cluster_order_event_reasons(k8s=k8s, name=name, reasons={"Deleting"})
    assert_cluster_order_events(
        events=events, expected={"Deleting": ("Normal", "Deleting", "ClusterOrder entered deleting phase")}
    )


def wait_for_cluster_ready(*, k8s: K8sClient, name: str) -> None:
    # Must stay safely above osac-aap's own wait_for_clusteroperators_retries
    # budget (60 min) plus earlier steps in the same AAP job (create hosted
    # cluster, retrieve kubeconfig, etc.), or this times out first with a
    # less useful error while the ClusterOrder is still legitimately Progressing.
    def _check() -> str:
        phase = k8s.get_cluster_order_phase(name=name, checked=False)
        if phase == "Failed":
            raise AssertionError(f"{name} entered Failed phase before becoming Ready")
        return phase

    try:
        poll_until(
            fn=_check,
            until=lambda v: v == "Ready",
            retries=480,
            delay=15,
            description=f"{name} ClusterOrder Ready",
            retry_on_error=True,
            resource_kind=WaitResourceKind.CLUSTER_ORDER,
            resource_id=name,
        )
    except StuckState:
        try:
            for line in snapshot_cluster_readiness(k8s, name):
                logger.error("CaaS readiness timeout: %s", sanitize_text(line))
        except Exception:
            # Diagnostics must not replace the original timeout or expose a raw
            # kubectl/API exception in the CI log.
            logger.warning("CaaS readiness diagnostics unavailable")
        raise


def cluster_order_agents(*, k8s: K8sClient, co_name: str, namespace: str) -> list[dict[str, Any]]:
    """Find this ClusterOrder's Agents, bound or not, from the InfraEnv label Assisted sets."""
    items = (
        k8s.target_client()
        .list_json(resource="agents.agent-install.openshift.io", namespace=namespace)
        .get("items", [])
    )
    return [
        agent
        for agent in items
        if agent.get("metadata", {}).get("namespace") == namespace
        and agent.get("metadata", {}).get("labels", {}).get("infraenvs.agent-install.openshift.io")
        == f"{co_name}-infraenv"
    ]


def _stall_read_json(k8s: K8sClient, *args: str) -> dict[str, Any] | None:
    """One timeout-bounded, read-only kubectl get for stall diagnostics.

    A read that fails, times out or returns non-JSON reports absence; the
    diagnostics must not hang the already-failing test a second time.
    """
    try:
        output, rc = run_unchecked(*k8s.base_args(), "get", *args, "-o", "json", timeout=_STALL_READ_TIMEOUT_S)
    except CommandTimedOut:
        return None
    if rc != 0:
        return None
    try:
        parsed = json.loads(output)
    except ValueError:
        return None
    return parsed if isinstance(parsed, dict) else None


def _dump_worker_agent_stall(
    *, k8s: K8sClient, co_name: str, namespace: str, last_agents: list[dict[str, Any]] | None
) -> None:
    """Log where the agent-registration chain stood when worker Agents stalled.

    This separates the ranked stall hypotheses: the worker AAP provisioning
    job never launched or completed (the ClusterOrder's status.provisioningJobs
    and events), the agent ISO never reached the hosts (worker
    BareMetalInstance conditions: ProvisionTemplateComplete with its
    TemplateFailed reason), or the Agents never registered with Assisted at
    all (the last observed Agents). Every read is one-shot, read-only and
    timeout-bounded.
    """
    logger.error(
        "CaaS Agent registration timeout: last observed Agents for %s/%s: %s",
        sanitize_text(namespace),
        sanitize_text(co_name),
        len(last_agents) if last_agents is not None else "no successful observation",
    )
    for agent in last_agents or []:
        status = agent.get("status", {})
        debug_info = status.get("debugInfo", {})
        logger.error(
            "CaaS Agent registration timeout (last observed Agent): %s",
            json.dumps(
                sanitize_obj(
                    {
                        "cluster_order": co_name,
                        "namespace": namespace,
                        "name": agent.get("metadata", {}).get("name"),
                        "conditions": status.get("conditions"),
                        "state": debug_info.get("state"),
                        "stateInfo": debug_info.get("stateInfo"),
                        "progress": status.get("progress"),
                    }
                )
            ),
        )

    cluster_order = _stall_read_json(k8s, "clusterorders.osac.openshift.io", co_name, "-n", namespace)
    if cluster_order is None:
        logger.error("CaaS Agent registration timeout: ClusterOrder %s unreadable", sanitize_text(co_name))
        return
    status = cluster_order.get("status", {})
    logger.error(
        "CaaS Agent registration timeout (ClusterOrder): %s",
        json.dumps(
            sanitize_obj(
                {
                    "cluster_order": co_name,
                    "namespace": namespace,
                    "phase": status.get("phase"),
                    "conditions": status.get("conditions"),
                    "desired_workers": status.get("desiredWorkers"),
                    "current_workers": status.get("currentWorkers"),
                    "ready_workers": status.get("readyWorkers"),
                    "workers": status.get("workers"),
                    # The AAP job records of this run: a provision job that
                    # never launched or never completed is the first hypothesis.
                    "provisioning_jobs": status.get("provisioningJobs"),
                    "jobs": status.get("jobs"),
                }
            )
        ),
    )
    for worker in status.get("workers") or []:
        if not isinstance(worker, dict):
            continue
        bmi_id = (worker.get("bareMetalInstance") or {}).get("id")
        if not isinstance(bmi_id, str) or not bmi_id:
            continue
        # The worker BMI CR is labeled with the fulfillment UUID, the same
        # lookup get_baremetal_instance_name uses; listing by label avoids
        # guessing the generated CR name.
        listing = _stall_read_json(
            k8s, "baremetalinstance", "-n", namespace, "-l", f"osac.openshift.io/baremetalinstance-uuid={bmi_id}"
        )
        items = listing.get("items") if isinstance(listing, dict) else None
        bmi = items[0] if isinstance(items, list) and items else None
        if not isinstance(bmi, dict):
            logger.error(
                "CaaS Agent registration timeout: BareMetalInstance CR for worker %s unreadable",
                sanitize_text(str(worker.get("name", ""))),
            )
            continue
        bmi_status = bmi.get("status", {})
        logger.error(
            "CaaS Agent registration timeout (worker BareMetalInstance): %s",
            json.dumps(
                sanitize_obj(
                    {
                        "cluster_order": co_name,
                        "namespace": namespace,
                        "worker": worker.get("name"),
                        "name": bmi.get("metadata", {}).get("name"),
                        "phase": bmi_status.get("phase"),
                        "conditions": bmi_status.get("conditions"),
                    }
                )
            ),
        )
    events = _stall_read_json(
        k8s,
        "events",
        "-n",
        namespace,
        "--field-selector",
        f"involvedObject.kind=ClusterOrder,involvedObject.name={co_name}",
    )
    event_items = events.get("items") if isinstance(events, dict) else None
    if isinstance(event_items, list):
        logger.error(
            "CaaS Agent registration timeout (ClusterOrder events): %s",
            json.dumps(
                sanitize_obj(
                    [
                        {
                            "type": event.get("type"),
                            "reason": event.get("reason"),
                            "count": event.get("count"),
                            "lastTimestamp": event.get("lastTimestamp"),
                            "message": event.get("message"),
                        }
                        for event in event_items
                        if isinstance(event, dict)
                    ]
                )
            ),
        )


def wait_for_worker_agents(
    *, k8s: K8sClient, co_name: str, namespace: str, expected_agents: int
) -> list[dict[str, Any]]:
    """Report each worker Agent as it registers, so binding progress is visible."""
    logger.info("CaaS phase: Agents binding")
    reported = 0
    last_agents: list[dict[str, Any]] | None = None

    def _check() -> list[dict[str, Any]]:
        nonlocal reported, last_agents
        agents = cluster_order_agents(k8s=k8s, co_name=co_name, namespace=namespace)
        last_agents = agents
        if len(agents) > reported:
            logger.info("CaaS: %d of %d worker Agent(s) registered", len(agents), expected_agents)
            reported = len(agents)
        return agents

    try:
        agents = poll_until(
            fn=_check,
            until=lambda found: len(found) >= expected_agents,
            retries=_WORKER_AGENT_RETRIES,
            delay=_WORKER_AGENT_DELAY,
            description=f"{co_name} worker Agents registering",
            retry_on_error=True,
            resource_kind=WaitResourceKind.CLUSTER_ORDER,
            resource_id=co_name,
        )
    except StuckState:
        try:
            _dump_worker_agent_stall(k8s=k8s, co_name=co_name, namespace=namespace, last_agents=last_agents)
        except Exception:
            # Diagnostics must not replace the original timeout or expose a raw
            # kubectl/API exception in the CI log.
            logger.warning("CaaS Agent registration diagnostics unavailable")
        raise
    logger.info("CaaS: Agents bound: %d worker Agent(s) registered", len(agents))
    return agents


def _agent_install_progress(agent: dict[str, Any]) -> str:
    """Report Agent install status with credential-safe, single-line details."""
    status = agent.get("status", {})
    debug_info = status.get("debugInfo", {})
    progress = status.get("progress", {})
    parts = [debug_info.get("state") or "unknown"]
    if state_info := debug_info.get("stateInfo"):
        parts.append(_one_line(state_info))
    if stage := progress.get("currentStage"):
        parts.append(_one_line(stage))
    percentage = progress.get("installationPercentage")
    if isinstance(percentage, int):
        parts.append(f"{percentage}%")
    return ", ".join(parts)


def _agent_installed(agent: dict[str, Any]) -> bool:
    """Whether the Agent reports an Installed condition with status True."""
    return any(
        condition.get("type") == "Installed" and condition.get("status") == "True"
        for condition in agent.get("status", {}).get("conditions", [])
    )


def wait_for_worker_installation(*, k8s: K8sClient, co_name: str, namespace: str, expected_agents: int) -> None:
    """Report install progress until every worker Agent reports itself installed."""
    logger.info("CaaS phase: starting install")
    previous = ""
    last_agents: list[dict[str, Any]] | None = None

    def _check() -> int:
        nonlocal previous, last_agents
        agents = cluster_order_agents(k8s=k8s, co_name=co_name, namespace=namespace)
        last_agents = agents
        installed = sum(1 for agent in agents if _agent_installed(agent))
        pending = sorted({_agent_install_progress(agent) for agent in agents if not _agent_installed(agent)})
        current = "; ".join(pending)
        if current != previous:
            if current:
                logger.info("CaaS: installing, %d of %d done (%s)", installed, expected_agents, current)
            previous = current
        return installed

    try:
        poll_until(
            fn=_check,
            until=lambda installed: installed >= expected_agents,
            retries=_WORKER_INSTALL_RETRIES,
            delay=_WORKER_INSTALL_DELAY,
            description=f"{co_name} worker Agents installing",
            retry_on_error=True,
            resource_kind=WaitResourceKind.CLUSTER_ORDER,
            resource_id=co_name,
        )
    except StuckState:
        try:
            logger.error(
                "CaaS Agent installation timeout: last observed Agents for %s/%s: %s",
                sanitize_text(namespace),
                sanitize_text(co_name),
                len(last_agents) if last_agents is not None else "no successful observation",
            )
            for agent in last_agents or []:
                status = agent.get("status", {})
                debug_info = status.get("debugInfo", {})
                logger.error(
                    "CaaS Agent installation timeout (last observed): %s",
                    json.dumps(
                        sanitize_obj(
                            {
                                "cluster_order": co_name,
                                "namespace": namespace,
                                "name": agent.get("metadata", {}).get("name"),
                                "conditions": status.get("conditions"),
                                "state": debug_info.get("state"),
                                "stateInfo": debug_info.get("stateInfo"),
                                "progress": status.get("progress"),
                                "validationsInfo": status.get("validationsInfo"),
                            }
                        )
                    ),
                )
        except Exception:
            logger.warning("CaaS Agent diagnostics unavailable")
        raise
    logger.info("CaaS phase: install done")
    logger.info("CaaS: installation finished on %d worker Agent(s)", expected_agents)


def _progressing_phase(cluster_order: dict[str, Any]) -> str:
    """Return the ClusterOrder's Progressing reason, spelled the way it logs it."""
    for condition in cluster_order.get("status", {}).get("conditions", []):
        if condition.get("type") == "Progressing":
            return sanitize_text(str(condition.get("reason", ""))) or "unknown"
    return "unknown"


def wait_for_worker_aggregates(*, k8s: K8sClient, co_name: str, expected_workers: int) -> None:
    """Report the ClusterOrder's phase and worker counts while the workers join."""
    logger.info("CaaS phase: waiting for workers to join")
    previous = ""

    def _check() -> bool:
        nonlocal previous
        cluster_order = k8s.get_json(resource="clusterorder", name=co_name)
        status = cluster_order.get("status", {})
        counts = tuple(int(status.get(key, -1)) for key in ("desiredWorkers", "currentWorkers", "readyWorkers"))
        observed = f"desired {counts[0]}, current {counts[1]}, ready {counts[2]} ({_progressing_phase(cluster_order)})"
        if observed != previous:
            logger.info("CaaS: workers %s", observed)
            previous = observed
        return counts == (expected_workers,) * 3

    poll_until(
        fn=_check,
        until=lambda ready: ready is True,
        retries=_WORKER_AGGREGATE_RETRIES,
        delay=_WORKER_AGGREGATE_DELAY,
        description=f"{co_name} worker aggregates",
        retry_on_error=True,
        resource_kind=WaitResourceKind.CLUSTER_ORDER,
        resource_id=co_name,
    )
    logger.info("CaaS phase: workers joined")
    logger.info("CaaS: %d worker(s) joined and ready", expected_workers)


def wait_for_hosted_cluster_kubeconfig(
    *, k8s: K8sClient, hosted_cluster_namespace: str, hosted_cluster_name: str
) -> bytes:
    hcp_namespace = f"{hosted_cluster_namespace}-{hosted_cluster_name}"

    def _get_kubeconfig() -> bytes:
        hcp = k8s.target_client().get_json(
            resource="hostedcontrolplane", name=hosted_cluster_name, namespace=hcp_namespace
        )
        kubeconfig_ref = hcp.get("status", {}).get("kubeConfig", {})
        secret_name = kubeconfig_ref.get("name", "")
        secret_key = kubeconfig_ref.get("key", "")
        if not secret_name or not secret_key:
            return b""

        secret = k8s.target_client().get_json(resource="secret", name=secret_name, namespace=hcp_namespace)
        encoded_kubeconfig = secret.get("data", {}).get(secret_key, "")
        if not encoded_kubeconfig:
            return b""
        return base64.b64decode(encoded_kubeconfig, validate=True)

    return poll_until(
        fn=_get_kubeconfig,
        until=lambda value: bool(value),
        retries=60,
        delay=5,
        description=f"{hosted_cluster_name} workload kubeconfig",
        retry_on_error=True,
        resource_kind=WaitResourceKind.HOSTED_CONTROL_PLANE,
        resource_id=hosted_cluster_name,
    )


def _condition_status(resource: dict[str, Any], condition_type: str) -> str:
    conditions = resource.get("status", {}).get("conditions", [])
    for condition in conditions:
        if condition.get("type") == condition_type:
            return condition.get("status", "")
    return ""


def _condition(resource: dict[str, Any], condition_type: str) -> dict[str, Any]:
    """The condition of one type, or an empty dict when it is not carried."""
    conditions = resource.get("status", {}).get("conditions", [])
    return next((condition for condition in conditions if condition.get("type") == condition_type), {})


def _one_line(text: str, limit: int = 300) -> str:
    """Flatten an operator's prose onto one log line without losing its point.

    Scrubbed before it is flattened and truncated: an operator that quotes the
    request it failed on can quote the Authorization header with it, and this
    text reaches the log and the failure message the run raises.
    """
    return " ".join(sanitize_text(str(text)).split())[:limit]


def _condition_detail(resource: dict[str, Any], condition_type: str) -> str:
    """The reason and message a condition carries, which say why it is not met."""
    condition = _condition(resource, condition_type)
    parts = (condition.get("reason") or "", condition.get("message") or "")
    return _one_line(": ".join(part for part in parts if part))


def node_pool_ready_node_count(node_pool: dict[str, Any]) -> int:
    """Return the ready node count reported by a HyperShift NodePool."""
    node_versions = node_pool.get("status", {}).get("nodesInfo", {}).get("nodeVersions", [])
    return sum(version.get("readyNodeCount", 0) for version in node_versions)


def node_pool_ready(node_pool: dict[str, Any], *, expected_ready_nodes: int) -> bool:
    """Require observed replicas and ready-node aggregates to match the expected pool size."""
    status = node_pool.get("status", {})
    return (
        status.get("replicas") == expected_ready_nodes and node_pool_ready_node_count(node_pool) == expected_ready_nodes
    )


def _worker_nodes(nodes: list[dict[str, Any]]) -> list[dict[str, Any]]:
    """The Nodes carrying the worker role label, which the pool must fill."""
    return [node for node in nodes if "node-role.kubernetes.io/worker" in node.get("metadata", {}).get("labels", {})]


def workload_cluster_provider_ids(*, nodes: list[dict[str, Any]]) -> dict[str, str]:
    """Map each worker Node name to the provider ID it reports, empty when unset."""
    return {
        node.get("metadata", {}).get("name", ""): node.get("spec", {}).get("providerID", "")
        for node in _worker_nodes(nodes)
    }


def workload_cluster_provider_ids_assigned(*, nodes: list[dict[str, Any]], expected_workers: int) -> bool:
    """Every expected worker carries the Agent that CAP-Agent bound it to.

    A Node with an empty spec.providerID was never claimed through the machine
    API: it can be Ready and still be unowned, which is what a later scale-down
    or teardown has nothing to look up.
    """
    provider_ids = workload_cluster_provider_ids(nodes=nodes)
    if len(provider_ids) < expected_workers:
        return False
    return all(
        provider_id.startswith(_AGENT_PROVIDER_ID_PREFIX) and len(provider_id) > len(_AGENT_PROVIDER_ID_PREFIX)
        for provider_id in provider_ids.values()
    )


def workload_cluster_unhealthy(
    *, nodes: list[dict[str, Any]], operators: list[dict[str, Any]], expected_workers: int
) -> list[str]:
    """Describe why the guest cluster is not healthy; empty when every part is.

    Returned instead of a bare boolean so a timeout can name the Node or
    ClusterOperator that was not ready, which is otherwise only visible in the
    cluster it is about to be torn down.
    """
    problems: list[str] = []
    worker_nodes = _worker_nodes(nodes)
    not_ready = sorted(
        node.get("metadata", {}).get("name", "") for node in worker_nodes if _condition_status(node, "Ready") != "True"
    )
    if not_ready:
        problems.append(f"worker nodes not Ready: {not_ready}")
    if len(worker_nodes) < expected_workers:
        problems.append(f"saw {len(worker_nodes)} worker node(s), expected {expected_workers}")
    if not operators:
        problems.append("no ClusterOperators reported")
    for operator in operators:
        unmet = []
        for condition, expected in _CLUSTER_OPERATOR_CONDITIONS.items():
            status = _condition_status(operator, condition) or "missing"
            if status == expected:
                continue
            # The status alone says which operator is the holdout; its reason and
            # message say why, which is the whole diagnosis when the cluster is
            # torn down a moment later.
            detail = _condition_detail(operator, condition)
            unmet.append(f"{condition}={status}" + (f" ({detail})" if detail else ""))
        if unmet:
            problems.append(f"ClusterOperator {operator.get('metadata', {}).get('name', '')}: {', '.join(unmet)}")
    return problems


def workload_cluster_health_ready(
    *, nodes: list[dict[str, Any]], operators: list[dict[str, Any]], expected_workers: int
) -> bool:
    return not workload_cluster_unhealthy(nodes=nodes, operators=operators, expected_workers=expected_workers)


def wait_for_workload_node_provider_ids(*, k8s: K8sClient, cluster_name: str, expected_workers: int) -> None:
    """Require the guest workers to report the provider ID CAP-Agent assigned.

    Asserted before the operator and Node readiness checks: it is the fact that
    proves the machine API bound each worker, and it is already observable while
    ClusterOperators are still settling.
    """
    observed: dict[str, str] = {}
    nodes_read = False
    logger.info("CaaS phase: waiting for worker provider IDs")

    def _check() -> bool:
        nonlocal nodes_read
        nodes = k8s.list_json(resource="nodes").get("items", [])
        nodes_read = True
        observed.clear()
        observed.update(workload_cluster_provider_ids(nodes=nodes))
        return workload_cluster_provider_ids_assigned(nodes=nodes, expected_workers=expected_workers)

    try:
        poll_until(
            fn=_check,
            until=lambda assigned: assigned is True,
            retries=_NODE_PROVIDER_ID_RETRIES,
            delay=_NODE_PROVIDER_ID_DELAY,
            description="workload cluster worker provider IDs",
            retry_on_error=True,
            resource_kind=WaitResourceKind.CLUSTER,
            resource_id=cluster_name,
        )
    except TimeoutError as timeout:
        if not nodes_read:
            # An empty summary can also be a healthy read of zero workers, so it
            # cannot say why nothing was seen. A read that never completed can:
            # the StuckState message ends with the sanitized last read failure.
            raise AssertionError(f"guest cluster Nodes were never readable ({timeout})") from None
        missing = sorted(name for name, provider_id in observed.items() if not provider_id)
        raise AssertionError(
            f"guest cluster workers do not carry an '{_AGENT_PROVIDER_ID_PREFIX}' provider ID: "
            f"saw {len(observed)} worker node(s), expected {expected_workers}, missing on {missing}, "
            f"observed {observed}"
        ) from None
    logger.info("CaaS phase: provider IDs assigned")
    logger.info("CaaS: worker provider IDs: %s", _provider_id_summary(observed))


def _provider_id_summary(observed: dict[str, str]) -> str:
    """One name=provider-ID pair per worker, sorted by node name."""
    return ", ".join(f"{name}={provider_id}" for name, provider_id in sorted(observed.items()))


def wait_for_hosted_cluster_reference(*, k8s: K8sClient, co_name: str) -> tuple[str, str]:
    """Return the HostedCluster name and control-plane namespace a ClusterOrder owns."""
    return poll_until(
        fn=lambda: (
            k8s.get_cluster_order_hosted_cluster_name(name=co_name),
            k8s.get_cluster_order_namespace(name=co_name),
        ),
        until=lambda reference: all(reference),
        retries=30,
        delay=5,
        description=f"{co_name} HostedCluster reference",
        retry_on_error=True,
        resource_kind=WaitResourceKind.CLUSTER_ORDER,
        resource_id=co_name,
    )


def _version_conditions(resource: dict[str, Any], expected: dict[str, str]) -> dict[str, str]:
    """The observed statuses of the expected version conditions, per type."""
    return {condition_type: _condition_status(resource, condition_type) for condition_type in expected}


def hosted_cluster_version_conditions(hosted_cluster: dict[str, Any]) -> dict[str, str]:
    """The CVO conditions HyperShift publishes on the HostedCluster."""
    return _version_conditions(hosted_cluster, _HOSTED_CLUSTER_VERSION_CONDITIONS)


def hosted_control_plane_version_conditions(hosted_control_plane: dict[str, Any]) -> dict[str, str]:
    """The CVO conditions HyperShift publishes only on the HostedControlPlane."""
    return _version_conditions(hosted_control_plane, _HOSTED_CONTROL_PLANE_VERSION_CONDITIONS)


def hosted_cluster_version_conditions_settled(
    hosted_cluster: dict[str, Any], hosted_control_plane: dict[str, Any]
) -> bool:
    """Whether both resources' version conditions match the expected set."""
    return (
        hosted_cluster_version_conditions(hosted_cluster) == _HOSTED_CLUSTER_VERSION_CONDITIONS
        and hosted_control_plane_version_conditions(hosted_control_plane) == _HOSTED_CONTROL_PLANE_VERSION_CONDITIONS
    )


def wait_for_hosted_cluster_version_health(*, k8s: K8sClient, name: str, namespace: str) -> None:
    """Require CVO's install conditions, bubbled up by HyperShift, to be healthy."""
    control_plane_namespace = f"{namespace}-{name}"
    want = _HOSTED_CLUSTER_VERSION_CONDITIONS | _HOSTED_CONTROL_PLANE_VERSION_CONDITIONS
    observed: dict[str, str] = {}
    logger.info("CaaS phase: waiting for control plane version health")

    def _check() -> bool:
        target = k8s.target_client()
        hosted_cluster = target.get_json(resource="hostedcluster", name=name, namespace=namespace)
        hosted_control_plane = target.get_json(
            resource="hostedcontrolplane", name=name, namespace=control_plane_namespace
        )
        observed.clear()
        observed.update(hosted_cluster_version_conditions(hosted_cluster))
        observed.update(hosted_control_plane_version_conditions(hosted_control_plane))
        return hosted_cluster_version_conditions_settled(hosted_cluster, hosted_control_plane)

    try:
        poll_until(
            fn=_check,
            until=lambda settled: settled is True,
            retries=_HOSTED_CLUSTER_VERSION_RETRIES,
            delay=_HOSTED_CLUSTER_VERSION_DELAY,
            description=f"{name} ClusterVersion conditions",
            retry_on_error=True,
            resource_kind=WaitResourceKind.HOSTED_CONTROL_PLANE,
            resource_id=name,
        )
    except TimeoutError:
        raise AssertionError(
            f"{name} ClusterVersion conditions did not settle: observed {observed}, want {want} "
            f"(Succeeding/Available/Progressing from the HostedCluster, Failing from the "
            f"HostedControlPlane in {control_plane_namespace})"
        ) from None
    logger.info("CaaS phase: control plane version healthy")
    logger.info("CaaS: %s ClusterVersion conditions: %s", name, observed)


def wait_for_guest_cluster_health(*, k8s: K8sClient, co_name: str, expected_workers: int) -> None:
    """Guest health for flows that never hold a workload kubeconfig themselves."""
    hosted_cluster_name, hosted_cluster_ns = wait_for_hosted_cluster_reference(k8s=k8s, co_name=co_name)
    workload_kubeconfig = wait_for_hosted_cluster_kubeconfig(
        k8s=k8s, hosted_cluster_namespace=hosted_cluster_ns, hosted_cluster_name=hosted_cluster_name
    )
    with tempfile.NamedTemporaryFile(prefix="osac-workload-", suffix=".kubeconfig") as kubeconfig_file:
        kubeconfig_file.write(workload_kubeconfig)
        kubeconfig_file.flush()
        workload_k8s = K8sClient(namespace=hosted_cluster_ns, kubeconfig=kubeconfig_file.name, as_system_admin=False)
        wait_for_workload_cluster_health(
            k8s=workload_k8s, cluster_name=hosted_cluster_name, expected_workers=expected_workers
        )
    wait_for_hosted_cluster_version_health(k8s=k8s, name=hosted_cluster_name, namespace=hosted_cluster_ns)


def wait_for_workload_cluster_health(*, k8s: K8sClient, cluster_name: str, expected_workers: int) -> None:
    # Provider IDs first: they prove the machine API bound each worker, and they
    # are observable before ClusterOperator health settles.
    wait_for_workload_node_provider_ids(k8s=k8s, cluster_name=cluster_name, expected_workers=expected_workers)
    logger.info("CaaS phase: waiting for a healthy guest cluster")
    attempts = 0
    observed: list[str] = []
    last_reported: list[str] = []
    counts = {"nodes": 0, "operators": 0}

    def _check() -> bool:
        nonlocal attempts, last_reported
        attempts += 1
        nodes = k8s.list_json(resource="nodes").get("items", [])
        operators = k8s.list_json(resource="clusteroperators.config.openshift.io").get("items", [])
        counts["nodes"], counts["operators"] = len(nodes), len(operators)
        observed[:] = workload_cluster_unhealthy(nodes=nodes, operators=operators, expected_workers=expected_workers)
        # The timeout names these too, but only once it gives up: reporting each
        # change while waiting shows which operator is the holdout.
        if observed and observed != last_reported:
            logger.info("guest cluster not healthy yet: %s", "; ".join(observed))
            last_reported = list(observed)
        return not observed

    try:
        poll_until(
            fn=_check,
            until=lambda value: value is True,
            retries=_WORKLOAD_HEALTH_RETRIES,
            delay=_WORKLOAD_HEALTH_DELAY,
            description="workload cluster worker and ClusterOperator health",
            retry_on_error=True,
            resource_kind=WaitResourceKind.CLUSTER,
            resource_id=cluster_name,
        )
    except TimeoutError as timeout:
        details = "; ".join(observed)
        if not details:
            # No read ever completed, so the problems list cannot say why. The
            # StuckState message can: it ends with the sanitized summary of the
            # last failed read, and every part of it is sanitized already.
            details = f"no Nodes or ClusterOperators were readable ({timeout})"
        raise AssertionError(f"guest cluster did not become healthy: {details}") from None
    logger.info("CaaS phase: all ClusterOperators healthy")
    logger.info(
        "CaaS: guest cluster healthy: %d worker node(s) and %d ClusterOperators available, not progressing, "
        "not degraded (%d check(s))",
        counts["nodes"],
        counts["operators"],
        attempts,
    )


def wait_for_cluster_guest_readiness(
    *,
    k8s: K8sClient,
    name: str,
    workload_k8s: K8sClient,
    cluster_name: str,
    expected_workers: int,
    get_node_pool: Callable[[], dict[str, Any] | None],
    expected_ready_nodes: int,
    node_pool_description: str,
    node_pool_id: str,
    hosted_cluster_namespace: str,
) -> dict[str, Any]:
    wait_for_cluster_ready(k8s=k8s, name=name)
    # Hub Ready can precede usable guest access; retain bounded guest retries.
    wait_for_workload_cluster_health(k8s=workload_k8s, cluster_name=cluster_name, expected_workers=expected_workers)
    node_pool = poll_until(
        fn=get_node_pool,
        until=lambda value: value is not None and node_pool_ready(value, expected_ready_nodes=expected_ready_nodes),
        retries=60,
        delay=10,
        description=node_pool_description,
        retry_on_error=True,
        resource_kind=WaitResourceKind.NODE_POOL,
        resource_id=node_pool_id,
    )
    wait_for_hosted_cluster_version_health(k8s=k8s, name=cluster_name, namespace=hosted_cluster_namespace)
    return node_pool


def wait_for_cluster_deletion_without_cleanup(
    *, k8s: K8sClient, name: str, on_poll: Callable[[], None] | None = None
) -> None:
    """Observe natural ClusterOrder removal without changing lifecycle gates."""

    def _check_deleted() -> bool:
        if on_poll is not None:
            on_poll()
        return k8s.is_absent(resource="clusterorder", name=name)

    poll_until(
        fn=_check_deleted,
        until=lambda absent: absent is True,
        retries=121,
        delay=10,
        description="ClusterOrder natural deletion",
        retry_on_error=True,
        resource_kind=WaitResourceKind.CLUSTER_ORDER,
        resource_id=name,
    )


def wait_for_cluster_deletion(*, k8s: K8sClient, name: str) -> None:
    # HACK: HyperShift has multiple teardown bugs where controllers leave orphaned state
    # that deadlocks HostedCluster deletion. We force-clean on every poll iteration:
    #
    # 1. AgentCluster deprovision finalizer: capi-provider-agent is killed during teardown
    #    before removing its finalizer, blocking namespace termination.
    #    https://github.com/openshift/hypershift/blob/main/hypershift-operator/controllers/hostedcluster/karpenter.go#L88
    #
    # 2. Agent labels: the CAPI provider sometimes fails to clear
    #    clusterdeployment-namespace from agents after HostedCluster deletion. The delete
    #    playbook's detach_and_unlabel skips agents that still have this label set, leaving
    #    the clusterorder label stuck and blocking agent reuse for subsequent tests.
    #
    # 3. Machine pre-terminate hooks: the CAPI provider sets a pre-terminate hook
    #    annotation on Machines, but is killed before removing it. The CAPI Machine
    #    controller waits forever for the annotation to be removed, blocking the entire
    #    deletion cascade (Machine → MachineSet → CAPI Cluster → HostedCluster).
    def _check_deleted() -> bool:
        _force_cleanup_agentcluster_finalizers(k8s=k8s, name=name)
        _force_cleanup_agent_labels(k8s=k8s, name=name)
        _force_cleanup_machine_preterminate_hooks(k8s=k8s, name=name)
        return k8s.get_cluster_order_phase(name=name, checked=False) is None

    poll_until(
        fn=_check_deleted,
        until=lambda v: v is True,
        # 2026-12-01: widened 120 -> 240 for the parallel vcluster lab:
        # hosted-cluster deletion + VIP release + BMI removal exceeds the
        # single-run ~20 min budget under 9-parallel load.
        retries=240,
        delay=10,
        description=f"{name} ClusterOrder deletion",
        retry_on_error=True,
        resource_kind=WaitResourceKind.CLUSTER_ORDER,
        resource_id=name,
    )


def _force_cleanup_agentcluster_finalizers(*, k8s: K8sClient, name: str) -> None:
    # HCP namespace: {osac-ns}-{co-name}-{hc-name}, where hc-name == co-name
    hc_ns = f"{k8s.namespace}-{name}"
    cp_ns = f"{hc_ns}-{name}"
    finalizer = "agentclustercapi-provider.agent-install.openshift.io/deprovision"
    base_args = [*k8s.target_client()._base(), "--as", "system:admin"]
    output, rc = run_unchecked(
        *base_args,
        "get",
        "agentclusters.capi-provider.agent-install.openshift.io",
        "-n",
        cp_ns,
        "-o",
        f"jsonpath={{.items[?(@.metadata.finalizers[*]=='{finalizer}')].metadata.name}}",
    )
    if rc != 0 or not output.strip():
        return
    for ac_name in output.strip().split():
        finalizers_json, rc = run_unchecked(
            *base_args,
            "get",
            f"agentclusters.capi-provider.agent-install.openshift.io/{ac_name}",
            "-n",
            cp_ns,
            "-o",
            "jsonpath={.metadata.finalizers}",
        )
        if rc != 0 or finalizer not in finalizers_json:
            continue
        import json

        idx = json.loads(finalizers_json).index(finalizer)
        run_unchecked(
            *base_args,
            "patch",
            f"agentclusters.capi-provider.agent-install.openshift.io/{ac_name}",
            "-n",
            cp_ns,
            "--type=json",
            f'-p=[{{"op": "remove", "path": "/metadata/finalizers/{idx}"}}]',
        )


def _force_cleanup_agent_labels(*, k8s: K8sClient, name: str) -> None:
    agent_ns = "hardware-inventory"
    clusterorder_label = "osac.openshift.io/clusterorder"
    clusterdeployment_ns_label = "agent-install.openshift.io/clusterdeployment-namespace"
    base_args = [*k8s.target_client()._base(), "--as", "system:admin"]
    output, rc = run_unchecked(
        *base_args,
        "get",
        "agents.agent-install.openshift.io",
        "-n",
        agent_ns,
        "-l",
        f"{clusterorder_label}={name}",
        "-o",
        "jsonpath={.items[*].metadata.name}",
    )
    if rc != 0 or not output.strip():
        return
    for agent_name in output.strip().split():
        run_unchecked(
            *base_args,
            "label",
            f"agents.agent-install.openshift.io/{agent_name}",
            "-n",
            agent_ns,
            f"{clusterorder_label}-",
            f"{clusterdeployment_ns_label}-",
        )


def _force_cleanup_machine_preterminate_hooks(*, k8s: K8sClient, name: str) -> None:
    cp_ns = f"{k8s.namespace}-{name}-{name}"
    hook = "pre-terminate.delete.hook.machine.cluster.x-k8s.io/agentmachine"
    base_args = [*k8s.target_client()._base(), "--as", "system:admin"]
    output, rc = run_unchecked(
        *base_args, "get", "machines.cluster.x-k8s.io", "-n", cp_ns, "-o", "jsonpath={.items[*].metadata.name}"
    )
    if rc != 0 or not output.strip():
        return
    for machine_name in output.strip().split():
        run_unchecked(*base_args, "annotate", f"machines.cluster.x-k8s.io/{machine_name}", "-n", cp_ns, f"{hook}-")


def wait_for_cluster_deleting(*, k8s: K8sClient, name: str) -> None:
    poll_until(
        fn=lambda: k8s.get_cluster_order_phase(name=name, checked=False),
        # get_cluster_order_phase returns None only for a missing ClusterOrder;
        # an empty phase from an existing object is not a deletion signal.
        until=lambda v: v == "Deleting" or v is None,
        retries=30,
        delay=5,
        description=f"{name} ClusterOrder Deleting phase",
        retry_on_error=True,
        resource_kind=WaitResourceKind.CLUSTER_ORDER,
        resource_id=name,
    )


def wait_for_cluster_grpc_deleting_or_archived(*, grpc: GRPCClient, uuid: str) -> None:
    """Succeed if we catch CLUSTER_STATE_DELETING or if the cluster is already archived.

    The DELETING window in the fulfillment-service is extremely short (one
    Update + Signal round-trip).  Polling for the exact state is racey; accepting
    either DELETING or 'already gone' makes the assertion reliable.
    """

    def _done() -> bool:
        try:
            cluster = grpc.get_cluster(cluster_id=uuid)
            state = cluster.get("object", {}).get("status", {}).get("state", "")
            return state == "CLUSTER_STATE_DELETING"
        except subprocess.CalledProcessError:
            return True

    poll_until(
        fn=_done,
        until=lambda v: v is True,
        retries=30,
        delay=2,
        description=f"{uuid} gRPC DELETING or already archived",
        resource_kind=WaitResourceKind.CLUSTER,
        resource_id=uuid,
    )


def wait_for_cluster_grpc_removal(*, grpc: GRPCClient, uuid: str) -> None:
    # retry_on_error=True: a flaky grpcurl call hitting a momentarily-busy
    # route right after heavy cluster-deletion activity shouldn't fail the
    # whole test on the first hiccup.
    poll_until(
        fn=lambda: uuid not in grpc.list_cluster_ids(),
        until=lambda v: v is True,
        retries=60,
        delay=5,
        description=f"{uuid} removed from gRPC cluster list",
        retry_on_error=True,
        resource_kind=WaitResourceKind.CLUSTER,
        resource_id=uuid,
    )


def wait_for_security_group_cr(*, k8s: K8sClient, uuid: str) -> str:
    return poll_until(
        fn=lambda: k8s.get_security_group_name(uuid=uuid, checked=False),
        until=lambda v: v != "",
        retries=30,
        delay=2,
        description=f"SecurityGroup CR for {uuid} to appear",
        resource_kind=WaitResourceKind.SECURITY_GROUP,
        resource_id=uuid,
    )


def wait_for_security_group_ready(*, k8s: K8sClient, name: str) -> None:
    poll_until(
        fn=lambda: k8s.get_ready_condition(resource="securitygroups.osac.openshift.io", name=name, checked=False),
        until=lambda v: v == "True",
        retries=60,
        delay=5,
        description=f"{name} SecurityGroup Ready",
        resource_kind=WaitResourceKind.SECURITY_GROUP,
        resource_id=name,
    )


def wait_for_security_group_update(*, grpc: GRPCClient, sg_id: str) -> None:
    """Wait until a rule update is applied: READY again and no longer "Updating".

    A rule update on a READY group keeps READY and sets status.message to
    "Updating"; a second update during it is rejected with FailedPrecondition.
    """

    def _status() -> tuple[str, str]:
        status = grpc.get_security_group(sg_id=sg_id).get("object", {}).get("status", {})
        state = status.get("state", "")
        message = status.get("message", "")
        if state == "SECURITY_GROUP_STATE_FAILED":
            raise RuntimeError(f"SecurityGroup {sg_id} update failed: {message}")
        return state, message

    poll_until(
        fn=_status,
        until=lambda value: value[0] == _SECURITY_GROUP_READY_STATE and value[1] != "Updating",
        retries=60,
        delay=5,
        description=f"SecurityGroup {sg_id} rule update applied",
        resource_kind=WaitResourceKind.SECURITY_GROUP,
        resource_id=sg_id,
    )


def wait_for_security_group_deletion(*, k8s: K8sClient, name: str) -> None:
    poll_until(
        fn=lambda: k8s.is_absent(resource="securitygroups.osac.openshift.io", name=name),
        until=lambda v: v is True,
        # Gone only on an exact NotFound; a failed read is retried, never taken as gone.
        retry_on_error=True,
        retries=120,
        delay=5,
        description=f"{name} SecurityGroup deletion",
        resource_kind=WaitResourceKind.SECURITY_GROUP,
        resource_id=name,
    )


# Tenant helpers


def wait_for_tenant_cr(*, k8s: K8sClient, name: str) -> None:
    poll_until(
        fn=lambda: k8s.is_present(resource="tenant", name=name),
        until=lambda v: v is True,
        retries=30,
        delay=2,
        description=f"Tenant CR {name} to appear",
        retry_on_error=True,
        resource_kind=WaitResourceKind.TENANT,
        resource_id=name,
    )


def wait_for_tenant_condition(*, k8s: K8sClient, name: str, condition_type: str, expected_status: str = "True") -> None:
    def _check() -> str:
        if k8s.is_absent(resource="tenant", name=name):
            raise AssertionError(f"Tenant {name} disappeared before {condition_type}={expected_status}")
        phase: str = k8s.get_tenant_phase(name=name, checked=False)
        if phase == "Failed":
            cond_status = k8s.get_tenant_condition_status(name=name, condition_type=condition_type, checked=False)
            if cond_status != expected_status:
                raise AssertionError(f"Tenant {name} entered Failed phase before {condition_type}={expected_status}")
        return k8s.get_tenant_condition_status(name=name, condition_type=condition_type, checked=False)

    poll_until(
        fn=_check,
        until=lambda v: v == expected_status,
        retries=120,
        delay=5,
        description=f"Tenant {name} {condition_type}={expected_status}",
        retry_on_error=True,
        resource_kind=WaitResourceKind.TENANT,
        resource_id=name,
    )


def wait_for_tenant_default_networking_ready(
    *, grpc: GRPCClient, tenant_name: str, expected_reasons: set[str] | None = None
) -> str:
    """Wait for configured tenant defaults, not merely the Tenant's ready flag.

    Workload creation that omits an attachment requires the actual defaults to
    be READY. Both AllResourcesReady and ProvisioningDisabled indicate that
    configured defaults are ready; fail immediately for known terminal states.
    Fulfillment owns this condition, so read it from the private Tenant API
    rather than the Kubernetes Tenant CR.

    ``expected_reasons`` narrows the accepted reason to the installed provider
    networking mode, so a disabled-mode suite cannot pass on an enabled
    deployment. Returns the accepted reason.
    """
    condition_type = "TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY"
    expected_status = "CONDITION_STATUS_TRUE"
    successful_reasons = expected_reasons or {"AllResourcesReady", "ProvisioningDisabled"}
    terminal_reasons = {"NoDefaultNetworking", "ResourceFailed", "ReservedTenant"}
    last_condition: dict[str, Any] = {}

    def _read_condition() -> dict[str, Any] | None:
        nonlocal last_condition
        tenant = grpc.get_tenant_by_name(name=tenant_name)
        conditions = tenant.get("status", {}).get("conditions", []) if tenant else []
        last_condition = next((condition for condition in conditions if condition.get("type") == condition_type), {})
        reason = last_condition.get("reason", "")
        if reason in terminal_reasons:
            status = last_condition.get("status", "") or "<missing>"
            message = last_condition.get("message", "") or "<no message>"
            raise RuntimeError(
                f"Tenant {tenant_name} default networking is unavailable "
                f"(condition status={status}, reason={reason}): {message}"
            )
        return last_condition

    try:
        poll_until(
            fn=_read_condition,
            until=lambda condition: (
                condition is not None
                and condition.get("status") == expected_status
                and condition.get("reason") in successful_reasons
            ),
            retries=120,
            delay=5,
            description=f"Tenant {tenant_name} {condition_type}={expected_status}/{sorted(successful_reasons)}",
            resource_kind=WaitResourceKind.TENANT,
            resource_id=tenant_name,
        )
    except TimeoutError:
        status = last_condition.get("status", "") or "<missing>"
        reason = last_condition.get("reason", "") or "<missing>"
        message = last_condition.get("message", "") or "<no message>"
        raise TimeoutError(
            f"Tenant {tenant_name} did not reach {condition_type}={expected_status} "
            f"with reason in {sorted(successful_reasons)} "
            f"(last status={status}, reason={reason}, message={message})"
        ) from None
    return str(last_condition.get("reason", ""))


def read_installed_networking_mode(*, private_grpc: GRPCClient) -> bool:
    """Read the provider networking mode the installation stored at first start.

    Every consumer compares against this stored value, so deployed suites gate
    disabled-mode assertions on it instead of inferring the mode from a profile.
    ``emit_defaults`` is required: proto3 omits a false boolean from the JSON
    response, and disabled mode is exactly that case.
    """
    try:
        response = private_grpc.call(service=f"{PRIVATE_API}.InstallationSettings/Get", data={}, emit_defaults=True)
    except json.JSONDecodeError as err:
        raise RuntimeError(f"InstallationSettings/Get returned malformed JSON: {err}") from err
    if not isinstance(response, dict):
        raise RuntimeError("InstallationSettings/Get must return a JSON object")
    value = response.get("networkingProvisioningEnabled")
    if not isinstance(value, bool):
        # The value is untrusted API content and is never echoed: the reference
        # harness asserts that a malformed response cannot print its payload.
        raise RuntimeError("InstallationSettings/Get must return a boolean networkingProvisioningEnabled")
    return value


def security_group_cr_has_ingress_rule(spec: dict[str, Any], *, protocol: str = "tcp", port: int = 22) -> bool:
    """True when the SecurityGroup CR spec carries the rule.

    The Kubernetes CR stores rules in ``ingressRules`` with a lowercase protocol;
    the API representation uses ``ingress`` with the enum name.
    """
    return any(
        rule.get("protocol") == protocol and rule.get("portFrom") == port and rule.get("portTo") == port
        for rule in spec.get("ingressRules") or []
    )


def assert_no_network_jobs(*, k8s: K8sClient, resource: str, name: str, context: str) -> None:
    """Fail when the operator recorded any provider networking job on the resource.

    ``status.jobs`` is the operator's own record of every launch, so it is
    evidence that no task ran without depending on AAP access or job-pod timing.
    Use it only where every entry is a networking entry; a workload CR also
    records its own provision and deprovision jobs.
    """
    jobs = k8s.get_status_jobs(resource=resource, name=name)
    assert not jobs, f"{context}: no provider networking job may run, but {resource}/{name} records {jobs}"


def assert_no_network_attachment(*, k8s: K8sClient, target_kind: str, target_id: str) -> None:
    """Fail when a NetworkAttachment exists for the workload; disabled mode creates none."""
    items = k8s.list_json_all_namespaces(resource="networkattachments.osac.openshift.io").get("items", [])
    matching = [
        str(item.get("metadata", {}).get("name", ""))
        for item in items
        if item.get("spec", {}).get("target", {}).get("id") == target_id
        and item.get("spec", {}).get("target", {}).get("kind") == target_kind
    ]
    assert not matching, (
        f"provider networking is disabled, but NetworkAttachment(s) {matching} exist for {target_kind} {target_id}"
    )


def assert_no_default_external_access(*, private_grpc: GRPCClient, tenant: str) -> None:
    """Fail when onboarding created default external access while networking is disabled.

    Only the reserved default names of one tenant are checked: they cannot exist
    in disabled mode, and checking every ExternalIP would let unrelated work on
    the shared tenants fail this session-start assertion. The read gets a
    bounded retry budget for transient transport errors, like the other session
    waits; a successful read that carries a reserved name fails immediately.
    """

    def _default_external_access() -> list[str]:
        response = private_grpc.call(service=f"{PRIVATE_API}.ExternalIPs/List")
        names = [
            str(item.get("metadata", {}).get("name", ""))
            for item in response.get("items", [])
            if item.get("metadata", {}).get("tenant") == tenant
        ]
        return [name for name in names if name == "default-nat" or name.startswith("auto-eip-")]

    defaults = poll_until(
        fn=_default_external_access,
        until=lambda _defaults: True,
        retries=6,
        delay=5,
        description=f"the ExternalIP list of tenant {tenant}",
        retry_on_error=True,
        resource_kind=WaitResourceKind.TENANT,
        resource_id=tenant,
    )
    assert not defaults, f"provider networking is disabled, but tenant {tenant} has default external access {defaults}"


def wait_for_tenant_deletion(*, k8s: K8sClient, name: str) -> None:
    poll_until(
        fn=lambda: k8s.is_absent(resource="tenant", name=name),
        until=lambda v: v is True,
        retries=120,
        delay=5,
        description=f"Tenant {name} deletion",
        retry_on_error=True,
        resource_kind=WaitResourceKind.TENANT,
        resource_id=name,
    )


# CaaS cluster storage helpers


def wait_for_cluster_order_condition(
    *, k8s: K8sClient, name: str, condition_type: str, expected_status: str = "True"
) -> None:
    def _check() -> str:
        if k8s.is_absent(resource="clusterorder", name=name):
            raise AssertionError(f"ClusterOrder {name} disappeared before {condition_type}={expected_status}")
        phase: str = k8s.get_cluster_order_phase(name=name, checked=False)
        cond_status = k8s.get_cluster_order_condition_status(name=name, condition_type=condition_type, checked=False)
        if phase == "Failed" and cond_status != expected_status:
            raise AssertionError(f"ClusterOrder {name} entered Failed phase before {condition_type}={expected_status}")
        return cond_status

    poll_until(
        fn=_check,
        until=lambda v: v == expected_status,
        retries=120,
        delay=10,
        description=f"ClusterOrder {name} {condition_type}={expected_status}",
        retry_on_error=True,
        resource_kind=WaitResourceKind.CLUSTER_ORDER,
        resource_id=name,
    )


def wait_for_tenant_cluster_storage_entry(*, k8s: K8sClient, tenant_name: str, cluster_name: str) -> dict[str, Any]:
    def _check() -> dict[str, Any] | None:
        entries = k8s.get_tenant_cluster_storage(name=tenant_name, checked=False)
        for entry in entries:
            if entry.get("clusterName") == cluster_name and entry.get("ready") is True:
                return entry
        return None

    return poll_until(
        fn=_check,
        until=lambda v: v is not None,
        retries=60,
        delay=10,
        description=f"Tenant {tenant_name} clusterStorage entry for {cluster_name}",
        retry_on_error=True,
        resource_kind=WaitResourceKind.TENANT,
        resource_id=tenant_name,
    )


def wait_for_tenant_cluster_storage_entry_removed(*, k8s: K8sClient, tenant_name: str, cluster_name: str) -> None:
    poll_until(
        fn=lambda: all(
            entry.get("clusterName") != cluster_name for entry in k8s.get_tenant_cluster_storage(name=tenant_name)
        ),
        until=lambda v: v is True,
        retries=60,
        delay=10,
        description=f"Tenant {tenant_name} clusterStorage entry for {cluster_name} removed",
        retry_on_error=True,
        resource_kind=WaitResourceKind.TENANT,
        resource_id=tenant_name,
    )


# Storage resource helpers


def wait_for_storage_classes_by_tenant(*, k8s: K8sClient, tenant_name: str, min_count: int = 1) -> list[str]:
    return poll_until(
        fn=lambda: k8s.list_storage_class_names_by_tenant(tenant_name=tenant_name),
        until=lambda v: len(v) >= min_count,
        retries=120,
        delay=5,
        description=f"StorageClasses for tenant {tenant_name} (>= {min_count})",
        resource_kind=WaitResourceKind.TENANT,
        resource_id=tenant_name,
    )


def wait_for_storage_classes_removed(*, k8s: K8sClient, tenant_name: str) -> None:
    poll_until(
        fn=lambda: k8s.count_storage_classes_by_tenant(tenant_name=tenant_name),
        until=lambda v: v == 0,
        retries=120,
        delay=5,
        description=f"StorageClasses for tenant {tenant_name} removed",
        resource_kind=WaitResourceKind.TENANT,
        resource_id=tenant_name,
    )


def wait_for_secrets_removed(*, k8s: K8sClient, tenant_name: str, namespace: str) -> None:
    poll_until(
        fn=lambda: k8s.count_secrets_by_tenant(tenant_name=tenant_name, namespace=namespace),
        until=lambda v: v == 0,
        retries=120,
        delay=5,
        description=f"Secrets for tenant {tenant_name} in {namespace} removed",
        resource_kind=WaitResourceKind.NAMESPACE,
        resource_id=namespace,
    )


# BareMetalInstance helpers


def wait_for_bmi_cr(*, k8s: K8sClient, uuid: str) -> str:
    return poll_until(
        fn=lambda: k8s.get_baremetal_instance_name(uuid=uuid, checked=False),
        until=lambda v: v != "",
        retries=30,
        delay=2,
        description=f"BareMetalInstance CR for {uuid} to appear",
        resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
        resource_id=uuid,
    )


def wait_for_bmi_running(*, grpc: GRPCClient, bmi_id: str, retries: int = _BMI_RUNNING_RETRIES) -> None:
    def _check_state() -> str:
        state: str = grpc.get_baremetal_instance_state(bmi_id=bmi_id)
        assert "FAILED" not in state, f"BareMetalInstance {bmi_id} entered {state}"
        return state

    poll_until(
        fn=_check_state,
        until=lambda v: v == "BARE_METAL_INSTANCE_STATE_RUNNING",
        retries=retries,
        delay=_BMI_RUNNING_DELAY,
        description=f"{bmi_id} RUNNING",
        resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
        resource_id=bmi_id,
    )


@dataclass(frozen=True)
class HostRef:
    """A provisioning host: the BMH the inventory handed over to metal3.

    On every inventory backend the BMI's externalHostID names the BMH once
    a host is allocated, so the assertions below run identically on both:
    - metal3: the pre-existing BMH.
    - netbox: the bare-metal-fulfillment operator derives
      ``netbox-<device-id>`` and creates it on the fly.
    """

    namespace: str
    name: str


def wait_for_host_allocated(*, k8s: K8sClient, host: HostRef, expected_image_url: str | None = None) -> None:
    """Wait until the BMH is provisioned to a BMI and assert the allocation.

    Bundles into one wait+assert pass:
    - the BMH provisioning-state wait,
    - the image URL (``expected_image_url`` compares exactly; ``None`` only
      requires one to be set),
    - consumerRef non-empty,
    - online.
    """
    wait_for_bmh_provisioned(k8s=k8s, name=host.name, bmh_namespace=host.namespace)

    image_url: str = k8s.get_bmh_image_url(name=host.name, bmh_namespace=host.namespace)
    if expected_image_url is not None:
        assert image_url == expected_image_url, (
            f"BMH {host.name} image URL {image_url!r} does not match the expected {expected_image_url!r}"
        )
    else:
        assert image_url != "", f"BMH {host.name} has no image URL after provisioning"

    consumer_ref: str = k8s.get_bmh_consumer_ref(name=host.name, bmh_namespace=host.namespace)
    assert consumer_ref != "", f"BMH {host.name} has no consumerRef after allocation"

    online: str = k8s.get_bmh_online(name=host.name, bmh_namespace=host.namespace)
    assert online == "true", f"BMH {host.name} should be online after provisioning, got: {online}"


def host_consumer_ref(*, k8s: K8sClient, host: HostRef) -> str:
    """Return the BMH's consumerRef ("" when the host is free)."""
    return k8s.get_bmh_consumer_ref(name=host.name, bmh_namespace=host.namespace)


def wait_for_host_powered(*, k8s: K8sClient, host: HostRef, on: bool) -> None:
    """Wait until the BMH power state matches ``on``."""
    poll_until(
        fn=lambda: k8s.get_bmh_powered_on(name=host.name, bmh_namespace=host.namespace),
        until=lambda v: v == ("true" if on else "false"),
        retries=60,
        delay=5,
        description=f"{host.name} powered {'on' if on else 'off'}",
        resource_kind=WaitResourceKind.BARE_METAL_HOST,
        resource_id=host.name,
    )


def host_hardware_macs(*, k8s: K8sClient, host: HostRef) -> set[str]:
    """Return the lowercased MAC set of the BMH's inspected NICs."""
    return set(k8s.get_bmh_hardware_nics(name=host.name, bmh_namespace=host.namespace))


def assert_bmi_does_not_become_running(*, grpc: GRPCClient, bmi_id: str, retries: int = 36, delay: int = 10) -> str:
    """Observe that a BareMetalInstance never reaches RUNNING.

    Returns the last observed state. If the instance enters a FAILED state,
    returns immediately (inventory / scheduling failure).
    """
    last_state = ""
    for _ in range(retries):
        last_state = grpc.get_baremetal_instance_state(bmi_id=bmi_id)
        assert last_state != "BARE_METAL_INSTANCE_STATE_RUNNING", (
            f"BareMetalInstance {bmi_id} unexpectedly reached RUNNING with no free BMH"
        )
        if "FAILED" in last_state:
            return last_state
        time.sleep(delay)
    return last_state


def wait_for_bmi_running_after_recovery(*, grpc: GRPCClient, bmi_id: str) -> None:
    """Wait until a BMI reaches RUNNING, allowing a prior FAILED/pending state.

    Used after inventory is freed so an overflow instance can be scheduled.
    Unlike wait_for_bmi_running, does not fail-fast on FAILED.
    """
    poll_until(
        fn=lambda: grpc.get_baremetal_instance_state(bmi_id=bmi_id),
        until=lambda v: v == "BARE_METAL_INSTANCE_STATE_RUNNING",
        retries=_BMI_RUNNING_RETRIES,
        delay=_BMI_RUNNING_DELAY,
        description=f"{bmi_id} RUNNING after inventory recovery",
        resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
        resource_id=bmi_id,
    )


def wait_for_bmi_deletion(*, k8s: K8sClient, name: str) -> None:
    # 2700s (45min), not the old 1200s (20min): the deprovision AAP job this
    # blocks on retries with exponential backoff up to a 30-minute ceiling
    # (osac-operator's shared pkg/provisioning, BackoffMaxDelay) when it fails
    # -- e.g. under the AAP job-pod attach flakiness tracked in OSAC-3499. A
    # 20-minute window can time out here while the operator is still correctly
    # retrying and would have succeeded; 45 minutes gives it room for a worst-case
    # backoff wait plus job execution time, without silently swallowing an
    # actually-stuck deletion (still fails, just later).
    poll_until(
        fn=lambda: k8s.is_absent(resource="baremetalinstances.osac.openshift.io", name=name),
        until=lambda v: v is True,
        # Gone only on an exact NotFound; a failed read is retried, never taken as gone.
        retry_on_error=True,
        retries=270,
        delay=10,
        description=f"{name} BareMetalInstance deletion",
        resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
        resource_id=name,
    )


def wait_for_bmi_grpc_removal(*, grpc: GRPCClient, uuid: str) -> None:
    poll_until(
        fn=lambda: uuid not in grpc.list_baremetal_instance_ids(),
        until=lambda v: v is True,
        retries=60,
        delay=5,
        description=f"{uuid} removed from gRPC BareMetalInstance list",
        resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
        resource_id=uuid,
    )


def wait_for_bmh_provisioned(*, k8s: K8sClient, name: str, bmh_namespace: str) -> None:
    def _check() -> str:
        state: str = k8s.get_bmh_provisioning_state(name=name, bmh_namespace=bmh_namespace)
        assert state != "error", f"BMH {name} entered error state"
        return state

    poll_until(
        fn=_check,
        until=lambda v: v == "provisioned",
        retries=120,
        delay=10,
        description=f"{name} BMH provisioned",
        resource_kind=WaitResourceKind.BARE_METAL_HOST,
        resource_id=name,
    )


def wait_for_bmh_available(*, k8s: K8sClient, name: str, bmh_namespace: str) -> None:
    def _check() -> str:
        state: str = k8s.get_bmh_provisioning_state(name=name, bmh_namespace=bmh_namespace)
        assert state != "error", f"BMH {name} entered error state"
        return state

    poll_until(
        fn=_check,
        until=lambda v: v in ("available", "ready"),
        retries=120,
        delay=10,
        description=f"{name} BMH available",
        resource_kind=WaitResourceKind.BARE_METAL_HOST,
        resource_id=name,
    )


@contextmanager
def registered_ssh_key_secret(cli: OsacCLI, public_key: str, name: str) -> Iterator[str]:
    """Register an SSH public key as a tenant Secret and clean it up afterward.

    The CLI --ssh-key flag and spec.ssh_key reference take the Secret name.
    """
    with tempfile.NamedTemporaryFile(mode="w", prefix="bmi-e2e-key-", suffix=".pub") as key_file:
        key_file.write(public_key)
        key_file.flush()
        cli.create_secret(name=name, from_files={"public_key": key_file.name}, secret_type="ssh-public-key")

    try:
        yield name
    finally:
        try:
            cli.delete_secret(name=name)
        except Exception as e:
            print(f"WARNING: Failed to delete SSH-key Secret {name}: {e}")
