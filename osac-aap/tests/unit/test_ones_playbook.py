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
VN2 = "3f1c9a2e-0000-4e8a-9c6f-0d2e4b6a8c99"  # same first 8 hex digits as VN
SUBNET = "8a2b4c6d-1e3f-4a5b-9c7d-2e4f6a8b0c12"
NA = "0f1e2d3c-4b5a-4968-8776-655443322110"
TENANT = "osac3f1c9a2e"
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
        "ONES_WAIT_TIMEOUT": "30",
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
def test_create_virtual_network_creates_the_tenant_and_waits_for_pass(tmp_path, ones):
    rc, stats, log = run(tmp_path, job("create_virtual_network"), env_for(ones))
    result = ok(rc, stats, log)
    tenant = ones.tenants[TENANT]
    assert result == {"backend_id": str(tenant["id"])}
    assert tenant["config_status"] == "1"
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


def test_create_virtual_network_refuses_a_foreign_tenant_with_the_name(tmp_path, ones):
    ones.add_tenant(TENANT, description=f"osac-vn:{VN2}")
    rc, stats, _ = run(tmp_path, job("create_virtual_network"), env_for(ones))
    assert "does not belong to this resource" in error(rc, stats, retryable=False)
    assert ones.writes() == []


def test_create_virtual_network_rejects_evpn_as_final(tmp_path, ones):
    rc, stats, _ = run(tmp_path, job("create_virtual_network", network_type="evpn"), env_for(ones))
    assert "physical networks only" in error(rc, stats, retryable=False)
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
    ones.add_tenant(TENANT, description="someone else")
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
    ones.add_tenant(TENANT, description="someone else")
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


# ----------------------------------------------------------- unsupported
@pytest.mark.parametrize("task", [
    "create_external_ip_pool", "delete_external_ip_pool", "create_external_ip", "delete_external_ip",
    "attach_external_ip", "detach_external_ip", "create_nat_gateway", "delete_nat_gateway",
    "create_fabric_domain", "delete_fabric_domain",
])
def test_unsupported_tasks_fail_as_final(tmp_path, ones, task):
    rc, stats, _ = run(tmp_path, job(task), env_for(ones))
    assert "does not support" in error(rc, stats, retryable=False)
    assert ones.calls == []
