"""Run openperouter_evpn through Ansible without a cluster.

The Kind target points the role at a kubeconfig directory of its own; here the
role keeps its fixed one, and _fail.yaml gets failures an API server cannot be
made to answer.
"""

from __future__ import annotations

import copy
import json
import os
import subprocess
import sys
import uuid
from pathlib import Path

import pytest
import yaml

sys.path.insert(0, str(Path(__file__).resolve().parent))
from test_openperouter_evpn_role import ROLE, ROOT, job  # noqa: E402

from provisioning_guard_fixture import mock_guard_read  # noqa: E402

CLUSTERS_DIR = "/var/run/secrets/osac/clusters"


def run(tmp_path: Path, playbook: Path, *args: str, env: dict | None = None) -> tuple[int, dict]:
    """The exit status and the set_stats artifacts of a playbook."""
    proc = subprocess.run(
        [str(Path(sys.executable).parent / "ansible-playbook"), "-i", "localhost,", "-c", "local", str(playbook), *args],
        cwd=ROOT, capture_output=True, text=True, timeout=120,
        env={**os.environ, "ANSIBLE_STDOUT_CALLBACK": "ansible.posix.json", "ANSIBLE_SHOW_CUSTOM_STATS": "true",
             "ANSIBLE_LOCALHOST_WARNING": "False", "ANSIBLE_INVENTORY_UNPARSED_WARNING": "False",
             "ANSIBLE_PYTHON_INTERPRETER": sys.executable, "K8S_AUTH_KUBECONFIG": str(tmp_path / "none"), **(env or {})},
    )
    return proc.returncode, json.loads(proc.stdout[proc.stdout.index("{"):]).get("global_custom_stats") or {}


def run_job(tmp_path: Path, job_vars: dict) -> tuple[int, dict]:
    env: dict = {}
    job_vars = mock_guard_read(tmp_path, copy.deepcopy(job_vars), env)
    extra = tmp_path / "extra.json"
    extra.write_text(json.dumps({"osac_job_vars": job_vars}))
    return run(tmp_path, ROOT / "playbook_osac_network_task.yml", "-e", f"@{extra}", env=env)


def test_the_kubeconfig_comes_from_the_mounted_cluster_directory(tmp_path: Path) -> None:
    assert yaml.safe_load((ROLE / "vars/main.yml").read_text())["openperouter_evpn_clusters_dir"] == CLUSTERS_DIR
    cluster = f"no-such-cluster-{uuid.uuid4()}"
    rc, stats = run_job(tmp_path, job("create_virtual_network", cluster={"id": cluster}))
    assert rc != 0
    assert stats == {"osac_error": {"message": f"No kubeconfig is available for cluster {cluster}", "retryable": True}}


def test_an_invalid_input_is_published_as_final(tmp_path: Path) -> None:
    rc, stats = run_job(tmp_path, job("create_subnet", vm_services={"dhcp": "kubernetes", "default_route": True}))
    assert rc != 0
    assert list(stats) == ["osac_error"] and stats["osac_error"]["retryable"] is False
    assert "without a default route" in stats["osac_error"]["message"]


STEP = 'openperouter_evpn create_subnet: step "Create it" failed'
RETRY = "; OSAC retries the task. The job log has the details."


@pytest.mark.parametrize("extra,message,retryable", [
    ({"ansible_failed_result": {"status": 409, "reason": "Conflict", "msg": "secret"}},
     f"{STEP} (Kubernetes API: HTTP 409 Conflict){RETRY}", True),
    ({"ansible_failed_result": {"status": 503, "msg": "secret"}}, f"{STEP} (Kubernetes API: HTTP 503){RETRY}", True),
    ({"ansible_failed_result": {"msg": "One or more items failed", "results": [
        {"changed": True, "failed": False}, {"failed": True, "status": 422, "reason": "Invalid", "msg": "secret"}]}},
     f"{STEP} (Kubernetes API: HTTP 422 Invalid){RETRY}", True),
    ({"ansible_failed_result": {"status": "secret", "reason": "secret", "msg": "secret"}}, f"{STEP}{RETRY}", True),
    ({"ansible_failed_result": {"msg": "known"}, "openperouter_evpn_error": {"message": "known", "retryable": False}}, "known", False),
])
def test_a_failure_is_published_without_the_module_output(tmp_path: Path, extra: dict, message: str, retryable: bool) -> None:
    playbook = tmp_path / "fail.yml"
    playbook.write_text(yaml.safe_dump([{"hosts": "localhost", "gather_facts": False, "tasks": [{
        "ansible.builtin.include_tasks": str(ROLE / "tasks/_fail.yaml"),
        "vars": {"osac_job_vars": {"task": "create_subnet"}, "ansible_failed_task": {"name": "Create it"}, **extra},
    }]}]))
    rc, stats = run(tmp_path, playbook)
    assert rc != 0
    assert stats == {"osac_error": {"message": message, "retryable": retryable}}
