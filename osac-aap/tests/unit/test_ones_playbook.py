"""Run the ONES Fabric Manager role through the generic networking playbook.

Each case launches playbook_osac_network_task.yml in a child ansible-playbook
process with `-e @extravars`, as AAP runs a networking job, against the
stateful ONES double in ones_fake.py, and reads the set_stats artifacts
(osac_result / osac_error). No AAP, Kubernetes, switches or live ONES.
"""

from __future__ import annotations

import json
import os
import subprocess
import sys
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parent))
from ones_fake import PASSWORD, USER, Ones  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]
ANSIBLE_PLAYBOOK = Path(sys.executable).parent / "ansible-playbook"

VN = "3f1c9a2e-7b4d-4e8a-9c6f-0d2e4b6a8c10"
VN2 = "3f1c9a2e-0000-4e8a-9c6f-0d2e4b6a8c99"  # same leading (time) digits as VN
SUBNET = "8a2b4c6d-1e3f-4a5b-9c7d-2e4f6a8b0c12"
NA = "0f1e2d3c-4b5a-4968-8776-655443322110"
NATGW = "5d6a0f1e-2b3c-4d5e-8f90-a1b2c3d4e5f6"
EIP = "0e9d8c7b-6a5f-4e3d-8c2b-1a0f9e8d7c6b"
EIP_ADDRESS = "198.51.100.19"
EIPA = "1c2d3e4f-5a6b-4c7d-8e9f-0a1b2c3d4e5f"
POOL = "6e7f8a9b-0c1d-4e2f-8a3b-4c5d6e7f8a9b"
POOL_CIDR = "198.51.100.16/30"
HOST_ADDRESS = "10.0.1.17"
TENANTS = ["osaci6qdapcd", "osachdubzrn4", "osacx3tx2jfm", "osacrj3eaadc"]  # candidate names of VN
TENANT = TENANTS[0]
MARKER = f"osac-vn:{VN}"
MANAGER = {"name": "ones", "type": "fabric", "ansible_role": "osac.templates.ones"}


def snap(kind: str, api_id: str, cidr: str = "") -> dict:
    return {"apiVersion": "osac.openshift.io/v1alpha1", "kind": kind, "id": api_id,
            "metadata": {"name": f"{kind.lower()}-{api_id[:8]}", "namespace": "osac-networking"},
            "spec": {"ipv4Cidr": cidr} if cidr else {}}


def job(task: str, **extra) -> dict:
    base = {"manager": MANAGER, "task": task, "tenant": "tenant-a"}
    if task.endswith("virtual_network"):
        base["resource"] = snap("VirtualNetwork", extra.pop("vn", VN), "10.0.0.0/16")
    elif task.endswith("nat_gateway"):
        base["resource"] = snap("NATGateway", NATGW)
        base["virtual_network"] = snap("VirtualNetwork", VN, "10.0.0.0/16")
        base["external_ip"] = {"id": EIP, "address": extra.pop("address", EIP_ADDRESS)}
        base["nat_gateway_context"] = {"external_ip": {"address": EIP_ADDRESS, "state": "Allocated", "phase": "Ready"}}
    elif task.endswith("external_ip_pool"):
        base = {"manager": MANAGER, "task": task}
        pool = snap("ExternalIPPool", POOL)
        pool["spec"] = {"cidrs": [extra.pop("cidr", POOL_CIDR)]}
        base["resource"] = pool
    elif task in ("create_external_ip", "delete_external_ip"):
        base["resource"] = snap("ExternalIP", EIP)
        base["resource"]["spec"] = {"pool": POOL}
        pool = snap("ExternalIPPool", POOL)
        pool["spec"] = {"cidrs": [extra.pop("cidr", POOL_CIDR)]}
        base["external_ip_pool"] = pool
    elif task in ("attach_external_ip", "detach_external_ip"):
        base["resource"] = snap("ExternalIPAttachment", EIPA)
        base["external_ip"] = {"id": EIP, "address": extra.pop("address", EIP_ADDRESS)}
        base["destination"] = {"address": extra.pop("local", HOST_ADDRESS), "routing_domain": extra.pop("domain", {
            "type": "tenant_virtual_network", "virtual_network_id": VN, "subnet_id": SUBNET})}
    elif task.endswith("subnet"):
        base["resource"] = snap("Subnet", SUBNET, "10.0.1.0/24")
        base["virtual_network"] = snap("VirtualNetwork", VN, "10.0.0.0/16")
        base["ipam"] = {"gateway_ipv4": "10.0.1.1", "physical_ipv4_cidrs": ["10.0.1.128/26"]}
    else:
        host = extra.pop("host", "bm-host-1")
        iface = extra.pop("interface", {"type": "physical", "name": "eth0", "mac_address": "aa:bb:cc:00:00:01"})
        base["resource"] = snap("NetworkAttachment", NA)
        base["virtual_network"] = snap("VirtualNetwork", VN, "10.0.0.0/16")
        base["subnet"] = snap("Subnet", SUBNET, "10.0.1.0/24")
        base["target"] = {"kind": "BareMetalInstance", "id": NA, "host_name": host}
        base["network_attachment"] = {"subnet": SUBNET, "interface": iface}
    base.update(extra)
    return base


def env_for(ones: Ones, **overrides) -> dict:
    env = {
        "ONES_URL": ones.url, "ONES_FM_DIRECT_URL": ones.url, "ONES_USERNAME": USER,
        "ONES_PASSWORD": PASSWORD, "ONES_FABRIC": ones.fabric, "ONES_POLL_INTERVAL": "0",
        "ONES_WAIT_TIMEOUT": "30", "ONES_GATEWAY": "gw1",
    }
    env.update(overrides)
    return {k: v for k, v in env.items() if v is not None}


def run(tmp_path: Path, job_vars: dict, env: dict) -> tuple[int, dict, str]:
    extra = tmp_path / "extravars.json"
    extra.write_text(json.dumps({"osac_job_vars": job_vars}))
    environ = {k: v for k, v in os.environ.items() if not k.startswith(("ONES_", "NETRIS_"))}
    environ.update({
        "ANSIBLE_STDOUT_CALLBACK": "ansible.posix.json",
        "ANSIBLE_SHOW_CUSTOM_STATS": "true",
        "ANSIBLE_LOCALHOST_WARNING": "False",
        "ANSIBLE_INVENTORY_UNPARSED_WARNING": "False",
        "ANSIBLE_PYTHON_INTERPRETER": sys.executable,
        "OSAC_LAUNCH_EXTRA_VARS_PATH": str(extra),
    })
    environ.update(env)
    proc = subprocess.run(
        [str(ANSIBLE_PLAYBOOK), "-i", "localhost,", "-c", "local", "playbook_osac_network_task.yml", "-e", f"@{extra}"],
        cwd=ROOT, env=environ, capture_output=True, text=True, timeout=300,
    )
    assert "{" in proc.stdout, proc.stdout + proc.stderr
    doc = json.loads(proc.stdout[proc.stdout.index("{"):])
    return proc.returncode, doc.get("global_custom_stats") or {}, proc.stdout + proc.stderr


def ok(rc: int, stats: dict, log: str) -> dict:
    assert rc == 0, log
    assert "osac_error" not in stats, stats
    return stats.get("osac_result", {})


def error(rc: int, stats: dict, retryable: bool) -> str:
    assert rc != 0
    assert list(stats) == ["osac_error"], stats
    err = stats["osac_error"]
    assert set(err) == {"message", "retryable"}
    assert err["retryable"] is retryable, err
    assert PASSWORD not in err["message"]
    return err["message"]


@pytest.fixture
def ones():
    with Ones() as server:
        yield server


# ------------------------------------------------------------ VirtualNetwork
def test_create_virtual_network_creates_the_tenant_without_servers(tmp_path, ones):
    rc, stats, log = run(tmp_path, job("create_virtual_network"), env_for(ones))
    result = ok(rc, stats, log)
    tenant = ones.tenants[TENANT]
    assert result == {"backend_id": str(tenant["id"])}
    # No servers yet: ONES leaves the tenant at NOT_STARTED, and that is done.
    assert tenant["config_status"] == "2"
    assert MARKER in tenant["description"] and "tenant:tenant-a" in tenant["description"]
    # Async create, operation polled, raw token header (no Bearer).
    posts = [c for c in ones.calls if c[0] == "POST" and c[1].endswith("/tenants")]
    assert posts[0][3].get("Prefer") == "respond-async"
    assert posts[0][3].get("Idempotency-Key")
    assert any(c[1].startswith("/api/fm/operations/") for c in ones.calls)
    assert all(not str(c[3].get("authorization", "")).startswith("Bearer") for c in ones.calls)
    assert PASSWORD not in log


def test_create_virtual_network_rerun_writes_nothing(tmp_path, ones):
    ok(*run(tmp_path, job("create_virtual_network"), env_for(ones)))
    before = len(ones.writes())
    result = ok(*run(tmp_path, job("create_virtual_network"), env_for(ones)))
    assert len(ones.writes()) == before
    assert result == {"backend_id": str(ones.tenants[TENANT]["id"])}


def occupy(ones, description="someone else"):
    """Every candidate name of VN taken by another owner."""
    for name in TENANTS:
        ones.add_tenant(name, description=description)


def test_create_virtual_network_refuses_when_every_candidate_name_is_foreign(tmp_path, ones):
    occupy(ones, description=f"osac-vn:{VN2}")
    rc, stats, _ = run(tmp_path, job("create_virtual_network"), env_for(ones))
    assert "does not belong to this resource" in error(rc, stats, retryable=False)
    assert ones.writes() == []


def test_create_virtual_network_takes_the_next_name_when_the_first_is_foreign(tmp_path, ones):
    ones.add_tenant(TENANT, description=f"osac-vn:{VN2}")
    ok(*run(tmp_path, job("create_virtual_network"), env_for(ones)))
    assert MARKER in ones.tenants[TENANTS[1]]["description"]
    assert ones.tenants[TENANT]["description"] == f"osac-vn:{VN2}"
    # Later tasks find the tenant under the second name.
    assert ok(*run(tmp_path, job("create_subnet"), env_for(ones))) == {}
    ok(*run(tmp_path, job("delete_virtual_network"), env_for(ones)))
    assert TENANTS[1] not in ones.tenants and TENANT in ones.tenants


def test_a_freed_first_name_does_not_hide_our_tenant(tmp_path, ones):
    ones.add_tenant(TENANT, description=f"osac-vn:{VN2}")
    ok(*run(tmp_path, job("create_virtual_network"), env_for(ones)))
    del ones.tenants[TENANT]  # the other VirtualNetwork is deleted
    before = len(ones.writes())
    ok(*run(tmp_path, job("create_virtual_network"), env_for(ones)))
    assert len(ones.writes()) == before
    assert TENANT not in ones.tenants


def test_create_virtual_network_evpn_returns_the_vrf_vni(tmp_path, ones):
    rc, stats, log = run(tmp_path, job("create_virtual_network", network_type="evpn"), env_for(ones))
    result = ok(rc, stats, log)
    tenant = ones.tenants[TENANT]
    assert result == {"backend_id": str(tenant["id"]), "l3_vni": tenant["nsVniId"]}
    assert isinstance(result["l3_vni"], int)
    rerun = ok(*run(tmp_path, job("create_virtual_network", network_type="evpn"), env_for(ones)))
    assert rerun == result


def test_create_subnet_evpn_returns_the_vlan_vni(tmp_path, ones):
    ok(*run(tmp_path, job("create_virtual_network", network_type="evpn"), env_for(ones)))
    rc, stats, log = run(tmp_path, job("create_subnet", network_type="evpn"), env_for(ones))
    result = ok(rc, stats, log)
    assert result == {"network_segment": {"type": "evpn", "l2_vni": ones.tenants[TENANT]["vlanVniId"]}}
    assert isinstance(result["network_segment"]["l2_vni"], int)


def test_unknown_network_type_is_final(tmp_path, ones):
    rc, stats, _ = run(tmp_path, job("create_virtual_network", network_type="vlan"), env_for(ones))
    assert "evpn only" in error(rc, stats, retryable=False)
    assert ones.calls == []


def test_missing_settings_are_retryable(tmp_path, ones):
    rc, stats, _ = run(tmp_path, job("create_virtual_network"), env_for(ones, ONES_FABRIC=None, ONES_PASSWORD=None))
    message = error(rc, stats, retryable=True)
    assert "ONES_FABRIC" in message and "ONES_PASSWORD" in message


def test_wrong_password_is_retryable_and_not_echoed(tmp_path, ones):
    rc, stats, _ = run(tmp_path, job("create_virtual_network"), env_for(ones, ONES_PASSWORD="nope-secret"))
    message = error(rc, stats, retryable=True)
    assert "401" in message and "nope-secret" not in message


def test_unreachable_ones_is_retryable(tmp_path, ones):
    rc, stats, _ = run(tmp_path, job("create_virtual_network"), env_for(ones, ONES_URL="http://127.0.0.1:1"))
    assert "cannot reach ONES" in error(rc, stats, retryable=True)


def test_failed_operation_is_retryable(tmp_path, ones):
    ones.fail_operations = True
    rc, stats, _ = run(tmp_path, job("create_virtual_network"), env_for(ones))
    assert "fabric rejected the change" in error(rc, stats, retryable=True)


def test_ones_validation_error_is_final(tmp_path, ones):
    ones.responses[f"POST /api/fm/fabrics/{ones.fabric}/tenants"] = (
        400, {"status": "error", "message": "bad name", "error": {"code": "INVALID_TENANT_NAME"}})
    rc, stats, _ = run(tmp_path, job("create_virtual_network"), env_for(ones))
    assert "INVALID_TENANT_NAME" in error(rc, stats, retryable=False)


def test_delete_virtual_network_deletes_ours_and_tolerates_absent(tmp_path, ones):
    ok(*run(tmp_path, job("create_virtual_network"), env_for(ones)))
    ok(*run(tmp_path, job("delete_virtual_network"), env_for(ones)))
    assert TENANT not in ones.tenants
    before = len(ones.writes())
    ok(*run(tmp_path, job("delete_virtual_network"), env_for(ones)))
    assert len(ones.writes()) == before


def test_delete_virtual_network_never_deletes_a_foreign_tenant(tmp_path, ones):
    occupy(ones)
    rc, stats, _ = run(tmp_path, job("delete_virtual_network"), env_for(ones))
    error(rc, stats, retryable=False)
    assert TENANT in ones.tenants


def test_delete_virtual_network_with_attached_host_is_retryable(tmp_path, ones):
    ones.add_tenant(TENANT, description=MARKER, servers=["bm-host-1"])
    rc, stats, _ = run(tmp_path, job("delete_virtual_network"), env_for(ones))
    assert "GPUS_ALLOCATED" in error(rc, stats, retryable=True)
    assert TENANT in ones.tenants


# -------------------------------------------------------------------- Subnet
def test_create_subnet_waits_for_the_tenant(tmp_path, ones):
    rc, stats, _ = run(tmp_path, job("create_subnet"), env_for(ones))
    assert "does not exist yet" in error(rc, stats, retryable=True)
    ok(*run(tmp_path, job("create_virtual_network"), env_for(ones)))
    before = len(ones.writes())
    assert ok(*run(tmp_path, job("create_subnet"), env_for(ones))) == {}
    assert len(ones.writes()) == before


def test_create_subnet_refuses_a_foreign_tenant(tmp_path, ones):
    occupy(ones)
    rc, stats, _ = run(tmp_path, job("create_subnet"), env_for(ones))
    error(rc, stats, retryable=False)


@pytest.mark.parametrize("task", ["delete_subnet", "create_security_group", "delete_security_group"])
def test_no_op_tasks_touch_nothing(tmp_path, ones, task):
    assert ok(*run(tmp_path, job(task), env_for(ones))) == {}
    assert ones.calls == []


# --------------------------------------------------------- NetworkAttachment
def test_overlay_attachment_is_a_no_op(tmp_path, ones):
    overlay = {"type": "overlay", "ipv4_address": "10.0.1.17"}
    assert ok(*run(tmp_path, job("apply_network_attachment", interface=overlay), env_for(ones))) == {}
    assert ones.calls == []


def test_physical_attachment_moves_the_host_from_provisioning(tmp_path, ones):
    ones.add_tenant("provision", description="provisioning", servers=["bm-host-1"])
    env = env_for(ones, ONES_BM_PROVISIONING_TENANT="provision")
    ok(*run(tmp_path, job("create_virtual_network"), env))
    assert ok(*run(tmp_path, job("apply_network_attachment"), env)) == {}
    assert ones.tenants[TENANT]["allotedGpus"] == "bm-host-1"
    assert ones.tenants["provision"]["allotedGpus"] == ""
    patches = [c[2] for c in ones.calls if c[0] == "PATCH"]
    assert patches == [
        {"operation": "DELETE", "servers": [{"serverName": "bm-host-1", "shared": False}]},
        {"operation": "ADD", "servers": [{"serverName": "bm-host-1", "shared": False}]},
    ]
    # Rerun: nothing to change.
    before = len(ones.writes())
    ok(*run(tmp_path, job("apply_network_attachment"), env))
    assert len(ones.writes()) == before


def test_physical_attachment_waits_for_the_tenant(tmp_path, ones):
    rc, stats, _ = run(tmp_path, job("apply_network_attachment"), env_for(ones))
    assert "does not exist yet" in error(rc, stats, retryable=True)


def test_physical_attachment_refuses_a_host_of_another_tenant(tmp_path, ones):
    ones.add_tenant("other", description="osac-vn:another", servers=["bm-host-1"])
    ok(*run(tmp_path, job("create_virtual_network"), env_for(ones)))
    rc, stats, _ = run(tmp_path, job("apply_network_attachment"), env_for(ones))
    assert "other" in error(rc, stats, retryable=False)
    assert ones.tenants[TENANT]["allotedGpus"] == ""


def test_physical_attachment_of_an_unknown_host_is_final(tmp_path, ones):
    ok(*run(tmp_path, job("create_virtual_network"), env_for(ones)))
    rc, stats, _ = run(tmp_path, job("apply_network_attachment", host="ghost"), env_for(ones))
    # ONES answers 404 SERVER_NOT_FOUND: the host may be registered later.
    assert "SERVER_NOT_FOUND" in error(rc, stats, retryable=True)


def test_invalid_attachment_input_is_final(tmp_path, ones):
    bad = {"type": "physical", "name": "eth0", "mac_address": "not-a-mac"}
    rc, stats, _ = run(tmp_path, job("apply_network_attachment", interface=bad), env_for(ones))
    assert "mac_address" in error(rc, stats, retryable=False)
    assert ones.calls == []


def test_query_dhcp_lease_returns_the_ones_address(tmp_path, ones):
    ok(*run(tmp_path, job("create_virtual_network"), env_for(ones)))
    ones.ip_ready = False
    ok(*run(tmp_path, job("apply_network_attachment"), env_for(ones)))
    rc, stats, _ = run(tmp_path, job("query_dhcp_lease"), env_for(ones))
    assert "no address" in error(rc, stats, retryable=True)
    ones.ip_ready = True
    result = ok(*run(tmp_path, job("query_dhcp_lease"), env_for(ones)))
    prefix = ones.tenants[TENANT]["vlanSubnetCPU"].rsplit(".", 1)[0]
    assert result == {"dhcp_lease": {"ip_address": f"{prefix}.10", "mac_address": "aa:bb:cc:00:00:01"}}
    # The address comes from the FM direct route, not the gateway.
    assert any(c[1].startswith("/fabrics/") and c[1].endswith("/ip-address") for c in ones.calls)


def test_query_dhcp_lease_with_another_mac_is_retryable(tmp_path, ones):
    ok(*run(tmp_path, job("create_virtual_network"), env_for(ones)))
    ok(*run(tmp_path, job("apply_network_attachment"), env_for(ones)))
    other = {"type": "physical", "name": "eth1", "mac_address": "aa:bb:cc:00:00:99"}
    rc, stats, _ = run(tmp_path, job("query_dhcp_lease", interface=other), env_for(ones))
    error(rc, stats, retryable=True)


def test_gateway_html_for_a_direct_route_is_an_error(tmp_path, ones):
    ok(*run(tmp_path, job("create_virtual_network"), env_for(ones)))
    ok(*run(tmp_path, job("apply_network_attachment"), env_for(ones)))
    # A wrong FM direct URL that points at the gateway: the UI's HTML with 200.
    rc, stats, _ = run(tmp_path, job("query_dhcp_lease"), env_for(ones, ONES_FM_DIRECT_URL=ones.url + "/api/fm"))
    assert "non-JSON" in error(rc, stats, retryable=True)


def test_full_lifecycle_returns_the_host_to_provisioning(tmp_path, ones):
    ones.add_tenant("provision", description="provisioning", servers=["bm-host-1"])
    env = env_for(ones, ONES_BM_PROVISIONING_TENANT="provision")
    for task in ("create_virtual_network", "create_subnet", "apply_network_attachment", "query_dhcp_lease"):
        ok(*run(tmp_path, job(task), env))
    for task in ("delete_network_attachment", "delete_subnet", "delete_virtual_network"):
        ok(*run(tmp_path, job(task), env))
    assert TENANT not in ones.tenants
    assert ones.tenants["provision"]["allotedGpus"] == "bm-host-1"
    # Rerun of the deletes after everything is gone.
    ok(*run(tmp_path, job("delete_network_attachment"), env))
    ok(*run(tmp_path, job("delete_virtual_network"), env))


def test_expired_token_is_refreshed_by_login(tmp_path, ones):
    ok(*run(tmp_path, job("create_virtual_network"), env_for(ones)))
    ones.expire_tokens()
    ok(*run(tmp_path, job("create_virtual_network"), env_for(ones)))


# --------------------------------------------------------------- NATGateway
def puts(ones):
    return [c for c in ones.calls if c[0] == "PUT"]


def internet_path(ones, *more):
    return "/".join([f"/fabrics/{ones.fabric}/tenants/{TENANT}/gateway/internet-access", *more])


def vn(tmp_path, ones):
    ok(*run(tmp_path, job("create_virtual_network"), env_for(ones)))


def test_create_nat_gateway_sets_the_nat_pool_of_the_tenant(tmp_path, ones):
    vn(tmp_path, ones)
    assert ok(*run(tmp_path, job("create_nat_gateway"), env_for(ones))) == {}
    assert ones.access[TENANT] == {"enabled": True, "pool": [EIP_ADDRESS], "session_limit": 4096,
                                   "announce_pool": True, "elastic_ips": []}
    (put,) = puts(ones)
    # FM direct tenant-level route (the UI gateway does not proxy it), raw token header.
    assert put[1] == internet_path(ones)
    assert not str(put[3].get("authorization", "")).startswith("Bearer")


def test_create_nat_gateway_needs_no_server_once_ones_keeps_the_tenant_on_the_gateway(tmp_path, ones):
    vn(tmp_path, ones)
    assert ones.tenants[TENANT]["allotedGpus"] == ""
    ok(*run(tmp_path, job("create_nat_gateway"), env_for(ones)))


def test_create_nat_gateway_keeps_the_elastic_ips_and_reruns(tmp_path, ones):
    vn(tmp_path, ones)
    ok(*run(tmp_path, job("attach_external_ip", address="198.51.100.30"), env_for(ones)))
    ok(*run(tmp_path, job("create_nat_gateway"), env_for(ones)))
    ok(*run(tmp_path, job("create_nat_gateway"), env_for(ones)))
    assert ones.access[TENANT]["pool"] == [EIP_ADDRESS]
    assert ones.access[TENANT]["elastic_ips"] == [
        {"external": "198.51.100.30", "local": HOST_ADDRESS, "inbound_only": True}]
    first, second = puts(ones)[-2:]
    assert first[2] == second[2] and "elastic_ips" not in first[2]


def test_create_nat_gateway_uses_the_session_and_announce_settings(tmp_path, ones):
    vn(tmp_path, ones)
    env = env_for(ones, ONES_NAT_SESSION_LIMIT="100", ONES_NAT_ANNOUNCE_POOL="false")
    ok(*run(tmp_path, job("create_nat_gateway"), env))
    assert ones.access[TENANT]["session_limit"] == 100
    assert ones.access[TENANT]["announce_pool"] is False


@pytest.mark.parametrize("task", ["create_nat_gateway", "delete_nat_gateway"])
def test_nat_gateway_without_ones_gateway_setting_is_retryable(tmp_path, ones, task):
    rc, stats, _ = run(tmp_path, job(task), env_for(ones, ONES_GATEWAY=None))
    assert "ONES_GATEWAY" in error(rc, stats, retryable=True)
    assert ones.calls == []


@pytest.mark.parametrize("address", ["198.51.100.019", "2001:db8::1", ""])
def test_create_nat_gateway_with_a_bad_external_ip_is_final(tmp_path, ones, address):
    rc, stats, _ = run(tmp_path, job("create_nat_gateway", address=address), env_for(ones))
    assert "external_ip.address" in error(rc, stats, retryable=False)
    assert ones.calls == []


def test_create_nat_gateway_waits_for_the_tenant(tmp_path, ones):
    rc, stats, _ = run(tmp_path, job("create_nat_gateway"), env_for(ones))
    assert "does not exist" in error(rc, stats, retryable=True)
    assert puts(ones) == []


@pytest.mark.parametrize("task", ["create_nat_gateway", "attach_external_ip"])
def test_tenant_tasks_refuse_a_foreign_tenant(tmp_path, ones, task):
    occupy(ones)
    rc, stats, _ = run(tmp_path, job(task), env_for(ones))
    assert "does not belong" in error(rc, stats, retryable=False)
    assert ones.writes() == []


@pytest.mark.parametrize("task", ["delete_nat_gateway", "detach_external_ip"])
def test_tenant_deletes_leave_a_foreign_tenant_alone(tmp_path, ones, task):
    occupy(ones)
    ones.access[TENANT] = {"enabled": True, "pool": ["203.0.113.9"],
                           "elastic_ips": [{"external": EIP_ADDRESS, "local": HOST_ADDRESS, "inbound_only": True}]}
    ok(*run(tmp_path, job(task), env_for(ones)))
    assert ones.writes() == []
    assert ones.access[TENANT]["pool"] == ["203.0.113.9"]


def test_create_nat_gateway_before_ones_puts_the_tenant_on_the_gateway_is_retryable(tmp_path, ones):
    ones.gateway_attach_on_server = True  # ONES capability O7
    vn(tmp_path, ones)
    rc, stats, _ = run(tmp_path, job("create_nat_gateway"), env_for(ones))
    assert "not on the Aviz Gateway yet" in error(rc, stats, retryable=True)
    assert TENANT not in ones.access


def test_create_nat_gateway_with_an_address_of_another_tenant_is_final(tmp_path, ones):
    ones.add_tenant("OTHERTENANT", description="not ours", servers=["bm-host-9"])
    ones.access["OTHERTENANT"] = {"enabled": True, "pool": [EIP_ADDRESS], "elastic_ips": []}
    vn(tmp_path, ones)
    rc, stats, _ = run(tmp_path, job("create_nat_gateway"), env_for(ones))
    assert "already used by tenant OTHERTENANT" in error(rc, stats, retryable=False)
    assert TENANT not in ones.access


def test_create_nat_gateway_request_in_flight_is_retryable(tmp_path, ones):
    vn(tmp_path, ones)
    ones.in_flight = 1
    rc, stats, _ = run(tmp_path, job("create_nat_gateway"), env_for(ones))
    assert "in flight" in error(rc, stats, retryable=True)
    ok(*run(tmp_path, job("create_nat_gateway"), env_for(ones)))


def test_create_nat_gateway_not_converged_is_retryable(tmp_path, ones):
    vn(tmp_path, ones)
    ones.unconverged = 1
    rc, stats, _ = run(tmp_path, job("create_nat_gateway"), env_for(ones))
    assert "has not applied" in error(rc, stats, retryable=True)


def test_delete_nat_gateway_deletes_the_internet_access(tmp_path, ones):
    vn(tmp_path, ones)
    ok(*run(tmp_path, job("create_nat_gateway"), env_for(ones)))
    assert ok(*run(tmp_path, job("delete_nat_gateway"), env_for(ones))) == {}
    assert TENANT not in ones.access
    assert ("DELETE", internet_path(ones)) in ones.writes()
    before = len(ones.writes())
    ok(*run(tmp_path, job("delete_nat_gateway"), env_for(ones)))
    assert len(ones.writes()) == before


def test_delete_nat_gateway_keeps_the_elastic_ips(tmp_path, ones):
    vn(tmp_path, ones)
    ok(*run(tmp_path, job("create_nat_gateway"), env_for(ones)))
    ok(*run(tmp_path, job("attach_external_ip", address="198.51.100.30"), env_for(ones)))
    ok(*run(tmp_path, job("delete_nat_gateway"), env_for(ones)))
    assert ones.access[TENANT]["pool"] == []
    assert [e["external"] for e in ones.access[TENANT]["elastic_ips"]] == ["198.51.100.30"]
    assert puts(ones)[-1][2] == {"pool": []}


@pytest.mark.parametrize("setup", ["gone", "not_on_gateway"])
def test_delete_nat_gateway_with_nothing_to_remove(tmp_path, ones, setup):
    if setup == "not_on_gateway":
        ones.gateway_attach_on_server = True
        vn(tmp_path, ones)
    ok(*run(tmp_path, job("delete_nat_gateway"), env_for(ones)))
    assert ones.writes() == ([] if setup == "gone" else [("POST", f"/api/fm/fabrics/{ones.fabric}/tenants")])


# -------------------------------------------- NATGateway, legacy FM route
def legacy(ones):
    ones.new_fm = False
    return ones


def test_legacy_fm_turns_nat_on_through_the_gateway_route(tmp_path, ones):
    tenant_with_host(tmp_path, legacy(ones))
    ok(*run(tmp_path, job("create_nat_gateway"), env_for(ones)))
    assert ones.internet[("gw1", TENANT)] == {
        "enabled": True, "pool": [EIP_ADDRESS], "sessionLimit": 4096, "announcePool": True}
    assert puts(ones)[-1][1] == f"/fabrics/{ones.fabric}/gateways/gw1/tenants/{TENANT}/internet-access"


def test_legacy_fm_turns_nat_off(tmp_path, ones):
    tenant_with_host(tmp_path, legacy(ones))
    ok(*run(tmp_path, job("create_nat_gateway"), env_for(ones)))
    ok(*run(tmp_path, job("delete_nat_gateway"), env_for(ones)))
    assert ("gw1", TENANT) not in ones.internet
    assert puts(ones)[-1][2] == {"enabled": False}


def test_legacy_fm_with_an_unknown_gateway_is_retryable(tmp_path, ones):
    tenant_with_host(tmp_path, legacy(ones))
    rc, stats, _ = run(tmp_path, job("create_nat_gateway"), env_for(ones, ONES_GATEWAY="gw9"))
    assert "GATEWAY_NOT_FOUND" in error(rc, stats, retryable=True)


@pytest.mark.parametrize("task", ["create_nat_gateway", "delete_nat_gateway"])
def test_legacy_fm_rejected_by_the_gateway_is_retryable(tmp_path, ones, task):
    tenant_with_host(tmp_path, legacy(ones))
    ones.gateway_reject = True
    rc, stats, _ = run(tmp_path, job(task), env_for(ones))
    assert "GATEWAY_UPSTREAM_REJECTED" in error(rc, stats, retryable=True)


def test_legacy_fm_tenant_the_gateway_does_not_know(tmp_path, ones):
    vn(tmp_path, legacy(ones))
    rc, stats, _ = run(tmp_path, job("create_nat_gateway"), env_for(ones))
    assert "not on the Aviz Gateway yet" in error(rc, stats, retryable=True)
    ok(*run(tmp_path, job("delete_nat_gateway"), env_for(ones)))


def test_legacy_fm_address_of_another_tenant_is_final(tmp_path, ones):
    ones.add_tenant("OTHERTENANT", description="not ours", servers=["bm-host-9"])
    ones.internet[("gw1", "OTHERTENANT")] = {"enabled": True, "pool": [EIP_ADDRESS]}
    tenant_with_host(tmp_path, legacy(ones))
    rc, stats, _ = run(tmp_path, job("create_nat_gateway"), env_for(ones))
    assert "already used by tenant OTHERTENANT" in error(rc, stats, retryable=False)


def tenant_with_host(tmp_path, ones):
    """The VirtualNetwork's tenant with a host: an older ONES puts it on the gateway only then."""
    ok(*run(tmp_path, job("create_virtual_network"), env_for(ones)))
    ok(*run(tmp_path, job("apply_network_attachment"), env_for(ones)))


# ------------------------------------------------------------ ExternalIPPool
POOL_NAME = f"osac-{POOL}"


def test_create_external_ip_pool_creates_the_ones_pool(tmp_path, ones):
    assert ok(*run(tmp_path, job("create_external_ip_pool"), env_for(ones))) == {}
    assert ones.pools[POOL_NAME]["cidrs"] == [POOL_CIDR]
    before = len(ones.writes())
    ok(*run(tmp_path, job("create_external_ip_pool"), env_for(ones)))
    assert len(ones.writes()) == before


def test_create_external_ip_pool_with_other_cidrs_is_final(tmp_path, ones):
    ones.pools[POOL_NAME] = {"name": POOL_NAME, "cidrs": ["198.51.100.64/30"], "reservations": {}}
    rc, stats, _ = run(tmp_path, job("create_external_ip_pool"), env_for(ones))
    assert "exists with CIDRs" in error(rc, stats, retryable=False)


@pytest.mark.parametrize("cidr", ["198.51.100.17/30", "2001:db8::/64", "198.51.100.16/30,198.51.100.32/30"])
def test_create_external_ip_pool_with_a_bad_cidr_is_final(tmp_path, ones, cidr):
    rc, stats, _ = run(tmp_path, job("create_external_ip_pool", cidr=cidr), env_for(ones))
    assert "spec.cidrs" in error(rc, stats, retryable=False)
    assert ones.calls == []


def test_delete_external_ip_pool(tmp_path, ones):
    ok(*run(tmp_path, job("create_external_ip_pool"), env_for(ones)))
    ok(*run(tmp_path, job("create_external_ip"), env_for(ones)))
    rc, stats, _ = run(tmp_path, job("delete_external_ip_pool"), env_for(ones))
    assert "reserved addresses" in error(rc, stats, retryable=True)
    ok(*run(tmp_path, job("delete_external_ip"), env_for(ones)))
    ok(*run(tmp_path, job("delete_external_ip_pool"), env_for(ones)))
    assert POOL_NAME not in ones.pools
    ok(*run(tmp_path, job("delete_external_ip_pool"), env_for(ones)))


@pytest.mark.parametrize("task", ["create_external_ip_pool", "create_external_ip", "attach_external_ip"])
def test_fm_without_the_routes_is_retryable(tmp_path, ones, task):
    vn(tmp_path, legacy(ones))
    rc, stats, _ = run(tmp_path, job(task), env_for(ones))
    assert "ONES capability" in error(rc, stats, retryable=True)


@pytest.mark.parametrize("task", ["delete_external_ip_pool", "delete_external_ip", "detach_external_ip"])
def test_fm_without_the_routes_deletes_succeed(tmp_path, ones, task):
    vn(tmp_path, legacy(ones))
    ok(*run(tmp_path, job(task), env_for(ones)))


# ---------------------------------------------------------------- ExternalIP
def test_create_external_ip_reserves_an_address(tmp_path, ones):
    ok(*run(tmp_path, job("create_external_ip_pool"), env_for(ones)))
    result = ok(*run(tmp_path, job("create_external_ip"), env_for(ones)))
    assert result == {"external_ip": {"address": "198.51.100.17"}}
    assert ok(*run(tmp_path, job("create_external_ip"), env_for(ones))) == result
    assert ones.pools[POOL_NAME]["reservations"] == {EIP: "198.51.100.17"}


def test_create_external_ip_in_a_full_pool_is_final(tmp_path, ones):
    ok(*run(tmp_path, job("create_external_ip_pool"), env_for(ones)))
    ones.pools[POOL_NAME]["reservations"] = {"a": "198.51.100.17", "b": "198.51.100.18"}
    rc, stats, _ = run(tmp_path, job("create_external_ip"), env_for(ones))
    assert "the pool is full" in error(rc, stats, retryable=False)


def test_create_external_ip_before_its_pool_is_retryable(tmp_path, ones):
    rc, stats, _ = run(tmp_path, job("create_external_ip"), env_for(ones))
    assert "does not exist yet" in error(rc, stats, retryable=True)


def test_create_external_ip_rejects_an_address_outside_the_pool(tmp_path, ones):
    ok(*run(tmp_path, job("create_external_ip_pool"), env_for(ones)))
    ones.pools[POOL_NAME]["reservations"] = {EIP: "198.51.100.16"}  # the network address
    rc, stats, _ = run(tmp_path, job("create_external_ip"), env_for(ones))
    assert "not an eligible address" in error(rc, stats, retryable=False)


def test_delete_external_ip_releases_and_tolerates_absent(tmp_path, ones):
    ok(*run(tmp_path, job("create_external_ip_pool"), env_for(ones)))
    ok(*run(tmp_path, job("create_external_ip"), env_for(ones)))
    ok(*run(tmp_path, job("delete_external_ip"), env_for(ones)))
    assert ones.pools[POOL_NAME]["reservations"] == {}
    ok(*run(tmp_path, job("delete_external_ip"), env_for(ones)))
    del ones.pools[POOL_NAME]
    ok(*run(tmp_path, job("delete_external_ip"), env_for(ones)))


# ------------------------------------------------------- ExternalIP attachment
def test_attach_external_ip_adds_an_inbound_only_elastic_ip(tmp_path, ones):
    vn(tmp_path, ones)
    ok(*run(tmp_path, job("create_nat_gateway"), env_for(ones)))
    assert ok(*run(tmp_path, job("attach_external_ip", address="198.51.100.30"), env_for(ones))) == {}
    assert ones.access[TENANT]["elastic_ips"] == [
        {"external": "198.51.100.30", "local": HOST_ADDRESS, "inbound_only": True}]
    post = [c for c in ones.calls if c[0] == "POST"][-1]
    assert post[1] == internet_path(ones, "elastic-ips")
    assert post[2] == {"external": "198.51.100.30", "local": HOST_ADDRESS, "inbound_only": True}
    # Rerun: 409 already exists, same host -> success.
    ok(*run(tmp_path, job("attach_external_ip", address="198.51.100.30"), env_for(ones)))
    assert len(ones.access[TENANT]["elastic_ips"]) == 1


def test_attach_external_ip_without_a_nat_gateway_creates_poolless_access(tmp_path, ones):
    vn(tmp_path, ones)
    ok(*run(tmp_path, job("attach_external_ip", address="198.51.100.30"), env_for(ones)))
    assert ones.access[TENANT]["pool"] == []
    assert ones.access[TENANT]["elastic_ips"][0]["inbound_only"] is True


def test_attach_external_ip_mapped_to_another_host_is_final(tmp_path, ones):
    vn(tmp_path, ones)
    ok(*run(tmp_path, job("attach_external_ip", address="198.51.100.30"), env_for(ones)))
    rc, stats, _ = run(tmp_path, job("attach_external_ip", address="198.51.100.30", local="10.0.1.99"),
                       env_for(ones))
    assert "is mapped to 10.0.1.17" in error(rc, stats, retryable=False)


def test_attach_external_ip_of_another_tenant_is_final(tmp_path, ones):
    ones.add_tenant("OTHERTENANT", description="not ours", servers=["bm-host-9"])
    ones.access["OTHERTENANT"] = {"enabled": True, "pool": [EIP_ADDRESS], "elastic_ips": []}
    vn(tmp_path, ones)
    ok(*run(tmp_path, job("create_nat_gateway", address="198.51.100.31"), env_for(ones)))
    rc, stats, _ = run(tmp_path, job("attach_external_ip"), env_for(ones))
    assert "already used by tenant OTHERTENANT" in error(rc, stats, retryable=False)


@pytest.mark.parametrize("domain", [
    {"type": "provider_management"},
    {"type": "tenant_virtual_network", "virtual_network_id": "not-a-uuid"},
])
def test_attach_external_ip_with_a_bad_destination_is_final(tmp_path, ones, domain):
    rc, stats, _ = run(tmp_path, job("attach_external_ip", domain=domain), env_for(ones))
    assert "routing_domain" in error(rc, stats, retryable=False)
    assert ones.calls == []


def test_attach_external_ip_before_ones_puts_the_tenant_on_the_gateway_is_retryable(tmp_path, ones):
    ones.gateway_attach_on_server = True
    vn(tmp_path, ones)
    rc, stats, _ = run(tmp_path, job("attach_external_ip"), env_for(ones))
    assert "not on the Aviz Gateway yet" in error(rc, stats, retryable=True)


def test_detach_external_ip_removes_it_and_tolerates_absent(tmp_path, ones):
    vn(tmp_path, ones)
    ok(*run(tmp_path, job("create_nat_gateway"), env_for(ones)))
    ok(*run(tmp_path, job("attach_external_ip", address="198.51.100.30"), env_for(ones)))
    ok(*run(tmp_path, job("detach_external_ip", address="198.51.100.30"), env_for(ones)))
    assert ones.access[TENANT]["elastic_ips"] == []
    assert ones.calls[-1][:2] == ("DELETE", internet_path(ones, "elastic-ips", "198.51.100.30"))
    before = len(ones.writes())
    ok(*run(tmp_path, job("detach_external_ip", address="198.51.100.30"), env_for(ones)))
    assert len(ones.writes()) == before


def test_detach_the_last_elastic_ip_of_a_tenant_without_nat(tmp_path, ones):
    vn(tmp_path, ones)
    ok(*run(tmp_path, job("attach_external_ip", address="198.51.100.30"), env_for(ones)))
    ok(*run(tmp_path, job("detach_external_ip", address="198.51.100.30"), env_for(ones)))
    assert TENANT not in ones.access


def test_detach_external_ip_mapped_to_another_host_leaves_it(tmp_path, ones):
    vn(tmp_path, ones)
    ok(*run(tmp_path, job("attach_external_ip", address="198.51.100.30", local="10.0.1.99"), env_for(ones)))
    ok(*run(tmp_path, job("detach_external_ip", address="198.51.100.30"), env_for(ones)))
    assert ones.access[TENANT]["elastic_ips"][0]["local"] == "10.0.1.99"


def test_detach_external_ip_after_the_tenant_is_gone(tmp_path, ones):
    ok(*run(tmp_path, job("detach_external_ip"), env_for(ones)))
    assert ones.writes() == []


# ----------------------------------------------------------- unsupported
@pytest.mark.parametrize("task", ["create_fabric_domain", "delete_fabric_domain"])
def test_unsupported_tasks_fail_as_final(tmp_path, ones, task):
    rc, stats, _ = run(tmp_path, job(task), env_for(ones))
    assert "does not support" in error(rc, stats, retryable=False)
    assert ones.calls == []
