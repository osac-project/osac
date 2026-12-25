"""Unit tests of the ONES contract filters and the aviz.ones client (no Ansible run)."""

from __future__ import annotations

import importlib.util
import re
import sys
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parent))
from ones_fake import PASSWORD, USER, Ones  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]
COLLECTIONS = ROOT / "collections"
sys.path.insert(0, str(COLLECTIONS))

from ansible_collections.aviz.ones.plugins.module_utils import ones_client as oc  # noqa: E402

_spec = importlib.util.spec_from_file_location(
    "ones_contract", COLLECTIONS / "ansible_collections/osac/templates/plugins/filter/ones_contract.py")
assert _spec and _spec.loader
nc = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(nc)

VN = "3f1c9a2e-7b4d-4e8a-9c6f-0d2e4b6a8c10"
SUBNET = "8a2b4c6d-1e3f-4a5b-9c7d-2e4f6a8b0c12"


# ------------------------------------------------------------------ filters
def test_names_fit_the_vrf_limit_and_keep_the_full_id_as_marker():
    names = nc.ones_contract_names({"virtual_network_id": VN})
    assert names == {"tenant": "osaci6qdapcd",
                     "candidates": ["osaci6qdapcd", "osachdubzrn4", "osacx3tx2jfm", "osacrj3eaadc"],
                     "owner_marker": f"osac-vn:{VN}"}
    for name in names["candidates"]:
        # ONES names the switch VRF "VRF" + tenant; Linux device names stop at 15.
        assert len("VRF" + name) <= 15
        assert re.fullmatch(r"osac[a-z2-7]{8}", name)
    assert nc.ones_contract_names({"virtual_network_id": "not-a-uuid"}) == {
        "tenant": "", "candidates": [], "owner_marker": ""}


def test_ids_made_in_the_same_millisecond_get_different_names():
    # UUIDv7: the first 48 bits are the millisecond timestamp, the rest random.
    stamp = "019a3f2c-1b2e-7"
    ids = [f"{stamp}{i:03x}-8{i:03x}-{i:012x}" for i in range(200)]
    names = {nc.ones_contract_names({"virtual_network_id": vn})["tenant"] for vn in ids}
    assert len(names) == len(ids)


def test_description_carries_marker_and_osac_tenant():
    assert nc.ones_tenant_description({"virtual_network_id": VN}, "tenant-a") == f"osac-vn:{VN} tenant:tenant-a"


def test_description_fits_the_ones_limit():
    desc = nc.ones_tenant_description({"virtual_network_id": VN}, "a-long-osac-tenant-name")
    assert len(desc) <= 60
    assert desc.startswith(f"osac-vn:{VN}")


@pytest.mark.parametrize("settings,required,expected", [
    ({"url": "https://ones:8089", "username": "u", "has_password": True, "wait_timeout": 5}, ["connection"], ""),
    ({"url": "ones:8089", "username": "u", "has_password": True, "wait_timeout": 5}, ["connection"], "ONES_URL"),
    ({"url": "https://o", "username": "", "has_password": False, "wait_timeout": 5}, ["connection"], "ONES_USERNAME, ONES_PASSWORD"),
    ({"url": "https://o", "username": "u", "has_password": True, "wait_timeout": 0}, ["connection"], "ONES_WAIT_TIMEOUT"),
    ({"fabric": "fab 1"}, ["fabric"], "ONES_FABRIC"),
    ({"bm_provisioning_tenant": ""}, ["bm_provisioning_tenant"], ""),
    ({"bm_provisioning_tenant": "9bad"}, ["bm_provisioning_tenant"], "ONES_BM_PROVISIONING_TENANT"),
    ({"gateway": "gateway-00", "nat_session_limit": 4096}, ["gateway"], ""),
    ({"gateway": "", "nat_session_limit": 0}, ["gateway"], "ONES_GATEWAY, ONES_NAT_SESSION_LIMIT"),
    ({"gateway": "gw 1", "nat_session_limit": "10"}, ["gateway"], "ONES_GATEWAY"),
])
def test_settings_error(settings, required, expected):
    out = nc.ones_contract_settings_error(settings, required)
    assert out == (nc.SETTINGS_PREFIX + expected if expected else "")


def test_nat_plan_takes_a_canonical_external_ip():
    eip = "0e9d8c7b-6a5f-4e3d-8c2b-1a0f9e8d7c6b"
    assert nc.ones_nat_plan({"external_ip": {"id": eip, "address": "198.51.100.19"}}) == {
        "error": "", "address": "198.51.100.19"}
    for bad in ({}, {"external_ip": {"id": eip}}, {"external_ip": {"id": eip, "address": "198.51.100.019"}},
                {"external_ip": {"id": eip, "address": "2001:db8::1"}},
                {"external_ip": {"id": "x", "address": "198.51.100.19"}}):
        out = nc.ones_nat_plan(bad)
        assert out["address"] == "" and out["error"].startswith(nc.INPUT_PREFIX), bad


def test_input_requires_parents_and_uuid_ids():
    job = {"resource": {"kind": "Subnet", "id": SUBNET}}
    assert "virtual_network is required" in nc.ones_contract_input(job, ["virtual_network"])["error"]
    job["virtual_network"] = {"id": VN}
    out = nc.ones_contract_input(job, ["virtual_network"])
    assert out["error"] is None and out["virtual_network_id"] == VN and out["subnet_id"] == SUBNET
    assert "lowercase UUID" in nc.ones_contract_input({"resource": {"kind": "X", "id": VN.upper()}})["error"]


def test_network_type_evpn_or_none():
    assert nc.ones_network_type_error({}) == ""
    assert nc.ones_network_type_error({"network_type": "evpn"}) == ""
    assert "evpn only" in nc.ones_network_type_error({"network_type": "vlan"})


def test_tenant_vnis():
    assert nc.ones_tenant_vnis({"nsVniId": 6001, "vlanVniId": "8001", "vniId": 4001}) == {"l3_vni": 6001, "l2_vni": 8001}
    for bad in ({"vlanVniId": 8001}, {"nsVniId": 0, "vlanVniId": 8001}, {"nsVniId": 7, "vlanVniId": 7},
                {"nsVniId": True, "vlanVniId": 8001}, {"nsVniId": 16777216, "vlanVniId": 8001}):
        with pytest.raises(ValueError):
            nc.ones_tenant_vnis(bad)


def test_attachment_plan():
    job = {"subnet": {"id": SUBNET}, "target": {"host_name": "bm-1"},
           "network_attachment": {"subnet": SUBNET, "interface": {"type": "physical", "name": "eth0", "mac_address": "AA:BB:CC:00:00:01"}}}
    assert nc.ones_attachment_plan(job) == {"error": "", "kind": "physical", "host_name": "bm-1", "port": "eth0", "mac": "aa:bb:cc:00:00:01"}
    job["target"]["host_name"] = "bad host"
    assert "host_name" in nc.ones_attachment_plan(job)["error"]
    assert nc.ones_attachment_plan({"network_attachment": {"interface": {"type": "overlay"}}})["kind"] == "overlay"


def test_result_shape_and_unknown_keys():
    assert nc.ones_contract_result({"backend_id": 7}) == {"backend_id": "7"}
    assert nc.ones_contract_result({"backend_id": 7, "l3_vni": "6001"}) == {"backend_id": "7", "l3_vni": 6001}
    assert nc.ones_contract_result({"network_segment": {"type": "evpn", "l2_vni": "8001"}}) == {
        "network_segment": {"type": "evpn", "l2_vni": 8001}}
    for bad in ({"vni": 1}, {"network_segment": {"type": "vlan", "l2_vni": 5}}, {"l3_vni": "x"}):
        with pytest.raises(ValueError):
            nc.ones_contract_result(bad)


def test_failure_classification():
    assert nc.ones_failure({"msg": "x", "retryable": False}) == {"message": "x", "retryable": False}
    assert nc.ones_failure({"msg": "crash"})["retryable"] is True


# ------------------------------------------------------------------- client
def test_tenant_servers_and_allocation_parsing():
    assert oc.tenant_servers({"allotedGpus": "a, b:G0,b:G1,,c"}) == ["a", "b", "c"]
    assert oc.tenant_servers({}) == []
    assert oc.allocation_ip({"ipAddress": "10.0.0.5/27"}) == "10.0.0.5"
    assert oc.allocation_ip({"ip": "10.0.0.6"}) == "10.0.0.6"
    assert oc.allocation_mac({"macAddress": "AA:BB:CC:DD:EE:FF"}) == "aa:bb:cc:dd:ee:ff"


def test_default_fm_direct_url():
    assert oc.default_fm_direct_url("https://ones.example.com:8089/") == "https://ones.example.com:8443"
    assert oc.default_fm_direct_url("https://[fd00::1]:8089") == "https://[fd00::1]:8443"


def test_unwrap_envelope_with_json_string_data():
    assert oc._unwrap({"status": "success", "data": '{"tenant": {"id": 2}}'}) == {"tenant": {"id": 2}}
    assert oc._unwrap({"status": "success", "message": "done", "data": ""}) == {"message": "done"}
    assert oc._unwrap({"tenants": []}) == {"tenants": []}


def client(ones: Ones, **extra) -> oc.OnesClient:
    params = {"url": ones.url, "username": USER, "password": PASSWORD, "fabric": ones.fabric,
              "fm_direct_url": ones.url, "validate_certs": False, "poll_interval": 0, "wait_timeout": 30}
    params.update(extra)
    return oc.OnesClient(params, sleep=lambda _: None)


def test_client_relogs_once_on_401():
    with Ones() as ones:
        c = client(ones)
        assert c.list_tenants() == []
        ones.expire_tokens()
        assert c.list_tenants() == []
        logins = [x for x in ones.calls if x[1] == "/api/user/login"]
        assert len(logins) == 2


def test_client_create_wait_patch_delete():
    with Ones() as ones:
        c = client(ones)
        c.create_tenant({"tenantName": "t1", "description": "d", "maxGpusAllowed": -1})
        # Without servers ONES leaves the tenant NOT_STARTED; with one it reaches PASS.
        assert c.wait_config("t1", empty_ok=True)["config_status"] == "2"
        c.patch_servers("t1", "ADD", ["bm-host-1"])
        tenant = c.wait_config("t1")
        assert tenant["config_status"] == "1" and oc.tenant_servers(tenant) == ["bm-host-1"]
        with pytest.raises(oc.OnesError) as exc:
            c.delete_tenant("t1")
        assert exc.value.code == "GPUS_ALLOCATED" and exc.value.status == 409
        c.patch_servers("t1", "DELETE", ["bm-host-1"])
        assert c.delete_tenant("t1") is True
        assert c.delete_tenant("t1") is False
        assert c.get_tenant("t1") is None


def test_client_wait_config_fails_on_terminal_states():
    with Ones() as ones:
        ones.add_tenant("t1")["config_status"] = "4"
        with pytest.raises(oc.OnesError) as exc:
            client(ones).wait_config("t1")
        assert exc.value.code == "CONFIG_BROWN_FIELD" and exc.value.retryable is False


def test_client_wait_config_times_out_as_retryable():
    with Ones() as ones:
        ones.config_reads = 10**6
        ones.add_tenant("t1")["config_status"] = "3"
        ones.tenants["t1"]["_reads_left"] = 10**6
        now = iter(range(0, 10**6, 100))
        c = oc.OnesClient({"url": ones.url, "username": USER, "password": PASSWORD, "fabric": ones.fabric,
                           "wait_timeout": 300, "poll_interval": 0}, sleep=lambda _: None, clock=lambda: next(now))
        with pytest.raises(oc.OnesError) as exc:
            c.wait_config("t1")
        assert exc.value.code == "CONFIG_TIMEOUT" and exc.value.retryable is True


def test_client_error_message_has_no_secrets():
    with Ones() as ones:
        c = client(ones, password="wrong-secret-value")
        with pytest.raises(oc.OnesError) as exc:
            c.list_tenants()
        assert exc.value.status == 401
        assert "wrong-secret-value" not in str(exc.value)


def test_wait_config_accepts_an_empty_not_started_tenant_only_when_asked():
    with Ones() as ones:
        ones.config_reads = 0
        ones.add_tenant("t1")["config_status"] = "2"
        now = iter(range(0, 10**6, 100))
        c = oc.OnesClient({"url": ones.url, "username": USER, "password": PASSWORD, "fabric": ones.fabric,
                           "wait_timeout": 300, "poll_interval": 0}, sleep=lambda _: None, clock=lambda: next(now))
        assert c.wait_config("t1", empty_ok=True)["config_status"] == "2"
        with pytest.raises(oc.OnesError) as exc:
            c.wait_config("t1")
        assert exc.value.code == "CONFIG_TIMEOUT" and exc.value.retryable
        assert "no HTTP response" not in str(exc.value)
        ones.add_tenant("t2", servers=["s1"])["config_status"] = "2"
        with pytest.raises(oc.OnesError):
            c.wait_config("t2", empty_ok=True)


def test_tenant_compute_ip_without_ipam_is_final():
    with Ones() as ones:
        ones.ipam = False
        ones.add_tenant("t1", servers=["bm-host-1"])
        with pytest.raises(oc.OnesError) as exc:
            client(ones).tenant_compute_ip("t1", "bm-host-1")
        assert exc.value.code == "IPAM_NOT_CONFIGURED" and exc.value.retryable is False
        assert "enable IPAM" in exc.value.message


# ------------------------------------------------ external address input plan
EXT_POOL = "6e7f8a9b-0c1d-4e2f-8a3b-4c5d6e7f8a9b"
EXT_EIP = "0e9d8c7b-6a5f-4e3d-8c2b-1a0f9e8d7c6b"
EXT_VN = "3f1c9a2e-7b4d-4e8a-9c6f-0d2e4b6a8c10"


def _pool_snap(cidrs):
    return {"id": EXT_POOL, "kind": "ExternalIPPool", "spec": {"cidrs": cidrs}}


def test_external_plan_of_a_pool():
    job = {"task": "create_external_ip_pool", "resource": _pool_snap(["203.0.113.0/30"])}
    assert nc.ones_external_plan(job)["pool_name"] == f"osac-{EXT_POOL}"
    assert nc.ones_external_plan(job)["cidr"] == "203.0.113.0/30"


@pytest.mark.parametrize("cidrs", [[], ["203.0.113.1/30"], ["203.0.113.0/30", "198.51.100.0/30"], ["2001:db8::/64"],
                                   "203.0.113.0/30"])
def test_external_plan_refuses_a_bad_pool(cidrs):
    out = nc.ones_external_plan({"task": "create_external_ip_pool", "resource": _pool_snap(cidrs)})
    assert out["error"].startswith(nc.INPUT_PREFIX)


def test_external_plan_of_an_external_ip():
    job = {"task": "create_external_ip", "resource": {"id": EXT_EIP, "kind": "ExternalIP"},
           "external_ip_pool": _pool_snap(["203.0.113.0/30"])}
    out = nc.ones_external_plan(job)
    assert (out["error"], out["pool_name"], out["reservation_id"]) == ("", f"osac-{EXT_POOL}", EXT_EIP)


def test_external_plan_of_an_attachment():
    job = {"task": "attach_external_ip", "external_ip": {"id": EXT_EIP, "address": "203.0.113.1"},
           "destination": {"address": "10.0.1.17", "routing_domain": {
               "type": "tenant_virtual_network", "virtual_network_id": EXT_VN, "subnet_id": EXT_VN}}}
    out = nc.ones_external_plan(job)
    assert (out["error"], out["external"], out["local"], out["virtual_network_id"]) == (
        "", "203.0.113.1", "10.0.1.17", EXT_VN)


@pytest.mark.parametrize("change", [
    {"external_ip": {"id": EXT_EIP, "address": "203.0.113.01"}},
    {"destination": {"address": "10.0.1.17", "routing_domain": {"type": "provider_management"}}},
    {"destination": {"address": "10.0.1", "routing_domain": {"type": "tenant_virtual_network",
                                                             "virtual_network_id": EXT_VN}}},
])
def test_external_plan_refuses_a_bad_attachment(change):
    job = {"task": "attach_external_ip", "external_ip": {"id": EXT_EIP, "address": "203.0.113.1"},
           "destination": {"address": "10.0.1.17", "routing_domain": {
               "type": "tenant_virtual_network", "virtual_network_id": EXT_VN}}}
    job.update(change)
    assert nc.ones_external_plan(job)["error"].startswith(nc.INPUT_PREFIX)


def test_result_external_ip():
    assert nc.ones_contract_result({"external_ip": {"address": "203.0.113.1"}}) == {
        "external_ip": {"address": "203.0.113.1"}}
    with pytest.raises(ValueError):
        nc.ones_contract_result({"external_ip": {"address": "203.0.113.01"}})


def test_client_classifiers():
    assert oc.route_missing(oc.OnesError(404, "Not Found", ""))
    assert not oc.route_missing(oc.OnesError(404, "POOL_NOT_FOUND", "Pool 'x' does not exist."))
    assert oc.request_in_flight(oc.OnesError(409, "GATEWAY_CONFLICT", "Gateway gw already has a request in flight"))
    assert oc.gateway_not_attached(oc.OnesError(409, "GATEWAY_CONFLICT",
                                                "Tenant 't' is not attached on gateway gw. It is attached ..."))
    long_tail = "x" * 400 + " elastic IP 1.2.3.4 is tenant 't''s last way to the internet"
    assert oc.gateway_last_address(oc.OnesError(502, "GATEWAY_UPSTREAM_REJECTED", long_tail))
    with pytest.raises(oc.OnesError) as caught:
        oc.require_converged({"converged": False, "revision": 9}, "x")
    assert caught.value.retryable
