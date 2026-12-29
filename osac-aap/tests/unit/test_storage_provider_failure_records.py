"""ensure_storage_class keeps the failure record of every failed provider backend pair."""

import json
import os
import subprocess
import sys
from pathlib import Path

import pytest

OSAC_AAP = Path(__file__).resolve().parents[2]
# Both are served by osac_csi_storage. The netapp pair sorts, and so runs, first.
NETAPP = {"name": "silver", "protocol": "block", "provider": "netapp", "backend_id": "be-netapp"}
OSAC_CSI = {"name": "gold", "protocol": "nfs", "provider": "osac-csi", "backend_id": "be-csi"}

K8S_STUB = """
from ansible.module_utils.basic import AnsibleModule

module = AnsibleModule(argument_spec={
    "kubeconfig": {"type": "str"},
    "validate_certs": {"type": "bool", "default": True},
    "state": {"type": "str"},
    "definition": {"type": "dict"},
})
module.fail_json(msg="planted StorageClass failure")
"""

# Answers each CSIDriver lookup in turn from OSAC_DRIVER_REGISTERED, a JSON list.
# Non-CSIDriver lookups (e.g. existing StorageClass pre-checks) report absent.
K8S_INFO_STUB = """
import json
import os
from pathlib import Path
from ansible.module_utils.basic import AnsibleModule

module = AnsibleModule(argument_spec={
    "kubeconfig": {"type": "str"},
    "validate_certs": {"type": "bool", "default": True},
    "api_version": {"type": "str"},
    "kind": {"type": "str"},
    "name": {"type": "str"},
})
if module.params["kind"] != "CSIDriver":
    module.exit_json(changed=False, resources=[])
counter = Path(os.environ["OSAC_LOOKUPS"])
lookup = int(counter.read_text())
counter.write_text(str(lookup + 1))
registered = json.loads(os.environ["OSAC_DRIVER_REGISTERED"])[lookup]
module.exit_json(changed=False, resources=[{"metadata": {"name": "driver"}}] if registered else [])
"""


def failure_records(tmp_path, driver_registered):
    """Fail both pairs; return the records in the fact and in the job stats."""
    modules = tmp_path / "ansible_collections/kubernetes/core/plugins/modules"
    modules.mkdir(parents=True)
    (modules / "k8s.py").write_text(K8S_STUB)
    (modules / "k8s_info.py").write_text(K8S_INFO_STUB)

    kubeconfig = tmp_path / "guest.kubeconfig"
    kubeconfig.write_text("apiVersion: v1\nkind: Config\n")
    lookups = tmp_path / "lookups"
    lookups.write_text("0")
    records = tmp_path / "records.json"
    playbook = tmp_path / "ensure.json"
    playbook.write_text(
        json.dumps(
            [
                {
                    "name": "Run ensure_storage_class with two failing pairs",
                    "hosts": "localhost",
                    "gather_facts": False,
                    "vars": {
                        "ansible_connection": "local",
                        "ansible_python_interpreter": sys.executable,
                        "_remote_kubeconfig": str(kubeconfig),
                        "tenant_name": "acme",
                        "tenant_namespace": "osac-tenants",
                    },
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
                                        "storage_provider_provisioning_target": "caas",
                                        "storage_provider_tiers": [OSAC_CSI, NETAPP],
                                        "storage_provider_backend_connections": {},
                                    },
                                }
                            ],
                            "rescue": [
                                {
                                    "name": "Write the failure records",
                                    "ansible.builtin.copy": {
                                        "dest": str(records),
                                        "mode": "0600",
                                        "content": "{{ osac_storage_provider_failures | to_json }}",
                                    },
                                },
                                {
                                    "name": "Write the failure message",
                                    "ansible.builtin.copy": {
                                        "dest": str(tmp_path / "message.txt"),
                                        "mode": "0600",
                                        "content": "{{ ansible_failed_result.msg }}",
                                    },
                                },
                            ],
                        }
                    ],
                }
            ]
        )
    )
    result = subprocess.run(
        ["ansible-playbook", "-i", "localhost,", str(playbook)],
        cwd=OSAC_AAP,
        env={
            **os.environ,
            "ANSIBLE_CONFIG": str(OSAC_AAP / "ansible.cfg"),
            "ANSIBLE_COLLECTIONS_PATH": f"{tmp_path}:{OSAC_AAP / 'collections'}:{OSAC_AAP / 'vendor'}",
            "ANSIBLE_FORCE_COLOR": "false",
            "ANSIBLE_STDOUT_CALLBACK": "default",
            "ANSIBLE_SHOW_CUSTOM_STATS": "true",
            "OSAC_DRIVER_REGISTERED": json.dumps(driver_registered),
            "OSAC_LOOKUPS": str(lookups),
        },
        capture_output=True,
        text=True,
        timeout=90,
        check=False,
    )
    assert records.exists(), result.stdout + result.stderr
    stats = result.stdout.split("RUN: ", 1)[1]
    return json.loads(records.read_text()), json.JSONDecoder().raw_decode(stats)[0]["osac_storage_provider_failures"]


@pytest.mark.parametrize(
    ("driver_registered", "expected"),
    [
        pytest.param([False, False], [("silver", "be-netapp"), ("gold", "be-csi")], id="both-record"),
        # The second pair fails on the StorageClass, which has no record of its own.
        pytest.param([False, True], [("silver", "be-netapp")], id="first-records"),
        pytest.param([True, False], [("gold", "be-csi")], id="second-records"),
    ],
)
def test_every_failed_pairs_record_is_kept(tmp_path, driver_registered, expected):
    fact, stats = failure_records(tmp_path, driver_registered)

    assert [(record["tiers"], record["backend_ids"]) for record in fact] == [
        ([tier], [backend]) for tier, backend in expected
    ]
    assert {record["reason"] for record in fact} == {"csi_driver_not_registered"}
    assert stats == fact
    # Both pairs failed, so the message must not say that other pairs ran.
    message = (tmp_path / "message.txt").read_text()
    assert "2 of 2" in message
    assert "other pairs" not in message


# Fails only the netapp pair's StorageClass and records every class written.
K8S_ONE_FAILING_STUB = """
import json
import os
from ansible.module_utils.basic import AnsibleModule

module = AnsibleModule(argument_spec={
    "kubeconfig": {"type": "str"},
    "validate_certs": {"type": "bool", "default": True},
    "state": {"type": "str"},
    "definition": {"type": "dict"},
})
name = module.params["definition"]["metadata"]["name"]
if name == "osac-acme-silver":
    module.fail_json(msg="planted StorageClass failure")
with open(os.environ["OSAC_CREATED"], "a") as created:
    created.write(json.dumps(name) + "\\n")
module.exit_json(changed=True)
"""


def test_healthy_pair_creates_and_reports_its_class_when_another_fails(tmp_path):
    modules = tmp_path / "ansible_collections/kubernetes/core/plugins/modules"
    modules.mkdir(parents=True)
    (modules / "k8s.py").write_text(K8S_ONE_FAILING_STUB)
    (modules / "k8s_info.py").write_text(K8S_INFO_STUB)
    kubeconfig = tmp_path / "guest.kubeconfig"
    kubeconfig.write_text("apiVersion: v1\nkind: Config\n")
    lookups = tmp_path / "lookups"
    lookups.write_text("0")
    created = tmp_path / "created.jsonl"
    created.write_text("")
    outcome = tmp_path / "outcome.json"
    playbook = tmp_path / "ensure.json"
    playbook.write_text(json.dumps([{
        "name": "Run ensure_storage_class with one failing pair",
        "hosts": "localhost",
        "gather_facts": False,
        "vars": {
            "ansible_connection": "local",
            "ansible_python_interpreter": sys.executable,
            "_remote_kubeconfig": str(kubeconfig),
            "tenant_name": "acme",
            "tenant_namespace": "osac-tenants",
        },
        "tasks": [{
            "name": "Dispatch",
            "block": [
                {
                    "name": "Include storage_provider",
                    "ansible.builtin.include_role": {"name": "osac.service.storage_provider"},
                    "vars": {
                        "storage_provider_action": "ensure_storage_class",
                        "storage_provider_csi_backends_enabled": False,
                        "storage_provider_provisioning_target": "caas",
                        "storage_provider_tiers": [OSAC_CSI, NETAPP],
                        "storage_provider_backend_connections": {},
                    },
                },
                {"name": "The job must fail", "ansible.builtin.fail": {"msg": "not reached"}},
            ],
            "rescue": [{
                "name": "Write the outcome",
                "ansible.builtin.copy": {
                    "dest": str(outcome),
                    "mode": "0600",
                    "content": (
                        "{{ {'msg': ansible_failed_result.msg, 'task': ansible_failed_task.name,"
                        " 'names': storage_provider_storage_class_names | map(attribute='name') | list}"
                        " | to_json }}"
                    ),
                },
            }],
        }],
    }]))
    result = subprocess.run(
        ["ansible-playbook", "-i", "localhost,", str(playbook)],
        cwd=OSAC_AAP,
        env={
            **os.environ,
            "ANSIBLE_CONFIG": str(OSAC_AAP / "ansible.cfg"),
            "ANSIBLE_COLLECTIONS_PATH": f"{tmp_path}:{OSAC_AAP / 'collections'}:{OSAC_AAP / 'vendor'}",
            "ANSIBLE_FORCE_COLOR": "false",
            "ANSIBLE_STDOUT_CALLBACK": "default",
            "OSAC_DRIVER_REGISTERED": json.dumps([True, True]),
            "OSAC_LOOKUPS": str(lookups),
            "OSAC_CREATED": str(created),
        },
        capture_output=True,
        text=True,
        timeout=90,
        check=False,
    )
    assert outcome.exists(), result.stdout + result.stderr
    run = json.loads(outcome.read_text())

    # The failing netapp pair runs first; the osac-csi pair still creates its class.
    assert [json.loads(line) for line in created.read_text().splitlines()] == ["osac-acme-gold"]
    assert run["names"] == ["osac-acme-gold"]
    assert run["task"].startswith("Fail naming each failed pair")
    assert "1 of 2" in run["msg"]
    assert "The other pairs still ran." in run["msg"]
    assert "netapp/be-netapp" in run["msg"]
    assert "osac_csi/be-csi" not in run["msg"]
