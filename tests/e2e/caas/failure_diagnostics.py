"""Management and guest diagnostics captured by the CaaS pytest failure snapshot."""

from __future__ import annotations

import base64
import json
import os
import re
import shlex
import subprocess
import time
from collections.abc import Callable, Iterable, Iterator
from dataclasses import replace
from datetime import UTC, datetime
from functools import lru_cache, partial
from itertools import chain
from pathlib import Path
from threading import Lock
from typing import Any

import yaml

from tests.e2e.core.failure_snapshot import (
    SourceFn,
    Window,
    collect_k8s_state,
    pod_logs,
    record_error,
    safe_filename,
    write_json,
    write_text,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.runner import run

CAAS_COMMAND_TIMEOUT_S = 5
_CLUSTER_ORDERS = "clusterorders.osac.openshift.io"
_CAPI_RESOURCES = (
    "agentmachines.capi-provider.agent-install.openshift.io",
    "machines.cluster.x-k8s.io",
    "agentclusters.capi-provider.agent-install.openshift.io",
    "agentmachinetemplates.capi-provider.agent-install.openshift.io",
    "clusters.cluster.x-k8s.io",
    "machinesets.cluster.x-k8s.io",
    "machinedeployments.cluster.x-k8s.io",
)
_CAPI_BUDGET_S = 15
_REPLICA_STATUS = ("replicas", "readyReplicas", "availableReplicas", "updatedReplicas", "upToDateReplicas")
_CAPI_STATUS_FIELDS = {
    "AgentCluster": ("ready",),
    "AgentMachine": ("ready", "failureReason"),
    "AgentMachineTemplate": (),
    "Cluster": ("phase", "infrastructureReady", "controlPlaneReady", "failureReason", "observedGeneration"),
    "Machine": ("phase", "bootstrapReady", "infrastructureReady", "failureReason", "observedGeneration"),
    "MachineSet": (*_REPLICA_STATUS, "failureReason", "observedGeneration"),
    "MachineDeployment": (*_REPLICA_STATUS, "phase", "observedGeneration"),
}
_ASSISTED_NAMESPACE = "multicluster-engine"
_ASSISTED_SERVICE = "assisted-service"
_ASSISTED_LOG_BUDGET_S = 15
_ASSISTED_LOG_TAIL = 1500
_ASSISTED_LOG_BYTES = 256 * 1024
_GUEST_ASSISTED_NAMESPACE = "assisted-installer"
_GUEST_ASSISTED_BUDGET_S = 15
_GUEST_ASSISTED_REQUEST_S = 2
_GUEST_ASSISTED_PODS = 8
_GUEST_ASSISTED_CONTAINERS = 16
_GUEST_REFERENCES = 4
_GUEST_POD_PHASES = ("Pending", "Running", "Succeeded", "Failed", "Unknown")
_GUEST_CONTAINER_REASONS = (
    "Completed",
    "Error",
    "OOMKilled",
    "ContainerCannotRun",
    "StartError",
    "CrashLoopBackOff",
    "ContainerCreating",
    "ImagePullBackOff",
    "ErrImagePull",
    "CreateContainerConfigError",
    "PodInitializing",
)
_DNS_NAME = re.compile(r"[a-z0-9](?:[a-z0-9.-]{0,251}[a-z0-9])?")
_CONDITION_TOKEN = re.compile(r"[A-Za-z0-9_.-]{1,64}")
_CONTAINER_TIMESTAMP = re.compile(r"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]{1,9})?Z")
# Assisted Service instruction_manager.go, inventory.go and hostutil/update_host.go
# log these events alongside arguments, command output or database updates.
_ASSISTED_STEP_TYPES = frozenset(
    [
        "connectivity-check",
        "execute",
        "inventory",
        "install",
        "free-network-addresses",
        "dhcp-lease-allocate",
        "api-vip-connectivity-check",
        "tang-connectivity-check",
        "ntp-synchronizer",
        "installation-disk-speed-check",
        "container-image-availability",
        "domain-resolution",
        "stop-installation",
        "logs-gather",
        "next-step-runner",
        "upgrade-agent",
        "download-boot-artifacts",
        "reboot-for-reclaim",
        "verify-vips",
    ]
)
_ASSISTED_HOST_STATES = frozenset(
    [
        "discovering",
        "known",
        "disconnected",
        "insufficient",
        "disabled",
        "preparing-for-installation",
        "preparing-failed",
        "preparing-successful",
        "pending-for-input",
        "installing",
        "installing-in-progress",
        "installing-pending-user-action",
        "resetting-pending-user-action",
        "installed",
        "error",
        "resetting",
        "added-to-existing-cluster",
        "cancelled",
        "binding",
        "unbinding",
        "unbinding-pending-user-action",
        "known-unbound",
        "disconnected-unbound",
        "insufficient-unbound",
        "disabled-unbound",
        "discovering-unbound",
        "reclaiming",
        "reclaiming-rebooting",
    ]
)
_HOST_UUID = re.compile(r"[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}", re.IGNORECASE)
_ASSISTED_STEP_SENT = re.compile(r"Submitting step <([a-z-]+)> id <[^>]+> to infra_env <[^>]+> host <([^>]+)>")
_ASSISTED_STEP_REPLY = re.compile(
    r"Received step reply <([a-z-]+)-[0-9a-f]{8}> from infra-env <[^>]+> host <([^>]+)>"
    r" exit-code <(-?[0-9]{1,10})> stderr <"
)
_ASSISTED_HOST_UPDATE = re.compile(
    r"host (\S+) from infra env \S+ has been updated with the following updates \[status ([a-z-]+) status_info "
)
_ASSISTED_ERRORS = {
    "Failed to unbind host <": "unbind-failed",
    "Failed to download boot artifacts to reclaim host ": "reclaim-download-failed",
    "failed to refresh host state": "host-refresh-failed",
}
# The next_step_runner uses logrus and emits these diagnostics in assisted-installer-agent.
_GUEST_STEP_FAILURE = re.compile(r"Step execution failed \(exit code (-?[0-9]{1,10})\): <([a-z-]+)-[0-9a-f]{8}>,")
_GUEST_LOG_EVENTS = {
    "Download boot artifacts completed successfully.": "boot-artifacts-ready",
    "failed downloading boot artifacts: ": "boot-artifacts-download-failed",
    "failed creating bootloader config file on host: ": "bootloader-config-failed",
    "Error posting step reply: ": "step-reply-post-failed",
    "next step runner exiting": "step-runner-exited",
}


def _list_args(resource: str, namespace: str) -> tuple[str, ...]:
    return ("get", resource, "-n", namespace, "-o", "json")


def _shared_list(k8s: K8sClient, resource: str, namespace: str) -> Callable[[Window], str]:
    """Coalesce concurrent discovery reads for one capture, including failed reads."""
    lock = Lock()

    @lru_cache(maxsize=1)
    def read(window: Window) -> tuple[str, str | None]:
        try:
            return run(
                *k8s.base_args(), *_list_args(resource, namespace), timeout=window.timeout(CAAS_COMMAND_TIMEOUT_S)
            ), None
        except Exception as exc:
            # Cache only the error type. A shared exception could retain raw CLI output.
            return "", type(exc).__name__

    def get(window: Window) -> str:
        with lock:
            output, error = read(window)
        if error is not None:
            raise RuntimeError(f"discovery read failed ({error})")
        return output

    return get


def snapshot_sources(k8s: K8sClient, namespace: str) -> dict[str, SourceFn]:
    """Build the CaaS sources for a module using one list per shared resource per capture."""
    orders = _shared_list(k8s, _CLUSTER_ORDERS, namespace)
    assisted_pods = _shared_list(k8s, "pods", _ASSISTED_NAMESPACE)
    return {
        "caas-assisted-service": _assisted_service_source(k8s, assisted_pods),
        "caas": _management_source(k8s, namespace, orders, assisted_pods),
        "caas-guest": _guest_source(k8s, orders),
    }


def _pick(value: dict[str, Any], fields: Iterable[str]) -> dict[str, Any]:
    return {field: value[field] for field in fields if field in value and type(value[field]) in (str, bool, int)}


def _capi_state(value: dict[str, Any], kind: str, identity: dict[str, Any]) -> dict[str, Any]:
    metadata = value.get("metadata") or {}
    identity["labels"] = _pick(metadata.get("labels") or {}, ("cluster.x-k8s.io/cluster-name",))
    annotations = metadata.get("annotations") or {}
    identity["annotations"] = _pick(annotations, ("hypershift.openshift.io/nodePool",))
    # The provider uses the presence of this hook to block Machine termination.
    hook = "pre-terminate.delete.hook.machine.cluster.x-k8s.io/agentmachine"
    if hook in annotations:
        identity["annotations"][hook] = ""
    if "ownerReferences" in identity:
        identity["ownerReferences"] = [
            _pick(ref, ("apiVersion", "kind", "name", "uid", "controller", "blockOwnerDeletion"))
            for ref in identity["ownerReferences"]
        ]

    def refs(data: dict[str, Any], *names: str) -> dict[str, Any]:
        fields = ("apiVersion", "apiGroup", "kind", "name", "namespace", "uid")
        return {name: _pick(data[name], fields) for name in names if data.get(name)}

    def conditions(data: dict[str, Any]) -> dict[str, Any]:
        # Condition messages may contain controller errors and arbitrary upstream payloads.
        projected = []
        for condition in data.get("conditions") or []:
            fields = _pick(condition, ("lastTransitionTime", "observedGeneration"))
            for key in ("type", "status", "reason", "severity"):
                if isinstance(token := condition.get(key), str) and _CONDITION_TOKEN.fullmatch(token):
                    fields[key] = token
            projected.append(fields)
        return {"conditions": projected} if projected else {}

    spec = value.get("spec") or {}
    safe_spec = {
        **_pick(spec, ("clusterName", "replicas", "version")),
        **refs(spec, "infrastructureRef", "controlPlaneRef"),
    }
    template_spec = (spec.get("template") or {}).get("spec") or {}
    if template_ref := refs(template_spec, "infrastructureRef"):
        safe_spec["template"] = {"spec": template_ref}
    status = value.get("status") or {}
    safe_status = {
        **_pick(status, _CAPI_STATUS_FIELDS[kind]),
        **conditions(status),
        **refs(status, "agentRef", "clusterDeploymentReference", "nodeRef"),
    }
    for version in ("v1beta2", "deprecated"):
        if not (nested := status.get(version)):
            continue
        if version == "deprecated":
            if v1beta1 := nested.get("v1beta1"):
                safe_status[version] = {"v1beta1": {**_pick(v1beta1, _CAPI_STATUS_FIELDS[kind]), **conditions(v1beta1)}}
        else:
            safe_status[version] = {**_pick(nested, _CAPI_STATUS_FIELDS[kind]), **conditions(nested)}
    if initialization := status.get("initialization"):
        safe_status["initialization"] = _pick(
            initialization, ("bootstrapDataSecretCreated", "infrastructureProvisioned", "controlPlaneInitialized")
        )
    return {
        "apiVersion": value.get("apiVersion"),
        "kind": kind,
        "metadata": identity,
        "spec": safe_spec,
        "status": safe_status,
    }


def _resource_state(value: dict[str, Any]) -> dict[str, Any]:
    """Keep approved identity, ownership, status and guest networking configuration."""
    if "items" in value:
        return {
            "apiVersion": value.get("apiVersion"),
            "kind": value.get("kind"),
            "items": [_resource_state(item) for item in value["items"]],
        }
    metadata = value.get("metadata") or {}
    identity = {
        key: metadata[key]
        for key in (
            "name",
            "namespace",
            "uid",
            "resourceVersion",
            "generation",
            "creationTimestamp",
            "deletionTimestamp",
            "deletionGracePeriodSeconds",
            "labels",
            "ownerReferences",
            "finalizers",
        )
        if key in metadata
    }
    identity["annotations"] = {
        key: item
        for key, item in (metadata.get("annotations") or {}).items()
        if key in ("osac.openshift.io/tenant", "osac.openshift.io/owner-reference")
    }
    kind = value.get("kind")
    if kind in _CAPI_STATUS_FIELDS:
        return _capi_state(value, kind, identity)
    status = value.get("status") or {}
    status_fields = {
        "ClusterOrder": (
            "observedVersion",
            "upgradeObservation",
            "phase",
            "phaseTransitionTime",
            "conditions",
            "clusterReference",
            "nodeRequests",
            "provisioningJobs",
            "clusterStorageJobs",
            "addOnOperatorJobs",
            "fulfillmentTrustBundleHash",
            "desiredConfigVersion",
            "apiEndpoint",
            "ingressEndpoint",
            "apiURL",
            "consoleURL",
            "apiDNSRecordsPublishedTime",
            "apiDNSHostedClusterName",
            "ingressDNSHostedClusterName",
            "ingressAllocatedAddress",
            "jobs",
            "desiredWorkers",
            "currentWorkers",
            "readyWorkers",
            "workers",
        ),
        "Agent": ("conditions", "progress", "validationsInfo"),
        "InfraEnv": ("conditions", "agentLabelSelector", "createdTime"),
        "HostedCluster": (
            "conditions",
            "version",
            "controlPlaneVersion",
            "controlPlaneEndpoint",
            "kubeconfig",
            "ignitionEndpoint",
        ),
        "HostedControlPlane": (
            "conditions",
            "ready",
            "initialized",
            "externalManagedControlPlane",
            "controlPlaneEndpoint",
            "releaseImage",
            "version",
            "controlPlaneVersion",
            "versionStatus",
            "lastReleaseImageTransitionTime",
            "kubeConfig",
            "nodeCount",
            "initialization",
        ),
        "NodePool": ("conditions", "replicas", "version", "nodesInfo"),
        "Node": ("conditions", "addresses", "capacity", "allocatable", "nodeInfo"),
        "Pod": (
            "phase",
            "conditions",
            "reason",
            "message",
            "hostIP",
            "hostIPs",
            "podIP",
            "podIPs",
            "startTime",
            "containerStatuses",
            "initContainerStatuses",
            "ephemeralContainerStatuses",
            "qosClass",
        ),
        "CertificateSigningRequest": ("conditions",),
        "ClusterVersion": ("conditions", "desired", "history", "observedGeneration"),
        "ClusterOperator": ("conditions", "versions", "relatedObjects"),
        "Service": ("conditions", "loadBalancer"),
        "IPAddressPool": ("assignedIPv4", "assignedIPv6", "availableIPv4", "availableIPv6"),
        "L2Advertisement": (),
        "EndpointSlice": (),
        "Event": (),
    }.get(kind, ())
    status = {key: status[key] for key in status_fields if key in status}
    if kind == "Agent":
        debug = (value.get("status") or {}).get("debugInfo") or {}
        status["debugInfo"] = {key: debug[key] for key in ("state", "stateInfo") if key in debug}
    elif kind == "CertificateSigningRequest":
        status = {"conditions": status.get("conditions", [])}
    result = {"apiVersion": value.get("apiVersion"), "kind": kind, "metadata": identity, "status": status}
    safe_spec = {
        "CertificateSigningRequest": ("username", "groups", "signerName", "usages"),
        "Service": ("type", "clusterIP", "loadBalancerIP", "externalTrafficPolicy", "ports", "selector"),
        "IPAddressPool": ("addresses", "autoAssign", "avoidBuggyIPs"),
        "L2Advertisement": ("ipAddressPools", "ipAddressPoolSelectors", "interfaces", "nodeSelectors"),
        "NodePool": ("clusterName", "replicas"),
    }.get(kind, ())
    if safe_spec:
        result["spec"] = {key: item for key, item in value.get("spec", {}).items() if key in safe_spec}
    for key in (
        "addressType",
        "endpoints",
        "ports",
        "involvedObject",
        "reason",
        "message",
        "type",
        "firstTimestamp",
        "lastTimestamp",
        "eventTime",
        "count",
        "series",
    ):
        if key in value:
            result[key] = value[key]
    return result


def _collect_state(directory: Path, name: str, command: Callable[..., str], *args: str) -> dict[str, Any]:
    """Apply the CaaS projection through the shared Kubernetes collector."""
    return collect_k8s_state(directory, name, command, _resource_state, *args)


def _pod_logs_legacy(
    directory: Path, prefix: str, namespace: str, pods: dict[str, Any], command: Callable[..., str], window: Window
) -> None:
    since = window.log_start.isoformat().replace("+00:00", "Z")
    for pod in pods.get("items", []):
        name = pod["metadata"]["name"]
        pod_name = safe_filename(name)
        if pod_name != name:
            # Preserve identity when a long pod name is shortened for the filename.
            pod_name = f"{pod_name[:63]}-{hashlib.sha256(name.encode()).hexdigest()[:16]}"
        spec = pod.get("spec", {})
        for container in [*spec.get("containers", []), *spec.get("initContainers", [])]:
            if (
                window.failure_at is not None
                and namespace == _ASSISTED_NAMESPACE
                and container["name"] == _ASSISTED_SERVICE
            ):
                # The failure-only Assisted Service source projects these logs before writing them.
                continue
            for previous in (False, True):
                filename = (
                    f"{prefix}__{pod_name}__{safe_filename(container['name'])}__{'previous' if previous else 'current'}"
                )
                try:
                    window.timeout()
                    text = command(
                        "logs",
                        name,
                        "-n",
                        namespace,
                        "-c",
                        container["name"],
                        "--timestamps",
                        f"--since-time={since}",
                        "--tail=2000",
                        *(["--previous"] if previous else []),
                    )
                    write_text(directory, f"{filename}.log", text)
                except Exception as exc:
                    record_error(directory, filename, f"pod log unavailable ({type(exc).__name__})")
                if window.deadline is not None and time.monotonic() >= window.deadline:
                    return


def _pod_logs(
    directory: Path, prefix: str, namespace: str, pods: dict[str, Any], command: Callable[..., str], window: Window
) -> None:
    """CaaS policy wrapper around the shared pod-log collector."""
    pod_logs(
        directory,
        prefix,
        namespace,
        pods,
        command,
        window,
        skip_container=lambda ns, container: (
            window.failure_at is not None and ns == _ASSISTED_NAMESPACE and container == _ASSISTED_SERVICE
        ),
    )


def _hosted_references(orders: dict[str, Any]) -> list[tuple[str, str]]:
    references = set()
    for order in orders.get("items", []):
        if not isinstance(order, dict) or not isinstance(status := order.get("status"), dict):
            continue
        if not isinstance(ref := status.get("clusterReference"), dict):
            continue
        namespace, name = ref.get("namespace"), ref.get("hostedClusterName")
        if (
            isinstance(namespace, str)
            and isinstance(name, str)
            and _DNS_NAME.fullmatch(namespace)
            and _DNS_NAME.fullmatch(name)
        ):
            references.add((namespace, name))
    return sorted(references)


def _control_plane_namespace(hosted_namespace: str, name: str) -> str:
    return f"{hosted_namespace}-{name.replace('.', '-')}"


def _logrus_message(payload: str) -> str:
    try:
        if payload.startswith("{"):
            entry = json.loads(payload)
            message = entry.get("msg") if isinstance(entry, dict) else None
        else:
            message = next((field[4:] for field in shlex.split(payload) if field.startswith("msg=")), None)
    except (ValueError, RecursionError):
        return ""
    return message if isinstance(message, str) else ""


def _assisted_log_event(payload: str, hosts: dict[str, int]) -> dict[str, str | int]:
    """Project known logrus messages to fixed event names, enums and exit codes."""
    message = _logrus_message(payload)

    def host_key(host: str) -> dict[str, int]:
        # A per-snapshot alias lets reviewers pair step submissions and replies without publishing host IDs.
        if _HOST_UUID.fullmatch(host):
            return {"host": hosts.setdefault(host.lower(), len(hosts) + 1)}
        return {}

    if (reply := _ASSISTED_STEP_REPLY.match(message)) and reply[1] in _ASSISTED_STEP_TYPES:
        exit_code = int(reply[3])
        if -(2**31) <= exit_code < 2**31:
            return {"event": "step-reply", "step": reply[1], "exitCode": exit_code, **host_key(reply[2])}
    if (step := _ASSISTED_STEP_SENT.match(message)) and step[1] in _ASSISTED_STEP_TYPES:
        return {"event": "step-submitted", "step": step[1], **host_key(step[2])}
    if (state := _ASSISTED_HOST_UPDATE.match(message)) and state[2] in _ASSISTED_HOST_STATES:
        return {"event": "host-state", "state": state[2], **host_key(state[1])}
    for prefix, event in _ASSISTED_ERRORS.items():
        if message.startswith(prefix):
            return {"event": event}
    return {}


def _guest_log_event(payload: str) -> dict[str, str | int]:
    message = _logrus_message(payload)
    if (match := _GUEST_STEP_FAILURE.match(message)) and match[2] in _ASSISTED_STEP_TYPES:
        exit_code = int(match[1])
        if -(2**31) <= exit_code < 2**31:
            return {"event": "step-execution-failed", "step": match[2], "exitCode": exit_code}
    for prefix, event in _GUEST_LOG_EVENTS.items():
        if message == prefix or (prefix.endswith(" ") and message.startswith(prefix)):
            return {"event": event}
    return {}


def _timestamp(value: object) -> datetime | None:
    if isinstance(value, str) and _CONTAINER_TIMESTAMP.fullmatch(value):
        try:
            return datetime.fromisoformat(value)
        except ValueError:
            pass
    return None


def _windowed_log_lines(output: str, start: datetime, stop: datetime) -> Iterator[tuple[str, str]]:
    for line in output.splitlines():
        stamp, separator, payload = line.partition(" ")
        if separator and (timestamp := _timestamp(stamp)) is not None and start <= timestamp < stop:
            yield stamp, payload


def _failure_container_log(
    command: Callable[..., str],
    namespace: str,
    pod: str,
    container: str,
    since: str,
    *,
    previous: bool,
    tail: int,
    limit_bytes: int,
) -> str:
    return command(
        "logs",
        f"pod/{pod}",
        "-c",
        container,
        "-n",
        namespace,
        "--timestamps",
        f"--since-time={since}",
        f"--tail={tail}",
        f"--limit-bytes={limit_bytes}",
        *(["--previous"] if previous else []),
    )


def _assisted_service_source(k8s: K8sClient, read_pods: Callable[[Window], str]) -> SourceFn:
    """Collect a bounded, failure-only projection independently of the CAPI reads."""

    def source(directory: Path, window: Window) -> None:
        if (stop := window.failure_at) is None:
            return
        log_window = replace(
            window, deadline=min(window.deadline or float("inf"), time.monotonic() + _ASSISTED_LOG_BUDGET_S)
        )

        def command(*args: str) -> str:
            return run(*k8s.base_args(), *args, timeout=log_window.timeout(CAAS_COMMAND_TIMEOUT_S))

        try:
            pods = json.loads(read_pods(window))["items"]
        except Exception as exc:
            record_error(directory, _ASSISTED_SERVICE, f"pod discovery failed ({type(exc).__name__})")
            return
        # The MCE Assisted Service Deployment selects app=assisted-service and runs one replica.
        targets = sorted(
            (
                pod
                for pod in pods
                if isinstance(pod, dict)
                and isinstance(metadata := pod.get("metadata"), dict)
                and metadata.get("namespace") == _ASSISTED_NAMESPACE
                and (metadata.get("labels") or {}).get("app") == _ASSISTED_SERVICE
                and isinstance(name := metadata.get("name"), str)
                and _DNS_NAME.fullmatch(name)
                and any(
                    container.get("name") == _ASSISTED_SERVICE
                    for container in pod.get("spec", {}).get("containers", [])
                )
            ),
            key=lambda pod: pod["metadata"].get("creationTimestamp", ""),
            reverse=True,
        )
        if len(targets) > 2:
            record_error(directory, _ASSISTED_SERVICE, "pod limit reached; additional deployment pods omitted")
        if not targets:
            record_error(directory, _ASSISTED_SERVICE, "no deployment pods found")
        start = window.started_at
        since = start.isoformat().replace("+00:00", "Z")
        hosts: dict[str, int] = {}
        for pod in targets[:2]:
            name = pod["metadata"]["name"]
            restarted = any(
                status["name"] == _ASSISTED_SERVICE and status.get("restartCount", 0) > 0
                for status in (pod.get("status") or {}).get("containerStatuses", [])
            )
            for instance in ("current", "previous") if restarted else ("current",):
                filename = f"log-{_ASSISTED_SERVICE}-{safe_filename(name)}-{instance}"
                try:
                    output = _failure_container_log(
                        command,
                        _ASSISTED_NAMESPACE,
                        name,
                        _ASSISTED_SERVICE,
                        since,
                        previous=instance == "previous",
                        tail=_ASSISTED_LOG_TAIL,
                        limit_bytes=_ASSISTED_LOG_BYTES,
                    )
                    write_json(
                        directory,
                        f"{filename}.json",
                        {
                            "since": since,
                            "until": stop.isoformat(),
                            "events": [
                                {"timestamp": stamp, **event}
                                for stamp, payload in _windowed_log_lines(output, start, stop)
                                if (event := _assisted_log_event(payload, hosts))
                            ],
                        },
                    )
                except Exception as exc:
                    # kubectl can attach log payloads to a failed command.
                    record_error(directory, filename, f"log capture failed ({type(exc).__name__})")

    return source


def _management_source(
    k8s: K8sClient, namespace: str, read_orders: Callable[[Window], str], read_assisted_pods: Callable[[Window], str]
) -> SourceFn:
    """CaaS resources and hosted/controller namespace logs while the test's workers still exist."""

    def source(directory: Path, window: Window) -> None:
        def command(*args: str) -> str:
            if args == _list_args(_CLUSTER_ORDERS, namespace):
                return read_orders(window)
            if args == _list_args("pods", _ASSISTED_NAMESPACE):
                return read_assisted_pods(window)
            return run(*k8s.base_args(), *args, timeout=window.timeout(CAAS_COMMAND_TIMEOUT_S))

        orders = _collect_state(directory, "caas-clusterorders", command, _CLUSTER_ORDERS, "-n", namespace)
        agent_namespace = os.environ.get("OSAC_AGENT_NAMESPACE") or namespace
        for resource, target in (
            ("agents.agent-install.openshift.io", agent_namespace),
            ("infraenvs.agent-install.openshift.io", namespace),
        ):
            _collect_state(directory, f"caas-{target}-{resource}", command, resource, "-n", target)
        namespaces = {
            namespace,
            agent_namespace,
            _ASSISTED_NAMESPACE,
            "hypershift",
            *os.environ.get("OSAC_LOG_NAMESPACES", "").split(),
        }
        hosted_namespaces = set()
        control_plane_namespaces = set()
        collected = set()
        for hosted_namespace, name in _hosted_references(orders):
            control_plane = _control_plane_namespace(hosted_namespace, name)
            hosted_namespaces.update((hosted_namespace, control_plane))
            control_plane_namespaces.add(control_plane)
            for resource, target in (
                ("hostedclusters.hypershift.openshift.io", hosted_namespace),
                ("nodepools.hypershift.openshift.io", hosted_namespace),
                ("hostedcontrolplanes.hypershift.openshift.io", control_plane),
            ):
                if (resource, target) not in collected:
                    _collect_state(directory, f"caas-{target}-{resource}", command, resource, "-n", target)
                    collected.add((resource, target))
        if window.failure_at is not None:
            targets = sorted(control_plane_namespaces)
            if len(targets) > _GUEST_REFERENCES:
                record_error(
                    directory, "caas-capi", "hosted control-plane limit reached; additional namespaces omitted"
                )
            capi_deadline = min(window.deadline or float("inf"), time.monotonic() + _CAPI_BUDGET_S)

            def capi(*args: str) -> str:
                remaining = capi_deadline - time.monotonic()
                if remaining <= 0:
                    raise TimeoutError("CAPI snapshot deadline reached")
                return run(*k8s.base_args(), *args, timeout=min(CAAS_COMMAND_TIMEOUT_S, remaining))

            # Collect baseline objects for each control plane before the rest of the ownership chain.
            for resource in _CAPI_RESOURCES:
                if time.monotonic() >= capi_deadline:
                    record_error(directory, "caas-capi", "deadline reached; remaining resources omitted")
                    break
                for target in targets[:_GUEST_REFERENCES]:
                    _collect_state(directory, f"caas-{target}-{resource}", capi, resource, "-n", target)
        namespaces.update(hosted_namespaces)
        pods_by_namespace = {}
        for target in sorted(namespaces, key=lambda target: (target not in hosted_namespaces, target)):
            prefix = f"caas-{target}"
            pods_by_namespace[target] = _collect_state(directory, f"{prefix}-pods", command, "pods", "-n", target)
            _collect_state(directory, f"{prefix}-events", command, "events", "-n", target)
        for target, pods in pods_by_namespace.items():
            _pod_logs(directory, f"caas-{target}", target, pods, command, window)

    return source


def _has_guest_context(kubeconfig: bytes) -> bool:
    """Require a self-contained guest context so client-go cannot use its default configuration."""
    __tracebackhide__ = True
    try:
        config = yaml.safe_load(kubeconfig)
    except yaml.YAMLError:
        return False
    if not isinstance(config, dict) or not (context_name := config.get("current-context")):
        return False

    def find(section: str, name: str, field: str) -> dict[str, Any]:
        matches = [entry[field] for entry in config.get(section, []) if entry["name"] == name]
        return matches[0] if len(matches) == 1 else {}

    context = find("contexts", context_name, "context")
    cluster = find("clusters", context.get("cluster"), "cluster")
    user = find("users", context.get("user"), "user")
    return (
        cluster.get("server", "").startswith("https://")
        and not cluster.get("certificate-authority")
        and not any(user.get(key) for key in ("exec", "auth-provider", "tokenFile", "client-certificate", "client-key"))
        and bool(user.get("token") or (user.get("client-certificate-data") and user.get("client-key-data")))
    )


class _GuestKubeconfigError(ValueError):
    """A fixed diagnostic about an unusable guest kubeconfig reference."""


def caas_guest_kubeconfig(management: Callable[..., str], hosted_namespace: str, name: str) -> bytes:
    """Read and validate only the guest kubeconfig referenced by the named HostedControlPlane."""
    __tracebackhide__ = True
    namespace = _control_plane_namespace(hosted_namespace, name)
    hcp = json.loads(
        management("get", "hostedcontrolplanes.hypershift.openshift.io", name, "-n", namespace, "-o", "json")
    )
    reference = (hcp.get("status") or {}).get("kubeConfig") or {}
    if not reference.get("name") or not reference.get("key"):
        raise _GuestKubeconfigError("HostedControlPlane has no kubeconfig reference")
    secret = json.loads(management("get", "secret", reference["name"], "-n", namespace, "-o", "json"))
    kubeconfig = base64.b64decode(secret["data"][reference["key"]], validate=True)
    if not _has_guest_context(kubeconfig):
        raise _GuestKubeconfigError("referenced guest kubeconfig has no usable context")
    return kubeconfig


def _guest_command(
    kubeconfig: bytes, window: Window, *args: str, binary: str = "kubectl", timeout_s: float = CAAS_COMMAND_TIMEOUT_S
) -> str:
    __tracebackhide__ = True
    try:
        result = subprocess.run(
            [binary, "--kubeconfig=/dev/stdin", *args],
            input=kubeconfig,
            stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL,
            timeout=window.timeout(timeout_s),
            check=False,
        )
    except subprocess.TimeoutExpired:
        # TimeoutExpired may contain captured stdout.
        result = None
    except OSError:
        raise RuntimeError("guest API process unavailable") from None
    if result is None:
        raise TimeoutError("guest API command timed out")
    if result.returncode:
        raise RuntimeError(f"guest API command exited {result.returncode}")
    return result.stdout.decode(errors="replace")


def _guest_container_state(status: dict[str, Any]) -> dict[str, Any]:
    if not isinstance(status, dict):
        return {}
    for kind in ("terminated", "running", "waiting"):
        if not isinstance(state := status.get(kind), dict):
            continue
        result: dict[str, Any] = {"state": kind}
        if state.get("reason") in _GUEST_CONTAINER_REASONS:
            result["reason"] = state["reason"]
        for key in ("exitCode", "signal"):
            if type(value := state.get(key)) is int and -(2**31) <= value < 2**31:
                result[key] = value
        for key in ("startedAt", "finishedAt"):
            if _timestamp(state.get(key)) is not None:
                result[key] = state[key]
        return result
    return {}


def _guest_assisted_pods(directory: Path, guest_prefix: str, kubeconfig: bytes, window: Window) -> list[dict[str, Any]]:
    namespace = _GUEST_ASSISTED_NAMESPACE
    prefix = f"{guest_prefix}-{namespace}"
    command = partial(_guest_command, kubeconfig, window, timeout_s=_GUEST_ASSISTED_REQUEST_S)
    __tracebackhide__ = True
    try:
        # A raw list with a limit returns just one page; kubectl get otherwise follows all pages.
        response = json.loads(
            command("get", "--raw", f"/api/v1/namespaces/{namespace}/pods?limit={_GUEST_ASSISTED_PODS}")
        )
        items = response["items"]
        metadata = response.get("metadata") or {}
        if not isinstance(items, list) or not isinstance(metadata, dict):
            raise ValueError("expected a pod list")
    except Exception as exc:
        record_error(directory, prefix, f"pod list unavailable ({type(exc).__name__})")
        return []
    if not items:
        record_error(directory, prefix, "no pods present at the failure snapshot")
    if len(items) > _GUEST_ASSISTED_PODS or metadata.get("continue"):
        record_error(directory, prefix, "pod limit reached; additional pods omitted")
    pods = []
    remaining = _GUEST_ASSISTED_CONTAINERS
    container_limit = False
    for pod in items[:_GUEST_ASSISTED_PODS]:
        if not isinstance(pod, dict) or not isinstance(metadata := pod.get("metadata"), dict):
            record_error(directory, prefix, "malformed pod omitted")
            continue
        name = metadata.get("name")
        if metadata.get("namespace") != namespace or not isinstance(name, str) or not _DNS_NAME.fullmatch(name):
            continue
        status = pod.get("status") or {}
        if not isinstance(status, dict):
            record_error(directory, prefix, "malformed pod status omitted")
            status = {}
        containers = []
        for field, kind in (
            ("containerStatuses", "regular"),
            ("initContainerStatuses", "init"),
            ("ephemeralContainerStatuses", "ephemeral"),
        ):
            statuses = status.get(field) or []
            if not isinstance(statuses, list):
                record_error(directory, prefix, "malformed container statuses omitted")
                continue
            container_limit |= len(statuses) > remaining
            for container in statuses[:remaining]:
                if not isinstance(container, dict):
                    record_error(directory, prefix, "malformed container status omitted")
                    continue
                container_name = container.get("name")
                if (
                    not isinstance(container_name, str)
                    or len(container_name) > 63
                    or not _DNS_NAME.fullmatch(container_name)
                ):
                    continue
                projected: dict[str, Any] = {
                    "name": container_name,
                    "type": kind,
                    "current": _guest_container_state(container.get("state") or {}),
                    "previous": _guest_container_state(container.get("lastState") or {}),
                }
                if type(count := container.get("restartCount")) is int and 0 <= count < 2**31:
                    projected["restartCount"] = count
                containers.append(projected)
                remaining -= 1
        pods.append(
            {
                "name": name,
                "phase": status.get("phase") if status.get("phase") in _GUEST_POD_PHASES else "Unknown",
                "containers": containers,
            }
        )
    if container_limit:
        record_error(directory, prefix, "container limit reached; additional containers omitted")
    write_json(directory, f"{prefix}-pods.json", {"namespace": namespace, "pods": pods})
    return pods


def _guest_assisted_logs(
    directory: Path, guest_prefix: str, kubeconfig: bytes, pods: list[dict[str, Any]], window: Window, stop: datetime
) -> None:
    namespace = _GUEST_ASSISTED_NAMESPACE
    prefix = f"{guest_prefix}-{namespace}"
    command = partial(_guest_command, kubeconfig, window, timeout_s=_GUEST_ASSISTED_REQUEST_S)
    __tracebackhide__ = True
    start = window.started_at
    since = start.isoformat().replace("+00:00", "Z")
    for pod_index, pod in enumerate(pods, start=1):
        for container_index, container in enumerate(pod["containers"], start=1):
            for instance, eligible in (
                ("current", container["current"].get("state") in ("running", "terminated")),
                (
                    "previous",
                    container["previous"].get("state") == "terminated" or container.get("restartCount", 0) > 0,
                ),
            ):
                if not eligible:
                    continue
                if window.deadline is not None and time.monotonic() >= window.deadline:
                    record_error(directory, prefix, "deadline reached; remaining container logs omitted")
                    return
                filename = f"{prefix}-{pod_index:02d}-{container_index:02d}-{instance}"
                try:
                    output = _failure_container_log(
                        command,
                        namespace,
                        pod["name"],
                        container["name"],
                        since,
                        previous=instance == "previous",
                        tail=100,
                        limit_bytes=32 * 1024,
                    )
                except Exception as exc:
                    record_error(directory, filename, f"container log unavailable ({type(exc).__name__})")
                    continue
                lines = list(_windowed_log_lines(output, start, stop))
                write_json(
                    directory,
                    f"{filename}.json",
                    {
                        "namespace": namespace,
                        "pod": pod["name"],
                        "container": container["name"],
                        "instance": instance,
                        "since": since,
                        "until": stop.isoformat(),
                        "timestampedLines": len(lines),
                        "firstTimestamp": lines[0][0] if lines else None,
                        "lastTimestamp": lines[-1][0] if lines else None,
                        "events": [
                            {"timestamp": stamp, **event}
                            for stamp, payload in lines
                            if (event := _guest_log_event(payload))
                        ],
                    },
                )


def _guest_credentials(
    directory: Path, references: Iterable[tuple[str, str]], management: Callable[..., str], window: Window
) -> Iterator[tuple[str, bytes]]:
    for hosted_namespace, name in references:
        if window.deadline is not None and time.monotonic() >= window.deadline:
            record_error(directory, "caas-guest", "deadline reached; remaining guest diagnostics omitted")
            return
        prefix = f"guest-{_control_plane_namespace(hosted_namespace, name)}"
        try:
            kubeconfig = caas_guest_kubeconfig(management, hosted_namespace, name)
        except _GuestKubeconfigError as exc:
            record_error(directory, prefix, str(exc))
        except Exception as exc:
            record_error(directory, prefix, f"guest credential unavailable ({type(exc).__name__})")
        else:
            yield prefix, kubeconfig


def _guest_source(k8s: K8sClient, read_orders: Callable[[Window], str]) -> SourceFn:
    """One-shot guest reads using only each referenced HCP credential, held in memory."""

    def source(directory: Path, window: Window) -> None:
        __tracebackhide__ = True

        def management(*args: str) -> str:
            return run(*k8s.base_args(), *args, timeout=window.timeout(CAAS_COMMAND_TIMEOUT_S))

        try:
            orders = json.loads(read_orders(window))
        except Exception as exc:
            record_error(directory, "caas-guest", f"ClusterOrders unavailable ({type(exc).__name__})")
            return
        references = _hosted_references(orders)
        if not references:
            record_error(directory, "caas-guest", "skipped: ClusterOrders have no hosted-cluster references")
        guests = []
        if (stop := window.failure_at) is not None:
            if len(references) > _GUEST_REFERENCES:
                record_error(
                    directory, "caas-guest", "assisted-installer guest limit reached; additional guests omitted"
                )
            guests = list(_guest_credentials(directory, references[:_GUEST_REFERENCES], management, window))
            references = references[_GUEST_REFERENCES:]
            deadline = min(window.deadline or float("inf"), time.monotonic() + _GUEST_ASSISTED_BUDGET_S)
            assisted_window = replace(window, deadline=deadline)
            # Save every guest's pod state before spending any of the shared budget on logs.
            targets = [
                (prefix, kubeconfig, pods)
                for prefix, kubeconfig in guests
                if (pods := _guest_assisted_pods(directory, prefix, kubeconfig, assisted_window))
            ]
            for index, (prefix, kubeconfig, pods) in enumerate(targets):
                now = time.monotonic()
                share = max(0.0, deadline - now) / (len(targets) - index)
                _guest_assisted_logs(directory, prefix, kubeconfig, pods, replace(window, deadline=now + share), stop)

        # Keep legacy guest coverage at checkpoints and for guests beyond the new log-source cap.
        for prefix, kubeconfig in chain(guests, _guest_credentials(directory, references, management, window)):
            if window.deadline is not None and time.monotonic() >= window.deadline:
                record_error(directory, prefix, "deadline reached; remaining guest diagnostics omitted")
                break
            guest = partial(_guest_command, kubeconfig, window)
            nodes = {}
            for resource, scope in (
                ("nodes", ()),
                ("certificatesigningrequests.certificates.k8s.io", ()),
                ("events", ("-A",)),
                ("clusterversions.config.openshift.io", ()),
                ("clusteroperators.config.openshift.io", ()),
                ("services", ("-n", "openshift-ingress")),
                ("endpointslices.discovery.k8s.io", ("-n", "openshift-ingress")),
                ("ipaddresspools.metallb.io", ("-n", "metallb-system")),
                ("l2advertisements.metallb.io", ("-n", "metallb-system")),
            ):
                data = _collect_state(directory, f"{prefix}-{resource}", guest, resource, *scope)
                if resource == "nodes":
                    nodes = data
            guest_pods = {
                target: _collect_state(directory, f"{prefix}-{target}-pods", guest, "pods", "-n", target)
                for target in ("openshift-ingress", "metallb-system")
            }
            for node in nodes.get("items", []):
                node_name = node["metadata"]["name"]
                try:
                    text = guest(
                        "adm",
                        "node-logs",
                        node_name,
                        "--unit=kubelet",
                        "--unit=crio",
                        "--tail=300",
                        f"--since={window.log_start.astimezone(UTC).strftime('%Y-%m-%d %H:%M:%S')}",
                        binary="oc",
                    )
                    write_text(directory, f"{prefix}-{safe_filename(node_name)}-node.log", text)
                except Exception as exc:
                    record_error(directory, f"{prefix}:{node_name}", f"node log unavailable ({type(exc).__name__})")
            for target, pods in guest_pods.items():
                _pod_logs(directory, f"{prefix}-{target}", target, pods, guest, window)

    return source
