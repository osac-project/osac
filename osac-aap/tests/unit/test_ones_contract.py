"""Unit tests of the ONES contract filters and the aviz.ones client (no Ansible run)."""

from __future__ import annotations

import importlib.util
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
def test_names_fit_the_short_ones_limit_and_keep_the_full_id_as_marker():
    names = nc.ones_contract_names({"virtual_network_id": VN})
    assert names == {"tenant": "osac3f1c9a2e", "owner_marker": f"osac-vn:{VN}"}
    assert len(names["tenant"]) <= 12
    assert nc.ones_contract_names({"virtual_network_id": "not-a-uuid"}) == {"tenant": "", "owner_marker": ""}


def test_description_carries_marker_and_osac_tenant():
    assert nc.ones_tenant_description({"virtual_network_id": VN}, "tenant-a") == f"osac-vn:{VN} tenant:tenant-a"


@pytest.mark.parametrize("settings,required,expected", [
    ({"url": "https://ones:8089", "username": "u", "has_password": True, "wait_timeout": 5}, ["connection"], ""),
    ({"url": "ones:8089", "username": "u", "has_password": True, "wait_timeout": 5}, ["connection"], "ONES_URL"),
    ({"url": "https://o", "username": "", "has_password": False, "wait_timeout": 5}, ["connection"], "ONES_USERNAME, ONES_PASSWORD"),
    ({"url": "https://o", "username": "u", "has_password": True, "wait_timeout": 0}, ["connection"], "ONES_WAIT_TIMEOUT"),
    ({"fabric": "fab 1"}, ["fabric"], "ONES_FABRIC"),
    ({"bm_provisioning_tenant": ""}, ["bm_provisioning_tenant"], ""),
    ({"bm_provisioning_tenant": "9bad"}, ["bm_provisioning_tenant"], "ONES_BM_PROVISIONING_TENANT"),
])
def test_settings_error(settings, required, expected):
    out = nc.ones_contract_settings_error(settings, required)
    assert out == (nc.SETTINGS_PREFIX + expected if expected else "")


def test_input_requires_parents_and_uuid_ids():
    job = {"resource": {"kind": "Subnet", "id": SUBNET}}
    assert "virtual_network is required" in nc.ones_contract_input(job, ["virtual_network"])["error"]
    job["virtual_network"] = {"id": VN}
    out = nc.ones_contract_input(job, ["virtual_network"])
    assert out["error"] is None and out["virtual_network_id"] == VN and out["subnet_id"] == SUBNET
    assert "lowercase UUID" in nc.ones_contract_input({"resource": {"kind": "X", "id": VN.upper()}})["error"]


def test_network_type_only_physical():
    assert nc.ones_network_type_error({}) == ""
    assert "physical networks only" in nc.ones_network_type_error({"network_type": "evpn"})


def test_attachment_plan():
    job = {"subnet": {"id": SUBNET}, "target": {"host_name": "bm-1"},
           "network_attachment": {"subnet": SUBNET, "interface": {"type": "physical", "name": "eth0", "mac_address": "AA:BB:CC:00:00:01"}}}
    assert nc.ones_attachment_plan(job) == {"error": "", "kind": "physical", "host_name": "bm-1", "port": "eth0", "mac": "aa:bb:cc:00:00:01"}
    job["target"]["host_name"] = "bad host"
    assert "host_name" in nc.ones_attachment_plan(job)["error"]
    assert nc.ones_attachment_plan({"network_attachment": {"interface": {"type": "overlay"}}})["kind"] == "overlay"


def test_result_shape_and_unknown_keys():
    assert nc.ones_contract_result({"backend_id": 7}) == {"backend_id": "7"}
    with pytest.raises(ValueError):
        nc.ones_contract_result({"l3_vni": 1})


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
        assert c.wait_config("t1")["config_status"] == "1"
        c.patch_servers("t1", "ADD", ["bm-host-1"])
        assert oc.tenant_servers(c.wait_config("t1")) == ["bm-host-1"]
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
