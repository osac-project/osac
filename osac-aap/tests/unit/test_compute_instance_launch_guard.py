"""Exercise the ComputeInstance create guard with a mocked Kubernetes read."""

import json
import os
import subprocess
import sys
import textwrap
from pathlib import Path

import pytest

OSAC_AAP = Path(__file__).resolve().parents[2]
GUARD_TASKS = (
    OSAC_AAP
    / "collections/ansible_collections/osac/service/roles/provisioning_guard/tasks/validate_active.yaml"
)


@pytest.fixture
def ansible_guard_run(tmp_path):
    collection_root = tmp_path / "collections"
    mock_module = collection_root / "ansible_collections/kubernetes/core/plugins/modules/k8s_info.py"
    mock_module.parent.mkdir(parents=True)
    mock_module.write_text(
        textwrap.dedent(
            """
            import os
            from ansible.module_utils.basic import AnsibleModule

            module = AnsibleModule(argument_spec={
                "api_version": {"type": "str", "required": True},
                "kind": {"type": "str", "required": True},
                "namespace": {"type": "str", "required": True},
                "name": {"type": "str", "required": True},
            })
            scenario = os.environ["OSAC_TEST_CI_SCENARIO"]
            if scenario.startswith("tenant-"):
                scenario = scenario.removeprefix("tenant-") if module.params["kind"] == "Tenant" else "active"
            if scenario == "read-error":
                module.fail_json(msg="mock Kubernetes API unavailable")
            if scenario in {"absent", "discovery-error"}:
                module.exit_json(changed=False, api_found=scenario == "absent", resources=[])
            uid = "old-uid" if scenario == "replaced" else "expected-uid"
            metadata = {"uid": uid}
            if scenario == "deleting":
                metadata["deletionTimestamp"] = "2026-12-09T00:00:00Z"
            if scenario == "active-null":
                metadata["deletionTimestamp"] = None
            module.exit_json(changed=False, resources=[{"metadata": metadata}])
            """
        )
    )

    sentinel = tmp_path / "provisioning-side-effect"
    playbook = tmp_path / "guard-test.yml"
    playbook.write_text(
        textwrap.dedent(
            f"""
            ---
            - hosts: localhost
              gather_facts: false
              vars:
                osac_provisioning_kind: ComputeInstance
                osac_provisioning_resource:
                  metadata:
                    namespace: test-namespace
                    name: test-vm
                    uid: expected-uid
              tasks:
                - ansible.builtin.include_tasks: {GUARD_TASKS}
                - name: Simulated provisioning side effect
                  ansible.builtin.copy:
                    content: created
                    dest: {sentinel}
            """
        )
    )

    def run(scenario, job_playbook=None, extra_vars=None):
        environment = os.environ.copy()
        environment["ANSIBLE_COLLECTIONS_PATH"] = (
            f"{collection_root}:{OSAC_AAP / 'collections'}:{OSAC_AAP / 'vendor'}"
        )
        environment["ANSIBLE_CONFIG"] = str(OSAC_AAP / "ansible.cfg")
        environment["ANSIBLE_STDOUT_CALLBACK"] = "default"
        environment["ANSIBLE_LOCAL_TEMP"] = str(tmp_path / "local-tmp")
        environment["ANSIBLE_REMOTE_TEMP"] = str(tmp_path / "remote-tmp")
        (tmp_path / "local-tmp").mkdir(exist_ok=True)
        (tmp_path / "remote-tmp").mkdir(exist_ok=True)
        environment["OSAC_TEST_CI_SCENARIO"] = scenario
        sentinel.unlink(missing_ok=True)
        command = [sys.executable, "-m", "ansible.cli.playbook", "-i", "localhost,", "-c", "local", str(job_playbook or playbook)]
        if extra_vars is not None:
            command.extend(["-e", json.dumps(extra_vars)])
        result = subprocess.run(
            command,
            cwd=OSAC_AAP,
            env=environment,
            text=True,
            capture_output=True,
            check=False,
            timeout=30,
        )
        return result, sentinel.exists()

    return run


@pytest.mark.parametrize(
    "scenario",
    ["absent", "replaced", "deleting", "read-error", "discovery-error"],
)
def test_guard_stops_before_provisioning_when_ci_is_not_authorized(ansible_guard_run, scenario):
    result, side_effect_occurred = ansible_guard_run(scenario)

    assert result.returncode != 0, result.stdout + result.stderr
    assert not side_effect_occurred
    output = result.stdout + result.stderr
    expected = {
        "absent": "is absent, has been replaced, or is being deleted",
        "replaced": "is absent, has been replaced, or is being deleted",
        "deleting": "is absent, has been replaced, or is being deleted",
        "read-error": "Could not read the original resource from the hub API.",
        "discovery-error": "Could not read the original resource from the hub API.",
    }
    assert expected[scenario] in output


@pytest.mark.parametrize("scenario", ["active", "active-null"])
def test_guard_allows_provisioning_for_the_same_active_ci(ansible_guard_run, scenario):
    result, side_effect_occurred = ansible_guard_run(scenario)

    assert result.returncode == 0, result.stdout + result.stderr
    assert side_effect_occurred


@pytest.mark.parametrize("scenario", ["tenant-absent", "tenant-replaced", "tenant-deleting"])
def test_caas_storage_stops_when_the_owning_tenant_is_inactive(ansible_guard_run, scenario):
    cluster = {"kind": "ClusterOrder", "metadata": {"name": "cluster", "namespace": "osac", "uid": "expected-uid"}}
    tenant = {"metadata": {"name": "tenant", "namespace": "osac", "uid": "expected-uid"}}
    result, _ = ansible_guard_run(
        scenario,
        OSAC_AAP / "playbook_osac_create_tenant_cluster_storage.yml",
        {"osac_job_vars": {"resource": cluster}, "osac_storage_tenant": tenant},
    )
    output = result.stdout + result.stderr
    assert result.returncode != 0, output
    assert "Tenant osac/tenant is absent, has been replaced, or is being deleted" in output
    assert "TASK [Show resource metadata]" not in output
