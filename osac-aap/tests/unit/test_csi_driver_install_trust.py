"""csi_driver_install keeps the hub controller on the current credential and CA bundle.

The chart mounts the credential Secret and the CA bundle ConfigMap from the
driver namespace, and the driver reads both once at startup. The role copies
both from the platform namespace and restarts the controller when they change.
The scenarios run the role's real tasks, and the real lease role, against an
in-memory cluster (tests/unit/fixtures/csi_driver_install_cluster) that
records every controller rollout and what its new pods load.
"""

import base64
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys

import pytest
import yaml


OSAC_AAP = Path(__file__).resolve().parents[2]
ROLE = OSAC_AAP / "collections/ansible_collections/osac/service/roles/csi_driver_install"
CHART = OSAC_AAP.parent / "osac-csi-driver/charts/csi-driver"
FAKE_COLLECTIONS = OSAC_AAP / "tests/unit/fixtures/csi_driver_install_cluster"
PEM = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"
NEW_PEM = PEM.replace("MIIB", "MIIC")
INSTALL_BLOCK = "Install OSAC CSI driver"
INPUTS = {
    "csi_driver_install_enabled": True,
    "csi_driver_install_chart_version": "0.0.0",
    "csi_driver_install_chart_ref": "/charts/csi-driver",
    "csi_driver_install_fulfillment_endpoint": "fulfillment-internal-api.osac:8001",
    "csi_driver_install_fulfillment_issuer_url": "https://keycloak.example/realms/osac",
    "csi_driver_install_tiers": [{"name": "local", "protocol": "block", "provider": "lvms"}],
}


def b64(text):
    return base64.b64encode(text.encode()).decode()


def absolute_includes(node):
    """Point include_tasks at the role's own files, wherever the playbook lives."""
    if isinstance(node, list):
        return [absolute_includes(item) for item in node]
    if isinstance(node, dict):
        node = {k: absolute_includes(v) for k, v in node.items()}
        for module in ("include_tasks", "ansible.builtin.include_tasks"):
            if isinstance(node.get(module), str) and not node[module].startswith("/"):
                node[module] = str(ROLE / "tasks" / node[module])
        return node
    return node


TASKS = absolute_includes(yaml.safe_load((ROLE / "tasks/main.yaml").read_text()))
SOURCES = absolute_includes(yaml.safe_load((ROLE / "tasks/read_sources.yaml").read_text())
                            if (ROLE / "tasks/read_sources.yaml").exists() else [])


def flat(tasks):
    return [t for task in tasks for t in [task, *flat(task.get("block", []))]]


def task(name):
    return next(t for t in flat(TASKS) + SOURCES if t.get("name") == name)


def top_level_index(name):
    """The top-level position to stop before. A task inside the install block resolves
    to the block itself: a dispatch waiting for the lock pauses before taking it."""
    for index, entry in enumerate(TASKS):
        if entry.get("name") == name or any(t.get("name") == name for t in flat(entry.get("block", []))):
            return index
    raise KeyError(name)


def ansible(tmp_path, tasks, extra, env=None, facts=None):
    playbook = tmp_path / "run.json"
    vars_files = [str(ROLE / "defaults/main.yaml")]
    if facts is not None:
        vars_files.append(str(facts))
    playbook.write_text(json.dumps([{"hosts": "localhost", "gather_facts": False,
                                     "vars_files": vars_files, "tasks": tasks}]))
    inputs = tmp_path / "inputs.json"
    inputs.write_text(json.dumps({"ansible_connection": "local",
                                  "ansible_python_interpreter": sys.executable, **extra}))
    return subprocess.run(
        ["ansible-playbook", "-i", "localhost,", "-e", f"@{inputs}", str(playbook)], cwd=OSAC_AAP,
        env={**os.environ, "ANSIBLE_CONFIG": str(OSAC_AAP / "ansible.cfg"), **(env or {})},
        capture_output=True, text=True, timeout=300, check=False,
    )


class Cluster:
    """The fake cluster plus one fact file per dispatch, so dispatches can be interleaved."""

    def __init__(self, tmp_path):
        self.tmp_path = tmp_path
        self.path = tmp_path / "cluster.json"
        self.path.write_text(json.dumps({"objects": {}, "releases": {}, "rollouts": [], "writes": 0, "version": 0}))
        self.positions = {}
        self.set_sources("client-secret-1", PEM)

    def state(self):
        return json.loads(self.path.read_text())

    def set_sources(self, client_secret, bundle):
        state = self.state()
        for obj in ({"kind": "Secret", "type": "Opaque",
                     "metadata": {"name": "fulfillment-controller-credentials", "namespace": "osac"},
                     "data": {"client-id": b64("osac-controller"), "client-secret": b64(client_secret)}},
                    {"kind": "ConfigMap", "metadata": {"name": "ca-bundle", "namespace": "osac"},
                     "data": {"bundle.pem": bundle}}):
            key = "|".join([obj["kind"], "osac", obj["metadata"]["name"]])
            if (state["objects"].get(key) or {}).get("data") != obj["data"]:
                state["version"] += 1
                obj["metadata"]["resourceVersion"] = str(state["version"])
                state["objects"][key] = obj
        self.path.write_text(json.dumps(state))

    def run(self, dispatch, until=None):
        """Run dispatch from where it last stopped up to the top-level task named until (or the end)."""
        start = self.positions.get(dispatch, 0)
        stop = len(TASKS) if until is None else top_level_index(until)
        facts = self.tmp_path / f"{dispatch}.json"
        save = {"name": "Save this dispatch's facts", "ansible.builtin.copy": {
            "dest": str(facts), "mode": "0600",
            "content": "{{ hostvars[inventory_hostname] | dict2items"
                       " | selectattr('key', 'match', '^_csi_driver_install') | items2dict | to_json }}"}}
        run_dir = self.tmp_path / f"{dispatch}-{start}"
        run_dir.mkdir()
        result = ansible(run_dir, TASKS[start:stop] + [save], INPUTS, env={
            "ANSIBLE_COLLECTIONS_PATH": f"{FAKE_COLLECTIONS}:{OSAC_AAP / 'collections'}:{OSAC_AAP / 'vendor'}",
            "OSAC_CSI_FAKE_CLUSTER": str(self.path),
            "POD_NAMESPACE": "aap", "POD_NAME": f"job-{dispatch}", "POD_UID": f"uid-{dispatch}",
        }, facts=facts if facts.exists() else None)
        assert result.returncode == 0, result.stdout[-6000:] + result.stderr
        self.positions[dispatch] = stop

    def loaded(self):
        """What the controller's current pods loaded."""
        return self.state()["rollouts"][-1]


@pytest.fixture
def cluster(tmp_path):
    installed = Cluster(tmp_path)
    installed.run("install")
    return installed


def test_a_fresh_install_rolls_the_controller_once(cluster):
    assert cluster.state()["rollouts"] == [{"credential": b64("client-secret-1"), "ca": PEM}]


def test_a_steady_dispatch_writes_nothing(cluster):
    before = cluster.state()
    cluster.run("steady")
    after = cluster.state()
    assert after["writes"] == before["writes"]
    assert after["rollouts"] == before["rollouts"]


def test_a_changed_ca_bundle_alone_restarts_the_controller_once(cluster):
    rollouts = len(cluster.state()["rollouts"])
    cluster.set_sources("client-secret-1", NEW_PEM)
    cluster.run("rotate")
    cluster.run("after")
    assert len(cluster.state()["rollouts"]) == rollouts + 1
    assert cluster.loaded() == {"credential": b64("client-secret-1"), "ca": NEW_PEM}


def test_a_changed_credential_alone_restarts_the_controller_once(cluster):
    rollouts = len(cluster.state()["rollouts"])
    cluster.set_sources("client-secret-2", PEM)
    cluster.run("rotate")
    cluster.run("after")
    assert len(cluster.state()["rollouts"]) == rollouts + 1
    assert cluster.loaded() == {"credential": b64("client-secret-2"), "ca": PEM}


@pytest.mark.parametrize("rotated", [("client-secret-2", PEM), ("client-secret-1", NEW_PEM)],
                         ids=["credential", "ca-bundle"])
def test_overlapping_dispatches_leave_the_controller_on_the_rotated_sources(cluster, rotated):
    """Dispatch A reads the sources, they rotate, B reads and copies the new ones,
    A goes on with its older snapshot, B restarts the controller, and a later
    dispatch C runs. The controller must end up on the rotated sources."""
    cluster.run("A", until="Copy the fulfillment credential Secret into the driver namespace")
    cluster.set_sources(*rotated)
    cluster.run("B", until="Convergence pre-check for the csi-driver release (skipped when no servable provider is dispatched)")
    cluster.run("A")
    cluster.run("B")
    cluster.run("C")
    assert cluster.loaded() == {"credential": b64(rotated[0]), "ca": rotated[1]}


def test_two_dispatches_that_both_see_a_rotation_restart_the_controller_once(cluster):
    rollouts = len(cluster.state()["rollouts"])
    cluster.set_sources("client-secret-2", NEW_PEM)
    cluster.run("A", until=INSTALL_BLOCK)
    cluster.run("B")
    cluster.run("A")
    assert len(cluster.state()["rollouts"]) == rollouts + 1
    assert cluster.loaded() == {"credential": b64("client-secret-2"), "ca": NEW_PEM}


def test_the_controller_mounts_the_ca_bundle_the_role_writes(tmp_path):
    copy = task("Copy the fulfillment CA bundle into the driver namespace")
    output = tmp_path / "out.json"
    result = ansible(tmp_path, [
        task("Build the expected fulfillment configuration block"),
        {"name": "Render the copy", "ansible.builtin.set_fact": {"_written": copy["kubernetes.core.k8s"]["definition"]}},
        {"name": "Save", "ansible.builtin.copy": {"dest": str(output), "mode": "0600", "content": (
            "{{ {'values': _csi_driver_install_expected_fulfillment, 'written': _written,"
            " 'namespace': csi_driver_install_namespace} | to_json }}")}},
    ], {**INPUTS, "_csi_driver_install_ca_bundle_info": {"resources": [{"data": {"bundle.pem": PEM}}]}})
    assert result.returncode == 0, result.stdout + result.stderr
    rendered = json.loads(output.read_text())
    written = rendered["written"]
    assert written["kind"] == "ConfigMap"
    assert written["metadata"]["namespace"] == rendered["namespace"]

    helm = shutil.which("helm")
    if helm is None:
        if os.environ.get("CI"):
            pytest.fail("helm is required to render the csi-driver chart")
        pytest.skip("helm is not installed")
    values = tmp_path / "values.yaml"
    values.write_text(yaml.safe_dump({"controller": {"vendorControllers": "lvms=none",
                                                     "fulfillment": rendered["values"]}}))
    manifest = subprocess.run(
        [helm, "template", "csi-driver", str(CHART), "-n", rendered["namespace"], "-f", str(values)],
        check=True, capture_output=True, text=True,
    ).stdout
    controller = next(d for d in yaml.safe_load_all(manifest)
                      if d and d["kind"] == "Deployment" and d["metadata"]["name"] == "csi-driver-controller")
    mounted = [v["configMap"] for v in controller["spec"]["template"]["spec"]["volumes"] if "configMap" in v]
    assert len(mounted) == 1
    assert mounted[0]["name"] == written["metadata"]["name"]
    assert [item["key"] for item in mounted[0]["items"]] == list(written["data"])
    assert written["data"] == {"bundle.pem": PEM}


@pytest.mark.parametrize("data", [None, {}, {"bundle.pem": ""}, {"ca.crt": PEM}])
def test_a_missing_source_bundle_fails_clearly(tmp_path, data):
    result = ansible(tmp_path, [task("Require the fulfillment CA bundle in the platform namespace")], {
        **INPUTS, "_csi_driver_install_ca_bundle_info": {"resources": [{"data": data}] if data is not None else []}})
    assert result.returncode != 0
    assert "osac/ca-bundle" in result.stdout
    assert "bundle.pem" in result.stdout


def test_the_recorded_identities_are_strings(cluster):
    """Annotation values must reach the API as strings: templating can turn an
    all-digit resourceVersion into a number."""
    deployment = cluster.state()["objects"]["Deployment|osac-csi|csi-driver-controller"]
    recorded = deployment["metadata"]["annotations"]
    assert set(recorded) == {"osac.openshift.io/fulfillment-credentials-version",
                             "osac.openshift.io/fulfillment-ca-bundle-digest"}
    assert all(isinstance(value, str) for value in recorded.values()), recorded
