"""Pure logic of the ONES Fabric Manager role (osac.templates.ones).

The helper task files of roles/ones only call these filters, so the contract
rules can be tested without ONES:

- ``ones_contract_settings_error``: checks the ONES_* settings a task needs.
- ``ones_contract_input``: checks osac_job_vars and returns the API IDs.
- ``ones_contract_names``: the only place that builds ONES object names.
- ``ones_attachment_plan``: reads the interface of a NetworkAttachment.
- ``ones_nat_plan``: reads the ExternalIP address of a NATGateway task.
- ``ones_external_plan``: reads the input of the ExternalIPPool, ExternalIP
  and ExternalIP attachment tasks and builds their ONES names.
- ``ones_contract_result``: the only place that shapes ``osac_result``.

ONES model (ONES Fabric Manager tenant API): a VirtualNetwork is one ONES
tenant; Fabric Manager picks its VLAN, VNIs, VRF and subnets. A physical
NetworkAttachment adds the whole host to the tenant.
"""

from __future__ import annotations

import base64
import hashlib
import ipaddress
import re
from typing import Any
from urllib.parse import urlsplit

_UUID = re.compile(r"^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
_MAC = re.compile(r"^[0-9a-fA-F]{2}(:[0-9a-fA-F]{2}){5}$")
_SERVER = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$")
_TENANT = re.compile(r"^[A-Za-z][A-Za-z0-9_-]{0,31}$")

SETTINGS_PREFIX = "Missing or malformed setting in network-fulfillment-ig: "
INPUT_PREFIX = "ONES invalid task input: "
SETTING_GROUPS = ("connection", "fabric", "bm_provisioning_tenant", "gateway")
PARENTS = {"virtual_network": "VirtualNetwork", "subnet": "Subnet"}
RESULT_KEYS = ("backend_id", "l3_vni", "network_segment", "dhcp_lease", "external_ip")
# ONES external address pools are named after the ExternalIPPool API ID.
POOL_PREFIX = "osac-"
NETWORK_TYPES = ("evpn",)
MAX_VNI = 16777215

# ONES creates a VRF named "VRF" + tenant name on the switches (Cumulus,
# SONiC), and Linux device names stop at 15 characters, so a tenant name has
# at most 12. OSAC IDs are UUIDv7: their leading digits are a millisecond
# timestamp, the same for every ID made within about 65 seconds, so the name
# does not use them. It is "osac" plus 8 lowercase base32 characters (40 bits)
# of SHA-256 of the full VirtualNetwork ID: one case and no symbols, so it is
# safe as a VRF name. The full ID stays in the tenant description as the
# owner marker. When a candidate name belongs to another VirtualNetwork, the
# next one is used (see ones_contract_names and aviz.ones.ones_tenant_name).
TENANT_PREFIX = "osac"
# ONES rejects a longer tenant description (VALIDATION_ERROR).
ONES_DESCRIPTION_MAX = 60
TENANT_ID_CHARS = 8
# Candidate names per VirtualNetwork; all taken by others is a final error.
TENANT_CANDIDATES = 4
TENANT_MAX = 12


def _url_ok(value: Any) -> bool:
    if not isinstance(value, str) or not value.strip():
        return False
    parts = urlsplit(value.strip())
    return parts.scheme in ("http", "https") and bool(parts.hostname)


def ones_contract_settings_error(settings: Any, required: Any) -> str:
    """Return "" when the required setting groups are usable, else the message.

    Groups: connection (url, username, password, optional fm_direct_url),
    fabric, bm_provisioning_tenant (optional; checked only when set), gateway
    (ONES_GATEWAY and a positive ONES_NAT_SESSION_LIMIT).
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
    if "gateway" in required:
        if not re.match(r"^[A-Za-z0-9._-]{1,64}$", str(settings.get("gateway") or "")):
            bad.append("ONES_GATEWAY")
        if int(settings.get("nat_session_limit") or 0) <= 0:
            bad.append("ONES_NAT_SESSION_LIMIT")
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
    """ONES serves the evpn network type (and physical-only jobs with none)."""
    value = (job or {}).get("network_type") if isinstance(job, dict) else None
    if value in (None, "") or value in NETWORK_TYPES:
        return ""
    return f"ONES supports network type evpn only, not {str(value)[:40]!r}"


def _vni(value: Any, field: str) -> int:
    if isinstance(value, bool) or not isinstance(value, (int, str)) or not str(value).strip().isdigit():
        raise ValueError(f"ONES tenant has no valid {field}")
    vni = int(value)
    if not 1 <= vni <= MAX_VNI:
        raise ValueError(f"ONES tenant {field} {vni} is outside 1-{MAX_VNI}")
    return vni


def ones_tenant_vnis(tenant: Any) -> dict:
    """The tenant's EVPN VNIs: {l3_vni: nsVniId (VRF), l2_vni: vlanVniId (VLAN)}.

    nsVniId is the north-south VRF VNI and vlanVniId the VNI of the tenant
    VLAN; vniId is the east-west GPU network and is not used. Raises
    ValueError when either is missing or invalid, or they are equal.
    """
    tenant = tenant if isinstance(tenant, dict) else {}
    l3 = _vni(tenant.get("nsVniId"), "nsVniId")
    l2 = _vni(tenant.get("vlanVniId"), "vlanVniId")
    if l2 == l3:
        raise ValueError(f"ONES tenant nsVniId and vlanVniId are both {l3}")
    return {"l3_vni": l3, "l2_vni": l2}


def ones_tenant_candidate(vn: str, k: int = 0) -> str:
    """Candidate k of the ONES tenant name of VirtualNetwork vn (k = 0 is the usual one)."""
    seed = vn if k == 0 else f"{vn}/{k}"
    digest = hashlib.sha256(seed.encode("ascii")).digest()
    return TENANT_PREFIX + base64.b32encode(digest).decode("ascii")[:TENANT_ID_CHARS].lower()


def ones_contract_names(ids: Any) -> dict:
    """ONES names from the API IDs: {tenant, candidates, owner_marker}.

    tenant is candidate 0; _names.yaml replaces it with the candidate ONES
    holds for this VirtualNetwork (aviz.ones.ones_tenant_name). All values are
    empty when the VN ID is unknown.
    """
    ids = ids if isinstance(ids, dict) else {}
    vn = ids.get("virtual_network_id")
    if not _api_id(vn):
        return {"tenant": "", "candidates": [], "owner_marker": ""}
    candidates = [ones_tenant_candidate(vn, k) for k in range(TENANT_CANDIDATES)]
    return {"tenant": candidates[0], "candidates": candidates, "owner_marker": f"osac-vn:{vn}"}


def ones_tenant_description(ids: Any, osac_tenant: Any = "") -> str:
    """Description of the ONES tenant: the owner marker, plus the OSAC tenant.

    ONES rejects a description over 60 characters (VALIDATION_ERROR). The
    owner marker (44 characters) is always kept whole; the OSAC tenant name is
    cut to fit, or left out when no room remains.
    """
    marker = ones_contract_names(ids)["owner_marker"]
    room = ONES_DESCRIPTION_MAX - len(marker) - len(" tenant:")
    tenant = str(osac_tenant or "")[:max(room, 0)]
    return marker + (f" tenant:{tenant}" if tenant else "")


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


def ones_nat_plan(job: Any) -> dict:
    """{error, address} of a NATGateway task: the ExternalIP address the tenant's traffic leaves with.

    The address must be a canonical IPv4 address; anything else is a final
    input error. ONES translates the whole tenant (its VRF), which holds only
    this VirtualNetwork, so the VirtualNetwork CIDR is not sent.
    """
    job = job if isinstance(job, dict) else {}
    eip = job.get("external_ip") if isinstance(job.get("external_ip"), dict) else {}
    address = eip.get("address")
    try:
        canonical = str(ipaddress.IPv4Address(address)) if isinstance(address, str) else ""
    except ValueError:
        canonical = ""
    if not canonical or canonical != address:
        return {"error": INPUT_PREFIX + "external_ip.address must be a canonical IPv4 address", "address": ""}
    if not _api_id(eip.get("id")):
        return {"error": INPUT_PREFIX + "external_ip.id must be a lowercase UUID API ID", "address": ""}
    return {"error": "", "address": canonical}


def _one_cidr(value: Any) -> str:
    """The single canonical IPv4 CIDR of a pool's spec.cidrs, or ""."""
    if not isinstance(value, list) or len(value) != 1 or not isinstance(value[0], str):
        return ""
    try:
        net = ipaddress.IPv4Network(value[0], strict=True)
    except ValueError:
        return ""
    return str(net) if str(net) == value[0] else ""


def _canonical_ip(value: Any) -> str:
    try:
        text = str(ipaddress.IPv4Address(value)) if isinstance(value, str) else ""
    except ValueError:
        return ""
    return text if text == value else ""


def ones_external_plan(job: Any) -> dict:
    """Input of the external address tasks; errors are final.

    {error, pool_name, cidr, reservation_id, external, local, virtual_network_id}:
    - create/delete_external_ip_pool: resource is the ExternalIPPool
      (spec.cidrs, exactly one IPv4 CIDR); pool_name "osac-<pool API ID>".
    - create/delete_external_ip: resource is the ExternalIP, external_ip_pool
      its pool; reservation_id is the ExternalIP API ID.
    - attach/detach_external_ip: external_ip {id, address} and destination
      {address, routing_domain {type: tenant_virtual_network,
      virtual_network_id, subnet_id}}. ONES serves tenant VirtualNetworks
      only; provider_management is refused.
    """
    job = job if isinstance(job, dict) else {}
    out = {"error": "", "pool_name": "", "cidr": "", "reservation_id": "", "external": "", "local": "",
           "virtual_network_id": ""}

    def bad(message: str) -> dict:
        return dict(out, error=INPUT_PREFIX + message)

    task = str(job.get("task") or "")
    resource = job.get("resource") if isinstance(job.get("resource"), dict) else {}
    if task.endswith("external_ip_pool"):
        cidr = _one_cidr((resource.get("spec") or {}).get("cidrs"))
        if not cidr:
            return bad("resource.spec.cidrs must hold exactly one canonical IPv4 CIDR")
        return dict(out, pool_name=POOL_PREFIX + str(resource.get("id")), cidr=cidr)
    if task in ("create_external_ip", "delete_external_ip"):
        pool = job.get("external_ip_pool") if isinstance(job.get("external_ip_pool"), dict) else {}
        if not _api_id(pool.get("id")):
            return bad("external_ip_pool.id must be a lowercase UUID API ID")
        cidr = _one_cidr((pool.get("spec") or {}).get("cidrs"))
        if not cidr:
            return bad("external_ip_pool.spec.cidrs must hold exactly one canonical IPv4 CIDR")
        return dict(out, pool_name=POOL_PREFIX + pool["id"], cidr=cidr, reservation_id=str(resource.get("id")))
    if task in ("attach_external_ip", "detach_external_ip"):
        eip = job.get("external_ip") if isinstance(job.get("external_ip"), dict) else {}
        external = _canonical_ip(eip.get("address"))
        if not external:
            return bad("external_ip.address must be a canonical IPv4 address")
        dest = job.get("destination") if isinstance(job.get("destination"), dict) else {}
        domain = dest.get("routing_domain") if isinstance(dest.get("routing_domain"), dict) else {}
        if domain.get("type") != "tenant_virtual_network":
            return bad("ONES serves destination.routing_domain.type tenant_virtual_network only, not "
                       f"{str(domain.get('type'))[:40]!r}")
        if not _api_id(domain.get("virtual_network_id")):
            return bad("destination.routing_domain.virtual_network_id must be a lowercase UUID API ID")
        local = _canonical_ip(dest.get("address"))
        if not local:
            return bad("destination.address must be a canonical IPv4 address")
        return dict(out, external=external, local=local, virtual_network_id=domain["virtual_network_id"])
    return bad(f"task {task[:40]!r} has no external address plan")


def ones_contract_result(raw: Any) -> dict:
    """Shape an osac_result: backend_id a string, VNIs integers, dhcp_lease {ip_address, mac_address}."""
    raw = raw if isinstance(raw, dict) else {}
    unknown = sorted(set(raw) - set(RESULT_KEYS))
    if unknown:
        raise ValueError(f"unknown osac_result keys: {', '.join(unknown)}")
    out: dict = {}
    if raw.get("backend_id") not in (None, ""):
        out["backend_id"] = str(raw["backend_id"])
    if raw.get("l3_vni") not in (None, ""):
        out["l3_vni"] = _vni(raw["l3_vni"], "l3_vni")
    segment = raw.get("network_segment")
    if segment:
        if segment.get("type") not in NETWORK_TYPES:
            raise ValueError(f"network_segment.type must be one of {', '.join(NETWORK_TYPES)}")
        out["network_segment"] = {"type": segment["type"], "l2_vni": _vni(segment.get("l2_vni"), "l2_vni")}
    eip = raw.get("external_ip")
    if eip:
        address = _canonical_ip(eip.get("address"))
        if not address:
            raise ValueError("external_ip.address must be a canonical IPv4 address")
        out["external_ip"] = {"address": address}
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
            "ones_nat_plan": ones_nat_plan,
            "ones_external_plan": ones_external_plan,
            "ones_contract_result": ones_contract_result,
            "ones_tenant_vnis": ones_tenant_vnis,
            "ones_failure": ones_failure,
        }
