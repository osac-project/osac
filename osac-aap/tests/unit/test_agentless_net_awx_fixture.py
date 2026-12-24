import json
import os
import subprocess
import sys
from pathlib import Path

import pytest

INTEGRATION_COMMON = Path(__file__).resolve().parents[1] / "integration" / "common"
sys.path.insert(0, str(INTEGRATION_COMMON))

import agentless_net_awx_fixture as fixture_module  # noqa: E402


def prepare_fixture(tmp_path, name="job-one", job_workspace="/runner/work"):
    return fixture_module.prepare_agentless_net_awx_fixture(
        tmp_path,
        job_workspace=job_workspace,
        project_root_in_job="/runner/project",
        tenant="tenant-a",
        fixture_name=name,
    )


def test_prepare_returns_job_paths_inventory_and_seeded_network_state(
    tmp_path
):
    fixture = prepare_fixture(tmp_path)

    assert fixture.workspace == tmp_path / "job-one"
    assert fixture.job_environment["AGENTLESS_NET_STATE_FILE"] == (
        "/runner/work/job-one/network.sqlite3"
    )
    assert json.loads(fixture.job_environment["AGENTLESS_NET_VN_INVENTORY"]) == (
        fixture.inventory
    )
    assert fixture.job_environment["ANSIBLE_SSH_EXECUTABLE"] == (
        "/runner/project/tests/integration/fixtures/agentless_switch/ssh"
    )
    expected_pythonpath = (
        "/runner/project/tests/integration/targets/agentless_net_contract/files/python"
    )
    if "PYTHONPATH" in os.environ:
        expected_pythonpath += os.pathsep + os.environ["PYTHONPATH"]
    assert fixture.job_environment["PYTHONPATH"] == expected_pythonpath
    assert fixture.job_environment["OSAC_AGENTLESS_NET_CONTRACT_TEST_MODE"] == "true"
    assert fixture.job_environment["OSAC_AGENTLESS_DHCP_LEASE_FILE"] == (
        "/runner/work/job-one/dhcp/dnsmasq.leases"
    )
    assert "PATH" not in fixture.job_environment

    store = fixture_module.StateStore(fixture.workspace / "network.sqlite3")
    network = store.get_virtual_network(
        fixture_module.CONTRACT_VIRTUAL_NETWORK_ID, "tenant-a"
    )
    subnet = store.get_subnet(fixture_module.CONTRACT_SUBNET_ID, "tenant-a")
    assert network["virtual_network_cidr"] == "10.20.0.0/16"
    assert subnet["ipv4_cidr"] == "10.20.1.0/28"
    assert subnet["phase"] == "ready"
    assert fixture.inventory["all"]["children"]["switches"]["hosts"]["leaf-1"][
        "ansible_network_os"
    ] == "cumulus"
    assert list(fixture.inventory["all"]["children"]["net_nodes"]["hosts"]) == [
        "localhost"
    ]
    assert (
        fixture.inventory["all"]["children"]["net_nodes"]["hosts"]["localhost"][
            "ansible_become"
        ]
        is False
    )
    assert fixture.job_inventory == {
        "all": {
            "hosts": {"localhost": {}},
            "vars": {
                "ansible_connection": "local",
                "ansible_become": False,
                "ansible_python_interpreter": "{{ ansible_playbook_python }}",
            },
        }
    }
    assert fixture.job_inventory != fixture.inventory

    state = json.loads((fixture.workspace / "switch.json").read_text())
    expected_ports = {"swp1": [30], "swp2": [30], "swp3": [200]}
    expected_ports.update({f"swp{number}": [30] for number in range(4, 12)})
    assert state == {"ports": expected_ports, "tombstones": []}


def test_contract_sitecustomize_patches_the_awx_module_call_site():
    python_directory = (
        Path(__file__).resolve().parents[1]
        / "integration"
        / "targets"
        / "agentless_net_contract"
        / "files"
        / "python"
    )
    collections_directory = (
        Path(__file__).resolve().parents[2]
        / "collections"
    )
    environment = {
        **os.environ,
        "OSAC_AGENTLESS_NET_CONTRACT_TEST_MODE": "true",
        "PYTHONPATH": os.pathsep.join(
            (str(python_directory), str(collections_directory))
        ),
    }
    environment.pop("OSAC_AGENTLESS_CAAS_DHCP_LEASE_SIMULATOR", None)
    check_call = """
from ansible_collections.osac.templates.plugins.module_utils import agentless_net_subnet
from ansible_collections.osac.templates.plugins.module_utils import agentless_net_state
from ansible_collections.osac.templates.plugins.modules import agentless_net_state as module
uid = "00000000-0000-4000-8000-000000000001"
assert agentless_net_subnet.preflight_dhcp_supervisor(uid) == "systemd"
assert agentless_net_state.preflight_dhcp_supervisor(uid) == "systemd"
assert module.preflight_dhcp_supervisor(uid) == "systemd"
assert agentless_net_state.agentless_net_nat_gateway.reconcile_nat_gateway({}, {}) is False
assert agentless_net_state.agentless_net_nat_gateway.delete_nat_gateway({}, {}) is False
"""

    subprocess.run(
        [sys.executable, "-c", check_call],
        env=environment,
        check=True,
        capture_output=True,
        text=True,
    )


def test_caas_sitecustomize_seeds_reserved_attachment_lease(tmp_path):
    fixture = prepare_fixture(tmp_path)
    python_directory = (
        Path(__file__).resolve().parents[1]
        / "integration"
        / "targets"
        / "agentless_net_contract"
        / "files"
        / "python"
    )
    collections_directory = Path(__file__).resolve().parents[2] / "collections"
    lease_file = fixture.workspace / "dhcp" / "dnsmasq.leases"
    environment = {
        **os.environ,
        **fixture.job_environment,
        "AGENTLESS_NET_STATE_FILE": str(fixture.workspace / "network.sqlite3"),
        "OSAC_AGENTLESS_CAAS_DHCP_LEASE_SIMULATOR": "true",
        "OSAC_AGENTLESS_DHCP_LEASE_FILE": str(lease_file),
        "PYTHONPATH": os.pathsep.join(
            (str(python_directory), str(collections_directory))
        ),
    }
    check_call = f"""
import os
from ansible_collections.osac.templates.plugins.module_utils import agentless_net_state

store = agentless_net_state.StateStore(os.environ["AGENTLESS_NET_STATE_FILE"])
attachment_args = (
    "00000000-0000-4000-8000-000000000010",
    "tenant-a",
    "{fixture_module.CONTRACT_VIRTUAL_NETWORK_ID}",
    "{fixture_module.CONTRACT_SUBNET_ID}",
    "bmi-01.example.test",
    "eth0",
    "02:00:00:00:00:10",
    [{{
        "switch_name": "leaf-1",
        "port_name": "swp4",
        "selected": True,
        "fabric": True,
    }}],
    "systemd",
)
attachment, _, _ = store.prepare_network_attachment(*attachment_args)
store.prepare_network_attachment(*attachment_args)
store.mark_network_attachment_ready(attachment["uid"], "tenant-a")
assert store.query_dhcp_lease(attachment["uid"], "tenant-a") == {{
    "ip_address": attachment["address"],
    "mac_address": attachment["mac_address"],
}}
"""

    subprocess.run(
        [sys.executable, "-c", check_call],
        env=environment,
        check=True,
        capture_output=True,
        text=True,
    )
    fixture_module.cleanup_agentless_net_awx_fixture(fixture)
    assert not fixture.workspace.exists()


def test_fake_ssh_mutates_only_the_selected_fixture_state(tmp_path):
    first = prepare_fixture(tmp_path, "job-one", "/runner/one")
    second = prepare_fixture(tmp_path, "job-two", "/runner/two")
    environment = {**os.environ, **first.job_environment}
    environment["OSAC_AGENTLESS_SWITCH_STATE_FILE"] = str(
        first.workspace / "switch.json"
    )
    environment["OSAC_AGENTLESS_SWITCH_FAIL_MARKER"] = str(
        first.workspace / "switch-failed-once"
    )
    fake_ssh = (
        Path(fixture_module.__file__).resolve().parents[1]
        / "fixtures"
        / "agentless_switch"
        / "ssh"
    )
    command = "flock /tmp/nvue.lock -c 'nv set interface swp9 bridge domain br_default access 100'"

    subprocess.run(
        [str(fake_ssh), "-c", command],
        env=environment,
        check=True,
        capture_output=True,
        text=True,
    )

    first_state = json.loads((first.workspace / "switch.json").read_text())
    second_state = json.loads((second.workspace / "switch.json").read_text())
    assert first_state["ports"]["swp9"] == [100]
    expected_ports = {"swp1": [30], "swp2": [30], "swp3": [200]}
    expected_ports.update({f"swp{number}": [30] for number in range(4, 12)})
    assert second_state["ports"] == expected_ports


def test_prepare_prepends_stub_path_to_existing_pythonpath(tmp_path, monkeypatch):
    monkeypatch.setenv("PYTHONPATH", "/existing/one:/existing/two")

    fixture = prepare_fixture(tmp_path)

    assert fixture.job_environment["PYTHONPATH"] == (
        "/runner/project/tests/integration/targets/agentless_net_contract/files/python"
        + os.pathsep
        + "/existing/one:/existing/two"
    )


def test_cleanup_removes_fixture_files_but_preserves_unowned_files(
    tmp_path
):
    fixture = prepare_fixture(tmp_path)
    sibling = prepare_fixture(tmp_path, "sibling", "/runner/sibling")
    (fixture.workspace / "switch-failed-once").write_text("failed once\n")
    unowned_file = fixture.workspace / "profile.log"
    unowned_file.write_text("keep\n")
    store = fixture_module.StateStore(fixture.workspace / "network.sqlite3")
    existing_resource_locks = set(
        fixture.workspace.glob("network.sqlite3.uid-lock-*.lock")
    )
    with store._resource_locked("runtime-resource"):
        resource_lock_files = set(
            fixture.workspace.glob("network.sqlite3.uid-lock-*.lock")
        )
    assert len(resource_lock_files - existing_resource_locks) == 1
    (fixture.workspace / "network.sqlite3.firewall.lock").write_text("lock\n")
    dhcp_directory = fixture.workspace / "dhcp"
    dhcp_directory.mkdir()
    (dhcp_directory / ".initialized").write_text("initialized\n")
    (dhcp_directory / "dnsmasq.leases").write_text("lease\n")
    workspace_sentinel = tmp_path / "caller-owned.txt"
    workspace_sentinel.write_text("keep\n")

    fixture_module.cleanup_agentless_net_awx_fixture(fixture)

    assert unowned_file.read_text() == "keep\n"
    assert workspace_sentinel.read_text() == "keep\n"
    assert not (fixture.workspace / "network.sqlite3").exists()
    assert not (fixture.workspace / "switch.json").exists()
    assert not (fixture.workspace / "switch-failed-once").exists()
    assert not dhcp_directory.exists()
    assert not (fixture.workspace / "network.sqlite3.firewall.lock").exists()
    assert all(not path.exists() for path in resource_lock_files)
    assert (sibling.workspace / "network.sqlite3").exists()
    assert (sibling.workspace / "switch.json").exists()
    assert (fixture.workspace / fixture_module.FIXTURE_MARKER).exists()

    unowned_file.unlink()
    fixture_module.cleanup_agentless_net_awx_fixture(fixture)
    assert not fixture.workspace.exists()


def test_cleanup_removes_empty_fixture_directory_and_is_idempotent(
    tmp_path
):
    fixture = prepare_fixture(tmp_path)

    fixture_module.cleanup_agentless_net_awx_fixture(fixture)
    fixture_module.cleanup_agentless_net_awx_fixture(fixture)

    assert not fixture.workspace.exists()
    assert tmp_path.is_dir()


def test_cleanup_refuses_to_remove_a_workspace_without_its_marker(tmp_path):
    unowned_workspace = tmp_path / "unowned"
    unowned_workspace.mkdir()
    sentinel = unowned_workspace / "keep.txt"
    sentinel.write_text("keep\n")
    fixture = fixture_module.AgentlessNetAWXFixture(
        workspace=unowned_workspace,
        job_environment={},
        inventory={},
        job_inventory={},
    )

    with pytest.raises(ValueError, match="ownership marker"):
        fixture_module.cleanup_agentless_net_awx_fixture(fixture)

    assert sentinel.read_text() == "keep\n"


@pytest.mark.parametrize(
    ("job_workspace", "fixture_name"),
    [("relative/path", "job-one"), ("/runner/work", "../outside")],
)
def test_prepare_rejects_paths_that_cannot_be_safely_mapped(
    tmp_path, job_workspace, fixture_name
):
    with pytest.raises(ValueError):
        fixture_module.prepare_agentless_net_awx_fixture(
            tmp_path,
            job_workspace=job_workspace,
            project_root_in_job="/runner/project",
            tenant="tenant-a",
            fixture_name=fixture_name,
        )

    assert list(tmp_path.iterdir()) == []
