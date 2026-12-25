"""config-as-code for a run that shares one AAP with other runs.

The run's instance id names its organization, a pre-created job credential
makes every container group launch its pods in this release's namespace, and
CI runs create no recurring schedules. Without those settings nothing changes.
"""

from pathlib import Path

import yaml
from ansible.parsing.dataloader import DataLoader
from ansible.template import Templar

CONFIG_AS_CODE = Path(__file__).parents[2] / "collections/ansible_collections/osac/config_as_code"
TEMPLATES = CONFIG_AS_CODE / "roles/aap/templates"
RUN_ENV = {
    "OSAC_INSTANCE_ID": "pr2100v1",
    "AAP_JOB_CREDENTIAL": "pr2100v1-vcluster",
    "OSAC_AAP_SCHEDULES_ENABLED": "false",
}


def render(monkeypatch, environment):
    for name in ("AAP_ORGANIZATION_NAME", "AAP_PREFIX", "REMOTE_CLUSTER_KUBECONFIG_SECRET_NAME", *RUN_ENV):
        monkeypatch.delenv(name, raising=False)
    monkeypatch.setenv("NAMESPACE", "osac")
    monkeypatch.setenv("AAP_PASSWORD", "unused")
    for name, value in environment.items():
        monkeypatch.setenv(name, value)
    variables = {
        **yaml.safe_load((CONFIG_AS_CODE / "playbooks/vars/config.yml").read_text()),
        **yaml.safe_load((CONFIG_AS_CODE / "roles/aap/vars/controller.yml").read_text()),
    }
    templar = Templar(loader=DataLoader(), variables=variables)
    real_lookup = templar.environment.globals["lookup"]

    def lookup(kind, *args, **kwargs):
        if kind.rsplit(".", 1)[-1] != "template":
            return real_lookup(kind, *args, **kwargs)
        return Templar(loader=DataLoader(), variables=variables).template((TEMPLATES / args[0]).read_text())

    templar.environment.globals["lookup"] = lookup
    keys = ("aap_organization_name", "controller_instance_groups", "controller_schedules")
    return {key: templar.template(variables[key]) for key in keys}


def pod_specs(groups):
    return [yaml.safe_load(group["pod_spec_override"]) for group in groups if group.get("pod_spec_override")]


def test_a_plain_install_keeps_its_organization_groups_and_schedules(monkeypatch):
    rendered = render(monkeypatch, {})

    assert rendered["aap_organization_name"] == "osac"
    assert all(not group["credential"] for group in rendered["controller_instance_groups"])
    assert all("namespace" not in spec["metadata"] for spec in pod_specs(rendered["controller_instance_groups"]))
    assert len(rendered["controller_schedules"]) == 3


def test_a_shared_aap_run_uses_its_organization_credential_and_namespace(monkeypatch):
    rendered = render(monkeypatch, RUN_ENV)
    groups = rendered["controller_instance_groups"]

    assert rendered["aap_organization_name"] == "pr2100v1"
    assert {group["credential"] for group in groups} == {"pr2100v1-vcluster"}
    specs = pod_specs(groups)
    assert len(specs) == len(groups)
    assert all(spec["metadata"]["namespace"] == "osac" for spec in specs)
    run_ids = [env["value"] for spec in specs for env in spec["spec"]["containers"][0].get("env", [])
               if env["name"] == "OSAC_INSTANCE_ID"]
    assert run_ids and set(run_ids) == {"pr2100v1"}
    assert rendered["controller_schedules"] == []


def test_cluster_and_bare_metal_jobs_mount_the_remote_kubeconfig(monkeypatch):
    rendered = render(monkeypatch, {"REMOTE_CLUSTER_KUBECONFIG_SECRET_NAME": "remote-cluster-kubeconfig"})
    for suffix in ("-cluster-fulfillment-ig", "-bare-metal-fulfillment-ig"):
        group = next(g for g in rendered["controller_instance_groups"] if g["name"].endswith(suffix))
        container = yaml.safe_load(group["pod_spec_override"])["spec"]["containers"][0]
        assert {"name": "OSAC_REMOTE_CLUSTER_KUBECONFIG", "value": "/etc/osac/remote-cluster-kubeconfig"} in container["env"]
        assert {"name": "remote-cluster-kubeconfig", "mountPath": "/etc/osac", "readOnly": True} in container["volumeMounts"]
