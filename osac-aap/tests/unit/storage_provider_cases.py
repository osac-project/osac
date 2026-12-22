"""Discover effective provider routes and execute their real class creators."""

import base64
from dataclasses import dataclass

from ansible.parsing.dataloader import DataLoader
from ansible.template import Templar
from jinja2 import Environment, nodes
import yaml

from .storage_runner import FIXTURES, OSAC_AAP, run_tasks


ROLES = OSAC_AAP / "collections/ansible_collections/osac/templates/roles"
SERVICE = OSAC_AAP / "collections/ansible_collections/osac/service/roles"
CONTRACTS = yaml.safe_load((FIXTURES / "providers.yaml").read_text())
RESOLVER = yaml.safe_load((SERVICE / "storage_provider/tasks/_resolve_provider_role.yaml").read_text())
# The dispatcher includes osac.templates.<_dispatch_role>; this is the expression that picks it.
DISPATCH_NAME = next(task for task in RESOLVER if "ansible.builtin.set_fact" in task)[
    "ansible.builtin.set_fact"]["_dispatch_role"]
DEFAULTS = yaml.safe_load((SERVICE / "storage_provider/defaults/main.yaml").read_text())
CSI_DEFAULTS = yaml.safe_load((ROLES / "osac_csi_storage/defaults/main.yaml").read_text())
TARGETS = ("vmaas", "caas")


def _base(provider):
    return provider.replace("-", "_").removesuffix("_storage")


@dataclass(frozen=True)
class ProviderCase:
    provider: str
    role: str
    mode: str = "default"
    protocols: tuple[str, ...] = ("block",)
    target: str = "vmaas"
    # Set only for a role no production route reaches: the vmaas provider
    # allowlist the case opens so the real dispatcher still runs it.
    vmaas_providers: tuple[str, ...] | None = None

    @property
    def id(self):
        return f"{self.provider}-{self.target}-{self.mode}"


def route(dispatch_name, provider, target):
    templar = Templar(loader=DataLoader(), variables={
        "_current_provider": provider.replace("-", "_"),
        "storage_provider_provisioning_target": target,
        "_dispatch_action": "ensure_storage_class",
        "storage_provider_guest_native_providers": DEFAULTS["storage_provider_guest_native_providers"],
    })
    return templar.template(dispatch_name).strip().split(".")[-1]


def discover_cases(roles=ROLES, contracts=CONTRACTS, dispatch_name=DISPATCH_NAME):
    provider_roles = set()
    assignments = [assignment for assignment in Environment().parse(dispatch_name).find_all(nodes.Assign)
                   if isinstance(assignment.target, nodes.Name) and assignment.target.name == "_csi_managed"]
    assert len(assignments) == 1, "Uncovered dispatcher managed-provider expression"
    managed = assignments[0].node.as_const()
    assert isinstance(managed, list) and all(isinstance(provider, str) for provider in managed)
    candidates = set(managed)
    for role in roles.iterdir():
        path = role / "meta/osac.yaml"
        if (role / "tasks/ensure_storage_class.yaml").exists():
            assert path.exists(), f"Storage class creator {role.name} has no provider metadata"
        if not path.exists():
            continue
        meta = yaml.safe_load(path.read_text())
        if meta.get("template_type") != "storage_provider":
            continue
        canonical = role.resolve().name
        assert canonical in contracts, f"Uncovered storage provider: {role.name} ({canonical}); add a fixture contract"
        protocols = contracts[canonical].get("protocols")
        assert protocols, f"Missing protocol fixture: {canonical}"
        assert set(protocols) <= {"block", "nfs"}, f"Uncovered protocols for {role.name}: {protocols}"
        provider_roles.add(canonical)
        for alias in (role.name, role.name.removesuffix("_storage")):
            candidates.add(alias.replace("_", "-"))
    assert provider_roles == set(contracts), "Stale or missing storage provider fixture contracts"
    supported = [_base(provider) for provider in DEFAULTS["storage_provider_vmaas_supported_providers"]]
    cases = []
    refused = []
    for target in TARGETS:
        for provider in sorted(candidates):
            dispatched = route(dispatch_name, provider, target)
            assert (roles / dispatched).exists(), f"Uncovered dispatch target: {provider} -> {dispatched}"
            canonical = (roles / dispatched).resolve().name
            assert canonical in contracts, f"Uncovered dispatch provider: {provider} -> {canonical}"
            assert "provisioner" in contracts[canonical], f"Missing emitted-class contract: {canonical}"
            refused_protocols = contracts[canonical].get("refused_protocols", {}).get(_base(provider), [])
            protocols = tuple(p for p in contracts[canonical]["protocols"] if p not in refused_protocols)
            if not protocols:
                continue
            if "nfs" in protocols:
                assert "nfs_parameters" in contracts[canonical], f"Missing NFS fixture contract: {canonical}"
            found = [ProviderCase(provider, canonical, mode, protocols, target)
                     for mode in contracts[canonical]["modes"]]
            # vmaas refuses cluster storage for providers outside the allowlist
            # before any provider role runs.
            if target == "vmaas" and _base(provider) not in supported:
                refused.extend(found)
            else:
                cases.extend(found)
    routed = {case.role for case in cases}
    cases.extend(ProviderCase(case.provider, case.role, case.mode, case.protocols, case.target,
                              tuple(supported) + (_base(case.provider),))
                 for case in refused if case.role not in routed)
    return cases


CASES = discover_cases()
CREATORS = list({(case.role, case.mode): case for case in CASES}.values())
BLOCK_CREATORS = [case for case in CREATORS if "block" in case.protocols and "driver_chart" not in CONTRACTS[case.role]]
LOCAL = ProviderCase("lvms", "csi_driver_install", "local")


def run_provider(directory, case, *, protocols=None, names=None, existing=(),
                 environment=None, overrides=None, action="ensure_storage_class", expected=None,
                 include_csi_driver=True):
    protocols = case.protocols if protocols is None else protocols
    tiers = [dict(name=name, protocol=protocol, provider=case.provider, backend_id="fixture")
             for name, protocol in zip(names or protocols, protocols, strict=True)]
    connection = {"endpoint": "https://fixture.invalid", "username": "fixture", "password": "fixture-only"}
    objects = list(existing)
    if case.mode == "shared":
        connection = {"provider_config": {"profiles": [{
            "name": "fixture", "shared": {"tbc_name": "fixture", "tbc_namespace": "trident"},
        }]}}
        for tier in tiers:
            tier["provider_config"] = {"profile": "fixture", "pool_selector": {"tier": tier["name"]}}
        objects.append({"kind": "TridentBackendConfig", "metadata": {"name": "fixture"},
                        "spec": {"storageDriverName": "ontap-san", "sanType": "fcp", "backendName": "fixture"},
                        "status": {"phase": "Bound", "backendInfo": {"backendName": "fixture"}}})
    elif case.mode == "dedicated":
        connection["tenant_preparation"] = {"provider_config": {
            "username": "fixture", "password": "fixture-only", "svm": "fixture-svm",
        }}
    variables = {
        "storage_provider_tiers": tiers, "storage_provider_action": action,
        "storage_provider_backend_connections": {"fixture": connection},
        "vast_storage_config_namespace": "osac-system", "vast_storage_validate_certs": False,
        "netapp_storage_validate_certs": False, "_cluster_name": "fixture-cluster",
        "storage_provider_provisioning_target": case.target,
        **(overrides or {}),
    }
    if case.vmaas_providers:
        variables["storage_provider_vmaas_supported_providers"] = list(case.vmaas_providers)
    if case.role == "pure_storage":
        realm = {
            "api_token": "fixture-only", "mgmt_endpoint": "https://fixture.invalid",
            "nfs_endpoint": "nfs.fixture.invalid", "nfs_server": "fixture-nfs-server",
            "nfs_policy": "fixture-nfs-policy", "realm_name": "fixture-realm",
        }
        objects.append({
            "kind": "Secret", "metadata": {"name": "pure-tenant-config-fstype-test", "namespace": "osac-system"},
            "data": {key: base64.b64encode(value.encode()).decode() for key, value in realm.items()},
        })
    if case.role in ("pure_storage", "osac_csi_storage") and include_csi_driver:
        objects.append({"kind": "CSIDriver", "metadata": {"name": CONTRACTS[case.role]["provisioner"]}})
    if case.role == "osac_csi_storage":
        # The VAST NFS node plugin a CLaaS cluster needs for VAST NFS tiers.
        key, _, value = CSI_DEFAULTS["osac_csi_vast_nfs_node_label"].partition("=")
        objects.append({"kind": "DaemonSet", "metadata": {
            "name": "fixture-vast-node-nfs", "namespace": CSI_DEFAULTS["osac_csi_driver_namespace"],
            "labels": {key: value}}})
        variables["_remote_kubeconfig"] = "/fixture/guest"
        variables["fulfillment_endpoint"] = "https://fulfillment.invalid"
        variables["fulfillment_issuer_url"] = "https://issuer.invalid"
    include = {"name": "Dispatch real provider", "ansible.builtin.include_role": {"name": "osac.service.storage_provider"}}
    if case == LOCAL:
        variables["csi_driver_install_tiers"] = tiers
        include["ansible.builtin.include_role"] = {"name": "osac.service.csi_driver_install", "tasks_from": "storage_classes"}
    tasks = [include]
    class_names = "storage_provider_storage_class_names"
    if case.role == "pure_storage":
        # The native Pure role returns class names directly.
        if expected is None and action == "ensure_storage_class":
            expected = [f"pure-{tier['protocol']}-fstype-test-{tier['name']}" for tier in tiers]
    elif case != LOCAL:
        class_names += " | map(attribute='name')"
        if action == "ensure_storage_class":
            tasks.append({"name": "Verify every requested tier is returned", "ansible.builtin.assert": {"that": [
                "storage_provider_storage_class_names | map(attribute='tier') | sort | list == storage_provider_tiers | map(attribute='name') | sort | list",
                f"{class_names} | unique | length == storage_provider_tiers | length",
            ]}})
    if expected is not None:
        tasks.append({"name": "Verify complete output", "ansible.builtin.assert": {"that":
            f"{class_names} | sort | list == expected_names | sort"},
            "vars": {"expected_names": expected}})
    return run_tasks(directory, tasks, variables, objects, environment)


def created_classes(calls):
    return [call["definition"] for call in calls
            if call["module"] == "k8s" and call["state"] == "present"
            and (call["definition"] or {}).get("kind") == "StorageClass"]


def assert_success(result):
    assert result.returncode == 0, result.stdout + result.stderr
