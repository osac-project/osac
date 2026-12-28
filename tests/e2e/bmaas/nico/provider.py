"""Read-only provider observations for the two OSAC test hosts."""

from __future__ import annotations

import json
from dataclasses import dataclass
from pathlib import Path
from typing import Any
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
        assert definition["name"] == f"osac-bmi-{uid}"
        assert definition["tenantId"] == self.tenant_id
        parameters = {v["name"]: v["value"] for v in definition["ipxeTemplateParameters"]}
        assert parameters["image_url"] == offering.source
        assert parameters["image_sha"] == offering.digest
        self.check_network(instance["vpcId"])
        return Allocation(host, uid, instance["id"], os_id, instance["vpcId"])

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
        return self.tenant.absent(f"instance/{allocation.instance}") and self.tenant.absent(
            f"operating-system/{allocation.os_id}"
        )
