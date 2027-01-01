"""Read the deployed NICo setup without loading credential secrets."""

from __future__ import annotations

import base64
import json
import os
from dataclasses import dataclass
from pathlib import Path
from typing import Any, TypeVar
from urllib.parse import urlsplit
from uuid import UUID

import pytest
import requests
import yaml

from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.runner import env

requires_nico = pytest.mark.skipif(
    os.getenv("OSAC_INVENTORY_BACKEND") != "nico", reason="requires a NICo candidate deployment"
)


@dataclass(frozen=True)
class Site:
    site_id: str
    type_id: str
    pool: dict[str, str]
    org: str
    api_url: str
    client_id: str
    token_url: str

    @classmethod
    def expected(cls) -> Site:
        pool = json.loads(env("OSAC_NICO_POOL_SELECTOR"))
        assert isinstance(pool, dict) and pool
        return cls(
            site_id=str(UUID(env("OSAC_NICO_SITE_ID"))),
            type_id=str(UUID(env("OSAC_NICO_TYPE_ID"))),
            pool=pool,
            org=env("OSAC_NICO_ORG"),
            api_url=env("OSAC_NICO_API_URL").rstrip("/"),
            client_id=env("OSAC_NICO_CLIENT_ID"),
            token_url=env("OSAC_NICO_TOKEN_URL"),
        )


@dataclass(frozen=True)
class ReadOnlyAPI:
    base: str
    token_file: Path

    def get(self, path: str, **params: str) -> dict[str, Any]:
        return self._request(path, params).json()

    def absent(self, path: str) -> bool:
        return self._request(path, {}, missing_ok=True).status_code == 404

    def _request(self, path: str, params: dict[str, str], *, missing_ok: bool = False) -> requests.Response:
        __tracebackhide__ = True
        url = urlsplit(self.base)
        assert url.scheme == "https" and url.hostname and not url.username
        response = requests.get(
            f"{self.base.rstrip('/')}/{path}",
            headers={"Authorization": "Bearer " + self.token_file.read_text().strip()},
            params=params,
            allow_redirects=False,
            timeout=30,
        )
        if response.status_code != 200 and not (response.status_code == 404 and missing_ok):
            raise AssertionError(f"{path.split('/')[0]} lookup returned HTTP {response.status_code}")
        return response


def _operator_config(k8s: K8sClient, volumes: dict[str, str], kind: str) -> dict[str, Any]:
    __tracebackhide__ = True
    key = "{.data." + kind + r"\.yaml}"
    data = k8s.get_jsonpath(resource="secret", name=volumes[f"{kind}-config"], jsonpath=key)
    config = yaml.safe_load(base64.b64decode(data, validate=True))
    assert config["type"] == "nico"
    return config["options"]["nico"]


def check_operator(k8s: K8sClient, site: Site) -> str:
    name = env("OSAC_NICO_BMF_DEPLOYMENT")
    deployment = k8s.get_json(resource="deployment", name=name)
    assert deployment["status"].get("availableReplicas", 0) > 0
    pod = deployment["spec"]["template"]["spec"]
    manager = next(c for c in pod["containers"] if c["name"] == "manager")
    setting = next(v for v in manager["env"] if v["name"] == "OSAC_ENABLE_NETWORKING_PROVISIONING")
    assert setting["value"] == "false"
    volumes = {v["name"]: v["secret"]["secretName"] for v in pod["volumes"] if "secret" in v}
    for kind in ("inventory", "management"):
        config = _operator_config(k8s, volumes, kind)
        assert config["url"].rstrip("/") == site.api_url
        assert config["org"] == site.org
        assert config["credentials"]["clientId"] == site.client_id
        assert config["credentials"]["tokenUrl"] == site.token_url
        assert config["credentials"]["clientSecretFile"] == f"/etc/osac/{kind}/client-secret"
        if kind == "inventory":
            assert config["siteId"] == site.site_id
            assert config["machinePoolSelector"] == site.pool
    return str(manager["image"])


def check_aap(site: Site) -> None:
    __tracebackhide__ = True
    controller = ReadOnlyAPI(env("OSAC_NICO_AAP_URL"), Path(env("OSAC_NICO_AAP_TOKEN_FILE")))
    prefix = env("AAP_PREFIX", "osac")
    ids = set()
    for action in ("create", "delete"):
        name = f"{prefix}-{action}-bare-metal-instance"
        [template] = controller.get("job_templates/", name=name)["results"]
        credentials = controller.get(f"job_templates/{template['id']}/credentials/", name=f"{prefix}-nico")
        [credential] = credentials["results"]
        ids.add(credential["id"])
    assert len(ids) == 1
    inputs = controller.get(f"credentials/{ids.pop()}/")["inputs"]
    assert inputs["api_url"].rstrip("/") == site.api_url
    assert inputs["organization"] == site.org
    assert inputs["client_id"] == site.client_id
    assert inputs["token_url"] == site.token_url


@dataclass(frozen=True)
class Offering:
    item_id: str
    type_id: str
    image_id: str
    source: str
    digest: str


_T = TypeVar("_T")


def field(data: dict[str, _T], name: str) -> _T | None:
    first, *rest = name.split("_")
    return data.get(name, data.get(first + "".join(part.title() for part in rest)))
