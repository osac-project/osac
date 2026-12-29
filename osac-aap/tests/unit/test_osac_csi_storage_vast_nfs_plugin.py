"""A VAST NFS tier on caas needs the VAST NFS node plugin on the tenant cluster."""

import json
import os
import subprocess
import sys
from pathlib import Path

import pytest
import yaml

OSAC_AAP = Path(__file__).resolve().parents[2]
PLUGIN_LABEL = "app.kubernetes.io/name=vast-csi-node-nfs"

VAST_NFS = {"name": "nfsgold", "protocol": "nfs", "provider": "vast", "backend_id": "be-vast"}
VAST_NFS_2 = {"name": "nfssilver", "protocol": "nfs", "provider": "vast", "backend_id": "be-vast2"}
VAST_BLOCK = {"name": "blkgold", "protocol": "block", "provider": "vast", "backend_id": "be-vast"}
NETAPP = {"name": "bronze", "protocol": "block", "provider": "netapp", "backend_id": "be-netapp"}

# Records every call. The DaemonSet is found only in the driver namespace and
# only by the label the csi-driver chart gives the VAST NFS node plugin.
K8S_STUB = """
import json
import os
from pathlib import Path
from ansible.module_utils.basic import AnsibleModule

module = AnsibleModule(argument_spec={
    "api_version": {"type": "str"},
    "kind": {"type": "str"},
    "name": {"type": "str"},
    "namespace": {"type": "str"},
    "kubeconfig": {"type": "str"},
    "validate_certs": {"type": "bool", "default": True},
    "state": {"type": "str"},
    "definition": {"type": "dict"},
    "label_selectors": {"type": "list", "elements": "str"},
})
params = module.params
with open(os.environ["OSAC_CAPTURE"], "a") as capture:
    capture.write(json.dumps({"module": Path(__file__).stem, **params}) + "\\n")

resources = []
if params["kind"] == "CSIDriver":
    resources = [{"metadata": {"name": params["name"]}}]
elif params["kind"] == "DaemonSet" and os.environ["OSAC_PLUGIN_INSTALLED"] == "true":
    if params["namespace"] == "osac-csi" and params["label_selectors"] == ["%s"]:
        resources = [{"metadata": {"name": "osac-csi-node-csi-driver-vast-node-nfs"}}]
module.exit_json(changed=False, resources=resources)
""" % PLUGIN_LABEL


def run_ensure(tmp_path, tiers, target="caas", plugin_installed=False, connections=None):
    """Run ensure_storage_class; return the outcome, StorageClasses and DaemonSet lookups."""
    modules = tmp_path / "ansible_collections/kubernetes/core/plugins/modules"
    modules.mkdir(parents=True)
    for name in ("k8s", "k8s_info"):
        (modules / f"{name}.py").write_text(K8S_STUB)

    kubeconfig = tmp_path / "guest.kubeconfig"
    kubeconfig.write_text("apiVersion: v1\nkind: Config\n")
    outcome = tmp_path / "outcome.json"
    result_task = {
        "name": "Write the outcome",
        "ansible.builtin.copy": {
            "dest": str(outcome),
            "mode": "0600",
            "content": (
                "{{ {'msg': ansible_failed_result.msg | default(''),"
                " 'failures': osac_storage_provider_failures | default([])} | to_json }}"
            ),
        },
    }
    play_vars = {
        "ansible_connection": "local",
        "ansible_python_interpreter": sys.executable,
        "tenant_name": "acme",
        "tenant_namespace": "osac-tenants",
    }
    if target == "caas":
        play_vars["_remote_kubeconfig"] = str(kubeconfig)
    playbook = tmp_path / "ensure.json"
    playbook.write_text(
        json.dumps(
            [
                {
                    "name": "Run ensure_storage_class",
                    "hosts": "localhost",
                    "gather_facts": False,
                    "vars": play_vars,
                    "tasks": [
                        {
                            "name": "Dispatch",
                            "block": [
                                {
                                    "name": "Include storage_provider",
                                    "ansible.builtin.include_role": {"name": "osac.service.storage_provider"},
                                    "vars": {
                                        "storage_provider_action": "ensure_storage_class",
                                        "storage_provider_csi_backends_enabled": False,
                                        "storage_provider_provisioning_target": target,
                                        "storage_provider_tiers": tiers,
                                        "storage_provider_backend_connections": connections or {},
                                    },
                                },
                                result_task,
                            ],
                            "rescue": [result_task],
                        }
                    ],
                }
            ]
        )
    )

    capture = tmp_path / "calls.jsonl"
    capture.write_text("")
    result = subprocess.run(
        ["ansible-playbook", "-i", "localhost,", str(playbook)],
        cwd=OSAC_AAP,
        env={
            **os.environ,
            "ANSIBLE_CONFIG": str(OSAC_AAP / "ansible.cfg"),
            "ANSIBLE_COLLECTIONS_PATH": f"{tmp_path}:{OSAC_AAP / 'collections'}:{OSAC_AAP / 'vendor'}",
            "ANSIBLE_FORCE_COLOR": "false",
            "ANSIBLE_STDOUT_CALLBACK": "default",
            "OSAC_CAPTURE": str(capture),
            "OSAC_PLUGIN_INSTALLED": str(plugin_installed).lower(),
        },
        capture_output=True,
        text=True,
        timeout=90,
        check=False,
    )
    assert result.returncode == 0, result.stdout + result.stderr
    calls = [json.loads(line) for line in capture.read_text().splitlines()]
    classes = sorted(
        call["definition"]["metadata"]["name"]
        for call in calls
        if call["module"] == "k8s" and (call["definition"] or {}).get("kind") == "StorageClass"
    )
    lookups = [call for call in calls if call["kind"] == "DaemonSet"]
    return json.loads(outcome.read_text()), classes, lookups


def test_plugin_label_selects_the_charts_nfs_node_daemonset():
    """The role looks the plugin up by the label the csi-driver chart gives it."""
    defaults = yaml.safe_load(
        (OSAC_AAP / "collections/ansible_collections/osac/templates/roles/osac_csi_storage/defaults/main.yaml")
        .read_text()
    )
    rendered = subprocess.run(
        [
            "helm", "template", "fixture", str(OSAC_AAP.parent / "osac-csi-driver/charts/csi-driver"),
            "--namespace", defaults["osac_csi_driver_namespace"], "--set", "mode=guestNode",
            "--set", "vendors.vast.enabled=true", "--set", "vendors.vast.protocols.nfs.enabled=true",
            "--show-only", "templates/vast-node.yaml",
        ],
        capture_output=True, text=True, timeout=30, check=False,
    )
    assert rendered.returncode == 0, rendered.stderr
    key, _, value = defaults["osac_csi_vast_nfs_node_label"].partition("=")
    daemonsets = [doc for doc in yaml.safe_load_all(rendered.stdout) if doc and doc["kind"] == "DaemonSet"]
    selected = [doc["metadata"]["name"] for doc in daemonsets if doc["metadata"]["labels"].get(key) == value]

    assert len(daemonsets) > 1
    assert selected == ["fixture-csi-driver-vast-node-nfs"]


def test_missing_plugin_refuses_the_nfs_tiers_and_keeps_the_others(tmp_path):
    outcome, classes, _ = run_ensure(tmp_path, [VAST_NFS, VAST_NFS_2, NETAPP])

    assert classes == ["osac-acme-bronze"]
    assert "nfsgold" in outcome["msg"]
    assert "nfssilver" in outcome["msg"]
    assert "bronze" not in outcome["msg"]
    assert [failure["reason"] for failure in outcome["failures"]] == ["vast_nfs_plugin_not_installed"]
    assert outcome["failures"][0]["tiers"] == ["nfsgold", "nfssilver"]
    assert outcome["failures"][0]["backend_ids"] == ["be-vast", "be-vast2"]


def test_missing_plugin_and_block_tier_are_reported_in_one_failure(tmp_path):
    outcome, classes, _ = run_ensure(tmp_path, [VAST_NFS, VAST_BLOCK, NETAPP])

    assert classes == ["osac-acme-bronze"]
    assert "nfsgold" in outcome["msg"]
    assert "blkgold" in outcome["msg"]
    assert {failure["reason"]: failure["tiers"] for failure in outcome["failures"]} == {
        "vast_block_unsupported_on_caas": ["blkgold"],
        "vast_nfs_plugin_not_installed": ["nfsgold"],
    }


def test_failed_pair_and_refused_tiers_are_all_reported(tmp_path, monkeypatch):
    # The netapp pair runs first. Only its CSIDriver lookup finds nothing.
    stub = K8S_STUB.replace(
        'if params["kind"] == "CSIDriver":',
        'lookups = Path(os.environ["OSAC_CAPTURE"]).read_text().count(\'"kind": "CSIDriver"\')\n'
        'if params["kind"] == "CSIDriver" and lookups > 1:',
    )
    assert stub != K8S_STUB
    monkeypatch.setitem(globals(), "K8S_STUB", stub)
    outcome, classes, _ = run_ensure(tmp_path, [VAST_NFS, VAST_BLOCK, NETAPP])

    assert classes == []
    assert "netapp/be-netapp" in outcome["msg"]
    assert "blkgold" in outcome["msg"]
    assert "nfsgold" in outcome["msg"]
    # The VAST pair ran but created no StorageClass: the message says only that it ran.
    assert "The other pairs still ran." in outcome["msg"]
    assert "were created" not in outcome["msg"]
    assert [(failure["reason"], failure["tiers"]) for failure in outcome["failures"]] == [
        ("csi_driver_not_registered", ["bronze"]),
        ("vast_block_unsupported_on_caas", ["blkgold"]),
        ("vast_nfs_plugin_not_installed", ["nfsgold"]),
    ]


def test_installed_plugin_creates_the_nfs_tiers(tmp_path):
    outcome, classes, lookups = run_ensure(tmp_path, [VAST_NFS, VAST_NFS_2, NETAPP], plugin_installed=True)

    assert classes == ["osac-acme-bronze", "osac-acme-nfsgold", "osac-acme-nfssilver"]
    assert outcome == {"msg": "", "failures": []}
    assert lookups
    assert all(call["kubeconfig"].endswith("guest.kubeconfig") for call in lookups)


@pytest.mark.parametrize(
    ("tiers", "expected_classes", "expected_reasons"),
    [
        ([NETAPP], ["osac-acme-bronze"], []),
        ([VAST_BLOCK], [], ["vast_block_unsupported_on_caas"]),
    ],
)
def test_no_lookup_without_a_vast_nfs_tier(tmp_path, tiers, expected_classes, expected_reasons):
    outcome, classes, lookups = run_ensure(tmp_path, tiers)

    assert classes == expected_classes
    assert [failure["reason"] for failure in outcome["failures"]] == expected_reasons
    assert lookups == []


def test_vmaas_does_not_need_the_plugin(tmp_path):
    outcome, _, lookups = run_ensure(
        tmp_path, [VAST_NFS], target="vmaas", connections={"be-vast": {"endpoint": "vast.invalid:443"}}
    )

    assert lookups == []
    assert "not supported without admin credentials" in outcome["msg"]
