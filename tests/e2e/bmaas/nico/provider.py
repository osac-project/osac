"""Read-only provider observations for the two OSAC test hosts."""

from __future__ import annotations

import json
from dataclasses import dataclass
from pathlib import Path
from typing import Any, Literal
from urllib.parse import quote

from tests.e2e.bmaas.nico.setup import Offering, ReadOnlyAPI, Site
from tests.e2e.core.runner import env

CLAIM = "osac.openshift.io/bmi-uid"


@dataclass(frozen=True)
class Allocation:
    machine: str
    uid: str
    instance: str
    os_id: str
    os_ownership: Literal["tenant", "published"]
    os_signature: dict[str, Any]
    vpc: str


def check_launch(job_id: str, uid: str, host: str) -> None:
    __tracebackhide__ = True
    controller = ReadOnlyAPI(env("OSAC_NICO_AAP_URL"), Path(env("OSAC_NICO_AAP_TOKEN_FILE")))
    job = controller.get(f"jobs/{int(job_id)}/")
    resource = json.loads(job["extra_vars"])["osac_job_vars"]["resource"]
    assert resource["metadata"]["uid"] == uid
    assert resource["spec"]["externalHostID"] == host
    assert resource["spec"]["hostClass"] == "nico"


class Provider:
    def __init__(self, site: Site) -> None:
        self.site = site
        self.tenant = self._api(site.org)
        self.tenant_id = self.tenant.get("tenant/current")["id"]
        assert isinstance(self.tenant_id, str) and self.tenant_id, "configured NICo tenant ID is missing"

    def _api(self, org: str) -> ReadOnlyAPI:
        return ReadOnlyAPI(
            f"{self.site.api_url}/v2/org/{quote(org, safe='')}/nico", Path(env("OSAC_NICO_OBSERVER_TOKEN_FILE"))
        )

    def machine(self, host: str) -> dict[str, Any]:
        machine = self.tenant.get(f"machine/{quote(host, safe='')}", includeRelation="InfrastructureProvider")
        assert machine["id"] == host
        assert machine["siteId"] == self.site.site_id
        assert machine["instanceTypeId"] == self.site.type_id
        assert self.site.pool.items() <= machine["labels"].items()
        return machine

    def check_claim(self, host: str, uid: str) -> dict[str, Any]:
        machine = self.machine(host)
        assert machine["labels"].get(CLAIM) == uid
        return machine

    def check_os_ownership(self, definition: dict[str, Any]) -> Literal["tenant", "published"]:
        """Classify a per-BMI Operating System definition from its NICo owner fields.

        NICo serializes both fields on every definition; the inactive owner is
        null. Reuse permission never grants deletion permission, so ownership
        must be positively established: a foreign tenant, a missing field, an
        unknown owner or conflicting owners all fail the observation.
        """
        __tracebackhide__ = True
        missing = [field for field in ("tenantId", "infrastructureProviderId") if field not in definition]
        assert not missing, f"Operating System response is missing owner fields: {missing}"
        os_tenant_id = definition["tenantId"]
        provider_id = definition["infrastructureProviderId"]
        if os_tenant_id == self.tenant_id:
            assert not provider_id, "Operating System reports both tenant and provider ownership"
            return "tenant"
        assert os_tenant_id is None, "Operating System belongs to a different tenant"
        assert provider_id, "Operating System reports no owner"
        return "published"

    @staticmethod
    def os_signature(definition: dict[str, Any]) -> dict[str, Any]:
        """Stable identity of a definition, for comparing a published survivor.

        Volatile fields such as status, site-association state and owner
        summaries are excluded; ownership is classified separately at each
        read through ``check_os_ownership``.
        """
        __tracebackhide__ = True
        return {
            "name": definition["name"],
            "ipxeTemplateId": definition["ipxeTemplateId"],
            "allowOverride": definition["allowOverride"],
            "parameters": {item["name"]: item["value"] for item in definition["ipxeTemplateParameters"]},
        }

    def allocation(self, host: str, uid: str, offering: Offering) -> Allocation:
        machine = self.check_claim(host, uid)
        instance = self.tenant.get(f"instance/{machine['instanceId']}")
        assert instance["tenantId"] == self.tenant_id
        assert instance["machineId"] == host
        assert instance["siteId"] == self.site.site_id
        assert instance["labels"][CLAIM] == uid
        assert instance["status"] == "Ready"
        os_id = instance["operatingSystemId"]
        definition = self.tenant.get(f"operating-system/{os_id}")
        assert definition["id"] == os_id
        assert definition["name"] == f"osac-bmi-{uid}"
        os_ownership = self.check_os_ownership(definition)
        signature = self.os_signature(definition)
        assert signature["parameters"]["image_url"] == offering.source
        assert signature["parameters"]["image_sha"] == offering.digest
        self.check_network(instance["vpcId"])
        return Allocation(host, uid, instance["id"], os_id, os_ownership, signature, instance["vpcId"])

    def check_network(self, vpc_id: str) -> None:
        vpc = self.tenant.get(f"vpc/{vpc_id}")
        assert vpc["tenantId"] == self.tenant_id
        assert vpc["siteId"] == self.site.site_id
        assert vpc["name"] == "osac-provisioning"
        assert vpc["networkVirtualizationType"] == "FLAT"
        assert vpc["status"] == "Ready"

    def power(self, allocation: Allocation) -> str:
        machine = self.check_claim(allocation.machine, allocation.uid)
        assert machine["instanceId"] == allocation.instance
        api = self._api(machine["infrastructureProvider"]["org"])
        tray = api.get(f"tray/{machine['controllerMachineId']}/power", siteId=self.site.site_id)
        return str(tray["actual"].get("state", ""))

    def released(self, allocation: Allocation) -> bool:
        machine = self.machine(allocation.machine)
        if CLAIM in machine["labels"] or machine.get("instanceId") or machine["status"] != "Ready":
            return False
        if not self.tenant.absent(f"instance/{allocation.instance}"):
            return False
        if allocation.os_ownership == "tenant":
            return self.tenant.absent(f"operating-system/{allocation.os_id}")

        definition = self.tenant.get(f"operating-system/{allocation.os_id}")
        assert definition["id"] == allocation.os_id
        assert self.check_os_ownership(definition) == "published"
        assert self.os_signature(definition) == allocation.os_signature, (
            "published Operating System changed after release"
        )
        return True
