"""csi_driver_install puts the fulfillment CA bundle where the hub controller mounts it.

The chart mounts the CA bundle ConfigMap from the driver namespace as a
required volume, and nothing else puts it there, so the role copies it from
the platform namespace on every dispatch.
"""

import hashlib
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
PEM = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"


def flat_tasks():
    tasks = yaml.safe_load((ROLE / "tasks/main.yaml").read_text())
    return [t for task in tasks for t in [task, *task.get("block", [])]]


def task(name):
    return next(t for t in flat_tasks() if t.get("name") == name)


def run(tmp_path, tasks, extra_vars=None):
    """Run tasks with the role's defaults; the test's inputs outrank them as extra vars."""
    playbook = tmp_path / "run.json"
    playbook.write_text(json.dumps([{
        "hosts": "localhost", "gather_facts": False,
        "vars_files": [str(ROLE / "defaults/main.yaml")],
        "tasks": tasks,
    }]))
    inputs = tmp_path / "inputs.json"
    inputs.write_text(json.dumps({
        "ansible_connection": "local", "ansible_python_interpreter": sys.executable,
        "csi_driver_install_enabled": True,
        "csi_driver_install_fulfillment_endpoint": "fulfillment-internal-api.osac:8001",
        "csi_driver_install_fulfillment_issuer_url": "https://keycloak.example/realms/osac",
        "_csi_driver_install_dispatched_servable": ["lvms"],
        **(extra_vars or {}),
    }))
    return subprocess.run(
        ["ansible-playbook", "-i", "localhost,", "-e", f"@{inputs}", str(playbook)], cwd=OSAC_AAP,
        env={**os.environ, "ANSIBLE_CONFIG": str(OSAC_AAP / "ansible.cfg"),
             "ANSIBLE_LIBRARY": str(tmp_path / "library")},
        capture_output=True, text=True, timeout=120, check=False,
    )


def source(data):
    return {"_csi_driver_install_ca_bundle_info": {"resources": [{"data": data}] if data is not None else []}}


def test_the_controller_mounts_the_config_map_the_role_writes(tmp_path):
    copy = task("Copy the fulfillment CA bundle into the driver namespace")
    output = tmp_path / "out.json"
    result = run(tmp_path, [
        task("Build the expected fulfillment configuration block"),
        {"name": "Render the copy", "ansible.builtin.set_fact": {"_written": copy["kubernetes.core.k8s"]["definition"]}},
        {"name": "Save", "ansible.builtin.copy": {"dest": str(output), "mode": "0600", "content": (
            "{{ {'values': _csi_driver_install_expected_fulfillment, 'written': _written,"
            " 'namespace': csi_driver_install_namespace} | to_json }}")}},
    ], source({"bundle.pem": PEM}))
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


def test_the_copy_runs_on_every_dispatch_before_the_converged_check():
    names = [t.get("name") for t in flat_tasks()]
    copy = names.index("Copy the fulfillment CA bundle into the driver namespace")
    precheck = next(i for i, name in enumerate(names) if (name or "").startswith("Convergence pre-check"))
    assert copy < precheck
    credential_copy = task("Copy the fulfillment credential Secret into the driver namespace")
    assert task("Copy the fulfillment CA bundle into the driver namespace")["when"] == credential_copy["when"]


@pytest.mark.parametrize("data", [None, {}, {"bundle.pem": ""}, {"ca.crt": PEM}])
def test_a_missing_source_bundle_fails_clearly(tmp_path, data):
    result = run(tmp_path, [task("Require the fulfillment CA bundle in the platform namespace")], source(data))
    assert result.returncode != 0
    assert "osac/ca-bundle" in result.stdout
    assert "bundle.pem" in result.stdout


CREDENTIALS = "osac.openshift.io/fulfillment-credentials-version"
CA_DIGEST = "osac.openshift.io/fulfillment-ca-bundle-digest"
NEW_PEM = PEM.replace("MIIB", "MIIC")


def sha256(text):
    return "sha256:" + hashlib.sha256(text.encode()).hexdigest()


def restart(tmp_path, recorded, credential_version="42", bundle=PEM):
    """The annotations the converged restart task patches, or None when it does not patch."""
    restart_task = next(t for t in flat_tasks() if (t.get("name") or "").startswith("Restart the controller when"))
    patched = tmp_path / "patched.json"
    # The task as written, with kubernetes.core.k8s swapped for a module that
    # records the arguments it receives: they are templated exactly as for the
    # real module, so their types are what the Kubernetes API would get.
    library = tmp_path / "library"
    library.mkdir()
    (library / "record_args.py").write_text(
        "#!/usr/bin/python\n# WANT_JSON\nimport json, sys\n"
        f"args = json.load(open(sys.argv[1]))\njson.dump(args, open({str(patched)!r}, 'w'))\n"
        "print(json.dumps({'changed': True}))\n")
    recorder = {key: value for key, value in restart_task.items() if key != "kubernetes.core.k8s"}
    recorder["record_args"] = restart_task["kubernetes.core.k8s"]
    result = run(tmp_path, [recorder], {
        **source({"bundle.pem": bundle}),
        "_csi_driver_install_converged": True,
        "_csi_driver_install_fulfillment_secret_info": {"resources": [{"metadata": {"resourceVersion": credential_version}}]},
        "_csi_driver_install_controller_for_rotation": {"resources": [
            {"spec": {"template": {"metadata": {"annotations": recorded}}}}]},
    })
    assert result.returncode == 0, result.stdout + result.stderr
    if not patched.exists():
        return None
    annotations = json.loads(patched.read_text())["definition"]["spec"]["template"]["metadata"]["annotations"]
    # Annotation values must reach the API as strings; compare without coercing.
    assert all(isinstance(value, str) for value in annotations.values()), annotations
    return annotations


def test_a_changed_ca_bundle_alone_restarts_the_controller_once(tmp_path):
    annotations = restart(tmp_path, {CREDENTIALS: "42", CA_DIGEST: sha256(PEM)}, bundle=NEW_PEM)
    assert annotations == {CREDENTIALS: "42", CA_DIGEST: sha256(NEW_PEM)}


def test_nothing_changed_does_not_restart(tmp_path):
    assert restart(tmp_path, {CREDENTIALS: "42", CA_DIGEST: sha256(PEM)}) is None


def test_a_changed_credential_alone_still_restarts(tmp_path):
    annotations = restart(tmp_path, {CREDENTIALS: "41", CA_DIGEST: sha256(PEM)})
    assert annotations == {CREDENTIALS: "42", CA_DIGEST: sha256(PEM)}


def test_a_fresh_install_records_both_in_one_restart(tmp_path):
    annotations = restart(tmp_path, {})
    assert annotations == {CREDENTIALS: "42", CA_DIGEST: sha256(PEM)}


def test_a_present_source_bundle_passes(tmp_path):
    result = run(tmp_path, [task("Require the fulfillment CA bundle in the platform namespace")],
                 source({"bundle.pem": PEM}))
    assert result.returncode == 0, result.stdout + result.stderr
