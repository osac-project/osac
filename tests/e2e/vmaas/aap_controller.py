"""Shared AAP Controller API access for the VMaaS e2e suites.

Provides kubectl-port-forward-based access to the AAP Controller API (the
pattern of ``test_native_csi_driver_install.py``): the API token from the
``osac-aap-api-token`` Secret, an authenticated request helper, job stdout
(task log) fetching, and job-template enablement.
"""

from __future__ import annotations

import base64
import json
import select
import subprocess
import urllib.error
import urllib.parse
import urllib.request
from collections.abc import Iterator
from contextlib import contextmanager
from typing import Any

from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.runner import env, managed_process, poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind

_CONTROLLER_API_OPENER = urllib.request.build_opener(urllib.request.ProxyHandler({}))


@contextmanager
def controller_api_proxy(k8s: K8sClient) -> Iterator[str]:
    """Provide AAP access through kubectl's authenticated local port-forward
    (the pattern of test_native_csi_driver_install.py)."""
    with managed_process(
        *k8s._base(),
        "port-forward",
        "--address=127.0.0.1",
        "-n",
        k8s.namespace,
        "service/osac-aap",
        ":80",
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
    ) as port_forward:
        output_buffer = bytearray()

        def _read_local_port() -> int | None:
            if select.select([port_forward.stdout], [], [], 0)[0]:
                chunk = port_forward.stdout.read1(4096)
                if chunk:
                    output_buffer.extend(chunk)
            for line in output_buffer.decode("utf-8", errors="replace").splitlines():
                # Forwarding from 127.0.0.1:43123 -> 80
                if "Forwarding from 127.0.0.1:" in line:
                    return int(line.split("127.0.0.1:")[1].split(" ")[0])
            return None

        local_port = poll_until(
            fn=_read_local_port,
            until=lambda port: port is not None,
            retries=30,
            delay=1,
            description="AAP Controller port-forward",
            resource_kind=WaitResourceKind.SERVICE,
            resource_id=f"{k8s.namespace}/osac-aap",
        )
        yield f"http://127.0.0.1:{local_port}/api/controller/v2"


def controller_request(
    *, controller_url: str, token: str, path: str, payload: dict[str, Any] | None = None, method: str | None = None
) -> dict[str, Any]:
    body = json.dumps(payload).encode("utf-8") if payload is not None else None
    request = urllib.request.Request(
        f"{controller_url}/{path}",
        data=body,
        headers={"Authorization": f"Bearer {token}", "Content-Type": "application/json"},
        method=method or ("POST" if body is not None else "GET"),
    )
    with _CONTROLLER_API_OPENER.open(request, timeout=30) as response:
        response_body = response.read()
        return json.loads(response_body) if response_body else {}


def aap_api_token(k8s_hub_client: K8sClient) -> str:
    secret = k8s_hub_client.get_json(resource="secret", name="osac-aap-api-token")
    encoded_token = secret.get("data", {}).get("token", "")
    assert encoded_token, "AAP API token Secret has no token key"
    return base64.b64decode(encoded_token).decode("utf-8")


def job_stdout(*, controller_url: str, token: str, job_id: str) -> str:
    """A job's task log, in the JSON stdout format."""
    content = controller_request(
        controller_url=controller_url, token=token, path=f"jobs/{job_id}/stdout/?format=json"
    ).get("content", "")
    assert isinstance(content, str) and content, f"AAP job {job_id} returned no JSON stdout content"
    return content


def provision_template_name() -> str:
    """The AAP provision job template name (config-as-code:
    ``<prefix>-create-compute-instance``)."""
    prefix = env("OSAC_AAP_TEMPLATE_PREFIX", "osac")
    return f"{prefix}-create-compute-instance"


def set_job_template_enabled(*, controller_url: str, token: str, template_name: str, enabled: bool) -> None:
    """Enable or disable a job template — a disabled template cannot be
    launched, so the operator's job launch retries with backoff while the
    volumes keep provisioning."""
    templates = controller_request(
        controller_url=controller_url,
        token=token,
        path=f"job_templates/?{urllib.parse.urlencode({'name': template_name})}",
    ).get("results", [])
    matching = [item for item in templates if item.get("name") == template_name]
    assert len(matching) == 1, f"Expected exactly one AAP template named {template_name}"
    controller_request(
        controller_url=controller_url,
        token=token,
        path=f"job_templates/{matching[0]['id']}/",
        payload={"enabled": enabled},
        method="PATCH",
    )
