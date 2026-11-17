"""Pure logic of the ONES Fabric Manager role (osac.templates.ones).

The helper task files of roles/ones only call these filters, so the contract
rules can be tested without ONES:

- ``ones_contract_settings_error``: checks the ONES_* settings a task needs.
- ``ones_contract_input``: checks osac_job_vars and returns the API IDs.
- ``ones_contract_names``: the only place that builds ONES object names.
- ``ones_attachment_plan``: reads the interface of a NetworkAttachment.
- ``ones_contract_result``: the only place that shapes ``osac_result``.

ONES model (ONES Fabric Manager tenant API): a VirtualNetwork is one ONES
tenant; Fabric Manager picks its VLAN, VNIs, VRF and subnets. A physical
NetworkAttachment adds the whole host to the tenant.
"""

from __future__ import annotations

import re
from typing import Any
from urllib.parse import urlsplit

_UUID = re.compile(r"^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
_MAC = re.compile(r"^[0-9a-fA-F]{2}(:[0-9a-fA-F]{2}){5}$")
_SERVER = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$")
_TENANT = re.compile(r"^[A-Za-z][A-Za-z0-9_-]{0,31}$")

SETTINGS_PREFIX = "Missing or malformed setting in network-fulfillment-ig: "
INPUT_PREFIX = "ONES invalid task input: "
SETTING_GROUPS = ("connection", "fabric", "bm_provisioning_tenant")
PARENTS = {"virtual_network": "VirtualNetwork", "subnet": "Subnet"}
RESULT_KEYS = ("backend_id", "dhcp_lease")

# ONES limits tenant names per fabric and does not publish the limit; the
# shared-services tenant allows 12 characters. "osac" plus the first 8 hex
# digits of the VirtualNetwork ID fits; the full ID is kept in the tenant
# description as the owner marker, so a prefix collision is refused, not reused.
TENANT_PREFIX = "osac"
TENANT_ID_CHARS = 8


def _url_ok(value: Any) -> bool:
    if not isinstance(value, str) or not value.strip():
        return False
    parts = urlsplit(value.strip())
    return parts.scheme in ("http", "https") and bool(parts.hostname)


def ones_contract_settings_error(settings: Any, required: Any) -> str:
    """Return "" when the required setting groups are usable, else the message.

    Groups: connection (url, username, password, optional fm_direct_url),
    fabric, bm_provisioning_tenant (optional; checked only when set).
    """
    settings = settings if isinstance(settings, dict) else {}
    required = list(required or [])
    unknown = [g for g in required if g not in SETTING_GROUPS]
    if unknown:
        return f"unknown setting group(s): {', '.join(map(str, unknown))}"
    bad = []
    if "connection" in required:
        if not _url_ok(settings.get("url")):
            bad.append("ONES_URL")
        if not str(settings.get("username") or "").strip():
            bad.append("ONES_USERNAME")
        if not settings.get("has_password"):
            bad.append("ONES_PASSWORD")
        direct = settings.get("fm_direct_url") or ""
        if direct and not _url_ok(direct):
            bad.append("ONES_FM_DIRECT_URL")
        if int(settings.get("wait_timeout") or 0) <= 0:
            bad.append("ONES_WAIT_TIMEOUT")
    if "fabric" in required and not re.match(r"^[A-Za-z0-9._-]{1,64}$", str(settings.get("fabric") or "")):
        bad.append("ONES_FABRIC")
    if "bm_provisioning_tenant" in required:
        value = str(settings.get("bm_provisioning_tenant") or "")
        if value and not _TENANT.match(value):
            bad.append("ONES_BM_PROVISIONING_TENANT")
    return SETTINGS_PREFIX + ", ".join(bad) if bad else ""


def _api_id(value: Any) -> bool:
    return isinstance(value, str) and bool(_UUID.match(value))


def ones_contract_input(job: Any, require: Any = None) -> dict:
    """Check the task input: {error, resource_id, resource_kind, virtual_network_id, subnet_id}."""
    out = {"error": None, "resource_id": "", "resource_kind": "", "virtual_network_id": "", "subnet_id": ""}

    def fail(message: str) -> dict:
        out["error"] = INPUT_PREFIX + message
        return out

    job = job if isinstance(job, dict) else {}
    resource = job.get("resource")
    if not isinstance(resource, dict):
        return fail("resource must be a mapping")
    kind = resource.get("kind")
    if not isinstance(kind, str) or not kind:
        return fail("resource.kind must be a non-empty string")
    if not _api_id(resource.get("id")):
        return fail("resource.id must be a lowercase UUID API ID")
    out["resource_id"], out["resource_kind"] = resource["id"], kind
    for key, parent_kind in PARENTS.items():
        snap = job.get(key)
        if snap is None:
            if key in (require or []) and kind != parent_kind:
                return fail(f"{key} is required")
        elif not isinstance(snap, dict) or not _api_id(snap.get("id")):
            return fail(f"{key}.id must be a lowercase UUID API ID")
        else:
            out[f"{key}_id"] = snap["id"]
        if kind == parent_kind and not out[f"{key}_id"]:
            out[f"{key}_id"] = resource["id"]
    return out


def ones_network_type_error(job: Any) -> str:
    """ONES serves physical multi-tenancy only: no network_type."""
    value = (job or {}).get("network_type") if isinstance(job, dict) else None
    if value in (None, ""):
        return ""
    return (f"ONES supports physical networks only (no network_type), not {str(value)[:40]!r}; "
            "EVPN hand-off to the Kubernetes manager is not implemented")


def ones_contract_names(ids: Any) -> dict:
    """ONES names from the API IDs: {tenant, owner_marker}; "" when the VN ID is unknown."""
    ids = ids if isinstance(ids, dict) else {}
    vn = ids.get("virtual_network_id")
    if not _api_id(vn):
        return {"tenant": "", "owner_marker": ""}
    return {
        "tenant": TENANT_PREFIX + vn.replace("-", "")[:TENANT_ID_CHARS],
        "owner_marker": f"osac-vn:{vn}",
    }


def ones_tenant_description(ids: Any, osac_tenant: Any = "") -> str:
    """Description of the ONES tenant: the owner marker, plus the OSAC tenant."""
    names = ones_contract_names(ids)
    tenant = str(osac_tenant or "")[:40]
    return names["owner_marker"] + (f" tenant:{tenant}" if tenant else "")


def ones_attachment_plan(job: Any) -> dict:
    """{error, kind, host_name, port, mac}; kind is overlay or physical. Errors are final."""
    job = job if isinstance(job, dict) else {}
    attachment = job.get("network_attachment") if isinstance(job.get("network_attachment"), dict) else {}
    interface = attachment.get("interface") if isinstance(attachment.get("interface"), dict) else {}
    kind = interface.get("type")
    if kind == "overlay":
        return {"error": "", "kind": "overlay"}

    def bad(message: str) -> dict:
        return {"error": INPUT_PREFIX + message, "kind": ""}

    if kind != "physical":
        return bad(f"network_attachment.interface.type must be overlay or physical, not {str(kind)[:20]!r}")
    subnet = job.get("subnet") if isinstance(job.get("subnet"), dict) else {}
    if not _api_id(attachment.get("subnet")) or attachment.get("subnet") != subnet.get("id"):
        return bad("network_attachment.subnet must equal subnet.id")
    target = job.get("target") if isinstance(job.get("target"), dict) else {}
    host = target.get("host_name")
    name = interface.get("name")
    mac = interface.get("mac_address")
    if not isinstance(host, str) or not _SERVER.match(host):
        return bad("target.host_name must be an ONES server name (letters, digits, '.', '_', '-')")
    if not isinstance(name, str) or not name.strip() or len(name) > 64:
        return bad("network_attachment.interface.name must be a non-empty interface name")
    if not isinstance(mac, str) or not _MAC.match(mac):
        return bad("network_attachment.interface.mac_address must be a MAC address like aa:bb:cc:dd:ee:ff")
    return {"error": "", "kind": "physical", "host_name": host, "port": name, "mac": mac.lower()}


def ones_contract_result(raw: Any) -> dict:
    """Shape an osac_result: backend_id as a string, dhcp_lease {ip_address, mac_address}."""
    raw = raw if isinstance(raw, dict) else {}
    unknown = sorted(set(raw) - set(RESULT_KEYS))
    if unknown:
        raise ValueError(f"unknown osac_result keys: {', '.join(unknown)}")
    out: dict = {}
    if raw.get("backend_id") not in (None, ""):
        out["backend_id"] = str(raw["backend_id"])
    lease = raw.get("dhcp_lease")
    if lease:
        out["dhcp_lease"] = {"ip_address": str(lease["ip_address"]), "mac_address": str(lease["mac_address"])}
    return out


def ones_failure(result: Any) -> dict:
    """Classify a failed aviz.ones module result: {message, retryable}.

    The module reports ``retryable`` itself; a failure without it (a crash,
    a missing module) is retryable. The message has no response body.
    """
    result = result if isinstance(result, dict) else {}
    message = str(result.get("msg") or "the ONES call failed")[:400]
    retryable = result.get("retryable")
    return {"message": message, "retryable": True if retryable is None else bool(retryable)}


class FilterModule:
    def filters(self) -> dict[str, Any]:
        return {
            "ones_contract_settings_error": ones_contract_settings_error,
            "ones_contract_input": ones_contract_input,
            "ones_network_type_error": ones_network_type_error,
            "ones_contract_names": ones_contract_names,
            "ones_tenant_description": ones_tenant_description,
            "ones_attachment_plan": ones_attachment_plan,
            "ones_contract_result": ones_contract_result,
            "ones_failure": ones_failure,
        }
