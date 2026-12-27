import contextlib
import fcntl
import importlib
import ipaddress
import json
import os
import sqlite3
import subprocess
import sys
import threading
import time
import uuid
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import Mock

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
sys.path.insert(0, str(MODULE_UTILS))
sys.path.insert(0, str(MODULE_UTILS.parents[4]))

import agentless_net_network  # noqa: E402
import agentless_net_subnet  # noqa: E402
import agentless_net_state  # noqa: E402
from agentless_net_state import StateCorrupt, StateError, StateStore  # noqa: E402

UID_ONE = "11111111-1111-4111-8111-111111111111"
UID_TWO = "22222222-2222-4222-8222-222222222222"
UID_THREE = "33333333-3333-4333-8333-333333333333"
TENANT_ONE = "tenant-one"
TENANT_TWO = "tenant-two"
POOL_UID = "44444444-4444-4444-8444-444444444444"
POOL_FULFILLMENT_ID = POOL_UID
POOL_CIDR = "198.51.100.0/24"
ATTACHMENT_UID = "66666666-6666-4666-8666-666666666666"
ATTACHMENT_FULFILLMENT_ID = ATTACHMENT_UID
NETWORK_ATTACHMENT_ID = "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
EXTERNAL_IP_FULFILLMENT_ID = UID_THREE
SUBNET_FULFILLMENT_ID = UID_TWO
VIRTUAL_NETWORK_FULFILLMENT_ID = UID_ONE
BARE_METAL_INSTANCE_UID = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
BARE_METAL_INSTANCE_FULFILLMENT_ID = BARE_METAL_INSTANCE_UID
NAT_GATEWAY_UID = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
NAT_GATEWAY_FULFILLMENT_ID = NAT_GATEWAY_UID
SECOND_SUBNET_UID = "ffffffff-ffff-4fff-8fff-ffffffffffff"
TRANSIT_POOL = "100.64.0.0/16"


def store_for(tmp_path):
    return StateStore(tmp_path / "agentless_network_state.sqlite3")


def ensure_virtual_network(
    store, uid, cidr, tenant_id=TENANT_ONE, transit_pool=TRANSIT_POOL
):
    entry, _, _ = store._ensure_virtual_network(
        uid, cidr, tenant_id, transit_pool, reconcile=False
    )
    return entry


def ensure_and_reconcile_virtual_network(
    store, uid, cidr, tenant_id=TENANT_ONE, transit_pool=TRANSIT_POOL
):
    return store.ensure_and_reconcile_virtual_network(
        uid, cidr, tenant_id, transit_pool
    )


def get_virtual_network(store, uid, tenant_id=TENANT_ONE):
    return store.get_virtual_network(uid, tenant_id)


def delete_virtual_network(store, uid, tenant_id=TENANT_ONE):
    return store.delete_and_remove_virtual_network(uid, tenant_id)


def register_external_ip_pool(store, *, tenant_id="shared", cidr=POOL_CIDR):
    return store.ensure_external_ip_pool(
        POOL_UID,
        POOL_FULFILLMENT_ID,
        tenant_id,
        "IPv4",
        [cidr],
    )


def reserve_external_address(
    store,
    uid,
    fulfillment_id,
    *,
    tenant_id=TENANT_ONE,
    pool_uid=POOL_UID,
    pool_fulfillment_id=POOL_FULFILLMENT_ID,
    pool_tenant_id="shared",
    pool_cidr=POOL_CIDR,
    check_mode=False,
):
    return store.reserve_external_ip(
        uid,
        fulfillment_id,
        tenant_id,
        pool_uid,
        pool_fulfillment_id,
        pool_tenant_id,
        pool_cidr,
        check_mode=check_mode,
    )


def external_ip_attachment_context(
    store,
    *,
    target_ip=None,
    external_ip_uid=UID_THREE,
    management=False,
):
    with sqlite3.connect(store.path) as connection:
        external_ip = connection.execute("SELECT address FROM external_ips WHERE uid = ?", (external_ip_uid,)).fetchone()
    assert external_ip is not None
    if target_ip is None:
        target_ip = "192.0.2.10" if management else "10.0.1.10"
    routing_domain = (
        {"type": "provider_management"}
        if management
        else {
            "type": "tenant_virtual_network",
            "virtual_network_id": UID_ONE,
            "subnet_id": UID_TWO,
        }
    )
    return {
        "external_ip": {
            "id": external_ip_uid,
            "address": external_ip[0],
        },
        "destination": {
            "address": target_ip,
            "routing_domain": routing_domain,
        },
    }


def nat_gateway_context(store):
    with sqlite3.connect(store.path) as connection:
        address = connection.execute(
            "SELECT address FROM external_ips WHERE uid = ?", (UID_THREE,)
        ).fetchone()[0]
    parent = store.get_virtual_network(UID_ONE, TENANT_ONE)
    return {
        "external_ip": {
            "name": "test-eip",
            "namespace": "test-networking",
            "fulfillment_id": EXTERNAL_IP_FULFILLMENT_ID,
            "kubernetes_uid": "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
            "tenant_id": TENANT_ONE,
            "address": address,
            "state": "Allocated",
            "phase": "Ready",
        },
        "virtual_network": {
            "name": "test-network",
            "namespace": "test-networking",
            "fulfillment_id": VIRTUAL_NETWORK_FULFILLMENT_ID,
            "kubernetes_uid": "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbb1",
            "tenant_id": TENANT_ONE,
            "ipv4_cidr": parent["virtual_network_cidr"],
            "phase": "Ready",
        },
    }


def prepare_attachment_state(tmp_path, monkeypatch):
    store = store_for(tmp_path)
    ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    subnet, _ = reserve_subnet(store, uid=UID_TWO, parent_uid=UID_ONE, cidr="10.0.1.0/24")
    mark_subnet_ready(store, subnet)
    register_external_ip_pool(store)
    reserve_external_address(store, UID_THREE, EXTERNAL_IP_FULFILLMENT_ID)
    monkeypatch.setattr(agentless_net_state, "reconcile_virtual_network", lambda *args, **kwargs: False)
    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "reconcile_external_ip_attachment",
        lambda *args, **kwargs: False,
    )
    return store


def management_provider(**overrides):
    provider = {
        "host_name": "net-node-1.example.test",
        "host_interface": "eth1",
        "external_interface": "eth0",
        "tenant_interfaces": [],
    }
    provider.update(overrides)
    return provider


def attachment_column_notnull(store):
    with sqlite3.connect(store.path) as connection:
        return {
            row[1]: row[3]
            for row in connection.execute("PRAGMA table_info(attachments)")
        }


def prepare_management_attachment_state(tmp_path, monkeypatch):
    store = store_for(tmp_path)
    register_external_ip_pool(store)
    reserve_external_address(store, UID_THREE, EXTERNAL_IP_FULFILLMENT_ID)
    assert store.prepare_management_attachment_state() is True
    for owner, name in (
        (agentless_net_state, "reconcile_virtual_network"),
        (agentless_net_state.agentless_net_external_ip, "reconcile_external_ip_attachment"),
        (agentless_net_state.agentless_net_external_ip, "delete_external_ip_attachment"),
    ):
        monkeypatch.setattr(
            owner,
            name,
            lambda *_args, **_kwargs: pytest.fail(
                "management state operations must not touch the provider"
            ),
        )
    return store


def _stub_management_lifecycle(monkeypatch, events):
    """Patch the host helpers the management lifecycle drives."""
    if events is None:
        events = []

    def record(action):
        def stub(*args, **kwargs):
            events.append((action, *args))
            return False

        return stub

    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "resolve_management_egress",
        lambda _vip: "eth1",
    )
    monkeypatch.setattr(
        agentless_net_state,
        "_verify_management_tenant_links",
        lambda _links: [],
    )
    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "preflight_management_external_ip_attachment",
        record("preflight"),
    )
    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "reconcile_management_external_ip_attachment",
        record("reconcile"),
    )
    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "delete_management_external_ip_attachment",
        record("delete"),
    )
    return events


def prepare_management_lifecycle(tmp_path, monkeypatch, *, events=None):
    """Seed prepared management state and stub the host lifecycle helpers."""
    store = prepare_management_attachment_state(tmp_path, monkeypatch)
    return store, _stub_management_lifecycle(monkeypatch, events)


def prepare_network_attachment_state(tmp_path, monkeypatch, *, ready=True):
    store = store_for(tmp_path)
    ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    subnet, _ = reserve_subnet(store, uid=UID_TWO, cidr="10.0.1.0/24")
    mark_subnet_ready(store, subnet)
    monkeypatch.setattr(
        agentless_net_state,
        "preflight_dhcp_supervisor",
        lambda _uid: "systemd",
    )
    monkeypatch.setattr(
        agentless_net_state,
        "reconcile_virtual_network_dhcp",
        lambda *_args, **_kwargs: False,
    )
    attachment, _, _ = store.prepare_network_attachment(
        NETWORK_ATTACHMENT_ID,
        TENANT_ONE,
        UID_ONE,
        UID_TWO,
        "bmi-01.example.test",
        "eno1",
        "aa:bb:cc:dd:ee:ff",
        [
            {
                "switch_name": "leaf-1",
                "port_name": "swp1",
                "selected": True,
                "fabric": True,
            }
        ],
        "systemd",
    )
    if ready:
        attachment, _ = store.mark_network_attachment_ready(
            NETWORK_ATTACHMENT_ID, TENANT_ONE
        )
    return store, attachment


def prepare_nat_gateway_state(tmp_path, monkeypatch, *, with_subnet=True):
    store = store_for(tmp_path)
    ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    if with_subnet:
        subnet, _ = reserve_subnet(store, uid=UID_TWO, parent_uid=UID_ONE, cidr="10.0.1.0/24")
        mark_subnet_ready(store, subnet)
    register_external_ip_pool(store)
    reserve_external_address(store, UID_THREE, EXTERNAL_IP_FULFILLMENT_ID)
    monkeypatch.setattr(
        agentless_net_state.agentless_net_nat_gateway,
        "reconcile_nat_gateway",
        lambda *_args, **_kwargs: False,
    )
    return store


def available_subnet_cidr(parent, *, prefix=24, exclude=()):
    parent_network = ipaddress.ip_network(parent["virtual_network_cidr"])
    transit = ipaddress.ip_network(parent["transit"]["cidr"])
    excluded = [ipaddress.ip_network(cidr) for cidr in exclude]
    for candidate in parent_network.subnets(new_prefix=prefix):
        if candidate.overlaps(transit) or any(candidate.overlaps(item) for item in excluded):
            continue
        return str(candidate)
    raise AssertionError("test VirtualNetwork has no free Subnet candidate")


def reserve_subnet(
    store,
    uid=UID_TWO,
    parent_uid=UID_ONE,
    *,
    tenant_id=TENANT_ONE,
    cidr=None,
    trunk="eth1",
    observed_vlan_ids=(),
    vip="",
    physical_ranges=None,
    check_mode=False,
):
    parent = store.get_virtual_network(parent_uid, tenant_id)
    if cidr is None:
        cidr = available_subnet_cidr(parent)
    network = ipaddress.ip_network(cidr, strict=True)
    physical = [str(network)]
    vip_ranges = []
    if vip:
        vip_network = ipaddress.ip_network(vip, strict=True)
        vip_ranges = [str(vip_network)]
        first = network.network_address + 2
        last = vip_network.network_address - 1
        physical = (
            [str(block) for block in ipaddress.summarize_address_range(first, last)]
            if first <= last
            else []
        )
    if physical_ranges is not None:
        physical = physical_ranges
    ipam = {
        "gateway_ipv4": str(network.network_address + 1),
        "overlay_ipv4_cidrs": [],
        "physical_ipv4_cidrs": physical,
        "lb_vip_ipv4_cidrs": vip_ranges,
    }
    return store.reserve_subnet(
        uid,
        parent_uid,
        tenant_id,
        cidr,
        trunk,
        ipam,
        set(observed_vlan_ids),
        check_mode=check_mode,
    )


def mark_subnet_ready(store, subnet):
    ready = {**subnet, "phase": "ready"}
    with sqlite3.connect(store.path) as connection:
        connection.execute(
            "UPDATE subnets SET phase = ?, payload = ? WHERE uid = ?",
            (
                "ready",
                json.dumps(ready, sort_keys=True, separators=(",", ":")),
                subnet["uid"],
            ),
        )
    return ready


def assert_store_lock_is_free(store):
    lock_fd = os.open(store.lock_path, os.O_CREAT | os.O_RDWR, 0o600)
    try:
        fcntl.flock(lock_fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        fcntl.flock(lock_fd, fcntl.LOCK_UN)
    finally:
        os.close(lock_fd)


@pytest.fixture
def observed_virtual_network(tmp_path, monkeypatch):
    store = store_for(tmp_path)
    entry = ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    namespace = entry["namespace_name"]
    host = entry["uplink"]["host_interface"]
    peer = entry["uplink"]["namespace_interface"]
    transit = entry["transit"]
    prefix = ("ip", "netns", "exec", namespace)
    observations = {
        (*prefix, "true"): "",
        ("ip", "-o", "link", "show", "dev", host): "",
        (*prefix, "ip", "-o", "link", "show", "dev", peer): "",
        ("iptables", "-w", "-t", "filter", "-S", "FORWARD"): (
            "-P FORWARD ACCEPT\n-A FORWARD -i osacvn+ -j DROP\n"
            "-A FORWARD -o osacvn+ -j DROP\n-A FORWARD -j ACCEPT\n"
        ),
        (*prefix, "iptables", "-w", "-t", "filter", "-S", "FORWARD"): "-P FORWARD ACCEPT\n",
        (*prefix, "iptables", "-w", "-t", "filter", "-C", "FORWARD",
         "-m", "conntrack", "--ctstate", "ESTABLISHED,RELATED", "-j", "ACCEPT"): "",
        (*prefix, "sysctl", "-n", "net.ipv4.ip_forward"): "1\n",
        (*prefix, "ip", "-j", "-4", "route", "show", "default"): json.dumps([
            {"dst": "default", "gateway": transit["gateway"], "dev": peer}
        ]),
    }
    for interface, address, command_prefix in (
        (host, transit["host_ip"], ()),
        (peer, transit["namespace_ip"], prefix),
    ):
        observations[(*command_prefix, "ip", "-j", "-d", "link", "show", "dev", interface)] = json.dumps([
            {"ifname": interface, "flags": ["UP"], "linkinfo": {"info_kind": "veth"},
             "ifalias": f"osac-vn:{entry['uid']}" if interface == host else ""}
        ])
        observations[(*command_prefix, "ip", "-j", "-4", "address", "show", "dev", interface)] = json.dumps([
            {"ifname": interface, "addr_info": [
                {"family": "inet", "local": address.split("/")[0], "prefixlen": 31}
            ]}
        ])
        observations[("ip", "-j", "-4", "route", "get", "fibmatch", address.split("/")[0])] = '[{"dst":"default","dev":"eth0"}]'
    mutations = {
        ("ip", "address", "replace", transit["host_ip"], "dev", host),
        ("ip", "link", "set", "dev", host, "up"),
        (*prefix, "ip", "link", "set", "dev", "lo", "up"),
        (*prefix, "ip", "address", "replace", transit["namespace_ip"], "dev", peer),
        (*prefix, "ip", "link", "set", "dev", peer, "up"),
        (*prefix, "ip", "route", "replace", "default", "via", transit["gateway"], "dev", peer),
        (*prefix, "iptables", "-w", "-t", "filter", "-P", "FORWARD", "ACCEPT"),
    }

    def run(command, check=True):
        key = tuple(command)
        if key in observations:
            return subprocess.CompletedProcess(command, 0, stdout=observations[key], stderr="")
        assert key in mutations, f"Unexpected Linux command: {command!r}"
        return subprocess.CompletedProcess(command, 0, stdout="", stderr="")

    network = importlib.import_module(
        "ansible_collections.osac.templates.plugins.module_utils.agentless_net_network"
    )
    monkeypatch.setattr(network, "run_command", run)
    monkeypatch.setattr(agentless_net_state, "run_command", run)
    return store, entry, observations


def test_real_reconciliation_verifies_observed_namespace_and_uplink(observed_virtual_network):
    store, entry, _ = observed_virtual_network
    retry, state_changed, network_changed = ensure_and_reconcile_virtual_network(
        store, UID_ONE, "10.0.0.0/16"
    )
    assert retry == entry
    assert state_changed is False
    assert network_changed is False


@pytest.mark.parametrize("incorrect_observation", ["address", "route"])
def test_real_verification_rejects_unconverged_state_and_keeps_reservation(
    observed_virtual_network, incorrect_observation
):
    store, entry, observations = observed_virtual_network
    if incorrect_observation == "address":
        key = ("ip", "-j", "-4", "address", "show", "dev", entry["uplink"]["host_interface"])
        observations[key] = "[]"
        message = "host uplink address did not converge"
    else:
        key = ("ip", "netns", "exec", entry["namespace_name"], "ip", "-j", "-4", "route", "show", "default")
        observations[key] = "[]"
        message = "default route did not converge"
    with pytest.raises(StateError, match=message):
        ensure_and_reconcile_virtual_network(store, UID_ONE, "10.0.0.0/16")
    assert get_virtual_network(StateStore(store.path), UID_ONE) == entry


def test_virtual_network_retry_reuses_uid_mapping_and_canonical_slash_31(tmp_path):
    store = store_for(tmp_path)
    first = ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    retry = ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")

    transit = ipaddress.ip_network(first["transit"]["cidr"])
    assert retry == first
    assert transit.subnet_of(ipaddress.ip_network(TRANSIT_POOL))
    assert not transit.overlaps(ipaddress.ip_network(first["virtual_network_cidr"]))
    assert transit.prefixlen == 31
    assert set(first["transit"]) == {"cidr", "namespace_ip", "host_ip", "gateway"}
    assert first["transit"]["namespace_ip"] == f"{transit.network_address + 1}/31"
    assert first["transit"]["host_ip"] == f"{transit.network_address}/31"
    assert first["transit"]["gateway"] == str(transit.network_address)
    assert first["virtual_network_cidr"] == "10.0.0.0/16"
    assert get_virtual_network(StateStore(store.path), UID_ONE) == first
    assert store.path.stat().st_mode & 0o777 == 0o600
    assert store.lock_path.exists()


def test_resource_lock_file_pool_is_bounded(tmp_path):
    store = store_for(tmp_path)

    for uid_number in range(1, agentless_net_state.RESOURCE_LOCK_SHARDS * 2 + 1):
        uid = str(uuid.UUID(int=uid_number))
        with store._resource_locked(uid):
            pass

    resource_locks = list(tmp_path.glob(f"{store.path.name}.uid-lock-*.lock"))
    assert len(resource_locks) <= agentless_net_state.RESOURCE_LOCK_SHARDS


def test_overlapping_virtual_networks_get_independent_names_and_transit(tmp_path):
    store = store_for(tmp_path)
    first = ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    second = ensure_virtual_network(store, UID_TWO, "10.0.0.0/16")

    assert first["namespace_name"] != second["namespace_name"]
    assert first["uplink"] != second["uplink"]
    assert first["transit"]["cidr"] != second["transit"]["cidr"]
    assert not ipaddress.ip_network(first["transit"]["cidr"]).overlaps(
        ipaddress.ip_network(second["transit"]["cidr"])
    )


@pytest.mark.parametrize(
    ("uid", "cidr", "message"),
    [
        ("not-a-uuid", "10.0.0.0/16", "canonical UUID"),
        ("AAAAAAAA-1111-4111-8111-111111111111", "10.0.0.0/16", "canonical UUID"),
        (UID_ONE, "10.0.0.1/16", "invalid VirtualNetwork IPv4 CIDR"),
        (UID_ONE, "10.0.0.0/016", "canonical"),
        (UID_ONE, "10.0.0.0/16 ", "invalid VirtualNetwork IPv4 CIDR"),
        (UID_ONE, "fd00::/64", "IPv4 CIDRs"),
    ],
)
def test_invalid_uid_or_virtual_network_cidr_is_rejected(tmp_path, uid, cidr, message):
    store = store_for(tmp_path)

    with pytest.raises(StateError, match=message):
        ensure_virtual_network(store, uid, cidr)

    assert not store.path.exists()


def test_transit_route_conflict_keeps_saved_allocation_for_retry(tmp_path, monkeypatch):
    store = store_for(tmp_path)
    route_command = ["ip", "-j", "-4", "route", "get", "fibmatch"]

    def conflicting_route(command, check=True):
        assert_store_lock_is_free(store)
        assert command[:-1] == route_command
        return subprocess.CompletedProcess(
            command,
            0,
            stdout=json.dumps([{"dst": f"{command[-1]}/32", "dev": "eth0"}]),
            stderr="",
        )

    monkeypatch.setattr(agentless_net_state, "_run", conflicting_route)
    with pytest.raises(StateError, match="overlaps existing host route"):
        ensure_and_reconcile_virtual_network(store, UID_ONE, "10.0.0.0/16")

    saved = get_virtual_network(store, UID_ONE)
    assert saved is not None
    assert saved["virtual_network_cidr"] == "10.0.0.0/16"

    def own_host_route(command, check=True):
        assert command[:-1] == route_command
        return subprocess.CompletedProcess(
            command,
            0,
            stdout=json.dumps(
                [{"dst": saved["transit"]["cidr"], "dev": saved["uplink"]["host_interface"]}]
            ),
            stderr="",
        )

    monkeypatch.setattr(agentless_net_state, "_run", own_host_route)
    monkeypatch.setattr(
        agentless_net_state,
        "reconcile_virtual_network",
        lambda entry, **kwargs: False,
    )
    retry, state_changed, network_changed = ensure_and_reconcile_virtual_network(
        store,
        UID_ONE, "10.0.0.0/16"
    )

    assert retry == saved
    assert state_changed is False
    assert network_changed is False


def test_transit_route_may_override_host_default_route(tmp_path, monkeypatch):
    store = store_for(tmp_path)
    entry = ensure_virtual_network(store, UID_ONE, "1.1.1.0/31")
    expected_command = ["ip", "-j", "-4", "route", "get", "fibmatch"]

    def default_route(command, check=True):
        assert command[:-1] == expected_command
        return subprocess.CompletedProcess(
            command,
            0,
            stdout=json.dumps([{"dst": "default", "gateway": "192.0.2.1", "dev": "eth0"}]),
            stderr="",
        )

    monkeypatch.setattr(agentless_net_state, "_run", default_route)
    agentless_net_state._assert_transit_route_available(entry)


def test_transit_route_may_override_a_less_specific_host_route(tmp_path, monkeypatch):
    store = store_for(tmp_path)
    entry = ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    expected_command = ["ip", "-j", "-4", "route", "get", "fibmatch"]

    def less_specific_route(command, check=True):
        assert command[:-1] == expected_command
        return subprocess.CompletedProcess(
            command,
            0,
            stdout='[{"dst":"10.0.0.0/16","dev":"eth0"}]',
            stderr="",
        )

    monkeypatch.setattr(agentless_net_state, "_run", less_specific_route)
    agentless_net_state._assert_transit_route_available(entry)


def test_stalled_provider_work_does_not_block_another_uid_allocation(tmp_path, monkeypatch):
    store = store_for(tmp_path)
    provider_started = threading.Event()
    finish_provider = threading.Event()
    provider_errors = []

    monkeypatch.setattr(
        agentless_net_state,
        "_run",
        lambda command, check=True: subprocess.CompletedProcess(
            command, 0, stdout='[{"dst":"default","dev":"eth0"}]', stderr=""
        ),
    )

    def reconcile(entry, **kwargs):
        assert_store_lock_is_free(store)
        provider_started.set()
        assert finish_provider.wait(5)
        return False

    monkeypatch.setattr(agentless_net_state, "reconcile_virtual_network", reconcile)

    def create_first():
        try:
            ensure_and_reconcile_virtual_network(store, UID_ONE, "10.0.0.0/16")
        except Exception as error:  # surfaced in the main test thread
            provider_errors.append(error)

    first_thread = threading.Thread(target=create_first)
    first_thread.start()
    assert provider_started.wait(2)

    second = ensure_virtual_network(store, UID_TWO, "10.0.0.0/16")
    assert second["uid"] == UID_TWO
    assert get_virtual_network(store, UID_ONE) is not None

    finish_provider.set()
    first_thread.join(5)
    assert not first_thread.is_alive()
    assert provider_errors == []


def test_same_uid_delete_waits_for_ensure_provider_work(tmp_path, monkeypatch):
    store = store_for(tmp_path)
    provider_started = threading.Event()
    finish_provider = threading.Event()
    delete_started = threading.Event()
    delete_finished = threading.Event()
    failures = []

    monkeypatch.setattr(
        agentless_net_state,
        "_run",
        lambda command, check=True: subprocess.CompletedProcess(
            command, 0, stdout='[{"dst":"default","dev":"eth0"}]', stderr=""
        ),
    )

    def reconcile(entry, **kwargs):
        provider_started.set()
        assert finish_provider.wait(5)
        return False

    def delete_provider(entry, **kwargs):
        assert_store_lock_is_free(store)
        return True

    monkeypatch.setattr(agentless_net_state, "reconcile_virtual_network", reconcile)
    monkeypatch.setattr(agentless_net_state, "delete_virtual_network", delete_provider)

    def create_first():
        try:
            ensure_and_reconcile_virtual_network(store, UID_ONE, "10.0.0.0/16")
        except Exception as error:
            failures.append(error)

    def delete_first():
        delete_started.set()
        try:
            delete_virtual_network(store, UID_ONE)
        except Exception as error:
            failures.append(error)
        finally:
            delete_finished.set()

    create_thread = threading.Thread(target=create_first)
    create_thread.start()
    assert provider_started.wait(2)
    delete_thread = threading.Thread(target=delete_first)
    delete_thread.start()
    assert delete_started.wait(1)
    assert not delete_finished.wait(0.1)

    finish_provider.set()
    create_thread.join(5)
    delete_thread.join(5)
    assert not create_thread.is_alive()
    assert not delete_thread.is_alive()
    assert failures == []
    assert get_virtual_network(store, UID_ONE) is None


def test_conntrack_insert_uses_chain_before_position(tmp_path, monkeypatch):
    entry = ensure_virtual_network(store_for(tmp_path), UID_ONE, "10.0.0.0/16")
    commands = []

    monkeypatch.setattr(agentless_net_state, "ensure_veth_pair", lambda *args, **kwargs: False)
    monkeypatch.setattr(agentless_net_state, "configure_uplink", lambda *args: False)
    monkeypatch.setattr(agentless_net_state, "ensure_ipv4_forwarding", lambda *args: False)
    monkeypatch.setattr(agentless_net_state, "_ensure_host_forwarding_isolation", lambda *args: False)
    monkeypatch.setattr(agentless_net_state, "_verify_virtual_network", lambda *args, **kwargs: None)

    def iptables(command, check=True):
        commands.append(command.copy())
        if command[-3:] == ["-S", "FORWARD"]:
            return subprocess.CompletedProcess(command, 0, stdout="-P FORWARD DROP\n", stderr="")
        if "-C" in command:
            return subprocess.CompletedProcess(command, 1, stdout="", stderr="missing")
        return subprocess.CompletedProcess(command, 0, stdout="", stderr="")

    monkeypatch.setattr(agentless_net_state, "_run", iptables)
    agentless_net_state.reconcile_virtual_network(entry)

    insertions = [command for command in commands if "-I" in command]
    assert insertions == [
        [
            "ip",
            "netns",
            "exec",
            entry["namespace_name"],
            "iptables",
            "-w",
            "-t",
            "filter",
            "-I",
            "FORWARD",
            "1",
            "-m",
            "conntrack",
            "--ctstate",
            "ESTABLISHED,RELATED",
            "-j",
            "ACCEPT",
        ]
    ], repr(insertions)


def test_host_forwarding_drop_insertion_has_valid_iptables_argument_order(monkeypatch):
    commands = []
    rules = []
    interface_pattern = f"{agentless_net_state.AGENTLESS_NET_HOST_INTERFACE_PREFIX}+"

    def iptables(command, check=True):
        commands.append(command)
        if "-S" in command:
            output = "-P FORWARD ACCEPT\n" + "".join(f"{rule}\n" for rule in rules)
            return subprocess.CompletedProcess(command, 0, stdout=output, stderr="")
        direction = next((part for part in ("-i", "-o") if part in command), None)
        interface_pattern = command[command.index(direction) + 1]
        expected = f"-A FORWARD {direction} {interface_pattern} -j DROP"
        if "-C" in command:
            return subprocess.CompletedProcess(
                command, 0 if expected in rules else 1, stdout="", stderr=""
            )
        if "-I" in command:
            rules.insert(0, expected)
        elif "-D" in command:
            rules.remove(expected)
        return subprocess.CompletedProcess(command, 0, stdout="", stderr="")

    monkeypatch.setattr(agentless_net_state, "_run", iptables)
    assert agentless_net_state._ensure_host_forwarding_isolation() is True
    assert agentless_net_state._ensure_host_forwarding_isolation() is False

    insertions = [command for command in commands if "-I" in command]
    assert rules == [
        f"-A FORWARD -o {interface_pattern} -j DROP",
        f"-A FORWARD -i {interface_pattern} -j DROP",
    ]
    assert [command[4:] for command in insertions] == [
        ["-I", "FORWARD", "1", "-i", interface_pattern, "-j", "DROP"],
        ["-I", "FORWARD", "1", "-o", interface_pattern, "-j", "DROP"],
    ]


def test_final_host_isolation_check_shares_one_firewall_lock_hold(
    tmp_path, monkeypatch
):
    """The final FORWARD listing and its hooked-chain read observe one
    firewall state; the namespace checks stay outside the lock."""
    lock_path = tmp_path / "firewall.lock"
    lock_state = {"held": False}
    observed = []

    @contextlib.contextmanager
    def recording_lock(path):
        lock_state["held"] = True
        observed.append(("acquire", (), True))
        try:
            yield
        finally:
            lock_state["held"] = False
            observed.append(("release", (), False))

    monkeypatch.setattr(agentless_net_state, "_locked_path", recording_lock)

    interface_pattern = f"{agentless_net_state.AGENTLESS_NET_HOST_INTERFACE_PREFIX}+"
    host_forward = "\n".join(
        [
            "-P FORWARD ACCEPT",
            "-A FORWARD -j OSAC-MGMT-EXTERNAL",
            f"-A FORWARD -i {interface_pattern} -j DROP",
            f"-A FORWARD -o {interface_pattern} -j DROP",
        ]
    ) + "\n"

    def run(command, check=True, input_text=None):
        observed.append(("command", tuple(command), lock_state["held"]))
        if command == ["iptables", "-w", "-t", "filter", "-S", "FORWARD"]:
            return subprocess.CompletedProcess(
                command, 0, stdout=host_forward, stderr=""
            )
        if command[-2:] == ["-S", "FORWARD"]:
            return subprocess.CompletedProcess(
                command, 0, stdout="-P FORWARD ACCEPT\n", stderr=""
            )
        if "sysctl" in command:
            return subprocess.CompletedProcess(command, 0, stdout="1\n", stderr="")
        if "-C" in command:
            return subprocess.CompletedProcess(command, 0, stdout="", stderr="")
        return subprocess.CompletedProcess(command, 0, stdout="", stderr="")

    monkeypatch.setattr(agentless_net_state, "_run", run)

    entry = ensure_virtual_network(store_for(tmp_path), UID_ONE, "10.0.0.0/16")
    monkeypatch.setattr(
        agentless_net_state, "_ensure_host_forwarding_isolation", lambda: False
    )
    monkeypatch.setattr(
        agentless_net_state, "ensure_veth_pair", lambda *args, **kwargs: False
    )
    monkeypatch.setattr(agentless_net_state, "configure_uplink", lambda *args: False)
    monkeypatch.setattr(
        agentless_net_state, "ensure_ipv4_forwarding", lambda *args: False
    )
    monkeypatch.setattr(
        agentless_net_state, "namespace_exists", lambda _namespace: True
    )
    monkeypatch.setattr(
        agentless_net_state,
        "link_details",
        lambda _namespace, _interface: {
            "ifalias": f"osac-vn:{entry['uid']}",
            "flags": ["UP"],
        },
    )
    monkeypatch.setattr(
        agentless_net_state, "_address_present", lambda *args: True
    )
    monkeypatch.setattr(
        agentless_net_state, "_default_route_present", lambda *args: True
    )

    def management_chain_check():
        observed.append(("mgmt-verify", (), lock_state["held"]))

    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "verify_management_forward_chain",
        management_chain_check,
    )

    agentless_net_state.reconcile_virtual_network(
        entry, firewall_lock_path=lock_path
    )

    mgmt_index = next(
        index for index, event in enumerate(observed) if event[0] == "mgmt-verify"
    )
    assert observed[mgmt_index] == ("mgmt-verify", (), True)
    acquire_index = max(
        index
        for index, event in enumerate(observed[:mgmt_index])
        if event[0] == "acquire"
    )
    release_index = min(
        index
        for index, event in enumerate(observed)
        if event[0] == "release" and index > acquire_index
    )
    assert mgmt_index < release_index
    # One hold covers exactly the host FORWARD listing and the checked
    # hooked-chain read -- no namespace command runs inside it.
    assert observed[acquire_index : release_index + 1] == [
        ("acquire", (), True),
        ("command", ("iptables", "-w", "-t", "filter", "-S", "FORWARD"), True),
        ("mgmt-verify", (), True),
        ("release", (), False),
    ]
    namespace_commands = [
        event
        for event in observed
        if event[0] == "command" and event[1][:3] == ("ip", "netns", "exec")
    ]
    assert namespace_commands
    assert all(event[2] is False for event in namespace_commands)


def _stateful_forward_runner(rules, commands, links=None, restore_failures=None):
    """Fake iptables that honors insertion positions, stdin transactions,
    and link listings. A transaction whose insert names a chain in
    ``restore_failures`` is rejected without applying any of its lines."""

    def run(command, check=True, input_text=None):
        commands.append(command)
        if command == ["ip", "-j", "link", "show"]:
            return subprocess.CompletedProcess(
                command, 0, stdout=json.dumps(links or []), stderr=""
            )
        if command[0] == "iptables-restore":
            assert "--noflush" in command
            applied = []
            ok = True
            for line in (input_text or "").splitlines():
                if line.startswith("-D "):
                    rule = f"-A {line[3:]}"
                    if rule in rules:
                        applied.append(("del", rule))
                    else:
                        ok = False
                elif line.startswith("-I "):
                    parts = line.split()
                    applied.append(
                        ("ins", int(parts[2]) - 1, f"-A {parts[1]} {' '.join(parts[3:])}")
                    )
                    if parts[-1] in (restore_failures or set()):
                        ok = False
            if ok:
                for item in applied:
                    if item[0] == "del":
                        rules.remove(item[1])
                    else:
                        rules.insert(item[1], item[2])
                return subprocess.CompletedProcess(command, 0, stdout="", stderr="")
            if check:
                raise agentless_net_state.RetryableStateError(
                    "iptables-restore failed (exit status 1)"
                )
            return subprocess.CompletedProcess(
                command, 1, stdout="", stderr="line 2 failed"
            )
        if "-S" in command:
            return subprocess.CompletedProcess(
                command,
                0,
                stdout="-P FORWARD ACCEPT\n"
                + "".join(f"{rule}\n" for rule in rules),
                stderr="",
            )
        if command[4] == "-C":
            expected = f"-A FORWARD {' '.join(command[6:])}"
            return subprocess.CompletedProcess(
                command, 0 if expected in rules else 1, stdout="", stderr=""
            )
        if command[4] == "-D":
            rules.remove(f"-A FORWARD {' '.join(command[6:])}")
            return subprocess.CompletedProcess(command, 0, stdout="", stderr="")
        if command[4] == "-I":
            rules.insert(int(command[6]) - 1, f"-A FORWARD {' '.join(command[7:])}")
            return subprocess.CompletedProcess(command, 0, stdout="", stderr="")
        return subprocess.CompletedProcess(command, 0, stdout="", stderr="")

    return run


def test_first_virtual_network_places_drops_below_the_management_hook(monkeypatch):
    interface_pattern = f"{agentless_net_state.AGENTLESS_NET_HOST_INTERFACE_PREFIX}+"
    rules = ["-A FORWARD -j OSAC-MGMT-EXTERNAL"]
    commands = []

    monkeypatch.setattr(
        agentless_net_state, "_run", _stateful_forward_runner(rules, commands)
    )
    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "verify_management_forward_chain",
        lambda: None,
    )

    assert agentless_net_state._ensure_host_forwarding_isolation() is True
    assert rules == [
        "-A FORWARD -j OSAC-MGMT-EXTERNAL",
        f"-A FORWARD -o {interface_pattern} -j DROP",
        f"-A FORWARD -i {interface_pattern} -j DROP",
    ]
    insertions = [command[6] for command in commands if command[4] == "-I"]
    assert insertions == ["2", "2"]
    assert agentless_net_state._ensure_host_forwarding_isolation() is False


def test_recreated_virtual_network_keeps_drops_below_the_management_hook(monkeypatch):
    interface_prefix = agentless_net_state.AGENTLESS_NET_HOST_INTERFACE_PREFIX
    interface_pattern = f"{interface_prefix}+"
    rules = [
        "-A FORWARD -j OSAC-MGMT-EXTERNAL",
        f"-A FORWARD -i {interface_pattern} -j DROP",
        f"-A FORWARD -o {interface_pattern} -j DROP",
    ]
    links = [{"ifname": f"{interface_prefix}12345678h"}]
    commands = []

    monkeypatch.setattr(
        agentless_net_state,
        "_run",
        _stateful_forward_runner(rules, commands, links),
    )
    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "verify_management_forward_chain",
        lambda: None,
    )

    links.clear()
    assert agentless_net_state._remove_host_forwarding_isolation() is True
    assert rules == ["-A FORWARD -j OSAC-MGMT-EXTERNAL"]

    assert agentless_net_state._ensure_host_forwarding_isolation() is True
    assert rules == [
        "-A FORWARD -j OSAC-MGMT-EXTERNAL",
        f"-A FORWARD -o {interface_pattern} -j DROP",
        f"-A FORWARD -i {interface_pattern} -j DROP",
    ]


def test_ensure_restores_the_required_hook_order(monkeypatch):
    interface_pattern = f"{agentless_net_state.AGENTLESS_NET_HOST_INTERFACE_PREFIX}+"
    rules = [
        "-A FORWARD -j OSAC-SNAT-FORWARD",
        "-A FORWARD -j OSAC-MGMT-EXTERNAL",
        f"-A FORWARD -i {interface_pattern} -j DROP",
        "-A FORWARD -j OSAC-EXTERNAL",
    ]
    commands = []
    monkeypatch.setattr(
        agentless_net_state, "_run", _stateful_forward_runner(rules, commands)
    )
    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "verify_external_forwarding_chain",
        lambda: None,
    )
    monkeypatch.setattr(
        agentless_net_state.agentless_net_nat_gateway,
        "verify_snat_forwarding_hook",
        lambda: None,
    )
    monkeypatch.setattr(
        agentless_net_state.agentless_net_nat_gateway,
        "verify_snat_forward_chain_contents",
        lambda: None,
    )
    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "verify_management_forward_chain",
        lambda: None,
    )

    assert agentless_net_state._ensure_host_forwarding_isolation() is True
    assert rules == [
        "-A FORWARD -j OSAC-EXTERNAL",
        "-A FORWARD -j OSAC-SNAT-FORWARD",
        "-A FORWARD -j OSAC-MGMT-EXTERNAL",
        f"-A FORWARD -o {interface_pattern} -j DROP",
        f"-A FORWARD -i {interface_pattern} -j DROP",
    ]


def test_verify_rejects_a_hook_below_the_isolation_drops(monkeypatch):
    interface_pattern = f"{agentless_net_state.AGENTLESS_NET_HOST_INTERFACE_PREFIX}+"
    rules = [
        f"-A FORWARD -i {interface_pattern} -j DROP",
        "-A FORWARD -j OSAC-MGMT-EXTERNAL",
        f"-A FORWARD -o {interface_pattern} -j DROP",
    ]
    commands = []
    monkeypatch.setattr(
        agentless_net_state, "_run", _stateful_forward_runner(rules, commands)
    )
    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "verify_management_forward_chain",
        lambda: None,
    )

    with pytest.raises(
        StateError, match="forwarding chain hook is below host isolation rules"
    ):
        agentless_net_state._verify_host_forwarding_isolation()


def test_verify_rejects_disordered_forwarding_hooks(monkeypatch):
    interface_pattern = f"{agentless_net_state.AGENTLESS_NET_HOST_INTERFACE_PREFIX}+"
    rules = [
        "-A FORWARD -j OSAC-EXTERNAL",
        "-A FORWARD -j OSAC-MGMT-EXTERNAL",
        "-A FORWARD -j OSAC-SNAT-FORWARD",
        f"-A FORWARD -i {interface_pattern} -j DROP",
        f"-A FORWARD -o {interface_pattern} -j DROP",
    ]
    commands = []
    monkeypatch.setattr(
        agentless_net_state, "_run", _stateful_forward_runner(rules, commands)
    )
    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "verify_external_forwarding_chain",
        lambda: None,
    )
    monkeypatch.setattr(
        agentless_net_state.agentless_net_nat_gateway,
        "verify_snat_forwarding_hook",
        lambda: None,
    )
    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "verify_management_forward_chain",
        lambda: None,
    )

    with pytest.raises(StateError, match="forwarding chain hooks are out of order"):
        agentless_net_state._verify_host_forwarding_isolation()


def test_ensure_leaves_the_management_hook_when_its_chain_is_invalid(monkeypatch):
    interface_pattern = f"{agentless_net_state.AGENTLESS_NET_HOST_INTERFACE_PREFIX}+"
    rules = [
        f"-A FORWARD -i {interface_pattern} -j DROP",
        "-A FORWARD -j OSAC-MGMT-EXTERNAL",
        f"-A FORWARD -o {interface_pattern} -j DROP",
    ]
    commands = []
    monkeypatch.setattr(
        agentless_net_state, "_run", _stateful_forward_runner(rules, commands)
    )

    def invalid_chain():
        raise agentless_net_state.agentless_net_external_ip.ExternalIPProviderError(
            "management forwarding rule has no owner comment"
        )

    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "verify_management_forward_chain",
        invalid_chain,
    )

    with pytest.raises(
        agentless_net_state.RetryableStateError, match="no owner comment"
    ):
        agentless_net_state._ensure_host_forwarding_isolation()
    assert rules == [
        f"-A FORWARD -i {interface_pattern} -j DROP",
        "-A FORWARD -j OSAC-MGMT-EXTERNAL",
        f"-A FORWARD -o {interface_pattern} -j DROP",
    ]
    assert not any(command[0] == "iptables-restore" for command in commands)


def test_rejected_hook_reposition_preserves_the_forward_rules(monkeypatch):
    interface_pattern = f"{agentless_net_state.AGENTLESS_NET_HOST_INTERFACE_PREFIX}+"
    rules = [
        "-A FORWARD -j OSAC-MGMT-EXTERNAL",
        "-A FORWARD -j OSAC-EXTERNAL",
        f"-A FORWARD -i {interface_pattern} -j DROP",
        f"-A FORWARD -o {interface_pattern} -j DROP",
    ]
    original = list(rules)
    commands = []
    monkeypatch.setattr(
        agentless_net_state,
        "_run",
        _stateful_forward_runner(rules, commands, restore_failures={"OSAC-EXTERNAL"}),
    )
    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "verify_external_forwarding_chain",
        lambda: None,
    )
    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "verify_management_forward_chain",
        lambda: None,
    )

    with pytest.raises(
        agentless_net_state.RetryableStateError, match="iptables-restore"
    ):
        agentless_net_state._ensure_host_forwarding_isolation()
    assert rules == original


def test_ensure_repairs_a_displaced_snat_hook_with_the_real_position_check(monkeypatch):
    interface_pattern = f"{agentless_net_state.AGENTLESS_NET_HOST_INTERFACE_PREFIX}+"
    rules = [
        "-A FORWARD -j OSAC-EXTERNAL",
        "-A FORWARD -j OSAC-MGMT-EXTERNAL",
        "-A FORWARD -j OSAC-SNAT-FORWARD",
        f"-A FORWARD -i {interface_pattern} -j DROP",
        f"-A FORWARD -o {interface_pattern} -j DROP",
    ]
    commands = []
    monkeypatch.setattr(
        agentless_net_state, "_run", _stateful_forward_runner(rules, commands)
    )
    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "verify_external_forwarding_chain",
        lambda: None,
    )
    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "verify_management_forward_chain",
        lambda: None,
    )

    def nat_run(command, check=True):
        commands.append(command)
        if "-S" in command:
            chain = command[command.index("-S") + 1]
            if chain == "FORWARD":
                stdout = "-P FORWARD ACCEPT\n" + "".join(f"{rule}\n" for rule in rules)
            else:
                stdout = "-A OSAC-SNAT-FORWARD -j RETURN\n"
            return subprocess.CompletedProcess(command, 0, stdout=stdout, stderr="")
        return subprocess.CompletedProcess(command, 0, stdout="", stderr="")

    monkeypatch.setattr(agentless_net_state.agentless_net_nat_gateway, "_run", nat_run)

    assert agentless_net_state._ensure_host_forwarding_isolation() is True
    assert rules == [
        "-A FORWARD -j OSAC-EXTERNAL",
        "-A FORWARD -j OSAC-SNAT-FORWARD",
        "-A FORWARD -j OSAC-MGMT-EXTERNAL",
        f"-A FORWARD -i {interface_pattern} -j DROP",
        f"-A FORWARD -o {interface_pattern} -j DROP",
    ]


def test_shared_host_forwarding_rules_remain_until_last_agentless_veth_is_deleted(monkeypatch):
    interface_prefix = agentless_net_state.AGENTLESS_NET_HOST_INTERFACE_PREFIX
    rules = [
        f"-A FORWARD -i {interface_prefix}+ -j DROP",
        f"-A FORWARD -o {interface_prefix}+ -j DROP",
    ]
    links = [{"ifname": f"{interface_prefix}12345678h"}]

    monkeypatch.setattr(
        agentless_net_state,
        "_run",
        _stateful_forward_runner(rules, [], links),
    )
    assert agentless_net_state._remove_host_forwarding_isolation() is False
    assert len(rules) == 2

    links.clear()
    assert agentless_net_state._remove_host_forwarding_isolation() is True
    assert rules == []


def test_shared_host_forwarding_rules_skip_link_scan_while_vns_remain(monkeypatch):
    monkeypatch.setattr(
        agentless_net_state,
        "_agentless_host_veth_present",
        lambda: pytest.fail("active state should avoid listing all host links"),
    )

    assert (
        agentless_net_state._remove_host_forwarding_isolation(
            remaining_virtual_network=True
        )
        is False
    )


def test_create_and_retry_run_provider_outside_state_lock_and_preserve_allocation(
    tmp_path, monkeypatch
):
    store = store_for(tmp_path)
    calls = []
    monkeypatch.setattr(
        agentless_net_state,
        "_run",
        lambda command, check=True: subprocess.CompletedProcess(
            command, 0, stdout='[{"dst":"default","dev":"eth0"}]', stderr=""
        ),
    )

    def reconcile(entry, **kwargs):
        assert_store_lock_is_free(store)
        calls.append(entry)
        if len(calls) == 1:
            raise StateError("injected provider setup failure")
        return False

    monkeypatch.setattr(agentless_net_state, "reconcile_virtual_network", reconcile)
    with pytest.raises(StateError, match="injected provider setup failure"):
        ensure_and_reconcile_virtual_network(store, UID_ONE, "10.0.0.0/16")

    saved = get_virtual_network(store, UID_ONE)
    assert saved == calls[0]
    retry, state_changed, network_changed = ensure_and_reconcile_virtual_network(
        store,
        UID_ONE, "10.0.0.0/16"
    )
    assert retry == saved
    assert state_changed is False
    assert network_changed is False
    assert calls == [saved, saved]


def test_command_timeout_returns_error_and_keeps_create_retryable(tmp_path, monkeypatch):
    store = store_for(tmp_path)

    def timeout(command, **kwargs):
        assert kwargs["timeout"] == agentless_net_network.COMMAND_TIMEOUT_SECONDS
        raise subprocess.TimeoutExpired(command, kwargs["timeout"])

    monkeypatch.setattr(agentless_net_network.subprocess, "run", timeout)
    with pytest.raises(agentless_net_network.NetworkCommandError, match="timed out"):
        agentless_net_network.run_command(["ip", "-j", "route"])

    with pytest.raises(StateError, match="timed out"):
        ensure_and_reconcile_virtual_network(store, UID_ONE, "10.0.0.0/16")
    first = get_virtual_network(store, UID_ONE)
    assert first is not None

    monkeypatch.setattr(
        agentless_net_network.subprocess,
        "run",
        lambda command, **kwargs: subprocess.CompletedProcess(
            command,
            0,
            stdout='[{"dst":"default","dev":"eth0"}]',
            stderr="",
        ),
    )
    monkeypatch.setattr(agentless_net_state, "reconcile_virtual_network", lambda *args, **kwargs: False)
    retry, state_changed, _ = ensure_and_reconcile_virtual_network(store, UID_ONE, "10.0.0.0/16")
    assert retry == first
    assert state_changed is False


def test_delete_keeps_state_until_provider_cleanup_and_preserves_peer(tmp_path, monkeypatch):
    store = store_for(tmp_path)
    first = ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    second = ensure_virtual_network(store, UID_TWO, "10.0.0.0/16")
    deleted = []

    def delete_from_node(entry, **kwargs):
        assert_store_lock_is_free(store)
        assert entry == first
        assert kwargs["remaining_virtual_network"] is True
        assert get_virtual_network(store, UID_ONE) == first
        assert get_virtual_network(store, UID_TWO) == second
        deleted.append(entry)
        return True

    monkeypatch.setattr(agentless_net_state, "delete_virtual_network", delete_from_node)
    assert delete_virtual_network(store, UID_ONE) is True
    assert deleted == [first]
    assert get_virtual_network(store, UID_ONE) is None
    assert get_virtual_network(store, UID_TWO) == second

    with pytest.raises(StateError, match="was deleted"):
        ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")


def test_failed_delete_preserves_its_entry_and_peer(tmp_path, monkeypatch):
    store = store_for(tmp_path)
    first = ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    second = ensure_virtual_network(store, UID_TWO, "10.0.0.0/16")

    def failed_cleanup(entry, **kwargs):
        assert_store_lock_is_free(store)
        assert get_virtual_network(store, UID_ONE) == first
        raise StateError("injected cleanup failure")

    monkeypatch.setattr(agentless_net_state, "delete_virtual_network", failed_cleanup)
    with pytest.raises(StateError, match="injected cleanup failure"):
        delete_virtual_network(store, UID_ONE)

    assert get_virtual_network(store, UID_ONE) == first
    assert get_virtual_network(store, UID_TWO) == second


@pytest.mark.parametrize("host_link_remains", [False, True])
def test_delete_virtual_network_converges_on_retry_after_failed_link_delete(
    tmp_path, monkeypatch, host_link_remains
):
    store = store_for(tmp_path)
    first = ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    second = ensure_virtual_network(store, UID_TWO, "10.0.0.0/16")
    namespace = first["namespace_name"]
    host_link = first["uplink"]["host_interface"]
    peer_link = second["uplink"]["host_interface"]
    firewall_cleanup = Mock(return_value=False)
    state = {
        "namespace_deleted": False,
        "host_link_probed": True,
        "host_link_listed": host_link_remains,
        "link_delete_attempted": False,
    }

    def run(command, check=True):
        rc, stdout = 0, ""
        if command == ["ip", "-j", "-d", "link", "show", "dev", host_link]:
            if not state["host_link_probed"]:
                return subprocess.CompletedProcess(command, 1, stdout="", stderr="")
            stdout = json.dumps([{
                "ifname": host_link, "flags": [], "ifalias": f"osac-vn:{UID_ONE}",
                "linkinfo": {"info_kind": "veth"},
            }])
        elif command == ["ip", "netns", "exec", namespace, "true"]:
            rc = int(state["namespace_deleted"])
        elif command == ["ip", "netns", "delete", namespace]:
            state["namespace_deleted"] = True
        elif command == ["ip", "-o", "link", "show", "dev", host_link]:
            assert state["namespace_deleted"]
            rc = int(not state["host_link_probed"])
        elif command == ["ip", "link", "delete", "dev", host_link]:
            assert state["host_link_probed"]
            state["link_delete_attempted"] = True
            rc = 1
        elif command == ["ip", "netns", "list"]:
            assert state["namespace_deleted"]
            stdout = f'{second["namespace_name"]}\n'
        elif command == ["ip", "-j", "link", "show"]:
            assert state["link_delete_attempted"]
            interfaces = [peer_link] + ([host_link] if state["host_link_listed"] else [])
            stdout = json.dumps([{"ifname": name} for name in interfaces])
        else:
            pytest.fail(f"unexpected command: {command}")
        if check and rc:
            raise agentless_net_network.NetworkCommandError("test link delete failed")
        return subprocess.CompletedProcess(command, rc, stdout=stdout, stderr="")

    # agentless_net_state imports both modules' names by value, so both command
    # bindings must stay mocked: neither attempt may shell out to the real ip.
    package_network = importlib.import_module(
        "ansible_collections.osac.templates.plugins.module_utils.agentless_net_network"
    )
    monkeypatch.setattr(package_network, "run_command", run)
    monkeypatch.setattr(agentless_net_state, "run_command", run)
    monkeypatch.setattr(agentless_net_state, "_remove_host_forwarding_isolation", firewall_cleanup)

    if host_link_remains:
        with pytest.raises(agentless_net_state.RetryableStateError, match="host uplink"):
            delete_virtual_network(store, UID_ONE)
        assert get_virtual_network(store, UID_ONE) == first
        firewall_cleanup.assert_not_called()

        # The peer disappears before the retry, so the next attempt converges
        # instead of failing forever.
        state["host_link_probed"] = False
        state["host_link_listed"] = False
        assert delete_virtual_network(store, UID_ONE) is True
        assert get_virtual_network(store, UID_ONE) is None
    else:
        assert delete_virtual_network(store, UID_ONE) is True
        assert get_virtual_network(store, UID_ONE) is None

    firewall_cleanup.assert_called_once_with(remaining_virtual_network=True)
    assert get_virtual_network(store, UID_TWO) == second


def test_delete_cleans_deterministic_residue_even_when_state_entry_is_absent(
    tmp_path, monkeypatch
):
    store = store_for(tmp_path)
    observed = []

    def cleanup_residue(entry, **kwargs):
        assert entry["uid"] == UID_THREE
        assert kwargs["require_alias"] is True
        assert_store_lock_is_free(store)
        observed.append(entry)
        return True

    monkeypatch.setattr(agentless_net_state, "delete_virtual_network", cleanup_residue)
    assert delete_virtual_network(store, UID_THREE) is True
    assert len(observed) == 1
    assert store.path.exists()
    with sqlite3.connect(store.path) as connection:
        assert connection.execute(
            "SELECT tenant_id FROM deleted_resources WHERE kind = 'VirtualNetwork' AND uid = ?",
            (UID_THREE,),
        ).fetchone() == (TENANT_ONE,)


def test_absent_state_entry_without_provider_residue_is_idempotent(tmp_path, monkeypatch):
    store = store_for(tmp_path)
    monkeypatch.setattr(agentless_net_state, "delete_virtual_network", lambda *args, **kwargs: False)

    assert delete_virtual_network(store, UID_THREE) is False


def test_unknown_database_schema_fails_before_provider_cleanup(tmp_path, monkeypatch):
    store = store_for(tmp_path)
    ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    with sqlite3.connect(store.path) as connection:
        connection.execute("PRAGMA user_version = 99")
    cleanup_called = False

    def cleanup(entry, **kwargs):
        nonlocal cleanup_called
        cleanup_called = True
        return True

    monkeypatch.setattr(agentless_net_state, "delete_virtual_network", cleanup)
    with pytest.raises(StateCorrupt, match="unsupported state schema: 99"):
        delete_virtual_network(store, UID_ONE)
    assert cleanup_called is False


def test_state_database_rejects_unsafe_mode_and_corrupt_payload(tmp_path):
    store = store_for(tmp_path)
    ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    store.path.chmod(0o644)
    with pytest.raises(StateCorrupt, match="unsafe owner or mode"):
        get_virtual_network(store, UID_ONE)

    store.path.chmod(0o600)
    with sqlite3.connect(store.path) as connection:
        connection.execute("UPDATE virtual_networks SET payload = ? WHERE uid = ?", ("{", UID_ONE))
    with pytest.raises(StateCorrupt, match="malformed VirtualNetwork state payload"):
        get_virtual_network(store, UID_ONE)


def test_corrupt_unrelated_payload_fails_closed_on_every_state_open(tmp_path):
    store = store_for(tmp_path)
    ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    ensure_virtual_network(store, UID_TWO, "10.0.0.0/16")
    with sqlite3.connect(store.path) as connection:
        connection.execute(
            "UPDATE virtual_networks SET payload = ? WHERE uid = ?",
            ("{", UID_TWO),
        )

    with pytest.raises(StateCorrupt, match="malformed VirtualNetwork state payload"):
        store.get_virtual_network(UID_ONE, TENANT_ONE)


def test_small_virtual_network_allocates_transit_outside_its_cidr(tmp_path):
    entry = ensure_virtual_network(store_for(tmp_path), UID_ONE, "10.0.0.0/32")
    transit = ipaddress.ip_network(entry["transit"]["cidr"])
    assert transit.subnet_of(ipaddress.ip_network(TRANSIT_POOL))
    assert not transit.overlaps(ipaddress.ip_network("10.0.0.0/32"))
    assert entry["transit"]["host_ip"] == f"{transit.network_address}/31"
    assert entry["transit"]["namespace_ip"] == f"{transit.network_address + 1}/31"


def test_transit_pool_is_required_and_never_falls_back_to_the_virtual_network(tmp_path):
    store = store_for(tmp_path)
    with pytest.raises(StateError, match="transit pool CIDR is required"):
        ensure_virtual_network(store, UID_ONE, "10.0.0.0/16", transit_pool="")
    assert not store.path.exists()


def test_transit_pool_must_be_canonical_and_large_enough(tmp_path):
    store = store_for(tmp_path)
    with pytest.raises(StateError, match="transit pool CIDR is invalid"):
        ensure_virtual_network(store, UID_ONE, "10.0.0.0/16", transit_pool="100.64.0.1/16")
    with pytest.raises(StateError, match="must be /19 or shorter"):
        ensure_virtual_network(store, UID_ONE, "10.0.0.0/16", transit_pool="100.64.0.0/20")
    assert not store.path.exists()


def test_transit_pool_must_not_overlap_the_virtual_network(tmp_path):
    store = store_for(tmp_path)
    with pytest.raises(StateError, match="transit pool overlaps the VirtualNetwork CIDR"):
        ensure_virtual_network(store, UID_ONE, "100.64.0.0/16", transit_pool="100.64.0.0/16")
    assert not store.path.exists()


def test_saved_transit_outside_the_configured_pool_is_rejected(tmp_path):
    store = store_for(tmp_path)
    entry = ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    with pytest.raises(StateError, match="outside the AgentlessNet transit pool"):
        ensure_virtual_network(store, UID_ONE, "10.0.0.0/16", transit_pool="198.18.0.0/16")
    assert get_virtual_network(store, UID_ONE) == entry


def test_schema_rejects_non_slash_31_transit_and_noncanonical_cidr(tmp_path):
    store = store_for(tmp_path)
    entry = ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    entry["transit"] = {
        "cidr": "10.0.0.0/30",
        "namespace_ip": "10.0.0.1/30",
        "host_ip": "10.0.0.0/30",
        "gateway": "10.0.0.0",
    }
    with sqlite3.connect(store.path) as connection:
        connection.execute(
            "UPDATE virtual_networks SET payload = ? WHERE uid = ?",
            (json.dumps(entry), UID_ONE),
        )
    with pytest.raises(StateCorrupt, match="transit CIDR must be an IPv4 /31"):
        get_virtual_network(store, UID_ONE)

    entry["transit"] = {
        "cidr": "10.0.0.0/31",
        "namespace_ip": "10.0.0.1/31",
        "host_ip": "10.0.0.0/31",
        "gateway": "10.0.0.0",
    }
    entry["virtual_network_cidr"] = "10.0.0.0/016"
    with sqlite3.connect(store.path) as connection:
        connection.execute(
            "UPDATE virtual_networks SET payload = ?, transit_cidr = ?, transit_start = ? WHERE uid = ?",
            (
                json.dumps(entry),
                entry["transit"]["cidr"],
                int(ipaddress.ip_network(entry["transit"]["cidr"]).network_address),
                UID_ONE,
            ),
        )
    with pytest.raises(StateCorrupt, match="VirtualNetwork CIDR must be canonical"):
        get_virtual_network(store, UID_ONE)


def test_state_database_uses_current_schema_v1_and_preserves_uid_and_transit_indexes(tmp_path):
    store = store_for(tmp_path)
    first = ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    second = ensure_virtual_network(store, UID_TWO, "10.0.0.0/16")

    with sqlite3.connect(store.path) as connection:
        assert connection.execute("PRAGMA user_version").fetchone()[0] == 1
        assert connection.execute(
            "SELECT key, value FROM state_metadata"
        ).fetchall() == [("contract", "network-manager-api-id-v1")]
        assert {
            row[0]
            for row in connection.execute(
                "SELECT name FROM sqlite_master WHERE type = 'table'"
            )
        } == {
            "virtual_networks",
            "subnets",
            "external_ip_pools",
            "external_ips",
            "attachments",
            "nat_gateways",
            "network_attachments",
            "network_attachment_ports",
            "deleted_resources",
            "state_metadata",
        }
        assert connection.execute("SELECT count(*) FROM virtual_networks").fetchone()[0] == 2
        with pytest.raises(sqlite3.IntegrityError):
            connection.execute("INSERT INTO virtual_networks VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)",
                               store._row_for_entry(first))
        with pytest.raises(sqlite3.IntegrityError):
            connection.execute("UPDATE virtual_networks SET transit_start = ? WHERE uid = ?",
                               (int(ipaddress.ip_network(first["transit"]["cidr"]).network_address), UID_TWO))

    reopened = StateStore(store.path)
    assert get_virtual_network(reopened, UID_ONE) == first
    assert get_virtual_network(reopened, UID_TWO) == second


def test_incomplete_schema_v1_fails_closed_without_modification(tmp_path):
    store = store_for(tmp_path)
    original = ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    with sqlite3.connect(store.path) as connection:
        connection.execute("DROP TABLE IF EXISTS external_ips")
        connection.execute("DROP TABLE IF EXISTS external_ip_pools")
        connection.execute("DROP TABLE IF EXISTS attachments")
        connection.execute("DROP TABLE IF EXISTS nat_gateways")
        connection.execute("DROP TABLE IF EXISTS network_attachments")
        connection.execute("DROP TABLE IF EXISTS network_attachment_ports")
        connection.execute("DROP TABLE IF EXISTS deleted_resources")
        connection.execute("DROP TABLE IF EXISTS state_metadata")
        connection.execute("DROP TABLE subnets")
        connection.execute("PRAGMA user_version = 1")
    original_database = store.path.read_bytes()

    with pytest.raises(StateCorrupt, match="incompatible layout"):
        store.get_virtual_network(UID_ONE, TENANT_ONE, check_mode=True)
    with pytest.raises(StateCorrupt, match="incompatible layout"):
        store.get_virtual_network(UID_ONE, TENANT_ONE)

    assert store.path.read_bytes() == original_database
    assert original["uid"] == UID_ONE


def test_state_contract_marker_mismatch_fails_without_modification(tmp_path):
    store = store_for(tmp_path)
    ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    with sqlite3.connect(store.path) as connection:
        connection.execute(
            "UPDATE state_metadata SET value = ? WHERE key = 'contract'",
            ("uid-owned-v1",),
        )
    original_database = store.path.read_bytes()

    with pytest.raises(StateCorrupt, match="incompatible ownership contract"):
        store.get_virtual_network(UID_ONE, TENANT_ONE)

    assert store.path.read_bytes() == original_database


def test_missing_state_index_fails_closed_without_repair(tmp_path):
    store = store_for(tmp_path)
    register_external_ip_pool(store)
    with sqlite3.connect(store.path) as connection:
        connection.execute("DROP INDEX external_ips_by_pool")
    original_database = store.path.read_bytes()

    with pytest.raises(StateCorrupt, match="ExternalIP pool index is invalid"):
        store.ensure_external_ip_pool(
            POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv4", [POOL_CIDR]
        )

    assert store.path.read_bytes() == original_database


@pytest.mark.parametrize("check_mode", [False, True], ids=["normal", "check-mode"])
def test_previous_v1_schema_is_rejected_without_adoption(tmp_path, check_mode):
    store = store_for(tmp_path)
    original, _ = store.ensure_external_ip_pool(
        POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv4", [POOL_CIDR]
    )
    with sqlite3.connect(store.path) as connection:
        connection.execute("DROP TABLE attachments")
        connection.execute("DROP TABLE nat_gateways")
        connection.execute("PRAGMA user_version = 1")

    original_database = store.path.read_bytes()
    with pytest.raises(StateCorrupt, match="incompatible layout"):
        store.ensure_external_ip_pool(
            POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv4", [POOL_CIDR],
            check_mode=check_mode,
        )
    assert store.path.read_bytes() == original_database
    with sqlite3.connect(store.path) as connection:
        assert connection.execute("PRAGMA user_version").fetchone()[0] == 1
        assert connection.execute("SELECT count(*) FROM external_ip_pools").fetchone() == (1,)


@pytest.mark.parametrize("check_mode", [False, True], ids=["normal", "check-mode"])
def test_old_attachment_schema_is_rejected_without_adoption(tmp_path, check_mode):
    store = store_for(tmp_path)
    original, _ = register_external_ip_pool(store)
    with sqlite3.connect(store.path) as connection:
        connection.execute("DROP TABLE nat_gateways")
        connection.execute("PRAGMA user_version = 1")

    original_database = store.path.read_bytes()
    with pytest.raises(StateCorrupt, match="incompatible layout"):
        store.ensure_external_ip_pool(
            POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv4", [POOL_CIDR],
            check_mode=check_mode,
        )
    assert store.path.read_bytes() == original_database
    with sqlite3.connect(store.path) as connection:
        assert connection.execute("PRAGMA user_version").fetchone()[0] == 1


def test_invalid_previous_v1_schema_is_rejected_without_modification(tmp_path):
    store = store_for(tmp_path)
    store.ensure_external_ip_pool(
        POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv4", [POOL_CIDR]
    )
    with sqlite3.connect(store.path) as connection:
        connection.execute("DROP TABLE attachments")
        connection.execute("DROP TABLE nat_gateways")
        connection.execute("ALTER TABLE external_ip_pools ADD COLUMN unexpected TEXT")
        connection.execute("PRAGMA user_version = 1")
    original_database = store.path.read_bytes()

    with pytest.raises(StateCorrupt, match="incompatible layout"):
        store.ensure_external_ip_pool(
            POOL_UID,
            POOL_FULFILLMENT_ID,
            "shared",
            "IPv4",
            [POOL_CIDR],
            check_mode=True,
        )

    assert store.path.read_bytes() == original_database


def test_schema_v2_fails_closed_without_downgrade_or_modification(tmp_path):
    store = store_for(tmp_path)
    original = ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    with sqlite3.connect(store.path) as connection:
        connection.execute("PRAGMA user_version = 2")

    with pytest.raises(StateCorrupt, match="unsupported state schema: 2"):
        get_virtual_network(store, UID_ONE)

    with sqlite3.connect(store.path) as connection:
        assert connection.execute("PRAGMA user_version").fetchone()[0] == 2
        assert connection.execute("SELECT count(*) FROM virtual_networks").fetchone()[0] == 1
        assert connection.execute("SELECT count(*) FROM subnets").fetchone()[0] == 0
    assert original["uid"] == UID_ONE


def test_external_ip_pool_registers_identity_in_current_schema_v1(tmp_path):
    store = store_for(tmp_path)

    pool, changed = store.ensure_external_ip_pool(
        POOL_UID,
        POOL_FULFILLMENT_ID,
        "shared",
        "IPv4",
        [POOL_CIDR],
    )

    assert changed is True
    assert pool == {
        "uid": POOL_UID,
        "fulfillment_id": POOL_FULFILLMENT_ID,
        "tenant_id": "shared",
        "ip_family": "IPv4",
        "ipv4_cidr": POOL_CIDR,
    }
    with sqlite3.connect(store.path) as connection:
        assert connection.execute("PRAGMA user_version").fetchone()[0] == 1
        assert connection.execute(
            "SELECT uid, fulfillment_id, tenant_id, ip_family, ipv4_cidr "
            "FROM external_ip_pools"
        ).fetchall() == [
            (POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv4", POOL_CIDR)
        ]
        assert {
            row[0]
            for row in connection.execute(
                "SELECT name FROM sqlite_master WHERE type = 'table'"
            )
        } == {
            "virtual_networks",
            "subnets",
            "external_ip_pools",
            "external_ips",
            "attachments",
            "nat_gateways",
            "network_attachments",
            "network_attachment_ports",
            "deleted_resources",
            "state_metadata",
        }


def test_external_ip_pool_registration_retry_preserves_saved_identity(tmp_path):
    store = store_for(tmp_path)
    first, first_changed = store.ensure_external_ip_pool(
        POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv4", [POOL_CIDR]
    )

    retry, retry_changed = store.ensure_external_ip_pool(
        POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv4", [POOL_CIDR]
    )

    assert first_changed is True
    assert retry_changed is False
    assert retry == first
    with sqlite3.connect(store.path) as connection:
        assert connection.execute(
            "SELECT count(*) FROM external_ip_pools"
        ).fetchone() == (1,)


def test_external_ip_pool_schema_has_required_identity_uniqueness(tmp_path):
    store = store_for(tmp_path)
    store.ensure_external_ip_pool(
        POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv4", [POOL_CIDR]
    )

    with sqlite3.connect(store.path) as connection:
        columns = {
            row[1]: row for row in connection.execute("PRAGMA table_info(external_ip_pools)")
        }
        unique_columns = set()
        for index_row in connection.execute("PRAGMA index_list(external_ip_pools)"):
            if not index_row[2] or index_row[4]:
                continue
            quoted_index = "'" + index_row[1].replace("'", "''") + "'"
            index_info = connection.execute(
                f"PRAGMA index_info({quoted_index})"
            ).fetchall()
            if len(index_info) == 1:
                unique_columns.add(index_info[0][2])

        assert set(columns) == {
            "uid",
            "fulfillment_id",
            "tenant_id",
            "ip_family",
            "ipv4_cidr",
        }
        assert all(row[2].upper() == "TEXT" and row[3] == 1 for row in columns.values())
        assert unique_columns == {"uid", "fulfillment_id"}

        connection.execute("BEGIN")
        with pytest.raises(sqlite3.IntegrityError):
            connection.execute(
                "INSERT INTO external_ip_pools "
                "(uid, fulfillment_id, tenant_id, ip_family, ipv4_cidr) "
                "VALUES (?, ?, ?, ?, ?)",
                (
                    UID_TWO,
                    POOL_FULFILLMENT_ID,
                    "shared",
                    "IPv4",
                    "203.0.113.0/24",
                ),
            )
        connection.rollback()


def test_malformed_saved_external_ip_pool_is_not_repaired(tmp_path):
    store = store_for(tmp_path)
    store.ensure_external_ip_pool(
        POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv4", [POOL_CIDR]
    )
    with sqlite3.connect(store.path) as connection:
        connection.execute(
            "UPDATE external_ip_pools SET ipv4_cidr = ? WHERE uid = ?",
            ("198.51.100.1/24", POOL_UID),
        )

    with pytest.raises(StateCorrupt, match="malformed ExternalIPPool state"):
        store.ensure_external_ip_pool(
            POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv4", [POOL_CIDR]
        )

    with sqlite3.connect(store.path) as connection:
        assert connection.execute(
            "SELECT ipv4_cidr FROM external_ip_pools WHERE uid = ?", (POOL_UID,)
        ).fetchone() == ("198.51.100.1/24",)


@pytest.mark.parametrize(
    ("uid", "fulfillment_id", "tenant_id", "ip_family", "cidrs"),
    [
        ("not-a-uuid", POOL_FULFILLMENT_ID, "shared", "IPv4", [POOL_CIDR]),
        ("AAAAAAAA-1111-4111-8111-111111111111", POOL_FULFILLMENT_ID, "shared", "IPv4", [POOL_CIDR]),
        (POOL_UID, "not-a-uuid", "shared", "IPv4", [POOL_CIDR]),
        (POOL_UID, "AAAAAAAA-1111-4111-8111-111111111111", "shared", "IPv4", [POOL_CIDR]),
        (POOL_UID, POOL_FULFILLMENT_ID, "", "IPv4", [POOL_CIDR]),
        (POOL_UID, POOL_FULFILLMENT_ID, " tenant-one ", "IPv4", [POOL_CIDR]),
        (POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv6", [POOL_CIDR]),
        (POOL_UID, POOL_FULFILLMENT_ID, "shared", "IP_FAMILY_IPV4", [POOL_CIDR]),
        (POOL_UID, POOL_FULFILLMENT_ID, "shared", "", [POOL_CIDR]),
        (POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv4", []),
        (POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv4", [POOL_CIDR, "203.0.113.0/24"]),
        (POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv4", "198.51.100.0/24"),
        (POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv4", [None]),
        (POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv4", ["198.51.100.1/24"]),
        (POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv4", ["198.51.100.0/024"]),
        (POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv4", ["198.51.100.0/24 "]),
        (POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv4", ["2001:db8::/64"]),
    ],
)
def test_invalid_external_ip_pool_identity_or_cidr_creates_no_state(
    tmp_path, uid, fulfillment_id, tenant_id, ip_family, cidrs
):
    store = store_for(tmp_path)

    with pytest.raises(StateError):
        store.ensure_external_ip_pool(uid, fulfillment_id, tenant_id, ip_family, cidrs)

    assert not store.path.exists()


@pytest.mark.parametrize(
    ("fulfillment_id", "tenant_id", "cidrs"),
    [
        ("77777777-7777-4777-8777-777777777777", "shared", [POOL_CIDR]),
        (POOL_FULFILLMENT_ID, TENANT_TWO, [POOL_CIDR]),
        (POOL_FULFILLMENT_ID, "shared", ["203.0.113.0/24"]),
    ],
)
def test_conflicting_external_ip_pool_retry_never_overwrites_saved_identity(
    tmp_path, fulfillment_id, tenant_id, cidrs
):
    store = store_for(tmp_path)
    original, _ = store.ensure_external_ip_pool(
        POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv4", [POOL_CIDR]
    )

    with pytest.raises(StateError):
        store.ensure_external_ip_pool(POOL_UID, fulfillment_id, tenant_id, "IPv4", cidrs)

    with sqlite3.connect(store.path) as connection:
        assert connection.execute(
            "SELECT uid, fulfillment_id, tenant_id, ip_family, ipv4_cidr "
            "FROM external_ip_pools"
        ).fetchall() == [
            (
                original["uid"],
                original["fulfillment_id"],
                original["tenant_id"],
                original["ip_family"],
                original["ipv4_cidr"],
            )
        ]


def test_invalid_external_ip_pool_retry_does_not_change_existing_state(tmp_path):
    store = store_for(tmp_path)
    original, _ = store.ensure_external_ip_pool(
        POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv4", [POOL_CIDR]
    )

    with pytest.raises(StateError):
        store.ensure_external_ip_pool(
            POOL_UID,
            POOL_FULFILLMENT_ID,
            "shared",
            "IPv4",
            ["198.51.100.1/24"],
        )

    with sqlite3.connect(store.path) as connection:
        assert connection.execute(
            "SELECT uid, fulfillment_id, tenant_id, ip_family, ipv4_cidr "
            "FROM external_ip_pools"
        ).fetchall() == [
            (
                original["uid"],
                original["fulfillment_id"],
                original["tenant_id"],
                original["ip_family"],
                original["ipv4_cidr"],
            )
        ]


def test_external_ip_pool_fulfillment_identity_is_unique(tmp_path):
    store = store_for(tmp_path)
    store.ensure_external_ip_pool(
        POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv4", [POOL_CIDR]
    )

    with pytest.raises(StateError, match="Fulfillment identity is already registered"):
        store.ensure_external_ip_pool(
            UID_TWO, POOL_FULFILLMENT_ID, "shared", "IPv4", ["203.0.113.0/24"]
        )

    with sqlite3.connect(store.path) as connection:
        assert connection.execute(
            "SELECT uid, fulfillment_id FROM external_ip_pools"
        ).fetchall() == [(POOL_UID, POOL_FULFILLMENT_ID)]


def test_external_ip_pool_check_mode_reads_without_creating_state(tmp_path):
    store = store_for(tmp_path)

    pool, changed = store.ensure_external_ip_pool(
        POOL_UID,
        POOL_FULFILLMENT_ID,
        "shared",
        "IPv4",
        [POOL_CIDR],
        check_mode=True,
    )

    assert pool["uid"] == POOL_UID
    assert changed is True
    assert not store.path.exists()
    assert list(tmp_path.iterdir()) == []
    assert store.delete_external_ip_pool(
        POOL_UID,
        POOL_FULFILLMENT_ID,
        "shared",
        "IPv4",
        [POOL_CIDR],
        check_mode=True,
    ) == (None, False)
    assert list(tmp_path.iterdir()) == []


def test_external_ip_pool_check_mode_preserves_existing_identity(tmp_path):
    store = store_for(tmp_path)
    original, _ = store.ensure_external_ip_pool(
        POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv4", [POOL_CIDR]
    )

    pool, changed = store.ensure_external_ip_pool(
        POOL_UID,
        POOL_FULFILLMENT_ID,
        "shared",
        "IPv4",
        [POOL_CIDR],
        check_mode=True,
    )

    assert pool == original
    assert changed is False
    with sqlite3.connect(store.path) as connection:
        assert connection.execute("PRAGMA user_version").fetchone()[0] == 1
        assert connection.execute("SELECT count(*) FROM external_ip_pools").fetchone() == (1,)


def test_external_ip_pool_delete_validates_identity_and_is_idempotent(tmp_path):
    store = store_for(tmp_path)
    primary, _ = store.ensure_external_ip_pool(
        POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv4", [POOL_CIDR]
    )
    peer, _ = store.ensure_external_ip_pool(
        "66666666-6666-4666-8666-666666666666",
        "77777777-7777-4777-8777-777777777777",
        "shared",
        "IPv4",
        ["203.0.113.0/24"],
    )
    with pytest.raises(StateError, match="shared global marker"):
        store.delete_external_ip_pool(
            POOL_UID, POOL_FULFILLMENT_ID, TENANT_TWO, "IPv4", [POOL_CIDR]
        )

    assert store.delete_external_ip_pool(
        POOL_UID,
        POOL_FULFILLMENT_ID,
        "shared",
        "IPv4",
        [POOL_CIDR],
        check_mode=True,
    ) == (primary, True)

    with sqlite3.connect(store.path) as connection:
        assert connection.execute(
            "SELECT uid FROM external_ip_pools WHERE uid = ?", (POOL_UID,)
        ).fetchone() == (POOL_UID,)
        assert connection.execute(
            "SELECT uid FROM external_ip_pools WHERE uid = ?", (peer["uid"],)
        ).fetchone() == (peer["uid"],)

    assert store.delete_external_ip_pool(
        POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv4", [POOL_CIDR]
    ) == (primary, True)
    assert store.delete_external_ip_pool(
        POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv4", [POOL_CIDR]
    ) == (None, False)
    assert store.delete_external_ip_pool(
        peer["uid"], peer["fulfillment_id"], peer["tenant_id"], "IPv4", [peer["ipv4_cidr"]]
    ) == (peer, True)


def test_external_ip_pool_delete_tombstones_an_absent_database(tmp_path):
    store = store_for(tmp_path)

    assert store.delete_external_ip_pool(
        POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv4", [POOL_CIDR]
    ) == (None, False)
    assert store.path.exists()
    with sqlite3.connect(store.path) as connection:
        assert connection.execute(
            "SELECT kind, uid, tenant_id FROM deleted_resources"
        ).fetchall() == [("ExternalIPPool", POOL_UID, "shared")]
    with pytest.raises(StateError, match="cannot be recreated"):
        store.ensure_external_ip_pool(
            POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv4", [POOL_CIDR]
        )


def test_external_ip_pool_simultaneous_retry_creates_one_row(tmp_path):
    store = store_for(tmp_path)
    start = threading.Barrier(2)

    def register():
        start.wait(timeout=5)
        return store.ensure_external_ip_pool(
            POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv4", [POOL_CIDR]
        )

    with ThreadPoolExecutor(max_workers=2) as executor:
        futures = [executor.submit(register) for _ in range(2)]
        results = [future.result(timeout=10) for future in futures]

    assert sorted(changed for _, changed in results) == [False, True]
    with sqlite3.connect(store.path) as connection:
        assert connection.execute(
            "SELECT count(*) FROM external_ip_pools"
        ).fetchone() == (1,)


def test_subnet_lifecycle_stays_functional_at_schema_v1(tmp_path, monkeypatch):
    store = store_for(tmp_path)
    ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    subnet, _ = reserve_subnet(store, uid=UID_TWO)

    assert store.get_subnet(UID_TWO, TENANT_ONE) == subnet
    with sqlite3.connect(store.path) as connection:
        assert connection.execute("PRAGMA user_version").fetchone()[0] == 1
        assert connection.execute(
            "SELECT count(*) FROM subnets WHERE uid = ?", (UID_TWO,)
        ).fetchone() == (1,)

    monkeypatch.setattr(agentless_net_state, "prepare_subnet_delete_data_plane", lambda *args: False)
    deleting, changed = store.prepare_delete_subnet(
        UID_TWO, TENANT_ONE, UID_ONE, "systemd"
    )
    assert changed is True
    assert deleting["phase"] == "deleting"
    with pytest.raises(StateError, match="saved Subnets remain"):
        delete_virtual_network(store, UID_ONE)


def test_query_dhcp_lease_returns_matching_ready_subnet_lease_without_writes(
    tmp_path, monkeypatch
):
    store, attachment = prepare_network_attachment_state(tmp_path, monkeypatch)
    lease_root = tmp_path / "dhcp"
    lease_dir = lease_root / UID_ONE
    lease_dir.mkdir(parents=True, mode=0o700)
    lease_dir.chmod(0o700)
    marker = lease_dir / ".initialized"
    marker.write_text("initialized\n")
    marker.chmod(0o600)
    lease_file = lease_dir / "dnsmasq.leases"
    lease_file.write_bytes(
        b"200 aa:bb:cc:dd:ee:ff 10.0.1.2 client-a *\n"
        b"200 02:00:00:00:00:02 10.0.2.22 client-b *\n"
    )
    lease_file.chmod(0o600)
    monkeypatch.setattr(
        agentless_net_state,
        "dhcp_lease_path",
        lambda uid: lease_root / uid / "dnsmasq.leases",
    )
    database_before = store.path.read_bytes()
    lease_before = lease_file.read_bytes()

    result = store.query_dhcp_lease(NETWORK_ATTACHMENT_ID, TENANT_ONE, now=100)

    assert result == {
        "ip_address": attachment["address"],
        "mac_address": "aa:bb:cc:dd:ee:ff",
    }
    assert store.path.read_bytes() == database_before
    assert lease_file.read_bytes() == lease_before


def test_query_dhcp_lease_returns_none_for_missing_attachment_or_match(
    tmp_path, monkeypatch
):
    store = store_for(tmp_path)
    assert store.query_dhcp_lease(NETWORK_ATTACHMENT_ID, TENANT_ONE) is None

    store, _ = prepare_network_attachment_state(tmp_path, monkeypatch)
    lease_root = tmp_path / "dhcp"
    lease_dir = lease_root / UID_ONE
    lease_dir.mkdir(parents=True, mode=0o700)
    lease_dir.chmod(0o700)
    (lease_dir / ".initialized").write_text("initialized\n")
    (lease_dir / ".initialized").chmod(0o600)
    lease_file = lease_dir / "dnsmasq.leases"
    lease_file.write_bytes(b"200 02:00:00:00:00:02 10.0.1.2 client-b *\n")
    lease_file.chmod(0o600)
    monkeypatch.setattr(
        agentless_net_state,
        "dhcp_lease_path",
        lambda uid: lease_root / uid / "dnsmasq.leases",
    )

    assert store.query_dhcp_lease(NETWORK_ATTACHMENT_ID, TENANT_ONE, now=100) is None


def test_query_dhcp_lease_rejects_wrong_tenant_and_non_ready_subnet(
    tmp_path, monkeypatch
):
    store, _ = prepare_network_attachment_state(tmp_path, monkeypatch, ready=False)

    with pytest.raises(StateError, match="tenant"):
        store.query_dhcp_lease(NETWORK_ATTACHMENT_ID, TENANT_TWO)
    with pytest.raises(StateError, match="ready NetworkAttachment"):
        store.query_dhcp_lease(NETWORK_ATTACHMENT_ID, TENANT_ONE)


def test_query_dhcp_lease_rejects_missing_initialized_lease_file(tmp_path, monkeypatch):
    store, _ = prepare_network_attachment_state(tmp_path, monkeypatch)
    monkeypatch.setattr(
        agentless_net_state,
        "dhcp_lease_path",
        lambda uid: tmp_path / "dhcp" / uid / "dnsmasq.leases",
    )

    with pytest.raises(agentless_net_state.SubnetProviderError, match="lease directory"):
        store.query_dhcp_lease(NETWORK_ATTACHMENT_ID, TENANT_ONE)


def test_network_attachment_uses_disjoint_physical_ranges_and_claims_ports(
    tmp_path, monkeypatch
):
    store = store_for(tmp_path)
    ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    subnet, _ = reserve_subnet(
        store,
        uid=UID_TWO,
        cidr="10.0.1.0/24",
        physical_ranges=["10.0.1.8/30", "10.0.1.0/30"],
    )
    mark_subnet_ready(store, subnet)
    monkeypatch.setattr(
        agentless_net_state,
        "preflight_dhcp_supervisor",
        lambda _uid: "systemd",
    )
    monkeypatch.setattr(
        agentless_net_state,
        "reconcile_virtual_network_dhcp",
        lambda *_args, **_kwargs: False,
    )

    def prepare(uid, mac, port):
        return store.prepare_network_attachment(
            uid,
            TENANT_ONE,
            UID_ONE,
            UID_TWO,
            "bmi-01.example.test",
            "eno1",
            mac,
            [{
                "switch_name": "leaf-1",
                "port_name": port,
                "selected": True,
                "fabric": True,
            }],
            "systemd",
        )

    first, _, _ = prepare(
        NETWORK_ATTACHMENT_ID, "aa:bb:cc:dd:ee:ff", "swp1"
    )
    second_id = "ffffffff-ffff-4fff-8fff-ffffffffffff"
    second, _, _ = prepare(second_id, "aa:bb:cc:dd:ee:11", "swp2")

    assert first["address"] == "10.0.1.2"
    assert second["address"] == "10.0.1.9"
    assert first["uid"] == NETWORK_ATTACHMENT_ID
    with sqlite3.connect(store.path) as connection:
        assert connection.execute(
            "SELECT uid, address FROM network_attachments ORDER BY uid"
        ).fetchall() == sorted(
            [(NETWORK_ATTACHMENT_ID, "10.0.1.2"), (second_id, "10.0.1.9")]
        )
        assert connection.execute(
            "SELECT switch_name, port_name, attachment_uid "
            "FROM network_attachment_ports ORDER BY port_name"
        ).fetchall() == [
            ("leaf-1", "swp1", NETWORK_ATTACHMENT_ID),
            ("leaf-1", "swp2", second_id),
        ]

    third, _, _ = prepare(
        "88888888-8888-4888-8888-888888888888",
        "aa:bb:cc:dd:ee:22",
        "swp3",
    )
    assert third["address"] == "10.0.1.10"
    with pytest.raises(StateError, match="range is exhausted"):
        prepare("99999999-9999-4999-8999-999999999999", "aa:bb:cc:dd:ee:33", "swp4")
    with sqlite3.connect(store.path) as connection:
        assert connection.execute("SELECT count(*) FROM network_attachments").fetchone() == (3,)


def test_empty_physical_ipam_has_no_dhcp_scope_and_rejects_attachment(
    tmp_path, monkeypatch
):
    store = store_for(tmp_path)
    parent = ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    subnet, _ = reserve_subnet(
        store, uid=UID_TWO, cidr="10.0.1.0/24", physical_ranges=[]
    )
    mark_subnet_ready(store, subnet)
    rendered = agentless_net_subnet._render_dhcp_config(
        parent,
        [subnet],
        [],
        {"leases": tmp_path / "leases", "pid": tmp_path / "pid"},
    ).decode()
    assert "interface=" not in rendered
    assert "dhcp-range=" not in rendered

    with pytest.raises(StateError, match="no physical IPv4 address range"):
        store.prepare_network_attachment(
            NETWORK_ATTACHMENT_ID,
            TENANT_ONE,
            UID_ONE,
            UID_TWO,
            "bmi-01.example.test",
            "eno1",
            "aa:bb:cc:dd:ee:ff",
            [{
                "switch_name": "leaf-1",
                "port_name": "swp1",
                "selected": True,
                "fabric": True,
            }],
        )
    with sqlite3.connect(store.path) as connection:
        assert connection.execute("SELECT count(*) FROM network_attachments").fetchone() == (0,)
        assert connection.execute("SELECT count(*) FROM network_attachment_ports").fetchone() == (0,)


def test_network_attachment_check_mode_does_not_change_state_or_reconcile_dhcp(
    tmp_path, monkeypatch
):
    store, attachment = prepare_network_attachment_state(
        tmp_path, monkeypatch, ready=False
    )
    database_before = store.path.read_bytes()
    monkeypatch.setattr(
        agentless_net_state,
        "preflight_dhcp_supervisor",
        lambda *_args, **_kwargs: pytest.fail("check mode must not preflight DHCP"),
    )
    monkeypatch.setattr(
        agentless_net_state,
        "reconcile_virtual_network_dhcp",
        lambda *_args, **_kwargs: pytest.fail("check mode must not reconcile DHCP"),
    )

    planned_ready, changed = store.mark_network_attachment_ready(
        NETWORK_ATTACHMENT_ID, TENANT_ONE, check_mode=True
    )
    assert planned_ready["phase"] == "ready"
    assert changed is True
    assert store.get_network_attachment(NETWORK_ATTACHMENT_ID, TENANT_ONE) == attachment

    planned_delete = store.begin_delete_network_attachment(
        NETWORK_ATTACHMENT_ID, TENANT_ONE, UID_ONE, check_mode=True
    )
    assert planned_delete["phase"] == "deleting"
    assert store.get_network_attachment(NETWORK_ATTACHMENT_ID, TENANT_ONE) == attachment

    planned_cleanup, state_changed, dhcp_changed = store.finish_delete_network_attachment(
        NETWORK_ATTACHMENT_ID, TENANT_ONE, check_mode=True
    )
    assert planned_cleanup["phase"] == "deleting"
    assert state_changed is True
    assert dhcp_changed is False
    assert store.get_network_attachment(NETWORK_ATTACHMENT_ID, TENANT_ONE) == attachment
    assert store.path.read_bytes() == database_before
    with sqlite3.connect(store.path) as connection:
        assert connection.execute(
            "SELECT count(*) FROM deleted_resources WHERE kind = 'NetworkAttachment'"
        ).fetchone() == (0,)


def test_mark_network_attachment_ready_reports_only_phase_transition(tmp_path, monkeypatch):
    store, _ = prepare_network_attachment_state(tmp_path, monkeypatch, ready=False)

    ready, changed = store.mark_network_attachment_ready(NETWORK_ATTACHMENT_ID, TENANT_ONE)
    retried, changed_again = store.mark_network_attachment_ready(
        NETWORK_ATTACHMENT_ID, TENANT_ONE
    )

    assert ready["phase"] == "ready"
    assert retried == ready
    assert changed is True
    assert changed_again is False


def test_mark_network_attachment_ready_check_mode_without_reservation_is_noop(tmp_path):
    store = store_for(tmp_path)
    ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    subnet, _ = reserve_subnet(store, uid=UID_TWO, cidr="10.0.1.0/24")
    mark_subnet_ready(store, subnet)
    database_before = store.path.read_bytes()

    entry, changed = store.mark_network_attachment_ready(
        NETWORK_ATTACHMENT_ID, TENANT_ONE, check_mode=True
    )

    assert entry is None
    assert changed is False
    assert store.path.read_bytes() == database_before


def test_network_attachment_delete_wins_and_retains_claims_until_cleanup(
    tmp_path, monkeypatch
):
    store, attachment = prepare_network_attachment_state(tmp_path, monkeypatch)
    deleting = store.begin_delete_network_attachment(
        NETWORK_ATTACHMENT_ID, TENANT_ONE, UID_ONE
    )
    assert deleting["phase"] == "deleting"
    with pytest.raises(StateError, match="cannot be recreated"):
        store.prepare_network_attachment(
            NETWORK_ATTACHMENT_ID,
            TENANT_ONE,
            UID_ONE,
            UID_TWO,
            attachment["host_name"],
            attachment["interface_name"],
            attachment["mac_address"],
            attachment["ports"],
            "systemd",
        )

    monkeypatch.setattr(
        agentless_net_state,
        "reconcile_virtual_network_dhcp",
        lambda *_args, **_kwargs: (_ for _ in ()).throw(
            agentless_net_state.NetworkCommandError("DHCP cleanup failed")
        ),
    )
    with pytest.raises(agentless_net_state.RetryableStateError, match="DHCP cleanup failed"):
        store.finish_delete_network_attachment(NETWORK_ATTACHMENT_ID, TENANT_ONE, "systemd")
    assert store.get_network_attachment(NETWORK_ATTACHMENT_ID, TENANT_ONE)["phase"] == "deleting"
    with sqlite3.connect(store.path) as connection:
        assert connection.execute(
            "SELECT count(*) FROM network_attachment_ports WHERE attachment_uid = ?",
            (NETWORK_ATTACHMENT_ID,),
        ).fetchone() == (1,)

    monkeypatch.setattr(
        agentless_net_state,
        "reconcile_virtual_network_dhcp",
        lambda *_args, **_kwargs: False,
    )
    removed, state_changed, _ = store.finish_delete_network_attachment(
        NETWORK_ATTACHMENT_ID, TENANT_ONE, "systemd"
    )
    assert removed["phase"] == "deleting"
    assert state_changed is True
    assert store.get_network_attachment(NETWORK_ATTACHMENT_ID, TENANT_ONE) is None
    with sqlite3.connect(store.path) as connection:
        assert connection.execute(
            "SELECT kind, uid, tenant_id FROM deleted_resources "
            "WHERE kind = 'NetworkAttachment'"
        ).fetchall() == [("NetworkAttachment", NETWORK_ATTACHMENT_ID, TENANT_ONE)]


def test_network_attachment_port_claim_conflict_is_retryable(tmp_path, monkeypatch):
    store, _ = prepare_network_attachment_state(tmp_path, monkeypatch)

    with pytest.raises(agentless_net_state.RetryableStateError, match="reserved concurrently") as error:
        store.prepare_network_attachment(
            "ffffffff-ffff-4fff-8fff-ffffffffffff",
            TENANT_ONE,
            UID_ONE,
            UID_TWO,
            "bmi-02.example.test",
            "eno1",
            "aa:bb:cc:dd:ee:11",
            [{
                "switch_name": "leaf-1",
                "port_name": "swp1",
                "selected": True,
                "fabric": True,
            }],
            "systemd",
        )
    assert error.value.retryable is True
    with sqlite3.connect(store.path) as connection:
        assert connection.execute("SELECT count(*) FROM network_attachments").fetchone() == (1,)
        assert connection.execute("SELECT count(*) FROM network_attachment_ports").fetchone() == (1,)


def test_network_attachment_delete_waits_for_external_ip_destination_cleanup(
    tmp_path, monkeypatch
):
    store, attachment = prepare_network_attachment_state(tmp_path, monkeypatch)
    register_external_ip_pool(store)
    reserve_external_address(store, UID_THREE, EXTERNAL_IP_FULFILLMENT_ID)
    monkeypatch.setattr(
        agentless_net_state,
        "reconcile_virtual_network",
        lambda *_args, **_kwargs: False,
    )
    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "reconcile_external_ip_attachment",
        lambda *_args, **_kwargs: False,
    )
    context = external_ip_attachment_context(store, target_ip=attachment["address"])
    store.ensure_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        "eth0",
    )
    store.begin_delete_network_attachment(NETWORK_ATTACHMENT_ID, TENANT_ONE, UID_ONE)

    with pytest.raises(StateError, match="still has an ExternalIPAttachment"):
        store.finish_delete_network_attachment(
            NETWORK_ATTACHMENT_ID, TENANT_ONE, "systemd"
        )
    assert store.get_network_attachment(NETWORK_ATTACHMENT_ID, TENANT_ONE)["phase"] == "deleting"

    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "delete_external_ip_attachment",
        lambda *_args, **_kwargs: False,
    )
    store.delete_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
    )
    store.finish_delete_network_attachment(
        NETWORK_ATTACHMENT_ID, TENANT_ONE, "systemd"
    )
    assert store.get_network_attachment(NETWORK_ATTACHMENT_ID, TENANT_ONE) is None


def test_check_mode_subnet_reservation_does_not_create_a_row(tmp_path):
    store = store_for(tmp_path)
    parent = ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    cidr = available_subnet_cidr(parent, prefix=28)

    proposed, changed = reserve_subnet(
        store, cidr=cidr, check_mode=True, observed_vlan_ids=range(1, 321)
    )

    assert changed is True
    assert proposed["vlan_id"] == 321
    assert proposed["ipam"]["gateway_ipv4"] == str(
        ipaddress.ip_network(cidr).network_address + 1
    )
    assert store.get_subnet(UID_TWO, TENANT_ONE) is None


def test_subnet_reservation_is_idempotent_and_vlan_ids_are_global(tmp_path):
    store = store_for(tmp_path)
    parent_one = ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    parent_two = ensure_virtual_network(store, UID_TWO, "10.0.0.0/16")
    cidr = available_subnet_cidr(parent_one)

    first, changed = reserve_subnet(store, uid=UID_THREE, cidr=cidr)
    retry, retry_changed = reserve_subnet(store, uid=UID_THREE, cidr=cidr)
    peer, peer_changed = reserve_subnet(
        store,
        uid=UID_TWO,
        parent_uid=UID_TWO,
        cidr=cidr,
    )

    assert changed is True
    assert retry_changed is False
    assert retry == first
    assert peer_changed is True
    assert first["vlan_id"] == 1
    assert peer["vlan_id"] == 2
    assert peer["virtual_network_uid"] == parent_two["uid"]
    assert first["vlan_interface"].startswith("s")
    assert len(first["vlan_interface"]) <= 15


def test_internal_vlan_allocator_preserves_saved_ids_and_reuses_them_on_retry(tmp_path):
    store = store_for(tmp_path)
    parent = ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    first_cidr = available_subnet_cidr(parent)
    saved, changed = reserve_subnet(
        store, uid=UID_TWO, cidr=first_cidr, observed_vlan_ids=range(1, 100)
    )
    next_subnet = reserve_subnet(
        store,
        uid=UID_THREE,
        cidr=available_subnet_cidr(parent, exclude=(first_cidr,)),
    )[0]
    retry, retry_changed = reserve_subnet(
        store,
        uid=UID_TWO,
        cidr=first_cidr,
        observed_vlan_ids=range(1, 4095),
    )

    assert changed is True
    assert saved["vlan_id"] == 100
    assert next_subnet["vlan_id"] == 1
    assert retry == saved
    assert retry_changed is False


@pytest.mark.parametrize("invalid_vlan", [0, 4095, True, "1"])
def test_subnet_state_rejects_invalid_vlan_ids(tmp_path, invalid_vlan):
    store = store_for(tmp_path)
    ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    subnet, _ = reserve_subnet(store, uid=UID_TWO)

    with pytest.raises(StateCorrupt, match="Subnet VLAN ID"):
        store._validate_subnet_entry({**subnet, "vlan_id": invalid_vlan})


@pytest.mark.parametrize("invalid_vlan", [0, 4095, True, "1"])
def test_allocator_rejects_malformed_observed_vlan_ids(tmp_path, invalid_vlan):
    store = store_for(tmp_path)
    parent = ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")

    with pytest.raises(StateError, match="Observed switch VLAN ID"):
        reserve_subnet(
            store,
            uid=UID_TWO,
            cidr=available_subnet_cidr(parent),
            observed_vlan_ids={invalid_vlan},
        )


def test_subnet_retry_rejects_changed_parent_cidr_trunk_or_vip(tmp_path):
    store = store_for(tmp_path)
    parent = ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    other_parent = ensure_virtual_network(store, UID_THREE, "10.0.0.0/16")
    other_transit = ipaddress.ip_network(other_parent["transit"]["cidr"])
    cidr = next(
        str(candidate)
        for candidate in ipaddress.ip_network(parent["virtual_network_cidr"]).subnets(
            new_prefix=24
        )
        if not candidate.overlaps(ipaddress.ip_network(parent["transit"]["cidr"]))
        and not candidate.overlaps(other_transit)
    )
    subnet_uid = "44444444-4444-4444-8444-444444444444"
    reserve_subnet(store, uid=subnet_uid, cidr=cidr)

    with pytest.raises(StateError, match="does not match its saved allocation"):
        reserve_subnet(store, uid=subnet_uid, parent_uid=other_parent["uid"], cidr=cidr)
    with pytest.raises(StateError, match="does not match its saved allocation"):
        reserve_subnet(
            store,
            uid=subnet_uid,
            cidr=available_subnet_cidr(parent, exclude=(cidr,)),
        )
    with pytest.raises(StateError, match="does not match its saved allocation"):
        reserve_subnet(store, uid=subnet_uid, cidr=cidr, trunk="eth2")
    with pytest.raises(StateError, match="does not match its saved allocation"):
        reserve_subnet(
            store,
            uid=subnet_uid,
            cidr=cidr,
            vip=f"{ipaddress.ip_network(cidr).broadcast_address}/32",
        )


def test_subnet_reservation_checks_parent_tenant_transit_and_siblings(tmp_path):
    store = store_for(tmp_path)
    parent = ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    cidr = available_subnet_cidr(parent)
    reserve_subnet(store, uid=UID_TWO, cidr=cidr)

    with pytest.raises(StateError, match="saved sibling"):
        reserve_subnet(store, uid=UID_THREE, cidr=cidr)
    with pytest.raises(StateError, match="tenant does not match"):
        reserve_subnet(store, uid=UID_THREE, cidr=available_subnet_cidr(parent), tenant_id=TENANT_TWO)
    transit_supernet = ipaddress.ip_network(parent["transit"]["cidr"]).supernet(new_prefix=28)
    with pytest.raises(StateError, match="must be contained by its parent VirtualNetwork"):
        reserve_subnet(store, uid=UID_THREE, cidr=str(transit_supernet))


def test_subnet_reservation_validates_pool_exhaustion_and_small_prefix(tmp_path):
    store = store_for(tmp_path)
    parent = ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    cidr = available_subnet_cidr(parent)
    reserve_subnet(
        store, uid=UID_TWO, cidr=cidr, observed_vlan_ids=range(1, 4094)
    )
    with pytest.raises(
        agentless_net_state.PublicStateError,
        match="No VLAN is available for this Subnet",
    ):
        reserve_subnet(
            store,
            uid=UID_THREE,
            cidr=available_subnet_cidr(parent, exclude=(cidr,)),
            observed_vlan_ids=range(1, 4094),
        )

    small_cidr = available_subnet_cidr(parent, prefix=30)
    with pytest.raises(StateError, match="too small"):
        reserve_subnet(
            store,
            uid="44444444-4444-4444-8444-444444444444",
            cidr=small_cidr,
        )


def test_subnet_delete_retains_vlan_until_release_and_blocks_parent_delete(tmp_path, monkeypatch):
    store = store_for(tmp_path)
    ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    subnet, _ = reserve_subnet(store, uid=UID_TWO)
    monkeypatch.setattr(
        agentless_net_state,
        "prepare_subnet_delete_data_plane",
        lambda *args: False,
    )
    monkeypatch.setattr(
        agentless_net_state,
        "cleanup_virtual_network_dhcp",
        lambda *args, **kwargs: False,
    )
    monkeypatch.setattr(
        agentless_net_state,
        "delete_virtual_network",
        lambda *args, **kwargs: False,
    )

    deleting, changed = store.prepare_delete_subnet(
        UID_TWO, TENANT_ONE, UID_ONE, "systemd"
    )
    assert changed is True
    assert deleting["phase"] == "deleting"
    with pytest.raises(StateError, match="cannot be recreated"):
        reserve_subnet(store, uid=UID_TWO, cidr=subnet["ipv4_cidr"])
    with pytest.raises(StateError, match="saved Subnets remain"):
        store.delete_and_remove_virtual_network(UID_ONE, TENANT_ONE)

    released, release_changed = store.release_subnet(UID_TWO, TENANT_ONE)
    assert release_changed is True
    assert released["vlan_id"] == subnet["vlan_id"]
    assert store.get_subnet(UID_TWO, TENANT_ONE) is None
    assert store.delete_and_remove_virtual_network(UID_ONE, TENANT_ONE) is True


def test_sibling_subnet_provider_operations_share_parent_resource_lock(tmp_path, monkeypatch):
    store = store_for(tmp_path)
    parent = ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    first_cidr = available_subnet_cidr(parent)
    second_cidr = available_subnet_cidr(parent, exclude=(first_cidr,))
    reserve_subnet(store, uid=UID_TWO, cidr=first_cidr)
    reserve_subnet(store, uid=UID_THREE, cidr=second_cidr)
    monkeypatch.setattr(agentless_net_state, "reconcile_virtual_network", lambda *args, **kwargs: False)

    active = 0
    maximum_active = 0
    guard = threading.Lock()

    def reconcile_subnets(*args):
        nonlocal active, maximum_active
        with guard:
            active += 1
            maximum_active = max(maximum_active, active)
        time.sleep(0.08)
        with guard:
            active -= 1
        return False

    monkeypatch.setattr(agentless_net_state, "ensure_subnet_data_plane", reconcile_subnets)
    threads = [
        threading.Thread(
            target=store.ensure_and_reconcile_subnet,
            args=(uid, TENANT_ONE, "systemd"),
        )
        for uid in (UID_TWO, UID_THREE)
    ]
    for thread in threads:
        thread.start()
    for thread in threads:
        thread.join(timeout=2)

    assert all(not thread.is_alive() for thread in threads)
    assert maximum_active == 1


def test_transit_address_exhaustion_preserves_existing_reservation(tmp_path, monkeypatch):
    # A /19 minimum cannot be filled in a unit test, so shrink the floor for
    # the allocation path and exhaust a /31 pool instead.
    monkeypatch.setattr(agentless_net_state, "TRANSIT_POOL_MIN_PREFIX", 31)
    store = store_for(tmp_path)
    first = ensure_virtual_network(store, UID_ONE, "10.0.0.0/31", transit_pool="198.18.0.0/31")
    with pytest.raises(StateError, match="transit pool has no available /31 block"):
        ensure_virtual_network(store, UID_TWO, "10.0.0.0/31", transit_pool="198.18.0.0/31")
    assert get_virtual_network(store, UID_ONE) == first
    assert get_virtual_network(store, UID_TWO) is None


def test_extra_development_schema_fails_before_provider_cleanup(tmp_path, monkeypatch):
    store = store_for(tmp_path)
    ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    with sqlite3.connect(store.path) as connection:
        connection.execute("CREATE TABLE obsolete_development_state (id INTEGER)")
    monkeypatch.setattr(agentless_net_state, "delete_virtual_network",
                        lambda *args, **kwargs: pytest.fail("invalid schema must not reach provider cleanup"))
    with pytest.raises(StateCorrupt, match="incompatible layout"):
        delete_virtual_network(store, UID_ONE)
    assert store.path.exists()


@pytest.mark.parametrize("action", ["ensure_virtual_network", "delete_virtual_network"])
def test_module_failure_does_not_disclose_state_values(monkeypatch, action):
    module = importlib.import_module(
        "ansible_collections.osac.templates.plugins.modules.agentless_net_state"
    )
    sensitive = "dummy-sensitive-marker 10.20.0.0/16 inventory-value"
    ansible_module = SimpleNamespace(
        params={"action": action, "state_file": "/unused", "uid": UID_ONE,
                "tenant_id": TENANT_ONE, "virtual_network_cidr": "10.20.0.0/16",
                "transit_pool_cidr": TRANSIT_POOL,
                "dhcp_supervisor": "systemd"},
        check_mode=False,
        fail_json=Mock(),
        exit_json=lambda **kwargs: pytest.fail("failed provider work must not succeed"),
    )
    monkeypatch.setattr(module, "AnsibleModule", lambda **kwargs: ansible_module)
    store = Mock()
    store.ensure_and_reconcile_virtual_network.side_effect = module.StateError(sensitive)
    store.delete_and_remove_virtual_network.side_effect = module.StateError(sensitive)
    monkeypatch.setattr(module, "StateStore", lambda path: store)

    module.main()

    ansible_module.fail_json.assert_called_once_with(
        msg="AgentlessNet VirtualNetwork operation failed; inspect the network node and retry.",
        retryable=False,
    )
    assert sensitive not in str(ansible_module.fail_json.call_args)


@pytest.mark.parametrize(
    ("action", "method"),
    [
        ("ensure_external_ip_pool", "ensure_external_ip_pool"),
        ("delete_external_ip_pool", "delete_external_ip_pool"),
    ],
)
def test_external_ip_pool_module_dispatches_validated_identity_and_check_mode(
    monkeypatch, action, method
):
    module = importlib.import_module(
        "ansible_collections.osac.templates.plugins.modules.agentless_net_state"
    )
    params = {
        "action": action,
        "state_file": "/unused/state.sqlite3",
        "uid": POOL_UID,
        "fulfillment_id": POOL_FULFILLMENT_ID,
        "tenant_id": TENANT_ONE,
        "ip_family": "IPv4",
        "cidrs": [POOL_CIDR],
    }
    pool = {
        "uid": POOL_UID,
        "fulfillment_id": POOL_FULFILLMENT_ID,
        "tenant_id": TENANT_ONE,
        "ip_family": "IPv4",
        "ipv4_cidr": POOL_CIDR,
    }

    class ModuleExit(Exception):
        pass

    calls = {}

    def exit_json(**kwargs):
        raise ModuleExit(kwargs)

    module_object = SimpleNamespace(
        params=params,
        check_mode=True,
        exit_json=exit_json,
        fail_json=lambda **kwargs: pytest.fail(f"unexpected module error: {kwargs}"),
    )
    monkeypatch.setattr(
        module, "AnsibleModule", lambda **kwargs: calls.update(kwargs) or module_object
    )
    store = Mock()
    getattr(store, method).return_value = (pool, False)
    monkeypatch.setattr(module, "StateStore", lambda path: store)

    with pytest.raises(ModuleExit) as result:
        module.main()

    assert result.value.args[0] == {
        "changed": False,
        "backend_network_id": POOL_UID,
        "pool": pool,
    }
    getattr(store, method).assert_called_once_with(
        POOL_UID,
        POOL_FULFILLMENT_ID,
        TENANT_ONE,
        "IPv4",
        [POOL_CIDR],
        check_mode=True,
    )
    assert (
        "action",
        action,
        ["fulfillment_id", "ip_family", "cidrs"],
    ) in calls["required_if"]


@pytest.mark.parametrize(
    ("action", "method"),
    [
        ("ensure_external_ip_pool", "ensure_external_ip_pool"),
        ("delete_external_ip_pool", "delete_external_ip_pool"),
    ],
)
def test_external_ip_pool_module_errors_do_not_disclose_state_values(
    monkeypatch, action, method
):
    module = importlib.import_module(
        "ansible_collections.osac.templates.plugins.modules.agentless_net_state"
    )
    sensitive = "dummy-sensitive-marker 198.51.100.0/24 tenant-secret"
    module_object = SimpleNamespace(
        params={
            "action": action,
            "state_file": "/unused/state.sqlite3",
            "uid": POOL_UID,
            "fulfillment_id": POOL_FULFILLMENT_ID,
            "tenant_id": TENANT_ONE,
            "ip_family": "IPv4",
            "cidrs": [POOL_CIDR],
        },
        check_mode=False,
        exit_json=lambda **kwargs: pytest.fail("failed pool operation must not succeed"),
        fail_json=Mock(),
    )
    monkeypatch.setattr(module, "AnsibleModule", lambda **kwargs: module_object)
    store = Mock()
    getattr(store, method).side_effect = module.StateError(sensitive)
    monkeypatch.setattr(module, "StateStore", lambda path: store)

    module.main()

    module_object.fail_json.assert_called_once_with(
        msg="AgentlessNet ExternalIPPool operation failed; inspect the network node and retry.",
        retryable=False,
    )
    assert sensitive not in str(module_object.fail_json.call_args)


def test_external_ip_pool_delete_module_omits_pool_when_state_is_absent(monkeypatch):
    module = importlib.import_module(
        "ansible_collections.osac.templates.plugins.modules.agentless_net_state"
    )

    class ModuleExit(Exception):
        pass

    def exit_json(**kwargs):
        raise ModuleExit(kwargs)

    module_object = SimpleNamespace(
        params={
            "action": "delete_external_ip_pool",
            "state_file": "/unused/state.sqlite3",
            "uid": POOL_UID,
            "fulfillment_id": POOL_FULFILLMENT_ID,
            "tenant_id": TENANT_ONE,
            "ip_family": "IPv4",
            "cidrs": [POOL_CIDR],
        },
        check_mode=False,
        exit_json=exit_json,
        fail_json=lambda **kwargs: pytest.fail(f"unexpected module error: {kwargs}"),
    )
    monkeypatch.setattr(module, "AnsibleModule", lambda **kwargs: module_object)
    store = Mock()
    store.delete_external_ip_pool.return_value = (None, False)
    monkeypatch.setattr(module, "StateStore", lambda path: store)

    with pytest.raises(ModuleExit) as result:
        module.main()

    assert result.value.args[0] == {
        "changed": False,
        "backend_network_id": POOL_UID,
    }


def test_tenant_identity_is_checked_on_retry_read_and_delete(tmp_path, monkeypatch):
    store = store_for(tmp_path)
    ensure_virtual_network(store, UID_ONE, "10.0.0.0/16", tenant_id=TENANT_ONE)

    with pytest.raises(StateError, match="tenant does not match"):
        ensure_virtual_network(store, UID_ONE, "10.0.0.0/16", tenant_id=TENANT_TWO)
    with pytest.raises(StateError, match="tenant does not match"):
        get_virtual_network(store, UID_ONE, tenant_id=TENANT_TWO)
    monkeypatch.setattr(
        agentless_net_state,
        "delete_virtual_network",
        lambda *args, **kwargs: pytest.fail("wrong tenant must not reach provider cleanup"),
    )
    with pytest.raises(StateError, match="tenant does not match"):
        delete_virtual_network(store, UID_ONE, tenant_id=TENANT_TWO)



def test_external_ip_attachment_creates_schema_v1_state_and_is_idempotent(tmp_path, monkeypatch):
    store = prepare_attachment_state(tmp_path, monkeypatch)
    context = external_ip_attachment_context(store)

    attachment, changed = store.ensure_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        "eth0",
    )

    assert changed is True
    assert attachment["phase"] == "ready"
    assert attachment["external_ip_uid"] == UID_THREE
    assert attachment["subnet_uid"] == UID_TWO
    assert attachment["virtual_network_uid"] == UID_ONE
    assert attachment["provider"]["next_hop"] == get_virtual_network(store, UID_ONE)["transit"]["namespace_ip"]
    with sqlite3.connect(store.path) as connection:
        assert connection.execute("PRAGMA user_version").fetchone()[0] == 1
        assert connection.execute("SELECT count(*) FROM attachments").fetchone()[0] == 1

    retried, changed = store.ensure_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        "eth0",
    )
    assert changed is False
    assert retried == attachment


def test_external_ip_attachment_rejects_duplicate_fulfillment_id(tmp_path, monkeypatch):
    store = prepare_attachment_state(tmp_path, monkeypatch)
    context = external_ip_attachment_context(store)
    store.ensure_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        "eth0",
    )
    duplicate_uid = "88888888-8888-4888-8888-888888888888"
    duplicate_external_ip_fulfillment_id = "99999999-9999-4999-8999-999999999999"
    reserve_external_address(store, duplicate_uid, duplicate_external_ip_fulfillment_id)
    duplicate_context = external_ip_attachment_context(store, external_ip_uid=duplicate_uid)

    with pytest.raises(StateError, match="Fulfillment identity is already reserved"):
        store.ensure_external_ip_attachment(
            "dddddddd-dddd-4ddd-8ddd-dddddddddddd",
            ATTACHMENT_FULFILLMENT_ID,
            TENANT_ONE,
            duplicate_context,
            "eth0",
        )


def test_external_ip_attachment_rejects_changed_destination(tmp_path, monkeypatch):
    store = prepare_attachment_state(tmp_path, monkeypatch)
    context = external_ip_attachment_context(store)
    events = []

    def record_reconcile(parent, subnet, entry):
        events.append(("ensure", entry["context"]["destination"]["address"]))
        return True

    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "reconcile_external_ip_attachment",
        record_reconcile,
    )
    store.ensure_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE, context, "eth0"
    )

    replacement_context = external_ip_attachment_context(store, target_ip="10.0.1.11")
    with pytest.raises(StateError, match="identity does not match saved state"):
        store.ensure_external_ip_attachment(
            ATTACHMENT_UID,
            ATTACHMENT_FULFILLMENT_ID,
            TENANT_ONE,
            replacement_context,
            "eth0",
        )
    assert events == [("ensure", "10.0.1.10")]


def test_external_ip_attachment_failure_retains_saved_cleanup_state(tmp_path, monkeypatch):
    store = prepare_attachment_state(tmp_path, monkeypatch)
    context = external_ip_attachment_context(store)

    def fail_reconcile(*_args, **_kwargs):
        raise agentless_net_state.NetworkCommandError("iptables failed")

    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "reconcile_external_ip_attachment",
        fail_reconcile,
    )
    with pytest.raises(StateError, match="iptables failed"):
        store.ensure_external_ip_attachment(
            ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE, context, "eth0"
        )

    with sqlite3.connect(store.path) as connection:
        payload = json.loads(connection.execute(
            "SELECT payload FROM attachments WHERE uid = ?", (ATTACHMENT_UID,)
        ).fetchone()[0])
    assert payload["phase"] == "provisioning"
    assert payload["context"] == context


def test_external_ip_attachment_blocks_dependency_release_until_cleanup(tmp_path, monkeypatch):
    store = prepare_attachment_state(tmp_path, monkeypatch)
    context = external_ip_attachment_context(store)
    store.ensure_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE, context, "eth0"
    )

    with pytest.raises(StateError, match="ExternalIPAttachment"):
        store.release_external_ip(UID_THREE, EXTERNAL_IP_FULFILLMENT_ID, TENANT_ONE, POOL_UID)
    with pytest.raises(StateError, match="ExternalIPAttachment"):
        store.prepare_delete_subnet(UID_TWO, TENANT_ONE)
    with pytest.raises(StateError, match="ExternalIPAttachments"):
        store.delete_and_remove_virtual_network(UID_ONE, TENANT_ONE)

    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "delete_external_ip_attachment",
        lambda *_args, **_kwargs: True,
    )
    removed, changed = store.delete_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    )
    assert changed is True
    assert removed["phase"] == "deleting"
    assert store.delete_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    ) == (None, False)
    assert store.release_external_ip(
        UID_THREE, EXTERNAL_IP_FULFILLMENT_ID, TENANT_ONE, POOL_UID
    )[1] is True


def test_external_ip_attachment_rejects_target_outside_subnet(tmp_path, monkeypatch):
    store = prepare_attachment_state(tmp_path, monkeypatch)
    context = external_ip_attachment_context(store, target_ip="10.0.2.10")
    with pytest.raises(StateError, match="outside usable Subnet addresses"):
        store.ensure_external_ip_attachment(
            ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE, context, "eth0"
        )
    with sqlite3.connect(store.path) as connection:
        assert connection.execute("SELECT count(*) FROM attachments").fetchone()[0] == 0


def test_external_ip_attachment_delete_failure_retains_saved_state(tmp_path, monkeypatch):
    store = prepare_attachment_state(tmp_path, monkeypatch)
    context = external_ip_attachment_context(store)
    store.ensure_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE, context, "eth0"
    )

    def fail_delete(_entry):
        raise agentless_net_state.NetworkCommandError("route withdrawal failed")

    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "delete_external_ip_attachment",
        fail_delete,
    )
    with pytest.raises(StateError, match="route withdrawal failed"):
        store.delete_external_ip_attachment(
            ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
        )
    with sqlite3.connect(store.path) as connection:
        row = connection.execute(
            "SELECT phase, payload FROM attachments WHERE uid = ?", (ATTACHMENT_UID,)
        ).fetchone()
    assert row[0] == "deleting"
    assert json.loads(row[1])["context"] == context


def test_nat_gateway_saves_uid_owned_state_and_retries_idempotently(tmp_path, monkeypatch):
    store = prepare_nat_gateway_state(tmp_path, monkeypatch)
    context = nat_gateway_context(store)
    events = []

    def reconcile(parent, gateway):
        events.append((parent["uid"], gateway["uid"]))
        return False

    monkeypatch.setattr(
        agentless_net_state.agentless_net_nat_gateway,
        "reconcile_nat_gateway",
        reconcile,
    )

    gateway, changed, provider_changed = store.ensure_nat_gateway(
        NAT_GATEWAY_UID,
        NAT_GATEWAY_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        "eth0",
    )

    assert changed is True
    assert provider_changed is False
    assert gateway["phase"] == "ready"
    assert gateway["external_ip_uid"] == UID_THREE
    assert gateway["virtual_network_uid"] == UID_ONE
    assert set(gateway) == agentless_net_state.NAT_GATEWAY_KEYS
    assert events == [(UID_ONE, NAT_GATEWAY_UID)]
    with sqlite3.connect(store.path) as connection:
        assert connection.execute("SELECT count(*) FROM nat_gateways").fetchone() == (1,)

    retried, changed, provider_changed = store.ensure_nat_gateway(
        NAT_GATEWAY_UID,
        NAT_GATEWAY_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        "eth0",
    )
    assert changed is False
    assert provider_changed is False
    assert retried == gateway
    assert len(events) == 2


def test_nat_gateway_ensures_with_zero_subnets(tmp_path, monkeypatch):
    store = prepare_nat_gateway_state(tmp_path, monkeypatch, with_subnet=False)
    gateway, changed, provider_changed = store.ensure_nat_gateway(
        NAT_GATEWAY_UID,
        NAT_GATEWAY_FULFILLMENT_ID,
        TENANT_ONE,
        nat_gateway_context(store),
        "eth0",
    )
    assert changed is True
    assert provider_changed is False
    assert gateway["phase"] == "ready"
    assert set(gateway) == agentless_net_state.NAT_GATEWAY_KEYS
    with sqlite3.connect(store.path) as connection:
        assert connection.execute("SELECT count(*) FROM subnets").fetchone() == (0,)


def test_nat_gateway_check_mode_does_not_query_subnets_or_write_state(tmp_path, monkeypatch):
    store = prepare_nat_gateway_state(tmp_path, monkeypatch, with_subnet=False)
    monkeypatch.setattr(
        store,
        "_subnets_for_virtual_network",
        lambda *_args: pytest.fail("check mode must not query Subnets"),
    )
    monkeypatch.setattr(
        agentless_net_state.agentless_net_nat_gateway,
        "reconcile_nat_gateway",
        lambda *_args: pytest.fail("check mode must not invoke provider commands"),
    )
    requested, changed, provider_changed = store.ensure_nat_gateway(
        NAT_GATEWAY_UID,
        NAT_GATEWAY_FULFILLMENT_ID,
        TENANT_ONE,
        nat_gateway_context(store),
        "eth0",
        check_mode=True,
    )
    assert changed is True
    assert provider_changed is False
    assert requested["phase"] == "provisioning"
    with sqlite3.connect(store.path) as connection:
        assert connection.execute("SELECT count(*) FROM nat_gateways").fetchone() == (0,)


def test_legacy_nat_gateway_payload_fails_closed(tmp_path, monkeypatch):
    store = prepare_nat_gateway_state(tmp_path, monkeypatch)
    store.ensure_nat_gateway(
        NAT_GATEWAY_UID,
        NAT_GATEWAY_FULFILLMENT_ID,
        TENANT_ONE,
        nat_gateway_context(store),
        "eth0",
    )
    with sqlite3.connect(store.path) as connection:
        row = connection.execute(
            "SELECT payload FROM nat_gateways WHERE uid = ?", (NAT_GATEWAY_UID,)
        ).fetchone()
        payload = json.loads(row[0])
        payload["source_cidrs"] = []
        connection.execute(
            "UPDATE nat_gateways SET payload = ? WHERE uid = ?",
            (json.dumps(payload, sort_keys=True, separators=(",", ":")), NAT_GATEWAY_UID),
        )
    with pytest.raises(StateCorrupt, match="NATGateway state entry"):
        store.ensure_nat_gateway(
            NAT_GATEWAY_UID,
            NAT_GATEWAY_FULFILLMENT_ID,
            TENANT_ONE,
            nat_gateway_context(store),
            "eth0",
        )


def test_subnet_delete_does_not_reconcile_nat_gateway(tmp_path, monkeypatch):
    store = prepare_nat_gateway_state(tmp_path, monkeypatch)
    store.ensure_nat_gateway(
        NAT_GATEWAY_UID,
        NAT_GATEWAY_FULFILLMENT_ID,
        TENANT_ONE,
        nat_gateway_context(store),
        "eth0",
    )
    events = []
    monkeypatch.setattr(
        agentless_net_state.agentless_net_nat_gateway,
        "reconcile_nat_gateway",
        lambda *_args: pytest.fail("Subnet deletion must not reconcile NATGateway"),
    )
    monkeypatch.setattr(
        agentless_net_state,
        "prepare_subnet_delete_data_plane",
        lambda *_args: events.append(("subnet",)) or False,
    )

    deleting, changed = store.prepare_delete_subnet(
        UID_TWO, TENANT_ONE, UID_ONE, "systemd"
    )

    assert changed is True
    assert deleting["phase"] == "deleting"
    assert events == [("subnet",)]
    with sqlite3.connect(store.path) as connection:
        gateway = store._nat_gateway_for_uid(connection, NAT_GATEWAY_UID)
    assert set(gateway) == agentless_net_state.NAT_GATEWAY_KEYS
    assert store.release_subnet(UID_TWO, TENANT_ONE)[1] is True


def test_subnet_ensure_does_not_reconcile_nat_gateway(tmp_path, monkeypatch):
    store = prepare_nat_gateway_state(tmp_path, monkeypatch)
    store.ensure_nat_gateway(
        NAT_GATEWAY_UID,
        NAT_GATEWAY_FULFILLMENT_ID,
        TENANT_ONE,
        nat_gateway_context(store),
        "eth0",
    )
    parent = get_virtual_network(store, UID_ONE)
    first_subnet = store.get_subnet(UID_TWO, TENANT_ONE)
    second_subnet, _ = reserve_subnet(
        store,
        uid=SECOND_SUBNET_UID,
        parent_uid=UID_ONE,
        cidr=available_subnet_cidr(parent, exclude=(first_subnet["ipv4_cidr"],)),
    )
    events = []

    monkeypatch.setattr(
        agentless_net_state,
        "reconcile_virtual_network",
        lambda *_args, **_kwargs: events.append(("virtual-network",)) or False,
    )
    monkeypatch.setattr(
        agentless_net_state,
        "ensure_subnet_data_plane",
        lambda _parent, active_subnets, _attachments, _supervisor: events.append(
            ("subnet-provider", [item["uid"] for item in active_subnets])
        ) or False,
    )
    monkeypatch.setattr(
        agentless_net_state.agentless_net_nat_gateway,
        "reconcile_nat_gateway",
        lambda *_args: pytest.fail("Subnet ensure must not reconcile NATGateway"),
    )

    ready_subnet, state_changed, provider_changed = store.ensure_and_reconcile_subnet(
        SECOND_SUBNET_UID, TENANT_ONE, "systemd"
    )

    assert ready_subnet["phase"] == "ready"
    assert state_changed is True
    assert provider_changed is False
    assert [event[0] for event in events] == [
        "virtual-network", "subnet-provider"
    ]
    with sqlite3.connect(store.path) as connection:
        gateway = store._nat_gateway_for_uid(connection, NAT_GATEWAY_UID)
    assert set(gateway) == agentless_net_state.NAT_GATEWAY_KEYS


def test_nat_gateway_retains_external_ip_and_virtual_network_until_cleanup(
    tmp_path, monkeypatch
):
    store = prepare_nat_gateway_state(tmp_path, monkeypatch)
    store.ensure_nat_gateway(
        NAT_GATEWAY_UID,
        NAT_GATEWAY_FULFILLMENT_ID,
        TENANT_ONE,
        nat_gateway_context(store),
        "eth0",
    )

    with pytest.raises(StateError, match="AgentlessNet NATGateway"):
        store.release_external_ip(UID_THREE, EXTERNAL_IP_FULFILLMENT_ID, TENANT_ONE, POOL_UID)
    with pytest.raises(StateError, match="saved NATGateways"):
        store.delete_and_remove_virtual_network(UID_ONE, TENANT_ONE)
    monkeypatch.setattr(
        agentless_net_state.agentless_net_nat_gateway,
        "delete_nat_gateway",
        lambda *_args, **_kwargs: True,
    )
    deleted, changed = store.delete_nat_gateway(
        NAT_GATEWAY_UID, NAT_GATEWAY_FULFILLMENT_ID, TENANT_ONE
    )
    assert changed is True
    assert deleted["phase"] == "deleting"
    assert store.delete_nat_gateway(
        NAT_GATEWAY_UID, NAT_GATEWAY_FULFILLMENT_ID, TENANT_ONE
    ) == (None, False)
    monkeypatch.setattr(agentless_net_state, "prepare_subnet_delete_data_plane", lambda *_args: False)
    store.prepare_delete_subnet(UID_TWO, TENANT_ONE, UID_ONE, "systemd")
    assert store.release_subnet(UID_TWO, TENANT_ONE)[1] is True
    assert store.release_external_ip(
        UID_THREE, EXTERNAL_IP_FULFILLMENT_ID, TENANT_ONE, POOL_UID
    )[1] is True


def test_external_ip_cannot_be_shared_between_nat_gateway_and_attachment(tmp_path, monkeypatch):
    store = prepare_nat_gateway_state(tmp_path, monkeypatch)
    store.ensure_nat_gateway(
        NAT_GATEWAY_UID,
        NAT_GATEWAY_FULFILLMENT_ID,
        TENANT_ONE,
        nat_gateway_context(store),
        "eth0",
    )
    with pytest.raises(StateError, match="already reserved"):
        store.ensure_external_ip_attachment(
            ATTACHMENT_UID,
            ATTACHMENT_FULFILLMENT_ID,
            TENANT_ONE,
            external_ip_attachment_context(store),
            "eth0",
        )


def test_nat_gateway_delete_failure_retains_consumer_reservation(tmp_path, monkeypatch):
    store = prepare_nat_gateway_state(tmp_path, monkeypatch)
    store.ensure_nat_gateway(
        NAT_GATEWAY_UID,
        NAT_GATEWAY_FULFILLMENT_ID,
        TENANT_ONE,
        nat_gateway_context(store),
        "eth0",
    )

    def fail_delete(*_args, **_kwargs):
        raise agentless_net_state.NetworkCommandError("route withdrawal failed")

    monkeypatch.setattr(
        agentless_net_state.agentless_net_nat_gateway,
        "delete_nat_gateway",
        fail_delete,
    )
    with pytest.raises(StateError, match="route withdrawal failed"):
        store.delete_nat_gateway(
            NAT_GATEWAY_UID, NAT_GATEWAY_FULFILLMENT_ID, TENANT_ONE
        )

    with sqlite3.connect(store.path) as connection:
        row = connection.execute(
            "SELECT phase, payload FROM nat_gateways WHERE uid = ?",
            (NAT_GATEWAY_UID,),
        ).fetchone()
    assert row[0] == "deleting"
    assert json.loads(row[1])["external_ip_uid"] == UID_THREE
    with pytest.raises(StateError, match="AgentlessNet NATGateway"):
        store.release_external_ip(UID_THREE, EXTERNAL_IP_FULFILLMENT_ID, TENANT_ONE, POOL_UID)


def test_subnet_delete_succeeds_while_nat_gateway_cleanup_is_pending(
    tmp_path, monkeypatch
):
    store = prepare_nat_gateway_state(tmp_path, monkeypatch)
    store.ensure_nat_gateway(
        NAT_GATEWAY_UID,
        NAT_GATEWAY_FULFILLMENT_ID,
        TENANT_ONE,
        nat_gateway_context(store),
        "eth0",
    )
    monkeypatch.setattr(
        agentless_net_state.agentless_net_nat_gateway,
        "delete_nat_gateway",
        lambda *_args, **_kwargs: (_ for _ in ()).throw(
            agentless_net_state.NetworkCommandError("route withdrawal failed")
        ),
    )
    with pytest.raises(StateError, match="route withdrawal failed"):
        store.delete_nat_gateway(
            NAT_GATEWAY_UID, NAT_GATEWAY_FULFILLMENT_ID, TENANT_ONE
        )

    monkeypatch.setattr(
        agentless_net_state,
        "prepare_subnet_delete_data_plane",
        lambda *_args: False,
    )
    deleting, changed = store.prepare_delete_subnet(
        UID_TWO, TENANT_ONE, UID_ONE, "systemd"
    )
    assert deleting["phase"] == "deleting"
    assert changed is True
    assert store.release_subnet(UID_TWO, TENANT_ONE)[1] is True


@pytest.mark.parametrize(
    ("action", "method"),
    [
        ("ensure_external_ip_attachment", "ensure_external_ip_attachment"),
        ("delete_external_ip_attachment", "delete_external_ip_attachment"),
    ],
)
def test_external_ip_attachment_module_dispatches_identity_and_context(
    monkeypatch, action, method
):
    module = importlib.import_module(
        "ansible_collections.osac.templates.plugins.modules.agentless_net_state"
    )
    context = {
        "external_ip": {"id": UID_THREE, "address": "198.51.100.1"},
        "destination": {
            "address": "10.0.1.10",
            "routing_domain": {
                "type": "tenant_virtual_network",
                "virtual_network_id": UID_ONE,
                "subnet_id": UID_TWO,
            },
        },
    }
    params = {
        "action": action,
        "state_file": "/unused/state.sqlite3",
        "uid": ATTACHMENT_UID,
        "fulfillment_id": ATTACHMENT_FULFILLMENT_ID,
        "tenant_id": TENANT_ONE,
        "attachment_context": context,
        "external_interface": "eth0",
    }
    ansible_module = SimpleNamespace(
        params=params,
        check_mode=True,
        exit_json=Mock(),
        fail_json=Mock(),
    )
    monkeypatch.setattr(module, "AnsibleModule", lambda **_kwargs: ansible_module)
    store = Mock()
    getattr(store, method).return_value = ({"uid": ATTACHMENT_UID}, True)
    monkeypatch.setattr(module, "StateStore", lambda _path: store)

    module.main()

    if action == "ensure_external_ip_attachment":
        store.ensure_external_ip_attachment.assert_called_once_with(
            ATTACHMENT_UID,
            ATTACHMENT_FULFILLMENT_ID,
            TENANT_ONE,
            context,
            "eth0",
            check_mode=True,
        )
    else:
        store.delete_external_ip_attachment.assert_called_once_with(
            ATTACHMENT_UID,
            ATTACHMENT_FULFILLMENT_ID,
            TENANT_ONE,
            context,
            check_mode=True,
        )
    ansible_module.exit_json.assert_called_once_with(
        changed=True, backend_network_id=ATTACHMENT_UID
    )
    ansible_module.fail_json.assert_not_called()


def test_external_ip_reservation_reuses_uid_and_allocates_unique_addresses(tmp_path):
    store = store_for(tmp_path)
    register_external_ip_pool(store, cidr="198.51.100.0/30")

    first, first_changed = reserve_external_address(
        store, UID_ONE, POOL_UID, pool_cidr="198.51.100.0/30"
    )
    retry, retry_changed = reserve_external_address(
        store, UID_ONE, POOL_UID, pool_cidr="198.51.100.0/30"
    )
    second, second_changed = reserve_external_address(
        store, UID_TWO, UID_THREE, pool_cidr="198.51.100.0/30"
    )

    assert retry == first
    assert first_changed is True
    assert retry_changed is False
    assert {first["address"], second["address"]} == {
        "198.51.100.1",
        "198.51.100.2",
    }
    assert second_changed is True


def test_external_ip_reservation_rejects_exhausted_or_mismatched_pool(tmp_path):
    store = store_for(tmp_path)
    register_external_ip_pool(store, cidr="198.51.100.0/30")
    reserve_external_address(store, UID_ONE, POOL_UID, pool_cidr="198.51.100.0/30")
    reserve_external_address(store, UID_TWO, UID_THREE, pool_cidr="198.51.100.0/30")

    with pytest.raises(StateError, match="no available"):
        reserve_external_address(store, UID_THREE, UID_ONE, pool_cidr="198.51.100.0/30")
    with pytest.raises(StateError, match="identity does not match"):
        reserve_external_address(
            store,
            UID_ONE,
            POOL_UID,
            pool_cidr="198.51.100.4/30",
            pool_fulfillment_id=UID_THREE,
        )
    with pytest.raises(StateError, match="identity does not match"):
        reserve_external_address(store, UID_ONE, POOL_UID, tenant_id=TENANT_TWO)

    with sqlite3.connect(store.path) as connection:
        assert connection.execute("SELECT count(*) FROM external_ips").fetchone()[0] == 2


def test_external_ip_reservation_uses_gap_search_for_fragmented_large_pool(tmp_path):
    store = store_for(tmp_path)
    cidr = "10.20.0.0/16"
    register_external_ip_pool(store, cidr=cidr)
    network = ipaddress.ip_network(cidr)

    with sqlite3.connect(store.path) as connection:
        for offset in range(2, 259):
            connection.execute(
                "INSERT INTO external_ips "
                "(uid, fulfillment_id, tenant_id, pool_uid, address) "
                "VALUES (?, ?, ?, ?, ?)",
                (
                    str(uuid.uuid4()),
                    str(uuid.uuid4()),
                    TENANT_ONE,
                    POOL_UID,
                    str(ipaddress.IPv4Address(int(network.network_address) + offset)),
                ),
            )
        # Put the most recent reservation before the occupied run so the bounded
        # probe path crosses 256 allocated addresses and uses the gap search.
        connection.execute(
            "INSERT INTO external_ips "
            "(uid, fulfillment_id, tenant_id, pool_uid, address) "
            "VALUES (?, ?, ?, ?, ?)",
            (
                str(uuid.uuid4()),
                str(uuid.uuid4()),
                TENANT_ONE,
                POOL_UID,
                str(ipaddress.IPv4Address(int(network.network_address) + 1)),
            ),
        )
        address_value_sql = store._external_ip_address_value_sql()
        query_plan = connection.execute(
            f"""EXPLAIN QUERY PLAN SELECT {address_value_sql}
                FROM external_ips
                WHERE pool_uid = ?
                  AND {address_value_sql} >= ?
                  AND {address_value_sql} < ?
                ORDER BY {address_value_sql}""",
            (
                POOL_UID,
                int(network.network_address) + 1,
                int(network.network_address) + 300,
            ),
        ).fetchall()
        assert any(
            "external_ips_by_pool_address_value" in row[3] for row in query_plan
        )

    reservation, changed = reserve_external_address(
        store, str(uuid.uuid4()), str(uuid.uuid4()), pool_cidr=cidr
    )

    assert changed is True
    assert reservation["address"] == "10.20.1.3"


def test_external_ip_reservation_supports_shared_tenant_and_small_cidrs(tmp_path):
    store = store_for(tmp_path)
    register_external_ip_pool(store, tenant_id="shared", cidr="203.0.113.0/31")

    first, _ = reserve_external_address(
        store,
        UID_ONE,
        POOL_UID,
        tenant_id=TENANT_TWO,
        pool_tenant_id="shared",
        pool_cidr="203.0.113.0/31",
    )
    second, _ = reserve_external_address(
        store,
        UID_TWO,
        UID_THREE,
        tenant_id=TENANT_TWO,
        pool_tenant_id="shared",
        pool_cidr="203.0.113.0/31",
    )

    assert {first["address"], second["address"]} == {"203.0.113.0", "203.0.113.1"}


def test_external_ip_reservation_release_is_owner_checked_and_idempotent(tmp_path):
    store = store_for(tmp_path)
    register_external_ip_pool(store)
    reservation, _ = reserve_external_address(store, UID_ONE, POOL_UID)

    with pytest.raises(StateError, match="identity does not match"):
        store.release_external_ip(UID_ONE, UID_TWO, TENANT_ONE, POOL_UID)

    released, changed = store.release_external_ip(UID_ONE, POOL_UID, TENANT_ONE, POOL_UID)
    absent, unchanged = store.release_external_ip(UID_ONE, POOL_UID, TENANT_ONE, POOL_UID)

    assert released == reservation
    assert changed is True
    assert absent is None
    assert unchanged is False
    with sqlite3.connect(store.path) as connection:
        assert connection.execute("SELECT count(*) FROM external_ips").fetchone()[0] == 0


def test_external_ip_reservation_check_mode_does_not_write(tmp_path):
    store = store_for(tmp_path)
    register_external_ip_pool(store)

    candidate, would_change = reserve_external_address(
        store, UID_ONE, POOL_UID, check_mode=True
    )
    with sqlite3.connect(store.path) as connection:
        assert connection.execute("SELECT count(*) FROM external_ips").fetchone()[0] == 0

    assert ipaddress.ip_address(candidate["address"]) in ipaddress.ip_network(
        POOL_CIDR, strict=True
    )
    assert would_change is True


def test_external_ip_pool_cannot_be_deleted_while_addresses_are_reserved(tmp_path):
    store = store_for(tmp_path)
    pool, _ = register_external_ip_pool(store)
    reserve_external_address(store, UID_ONE, POOL_UID)

    with pytest.raises(StateError, match="ExternalIP reservation"):
        store.delete_external_ip_pool(
            POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv4", [POOL_CIDR]
        )

    store.release_external_ip(UID_ONE, POOL_UID, TENANT_ONE, POOL_UID)
    deleted, changed = store.delete_external_ip_pool(
        POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv4", [POOL_CIDR]
    )
    assert deleted == pool
    assert changed is True


@pytest.mark.parametrize(
    ("lease", "expected"),
    [
        (
            {"ip_address": "10.0.1.22", "mac_address": "aa:bb:cc:dd:ee:ff"},
            {
                "changed": False,
                "found": True,
                "lease": {"ip_address": "10.0.1.22", "mac_address": "aa:bb:cc:dd:ee:ff"},
            },
        ),
        (None, {"changed": False, "found": False}),
    ],
)
def test_query_dhcp_lease_module_dispatches_read_only_lookup(
    monkeypatch, lease, expected
):
    module = importlib.import_module(
        "ansible_collections.osac.templates.plugins.modules.agentless_net_state"
    )

    class ModuleExit(Exception):
        pass

    calls = {}
    module_object = SimpleNamespace(
        params={
            "action": "query_dhcp_lease",
            "state_file": "/unused/state.sqlite3",
            "uid": UID_TWO,
            "tenant_id": TENANT_ONE,
        },
        check_mode=True,
        exit_json=lambda **kwargs: (_ for _ in ()).throw(ModuleExit(kwargs)),
        fail_json=lambda **kwargs: pytest.fail(f"unexpected module error: {kwargs}"),
    )
    monkeypatch.setattr(
        module,
        "AnsibleModule",
        lambda **kwargs: calls.update(kwargs) or module_object,
    )
    store = Mock()
    store.query_dhcp_lease.return_value = lease
    monkeypatch.setattr(module, "StateStore", lambda path: store)

    with pytest.raises(ModuleExit) as result:
        module.main()

    assert result.value.args[0] == expected
    store.query_dhcp_lease.assert_called_once_with(UID_TWO, TENANT_ONE)
    assert not any(
        condition[:2] == ("action", "query_dhcp_lease")
        and "mac_address" in condition[2]
        for condition in calls["required_if"]
    )
    assert calls["supports_check_mode"] is True


def test_get_network_attachment_module_returns_the_saved_reservation(monkeypatch):
    module = importlib.import_module(
        "ansible_collections.osac.templates.plugins.modules.agentless_net_state"
    )
    saved = {
        "uid": NETWORK_ATTACHMENT_ID,
        "tenant_id": TENANT_ONE,
        "address": "10.0.1.2",
        "phase": "ready",
    }

    class ModuleExit(Exception):
        pass

    module_object = SimpleNamespace(
        params={
            "action": "get_network_attachment",
            "state_file": "/unused/state.sqlite3",
            "uid": NETWORK_ATTACHMENT_ID,
            "tenant_id": TENANT_ONE,
        },
        check_mode=False,
        exit_json=lambda **kwargs: (_ for _ in ()).throw(ModuleExit(kwargs)),
        fail_json=Mock(),
    )
    monkeypatch.setattr(module, "AnsibleModule", lambda **_kwargs: module_object)
    store = Mock()
    store.get_network_attachment.return_value = saved
    monkeypatch.setattr(module, "StateStore", lambda _path: store)

    with pytest.raises(ModuleExit) as result:
        module.main()

    store.get_network_attachment.assert_called_once_with(NETWORK_ATTACHMENT_ID, TENANT_ONE)
    assert result.value.args[0] == {
        "changed": False,
        "found": True,
        "attachment": saved,
    }
    module_object.fail_json.assert_not_called()


@pytest.mark.parametrize(
    ("action", "method", "result", "expected", "expected_call"),
    [
        (
            "mark_network_attachment_ready",
            "mark_network_attachment_ready",
            ({"uid": NETWORK_ATTACHMENT_ID, "phase": "ready"}, True),
            {
                "changed": True,
                "attachment": {"uid": NETWORK_ATTACHMENT_ID, "phase": "ready"},
            },
            (NETWORK_ATTACHMENT_ID, TENANT_ONE),
        ),
        (
            "mark_network_attachment_ready",
            "mark_network_attachment_ready",
            (None, False),
            {"changed": False, "attachment": {}},
            (NETWORK_ATTACHMENT_ID, TENANT_ONE),
        ),
        (
            "begin_delete_network_attachment",
            "begin_delete_network_attachment",
            {"uid": NETWORK_ATTACHMENT_ID, "phase": "deleting"},
            {
                "changed": True,
                "found": True,
                "attachment": {"uid": NETWORK_ATTACHMENT_ID, "phase": "deleting"},
            },
            (NETWORK_ATTACHMENT_ID, TENANT_ONE, UID_ONE),
        ),
        (
            "finish_delete_network_attachment",
            "finish_delete_network_attachment",
            ({"uid": NETWORK_ATTACHMENT_ID, "phase": "deleting"}, True, False),
            {"changed": True, "found": True},
            (NETWORK_ATTACHMENT_ID, TENANT_ONE, None),
        ),
    ],
)
def test_network_attachment_write_actions_pass_check_mode_to_store(
    action, method, result, expected, expected_call, monkeypatch
):
    module = importlib.import_module(
        "ansible_collections.osac.templates.plugins.modules.agentless_net_state"
    )

    class ModuleExit(Exception):
        pass

    calls = {}
    module_object = SimpleNamespace(
        params={
            "action": action,
            "state_file": "/unused/state.sqlite3",
            "uid": NETWORK_ATTACHMENT_ID,
            "tenant_id": TENANT_ONE,
            "virtual_network_uid": UID_ONE,
            "dhcp_supervisor": None,
        },
        check_mode=True,
        exit_json=lambda **kwargs: (_ for _ in ()).throw(ModuleExit(kwargs)),
        fail_json=lambda **kwargs: pytest.fail(f"unexpected module error: {kwargs}"),
    )
    monkeypatch.setattr(
        module, "AnsibleModule", lambda **kwargs: calls.update(kwargs) or module_object
    )
    store = Mock()
    getattr(store, method).return_value = result
    monkeypatch.setattr(module, "StateStore", lambda _path: store)

    with pytest.raises(ModuleExit) as exited:
        module.main()

    assert exited.value.args[0] == expected
    getattr(store, method).assert_called_once_with(*expected_call, check_mode=True)
    assert calls["supports_check_mode"] is True


@pytest.mark.parametrize(
    ("action", "method", "result", "expected"),
    [
        (
            "reserve_external_ip",
            "reserve_external_ip",
            {"uid": UID_ONE, "address": "198.51.100.1"},
            {"changed": True, "backend_network_id": UID_ONE, "external_ip": {"uid": UID_ONE, "address": "198.51.100.1"}},
        ),
        (
            "release_external_ip",
            "release_external_ip",
            None,
            {"changed": False, "backend_network_id": UID_ONE},
        ),
    ],
)
def test_external_ip_actions_return_state_results(action, method, result, expected, monkeypatch):
    module = importlib.import_module(
        "ansible_collections.osac.templates.plugins.modules.agentless_net_state"
    )

    class ModuleExit(Exception):
        pass

    def exit_json(**kwargs):
        raise ModuleExit(kwargs)

    module_object = SimpleNamespace(
        params={
            "action": action,
            "state_file": "/unused/state.sqlite3",
            "uid": UID_ONE,
            "fulfillment_id": UID_TWO,
            "tenant_id": TENANT_ONE,
            "pool_uid": POOL_UID,
            "pool_fulfillment_id": POOL_FULFILLMENT_ID,
            "pool_tenant_id": TENANT_ONE,
            "pool_cidr": POOL_CIDR,
        },
        check_mode=False,
        exit_json=exit_json,
        fail_json=lambda **kwargs: pytest.fail(f"unexpected module error: {kwargs}"),
    )
    monkeypatch.setattr(module, "AnsibleModule", lambda **kwargs: module_object)
    store = Mock()
    getattr(store, method).return_value = (result, expected["changed"])
    monkeypatch.setattr(module, "StateStore", lambda path: store)

    with pytest.raises(ModuleExit) as returned:
        module.main()

    assert returned.value.args[0] == expected
    getattr(store, method).assert_called_once()


def test_management_upgrade_preserves_existing_tenant_attachment(tmp_path, monkeypatch):
    store = prepare_attachment_state(tmp_path, monkeypatch)
    context = external_ip_attachment_context(store)
    attachment, changed = store.ensure_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE, context, "eth0"
    )
    assert changed is True

    assert attachment_column_notnull(store)["virtual_network_uid"] == 1
    StateStore(store.path).ensure_external_ip_pool(
        POOL_UID, POOL_FULFILLMENT_ID, "shared", "IPv4", [POOL_CIDR], check_mode=True
    )
    assert attachment_column_notnull(store)["virtual_network_uid"] == 1

    assert StateStore(store.path).prepare_management_attachment_state() is True
    assert attachment_column_notnull(store)["virtual_network_uid"] == 0
    assert attachment_column_notnull(store)["subnet_uid"] == 0
    with sqlite3.connect(store.path) as connection:
        assert connection.execute("PRAGMA user_version").fetchone()[0] == 1
        assert connection.execute(
            "SELECT key, value FROM state_metadata"
        ).fetchall() == [("contract", "network-manager-api-id-v1")]

    reopened = StateStore(store.path)
    retried, changed = reopened.ensure_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE, context, "eth0"
    )
    assert changed is False
    assert retried == attachment

    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "delete_external_ip_attachment",
        lambda *_args, **_kwargs: True,
    )
    removed, changed = reopened.delete_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    )
    assert changed is True
    assert removed["phase"] == "deleting"
    assert reopened.release_external_ip(
        UID_THREE, EXTERNAL_IP_FULFILLMENT_ID, TENANT_ONE, POOL_UID
    )[1] is True


def test_management_upgrade_rolls_back_and_is_repeatable(tmp_path, monkeypatch):
    store = prepare_attachment_state(tmp_path, monkeypatch)
    context = external_ip_attachment_context(store)
    attachment, _ = store.ensure_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE, context, "eth0"
    )
    original_database = store.path.read_bytes()

    real_validator = StateStore._validate_external_ip_attachment_schema

    def fail_after_rebuild(connection):
        if (
            StateStore._attachments_layout(connection)
            == agentless_net_state.ATTACHMENTS_MANAGEMENT_CAPABLE_LAYOUT
        ):
            raise StateCorrupt("injected rebuild failure")
        real_validator(connection)

    monkeypatch.setattr(
        StateStore,
        "_validate_external_ip_attachment_schema",
        staticmethod(fail_after_rebuild),
    )
    with pytest.raises(StateCorrupt, match="injected rebuild failure"):
        store.prepare_management_attachment_state()
    assert store.path.read_bytes() == original_database
    monkeypatch.undo()

    with sqlite3.connect(store.path) as connection:
        row = connection.execute(
            "SELECT virtual_network_uid, payload FROM attachments WHERE uid = ?",
            (ATTACHMENT_UID,),
        ).fetchone()
    assert row[0] == UID_ONE
    assert json.loads(row[1]) == attachment

    assert StateStore(store.path).prepare_management_attachment_state() is True
    assert StateStore(store.path).prepare_management_attachment_state() is False


def test_read_only_lookup_during_management_schema_upgrade(tmp_path, monkeypatch):
    store = prepare_attachment_state(tmp_path, monkeypatch)
    expected_subnet = store.get_subnet(UID_TWO, TENANT_ONE)
    assert expected_subnet is not None
    with sqlite3.connect(store.path) as connection:
        assert connection.execute("PRAGMA journal_mode=WAL").fetchone()[0] == "wal"

    real_layout = StateStore._attachments_layout
    migrate = {"done": False}

    def layout_with_migration(connection):
        layout = real_layout(connection)
        if not migrate["done"]:
            migrate["done"] = True
            assert StateStore(store.path).prepare_management_attachment_state() is True
        return layout

    monkeypatch.setattr(
        StateStore, "_attachments_layout", staticmethod(layout_with_migration)
    )

    assert store.get_subnet(UID_TWO, TENANT_ONE) == expected_subnet
    assert migrate["done"] is True
    assert attachment_column_notnull(store)["virtual_network_uid"] == 0
    assert attachment_column_notnull(store)["subnet_uid"] == 0


def test_management_attachment_reserves_and_reloads_without_tenant_state(tmp_path, monkeypatch):
    store = prepare_management_attachment_state(tmp_path, monkeypatch)
    context = external_ip_attachment_context(store, management=True)

    attachment, changed = store.reserve_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        management_provider(),
    )

    assert changed is True
    assert attachment["phase"] == "provisioning"
    assert attachment["virtual_network_uid"] is None
    assert attachment["subnet_uid"] is None
    assert attachment["provider"] == management_provider()
    with sqlite3.connect(store.path) as connection:
        assert connection.execute(
            "SELECT virtual_network_uid, subnet_uid FROM attachments WHERE uid = ?",
            (ATTACHMENT_UID,),
        ).fetchone() == (None, None)
        assert connection.execute("SELECT count(*) FROM attachments").fetchone() == (1,)

    reopened = StateStore(store.path)
    assert reopened.get_management_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    ) == attachment

    retried, changed = reopened.reserve_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        management_provider(),
    )
    assert changed is False
    assert retried == attachment


def test_management_reservation_check_mode_returns_saved_ready_row(tmp_path, monkeypatch):
    store = prepare_management_attachment_state(tmp_path, monkeypatch)
    context = external_ip_attachment_context(store, management=True)
    original_database = store.path.read_bytes()

    requested, changed = store.reserve_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        management_provider(),
        check_mode=True,
    )
    assert changed is True
    assert requested["phase"] == "provisioning"
    assert store.path.read_bytes() == original_database
    assert store.get_management_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    ) is None

    saved, changed = store.reserve_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        management_provider(),
    )
    assert changed is True
    ready, changed = store.mark_management_external_ip_attachment_ready(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    )
    assert changed is True
    assert ready["phase"] == "ready"
    assert saved["phase"] == "provisioning"
    saved_database = store.path.read_bytes()

    predicted, changed = store.reserve_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        management_provider(),
        check_mode=True,
    )
    assert changed is False
    assert predicted == ready
    assert store.path.read_bytes() == saved_database


@pytest.mark.parametrize(
    "context_mutation, message",
    [
        (lambda store: external_ip_attachment_context(store, management=True, target_ip="192.0.2.11"), "identity does not match saved state"),
        (
            lambda store: {
                **external_ip_attachment_context(store, management=True),
                "destination": {
                    "address": "192.0.2.10",
                    "routing_domain": {
                        "type": "provider_management",
                        "virtual_network_id": UID_ONE,
                    },
                },
            },
            "provider management destination has an invalid shape",
        ),
        (
            lambda store: {
                **external_ip_attachment_context(store, management=True),
                "destination": {
                    "address": "192.0.2.10",
                    "routing_domain": {"type": "hub_network"},
                },
            },
            "routing domain type is unsupported",
        ),
    ],
    ids=["changed-destination", "fake-tenant-id", "unknown-routing-domain"],
)
def test_management_attachment_rejects_changed_or_malformed_context(
    tmp_path, monkeypatch, context_mutation, message
):
    store = prepare_management_attachment_state(tmp_path, monkeypatch)
    context = external_ip_attachment_context(store, management=True)
    attachment, _ = store.reserve_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        management_provider(),
    )

    with pytest.raises(StateError, match=message):
        store.reserve_management_external_ip_attachment(
            ATTACHMENT_UID,
            ATTACHMENT_FULFILLMENT_ID,
            TENANT_ONE,
            context_mutation(store),
            management_provider(),
        )

    assert store.get_management_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    ) == attachment


def test_management_attachment_rejects_changed_provider_and_wrong_tenant(tmp_path, monkeypatch):
    store = prepare_management_attachment_state(tmp_path, monkeypatch)
    context = external_ip_attachment_context(store, management=True)
    attachment, _ = store.reserve_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        management_provider(),
    )

    with pytest.raises(StateError, match="identity does not match saved state"):
        store.reserve_management_external_ip_attachment(
            ATTACHMENT_UID,
            ATTACHMENT_FULFILLMENT_ID,
            TENANT_ONE,
            context,
            management_provider(host_name="net-node-2.example.test"),
        )
    with pytest.raises(StateError, match="tenant does not match"):
        store.reserve_management_external_ip_attachment(
            ATTACHMENT_UID,
            ATTACHMENT_FULFILLMENT_ID,
            TENANT_TWO,
            context,
            management_provider(),
        )

    assert store.get_management_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    ) == attachment


def test_management_attachment_rejects_duplicate_fulfillment_id_and_claim(tmp_path, monkeypatch):
    store = prepare_management_attachment_state(tmp_path, monkeypatch)
    context = external_ip_attachment_context(store, management=True)
    store.reserve_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        management_provider(),
    )
    other_uid = "88888888-8888-4888-8888-888888888888"
    other_fulfillment_id = "99999999-9999-4999-8999-999999999999"
    reserve_external_address(store, other_uid, other_fulfillment_id)
    other_context = external_ip_attachment_context(store, management=True, external_ip_uid=other_uid)

    with pytest.raises(StateError, match="Fulfillment identity is already reserved"):
        store.reserve_management_external_ip_attachment(
            other_uid,
            ATTACHMENT_FULFILLMENT_ID,
            TENANT_ONE,
            other_context,
            management_provider(),
        )
    with pytest.raises(StateError, match="already reserved"):
        store.reserve_management_external_ip_attachment(
            other_uid,
            other_fulfillment_id,
            TENANT_ONE,
            context,
            management_provider(),
        )


def test_management_attachment_conflicts_with_tenant_attachment_both_orders(tmp_path, monkeypatch):
    store = prepare_attachment_state(tmp_path, monkeypatch)
    assert store.prepare_management_attachment_state() is True
    tenant_context = external_ip_attachment_context(store)
    management_context = external_ip_attachment_context(store, management=True)

    store.ensure_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE, tenant_context, "eth0"
    )
    with pytest.raises(StateError, match="already reserved"):
        store.reserve_management_external_ip_attachment(
            "88888888-8888-4888-8888-888888888888",
            "88888888-8888-4888-8888-888888888888",
            TENANT_ONE,
            management_context,
            management_provider(),
        )

    other_store = prepare_attachment_state(tmp_path / "reverse", monkeypatch)
    assert other_store.prepare_management_attachment_state() is True
    other_store.reserve_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        external_ip_attachment_context(other_store, management=True),
        management_provider(),
    )
    with pytest.raises(StateError, match="already reserved"):
        other_store.ensure_external_ip_attachment(
            "88888888-8888-4888-8888-888888888888",
            "88888888-8888-4888-8888-888888888888",
            TENANT_ONE,
            external_ip_attachment_context(other_store),
            "eth0",
        )


def test_management_attachment_conflicts_with_nat_gateway_both_orders(tmp_path, monkeypatch):
    store = prepare_nat_gateway_state(tmp_path, monkeypatch)
    assert store.prepare_management_attachment_state() is True
    store.ensure_nat_gateway(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        nat_gateway_context(store),
        "eth0",
    )
    with pytest.raises(StateError, match="already reserved"):
        store.reserve_management_external_ip_attachment(
            ATTACHMENT_UID,
            "88888888-8888-4888-8888-888888888888",
            TENANT_ONE,
            external_ip_attachment_context(store, management=True),
            management_provider(),
        )

    other_store = prepare_nat_gateway_state(tmp_path / "reverse", monkeypatch)
    assert other_store.prepare_management_attachment_state() is True
    other_store.reserve_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        external_ip_attachment_context(other_store, management=True),
        management_provider(),
    )
    with pytest.raises(StateError, match="already reserved"):
        other_store.ensure_nat_gateway(
            ATTACHMENT_UID,
            "88888888-8888-4888-8888-888888888888",
            TENANT_ONE,
            nat_gateway_context(other_store),
            "eth0",
        )


def test_management_attachment_cleanup_retains_path_and_claim(tmp_path, monkeypatch):
    store = prepare_management_attachment_state(tmp_path, monkeypatch)
    context = external_ip_attachment_context(store, management=True)
    store.reserve_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        management_provider(),
    )

    assert store.mark_management_external_ip_attachment_ready(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    )[1] is True
    assert store.mark_management_external_ip_attachment_ready(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    )[1] is False

    deleting, changed = store.begin_delete_management_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    )
    assert changed is True
    assert deleting["phase"] == "deleting"
    assert deleting["provider"] == management_provider()
    assert deleting["context"] == context

    reopened = StateStore(store.path)
    recovered = reopened.get_management_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    )
    assert recovered["phase"] == "deleting"
    assert recovered["provider"] == management_provider()
    with pytest.raises(StateError, match="already deleting"):
        reopened.mark_management_external_ip_attachment_ready(
            ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
        )
    with pytest.raises(StateError, match="ExternalIPAttachment"):
        reopened.release_external_ip(
            UID_THREE, EXTERNAL_IP_FULFILLMENT_ID, TENANT_ONE, POOL_UID
        )
    assert reopened.begin_delete_management_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    ) == (recovered, True)
    assert reopened.finish_delete_management_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE, check_mode=True
    ) == (recovered, True)
    assert reopened.get_management_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    ) == recovered

    finished, changed = reopened.finish_delete_management_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    )
    assert changed is True
    assert finished["uid"] == ATTACHMENT_UID
    assert reopened.finish_delete_management_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    ) == (None, False)
    assert reopened.get_management_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    ) is None
    with pytest.raises(StateError, match="was deleted"):
        reopened.reserve_management_external_ip_attachment(
            ATTACHMENT_UID,
            ATTACHMENT_FULFILLMENT_ID,
            TENANT_ONE,
            context,
            management_provider(),
        )
    assert reopened.release_external_ip(
        UID_THREE, EXTERNAL_IP_FULFILLMENT_ID, TENANT_ONE, POOL_UID
    )[1] is True


def test_management_attach_lifecycle_reserves_reconciles_and_marks_ready(
    tmp_path, monkeypatch
):
    store, events = prepare_management_lifecycle(tmp_path, monkeypatch)
    context = external_ip_attachment_context(store, management=True)

    ready, changed = store.ensure_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        "eth0",
        "net-node-1.example.test",
    )
    assert changed is True
    assert ready["phase"] == "ready"
    assert ready["provider"] == {
        "host_name": "net-node-1.example.test",
        "host_interface": "eth1",
        "external_interface": "eth0",
        "tenant_interfaces": [],
    }
    kinds = [event[0] for event in events]
    assert kinds == ["preflight", "reconcile"]
    preflight_attachment = events[0][1]
    assert preflight_attachment["provider"]["host_interface"] == "eth1"
    assert store.get_management_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    )["phase"] == "ready"


def test_management_attach_prepares_the_state_layout_itself(tmp_path, monkeypatch):
    events = []
    store = store_for(tmp_path)
    register_external_ip_pool(store)
    reserve_external_address(store, UID_THREE, EXTERNAL_IP_FULFILLMENT_ID)
    _stub_management_lifecycle(monkeypatch, events)
    assert attachment_column_notnull(store)["virtual_network_uid"] == 1
    context = external_ip_attachment_context(store, management=True)

    ready, changed = store.ensure_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        "eth0",
        "net-node-1.example.test",
    )
    assert changed is True
    with sqlite3.connect(store.path) as connection:
        layout = store._attachments_layout(connection)
    assert layout == agentless_net_state.ATTACHMENTS_MANAGEMENT_CAPABLE_LAYOUT
    assert attachment_column_notnull(store)["virtual_network_uid"] == 0
    assert ready["phase"] == "ready"


def test_management_attach_retry_reuses_the_saved_path(tmp_path, monkeypatch):
    store, events = prepare_management_lifecycle(tmp_path, monkeypatch)
    context = external_ip_attachment_context(store, management=True)
    store.ensure_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        "eth0",
        "net-node-1.example.test",
    )
    events.clear()
    verify_calls = []
    monkeypatch.setattr(
        agentless_net_state,
        "_verify_management_tenant_links",
        lambda links: (verify_calls.append(links), [])[1],
    )

    ready, changed = store.ensure_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        "eth0",
        "net-node-1.example.test",
    )
    assert changed is False
    assert ready["phase"] == "ready"
    assert ready["provider"]["host_interface"] == "eth1"
    assert verify_calls == []
    assert [event[0] for event in events] == ["preflight", "reconcile"]
    preflight_attachment = events[0][1]
    assert preflight_attachment["provider"] == ready["provider"]


def test_management_attach_retry_rejects_a_changed_egress_route(tmp_path, monkeypatch):
    store, events = prepare_management_lifecycle(tmp_path, monkeypatch)
    context = external_ip_attachment_context(store, management=True)
    store.ensure_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        "eth0",
        "net-node-1.example.test",
    )
    events.clear()
    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "resolve_management_egress",
        lambda _vip: "eth2",
    )

    with pytest.raises(
        agentless_net_state.RetryableStateError, match="saved egress interface"
    ):
        store.ensure_management_external_ip_attachment(
            ATTACHMENT_UID,
            ATTACHMENT_FULFILLMENT_ID,
            TENANT_ONE,
            context,
            "eth0",
            "net-node-1.example.test",
        )
    assert events == []
    assert store.get_management_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    )["phase"] == "ready"


def test_management_attach_retry_rejects_a_changed_net_node(tmp_path, monkeypatch):
    store, _events = prepare_management_lifecycle(tmp_path, monkeypatch)
    context = external_ip_attachment_context(store, management=True)
    store.ensure_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        "eth0",
        "net-node-1.example.test",
    )

    with pytest.raises(StateError, match="net-node does not match"):
        store.ensure_management_external_ip_attachment(
            ATTACHMENT_UID,
            ATTACHMENT_FULFILLMENT_ID,
            TENANT_ONE,
            context,
            "eth0",
            "net-node-2.example.test",
        )
    with pytest.raises(StateError, match="identity does not match"):
        store.ensure_management_external_ip_attachment(
            ATTACHMENT_UID,
            ATTACHMENT_FULFILLMENT_ID,
            TENANT_ONE,
            context,
            "eth9",
            "net-node-1.example.test",
        )


def test_management_attach_preflight_failure_writes_no_state(tmp_path, monkeypatch):
    store, events = prepare_management_lifecycle(tmp_path, monkeypatch)
    context = external_ip_attachment_context(store, management=True)
    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "preflight_management_external_ip_attachment",
        lambda _attachment: (_ for _ in ()).throw(
            agentless_net_state.agentless_net_external_ip.ExternalIPProviderError(
                "host links are not ready"
            )
        ),
    )

    with pytest.raises(
        agentless_net_state.RetryableStateError, match="host links are not ready"
    ):
        store.ensure_management_external_ip_attachment(
            ATTACHMENT_UID,
            ATTACHMENT_FULFILLMENT_ID,
            TENANT_ONE,
            context,
            "eth0",
            "net-node-1.example.test",
        )
    assert store.get_management_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    ) is None
    with sqlite3.connect(store.path) as connection:
        assert connection.execute("SELECT count(*) FROM attachments").fetchone() == (0,)
    assert [event[0] for event in events] == []


def test_management_attach_reconcile_failure_keeps_the_claim_and_converges(
    tmp_path, monkeypatch
):
    store, events = prepare_management_lifecycle(tmp_path, monkeypatch)
    context = external_ip_attachment_context(store, management=True)

    def failing_reconcile(*_args, **_kwargs):
        events.append(("reconcile",))
        raise agentless_net_state.agentless_net_external_ip.ExternalIPProviderError(
            "route did not converge"
        )

    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "reconcile_management_external_ip_attachment",
        failing_reconcile,
    )
    with pytest.raises(
        agentless_net_state.RetryableStateError, match="route did not converge"
    ):
        store.ensure_management_external_ip_attachment(
            ATTACHMENT_UID,
            ATTACHMENT_FULFILLMENT_ID,
            TENANT_ONE,
            context,
            "eth0",
            "net-node-1.example.test",
        )
    saved = store.get_management_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    )
    assert saved["phase"] == "provisioning"
    with pytest.raises(StateError, match="still has an ExternalIPAttachment"):
        store.release_external_ip(
            UID_THREE, EXTERNAL_IP_FULFILLMENT_ID, TENANT_ONE, POOL_UID
        )

    # A pending ready transition reports changed in check mode without
    # driving the provider or writing state.
    predicted, predicted_changed = store.ensure_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        "eth0",
        "net-node-1.example.test",
        check_mode=True,
    )
    assert predicted_changed is True
    assert predicted["phase"] == "provisioning"
    assert [event[0] for event in events] == ["preflight", "reconcile", "preflight"]
    assert (
        store.get_management_external_ip_attachment(
            ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
        )["phase"]
        == "provisioning"
    )

    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "reconcile_management_external_ip_attachment",
        lambda *_args, **_kwargs: False,
    )
    ready, changed = store.ensure_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        "eth0",
        "net-node-1.example.test",
    )
    assert changed is True
    assert ready["phase"] == "ready"
    assert ready["provider"] == saved["provider"]

    # A converged ready row reports unchanged in check mode.
    converged, converged_changed = store.ensure_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        "eth0",
        "net-node-1.example.test",
        check_mode=True,
    )
    assert converged_changed is False
    assert converged["phase"] == "ready"


def test_management_attach_rejects_tenant_contexts(tmp_path, monkeypatch):
    store, _events = prepare_management_lifecycle(tmp_path, monkeypatch)
    context = external_ip_attachment_context(store)

    with pytest.raises(StateError, match="tenant state actions"):
        store.ensure_management_external_ip_attachment(
            ATTACHMENT_UID,
            ATTACHMENT_FULFILLMENT_ID,
            TENANT_ONE,
            context,
            "eth0",
            "net-node-1.example.test",
        )
    with pytest.raises(StateError, match="tenant state actions"):
        store.delete_management_external_ip_attachment(
            ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE, context
        )


def test_management_attach_check_mode_writes_no_state(tmp_path, monkeypatch):
    store, events = prepare_management_lifecycle(tmp_path, monkeypatch)
    context = external_ip_attachment_context(store, management=True)
    original_database = store.path.read_bytes()

    predicted, changed = store.ensure_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        "eth0",
        "net-node-1.example.test",
        check_mode=True,
    )
    assert changed is True
    assert predicted["phase"] == "provisioning"
    assert predicted["provider"]["host_interface"] == "eth1"
    assert store.path.read_bytes() == original_database
    assert store.get_management_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    ) is None
    assert [event[0] for event in events] == ["preflight"]


def test_management_attach_route_drift_after_reservation_keeps_the_claim(
    tmp_path, monkeypatch
):
    store, events = prepare_management_lifecycle(tmp_path, monkeypatch)
    context = external_ip_attachment_context(store, management=True)
    resolve_calls = []

    def drifting_resolve(_vip):
        resolve_calls.append(_vip)
        return "eth1" if len(resolve_calls) == 1 else "eth2"

    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "resolve_management_egress",
        drifting_resolve,
    )

    with pytest.raises(
        agentless_net_state.RetryableStateError, match="saved egress interface"
    ):
        store.ensure_management_external_ip_attachment(
            ATTACHMENT_UID,
            ATTACHMENT_FULFILLMENT_ID,
            TENANT_ONE,
            context,
            "eth0",
            "net-node-1.example.test",
        )
    saved = store.get_management_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    )
    assert saved["phase"] == "provisioning"
    assert saved["provider"]["host_interface"] == "eth1"
    assert [event[0] for event in events] == ["preflight"]
    with pytest.raises(StateError, match="still has an ExternalIPAttachment"):
        store.release_external_ip(
            UID_THREE, EXTERNAL_IP_FULFILLMENT_ID, TENANT_ONE, POOL_UID
        )

    # A retry with a stable route converges on the same reserved claim.
    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "resolve_management_egress",
        lambda _vip: "eth1",
    )
    ready, changed = store.ensure_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        "eth0",
        "net-node-1.example.test",
    )
    assert changed is True
    assert ready["phase"] == "ready"
    assert ready["provider"] == saved["provider"]


def test_management_attach_check_mode_rejects_a_claimed_external_ip(
    tmp_path, monkeypatch
):
    store = prepare_nat_gateway_state(tmp_path, monkeypatch)
    store.ensure_nat_gateway(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        nat_gateway_context(store),
        "eth0",
    )
    _stub_management_lifecycle(monkeypatch, events := [])
    context = external_ip_attachment_context(store, management=True)
    original_database = store.path.read_bytes()
    # The attachments table still uses the tenant-only layout.
    assert attachment_column_notnull(store)["virtual_network_uid"] == 1

    with pytest.raises(StateError, match="already reserved"):
        store.ensure_management_external_ip_attachment(
            ATTACHMENT_UID,
            ATTACHMENT_FULFILLMENT_ID,
            TENANT_ONE,
            context,
            "eth0",
            "net-node-1.example.test",
            check_mode=True,
        )
    assert store.path.read_bytes() == original_database
    assert attachment_column_notnull(store)["virtual_network_uid"] == 1
    with sqlite3.connect(store.path) as connection:
        assert connection.execute("SELECT count(*) FROM attachments").fetchone() == (0,)
    assert [event[0] for event in events] == ["preflight"]


def test_management_attach_retry_retires_deleted_virtual_network_uplinks(
    tmp_path, monkeypatch
):
    store, events = prepare_management_lifecycle(tmp_path, monkeypatch)
    virtual_network = ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    uplink = virtual_network["uplink"]["host_interface"]
    monkeypatch.setattr(
        agentless_net_state,
        "_verify_management_tenant_links",
        lambda links: [link[1] for link in links],
    )
    context = external_ip_attachment_context(store, management=True)

    ready, _changed = store.ensure_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        "eth0",
        "net-node-1.example.test",
    )
    assert ready["provider"]["tenant_interfaces"] == [uplink]
    events.clear()

    # The VirtualNetwork deletion commits its tombstone while provider
    # cleanup is still running; the row stays until cleanup finishes.
    with sqlite3.connect(store.path) as connection:
        connection.execute(
            "INSERT INTO deleted_resources (kind, uid, tenant_id) VALUES (?, ?, ?)",
            ("VirtualNetwork", UID_ONE, TENANT_ONE),
        )

    store.ensure_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        "eth0",
        "net-node-1.example.test",
    )
    assert [event[0] for event in events] == ["preflight", "reconcile"]
    preflight_attachment, reconcile_attachment = events[0][1], events[1][1]
    assert preflight_attachment["provider"]["tenant_interfaces"] == []
    assert reconcile_attachment["provider"]["tenant_interfaces"] == []
    assert events[1][2] == [uplink]
    # The saved row keeps the full snapshot for detach.
    saved = store.get_management_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    )
    assert saved["phase"] == "ready"
    assert saved["provider"]["tenant_interfaces"] == [uplink]

    # Once the row is removed the same retry still retires the uplink.
    events.clear()
    with sqlite3.connect(store.path) as connection:
        connection.execute("DELETE FROM virtual_networks WHERE uid = ?", (UID_ONE,))
    store.ensure_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        "eth0",
        "net-node-1.example.test",
    )
    assert events[1][1]["provider"]["tenant_interfaces"] == []
    assert events[1][2] == [uplink]


def test_management_attach_retry_fails_when_a_saved_live_uplink_is_not_ready(
    tmp_path, monkeypatch
):
    store, _events = prepare_management_lifecycle(tmp_path, monkeypatch)
    virtual_network = ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    uplink = virtual_network["uplink"]["host_interface"]
    monkeypatch.setattr(
        agentless_net_state,
        "_verify_management_tenant_links",
        lambda links: [link[1] for link in links],
    )
    context = external_ip_attachment_context(store, management=True)
    store.ensure_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        "eth0",
        "net-node-1.example.test",
    )

    # The VirtualNetwork stays live but its host uplink disappeared.
    monkeypatch.setattr(
        agentless_net_state,
        "_verify_management_tenant_links",
        lambda links: (_ for _ in ()).throw(
            agentless_net_state.RetryableStateError(
                "AgentlessNet VirtualNetwork host uplink is not ready"
            )
        ),
    )
    with pytest.raises(
        agentless_net_state.RetryableStateError, match="host uplink is not ready"
    ):
        store.ensure_management_external_ip_attachment(
            ATTACHMENT_UID,
            ATTACHMENT_FULFILLMENT_ID,
            TENANT_ONE,
            context,
            "eth0",
            "net-node-1.example.test",
        )
    saved = store.get_management_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    )
    assert saved["phase"] == "ready"
    assert saved["provider"]["tenant_interfaces"] == [uplink]


def test_management_attach_retry_does_not_add_new_virtual_network_uplinks(
    tmp_path, monkeypatch
):
    store, events = prepare_management_lifecycle(tmp_path, monkeypatch)
    first = ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    first_uplink = first["uplink"]["host_interface"]
    monkeypatch.setattr(
        agentless_net_state,
        "_verify_management_tenant_links",
        lambda links: [link[1] for link in links],
    )
    context = external_ip_attachment_context(store, management=True)
    store.ensure_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        "eth0",
        "net-node-1.example.test",
    )
    events.clear()

    second = ensure_virtual_network(store, UID_TWO, "10.1.0.0/16")
    second_uplink = second["uplink"]["host_interface"]
    assert second_uplink != first_uplink

    store.ensure_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        "eth0",
        "net-node-1.example.test",
    )
    assert [event[0] for event in events] == ["preflight", "reconcile"]
    assert events[1][1]["provider"]["tenant_interfaces"] == [first_uplink]
    assert events[1][2] == []
    saved = store.get_management_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    )
    assert saved["provider"]["tenant_interfaces"] == [first_uplink]


def test_management_attach_cannot_resurrect_a_deleted_attachment(
    tmp_path, monkeypatch
):
    store, _events = prepare_management_lifecycle(tmp_path, monkeypatch)
    context = external_ip_attachment_context(store, management=True)
    store.ensure_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        "eth0",
        "net-node-1.example.test",
    )
    assert (
        store.delete_management_external_ip_attachment(
            ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE, context
        )
        is True
    )

    with pytest.raises(StateError, match="was deleted"):
        store.ensure_management_external_ip_attachment(
            ATTACHMENT_UID,
            ATTACHMENT_FULFILLMENT_ID,
            TENANT_ONE,
            context,
            "eth0",
            "net-node-1.example.test",
        )


def test_management_attach_rejects_a_destination_that_matches_a_reserved_address(
    tmp_path, monkeypatch
):
    store, _events = prepare_management_lifecycle(tmp_path, monkeypatch)
    context = external_ip_attachment_context(
        store, management=True, target_ip="198.51.100.1"
    )

    with pytest.raises(
        StateError, match="collides with a reserved ExternalIP"
    ):
        store.ensure_management_external_ip_attachment(
            ATTACHMENT_UID,
            ATTACHMENT_FULFILLMENT_ID,
            TENANT_ONE,
            context,
            "eth0",
            "net-node-1.example.test",
        )
    assert (
        store.get_management_external_ip_attachment(
            ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
        )
        is None
    )


def test_external_ip_allocation_skips_an_attachment_destination(
    tmp_path, monkeypatch
):
    store, _events = prepare_management_lifecycle(tmp_path, monkeypatch)
    context = external_ip_attachment_context(
        store, management=True, target_ip="198.51.100.2"
    )
    store.ensure_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        "eth0",
        "net-node-1.example.test",
    )

    second, changed = reserve_external_address(
        store,
        "55555555-5555-4555-8555-555555555555",
        "55555555-5555-4555-8555-555555555555",
    )
    assert changed is True
    assert second["address"] == "198.51.100.3"


def test_first_free_external_ip_skips_reserved_and_excluded_interleaved():
    assert (
        agentless_net_state._first_free_external_ip([5, 7], {6}, 5, 9) == 8
    )


def test_first_free_external_ip_returns_none_when_every_candidate_is_taken():
    assert agentless_net_state._first_free_external_ip([1, 2], {3}, 1, 4) is None


def test_management_reservation_rechecks_the_destination_collision(
    tmp_path, monkeypatch
):
    store, _events = prepare_management_lifecycle(tmp_path, monkeypatch)
    context = external_ip_attachment_context(store, management=True)
    context["destination"]["address"] = context["external_ip"]["address"]
    normalized = agentless_net_state._external_ip_attachment_context(
        context, TENANT_ONE
    )
    entry = agentless_net_state._external_ip_attachment_entry(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        normalized,
        management_provider(),
        "provisioning",
    )

    with pytest.raises(
        StateError, match="collides with a reserved ExternalIP"
    ):
        store._reserve_management_attachment_row(entry)
    with sqlite3.connect(store.path) as connection:
        assert connection.execute(
            "SELECT count(*) FROM attachments"
        ).fetchone() == (0,)


def test_management_detach_uses_the_saved_path_without_resolving(tmp_path, monkeypatch):
    store, events = prepare_management_lifecycle(tmp_path, monkeypatch)
    context = external_ip_attachment_context(store, management=True)
    store.ensure_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        "eth0",
        "net-node-1.example.test",
    )
    events.clear()
    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "resolve_management_egress",
        lambda _vip: pytest.fail("detach must not resolve the management route"),
    )

    assert (
        store.delete_management_external_ip_attachment(
            ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE, context
        )
        is True
    )
    assert [event[0] for event in events] == ["delete"]
    deleted_attachment = events[0][1]
    assert deleted_attachment["provider"]["host_interface"] == "eth1"
    assert store.get_management_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    ) is None
    with sqlite3.connect(store.path) as connection:
        tombstone = connection.execute(
            "SELECT tenant_id FROM deleted_resources WHERE kind = ? AND uid = ?",
            ("ExternalIPAttachment", ATTACHMENT_UID),
        ).fetchone()
    assert tombstone == (TENANT_ONE,)


def test_management_detach_cleanup_failure_retains_the_claim_and_converges(
    tmp_path, monkeypatch
):
    store, events = prepare_management_lifecycle(tmp_path, monkeypatch)
    context = external_ip_attachment_context(store, management=True)
    store.ensure_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        "eth0",
        "net-node-1.example.test",
    )
    events.clear()

    def failing_delete(_attachment):
        events.append(("delete",))
        raise agentless_net_state.agentless_net_external_ip.ExternalIPProviderError(
            "route remains after withdrawal"
        )

    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "delete_management_external_ip_attachment",
        failing_delete,
    )
    with pytest.raises(
        agentless_net_state.RetryableStateError,
        match="route remains after withdrawal",
    ):
        store.delete_management_external_ip_attachment(
            ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE, context
        )
    saved = store.get_management_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    )
    assert saved["phase"] == "deleting"
    with pytest.raises(StateError, match="still has an ExternalIPAttachment"):
        store.release_external_ip(
            UID_THREE, EXTERNAL_IP_FULFILLMENT_ID, TENANT_ONE, POOL_UID
        )

    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "delete_management_external_ip_attachment",
        lambda _attachment: False,
    )
    assert (
        store.delete_management_external_ip_attachment(
            ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE, context
        )
        is True
    )
    assert store.get_management_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    ) is None
    assert (
        store.release_external_ip(
            UID_THREE, EXTERNAL_IP_FULFILLMENT_ID, TENANT_ONE, POOL_UID
        )[1]
        is True
    )


def test_management_detach_without_saved_state_only_tombstones(tmp_path, monkeypatch):
    store, events = prepare_management_lifecycle(tmp_path, monkeypatch)
    context = external_ip_attachment_context(store, management=True)
    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "delete_management_external_ip_attachment",
        lambda _attachment: pytest.fail("no row means no host cleanup"),
    )

    assert (
        store.delete_management_external_ip_attachment(
            ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE, context
        )
        is False
    )
    with sqlite3.connect(store.path) as connection:
        assert connection.execute("SELECT count(*) FROM attachments").fetchone() == (0,)
        tombstone = connection.execute(
            "SELECT tenant_id FROM deleted_resources WHERE kind = ? AND uid = ?",
            ("ExternalIPAttachment", ATTACHMENT_UID),
        ).fetchone()
    assert tombstone == (TENANT_ONE,)
    with pytest.raises(StateError, match="was deleted"):
        store.ensure_management_external_ip_attachment(
            ATTACHMENT_UID,
            ATTACHMENT_FULFILLMENT_ID,
            TENANT_ONE,
            context,
            "eth0",
            "net-node-1.example.test",
        )


def test_management_attach_saves_verified_tenant_uplinks(tmp_path, monkeypatch):
    store, events = prepare_management_lifecycle(tmp_path, monkeypatch)
    virtual_network = ensure_virtual_network(store, UID_ONE, "10.0.0.0/16")
    seen = {}

    def verify(links):
        seen["links"] = links
        return [link[1] for link in links]

    monkeypatch.setattr(
        agentless_net_state, "_verify_management_tenant_links", verify
    )
    context = external_ip_attachment_context(store, management=True)

    ready, _changed = store.ensure_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        "eth0",
        "net-node-1.example.test",
    )
    host_interface = virtual_network["uplink"]["host_interface"]
    assert seen["links"] == [(UID_ONE, host_interface)]
    assert ready["provider"]["tenant_interfaces"] == [host_interface]
    preflight_attachment = events[0][1]
    assert preflight_attachment["provider"]["tenant_interfaces"] == [host_interface]


def test_management_attachment_does_not_pin_tenant_resources(tmp_path, monkeypatch):
    store = prepare_attachment_state(tmp_path, monkeypatch)
    assert store.prepare_management_attachment_state() is True
    store.reserve_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        external_ip_attachment_context(store, management=True, target_ip="10.0.1.10"),
        management_provider(),
    )
    monkeypatch.setattr(
        agentless_net_state, "prepare_subnet_delete_data_plane", lambda *_args: False
    )

    deleting, changed = store.prepare_delete_subnet(UID_TWO, TENANT_ONE, dhcp_supervisor="systemd")
    assert changed is True
    assert deleting["phase"] == "deleting"
    assert store.release_subnet(UID_TWO, TENANT_ONE)[1] is True


def test_management_actions_require_prepared_state(tmp_path, monkeypatch):
    store = store_for(tmp_path)
    register_external_ip_pool(store)
    reserve_external_address(store, UID_THREE, EXTERNAL_IP_FULFILLMENT_ID)

    with pytest.raises(StateError, match="management attachment state is not prepared"):
        store.reserve_management_external_ip_attachment(
            ATTACHMENT_UID,
            ATTACHMENT_FULFILLMENT_ID,
            TENANT_ONE,
            external_ip_attachment_context(store, management=True),
            management_provider(),
        )

    with sqlite3.connect(store.path) as connection:
        assert connection.execute("SELECT count(*) FROM attachments").fetchone() == (0,)
    assert attachment_column_notnull(store)["virtual_network_uid"] == 1
    assert StateStore(store.path).get_management_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    ) is None


def test_management_actions_check_mode_does_not_write(tmp_path, monkeypatch):
    store = prepare_management_attachment_state(tmp_path, monkeypatch)
    context = external_ip_attachment_context(store, management=True)
    provisioning, changed = store.reserve_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        management_provider(),
    )
    assert changed is True
    original_database = store.path.read_bytes()

    predicted, changed = store.mark_management_external_ip_attachment_ready(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE, check_mode=True
    )
    assert changed is True
    assert predicted == {**provisioning, "phase": "ready"}
    store.begin_delete_management_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE, check_mode=True
    )
    assert store.path.read_bytes() == original_database
    assert store.get_management_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    )["phase"] == "provisioning"

    ready, changed = store.mark_management_external_ip_attachment_ready(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    )
    assert changed is True
    assert ready["phase"] == "ready"
    ready_database = store.path.read_bytes()

    predicted, changed = store.mark_management_external_ip_attachment_ready(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE, check_mode=True
    )
    assert changed is False
    assert predicted == ready
    assert store.path.read_bytes() == ready_database


@pytest.mark.parametrize("include_context", [True, False], ids=["context", "no-context"])
def test_tenant_attachment_actions_reject_management_state(
    tmp_path, monkeypatch, include_context
):
    store = prepare_management_attachment_state(tmp_path, monkeypatch)
    context = external_ip_attachment_context(store, management=True)
    store.reserve_management_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        context,
        management_provider(),
    )

    with pytest.raises(StateError, match="management state actions"):
        store.delete_external_ip_attachment(
            ATTACHMENT_UID,
            ATTACHMENT_FULFILLMENT_ID,
            TENANT_ONE,
            context if include_context else None,
        )
    with pytest.raises(StateError, match="management state actions"):
        store.ensure_external_ip_attachment(
            ATTACHMENT_UID,
            ATTACHMENT_FULFILLMENT_ID,
            TENANT_ONE,
            context,
            "eth0",
        )


def test_tenant_delete_rechecks_destination_after_reload(tmp_path, monkeypatch):
    store = prepare_attachment_state(tmp_path, monkeypatch)
    assert store.prepare_management_attachment_state() is True
    management_context = external_ip_attachment_context(store, management=True)
    tenant_context = external_ip_attachment_context(store)

    original_lock = StateStore._resource_locked
    inject = {"done": False}

    @contextlib.contextmanager
    def lock_with_racing_management_reservation(self, uid):
        if not inject["done"]:
            inject["done"] = True
            StateStore(store.path).reserve_management_external_ip_attachment(
                ATTACHMENT_UID,
                ATTACHMENT_FULFILLMENT_ID,
                TENANT_ONE,
                management_context,
                management_provider(),
            )
        with original_lock(self, uid):
            yield

    monkeypatch.setattr(
        StateStore,
        "_resource_locked",
        lock_with_racing_management_reservation,
    )
    monkeypatch.setattr(
        agentless_net_state.agentless_net_external_ip,
        "delete_external_ip_attachment",
        lambda *_args, **_kwargs: pytest.fail(
            "tenant cleanup must not run for a management row"
        ),
    )

    with pytest.raises(StateError, match="management state actions"):
        store.delete_external_ip_attachment(
            ATTACHMENT_UID,
            ATTACHMENT_FULFILLMENT_ID,
            TENANT_ONE,
            tenant_context,
        )

    assert inject["done"] is True
    saved = StateStore(store.path).get_management_external_ip_attachment(
        ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
    )
    assert saved["phase"] == "provisioning"
    assert saved["external_address"] == management_context["external_ip"]["address"]
    with sqlite3.connect(store.path) as connection:
        assert connection.execute(
            "SELECT count(*) FROM deleted_resources WHERE kind = ? AND uid = ?",
            ("ExternalIPAttachment", ATTACHMENT_UID),
        ).fetchone() == (0,)


def test_management_lookup_rejects_tenant_attachment(tmp_path, monkeypatch):
    store = prepare_attachment_state(tmp_path, monkeypatch)
    assert store.prepare_management_attachment_state() is True
    store.ensure_external_ip_attachment(
        ATTACHMENT_UID,
        ATTACHMENT_FULFILLMENT_ID,
        TENANT_ONE,
        external_ip_attachment_context(store),
        "eth0",
    )

    with pytest.raises(StateError, match="not a management attachment"):
        store.get_management_external_ip_attachment(
            ATTACHMENT_UID, ATTACHMENT_FULFILLMENT_ID, TENANT_ONE
        )


def test_management_attachment_rejects_unsafe_provider_identifiers(tmp_path, monkeypatch):
    store = prepare_management_attachment_state(tmp_path, monkeypatch)
    context = external_ip_attachment_context(store, management=True)
    for provider in (
        management_provider(host_name="net node 1"),
        management_provider(host_name="net-node-1\n"),
        management_provider(external_interface="eth0; rm -rf /"),
        management_provider(host_interface="a" * 16),
    ):
        with pytest.raises(StateError, match="management provider"):
            store.reserve_management_external_ip_attachment(
                ATTACHMENT_UID,
                ATTACHMENT_FULFILLMENT_ID,
                TENANT_ONE,
                context,
                provider,
            )
    with sqlite3.connect(store.path) as connection:
        assert connection.execute("SELECT count(*) FROM attachments").fetchone() == (0,)


def test_management_layout_enforces_tenant_key_pair(tmp_path, monkeypatch):
    store = prepare_attachment_state(tmp_path, monkeypatch)
    assert store.prepare_management_attachment_state() is True

    with sqlite3.connect(store.path) as connection:
        connection.execute("PRAGMA foreign_keys = ON")
        with pytest.raises(sqlite3.IntegrityError, match="CHECK"):
            connection.execute(
                """INSERT INTO attachments
                   (uid, fulfillment_id, tenant_id, external_ip_uid,
                    virtual_network_uid, subnet_uid, external_address,
                    phase, payload)
                   VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)""",
                (
                    ATTACHMENT_UID,
                    ATTACHMENT_FULFILLMENT_ID,
                    TENANT_ONE,
                    UID_THREE,
                    UID_ONE,
                    None,
                    "198.51.100.200",
                    "provisioning",
                    "{}",
                ),
            )
