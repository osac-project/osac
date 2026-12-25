from __future__ import annotations

import contextlib
import json
import os
import re
import subprocess
import tempfile
import time
from collections.abc import Callable, Iterator
from pathlib import Path
from typing import Any

from tests.e2e.core.runner import CommandFailed, run, run_unchecked

_CLUSTER_ORDER_NOT_FOUND_RE = re.compile(
    r'Error from server \(NotFound\): clusterorders(?:\.osac\.openshift\.io)? "(?P<name>[^"]+)" not found',
    re.IGNORECASE,
)
_RESOURCE_NOT_FOUND_RE = re.compile(
    r'Error from server \(NotFound\): (?P<resource>[a-z0-9.-]+) "(?P<name>[^"]+)" not found', re.IGNORECASE
)
# kubectl reports canonical plural resource names, not necessarily the requested alias.
_RESOURCE_NOT_FOUND_ALIASES = {
    "clusterorder": {"clusterorders", "clusterorders.osac.openshift.io"},
    "infraenv.agent-install.openshift.io": {"infraenvs.agent-install.openshift.io"},
    "configmap": {"configmaps"},
    "namespace": {"namespaces"},
    "tenant": {"tenants", "tenants.osac.openshift.io"},
    "csidriver": {"csidrivers", "csidrivers.storage.k8s.io"},
    "deployment": {"deployments", "deployments.apps"},
    "daemonset": {"daemonsets", "daemonsets.apps"},
}

# The API groups of the resources OSAC's operator projects onto the cluster
# it manages infrastructure on: the Agents, InfraEnvs and BareMetalHosts, the
# HyperShift HostedClusters/NodePools/HostedControlPlanes, the hive
# ClusterDeployments, the CAPI AgentClusters and the MCE hub objects. In a
# split topology (OSAC inside a vcluster, MCE elsewhere) that cluster is the
# one OSAC_VM_KUBECONFIG names; when the variable is unset it is this same
# cluster and routing changes nothing. Every generic read consults this table
# so no call site has to remember which cluster a resource lives on
# (2026-12-05: one HostedCluster read through the hub client failed every
# CaaS run with "the server doesn't have a resource type"). Resources that
# exist on both clusters (secrets, namespaces...) never route: callers that
# need their target-cluster copy use target_client() explicitly.
_TARGET_API_GROUPS = frozenset({
    "agent-install.openshift.io",
    "addon.open-cluster-management.io",
    "capi-provider.agent-install.openshift.io",
    "cluster.open-cluster-management.io",
    "cluster.x-k8s.io",
    "extensions.hive.openshift.io",
    "hive.openshift.io",
    "hypershift.openshift.io",
    "metal3.io",
})

# Bare plural spellings carry no group; the suite's spellings resolve here.
_TARGET_RESOURCE_ALIASES = {
    "agent": "agent-install.openshift.io",
    "agents": "agent-install.openshift.io",
    "infraenv": "agent-install.openshift.io",
    "infraenvs": "agent-install.openshift.io",
    "agentcluster": "capi-provider.agent-install.openshift.io",
    "agentclusters": "capi-provider.agent-install.openshift.io",
    "agentmachine": "capi-provider.agent-install.openshift.io",
    "agentmachines": "capi-provider.agent-install.openshift.io",
    "baremetalhost": "metal3.io",
    "baremetalhosts": "metal3.io",
    "bmh": "metal3.io",
    "bmhs": "metal3.io",
    "clusterdeployment": "hive.openshift.io",
    "clusterdeployments": "hive.openshift.io",
    "hostedcluster": "hypershift.openshift.io",
    "hostedclusters": "hypershift.openshift.io",
    "hostedcontrolplane": "hypershift.openshift.io",
    "hostedcontrolplanes": "hypershift.openshift.io",
    "nodepool": "hypershift.openshift.io",
    "nodepools": "hypershift.openshift.io",
}


def _resource_api_group(resource: str) -> str:
    """The API group a kubectl resource spelling belongs to, if it is one of
    the target groups: a bare plural from the alias table, or any spelling
    whose dotted suffix is a known group (agents, infraenvs.agent-install.openshift.io)."""
    if resource in _TARGET_RESOURCE_ALIASES:
        return _TARGET_RESOURCE_ALIASES[resource]
    for group in _TARGET_API_GROUPS:
        if resource.endswith(f".{group}"):
            return group
    return ""


def _watch_lines(path: Path) -> list[str]:
    """The complete non-empty lines of a growing watch output file.

    kubectl prints one line per watched object; the last line may be a
    partial write in progress, so only newline-terminated lines count.
    """
    text = path.read_text()
    if not text:
        return []
    lines = text.split("\n")
    if not text.endswith("\n"):
        lines.pop()
    return [line for line in lines if line]


def _default_as_system_admin() -> bool:
    """Whether kubectl should impersonate ``system:admin``.

    E2E labs hand the suite a cluster-admin kubeconfig and impersonate the
    cluster admin explicitly. A conformance run instead receives a
    least-privilege service-account kubeconfig that cannot impersonate, so the
    kubeconfig's own identity must be used.
    """
    return os.environ.get("OSAC_CONFORMANCE_TARGET") != "1"


class K8sClient:
    def __init__(self, *, namespace: str, kubeconfig: str | None = None, as_system_admin: bool | None = None) -> None:
        self.namespace: str = namespace
        self.kubeconfig: str | None = kubeconfig
        self.as_system_admin: bool = _default_as_system_admin() if as_system_admin is None else as_system_admin

    def _base(self) -> list[str]:
        args: list[str] = ["kubectl"]
        if self.kubeconfig is not None:
            args.extend(["--kubeconfig", self.kubeconfig])
        if self.as_system_admin:
            args.extend(["--as", "system:admin"])
        return args

    def _client_for(self, kubeconfig_env: str) -> K8sClient:
        kubeconfig = os.environ.get(kubeconfig_env, "").strip()
        if not kubeconfig:
            return self
        return K8sClient(namespace=self.namespace, kubeconfig=kubeconfig, as_system_admin=self.as_system_admin)

    def target_client(self) -> K8sClient:
        """The cluster the operator creates infrastructure on: VMs and the CaaS
        Agents, InfraEnvs, HostedClusters, NodePools and HostedControlPlanes.
        OSAC_VM_KUBECONFIG names it (the outer cluster in a vcluster run); unset,
        it is this one."""
        return self._client_for("OSAC_VM_KUBECONFIG")

    def _routed(self, resource: str) -> K8sClient:
        """The client a resource belongs to: target-cluster API groups route
        through target_client(), everything else stays on this client. The
        generic resource methods call this, so a resource is always read from
        the cluster that actually holds it."""
        if _resource_api_group(resource) in _TARGET_API_GROUPS:
            return self.target_client()
        return self

    def base_args(self) -> list[str]:
        """The kubectl prefix (binary, kubeconfig, impersonation) for callers that run their own commands."""
        return self._base()

    def _get(self, *args: str, checked: bool = True) -> tuple[str, int]:
        if checked:
            return run(*self._base(), *args), 0
        return run_unchecked(*self._base(), *args)

    # Generic kubectl operations

    def get_json(self, *, resource: str, name: str, namespace: str | None = None) -> dict[str, Any]:
        target_namespace = self.namespace if namespace is None else namespace
        return json.loads(run(*self._routed(resource)._base(), "get", resource, name, "-n", target_namespace, "-o", "json"))

    def list_json(self, *, resource: str, namespace: str | None = None) -> dict[str, Any]:
        args = [*self._routed(resource)._base(), "get", resource]
        if namespace is not None:
            args.extend(["-n", namespace])
        args.extend(["-o", "json"])
        return json.loads(run(*args))

    def list_json_all_namespaces(self, *, resource: str) -> dict[str, Any]:
        """List a resource across every namespace, for resources whose namespace is a setting."""
        return json.loads(run(*self._routed(resource)._base(), "get", resource, "-A", "-o", "json"))

    def get_operator_metrics(self) -> str:
        services = self.list_json(resource="services", namespace=self.namespace).get("items", [])
        metrics_service = next(
            (
                service
                for service in services
                if service.get("metadata", {}).get("labels", {}).get("app.kubernetes.io/name") == "operator"
                and any(
                    port.get("name") == "https" and port.get("port") == 8443
                    for port in service.get("spec", {}).get("ports", [])
                )
            ),
            None,
        )
        if metrics_service is None:
            raise RuntimeError(f"No operator metrics service on HTTPS port 8443 in namespace {self.namespace}")

        service_name = metrics_service.get("metadata", {}).get("name", "")
        if not service_name:
            raise RuntimeError("Operator metrics service has no metadata.name")
        pod_name = run(
            *self._base(),
            "get",
            "pods",
            "-n",
            self.namespace,
            "-l",
            "app.kubernetes.io/name=operator,control-plane=controller-manager",
            "-o",
            "jsonpath={.items[0].metadata.name}",
        )
        token = run(*self._base(), "create", "token", "osac-operator", "-n", self.namespace, "--duration=10m")
        return run(
            *self._base(),
            "exec",
            pod_name,
            "-n",
            self.namespace,
            "--",
            "curl",
            "-sk",
            "-H",
            f"Authorization: Bearer {token}",
            "https://127.0.0.1:8443/metrics",
        )

    def get_jsonpath(self, *, resource: str, name: str, jsonpath: str) -> str:
        return run(*self._routed(resource)._base(), "get", resource, name, "-n", self.namespace, "-o", f"jsonpath={jsonpath}")

    @contextlib.contextmanager
    def watch_deletion_timestamp(self, *, resource: str, name: str) -> Iterator[Callable[[], str]]:
        """Yield a callable returning the object's deletionTimestamp once set.

        A plain get loses the race against a fast teardown: controllers can
        release every finalizer within a second of the delete request, and
        the object is gone before the next get runs. A watch established
        before the delete request cannot miss it: Kubernetes delivers the
        modification that stamps metadata.deletionTimestamp to every watcher
        already open, whatever happens to the object afterwards.

        The watch is confirmed established (the current object arrived)
        before the context body runs, so a delete issued inside the body is
        always after the watch.
        """
        with tempfile.TemporaryDirectory() as run_dir:
            out_path = Path(run_dir) / "watch.out"
            err_path = Path(run_dir) / "watch.err"
            with out_path.open("w") as out, err_path.open("w") as err:
                command = [
                    *self._routed(resource)._base(),
                    "get",
                    resource,
                    name,
                    "-n",
                    self.namespace,
                    # The name always renders, so the first line proves the
                    # watch is established; the timestamp after the colon is
                    # empty until the delete stamps it. Object names cannot
                    # contain colons, so splitting on the first is safe. The
                    # jsonpath printer emits no newline of its own, so the
                    # template carries one: without it every watched object
                    # concatenates into a single unterminated line.
                    "-o",
                    'jsonpath={.metadata.name}:{.metadata.deletionTimestamp}{"\\n"}',
                    "--watch",
                ]
                proc = subprocess.Popen(command, stdout=out, stderr=err)
            try:
                deadline = time.monotonic() + 30
                while not _watch_lines(out_path):
                    if proc.poll() is not None:
                        raise RuntimeError(f"kubectl watch exited early: {err_path.read_text().strip()}")
                    if time.monotonic() > deadline:
                        raise RuntimeError(f"kubectl watch for {resource} {name} produced no output within 30s")
                    time.sleep(0.2)

                def deletion_stamp() -> str:
                    if proc.poll() is not None:
                        raise RuntimeError(f"kubectl watch exited early: {err_path.read_text().strip()}")
                    for line in _watch_lines(out_path):
                        stamp = line.split(":", 1)[1]
                        if stamp:
                            return stamp
                    return ""

                yield deletion_stamp
            finally:
                if proc.poll() is None:
                    proc.terminate()
                    try:
                        proc.wait(timeout=5)
                    except subprocess.TimeoutExpired:
                        proc.kill()
                        proc.wait(timeout=5)

    @contextlib.contextmanager
    def watch_phase_transition(self, *, resource: str, name: str) -> Iterator[Callable[[], dict[str, str]]]:
        """Yield a callable returning one snapshot of recorded phase timestamps.

        Start the watch before the state change: a short STOPPING phase can go
        by faster than a polling loop observes, but a watch established first
        always receives the modification that stamps the phase and its
        transition time. One call reads the watch output once and returns every
        phase timestamp in that snapshot, so a caller choosing between
        ``Stopping`` and ``Stopped`` cannot see the two phases from different
        reads.
        """
        with tempfile.TemporaryDirectory() as run_dir:
            out_path = Path(run_dir) / "watch.out"
            err_path = Path(run_dir) / "watch.err"
            with out_path.open("w") as out, err_path.open("w") as err:
                command = [
                    *self._base(),
                    "get",
                    resource,
                    name,
                    "-n",
                    self.namespace,
                    "-o",
                    'jsonpath={.status.phase}:{.status.phaseTransitionTime}{"\\n"}',
                    "--watch",
                ]
                proc = subprocess.Popen(command, stdout=out, stderr=err)
            try:
                deadline = time.monotonic() + 30
                while not _watch_lines(out_path):
                    if proc.poll() is not None:
                        raise RuntimeError(f"kubectl watch exited early: {err_path.read_text().strip()}")
                    if time.monotonic() > deadline:
                        raise RuntimeError(f"kubectl watch for {resource} {name} produced no output within 30s")
                    time.sleep(0.2)

                def phase_snapshot() -> dict[str, str]:
                    if proc.poll() is not None:
                        raise RuntimeError(f"kubectl watch exited early: {err_path.read_text().strip()}")
                    stamps: dict[str, str] = {}
                    for line in _watch_lines(out_path):
                        recorded_phase, _, stamp = line.partition(":")
                        if recorded_phase and stamp and recorded_phase not in stamps:
                            stamps[recorded_phase] = stamp
                    return stamps

                yield phase_snapshot
            finally:
                if proc.poll() is None:
                    proc.terminate()
                    try:
                        proc.wait(timeout=5)
                    except subprocess.TimeoutExpired:
                        proc.kill()
                        proc.wait(timeout=5)

    def get_by_label(self, *, resource: str, label: str, jsonpath: str) -> str:
        return run(*self._routed(resource)._base(), "get", resource, "-n", self.namespace, "-l", label, "-o", f"jsonpath={jsonpath}")

    def patch(self, *, resource: str, name: str, patch: str) -> tuple[str, int]:
        return run_unchecked(*self._routed(resource)._base(), "patch", resource, name, "-n", self.namespace, "--type=merge", "-p", patch)

    def apply(self, *, manifest: str) -> None:
        args: list[str] = [*self._base(), "apply", "-f", "-"]
        subprocess.run(args, input=manifest, capture_output=True, text=True, check=True)

    def delete(self, *, resource: str, name: str, wait: bool = True) -> None:
        args = [*self._routed(resource)._base(), "delete", resource, name, "-n", self.namespace]
        if not wait:
            args.append("--wait=false")
        run(*args, timeout=600)

    def is_present(self, *, resource: str, name: str) -> bool:
        _, rc = run_unchecked(*self._routed(resource)._base(), "get", resource, name, "-n", self.namespace)
        return rc == 0

    def is_absent(self, *, resource: str, name: str) -> bool:
        args = ("get", resource, name, "-n", self.namespace)
        output, rc = run_unchecked(*self._routed(resource)._base(), *args)
        if rc == 0:
            return False
        if self._is_not_found(output=output, resource=resource, name=name):
            return True
        raise subprocess.CalledProcessError(rc, [*self._base(), *args], output=output, stderr=output)

    def _is_not_found(self, *, output: str, resource: str, name: str) -> bool:
        """True only for kubectl's NotFound response about this exact object.

        Kubectl reports canonical plural resource names, so the requested alias
        is resolved before comparing; any other failure text is not absence.
        """
        match = _RESOURCE_NOT_FOUND_RE.fullmatch(output.strip())
        if match is None:
            return False
        expected_resources = _RESOURCE_NOT_FOUND_ALIASES.get(resource, {resource})
        return match.group("resource").lower() in expected_resources and match.group("name") == name

    def is_absent_by_label(self, *, resource: str, label: str) -> bool:
        """True only when a successful list matches nothing. A kubectl failure raises, so it is never read as gone."""
        jsonpath = "jsonpath={.items[*].metadata.name}"
        output: str = run(*self._routed(resource)._base(), "get", resource, "-n", self.namespace, "-l", label, "-o", jsonpath)
        return not output.strip()

    def count_by_label_all_namespaces(self, *, resource: str, label: str) -> int:
        output: str = run(*self._routed(resource)._base(), "get", resource, "-A", "-l", label, "--no-headers")
        if not output:
            return 0
        return len(output.strip().splitlines())

    # ComputeInstance queries

    def get_compute_instance_name(self, *, uuid: str, checked: bool = True) -> str:
        output, rc = self._get(
            "get",
            "computeinstance",
            "-n",
            self.namespace,
            "-l",
            f"osac.openshift.io/computeinstance-uuid={uuid}",
            "-o",
            "jsonpath={.items[0].metadata.name}",
            checked=checked,
        )
        return output if rc == 0 else ""

    def get_compute_instance_phase(self, *, name: str, checked: bool = True) -> str:
        output, rc = self._get(
            "get", "computeinstance", name, "-n", self.namespace, "-o", "jsonpath={.status.phase}", checked=checked
        )
        return output if rc == 0 else ""

    def get_compute_instance_last_restarted_at(self, *, name: str) -> str:
        return self.get_jsonpath(resource="computeinstance", name=name, jsonpath="{.status.lastRestartedAt}")

    def _get_latest_compute_instance_job(self, *, name: str, job_type: str, checked: bool) -> dict[str, Any] | None:
        output, rc = self._get("get", "computeinstance", name, "-n", self.namespace, "-o", "json", checked=checked)
        if rc != 0:
            return None
        jobs = [
            job
            for job in json.loads(output).get("status", {}).get("jobs", [])
            if job.get("task") == job_type and job.get("manager") == "none"
        ]
        if not jobs:
            return None
        return max(jobs, key=lambda job: job.get("attempt", 0))

    def get_compute_instance_latest_job_id(self, *, name: str, job_type: str, checked: bool = True) -> str:
        job = self._get_latest_compute_instance_job(name=name, job_type=job_type, checked=checked)
        return job.get("jobID", "") if job else ""

    def get_compute_instance_latest_job_state(self, *, name: str, job_type: str, checked: bool = True) -> str:
        job = self._get_latest_compute_instance_job(name=name, job_type=job_type, checked=checked)
        state = job.get("state", "") if job else ""
        return "Canceled" if state == "Cancelled" else state

    def get_compute_instance_condition_status(self, *, name: str, condition_type: str, checked: bool = True) -> str:
        output, rc = self._get("get", "computeinstance", name, "-n", self.namespace, "-o", "json", checked=checked)
        if rc != 0:
            return ""
        conditions: list[dict[str, Any]] = json.loads(output).get("status", {}).get("conditions", [])
        for cond in conditions:
            if cond.get("type") == condition_type:
                return cond.get("status", "")
        return ""

    def get_compute_instance_vm_namespace(self, *, name: str) -> str:
        return self.get_jsonpath(
            resource="computeinstance", name=name, jsonpath="{.status.virtualMachineReference.namespace}"
        )

    # VirtualNetwork queries

    def get_ready_condition(self, *, resource: str, name: str, checked: bool = True) -> str:
        """Status of the Ready condition ("True", "False", "Unknown"), or "" when absent.

        Networking CRs report readiness only through this condition.
        """
        output, rc = self._routed(resource)._get(
            "get",
            resource,
            name,
            "-n",
            self.namespace,
            "-o",
            'jsonpath={.status.conditions[?(@.type=="Ready")].status}',
            checked=checked,
        )
        return output if rc == 0 else ""

    def get_condition(self, *, resource: str, name: str, condition_type: str) -> dict[str, Any]:
        """The status condition of one type, or an empty dict when it is not carried."""
        conditions: list[dict[str, Any]] = (
            self.get_json(resource=resource, name=name).get("status", {}).get("conditions", [])
        )
        return next((condition for condition in conditions if condition.get("type") == condition_type), {})

    def get_json_optional(self, *, resource: str, name: str, namespace: str | None = None) -> dict[str, Any] | None:
        """The object, or None when this exact object does not exist.

        ``namespace`` overrides the client's own namespace; a cluster-scoped
        resource ignores it. Absence is matched strictly, as ``is_absent``
        does, so an unrelated failure whose text mentions "not found" still
        raises. Other failures carry the captured output instead of a second
        read.
        """
        target_namespace = self.namespace if namespace is None else namespace
        args = ("get", resource, name, "-n", target_namespace, "-o", "json")
        output, rc = self._get(*args, checked=False)
        if rc == 0:
            return json.loads(output)
        if self._is_not_found(output=output, resource=resource, name=name):
            return None
        raise CommandFailed(rc, [*self._base(), *args], output, output)

    def get_configmap_json(self, name: str) -> dict[str, Any] | None:
        """The ConfigMap in the OSAC namespace, or None when it does not exist."""
        return self.get_json_optional(resource="configmap", name=name)

    def get_status_jobs(self, *, resource: str, name: str) -> list[dict[str, Any]]:
        """The provider networking jobs the operator recorded on the resource, if any."""
        jobs: list[dict[str, Any]] | None = self.get_json(resource=resource, name=name).get("status", {}).get("jobs")
        return list(jobs or [])

    def get_virtual_network_name(self, *, uuid: str, checked: bool = True) -> str:
        output, rc = self._get(
            "get",
            "virtualnetwork",
            "-n",
            self.namespace,
            "-l",
            f"osac.openshift.io/virtualnetwork-uuid={uuid}",
            "-o",
            "jsonpath={.items[0].metadata.name}",
            checked=checked,
        )
        return output if rc == 0 else ""

    # Subnet queries

    def get_subnet_name(self, *, uuid: str, checked: bool = True) -> str:
        output, rc = self._get(
            "get",
            "subnets.osac.openshift.io",
            "-n",
            self.namespace,
            "-l",
            f"osac.openshift.io/subnet-uuid={uuid}",
            "-o",
            "jsonpath={.items[0].metadata.name}",
            checked=checked,
        )
        return output if rc == 0 else ""

    # VirtualMachine/VMI queries (explicit namespace — may be on a different cluster)

    def get_vmi_creation_timestamp(self, *, vmi_namespace: str, compute_instance_name: str) -> str:
        return run(
            *self._base(),
            "get",
            "virtualmachineinstance",
            "-n",
            vmi_namespace,
            "-l",
            f"osac.openshift.io/computeinstance={compute_instance_name}",
            "-o",
            "jsonpath={.items[0].metadata.creationTimestamp}",
        )

    def get_vmi_json(self, *, vmi_namespace: str, compute_instance_name: str, checked: bool = True) -> dict[str, Any]:
        output, rc = self._get(
            "get",
            "virtualmachineinstance",
            "-n",
            vmi_namespace,
            "-l",
            f"osac.openshift.io/computeinstance={compute_instance_name}",
            "-o",
            "json",
            checked=checked,
        )
        if rc != 0:
            return {}
        items = json.loads(output).get("items", [])
        return items[0] if items else {}

    def get_vmi_ip(self, *, vmi_namespace: str, compute_instance_name: str, checked: bool = True) -> str:
        output, rc = self._get(
            "get",
            "virtualmachineinstance",
            "-n",
            vmi_namespace,
            "-l",
            f"osac.openshift.io/computeinstance={compute_instance_name}",
            "-o",
            "jsonpath={.items[0].status.interfaces[0].ipAddress}",
            checked=checked,
        )
        return output if rc == 0 else ""

    def get_vm_printable_status(self, *, name: str, vm_namespace: str, checked: bool = True) -> str:
        output, rc = self._get(
            "get",
            "virtualmachine",
            name,
            "-n",
            vm_namespace,
            "-o",
            "jsonpath={.status.printableStatus}",
            checked=checked,
        )
        return output if rc == 0 else ""

    def get_vm_run_strategy(self, *, name: str, vm_namespace: str) -> str:
        return run(
            *self._base(), "get", "virtualmachine", name, "-n", vm_namespace, "-o", "jsonpath={.spec.runStrategy}"
        )

    def get_vm_host_devices(self, *, name: str, vm_namespace: str) -> str:
        output, rc = self._get(
            "get",
            "virtualmachine",
            name,
            "-n",
            vm_namespace,
            "-o",
            "jsonpath={.spec.template.spec.domain.devices.hostDevices}",
            checked=False,
        )
        return output if rc == 0 else ""

    # Storage tier resolution

    def get_storage_class_for_tier(
        self, *, tier_name: str, tenant_name: str | None = None, storage_class_client: K8sClient | None = None
    ) -> str:
        """Resolve StorageClass name from tier name via Tenant.status.storageClasses or labeled StorageClasses."""
        normalized_tier = tier_name.strip().lower()
        target_tenant = (tenant_name or self.namespace).strip()
        tenant = self.get_json(resource="tenant", name=target_tenant)
        storage_classes = tenant.get("status", {}).get("storageClasses", [])

        for sc in storage_classes:
            name = sc.get("name", "").strip()
            if sc.get("tier", "").strip().lower() == normalized_tier and name:
                return name

        items = (storage_class_client or self).list_json(resource="storageclass").get("items", [])
        for item in items:
            labels = item.get("metadata", {}).get("labels", {})
            sc_tier = labels.get("osac.openshift.io/storage-tier", "").strip().lower()
            sc_tenant = labels.get("osac.openshift.io/tenant", "").strip()
            if sc_tier == normalized_tier and sc_tenant == target_tenant:
                return item["metadata"]["name"].strip()

        raise ValueError(f"No StorageClass found for tier '{tier_name}' in Tenant {target_tenant}")

    def get_datavolume_storage_class(self, *, name: str, namespace: str | None = None) -> str:
        """Get the StorageClass name from a DataVolume's PVC spec."""
        dv = self.get_json(resource="datavolume", name=name, namespace=namespace)
        return dv.get("spec", {}).get("pvc", {}).get("storageClassName", "").strip()

    # ExternalIPPool queries

    def get_external_ip_pool_name(self, *, uuid: str, checked: bool = True) -> str:
        output, rc = self._get(
            "get",
            "externalippool",
            "-n",
            self.namespace,
            "-l",
            f"osac.openshift.io/externalippool-uuid={uuid}",
            "-o",
            "jsonpath={.items[0].metadata.name}",
            checked=checked,
        )
        return output if rc == 0 else ""

    # ExternalIP queries

    def get_external_ip_name(self, *, uuid: str, checked: bool = True) -> str:
        output, rc = self._get(
            "get",
            "externalip",
            "-n",
            self.namespace,
            "-l",
            f"osac.openshift.io/externalip-uuid={uuid}",
            "-o",
            "jsonpath={.items[0].metadata.name}",
            checked=checked,
        )
        return output if rc == 0 else ""

    # ExternalIPAttachment queries

    def get_external_ip_attachment_name(self, *, uuid: str, checked: bool = True) -> str:
        output, rc = self._get(
            "get",
            "externalipattachment",
            "-n",
            self.namespace,
            "-l",
            f"osac.openshift.io/externalipattachment-uuid={uuid}",
            "-o",
            "jsonpath={.items[0].metadata.name}",
            checked=checked,
        )
        return output if rc == 0 else ""

    def get_nat_gateway_name(self, *, uuid: str, checked: bool = True) -> str:
        output, rc = self._get(
            "get",
            "natgateway",
            "-n",
            self.namespace,
            "-l",
            f"osac.openshift.io/natgateway-uuid={uuid}",
            "-o",
            "jsonpath={.items[0].metadata.name}",
            checked=checked,
        )
        return output if rc == 0 else ""

    # ClusterOrder queries

    def get_cluster_order_name(self, *, uuid: str, checked: bool = True) -> str:
        output, rc = self._get(
            "get",
            "clusterorder",
            "-n",
            self.namespace,
            "-l",
            f"osac.openshift.io/clusterorder-uuid={uuid}",
            "-o",
            "jsonpath={.items[0].metadata.name}",
            checked=checked,
        )
        return output if rc == 0 else ""

    def get_cluster_order_infra_env_name(self, *, name: str, checked: bool = True) -> str:
        output, rc = self.target_client()._get(
            "get", "infraenv.agent-install.openshift.io", "-n", self.namespace, "-o", "json", checked=checked
        )
        if rc != 0:
            return ""
        for item in json.loads(output).get("items", []):
            metadata = item.get("metadata", {})
            # On a remote target cluster no owner reference can point at the
            # ClusterOrder: the operator labels the InfraEnv instead.
            if metadata.get("labels", {}).get("osac.openshift.io/cluster-order") == name or any(
                owner.get("kind") == "ClusterOrder" and owner.get("name") == name
                for owner in metadata.get("ownerReferences", [])
            ):
                return metadata.get("name", "")
        return ""

    def get_cluster_order_phase(self, *, name: str, checked: bool = True) -> str | None:
        # In unchecked mode, None means that this ClusterOrder is gone. Keep a
        # successful lookup with no status phase as "" so pollers do not treat
        # an unrelated kubectl failure as deletion.
        args = ("get", "clusterorder", name, "-n", self.namespace, "-o", "jsonpath={.status.phase}")
        output, rc = self._get(*args, checked=checked)
        if rc == 0:
            return output
        not_found = _CLUSTER_ORDER_NOT_FOUND_RE.fullmatch(output.strip())
        if not_found is not None and not_found.group("name") == name:
            return None
        raise subprocess.CalledProcessError(rc, [*self._base(), *args], output=output, stderr=output)

    def get_cluster_order_latest_job_id(self, *, name: str, job_type: str, checked: bool = True) -> str:
        output, rc = self._get("get", "clusterorder", name, "-n", self.namespace, "-o", "json", checked=checked)
        if rc != 0:
            return ""
        jobs: list[dict[str, Any]] = [
            j for j in json.loads(output).get("status", {}).get("jobs", []) if j["type"] == job_type
        ]
        if not jobs:
            return ""
        return sorted(jobs, key=lambda j: j["timestamp"], reverse=True)[0]["jobID"]

    def get_cluster_order_latest_job_state(self, *, name: str, job_type: str, checked: bool = True) -> str:
        output, rc = self._get("get", "clusterorder", name, "-n", self.namespace, "-o", "json", checked=checked)
        if rc != 0:
            return ""
        jobs: list[dict[str, Any]] = [
            j for j in json.loads(output).get("status", {}).get("jobs", []) if j["type"] == job_type
        ]
        if not jobs:
            return ""
        return sorted(jobs, key=lambda j: j["timestamp"], reverse=True)[0].get("state", "")

    def get_cluster_order_hosted_cluster_name(self, *, name: str) -> str:
        return self.get_jsonpath(
            resource="clusterorder", name=name, jsonpath="{.status.clusterReference.hostedClusterName}"
        )

    def get_cluster_order_namespace(self, *, name: str) -> str:
        return self.get_jsonpath(resource="clusterorder", name=name, jsonpath="{.status.clusterReference.namespace}")

    def get_cluster_order_spec(self, *, name: str) -> dict[str, Any]:
        output = self.get_jsonpath(resource="clusterorder", name=name, jsonpath="{.spec}")
        return json.loads(output) if output else {}

    def get_cluster_order_status(self, *, name: str) -> dict[str, Any]:
        output = self.get_jsonpath(resource="clusterorder", name=name, jsonpath="{.status}")
        return json.loads(output) if output else {}

    def get_cluster_order_condition_status(self, *, name: str, condition_type: str, checked: bool = True) -> str:
        output, rc = self._get("get", "clusterorder", name, "-n", self.namespace, "-o", "json", checked=checked)
        if rc != 0:
            return ""
        conditions: list[dict[str, Any]] = json.loads(output).get("status", {}).get("conditions", [])
        for cond in conditions:
            if cond.get("type") == condition_type:
                return cond.get("status", "")
        return ""

    def get_cluster_order_events(self, *, name: str, checked: bool = True) -> list[dict[str, Any]]:
        output, rc = self._get(
            "get",
            "events",
            "-n",
            self.namespace,
            "--field-selector",
            f"involvedObject.kind=ClusterOrder,involvedObject.name={name}",
            "-o",
            "json",
            checked=checked,
        )
        if rc != 0:
            return []
        return json.loads(output).get("items", [])

    def get_cluster_order_finalizers(self, *, name: str, checked: bool = True) -> list[str]:
        output, rc = self._get("get", "clusterorder", name, "-n", self.namespace, "-o", "json", checked=checked)
        if rc != 0:
            return []
        return json.loads(output).get("metadata", {}).get("finalizers", [])

    # Tenant queries

    def get_tenant_phase(self, *, name: str, checked: bool = True) -> str:
        output, rc = self._get(
            "get", "tenant", name, "-n", self.namespace, "-o", "jsonpath={.status.phase}", checked=checked
        )
        return output if rc == 0 else ""

    def get_tenant_condition_status(self, *, name: str, condition_type: str, checked: bool = True) -> str:
        output, rc = self._get("get", "tenant", name, "-n", self.namespace, "-o", "json", checked=checked)
        if rc != 0:
            return ""
        conditions: list[dict[str, Any]] = json.loads(output).get("status", {}).get("conditions", [])
        for cond in conditions:
            if cond.get("type") == condition_type:
                return cond.get("status", "")
        return ""

    def get_tenant_storage_classes(self, *, name: str, checked: bool = True) -> list[dict[str, str]]:
        output, rc = self._get("get", "tenant", name, "-n", self.namespace, "-o", "json", checked=checked)
        if rc != 0:
            return []
        return json.loads(output).get("status", {}).get("storageClasses", [])

    def get_tenant_finalizers(self, *, name: str, checked: bool = True) -> list[str]:
        output, rc = self._get("get", "tenant", name, "-n", self.namespace, "-o", "json", checked=checked)
        if rc != 0:
            return []
        return json.loads(output).get("metadata", {}).get("finalizers", [])

    def get_tenant_cluster_storage(self, *, name: str, checked: bool = True) -> list[dict[str, Any]]:
        output, rc = self._get("get", "tenant", name, "-n", self.namespace, "-o", "json", checked=checked)
        if rc != 0:
            return []
        return json.loads(output).get("status", {}).get("clusterStorage", [])

    # Cluster-scoped storage resource queries (no -n flag)

    def count_storage_classes_by_tenant(self, *, tenant_name: str) -> int:
        output, rc = self._get(
            "get", "storageclass", "-l", f"osac.openshift.io/tenant={tenant_name}", "--no-headers", checked=False
        )
        if rc != 0 or not output.strip():
            return 0
        return len(output.strip().splitlines())

    def list_storage_class_names_by_tenant(self, *, tenant_name: str) -> list[str]:
        output, rc = self._get(
            "get",
            "storageclass",
            "-l",
            f"osac.openshift.io/tenant={tenant_name}",
            "-o",
            "jsonpath={.items[*].metadata.name}",
            checked=False,
        )
        if rc != 0 or not output.strip():
            return []
        return output.strip().split()

    def get_storage_class_labels(self, *, name: str) -> dict[str, str]:
        output, rc = self._get("get", "storageclass", name, "-o", "json", checked=False)
        if rc != 0:
            return {}
        return json.loads(output).get("metadata", {}).get("labels", {})

    # Namespaced secret queries with explicit namespace (for cross-namespace lookups)

    def count_secrets_by_tenant(self, *, tenant_name: str, namespace: str) -> int:
        output, rc = self._get(
            "get",
            "secret",
            "-n",
            namespace,
            "-l",
            f"osac.openshift.io/tenant={tenant_name}",
            "--no-headers",
            checked=False,
        )
        if rc != 0 or not output.strip():
            return 0
        return len(output.strip().splitlines())

    # SecurityGroup queries

    def get_security_group_name(self, *, uuid: str, checked: bool = True) -> str:
        output, rc = self._get(
            "get",
            "securitygroups.osac.openshift.io",
            "-n",
            self.namespace,
            "-l",
            f"osac.openshift.io/securitygroup-uuid={uuid}",
            "-o",
            "jsonpath={.items[0].metadata.name}",
            checked=checked,
        )
        return output if rc == 0 else ""

    # BareMetalInstance queries

    def get_baremetal_instance_name(self, *, uuid: str, checked: bool = True) -> str:
        output, rc = self._get(
            "get",
            "baremetalinstance",
            "-n",
            self.namespace,
            "-l",
            f"osac.openshift.io/baremetalinstance-uuid={uuid}",
            "-o",
            "jsonpath={.items[0].metadata.name}",
            checked=checked,
        )
        return output if rc == 0 else ""

    def get_baremetal_instance_external_host_id(self, *, name: str) -> str:
        return self.get_jsonpath(resource="baremetalinstance", name=name, jsonpath="{.spec.externalHostID}")

    def get_baremetal_instance_ssh_public_key(self, *, name: str) -> str:
        """Return the sshPublicKey value materialized into the BMFO CR template parameters.

        The CR stores template parameters as a JSON-encoded string, so the value
        is extracted in Python instead of through the jsonpath expression.
        """
        raw = self.get_jsonpath(resource="baremetalinstance", name=name, jsonpath="{.spec.templateParameters}")
        parameters: dict[str, Any] = json.loads(raw) if raw else {}
        return str(parameters.get("sshPublicKey", ""))

    def get_bmi_hardware_nics(self, *, name: str) -> list[str]:
        """Return lowercased MAC addresses from BareMetalInstance CR status.hardware.nics."""
        output, rc = self._get(
            "get",
            "baremetalinstance",
            name,
            "-n",
            self.namespace,
            "-o",
            "jsonpath={.status.hardware.nics[*].mac}",
            checked=False,
        )
        if rc != 0 or not output.strip():
            return []
        return [mac.lower() for mac in output.split()]

    def get_baremetal_instance_tenant_ip(self, *, name: str) -> str:
        return self.get_jsonpath(
            resource="baremetalinstance", name=name, jsonpath="{.status.networkAttachmentStatuses[0].ipAddress}"
        )

    # BareMetalHost queries (explicit namespace — BMHs live in a different namespace)

    def bmh_client(self) -> K8sClient:
        """The cluster holding the BareMetalHosts: OSAC_BMH_KUBECONFIG's when set, otherwise this one."""
        return self._client_for("OSAC_BMH_KUBECONFIG")

    def get_bmh_provisioning_state(self, *, name: str, bmh_namespace: str) -> str:
        output, rc = self.bmh_client()._get(
            "get",
            "baremetalhost",
            name,
            "-n",
            bmh_namespace,
            "-o",
            "jsonpath={.status.provisioning.state}",
            checked=False,
        )
        return output if rc == 0 else ""

    def get_bmh_image_url(self, *, name: str, bmh_namespace: str) -> str:
        output, rc = self.bmh_client()._get(
            "get", "baremetalhost", name, "-n", bmh_namespace, "-o", "jsonpath={.spec.image.url}", checked=False
        )
        return output if rc == 0 else ""

    def get_bmh_consumer_ref(self, *, name: str, bmh_namespace: str) -> str:
        output, rc = self.bmh_client()._get(
            "get", "baremetalhost", name, "-n", bmh_namespace, "-o", "jsonpath={.spec.consumerRef.name}", checked=False
        )
        return output if rc == 0 else ""

    def get_bmh_online(self, *, name: str, bmh_namespace: str) -> str:
        output, rc = self.bmh_client()._get(
            "get", "baremetalhost", name, "-n", bmh_namespace, "-o", "jsonpath={.spec.online}", checked=False
        )
        return output if rc == 0 else ""

    def get_bmh_powered_on(self, *, name: str, bmh_namespace: str) -> str:
        output, rc = self.bmh_client()._get(
            "get", "baremetalhost", name, "-n", bmh_namespace, "-o", "jsonpath={.status.poweredOn}", checked=False
        )
        return output if rc == 0 else ""

    def count_bmhs_by_provisioning_state(self, *, bmh_namespace: str, states: set[str]) -> int:
        """Return how many BareMetalHosts in ``bmh_namespace`` are in any of ``states``."""
        raw: str = run(*self.bmh_client()._base(), "get", "baremetalhost", "-n", bmh_namespace, "-o", "json")
        items: list[dict[str, Any]] = json.loads(raw).get("items", [])
        count = 0
        for item in items:
            state: str = item.get("status", {}).get("provisioning", {}).get("state", "")
            if state in states:
                count += 1
        return count

    def is_bmh_present(self, *, name: str, bmh_namespace: str) -> bool:
        """Return whether a BareMetalHost exists in the management namespace."""
        _output, rc = self._get("get", "baremetalhost", name, "-n", bmh_namespace, checked=False)
        return rc == 0

    def get_bmh_hardware_nics(self, *, name: str, bmh_namespace: str) -> list[str]:
        """Return lowercased MAC addresses from BareMetalHost hardware inspection data."""
        output, rc = self.bmh_client()._get(
            "get",
            "baremetalhost",
            name,
            "-n",
            bmh_namespace,
            "-o",
            "jsonpath={.status.hardware.nics[*].mac}",
            checked=False,
        )
        if rc != 0 or not output.strip():
            return []
        return [mac.lower() for mac in output.split()]
