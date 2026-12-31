import json
import shlex
import subprocess
import sys
from pathlib import Path

import pytest
import yaml
from jinja2 import Environment, StrictUndefined

MODULE_UTILS = (
    Path(__file__).resolve().parents[2]
    / "collections"
    / "ansible_collections"
    / "osac"
    / "templates"
    / "plugins"
    / "module_utils"
)
sys.path.insert(0, str(MODULE_UTILS))

import agentless_net_network  # noqa: E402


def completed(command, stdout="", returncode=0):
    return subprocess.CompletedProcess(command, returncode, stdout=stdout, stderr="")


def test_configure_uplink_sets_endpoints_and_default_route_on_expected_interface(monkeypatch):
    commands = []

    def run(command, check=True):
        commands.append(command)
        if "address" in command and "show" in command:
            interface = command[-1]
            address = "10.20.0.12" if interface == "vn-host" else "10.20.0.13"
            if interface == "vn-ns":
                address = "10.20.0.130"  # Similar text must not satisfy exact-address checks.
            return completed(
                command,
                json.dumps(
                    [
                        {
                            "ifname": interface,
                            "addr_info": [
                                {"family": "inet", "local": address, "prefixlen": 31}
                            ],
                        }
                    ]
                ),
            )
        if "-j" in command and "link" in command:
            return completed(
                command,
                json.dumps(
                    [{"ifname": command[-1], "flags": ["BROADCAST", "UP"], "ifalias": ""}]
                ),
            )
        if "route" in command and "show" in command:
            return completed(
                command,
                json.dumps([{"dst": "default", "gateway": "10.20.0.12", "dev": "other"}]),
            )
        return completed(command)

    monkeypatch.setattr(agentless_net_network, "run_command", run)
    changed = agentless_net_network.configure_uplink(
        "vn-test", "vn-ns", "vn-host", "10.20.0.13/31", "10.20.0.12/31", "10.20.0.12"
    )

    assert changed is True
    assert [
        "ip",
        "address",
        "replace",
        "10.20.0.12/31",
        "dev",
        "vn-host",
    ] in commands
    assert [
        "ip",
        "netns",
        "exec",
        "vn-test",
        "ip",
        "address",
        "replace",
        "10.20.0.13/31",
        "dev",
        "vn-ns",
    ] in commands
    assert [
        "ip",
        "netns",
        "exec",
        "vn-test",
        "ip",
        "route",
        "replace",
        "default",
        "via",
        "10.20.0.12",
        "dev",
        "vn-ns",
    ] in commands


def test_address_and_default_route_helpers_require_exact_parsed_fields(monkeypatch):
    def run(command, check=True):
        if "address" in command:
            return completed(
                command,
                json.dumps(
                    [
                        {
                            "ifname": "vn-host",
                            "addr_info": [
                                {"family": "inet", "local": "10.0.0.10", "prefixlen": 31}
                            ],
                        }
                    ]
                ),
            )
        return completed(
            command,
            json.dumps([{"dst": "default", "gateway": "10.0.0.0", "dev": "other"}]),
        )

    monkeypatch.setattr(agentless_net_network, "run_command", run)
    assert not agentless_net_network._address_present(None, "vn-host", "10.0.0.1/31")
    assert not agentless_net_network._default_route_present("vn", "10.0.0.0", "vn-host")


def test_link_status_uses_json_flags_and_rejects_malformed_state(monkeypatch):
    monkeypatch.setattr(
        agentless_net_network,
        "run_command",
        lambda command, check=True: completed(
            command,
            json.dumps([{"ifname": "vn-host", "flags": ["BROADCAST", "UP"]}]),
        ),
    )
    assert agentless_net_network._link_is_up(None, "vn-host") is True

    monkeypatch.setattr(
        agentless_net_network,
        "run_command",
        lambda command, check=True: completed(
            command,
            json.dumps([{"ifname": "vn-host", "flags": ["BROADCAST"]}]),
        ),
    )
    assert agentless_net_network._link_is_up(None, "vn-host") is False

    monkeypatch.setattr(
        agentless_net_network,
        "run_command",
        lambda command, check=True: completed(command, "not json"),
    )
    with pytest.raises(agentless_net_network.NetworkCommandError, match="parse link details JSON"):
        agentless_net_network.link_details(None, "vn-host")


def test_ensure_veth_pair_sets_uid_ownership_alias(monkeypatch):
    commands = []

    def run(command, check=True):
        commands.append(command)
        if command == ["ip", "netns", "exec", "vn-test", "true"]:
            return completed(command, returncode=1)
        if command[:4] == ["ip", "-o", "link", "show"]:
            return completed(command, returncode=1)
        if command[:5] == ["ip", "netns", "exec", "vn-test", "ip"]:
            return completed(command, returncode=1)
        return completed(command)

    monkeypatch.setattr(agentless_net_network, "run_command", run)
    assert agentless_net_network.ensure_veth_pair(
        "vn-test", "vn-ns", "vn-host", owner_alias="osac-vn:11111111-1111-4111-8111-111111111111"
    ) is True

    assert ["ip", "link", "add", "vn-host", "type", "veth", "peer", "name", "vn-ns"] in commands
    assert ["ip", "link", "set", "vn-ns", "netns", "vn-test"] in commands
    assert ["ip", "netns", "add", "vn-test"] in commands
    assert [
        "ip",
        "link",
        "set",
        "dev",
        "vn-host",
        "alias",
        "osac-vn:11111111-1111-4111-8111-111111111111",
    ] in commands


def test_ensure_veth_pair_rejects_foreign_host_interface(monkeypatch):
    def run(command, check=True):
        if command == ["ip", "netns", "exec", "vn-test", "true"]:
            return completed(command)
        if command[:4] == ["ip", "-o", "link", "show"]:
            return completed(command)
        if command[:5] == ["ip", "netns", "exec", "vn-test", "ip"]:
            return completed(command, returncode=1)
        if command[:4] == ["ip", "-j", "-d", "link"]:
            return completed(
                command,
                json.dumps(
                    [
                        {
                            "ifname": "vn-host",
                            "flags": ["UP"],
                            "ifalias": "osac-vn:another-uid",
                            "linkinfo": {"info_kind": "veth"},
                        }
                    ]
                ),
            )
        return completed(command)

    monkeypatch.setattr(agentless_net_network, "run_command", run)
    with pytest.raises(agentless_net_network.NetworkCommandError, match="alias does not match"):
        agentless_net_network.ensure_veth_pair(
            "vn-test", "vn-ns", "vn-host", owner_alias="osac-vn:expected-uid"
        )


def test_ensure_veth_pair_recreates_a_peer_that_vanishes_after_a_failed_delete(monkeypatch):
    commands = []
    stale_peer_present = True

    def run(command, check=True):
        nonlocal stale_peer_present
        commands.append(command)
        if command == ["ip", "netns", "exec", "vn-test", "true"]:
            return completed(command)
        if command == ["ip", "-o", "link", "show", "dev", "vn-host"]:
            return completed(command, returncode=0 if stale_peer_present else 1)
        if command == [
            "ip", "netns", "exec", "vn-test", "ip", "-o", "link", "show", "dev", "vn-ns",
        ]:
            return completed(command, returncode=1)
        if command == ["ip", "-j", "-d", "link", "show", "dev", "vn-host"]:
            return completed(
                command,
                json.dumps(
                    [
                        {
                            "ifname": "vn-host",
                            "flags": ["UP"],
                            "ifalias": "osac-vn:11111111-1111-4111-8111-111111111111",
                            "linkinfo": {"info_kind": "veth"},
                        }
                    ]
                ),
            )
        if command == ["ip", "link", "delete", "dev", "vn-host"]:
            # The delete reports a failure although the peer is already gone.
            stale_peer_present = False
            return completed(command, returncode=1)
        if command in (["ip", "-j", "link", "show"], [
            "ip", "netns", "exec", "vn-test", "ip", "-j", "link", "show",
        ]):
            assert not stale_peer_present
            return completed(command, "[]")
        return completed(command)

    monkeypatch.setattr(agentless_net_network, "run_command", run)
    assert agentless_net_network.ensure_veth_pair(
        "vn-test", "vn-ns", "vn-host", owner_alias="osac-vn:11111111-1111-4111-8111-111111111111"
    ) is True
    assert ["ip", "link", "add", "vn-host", "type", "veth", "peer", "name", "vn-ns"] in commands


def test_ensure_veth_pair_does_not_create_a_pair_when_absence_is_unconfirmed(monkeypatch):
    commands = []

    def run(command, check=True):
        commands.append(command)
        if command == ["ip", "netns", "exec", "vn-test", "true"]:
            return completed(command)
        if command == ["ip", "-o", "link", "show", "dev", "vn-host"]:
            return completed(command)
        if command == [
            "ip", "netns", "exec", "vn-test", "ip", "-o", "link", "show", "dev", "vn-ns",
        ]:
            return completed(command, returncode=1)
        if command == ["ip", "-j", "-d", "link", "show", "dev", "vn-host"]:
            return completed(
                command,
                json.dumps(
                    [
                        {
                            "ifname": "vn-host",
                            "flags": ["UP"],
                            "ifalias": "osac-vn:expected-uid",
                            "linkinfo": {"info_kind": "veth"},
                        }
                    ]
                ),
            )
        if command == ["ip", "link", "delete", "dev", "vn-host"]:
            return completed(command, returncode=1)
        if command == ["ip", "-j", "link", "show"]:
            return completed(command, '[{"ifname":"vn-host"}]')
        if command == [
            "ip", "netns", "exec", "vn-test", "ip", "-j", "link", "show",
        ]:
            return completed(command, "[]")
        return completed(command)

    monkeypatch.setattr(agentless_net_network, "run_command", run)
    with pytest.raises(agentless_net_network.NetworkCommandError, match="stale host uplink remains"):
        agentless_net_network.ensure_veth_pair(
            "vn-test", "vn-ns", "vn-host", owner_alias="osac-vn:expected-uid"
        )
    assert not any(command[:3] == ["ip", "link", "add"] for command in commands)


def test_ensure_veth_pair_does_not_create_a_pair_when_verification_fails(monkeypatch):
    commands = []

    def run(command, check=True):
        commands.append(command)
        if command == ["ip", "netns", "exec", "vn-test", "true"]:
            return completed(command)
        if command == ["ip", "-o", "link", "show", "dev", "vn-host"]:
            return completed(command)
        if command == [
            "ip", "netns", "exec", "vn-test", "ip", "-o", "link", "show", "dev", "vn-ns",
        ]:
            return completed(command, returncode=1)
        if command == ["ip", "-j", "-d", "link", "show", "dev", "vn-host"]:
            return completed(
                command,
                json.dumps(
                    [
                        {
                            "ifname": "vn-host",
                            "flags": ["UP"],
                            "ifalias": "osac-vn:expected-uid",
                            "linkinfo": {"info_kind": "veth"},
                        }
                    ]
                ),
            )
        if command == ["ip", "link", "delete", "dev", "vn-host"]:
            return completed(command, returncode=1)
        if command == ["ip", "-j", "link", "show"]:
            if check:
                raise agentless_net_network.NetworkCommandError("ip failed (exit status 1)")
            return completed(command, returncode=1)
        return completed(command)

    monkeypatch.setattr(agentless_net_network, "run_command", run)
    with pytest.raises(agentless_net_network.NetworkCommandError, match="ip failed"):
        agentless_net_network.ensure_veth_pair(
            "vn-test", "vn-ns", "vn-host", owner_alias="osac-vn:expected-uid"
        )
    assert not any(command[:3] == ["ip", "link", "add"] for command in commands)


def test_run_command_bounds_subprocess_and_reports_timeout(monkeypatch):
    def timeout(command, **kwargs):
        assert kwargs["timeout"] == agentless_net_network.COMMAND_TIMEOUT_SECONDS
        raise subprocess.TimeoutExpired(command, kwargs["timeout"])

    monkeypatch.setattr(agentless_net_network.subprocess, "run", timeout)
    with pytest.raises(agentless_net_network.NetworkCommandError, match="timed out after 30"):
        agentless_net_network.run_command(["ip", "netns", "list"])


@pytest.mark.parametrize(
    "namespace_present,host_present,link_delete_rc,remaining_namespace,remaining_link,changed",
    [
        (False, False, 0, "", '[{"ifname":"vn-host-other"}]', False),
        (False, True, 0, "", "[]", True),
        (True, True, 1, "vn-test-other (id: 1)\n", "[]", True),
        (True, True, 1, "", '[{"ifname":"vn-host"}]', None),
        (True, False, 0, "vn-test (id: 1)\n", "[]", None),
        (True, True, 1, "", "not JSON", None),
        (True, True, 1, "", "", None),
        (True, True, 1, "", '[{"index":1}]', None),
        (False, True, 1, "", "[]", False),
        (True, True, 1, "vn-test (id: 1)\n", '[{"ifname":"vn-host"}]', None),
    ],
)
def test_delete_uplink_verifies_cleanup(
    monkeypatch, namespace_present, host_present, link_delete_rc,
    remaining_namespace, remaining_link, changed,
):
    def run(command, check=True):
        match command:
            case ["ip", "netns", "exec", "vn-test", "true"]:
                rc, stdout = int(not namespace_present), ""
            case ["ip", "netns", "delete", "vn-test"]:
                assert namespace_present
                rc, stdout = 0, ""
            case ["ip", "-o", "link", "show", "dev", "vn-host"]:
                rc, stdout = int(not host_present), ""
            case ["ip", "link", "delete", "dev", "vn-host"]:
                assert host_present
                rc, stdout = link_delete_rc, ""
            case ["ip", "netns", "list"]:
                assert check
                rc, stdout = 0, remaining_namespace
            case ["ip", "-j", "link", "show"]:
                assert check
                rc, stdout = 0, remaining_link
            case _:
                pytest.fail(f"unexpected command: {command}")
        if check and rc:
            raise agentless_net_network.NetworkCommandError("test command failed")
        return completed(command, stdout, rc)

    monkeypatch.setattr(agentless_net_network, "run_command", run)
    if changed is None:
        with pytest.raises(agentless_net_network.NetworkCommandError):
            agentless_net_network.delete_uplink("vn-test", "vn-host")
    else:
        assert agentless_net_network.delete_uplink("vn-test", "vn-host") is changed


@pytest.mark.parametrize("failing_command", [["ip", "netns", "list"], ["ip", "-j", "link", "show"]])
def test_delete_uplink_propagates_failed_verification(monkeypatch, failing_command):
    def run(command, check=True):
        if command == failing_command:
            assert check
            raise agentless_net_network.NetworkCommandError("test listing failed")
        if command == ["ip", "netns", "list"]:
            return completed(command)
        return completed(command, returncode=1)

    monkeypatch.setattr(agentless_net_network, "run_command", run)
    with pytest.raises(agentless_net_network.NetworkCommandError, match="test listing failed"):
        agentless_net_network.delete_uplink("vn-test", "vn-host")


@pytest.mark.parametrize("failure", ["exit", "oserror"])
def test_command_failure_does_not_disclose_output_or_arguments(monkeypatch, failure):
    sensitive = "dummy-sensitive-marker 10.20.0.0/16 inventory-value"
    command = ["ip", "address", "replace", sensitive]

    def run(command, **kwargs):
        if failure == "oserror":
            raise OSError(sensitive)
        return subprocess.CompletedProcess(command, 2, stdout=sensitive, stderr=sensitive)

    monkeypatch.setattr(agentless_net_network.subprocess, "run", run)
    with pytest.raises(agentless_net_network.NetworkCommandError) as result:
        agentless_net_network.run_command(command)
    expected = "ip could not run" if failure == "oserror" else "ip failed (exit status 2)"
    assert str(result.value) == expected
    assert all(value not in str(result.value) for value in sensitive.split())


def test_ensure_iptables_rules_uses_one_snapshot_for_many_rules():
    existing = [
        ["-m", "comment", "--comment", f"existing-{index}", "-j", "ACCEPT"]
        for index in range(100)
    ]
    desired = [
        existing[50],
        ["-s", "10.0.1.0/24", "-j", "SNAT", "--to-source", "198.51.100.10"],
        ["-s", "10.0.2.0/24", "-j", "SNAT", "--to-source", "198.51.100.10"],
    ]
    commands = []

    def run(command, check=True):
        commands.append(command)
        action_index = next(
            (index for index, part in enumerate(command) if part in {"-S", "-A", "-C"}),
            None,
        )
        assert action_index is not None
        action = command[action_index]
        chain = command[action_index + 1]
        if action == "-S":
            output = "\n".join(f"-A {chain} {shlex.join(rule)}" for rule in existing)
            return completed(command, output)
        if action == "-A":
            existing.append(command[action_index + 2 :])
            return completed(command)
        raise AssertionError("bulk reconciliation must not run one -C check per rule")

    changed = agentless_net_network.ensure_iptables_rules(
        run, "nat", "POSTROUTING", desired, namespace="vn-test"
    )

    assert changed is True
    assert sum("-S" in command for command in commands) == 1
    assert sum("-A" in command for command in commands) == 2
    assert all(command[:5] == ["ip", "netns", "exec", "vn-test", "iptables"] for command in commands)


def test_ensure_iptables_rules_can_insert_missing_rules():
    existing = [["-j", "RETURN"]]
    desired = [["-s", "10.0.1.0/24", "-j", "SNAT", "--to-source", "198.51.100.10"]]
    commands = []

    def run(command, check=True):
        commands.append(command)
        action_index = next(
            (index for index, part in enumerate(command) if part in {"-S", "-I"}),
            None,
        )
        assert action_index is not None
        action = command[action_index]
        chain = command[action_index + 1]
        if action == "-S":
            output = "\n".join(f"-A {chain} {shlex.join(rule)}" for rule in existing)
            return completed(command, output)
        existing.insert(0, command[action_index + 3 :])
        return completed(command)

    changed = agentless_net_network.ensure_iptables_rules(
        run, "nat", "POSTROUTING", desired, namespace="vn-test", insert=True
    )

    assert changed is True
    assert existing == desired + [["-j", "RETURN"]]
    assert sum("-S" in command for command in commands) == 1
    assert sum("-I" in command for command in commands) == 1


def test_ensure_iptables_rule_uses_shared_namespace_command_and_verifies_insert():
    commands = []
    present = False

    def run(command, check=True):
        nonlocal present
        commands.append(command)
        action_index = command.index("-C") if "-C" in command else command.index("-I")
        if command[action_index] == "-C":
            return completed(command, returncode=0 if present else 1)
        present = True
        return completed(command)

    changed = agentless_net_network.ensure_iptables_rule(
        run,
        "filter",
        "OSAC-TEST",
        ["-j", "RETURN"],
        namespace="vn-test",
        insert=True,
    )

    assert changed is True
    assert commands[0][:5] == ["ip", "netns", "exec", "vn-test", "iptables"]
    insert_index = commands[1].index("-I")
    assert commands[1][insert_index : insert_index + 3] == ["-I", "OSAC-TEST", "1"]
    assert commands[2][commands[2].index("-C")] == "-C"


def test_validate_ipv4_address_keeps_unspecified_policy_and_error_type():
    class ProviderError(Exception):
        pass

    assert str(agentless_net_network.validate_ipv4_address("0.0.0.0", "NATGateway")) == "0.0.0.0"
    with pytest.raises(ProviderError, match="ExternalIP must be canonical IPv4"):
        agentless_net_network.validate_ipv4_address(
            "0.0.0.0",
            "ExternalIP",
            reject_unspecified=True,
            error_type=ProviderError,
        )


def test_parse_canonical_ipv4_network_rejects_invalid_and_wrong_family_inputs():
    prefix = agentless_net_network.parse_canonical_ipv4_network(
        "10.20.0.0/16", context="VirtualNetwork CIDR"
    )
    assert str(prefix) == "10.20.0.0/16"

    with pytest.raises(TypeError, match="VirtualNetwork CIDR must be a string"):
        agentless_net_network.parse_canonical_ipv4_network(None, context="VirtualNetwork CIDR")
    with pytest.raises(ValueError, match="AgentlessNet VirtualNetworks require IPv4 CIDRs"):
        agentless_net_network.parse_canonical_ipv4_network(
            "2001:db8::/64",
            context="VirtualNetwork CIDR",
            wrong_family_message="AgentlessNet VirtualNetworks require IPv4 CIDRs",
        )
    with pytest.raises(ValueError):
        agentless_net_network.parse_canonical_ipv4_network(
            "10.20.0.1/16", context="VirtualNetwork CIDR"
        )


@pytest.mark.parametrize("remote_secret", ["", "remote-kubeconfig"])
def test_network_worker_reuses_config_and_secret_environment(remote_secret):
    template_path = (MODULE_UTILS.parents[2] / "config_as_code" / "roles" / "aap"
                     / "templates" / "networking-operations-ig.j2")
    template = Environment(undefined=StrictUndefined).from_string(template_path.read_text())
    pod = yaml.safe_load(template.render(
        aap_ee_image="example.invalid/osac-ee:test",
        remote_cluster_kubeconfig_secret_name=remote_secret,
        remote_cluster_kubeconfig_secret_key="kubeconfig",
        netris_ca_config_map_name="",
        networking_hub_name="",
        netris_ca_path="",
        netris_controller_url="",
        netris_validate_certs=True,
        osac_sa_name="osac-sa",
    ))
    worker = pod["spec"]["containers"][0]
    assert pod["spec"]["serviceAccountName"] == "osac-sa"
    service_account_mount = next(
        mount
        for mount in worker["volumeMounts"]
        if mount["name"] == "kube-api-access"
    )
    assert service_account_mount["mountPath"] == "/var/run/secrets/kubernetes.io/serviceaccount"
    service_account_volume = next(
        volume for volume in pod["spec"]["volumes"] if volume["name"] == "kube-api-access"
    )
    projected_sources = service_account_volume["projected"]["sources"]
    assert any("serviceAccountToken" in source for source in projected_sources)
    assert any(
        source.get("configMap", {}).get("name") == "kube-root-ca.crt"
        for source in projected_sources
    )
    assert {"configMapRef": {"name": "network-fulfillment-ig", "optional": True}} in worker["envFrom"]
    assert {"secretRef": {"name": "network-fulfillment-ig"}} in worker["envFrom"]
    assert all(volume["name"] != "agentless-net-inventory" for volume in pod["spec"]["volumes"])
    assert all(mount["name"] != "agentless-net-inventory" for mount in worker["volumeMounts"])


def test_network_worker_uses_configured_service_account():
    template_path = (MODULE_UTILS.parents[2] / "config_as_code" / "roles" / "aap"
                     / "templates" / "networking-operations-ig.j2")
    template = Environment(undefined=StrictUndefined).from_string(template_path.read_text())
    pod = yaml.safe_load(template.render(
        aap_ee_image="example.invalid/osac-ee:test",
        remote_cluster_kubeconfig_secret_name="",
        remote_cluster_kubeconfig_secret_key="kubeconfig",
        netris_ca_config_map_name="",
        networking_hub_name="",
        netris_ca_path="",
        netris_controller_url="",
        netris_validate_certs=True,
        osac_sa_name="customer-aap-sa",
    ))

    assert pod["spec"]["serviceAccountName"] == "customer-aap-sa"


class ChainReadError(agentless_net_network.NetworkCommandError):
    """A caller-specific error type must not be replaced by the generic one."""


@pytest.mark.parametrize(
    "error_type", [agentless_net_network.NetworkCommandError, ChainReadError]
)
def test_ensure_shared_chain_stops_when_the_parent_read_fails(error_type):
    commands = []

    def run(command, check=True):
        commands.append(command)
        if command[-2:] == ["-S", "mgmt"]:
            return completed(command, returncode=1)
        if command[-2:] == ["-S", "FORWARD"]:
            return completed(command, returncode=1)
        return completed(command)

    with pytest.raises(error_type, match="could not read") as failure:
        agentless_net_network.ensure_shared_chain(
            run, "filter", "FORWARD", "mgmt", error_type=error_type
        )
    assert type(failure.value) is error_type
    assert not any("-I" in command for command in commands)


def test_ensure_shared_chain_repositions_without_a_second_parent_read():
    commands = []
    parent_reads = 0
    rules = ["-A FORWARD -j mgmt", "-A FORWARD -j ANCHOR"]

    def run(command, check=True, input_text=None):
        nonlocal parent_reads
        commands.append(command)
        if command[-2:] == ["-S", "mgmt"]:
            return completed(command)
        if command[-2:] == ["-S", "FORWARD"]:
            parent_reads += 1
            return completed(command, stdout="\n".join(rules) + "\n")
        if command[0] == "iptables-restore":
            assert command == ["iptables-restore", "--noflush", "-w"]
            applied = []
            for line in input_text.splitlines():
                if line == "COMMIT":
                    break
                if line.startswith("-D "):
                    applied.append(("del", f"-A {line[3:]}"))
                elif line.startswith("-I "):
                    parts = line.split()
                    applied.append(
                        ("ins", int(parts[2]) - 1, f"-A {parts[1]} {' '.join(parts[3:])}")
                    )
            for item in applied:
                if item[0] == "del":
                    rules.remove(item[1])
                else:
                    rules.insert(item[1], item[2])
            return completed(command)
        return completed(command)

    changed = agentless_net_network.ensure_shared_chain(
        run,
        "filter",
        "FORWARD",
        "mgmt",
        anchor_chains=["ANCHOR"],
    )

    assert changed is True
    assert parent_reads == 1
    assert rules == ["-A FORWARD -j ANCHOR", "-A FORWARD -j mgmt"]
    restore_commands = [command for command in commands if command[0] == "iptables-restore"]
    assert restore_commands == [["iptables-restore", "--noflush", "-w"]]
    assert not any(
        command[0] == "iptables" and ("-D" in command or "-I" in command)
        for command in commands
    )


def test_ensure_shared_chain_rejected_reposition_preserves_the_hook():
    rules = ["-A FORWARD -j mgmt", "-A FORWARD -j ANCHOR"]
    original = list(rules)
    commands = []

    def run(command, check=True, input_text=None):
        commands.append(command)
        if command[-2:] == ["-S", "mgmt"]:
            return completed(command)
        if command[-2:] == ["-S", "FORWARD"]:
            return completed(command, stdout="\n".join(rules) + "\n")
        if command[0] == "iptables-restore":
            raise agentless_net_network.NetworkCommandError(
                "iptables-restore failed (exit status 1)"
            )
        return completed(command)

    with pytest.raises(
        agentless_net_network.NetworkCommandError, match="iptables-restore"
    ):
        agentless_net_network.ensure_shared_chain(
            run,
            "filter",
            "FORWARD",
            "mgmt",
            anchor_chains=["ANCHOR"],
        )

    assert rules == original
    assert not any(
        command[0] == "iptables" and ("-D" in command or "-I" in command)
        for command in commands
    )


def test_remove_repeated_rule_fails_closed_on_an_unconfirmed_probe():
    commands = []
    check_rule = ["iptables", "-w", "-t", "filter", "-C", "FORWARD", "-j", "DROP"]
    delete_rule = ["iptables", "-w", "-t", "filter", "-D", "FORWARD", "-j", "DROP"]

    def run(command, check=True, input_text=None):
        commands.append(command)
        return completed(command, returncode=2)

    with pytest.raises(
        agentless_net_network.NetworkCommandError,
        match="could not confirm firewall rule absence",
    ):
        agentless_net_network.remove_repeated_rule(
            run,
            check_rule,
            delete_rule,
            error_message="too many duplicate isolation rules",
        )

    assert commands == [check_rule]
    assert delete_rule not in commands


def test_ensure_shared_chain_places_management_after_snat_then_external():
    commands = []

    def run(command, check=True):
        commands.append(command)
        if command[-2:] == ["-S", "mgmt"]:
            return completed(command)
        if command[-2:] == ["-S", "FORWARD"]:
            return completed(
                command,
                stdout=(
                    "-A FORWARD -j OSAC-EXTERNAL\n"
                    "-A FORWARD -j OSAC-SNAT-FORWARD\n"
                ),
            )
        return completed(command)

    changed = agentless_net_network.ensure_shared_chain(
        run,
        "filter",
        "FORWARD",
        "mgmt",
        anchor_chains=["OSAC-SNAT-FORWARD", "OSAC-EXTERNAL"],
    )

    assert changed is True
    assert [
        "iptables", "-w", "-t", "filter", "-I", "FORWARD", "3", "-j", "mgmt"
    ] in commands
