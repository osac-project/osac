"""Guard the wait_for role against kubeconfig leaks in retry events.

Every retry of a kubernetes.core task re-emits the module invocation, so a
task that inlines the hosted cluster's admin kubeconfig can echo the client
key into the AAP job log on each retry (OSAC-9051). Two layers:

* the contract tests pin task-level no_log at the YAML level -- this is the
  regression guard for the fix, matching how retrieve_kubeconfig and
  metallb_ingress already guard the same credential;
* the synthetic-retry test reproduces the AAP event stream against a fake
  cluster that answers queries while reporting nothing ready, using dummy
  credentials, and asserts the recorded runner_retry payloads stay clean
  while the readiness status stays readable.

The vendored kubernetes.core 6.6.0 also redacts dict kubeconfig values at
module level; task-level no_log keeps the role safe regardless of the
deployed collection version and of the kubeconfig form.
"""

import base64
import json
import os
import subprocess
import sys
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import pytest
import yaml

OSAC_AAP = Path(__file__).resolve().parents[2]
WAIT_FOR_TASKS = OSAC_AAP / "collections/ansible_collections/osac/service/roles/wait_for/tasks"

KUBECONFIG_TASK_FILES = (
    "wait_for_nodes.yaml",
    "wait_for_cluster_operators.yaml",
    "wait_for_network_cluster_operator.yaml",
)

RETRY_VARS = {
    "wait_for_nodes.yaml": ("wait_for_nodes_retries", "wait_for_nodes_delay"),
    "wait_for_cluster_operators.yaml": (
        "wait_for_clusteroperators_retries",
        "wait_for_clusteroperators_delay",
    ),
    "wait_for_network_cluster_operator.yaml": ("wait_for_cluster_retries", "wait_for_cluster_delay"),
}

SYNTHETIC_CLIENT_KEY = base64.b64encode(b"synthetic-client-key-do-not-leak").decode()
SYNTHETIC_CLIENT_CERT = base64.b64encode(b"synthetic-client-cert-do-not-leak").decode()
SYNTHETIC_CA = base64.b64encode(b"synthetic-ca-do-not-leak").decode()


def load(task_file: str) -> list[dict]:
    return yaml.safe_load((WAIT_FOR_TASKS / task_file).read_text())


def test_kubeconfig_tasks_are_no_log() -> None:
    for task_file in KUBECONFIG_TASK_FILES:
        for task in load(task_file):
            module = task.get("kubernetes.core.k8s_info")
            if module and "wait_for_kubeconfig" in str(module.get("kubeconfig")):
                assert task.get("no_log") is True, f"{task_file}: {task['name']}"


def test_status_reporting_stays_visible() -> None:
    for task_file, report_name in (
        ("wait_for_nodes.yaml", "Report Nodes status"),
        ("wait_for_cluster_operators.yaml", "Report ClusterOperators status"),
    ):
        report = next(task for task in load(task_file) if task["name"] == report_name)
        assert "no_log" not in report


def synthetic_kubeconfig(port: int) -> dict:
    return {
        "apiVersion": "v1",
        "kind": "Config",
        "clusters": [
            {
                "name": "synthetic",
                "cluster": {
                    "server": f"http://127.0.0.1:{port}",
                    "insecure-skip-tls-verify": True,
                    "certificate-authority-data": SYNTHETIC_CA,
                },
            }
        ],
        "contexts": [
            {"name": "synthetic", "context": {"cluster": "synthetic", "user": "synthetic-admin"}}
        ],
        "current-context": "synthetic",
        "users": [
            {
                "name": "synthetic-admin",
                "user": {
                    "client-certificate-data": SYNTHETIC_CLIENT_CERT,
                    "client-key-data": SYNTHETIC_CLIENT_KEY,
                },
            }
        ],
    }


DISCOVERY_ROUTES = {
    "/version": {"major": "1", "minor": "31", "gitVersion": "v1.31.0"},
    "/api": {"kind": "APIVersions", "versions": ["v1"], "serverAddressByClientCIDRs": []},
    "/api/v1": {
        "kind": "APIResourceList",
        "groupVersion": "v1",
        "resources": [
            {"name": "nodes", "singularName": "node", "namespaced": False, "kind": "Node", "verbs": ["list", "get"]}
        ],
    },
    "/apis": {
        "kind": "APIGroupList",
        "apiVersion": "v1",
        "groups": [
            {
                "name": "config.openshift.io",
                "versions": [{"groupVersion": "config.openshift.io/v1", "version": "v1"}],
                "preferredVersion": {"groupVersion": "config.openshift.io/v1", "version": "v1"},
            }
        ],
    },
    "/apis/config.openshift.io/v1": {
        "kind": "APIResourceList",
        "apiVersion": "v1",
        "groupVersion": "config.openshift.io/v1",
        "resources": [
            {
                "name": "clusteroperators",
                "singularName": "clusteroperator",
                "namespaced": False,
                "kind": "ClusterOperator",
                "verbs": ["list", "get"],
            }
        ],
    },
}

LIST_ROUTES = {
    "wait_for_nodes.yaml": "/api/v1/nodes",
    "wait_for_cluster_operators.yaml": "/apis/config.openshift.io/v1/clusteroperators",
    "wait_for_network_cluster_operator.yaml": "/apis/config.openshift.io/v1/clusteroperators/network",
}

SUCCESS_MESSAGES = {
    "wait_for_nodes.yaml": "1 / 1 Nodes are Ready.",
    "wait_for_cluster_operators.yaml": "All 1 ClusterOperators are available.",
    "wait_for_network_cluster_operator.yaml": None,
}


def ready_node() -> dict:
    return {
        "apiVersion": "v1",
        "kind": "Node",
        "metadata": {"name": "synthetic-node-1"},
        "status": {"conditions": [{"type": "Ready", "status": "True"}]},
    }


def cluster_operator(available: bool) -> dict:
    return {
        "apiVersion": "config.openshift.io/v1",
        "kind": "ClusterOperator",
        "metadata": {"name": "network"},
        "status": {"conditions": [{"type": "Available", "status": "True" if available else "False"}]},
    }


def not_ready_then_ready(task_file: str) -> list[dict]:
    """List responses: not ready on the first attempt, ready from the second on."""
    if task_file == "wait_for_nodes.yaml":
        empty = {"apiVersion": "v1", "kind": "NodeList", "items": []}
        ready = {"apiVersion": "v1", "kind": "NodeList", "items": [ready_node()]}
    elif task_file == "wait_for_cluster_operators.yaml":
        prefix = {"apiVersion": "config.openshift.io/v1", "kind": "ClusterOperatorList"}
        empty = {**prefix, "items": [cluster_operator(False)]}
        ready = {**prefix, "items": [cluster_operator(True)]}
    else:
        empty = cluster_operator(False)
        ready = cluster_operator(True)
    return [empty, ready]


def start_fake_cluster(task_file: str) -> ThreadingHTTPServer:
    list_path = LIST_ROUTES[task_file]
    responses = not_ready_then_ready(task_file)
    served = {"count": 0}

    class Handler(BaseHTTPRequestHandler):
        def do_GET(self) -> None:
            path = self.path.split("?")[0]
            if path == list_path:
                body = responses[min(served["count"], len(responses) - 1)]
                served["count"] += 1
            elif path in DISCOVERY_ROUTES:
                body = DISCOVERY_ROUTES[path]
            else:
                self.send_response(404)
                self.end_headers()
                return
            data = json.dumps(body).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)

        def log_message(self, *args) -> None:
            pass

    server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    return server


# Emulates what AAP records: the full result payload of every runner event,
# including runner_retry -- the vector that leaked the kubeconfig.
EVENT_DUMP_CALLBACK = '''\
import json
import os

from ansible.plugins.callback import CallbackBase


class CallbackModule(CallbackBase):
    CALLBACK_VERSION = 2.0
    CALLBACK_TYPE = "aggregate"
    CALLBACK_NAME = "osac_event_dump"
    CALLBACK_NEEDS_ENABLED = True

    def __init__(self, *args, **kwargs):
        super().__init__(*args, **kwargs)
        self._path = os.environ["OSAC_EVENT_DUMP_PATH"]

    def _dump(self, event, result):
        with open(self._path, "a") as handle:
            handle.write(json.dumps({"event": event, "result": result._result}, default=str) + "\\n")

    def v2_runner_retry(self, result):
        self._dump("runner_retry", result)

    def v2_runner_on_ok(self, result, *args, **kwargs):
        self._dump("runner_on_ok", result)

    def v2_runner_on_failed(self, result, *args, **kwargs):
        self._dump("runner_on_failed", result)

    def v2_runner_on_unreachable(self, result, *args, **kwargs):
        self._dump("runner_on_unreachable", result)
'''


@pytest.mark.parametrize("task_file", KUBECONFIG_TASK_FILES)
def test_retry_events_do_not_leak_the_kubeconfig(tmp_path: Path, task_file: str) -> None:
    retries_var, delay_var = RETRY_VARS[task_file]
    server = start_fake_cluster(task_file)
    port = server.server_address[1]
    callback_dir = tmp_path / "callback_plugins"
    callback_dir.mkdir()
    (callback_dir / "osac_event_dump.py").write_text(EVENT_DUMP_CALLBACK)
    events_path = tmp_path / "events.jsonl"

    playbook_vars = {
        "ansible_python_interpreter": sys.executable,
        "wait_for_kubeconfig": synthetic_kubeconfig(port),
        "wait_for_request_timeout": 5,
        retries_var: 2,
        delay_var: 1,
    }
    if task_file == "wait_for_nodes.yaml":
        playbook_vars["wait_for_nodes_expected_count"] = 1
    playbook = [
        {
            "name": "Synthetic retry against a fake cluster with nothing ready",
            "hosts": "localhost",
            "gather_facts": False,
            "connection": "local",
            "vars": playbook_vars,
            "tasks": [
                {
                    "ansible.builtin.include_role": {
                        "name": "osac.service.wait_for",
                        "tasks_from": task_file,
                    }
                }
            ],
        }
    ]
    playbook_path = tmp_path / "wait_for_no_log.json"
    playbook_path.write_text(json.dumps(playbook))

    environment = os.environ.copy()
    environment.update(
        {
            "ANSIBLE_CONFIG": str(OSAC_AAP / "ansible.cfg"),
            "ANSIBLE_COLLECTIONS_PATH": f"{OSAC_AAP / 'collections'}:{OSAC_AAP / 'vendor'}",
            "ANSIBLE_CALLBACK_PLUGINS": str(callback_dir),
            "ANSIBLE_CALLBACKS_ENABLED": "osac_event_dump",
            "OSAC_EVENT_DUMP_PATH": str(events_path),
            "ANSIBLE_FORCE_COLOR": "false",
            "ANSIBLE_STDOUT_CALLBACK": "default",
        }
    )
    result = subprocess.run(
        ["ansible-playbook", "-i", "localhost,", str(playbook_path)],
        cwd=OSAC_AAP,
        env=environment,
        capture_output=True,
        text=True,
        timeout=180,
        check=False,
    )
    server.shutdown()
    combined = result.stdout + result.stderr

    events = [json.loads(line) for line in events_path.read_text().splitlines()]
    assert any(event["event"] == "runner_retry" for event in events), combined
    assert "RETRYING" in combined, combined

    everything = combined + events_path.read_text()
    for marker in (SYNTHETIC_CLIENT_KEY, SYNTHETIC_CLIENT_CERT, SYNTHETIC_CA):
        assert marker not in everything, combined
        assert base64.b64decode(marker).decode() not in everything, combined

    # The retry loop converges and the readiness status stays readable.
    assert result.returncode == 0, combined
    success_message = SUCCESS_MESSAGES[task_file]
    if success_message:
        assert success_message in result.stdout, combined
