"""The hub kubeconfig of the secondary Kubernetes Manager's networking jobs.

The aap chart creates the objects and config-as-code mounts them. These tests
render both from the same values and lay the projected volume out on disk, so a
name or path that differs between the two sides fails here.
"""

import subprocess
from pathlib import Path

import pytest
import yaml
from ansible.parsing.dataloader import DataLoader
from ansible.template import Templar
from kubernetes import client, config

ROOT = Path(__file__).resolve().parents[2]
CHART = ROOT / "charts/aap"
CONFIG_AS_CODE = ROOT / "collections/ansible_collections/osac/config_as_code"
POD_TEMPLATE = CONFIG_AS_CODE / "roles/aap/templates/networking-operations-ig.j2"
ROLE_VARS = ROOT / "collections/ansible_collections/osac/templates/roles/openperouter_evpn/vars/main.yml"
NAMESPACE = "osac-test"
SECONDARY = "global.networking.secondaryK8sManager=openperouter_evpn"
HUB_NAME = "instanceGroups.networkFulfillment.hubName"
NEW_OBJECTS = {
    ("ServiceAccount", "osac-remote-access"),
    ("ClusterRoleBinding", f"osac-remote-access-{NAMESPACE}"),
    ("Secret", "osac-remote-access-token"),
    ("ConfigMap", "network-cluster-kubeconfigs"),
}


def helm(*settings):
    command = ["helm", "template", "aap-test", str(CHART), "--namespace", NAMESPACE]
    for setting in settings:
        command += ["--set", setting]
    return subprocess.run(command, capture_output=True, text=True, timeout=120)


def render(*settings):
    result = helm(*settings)
    assert result.returncode == 0, result.stderr
    documents = [d for d in yaml.safe_load_all(result.stdout) if d]
    return {(d["kind"], d["metadata"]["name"]): d for d in documents}


def networking_pod(monkeypatch, objects):
    """The networking pod spec that config-as-code renders from the chart's config-as-code Secret."""
    monkeypatch.delenv("NETWORKING_HUB_NAME", raising=False)
    for name, value in objects["Secret", "config-as-code-ig"]["stringData"].items():
        monkeypatch.setenv(name, value)
    variables = yaml.safe_load((CONFIG_AS_CODE / "playbooks/vars/config.yml").read_text())
    variables["aap_ee_image"] = "example.invalid/osac-ee:test"
    return yaml.safe_load(Templar(loader=DataLoader(), variables=variables).template(POD_TEMPLATE.read_text()))


def mount_cluster_access(pod, objects, root):
    """Write the files of the pod's cluster-access volume below root, as the kubelet does."""
    mount = next(m for m in pod["spec"]["containers"][0]["volumeMounts"] if m["name"] == "cluster-access")
    volume = next(v for v in pod["spec"]["volumes"] if v["name"] == "cluster-access")
    assert mount["readOnly"] is True
    for source in volume["projected"]["sources"]:
        (kind, reference), = source.items()
        manifest = objects[{"configMap": "ConfigMap", "secret": "Secret"}[kind], reference["name"]]
        # Kubernetes fills a service account token Secret.
        data = manifest.get("data") or {"token": "sa-token", "ca.crt": "test-ca"}
        for item in reference["items"]:
            path = Path(f"{root}{mount['mountPath']}") / item["path"]
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(data[item["key"]].replace("/var/run", f"{root}/var/run"))


@pytest.mark.parametrize("hub, settings", [("hub", []), ("east-1", [f"{HUB_NAME}=east-1"])])
def test_job_finds_a_kubeconfig_of_the_remote_access_account(monkeypatch, tmp_path, hub, settings):
    objects = render(SECONDARY, *settings)
    mount_cluster_access(networking_pod(monkeypatch, objects), objects, tmp_path)

    clusters_dir = yaml.safe_load(ROLE_VARS.read_text())["openperouter_evpn_clusters_dir"]
    kubeconfig = Path(f"{tmp_path}{clusters_dir}") / hub
    loaded = client.Configuration()
    config.load_kube_config(config_file=str(kubeconfig), client_configuration=loaded)
    assert loaded.host == "https://kubernetes.default.svc"
    assert list(loaded.api_key.values()) == ["Bearer sa-token"]
    assert loaded.verify_ssl
    assert Path(loaded.ssl_ca_cert).read_text() == "test-ca"


def test_token_belongs_to_the_account_the_role_accepts():
    objects = render(SECONDARY)
    secret = objects["Secret", "osac-remote-access-token"]
    assert secret["type"] == "kubernetes.io/service-account-token"
    assert secret["metadata"]["annotations"] == {"kubernetes.io/service-account.name": "osac-remote-access"}
    binding = objects["ClusterRoleBinding", f"osac-remote-access-{NAMESPACE}"]
    assert binding["roleRef"]["name"] == "cluster-admin"
    assert binding["subjects"] == [
        {"kind": "ServiceAccount", "name": "osac-remote-access", "namespace": NAMESPACE}]
    # The token exists only in the Secret that Kubernetes fills.
    assert "data" not in secret and "stringData" not in secret


def test_nothing_is_added_without_a_secondary_manager(monkeypatch):
    without = render()
    assert not NEW_OBJECTS & without.keys()
    assert "NETWORKING_HUB_NAME" not in without["Secret", "config-as-code-ig"]["stringData"]
    pod = networking_pod(monkeypatch, without)
    assert "cluster-access" not in str(pod)
    assert "/var/run/secrets/osac" not in str(pod)
    assert render(SECONDARY).keys() - without.keys() == NEW_OBJECTS


@pytest.mark.parametrize("name", ["", "../token", "Hub", "a" * 64])
def test_rejects_a_hub_name_that_is_not_a_dns_label(name):
    result = helm(SECONDARY, f"{HUB_NAME}={name}")
    assert result.returncode != 0
    assert "instanceGroups.networkFulfillment.hubName must be the name of the registered hub" in result.stderr
