import json
import re
import sys
from pathlib import Path
from types import SimpleNamespace

import pytest

MODULE_UTILS = (
    Path(__file__).resolve().parents[2]
    / "collections"
    / "ansible_collections"
    / "osac"
    / "templates"
    / "plugins"
    / "module_utils"
)
sys.path.insert(0, str(MODULE_UTILS.parents[4]))

from ansible_collections.osac.templates.plugins.module_utils import agentless_net_external_ip as external_ip
from ansible_collections.osac.templates.plugins.module_utils import agentless_net_network as network


ATTACHMENT_UID = "66666666-6666-4666-8666-666666666666"
EXTERNAL_IP = "198.51.100.10"
TARGET_IP = "10.0.1.10"
NEXT_HOP = "10.0.0.1/31"


def attachment_state():
    return {
        "uid": ATTACHMENT_UID,
        "fulfillment_id": "77777777-7777-4777-8777-777777777777",
        "tenant_id": "tenant-a",
        "external_ip_uid": "88888888-8888-4888-8888-888888888888",
        "virtual_network_uid": "11111111-1111-4111-8111-111111111111",
        "subnet_uid": "22222222-2222-4222-8222-222222222222",
        "external_address": EXTERNAL_IP,
        "phase": "provisioning",
        "context": {
            "external_ip": {"address": EXTERNAL_IP},
            "destination": {"address": TARGET_IP},
        },
        "provider": {
            "namespace_name": "osacvn-test",
            "namespace_interface": "osacvn11111111",
            "host_interface": "osacvn11111111",
            "external_interface": "eth0",
            "next_hop": NEXT_HOP,
        },
    }


def test_forwarding_rules_are_address_and_interface_scoped():
    inbound, outbound = external_ip._forwarding_rules(attachment_state())

    assert inbound == [
        "-i", "eth0", "-o", "osacvn11111111", "-d", f"{EXTERNAL_IP}/32",
        "-m", "comment", "--comment", f"osac-eia:{ATTACHMENT_UID}:in", "-j", "ACCEPT",
    ]
    assert outbound == [
        "-i", "osacvn11111111", "-o", "eth0", "-s", f"{EXTERNAL_IP}/32",
        "-m", "conntrack", "--ctstate", "ESTABLISHED,RELATED", "-m", "comment",
        "--comment", f"osac-eia:{ATTACHMENT_UID}:out", "-j", "ACCEPT",
    ]


def test_attach_installs_whole_address_dnat_before_external_route(monkeypatch):
    events = []
    attachment = attachment_state()
    parent = {
        "uid": attachment["virtual_network_uid"],
        "namespace_name": attachment["provider"]["namespace_name"],
    }
    subnet = {"vlan_interface": "s0123456789ab", "virtual_network_uid": parent["uid"], "phase": "ready"}

    monkeypatch.setattr(external_ip, "_validate_parent", lambda *_args: None)
    monkeypatch.setattr(network, "namespace_exists", lambda _namespace: True)
    monkeypatch.setattr(network, "link_details", lambda *_args: {"flags": ["UP"]})

    def run(command, *, check=True):
        events.append(("command", command))
        if "PREROUTING" in command and "-A" in command:
            dnat_installed[0] = True
        if "PREROUTING" in command and "-C" in command:
            return SimpleNamespace(returncode=0 if dnat_installed[0] else 1, stdout="")
        return SimpleNamespace(returncode=0, stdout="1\n")

    dnat_installed = [False]
    monkeypatch.setattr(external_ip, "_run", run)
    monkeypatch.setattr(external_ip, "_ensure_external_forwarding_chain", lambda: events.append(("chain",)) or True)

    def ensure_rule(table, chain, rule, *, insert):
        events.append(("rule", table, chain, rule, insert))
        return True

    monkeypatch.setattr(external_ip, "_ensure_iptables_rule", ensure_rule)
    monkeypatch.setattr(external_ip, "ensure_external_route", lambda address, hop: events.append(("route", address, hop)) or True)
    monkeypatch.setattr(external_ip, "_route_uses_next_hop", lambda *_args: True)

    assert external_ip.reconcile_external_ip_attachment(parent, subnet, attachment) is True
    dnat = next(event[1] for event in events if event[0] == "command" and "PREROUTING" in event[1])
    assert "-d" in dnat and f"{EXTERNAL_IP}/32" in dnat
    assert "-p" not in dnat and "--dport" not in dnat
    assert dnat.index("-j") < dnat.index("DNAT")
    assert next(i for i, event in enumerate(events) if event[0] == "route") > max(
        i for i, event in enumerate(events) if event[0] == "rule"
    )


def test_detach_withdraws_route_before_removing_rules_and_conntrack(monkeypatch):
    events = []
    attachment = attachment_state()
    monkeypatch.setattr(external_ip, "withdraw_external_route", lambda address, hop: events.append(("route", address, hop)) or True)
    monkeypatch.setattr(
        external_ip,
        "_delete_iptables_rule",
        lambda table, chain, rule, *, namespace=None: events.append(
            ("rule", table, chain, rule, namespace)
        )
        or True,
    )
    monkeypatch.setattr(external_ip, "_delete_external_conntrack", lambda namespace, address: events.append(("conntrack", namespace, address)) or True)
    monkeypatch.setattr(external_ip, "_cleanup_empty_external_chain", lambda: events.append(("chain",)) or True)
    monkeypatch.setattr(network, "namespace_exists", lambda _namespace: True)

    assert external_ip.delete_external_ip_attachment(attachment) is True
    assert [event[0] for event in events] == ["route", "rule", "rule", "rule", "conntrack", "chain"]
    assert events[0] == ("route", EXTERNAL_IP, NEXT_HOP)
    assert events[1][1:3] == ("nat", "PREROUTING")
    assert events[1][4] == attachment["provider"]["namespace_name"]
    assert events[2][4] is None and events[3][4] is None


def test_detach_removes_dnat_from_saved_virtual_network_namespace(monkeypatch):
    attachment = attachment_state()
    namespace = attachment["provider"]["namespace_name"]
    nat_rule = [
        "-d", f"{EXTERNAL_IP}/32", "-m", "comment", "--comment",
        f"osac-eia:{ATTACHMENT_UID}:dnat", "-j", "DNAT", "--to-destination", TARGET_IP,
    ]
    present = {(namespace, "nat", "PREROUTING", tuple(nat_rule))}
    commands = []

    def run(command, *, check=True):
        commands.append(command)
        if command[:3] == ["ip", "netns", "exec"]:
            command_namespace = command[3]
            start = 4
        else:
            command_namespace = None
            start = 0
        assert command[start] == "iptables"
        table = command[start + 3]
        action = command[start + 4]
        chain = command[start + 5]
        key = (command_namespace, table, chain, tuple(command[start + 6 :]))
        if action == "-C":
            return SimpleNamespace(returncode=int(key not in present), stdout="")
        if action == "-D":
            present.remove(key)
            return SimpleNamespace(returncode=0, stdout="")
        raise AssertionError(f"unexpected iptables action: {command}")

    monkeypatch.setattr(external_ip, "_run", run)
    monkeypatch.setattr(external_ip, "withdraw_external_route", lambda *_args: False)
    monkeypatch.setattr(external_ip, "_delete_external_conntrack", lambda *_args: False)
    monkeypatch.setattr(external_ip, "_cleanup_empty_external_chain", lambda: False)
    monkeypatch.setattr(network, "namespace_exists", lambda _namespace: True)

    external_ip.delete_external_ip_attachment(attachment)

    assert not present
    assert commands[0][:8] == [
        "ip", "netns", "exec", namespace, "iptables", "-w", "-t", "nat"
    ]
    assert commands[1][8:10] == ["-D", "PREROUTING"]


def test_route_helper_rejects_a_different_saved_next_hop(monkeypatch):
    address = EXTERNAL_IP

    def run(command, *, check=True):
        if command[0:2] == ["vtysh", "-c"] and "show running-config | include" in command[2]:
            return SimpleNamespace(returncode=0, stdout=f"ip route {address}/32 10.0.0.3\n")
        raise AssertionError(f"unexpected command: {command}")

    monkeypatch.setattr(external_ip, "_run", run)
    with pytest.raises(external_ip.ExternalIPProviderError, match="different next hop"):
        external_ip.ensure_external_route(address, NEXT_HOP)


def test_route_withdrawal_refuses_a_different_saved_next_hop(monkeypatch):
    commands = []

    def run(command, *, check=True):
        commands.append(command)
        if command[0:2] == ["vtysh", "-c"] and "show running-config | include" in command[2]:
            return SimpleNamespace(returncode=0, stdout=f"ip route {EXTERNAL_IP}/32 10.0.0.3\n")
        raise AssertionError(f"unexpected command: {command}")

    monkeypatch.setattr(external_ip, "_run", run)

    with pytest.raises(external_ip.ExternalIPProviderError, match="changed next hop"):
        external_ip.withdraw_external_route(EXTERNAL_IP, NEXT_HOP)

    assert len(commands) == 1


def test_external_route_lookup_filters_by_exact_prefix(monkeypatch):
    commands = []

    def run(command, *, check=True):
        commands.append(command)
        return SimpleNamespace(
            returncode=0,
            stdout=f"ip route {EXTERNAL_IP}/32 10.0.0.3\n",
        )

    monkeypatch.setattr(external_ip, "_run", run)

    assert external_ip._route_lines(EXTERNAL_IP) == [
        ["ip", "route", f"{EXTERNAL_IP}/32", "10.0.0.3"]
    ]
    assert commands == [[
        "vtysh",
        "-c",
        f"show running-config | include ^ip route {re.escape(EXTERNAL_IP + '/32')}[[:space:]]",
    ]]


def test_conntrack_lookup_filters_by_source_and_destination(monkeypatch):
    commands = []

    def run(command, *, check=True):
        commands.append(command)
        return SimpleNamespace(
            returncode=0,
            stdout=f"tcp 6 10 ESTABLISHED src={EXTERNAL_IP} dst=203.0.113.5\n",
        )

    monkeypatch.setattr(external_ip, "_run", run)

    assert external_ip._conntrack_matches("osacvn-test", EXTERNAL_IP)
    assert [command[-2:] for command in commands] == [["-s", EXTERNAL_IP], ["-d", EXTERNAL_IP]]
    assert all(command[4:8] == ["conntrack", "-L", "-f", "ipv4"] for command in commands)


def test_shared_rule_deletion_helper_enforces_the_bound(monkeypatch):
    monkeypatch.setattr(network, "MAX_RULE_DELETIONS", 2)
    check_rule = ["iptables", "-C", "CHAIN", "-j", "DROP"]
    delete_rule = ["iptables", "-D", "CHAIN", "-j", "DROP"]
    commands = []

    def run(command, *, check=True):
        commands.append(command)
        return SimpleNamespace(returncode=0, stdout="")

    with pytest.raises(external_ip.ExternalIPProviderError, match="too many duplicate"):
        network.remove_repeated_rule(
            run,
            check_rule,
            delete_rule,
            error_message="too many duplicate rules",
            error_type=external_ip.ExternalIPProviderError,
        )

    assert commands.count(check_rule) == 3
    assert commands.count(delete_rule) == 2


def test_forwarding_chain_rejects_unowned_broad_accept(monkeypatch):
    monkeypatch.setattr(
        external_ip,
        "_chain_rules",
        lambda: [["-j", "ACCEPT"], ["-j", "RETURN"]],
    )
    with pytest.raises(external_ip.ExternalIPProviderError, match="owner comment"):
        external_ip.verify_external_forwarding_chain()


def test_forwarding_chain_accepts_kernel_reordered_selectors_and_conntrack_states(monkeypatch):
    attachment = attachment_state()
    inbound, outbound = external_ip._forwarding_rules(attachment)
    canonical_inbound = [*inbound[4:6], *inbound[:4], *inbound[6:]]
    canonical_outbound = [*outbound[4:6], *outbound[:4], *outbound[6:]]
    conntrack_state_index = canonical_outbound.index("--ctstate")
    canonical_outbound[conntrack_state_index + 1] = "RELATED,ESTABLISHED"
    monkeypatch.setattr(
        external_ip,
        "_chain_rules",
        lambda: [canonical_outbound, canonical_inbound, ["-j", "RETURN"]],
    )

    external_ip.verify_external_forwarding_chain()


MANAGEMENT_UID = "99999999-9999-4999-8999-999999999999"
MANAGEMENT_EXTERNAL_IP = "198.51.100.20"
MANAGEMENT_VIP = "192.0.2.20"


def management_attachment():
    return {
        "uid": MANAGEMENT_UID,
        "context": {
            "external_ip": {
                "id": "88888888-8888-4888-8888-888888888889",
                "address": MANAGEMENT_EXTERNAL_IP,
            },
            "destination": {
                "address": MANAGEMENT_VIP,
                "routing_domain": {"type": "provider_management"},
            },
        },
        "provider": {
            "host_name": "net-node-1.example.test",
            "host_interface": "eth1",
            "external_interface": "eth0",
            "tenant_interfaces": ["osacvn11111111h"],
        },
    }


def test_management_attach_writes_host_rules_then_publishes_the_route(monkeypatch):
    commands = []
    present = set()

    def rule_signature(command):
        for action in ("-C", "-A", "-I"):
            if action in command:
                index = command.index(action)
                chain = command[index + 1]
                rule = command[index + 2:]
                if action == "-I":
                    rule = rule[1:]
                return (tuple(command[:index]), chain, tuple(rule))
        return None

    def run(command, check=True):
        commands.append(command)
        if "-C" in command:
            return SimpleNamespace(
                returncode=0 if rule_signature(command) in present else 1,
                stdout="",
            )
        signature = rule_signature(command)
        if signature is not None:
            present.add(signature)
        return SimpleNamespace(returncode=0, stdout="")

    monkeypatch.setattr(external_ip, "_management_preflight", lambda record: None)
    monkeypatch.setattr(external_ip, "_management_route_configured", lambda address: False)
    monkeypatch.setattr(external_ip, "_management_route_installed", lambda address: True)
    monkeypatch.setattr(
        external_ip, "_verify_management_forward_chain", lambda record: None
    )
    monkeypatch.setattr(
        external_ip, "verify_management_forward_hook_order", lambda: None
    )
    monkeypatch.setattr(external_ip, "_ensure_management_forward_chain", lambda: True)
    monkeypatch.setattr(
        external_ip,
        "_ensure_management_route",
        lambda address: commands.append(("route", address)) or True,
    )
    monkeypatch.setattr(external_ip, "_run", run)

    assert external_ip.reconcile_management_external_ip_attachment(
        management_attachment()
    ) is True

    iptables_commands = [command for command in commands if isinstance(command, list)]
    assert iptables_commands
    assert all(
        command[:3] == ["iptables", "-w", "-t"] for command in iptables_commands
    )
    assert not any("netns" in command for command in iptables_commands)
    writes = [
        command
        for command in iptables_commands
        if "-A" in command or "-I" in command
    ]

    dnat = [
        "-d", f"{MANAGEMENT_EXTERNAL_IP}/32",
        "-m", "comment", "--comment", f"osac-eia:{MANAGEMENT_UID}:dnat",
        "-j", "DNAT", "--to-destination", MANAGEMENT_VIP,
    ]
    dnat_writes = [command for command in writes if command[3] == "nat"]
    assert all(
        command[4:6] == ["-A", "PREROUTING"] for command in dnat_writes
    )
    assert [command[6:] for command in dnat_writes] == [
        ["-i", "eth0", *dnat],
        ["-i", "osacvn11111111h", *dnat],
    ]

    forward_writes = [
        command[7:]
        for command in writes
        if command[4:7] == [
            "-I", external_ip.MANAGEMENT_FORWARD_CHAIN, "1"
        ]
    ]
    assert len(forward_writes) == 3
    inbound = next(rule for rule in forward_writes if rule[1] == "eth0")
    tenant_inbound = next(rule for rule in forward_writes if rule[1] == "osacvn11111111h")
    outbound = next(rule for rule in forward_writes if rule[0] == "-s")
    assert inbound[:4] == ["-i", "eth0", "-d", f"{MANAGEMENT_VIP}/32"]
    assert tenant_inbound[:4] == [
        "-i", "osacvn11111111h", "-d", f"{MANAGEMENT_VIP}/32"
    ]
    assert "--ctorigdst" in inbound
    assert f"{MANAGEMENT_EXTERNAL_IP}/32" in inbound
    assert "DNAT" in inbound
    assert outbound[:2] == ["-s", f"{MANAGEMENT_VIP}/32"]
    assert "--ctorigdst" in outbound
    assert "ESTABLISHED,RELATED" in outbound
    assert not any(
        rule[-2:] == ["-j", "SNAT"] or "--to-source" in rule
        for rule in forward_writes
    )
    assert not any(
        command[4] == "-A"
        and command[5] == external_ip.MANAGEMENT_FORWARD_CHAIN
        for command in writes
    )
    assert commands[-1] == ("route", MANAGEMENT_EXTERNAL_IP)


def test_management_attach_rejects_an_option_like_interface_before_any_command(
    monkeypatch,
):
    attachment = management_attachment()
    attachment["provider"]["host_interface"] = "-w"
    monkeypatch.setattr(
        external_ip, "_run", lambda *args, **kwargs: pytest.fail("no command may run")
    )

    with pytest.raises(
        external_ip.ExternalIPProviderError, match="host_interface is invalid"
    ):
        external_ip.reconcile_management_external_ip_attachment(attachment)


@pytest.mark.parametrize(
    ("key", "message"),
    [
        ("host_interface", "host_interface is invalid"),
        ("external_interface", "external_interface is invalid"),
    ],
)
def test_management_record_rejects_an_option_like_provider_interface(key, message):
    attachment = management_attachment()
    attachment["provider"][key] = "-o"

    with pytest.raises(external_ip.ExternalIPProviderError, match=message):
        external_ip._management_record(attachment)


def test_management_record_rejects_an_option_like_tenant_interface():
    attachment = management_attachment()
    attachment["provider"]["tenant_interfaces"] = ["-w"]

    with pytest.raises(
        external_ip.ExternalIPProviderError, match="tenant interface is invalid"
    ):
        external_ip._management_record(attachment)


def test_management_attach_retry_keeps_the_existing_route(monkeypatch):
    monkeypatch.setattr(external_ip, "_management_preflight", lambda record: None)
    monkeypatch.setattr(external_ip, "_management_route_configured", lambda address: True)
    monkeypatch.setattr(external_ip, "_management_route_installed", lambda address: True)
    monkeypatch.setattr(
        external_ip, "_verify_management_forward_chain", lambda record: None
    )
    monkeypatch.setattr(
        external_ip, "verify_management_forward_hook_order", lambda: None
    )
    monkeypatch.setattr(external_ip, "_ensure_management_forward_chain", lambda: False)
    monkeypatch.setattr(external_ip, "_ensure_iptables_rule", lambda *args, **kwargs: False)
    monkeypatch.setattr(
        external_ip,
        "_ensure_management_route",
        lambda address: pytest.fail("existing owned route must not be re-added"),
    )
    monkeypatch.setattr(
        external_ip,
        "_run",
        lambda command, check=True: SimpleNamespace(returncode=0, stdout=""),
    )

    assert external_ip.reconcile_management_external_ip_attachment(
        management_attachment()
    ) is False


def test_management_retirement_keeps_the_active_external_rules(monkeypatch):
    present = set()
    commands = []

    def rule_key(command):
        for action in ("-C", "-A", "-I", "-D"):
            if action in command:
                index = command.index(action)
                chain = command[index + 1]
                rule = command[index + 2:]
                if action == "-I":
                    rule = rule[1:]
                return (tuple(command[:index]), chain, tuple(rule))
        return None

    def run(command, check=True):
        commands.append(command)
        key = rule_key(command)
        if "-C" in command:
            return SimpleNamespace(
                returncode=0 if key in present else 1, stdout=""
            )
        if "-D" in command:
            present.discard(key)
            return SimpleNamespace(returncode=0, stdout="")
        if key is not None:
            present.add(key)
        return SimpleNamespace(returncode=0, stdout="")

    monkeypatch.setattr(external_ip, "_management_preflight", lambda record: None)
    monkeypatch.setattr(external_ip, "_management_route_configured", lambda address: True)
    monkeypatch.setattr(external_ip, "_management_route_installed", lambda address: True)
    monkeypatch.setattr(
        external_ip, "_verify_management_forward_chain", lambda record: None
    )
    monkeypatch.setattr(
        external_ip, "verify_management_forward_hook_order", lambda: None
    )
    monkeypatch.setattr(external_ip, "_ensure_management_forward_chain", lambda: False)
    monkeypatch.setattr(
        external_ip,
        "_ensure_management_route",
        lambda address: pytest.fail("an owned route must not be rewritten"),
    )
    monkeypatch.setattr(external_ip, "_run", run)

    # Seed the firewall with the pre-retirement state: the external path,
    # one live tenant uplink, one uplink whose VirtualNetwork was deleted,
    # and the shared reply rule.
    seed = management_attachment()
    seed["provider"]["tenant_interfaces"] = ["osacvn11111111h", "osacvn22222222h"]
    seed_record = external_ip._management_record(seed)
    for rule in external_ip._management_nat_rules(seed_record):
        present.add((("iptables", "-w", "-t", "nat"), "PREROUTING", tuple(rule)))
    for rule in external_ip._management_forward_rules(seed_record):
        present.add(
            (
                ("iptables", "-w", "-t", "filter"),
                external_ip.MANAGEMENT_FORWARD_CHAIN,
                tuple(rule),
            )
        )

    active = management_attachment()
    active["provider"]["tenant_interfaces"] = ["osacvn11111111h"]
    retired = ["osacvn22222222h"]

    assert external_ip.reconcile_management_external_ip_attachment(
        active, retired
    ) is True

    deletions = [command for command in commands if "-D" in command]
    assert [rule_key(command)[2][1] for command in deletions] == [
        "osacvn22222222h",
        "osacvn22222222h",
    ]
    assert not any(
        "-A" in command or "-I" in command for command in commands
    ), "the active rules must not be rewritten"
    # Exactly the active rule set survives: the retired uplink's rules are
    # gone while the external path, the live uplink, and the reply rule
    # were never touched.
    active_record = external_ip._management_record(active)
    surviving = {
        (("iptables", "-w", "-t", "nat"), "PREROUTING", tuple(rule))
        for rule in external_ip._management_nat_rules(active_record)
    } | {
        (
            ("iptables", "-w", "-t", "filter"),
            external_ip.MANAGEMENT_FORWARD_CHAIN,
            tuple(rule),
        )
        for rule in external_ip._management_forward_rules(active_record)
    }
    assert present == surviving

    # The converged retry is a read-only no-op.
    commands.clear()
    assert external_ip.reconcile_management_external_ip_attachment(
        active, retired
    ) is False
    assert not any(
        "-A" in command or "-I" in command or "-D" in command
        for command in commands
    )


def test_management_attach_refuses_a_foreign_route_before_writing(monkeypatch):
    events = []
    monkeypatch.setattr(external_ip, "_management_preflight", lambda record: None)
    monkeypatch.setattr(
        external_ip,
        "_run",
        lambda command, check=True: SimpleNamespace(
            returncode=0,
            stdout=f"ip route {MANAGEMENT_EXTERNAL_IP}/32 10.0.0.1\n",
        ),
    )
    monkeypatch.setattr(
        external_ip,
        "_ensure_iptables_rule",
        lambda *args, **kwargs: events.append(("rule", args)) or True,
    )

    with pytest.raises(external_ip.ExternalIPProviderError, match="not owned"):
        external_ip.reconcile_management_external_ip_attachment(management_attachment())
    assert events == []


def test_management_detach_withdraws_the_route_before_removing_rules(monkeypatch):
    events = []
    monkeypatch.setattr(
        external_ip,
        "_withdraw_management_route",
        lambda address: events.append(("route", address)) or True,
    )
    monkeypatch.setattr(
        external_ip,
        "_delete_iptables_rule",
        lambda table, chain, rule, **kwargs: events.append(
            ("rule", table, chain, rule)
        ) or True,
    )
    monkeypatch.setattr(
        external_ip,
        "_delete_external_conntrack",
        lambda namespace, address, **kwargs: events.append(
            ("conntrack", address)
        ) or True,
    )
    monkeypatch.setattr(
        external_ip,
        "_cleanup_management_chain",
        lambda: events.append(("chain",)) or True,
    )

    assert external_ip.delete_management_external_ip_attachment(
        management_attachment()
    ) is True

    assert [event[0] for event in events] == [
        "route", "rule", "rule", "rule", "rule", "rule", "conntrack", "chain",
    ]
    assert events[0] == ("route", MANAGEMENT_EXTERNAL_IP)
    assert events[-1] == ("chain",)


def test_management_detach_refuses_a_foreign_route_before_cleanup(monkeypatch):
    events = []
    monkeypatch.setattr(
        external_ip,
        "_run",
        lambda command, check=True: SimpleNamespace(
            returncode=0,
            stdout=f"ip route {MANAGEMENT_EXTERNAL_IP}/32 10.0.0.1\n",
        ),
    )
    monkeypatch.setattr(
        external_ip,
        "_delete_iptables_rule",
        lambda *args, **kwargs: events.append(("rule", args)) or True,
    )

    with pytest.raises(external_ip.ExternalIPProviderError, match="not owned"):
        external_ip.delete_management_external_ip_attachment(management_attachment())
    assert events == []


def test_management_detach_is_a_noop_when_owned_state_is_absent(monkeypatch):
    monkeypatch.setattr(external_ip, "_withdraw_management_route", lambda address: False)
    monkeypatch.setattr(external_ip, "_delete_iptables_rule", lambda *args, **kwargs: False)
    monkeypatch.setattr(
        external_ip, "_delete_external_conntrack",
        lambda namespace, address, **kwargs: False,
    )
    monkeypatch.setattr(
        external_ip, "_cleanup_management_chain", lambda: False
    )

    assert external_ip.delete_management_external_ip_attachment(
        management_attachment()
    ) is False


def test_management_forward_chain_rejects_a_broad_accept(monkeypatch):
    monkeypatch.setattr(
        external_ip,
        "_chain_rules_for",
        lambda chain: [["-j", "ACCEPT"], ["-j", "RETURN"]],
    )

    with pytest.raises(
        external_ip.ExternalIPProviderError, match="owner comment"
    ):
        external_ip._verify_management_forward_chain(
            external_ip._management_record(management_attachment())
        )


def test_management_preflight_rejects_a_local_management_vip(monkeypatch):
    record = external_ip._management_record(management_attachment())
    monkeypatch.setattr(
        external_ip.network,
        "link_details",
        lambda namespace, interface: {
            "flags": ["UP"],
            "ifalias": "osac-vn:11111111-1111-4111-8111-111111111111",
            "linkinfo": {"info_kind": "veth"},
        },
    )

    def run(command, check=True):
        if command[:2] == ["sysctl", "-n"]:
            return SimpleNamespace(returncode=0, stdout="1\n")
        if command[:4] == ["ip", "-j", "-4", "addr"]:
            return SimpleNamespace(
                returncode=0,
                stdout=json.dumps(
                    [{"addr_info": [{"family": "inet", "local": MANAGEMENT_VIP}]}]
                ),
            )
        raise AssertionError(command)

    monkeypatch.setattr(external_ip, "_run", run)

    with pytest.raises(
        external_ip.ExternalIPProviderError, match="must not be local"
    ):
        external_ip._management_preflight(record)


def test_resolve_management_egress_accepts_a_single_unicast_route(monkeypatch):
    def run(command, check=True):
        assert command == ["ip", "-j", "-4", "route", "get", "fibmatch", MANAGEMENT_VIP]
        return SimpleNamespace(
            returncode=0,
            stdout=json.dumps(
                [{"dst": "default", "dev": "eth1", "gateway": "192.0.2.1"}]
            ),
        )

    monkeypatch.setattr(external_ip, "_run", run)

    assert external_ip.resolve_management_egress(MANAGEMENT_VIP) == "eth1"


def test_resolve_management_egress_rejects_a_local_destination(monkeypatch):
    def run(command, check=True):
        return SimpleNamespace(
            returncode=0,
            stdout=json.dumps([{"local": MANAGEMENT_VIP, "dev": "lo"}]),
        )

    monkeypatch.setattr(external_ip, "_run", run)

    with pytest.raises(
        external_ip.ExternalIPProviderError, match="local to the net-node"
    ):
        external_ip.resolve_management_egress(MANAGEMENT_VIP)


def test_resolve_management_egress_rejects_nexthops_across_interfaces(monkeypatch):
    def run(command, check=True):
        return SimpleNamespace(
            returncode=0,
            stdout=json.dumps(
                [
                    {
                        "nexthops": [
                            {"dev": "eth1", "gateway": "192.0.2.1"},
                            {"dev": "eth2", "gateway": "192.0.2.2"},
                        ]
                    }
                ]
            ),
        )

    monkeypatch.setattr(external_ip, "_run", run)

    with pytest.raises(external_ip.ExternalIPProviderError, match="ambiguous"):
        external_ip.resolve_management_egress(MANAGEMENT_VIP)


def test_resolve_management_egress_accepts_nexthops_on_one_interface(monkeypatch):
    def run(command, check=True):
        return SimpleNamespace(
            returncode=0,
            stdout=json.dumps(
                [
                    {
                        "nexthops": [
                            {"dev": "eth1", "gateway": "192.0.2.1"},
                            {"dev": "eth1", "gateway": "192.0.2.2"},
                        ]
                    }
                ]
            ),
        )

    monkeypatch.setattr(external_ip, "_run", run)

    assert external_ip.resolve_management_egress(MANAGEMENT_VIP) == "eth1"


def test_resolve_management_egress_rejects_a_missing_egress_interface(monkeypatch):
    def run(command, check=True):
        return SimpleNamespace(returncode=0, stdout=json.dumps([{"dst": "default"}]))

    monkeypatch.setattr(external_ip, "_run", run)

    with pytest.raises(
        external_ip.ExternalIPProviderError, match="no egress interface"
    ):
        external_ip.resolve_management_egress(MANAGEMENT_VIP)


def test_resolve_management_egress_rejects_an_ambiguous_lookup(monkeypatch):
    def run(command, check=True):
        return SimpleNamespace(
            returncode=0,
            stdout=json.dumps([{"dev": "eth1"}, {"dev": "eth2"}]),
        )

    monkeypatch.setattr(external_ip, "_run", run)

    with pytest.raises(external_ip.ExternalIPProviderError, match="ambiguous"):
        external_ip.resolve_management_egress(MANAGEMENT_VIP)


def test_resolve_management_egress_reports_an_unreachable_destination(monkeypatch):
    def run(command, check=True):
        if check:
            raise external_ip.ExternalIPProviderError("ip failed (exit status 2)")
        return SimpleNamespace(returncode=2, stdout="")

    monkeypatch.setattr(external_ip, "_run", run)

    with pytest.raises(
        external_ip.ExternalIPProviderError, match="ip failed"
    ):
        external_ip.resolve_management_egress(MANAGEMENT_VIP)


def test_resolve_management_egress_rejects_a_tenant_uplink_egress(monkeypatch):
    def run(command, check=True):
        return SimpleNamespace(
            returncode=0,
            stdout=json.dumps(
                [{"dst": "10.20.0.0/16", "dev": "osacvn12345678h"}]
            ),
        )

    monkeypatch.setattr(external_ip, "_run", run)

    with pytest.raises(
        external_ip.ExternalIPProviderError,
        match="tenant VirtualNetwork uplink",
    ):
        external_ip.resolve_management_egress(MANAGEMENT_VIP)


def test_resolve_management_egress_resolves_a_nexthop_id(monkeypatch):
    def run(command, check=True):
        if command[:5] == ["ip", "-j", "-4", "route", "get"]:
            return SimpleNamespace(
                returncode=0,
                stdout=json.dumps([{"dst": "default", "nhid": 42}]),
            )
        assert command == ["ip", "-j", "nexthop", "get", "id", "42"]
        return SimpleNamespace(
            returncode=0,
            stdout=json.dumps([{"id": 42, "dev": "eth1"}]),
        )

    monkeypatch.setattr(external_ip, "_run", run)

    assert external_ip.resolve_management_egress(MANAGEMENT_VIP) == "eth1"


def test_resolve_management_egress_resolves_a_nexthop_group_on_one_interface(monkeypatch):
    nexthops = {
        7: [{"id": 7, "group": [{"id": 1, "weight": 1}, {"id": 2, "weight": 1}]}],
        1: [{"id": 1, "dev": "eth1"}],
        2: [{"id": 2, "dev": "eth1", "gateway": "192.0.2.2"}],
    }

    def run(command, check=True):
        if command[:5] == ["ip", "-j", "-4", "route", "get"]:
            return SimpleNamespace(
                returncode=0,
                stdout=json.dumps([{"dst": "default", "nhid": 7}]),
            )
        assert command[:5] == ["ip", "-j", "nexthop", "get", "id"]
        return SimpleNamespace(
            returncode=0,
            stdout=json.dumps(nexthops[int(command[-1])]),
        )

    monkeypatch.setattr(external_ip, "_run", run)

    assert external_ip.resolve_management_egress(MANAGEMENT_VIP) == "eth1"


def test_resolve_management_egress_rejects_a_nexthop_group_across_interfaces(monkeypatch):
    nexthops = {
        7: [{"id": 7, "group": [{"id": 1}, {"id": 2}]}],
        1: [{"id": 1, "dev": "eth1"}],
        2: [{"id": 2, "dev": "eth2"}],
    }

    def run(command, check=True):
        if command[:5] == ["ip", "-j", "-4", "route", "get"]:
            return SimpleNamespace(
                returncode=0,
                stdout=json.dumps([{"dst": "default", "nhid": 7}]),
            )
        return SimpleNamespace(
            returncode=0,
            stdout=json.dumps(nexthops[int(command[-1])]),
        )

    monkeypatch.setattr(external_ip, "_run", run)

    with pytest.raises(external_ip.ExternalIPProviderError, match="ambiguous"):
        external_ip.resolve_management_egress(MANAGEMENT_VIP)


def test_resolve_management_egress_rejects_a_blackhole_nexthop(monkeypatch):
    def run(command, check=True):
        if command[:5] == ["ip", "-j", "-4", "route", "get"]:
            return SimpleNamespace(
                returncode=0,
                stdout=json.dumps([{"dst": "default", "nhid": 9}]),
            )
        return SimpleNamespace(
            returncode=0,
            stdout=json.dumps([{"id": 9, "blackhole": None}]),
        )

    monkeypatch.setattr(external_ip, "_run", run)

    with pytest.raises(external_ip.ExternalIPProviderError, match="blackhole"):
        external_ip.resolve_management_egress(MANAGEMENT_VIP)


def test_resolve_management_egress_rejects_a_nexthop_without_a_device(monkeypatch):
    def run(command, check=True):
        if command[:5] == ["ip", "-j", "-4", "route", "get"]:
            return SimpleNamespace(
                returncode=0,
                stdout=json.dumps([{"dst": "default", "nhid": 5}]),
            )
        return SimpleNamespace(
            returncode=0,
            stdout=json.dumps([{"id": 5}]),
        )

    monkeypatch.setattr(external_ip, "_run", run)

    with pytest.raises(
        external_ip.ExternalIPProviderError, match="no egress interface"
    ):
        external_ip.resolve_management_egress(MANAGEMENT_VIP)


def test_record_free_management_chain_verifier_fails_a_failed_chain_read(monkeypatch):
    def run(command, check=True):
        assert "-S" in command
        assert command[-1] == external_ip.MANAGEMENT_FORWARD_CHAIN
        return SimpleNamespace(returncode=1, stdout="", stderr="no chain")

    monkeypatch.setattr(external_ip, "_run", run)

    with pytest.raises(
        external_ip.ExternalIPProviderError,
        match="could not read iptables chain",
    ):
        external_ip.verify_management_forward_chain()


def test_management_record_rejects_a_tenant_uplink_egress():
    attachment = management_attachment()
    attachment["provider"]["host_interface"] = "osacvn12345678h"

    with pytest.raises(
        external_ip.ExternalIPProviderError,
        match="tenant VirtualNetwork uplink",
    ):
        external_ip._management_record(attachment)

    attachment = management_attachment()
    attachment["provider"]["external_interface"] = "osacvn12345678h"
    with pytest.raises(
        external_ip.ExternalIPProviderError,
        match="tenant VirtualNetwork uplink",
    ):
        external_ip._management_record(attachment)


def test_record_free_management_chain_verifier_rejects_a_broad_rule():
    record = external_ip._management_record(management_attachment())
    rules = external_ip._management_forward_rules(record)
    broad = list(rules[0])
    origin_index = broad.index("--ctorigdst")
    del broad[origin_index : origin_index + 2]
    rules[0] = broad

    with pytest.raises(
        external_ip.ExternalIPProviderError, match="no original destination"
    ):
        external_ip.verify_management_forward_chain([*rules, ["-j", "RETURN"]])


def test_record_free_management_chain_verifier_accepts_canonical_rules():
    record = external_ip._management_record(management_attachment())
    rules = external_ip._management_forward_rules(record)
    # A foreign attachment's canonical rules pass without knowing its record.
    rules[0][rules[0].index("--comment") + 1] = (
        "osac-eia:99999999-9999-4999-8999-999999999999:in"
    )

    external_ip.verify_management_forward_chain([*rules, ["-j", "RETURN"]])


def test_record_free_management_chain_verifier_tolerates_an_empty_chain():
    external_ip.verify_management_forward_chain([])


def test_management_chain_is_validated_before_the_hook_is_promoted(monkeypatch):
    commands = []

    def run(command, check=True, input_text=None):
        commands.append(command)
        if command[-2:] == ["-S", external_ip.MANAGEMENT_FORWARD_CHAIN]:
            return SimpleNamespace(
                returncode=0,
                stdout=(
                    "-A OSAC-MGMT-EXTERNAL -i eth0 -j ACCEPT\n"
                    "-A OSAC-MGMT-EXTERNAL -j RETURN\n"
                ),
            )
        return SimpleNamespace(returncode=0, stdout="")

    monkeypatch.setattr(external_ip, "_run", run)

    with pytest.raises(
        external_ip.ExternalIPProviderError, match="no owner comment"
    ):
        external_ip._ensure_management_forward_chain()

    assert not any(command[0] == "iptables-restore" for command in commands)
    assert not any(
        command[0] == "iptables" and ("-I" in command or "-N" in command)
        for command in commands
    )


def test_management_chain_probe_failure_is_not_an_empty_chain(monkeypatch):
    commands = []

    def run(command, check=True, input_text=None):
        commands.append(command)
        return SimpleNamespace(returncode=3, stdout="", stderr="resource problem")

    monkeypatch.setattr(external_ip, "_run", run)

    with pytest.raises(
        external_ip.ExternalIPProviderError, match="could not read"
    ):
        external_ip._ensure_management_forward_chain()

    assert not any(command[0] == "iptables-restore" for command in commands)
    assert not any(
        command[0] == "iptables" and ("-I" in command or "-N" in command)
        for command in commands
    )


def test_management_chain_create_failure_requires_a_validated_existing_chain(
    monkeypatch,
):
    commands = []

    def run(command, check=True, input_text=None):
        commands.append(command)
        if command[-2:] == ["-S", external_ip.MANAGEMENT_FORWARD_CHAIN]:
            if len(commands) == 1:
                return SimpleNamespace(returncode=1, stdout="", stderr="no chain")
            return SimpleNamespace(
                returncode=0,
                stdout=(
                    "-A OSAC-MGMT-EXTERNAL -i eth0 -j ACCEPT\n"
                    "-A OSAC-MGMT-EXTERNAL -j RETURN\n"
                ),
            )
        if command[-2:] == ["-N", external_ip.MANAGEMENT_FORWARD_CHAIN]:
            return SimpleNamespace(returncode=1, stdout="", stderr="chain exists")
        return SimpleNamespace(returncode=0, stdout="")

    monkeypatch.setattr(external_ip, "_run", run)

    with pytest.raises(
        external_ip.ExternalIPProviderError, match="no owner comment"
    ):
        external_ip._ensure_management_forward_chain()

    assert not any(command[0] == "iptables-restore" for command in commands)
    assert not any(
        command[0] == "iptables" and "-I" in command for command in commands
    )


def test_management_chain_creation_installs_the_hook(monkeypatch):
    chain_exists = False
    commands = []

    def run(command, check=True, input_text=None):
        nonlocal chain_exists
        commands.append(command)
        if command[-2:] == ["-S", external_ip.MANAGEMENT_FORWARD_CHAIN]:
            if not chain_exists:
                return SimpleNamespace(returncode=1, stdout="", stderr="no chain")
            return SimpleNamespace(
                returncode=0,
                stdout="-A OSAC-MGMT-EXTERNAL -j RETURN\n",
            )
        if command[-2:] == ["-N", external_ip.MANAGEMENT_FORWARD_CHAIN]:
            chain_exists = True
            return SimpleNamespace(returncode=0, stdout="")
        return SimpleNamespace(returncode=0, stdout="-P FORWARD ACCEPT\n")

    monkeypatch.setattr(external_ip, "_run", run)

    assert external_ip._ensure_management_forward_chain() is True
    assert [
        "iptables", "-w", "-t", "filter", "-I", "FORWARD", "1",
        "-j", external_ip.MANAGEMENT_FORWARD_CHAIN,
    ] in commands


def test_management_record_rejects_a_tenant_interface_wildcard():
    attachment = management_attachment()
    attachment["provider"]["tenant_interfaces"] = ["osacvn+"]

    with pytest.raises(
        external_ip.ExternalIPProviderError, match="tenant interface is invalid"
    ):
        external_ip._management_record(attachment)


def test_management_verifier_accepts_its_own_builder_output():
    for tenant_interfaces in ([], ["osacvn11111111h"], ["osacvn11111111h", "osacvn22222222h"]):
        attachment = management_attachment()
        attachment["provider"]["tenant_interfaces"] = tenant_interfaces
        record = external_ip._management_record(attachment)
        rules = [
            *external_ip._management_forward_rules(record),
            ["-j", "RETURN"],
        ]
        external_ip._verify_management_forward_chain(record, rules)


def test_management_verifier_rejects_a_sibling_wildcard(monkeypatch):
    record = external_ip._management_record(management_attachment())
    other = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
    rules = [
        [
            "-i", "osacvn+", "-d", f"{MANAGEMENT_VIP}/32",
            "-m", "conntrack", "--ctstate", "DNAT",
            "--ctorigdst", f"{MANAGEMENT_EXTERNAL_IP}/32",
            "-m", "comment", "--comment", f"osac-eia:{other}:in",
            "-j", "ACCEPT",
        ],
        ["-j", "RETURN"],
    ]

    with pytest.raises(
        external_ip.ExternalIPProviderError, match="tenant interface is invalid"
    ):
        external_ip._verify_management_forward_chain(record, rules)


def test_tenant_cleanup_still_validates_remaining_rules(monkeypatch):
    attachment = attachment_state()
    rules = [*external_ip._forwarding_rules(attachment), ["-j", "RETURN"]]
    commands = []
    monkeypatch.setattr(
        external_ip.network,
        "iptables_chain_rules",
        lambda *args, **kwargs: rules,
    )
    monkeypatch.setattr(
        external_ip,
        "_run",
        lambda command, check=True: commands.append(command) or SimpleNamespace(
            returncode=0, stdout=""
        ),
    )

    assert external_ip._cleanup_empty_external_chain() is False
    assert not any("-F" in command or "-X" in command for command in commands)


def test_tenant_cleanup_rejects_an_unowned_remaining_rule(monkeypatch):
    monkeypatch.setattr(
        external_ip.network,
        "iptables_chain_rules",
        lambda *args, **kwargs: [["-j", "ACCEPT"], ["-j", "RETURN"]],
    )

    with pytest.raises(
        external_ip.ExternalIPProviderError, match="owner comment"
    ):
        external_ip._cleanup_empty_external_chain()


def test_management_preflight_rejects_a_bridge_tenant_interface(monkeypatch):
    record = external_ip._management_record(management_attachment())

    def link_details(namespace, interface):
        if interface == "osacvn11111111h":
            return {
                "flags": ["UP"],
                "ifalias": "osac-vn:11111111-1111-4111-8111-111111111111",
                "linkinfo": {"info_kind": "bridge"},
            }
        return {
            "flags": ["UP"],
            "ifalias": "",
            "linkinfo": {"info_kind": "veth"},
        }

    monkeypatch.setattr(external_ip.network, "link_details", link_details)
    monkeypatch.setattr(
        external_ip,
        "_run",
        lambda command, check=True: SimpleNamespace(returncode=0, stdout="1\n"),
    )

    with pytest.raises(
        external_ip.ExternalIPProviderError, match="owned VirtualNetwork link"
    ):
        external_ip._management_preflight(record)


def test_management_verifier_accepts_iptables_bare_host_readback():
    record = external_ip._management_record(management_attachment())
    rules = external_ip._management_forward_rules(record)
    rewritten = []
    for rule in rules:
        copy = list(rule)
        index = copy.index("--ctorigdst") + 1
        copy[index] = copy[index][:-3]
        rewritten.append(copy)
    external_ip._verify_management_forward_chain(
        record, [*rewritten, ["-j", "RETURN"]]
    )


def test_management_verifier_rejects_a_broader_original_destination():
    record = external_ip._management_record(management_attachment())
    rules = external_ip._management_forward_rules(record)
    copy = list(rules[0])
    copy[copy.index("--ctorigdst") + 1] = "198.51.100.0/24"

    with pytest.raises(
        external_ip.ExternalIPProviderError, match="original destination"
    ):
        external_ip._verify_management_forward_chain(
            record, [copy, ["-j", "RETURN"]]
        )


def test_management_route_probe_distinguishes_absent_and_failed_queries(
    monkeypatch,
):
    prefix = f"{MANAGEMENT_EXTERNAL_IP}/32"
    states = [
        SimpleNamespace(
            returncode=0,
            stdout=f"Routing entry for {prefix}\n  unreachable (blackhole)\n",
        ),
        SimpleNamespace(returncode=2, stdout="% Network not in FIB\n"),
    ]
    for state, expected in zip(states, (True, False)):
        monkeypatch.setattr(
            external_ip, "_run", lambda command, check=True, state=state: state
        )
        assert external_ip._management_route_installed(
            MANAGEMENT_EXTERNAL_IP
        ) is expected

    monkeypatch.setattr(
        external_ip,
        "_run",
        lambda command, check=True: SimpleNamespace(
            returncode=2, stdout="vtysh failed\n"
        ),
    )
    with pytest.raises(external_ip.ExternalIPProviderError, match="could not verify"):
        external_ip._management_route_installed(MANAGEMENT_EXTERNAL_IP)


def test_management_attach_retry_requires_the_installed_route(monkeypatch):
    monkeypatch.setattr(external_ip, "_management_preflight", lambda record: None)
    monkeypatch.setattr(external_ip, "_management_route_configured", lambda address: True)
    monkeypatch.setattr(external_ip, "_management_route_installed", lambda address: False)
    monkeypatch.setattr(external_ip, "_verify_management_forward_chain", lambda record: None)
    monkeypatch.setattr(
        external_ip, "verify_management_forward_hook_order", lambda: None
    )
    monkeypatch.setattr(external_ip, "_ensure_management_forward_chain", lambda: False)
    monkeypatch.setattr(external_ip, "_ensure_iptables_rule", lambda *args, **kwargs: False)
    monkeypatch.setattr(
        external_ip,
        "_ensure_management_route",
        lambda address: pytest.fail("route must not be rewritten"),
    )

    with pytest.raises(
        external_ip.ExternalIPProviderError, match="did not converge"
    ):
        external_ip.reconcile_management_external_ip_attachment(
            management_attachment()
        )


def _reconcile_with_parent_rules(monkeypatch, parent_rules, published):
    monkeypatch.setattr(external_ip, "_management_preflight", lambda record: None)
    monkeypatch.setattr(external_ip, "_management_route_configured", lambda address: False)
    monkeypatch.setattr(external_ip, "_ensure_management_forward_chain", lambda: False)
    monkeypatch.setattr(
        external_ip, "_verify_management_forward_chain", lambda record: None
    )
    monkeypatch.setattr(external_ip, "_ensure_iptables_rule", lambda *args, **kwargs: False)
    monkeypatch.setattr(
        external_ip,
        "_ensure_management_route",
        lambda address: published.append(address) or True,
    )
    monkeypatch.setattr(
        external_ip,
        "_run",
        lambda command, check=True, input_text=None: SimpleNamespace(
            returncode=0,
            stdout="".join(f"{rule}\n" for rule in parent_rules),
        ),
    )


def test_management_attach_does_not_publish_below_host_isolation(monkeypatch):
    pattern = f"{network.AGENTLESS_NET_HOST_INTERFACE_PREFIX}+"
    published = []
    _reconcile_with_parent_rules(
        monkeypatch,
        [
            f"-A FORWARD -i {pattern} -j DROP",
            f"-A FORWARD -o {pattern} -j DROP",
            f"-A FORWARD -j {external_ip.NAT_GATEWAY_FORWARD_CHAIN}",
            f"-A FORWARD -j {external_ip.MANAGEMENT_FORWARD_CHAIN}",
        ],
        published,
    )

    with pytest.raises(
        external_ip.ExternalIPProviderError, match="below host isolation"
    ):
        external_ip.reconcile_management_external_ip_attachment(
            management_attachment()
        )
    assert published == []


@pytest.mark.parametrize("with_drops", [True, False])
def test_management_attach_publishes_a_reachable_management_hook(
    monkeypatch, with_drops
):
    pattern = f"{network.AGENTLESS_NET_HOST_INTERFACE_PREFIX}+"
    published = []
    parent_rules = [
        f"-A FORWARD -j {external_ip.EXTERNAL_FORWARD_CHAIN}",
        f"-A FORWARD -j {external_ip.NAT_GATEWAY_FORWARD_CHAIN}",
        f"-A FORWARD -j {external_ip.MANAGEMENT_FORWARD_CHAIN}",
    ]
    if with_drops:
        parent_rules += [
            f"-A FORWARD -i {pattern} -j DROP",
            f"-A FORWARD -o {pattern} -j DROP",
        ]
    _reconcile_with_parent_rules(monkeypatch, parent_rules, published)

    assert external_ip.reconcile_management_external_ip_attachment(
        management_attachment()
    ) is True
    assert published == [MANAGEMENT_EXTERNAL_IP]


def test_management_detach_stops_before_cleanup_when_the_route_remains(
    monkeypatch,
):
    events = []
    monkeypatch.setattr(external_ip, "_route_lines", lambda address: [])
    monkeypatch.setattr(external_ip, "_management_route_installed", lambda address: True)
    monkeypatch.setattr(
        external_ip,
        "_delete_iptables_rule",
        lambda *args, **kwargs: events.append("rule") or True,
    )

    with pytest.raises(
        external_ip.ExternalIPProviderError, match="route remains"
    ):
        external_ip.delete_management_external_ip_attachment(management_attachment())
    assert events == []


class FakeFrr:
    """Stateful vtysh stand-in that renders route ownership from config."""

    def __init__(self, address, configured=()):
        self.prefix = f"{address}/32"
        self.configured = list(configured)
        self.commands = []

    def __call__(self, command, *, check=True):
        self.commands.append(command)
        if command[2].startswith("show running-config | include"):
            return SimpleNamespace(returncode=0, stdout="".join(self.configured))
        if command[2] == f"show ip fib {self.prefix}":
            if any(self.prefix in line for line in self.configured):
                return SimpleNamespace(
                    returncode=0,
                    stdout=(
                        f"Routing entry for {self.prefix}\n"
                        "  unreachable (blackhole)\n"
                    ),
                )
            return SimpleNamespace(returncode=2, stdout="% Network not in FIB\n")
        if command[2] == "configure terminal":
            assert command[3:] == [
                "-c", f"no ip route {self.prefix} Null0", "-c", "end"
            ]
            self.configured = [
                line for line in self.configured if self.prefix not in line
            ]
            return SimpleNamespace(returncode=0, stdout="")
        raise AssertionError(f"unexpected command: {command}")


OWNED_ROUTE_LINE = (
    f"ip route {MANAGEMENT_EXTERNAL_IP}/32 Null0 tag "
    f"{external_ip.MANAGEMENT_ROUTE_TAG}\n"
)


def test_management_route_ownership_accepts_the_owned_tag(monkeypatch):
    monkeypatch.setattr(
        external_ip,
        "_run",
        FakeFrr(MANAGEMENT_EXTERNAL_IP, [OWNED_ROUTE_LINE]),
    )

    assert external_ip._management_route_configured(MANAGEMENT_EXTERNAL_IP) is True


@pytest.mark.parametrize(
    "configured",
    [
        [f"ip route {MANAGEMENT_EXTERNAL_IP}/32 10.0.0.1\n"],
        [f"ip route {MANAGEMENT_EXTERNAL_IP}/32 Null0\n"],
        [f"ip route {MANAGEMENT_EXTERNAL_IP}/32 Null0 tag\n"],
        [f"ip route {MANAGEMENT_EXTERNAL_IP}/32 Null0 tag 4243\n"],
        [OWNED_ROUTE_LINE, f"ip route {MANAGEMENT_EXTERNAL_IP}/32 10.0.0.1\n"],
    ],
)
def test_management_route_ownership_rejects_foreign_or_malformed_lines(
    monkeypatch, configured
):
    fake = FakeFrr(MANAGEMENT_EXTERNAL_IP, configured)
    monkeypatch.setattr(external_ip, "_run", fake)

    with pytest.raises(external_ip.ExternalIPProviderError, match="not owned"):
        external_ip._management_route_configured(MANAGEMENT_EXTERNAL_IP)
    assert len(fake.commands) == 1


def test_management_route_withdrawal_removes_only_the_owned_route(monkeypatch):
    fake = FakeFrr(MANAGEMENT_EXTERNAL_IP, [OWNED_ROUTE_LINE])
    monkeypatch.setattr(external_ip, "_run", fake)

    assert external_ip._withdraw_management_route(MANAGEMENT_EXTERNAL_IP) is True

    assert fake.commands[0][2].startswith("show running-config | include")
    assert fake.commands[1] == [
        "vtysh", "-c", "configure terminal",
        "-c", f"no ip route {MANAGEMENT_EXTERNAL_IP}/32 Null0",
        "-c", "end",
    ]
    assert fake.commands[2][2].startswith("show running-config | include")
    assert fake.commands[3] == [
        "vtysh", "-c", f"show ip fib {MANAGEMENT_EXTERNAL_IP}/32"
    ]
    assert fake.configured == []


def test_management_route_withdrawal_is_a_noop_when_absent(monkeypatch):
    fake = FakeFrr(MANAGEMENT_EXTERNAL_IP)
    monkeypatch.setattr(external_ip, "_run", fake)

    assert external_ip._withdraw_management_route(MANAGEMENT_EXTERNAL_IP) is False
    assert not any(command[2] == "configure terminal" for command in fake.commands)


@pytest.mark.parametrize(
    "configured",
    [
        [f"ip route {MANAGEMENT_EXTERNAL_IP}/32 10.0.0.1\n"],
        [f"ip route {MANAGEMENT_EXTERNAL_IP}/32 Null0 tag\n"],
    ],
)
def test_management_route_withdrawal_refuses_unowned_state(monkeypatch, configured):
    fake = FakeFrr(MANAGEMENT_EXTERNAL_IP, configured)
    monkeypatch.setattr(external_ip, "_run", fake)

    with pytest.raises(external_ip.ExternalIPProviderError, match="not owned"):
        external_ip._withdraw_management_route(MANAGEMENT_EXTERNAL_IP)
    assert len(fake.commands) == 1
