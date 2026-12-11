import json
import os
import subprocess
import sys
from pathlib import Path

OSAC_AAP_ROOT = Path(__file__).resolve().parents[2]
TARGET_ROOT = OSAC_AAP_ROOT / "tests/integration/targets/bmaas_metal3"
TASK_ROOT = TARGET_ROOT / "tasks"
FAKE_COLLECTIONS = TARGET_ROOT / "test_collections"
REAL_COLLECTIONS = OSAC_AAP_ROOT / "collections"
VENDOR_COLLECTIONS = OSAC_AAP_ROOT / "vendor"

SOURCE_SECRET_KEY = "v1|Secret|tenant-test|source-user-data"
IMAGE_URL = "https://images.example.test/osac/test-image.qcow2"

# Synthetic SSH keys generated for these tests; not usable credentials.
SSH_KEY_ONE = (
    "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIHPBQN+RDM8RDva2iiZjnuOYGGdFUI4t4bX1JefSZWgo"
    " ci-osac-multi-key-one@example.com"
)
SSH_KEY_TWO = (
    "ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABAQC80pJWfdJzXvo3SIsL+85IOpR+bK4+LRpIJxtPBqfIz"
    "+c2ILqSbMdhNt3pjl9j1YcjEa9HRWVLqryY5MYFKnsaFZWnLGBImPe7OQyIBn5gCsDLjiayH3cFo3ogCiq"
    "hyOVQUhl+x84zJXaWv/+acL571DENvu4PD/v8gR/MimVOt/jSWBs1RjecTEvCP8xdDdWqNioU3q0yzCDn"
    "Rt9MHhDq1xbNyjo03TGSju8jCZeZJDtcebCSjzVYfmFfvBLBGhOyGCGU3Nf46EplEf87s/Zf6GwUzUSpIC"
    "NLcflCnC8mRw9C1Q4Qg57jKfqYZIETuxFfLzZ96bsw19sFZ4sIKlPr ci-osac-multi-key-two@example.com"
)
SSH_KEY_BUNDLE = SSH_KEY_ONE + "\n" + SSH_KEY_TWO


def source_secret():
    return {
        "apiVersion": "v1",
        "kind": "Secret",
        "metadata": {"name": "source-user-data", "namespace": "tenant-test"},
        "data": {"user-data": "I2Nsb3VkLWNvbmZpZwo="},
    }


def bare_metal_instance():
    return {
        "metadata": {"name": "test-instance", "namespace": "tenant-test"},
        "spec": {
            "externalHostID": "openstack-node-1",
            "hostClass": "openstack",
            "networkClass": "openstack",
        },
    }


def template_params(**overrides):
    params = {
        "imageURL": IMAGE_URL,
        "privateNetwork": "private-net",
        "attachFloatingIp": False,
    }
    params.update(overrides)
    return params


def run_role(tmp_path, resources, *, params=None):
    state_path = tmp_path / "state.json"
    state_path.write_text(
        json.dumps({"resources": resources, "operations": []}), encoding="utf-8"
    )
    variables = {
        "ansible_python_interpreter": sys.executable,
        "bm_test_state_file": str(state_path),
        "bm_test_bare_metal_instance": bare_metal_instance(),
    }
    if params is not None:
        variables["bm_test_template_params"] = params
    vars_path = tmp_path / "vars.json"
    vars_path.write_text(json.dumps(variables), encoding="utf-8")

    env = os.environ.copy()
    env["ANSIBLE_CONFIG"] = str(OSAC_AAP_ROOT / "tests/integration/ansible.cfg")
    env["ANSIBLE_COLLECTIONS_PATH"] = os.pathsep.join(
        [str(FAKE_COLLECTIONS), str(REAL_COLLECTIONS), str(VENDOR_COLLECTIONS)]
    )
    result = subprocess.run(
        ["ansible-playbook", str(TASK_ROOT / "unit_create_openstack.yml"), "-e", f"@{vars_path}"],
        cwd=OSAC_AAP_ROOT / "tests/integration",
        env=env,
        text=True,
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        check=False,
    )
    return result, json.loads(state_path.read_text(encoding="utf-8"))


def deploy_operations(state):
    return [
        operation
        for operation in state["operations"]
        if operation["module"] == "baremetal_node_action" and operation["deploy"]
    ]


def deployed_config_drive(state):
    operations = deploy_operations(state)
    assert len(operations) == 1, operations
    return operations[0]["config_drive"]


def test_deploy_carries_a_typed_bundle_as_named_entries(tmp_path):
    result, state = run_role(
        tmp_path,
        {},
        params=template_params(sshPublicKey=SSH_KEY_BUNDLE),
    )

    assert result.returncode == 0, result.stdout
    config_drive = deployed_config_drive(state)
    assert config_drive["meta_data"]["public_keys"] == {
        "osac": SSH_KEY_ONE,
        "osac-2": SSH_KEY_TWO,
    }


def test_typed_bundle_replaces_a_copresent_legacy_ssh_keys_list(tmp_path):
    result, state = run_role(
        tmp_path,
        {},
        params=template_params(sshPublicKey=SSH_KEY_BUNDLE, sshKeys=[SSH_KEY_TWO]),
    )

    assert result.returncode == 0, result.stdout
    config_drive = deployed_config_drive(state)
    assert config_drive["meta_data"]["public_keys"] == {
        "osac": SSH_KEY_ONE,
        "osac-2": SSH_KEY_TWO,
    }


def test_single_typed_key_keeps_the_osac_name(tmp_path):
    result, state = run_role(
        tmp_path,
        {},
        params=template_params(sshPublicKey=SSH_KEY_ONE),
    )

    assert result.returncode == 0, result.stdout
    config_drive = deployed_config_drive(state)
    assert config_drive["meta_data"]["public_keys"] == {"osac": SSH_KEY_ONE}


def test_legacy_ssh_keys_list_still_renders_numeric_entries(tmp_path):
    result, state = run_role(
        tmp_path,
        {},
        params=template_params(sshKeys=[SSH_KEY_ONE, SSH_KEY_TWO]),
    )

    assert result.returncode == 0, result.stdout
    config_drive = deployed_config_drive(state)
    assert config_drive["meta_data"]["public_keys"] == {
        "0": SSH_KEY_ONE,
        "1": SSH_KEY_TWO,
    }


def test_deploy_fails_on_an_invalid_typed_bundle_line(tmp_path):
    result, state = run_role(
        tmp_path,
        {},
        params=template_params(sshPublicKey=SSH_KEY_ONE + "\nnot-an-ssh-key"),
    )

    assert result.returncode != 0
    assert "line 2: invalid OpenSSH public key" in result.stdout
    assert "not-an-ssh-key" not in result.stdout
    assert deploy_operations(state) == []


def test_user_data_secret_bytes_reach_the_config_drive_unchanged(tmp_path):
    result, state = run_role(
        tmp_path,
        {SOURCE_SECRET_KEY: source_secret()},
        params=template_params(userDataSecret="source-user-data", sshPublicKey=SSH_KEY_ONE),
    )

    assert result.returncode == 0, result.stdout
    config_drive = deployed_config_drive(state)
    assert config_drive["user_data"] == "#cloud-config\n"
