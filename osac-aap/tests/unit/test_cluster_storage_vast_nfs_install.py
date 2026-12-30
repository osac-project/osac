"""Run the cluster storage playbook for a guest and check its VAST NFS install.

The kubernetes.core modules are stubs that record every call in order.
"""

import json
import os
from pathlib import Path
import subprocess

import pytest


OSAC_AAP = Path(__file__).resolve().parents[2]
PLAYBOOK = OSAC_AAP / "playbook_osac_create_tenant_cluster_storage.yml"

STUB = """
import json
import os
from ansible.module_utils.basic import AnsibleModule, _load_params

module = AnsibleModule(argument_spec={k: {"type": "raw"} for k in _load_params()})
p = module.params
state = json.loads(os.environ["OSAC_STUB_STATE"])
name = p.get("release_name") or p.get("name")
with open(os.environ["OSAC_MODULE_CAPTURE"], "a") as capture:
    capture.write(json.dumps({"module": MODULE, "params": p}) + "\\n")


def done(**result):
    module.exit_json(changed=MODULE in ("k8s", "helm"), **result)


if MODULE == "helm_info":
    if name == "osac-csi-node" and state["guest_values"] is not None:
        done(status={"values": state["guest_values"]})
    done()
if MODULE == "helm":
    if name in state["helm_fails"]:
        module.fail_json(msg="helm failed for %s" % name)
    done(status={"status": "deployed"})
if MODULE == "k8s":
    done(result=p.get("definition") or {})

kind = p.get("kind")
if (kind, p.get("namespace"), name) == ("ClusterOrder", "osac", "order-1"):
    done(resources=[{"metadata": {"uid": "uid-1"}}])
if (kind, p.get("namespace"), name) == ("Tenant", "osac", "tenant-a"):
    done(resources=[{"metadata": {"uid": "tenant-uid-1"}}])
ready = {"desiredNumberScheduled": 1, "numberReady": 1, "numberAvailable": 1,
         "updatedNumberScheduled": 1, "observedGeneration": 1}
if kind == "CSIDriver":
    done(resources=[{"metadata": {"name": name}}])
if kind == "DaemonSet":
    done(resources=[{"metadata": {"name": "node", "generation": 1}, "status": ready}])
if kind == "Deployment":
    if name:
        # A controller exists from the start, or once its release is upgraded.
        with open(os.environ["OSAC_MODULE_CAPTURE"]) as capture:
            upgraded = '"module": "helm"' in capture.read()
        found = name in state["hub_deployments"] or upgraded
        available = 0 if name in state["unavailable"] else 1
        # In a stuck rollout the old pod stays available beside a new one that does not start.
        stuck = name in state["stuck_rollouts"]
        done(resources=[{
            "metadata": {"name": name, "generation": 2, "annotations": state["hub_owner"]},
            "spec": {"replicas": 1},
            "status": {"observedGeneration": 2, "replicas": 2 if stuck else 1,
                       "updatedReplicas": 1, "availableReplicas": available},
        }] if found else [])
    done(resources=[{"metadata": {"name": n}} for n in state["hub_deployments"]])
done(resources=[])
"""

NFS_TIER = {"name": "gold", "protocol": "nfs", "provider": "vast", "backend_id": "be-vast"}
OTHER_TIER = {"name": "silver", "protocol": "block", "provider": "netapp", "backend_id": "be-netapp"}
GUEST_VALUES = {"mode": "guestNode", "image": {"tag": "lab"}}
CHARTS = {
    "OSAC_CSI_DRIVER_CHART_REF": "oci://registry.example.com/osac-csi-driver-chart",
    "OSAC_CSI_DRIVER_CHART_VERSION": "1.2.3",
    "OSAC_CSI_BACKENDS_CHART_REF": "oci://registry.example.com/osac-csi-backends-chart",
    "OSAC_CSI_BACKENDS_CHART_VERSION": "1.2.4",
}


OSAC_RELEASE = {
    "meta.helm.sh/release-name": "osac-csi-backends",
    "meta.helm.sh/release-namespace": "osac-csi-backends",
}


def run_playbook(tmp_path, tiers, guest_values=GUEST_VALUES, hub_deployments=(), helm_fails=(),
                 unavailable=(), charts=None, hub_owner=OSAC_RELEASE, stuck_rollouts=()):
    """Run the playbook for a ClusterOrder; return (rc, output, recorded calls)."""
    modules = tmp_path / "ansible_collections/kubernetes/core/plugins/modules"
    modules.mkdir(parents=True)
    for module in ("k8s", "k8s_info", "helm", "helm_info"):
        (modules / f"{module}.py").write_text(f'MODULE = "{module}"\n' + STUB)
    capture = tmp_path / "calls.jsonl"
    capture.touch()
    extra = {"osac_storage_tenant": {"metadata": {
        "name": "tenant-a", "namespace": "osac", "uid": "tenant-uid-1",
    }}, "osac_job_vars": {
        "resource": {
            "kind": "ClusterOrder",
            "metadata": {
                "name": "order-1", "namespace": "osac", "uid": "uid-1",
                "annotations": {"osac.openshift.io/tenant": "tenant-a"},
            },
            "spec": {},
        },
        "admin_kubeconfig": "apiVersion: v1\n",
        "storage_tier_definitions": tiers,
    }, "_cluster_csi_install_vast_nfs_ready_retries": 1, "_cluster_csi_install_vast_nfs_ready_delay": 0}
    env = {k: v for k, v in os.environ.items() if not k.startswith("OSAC_CSI_")}
    env.update(CHARTS if charts is None else charts)
    env.update({
        "ANSIBLE_COLLECTIONS_PATH": f"{tmp_path}:{OSAC_AAP / 'collections'}:{OSAC_AAP / 'vendor'}",
        "OSAC_MODULE_CAPTURE": str(capture),
        "OSAC_STUB_STATE": json.dumps({
            "guest_values": guest_values,
            "hub_deployments": list(hub_deployments),
            "helm_fails": list(helm_fails),
            "unavailable": list(unavailable),
            "hub_owner": hub_owner,
            "stuck_rollouts": list(stuck_rollouts),
        }),
        "POD_NAMESPACE": "osac", "POD_NAME": "job", "POD_UID": "job-uid",
    })
    result = subprocess.run(
        ["ansible-playbook", str(PLAYBOOK), "--extra-vars", json.dumps(extra)],
        cwd=OSAC_AAP, env=env, capture_output=True, text=True, check=False,
    )
    calls = [json.loads(line) for line in capture.read_text().splitlines()]
    return result.returncode, result.stdout + result.stderr, calls


def helm_upgrades(calls):
    return {
        c["params"].get("release_name") or c["params"]["name"]:
            c["params"].get("values") or c["params"].get("release_values")
        for c in calls if c["module"] == "helm"
    }


def storage_classes(calls):
    return sorted(
        c["params"]["definition"]["metadata"]["name"] for c in calls
        if c["module"] == "k8s"
        and (c["params"].get("definition") or {}).get("kind") == "StorageClass"
        and c["params"].get("state") != "absent"
    )


def test_installs_hub_controller_and_guest_plugin_before_the_storage_class(tmp_path):
    rc, output, calls = run_playbook(tmp_path, [NFS_TIER])

    assert rc == 0, output
    upgrades = helm_upgrades(calls)
    assert list(upgrades) == ["osac-csi-backends", "osac-csi-node"]
    nfs_only = {"nfs": {"enabled": True}, "block": {"enabled": False}}
    assert upgrades["osac-csi-backends"]["vast"]["protocols"] == nfs_only
    assert upgrades["osac-csi-node"] == {
        **GUEST_VALUES, "vendors": {"vast": {"enabled": True, "protocols": nfs_only}},
    }
    assert storage_classes(calls) == ["osac-tenant-a-gold"]
    last_helm = max(i for i, c in enumerate(calls) if c["module"] == "helm")
    first_class = min(
        i for i, c in enumerate(calls)
        if c["module"] == "k8s" and (c["params"].get("definition") or {}).get("kind") == "StorageClass"
    )
    assert last_helm < first_class


def test_updates_the_hub_controller_of_the_osac_release(tmp_path):
    rc, output, calls = run_playbook(
        tmp_path, [NFS_TIER], hub_deployments=["vast-csi-controller-nfs"],
    )

    assert rc == 0, output
    assert list(helm_upgrades(calls)) == ["osac-csi-backends", "osac-csi-node"]


@pytest.mark.parametrize("owner", [None, {**OSAC_RELEASE, "meta.helm.sh/release-name": "other"}])
def test_leaves_a_hub_controller_deployed_by_someone_else_alone(tmp_path, owner):
    rc, output, calls = run_playbook(
        tmp_path, [NFS_TIER], hub_deployments=["vast-csi-controller-nfs"], hub_owner=owner,
    )

    assert rc == 0, output
    assert list(helm_upgrades(calls)) == ["osac-csi-node"]


def test_fails_when_the_updated_hub_controller_does_not_finish_rolling_out(tmp_path):
    rc, output, calls = run_playbook(
        tmp_path, [NFS_TIER], hub_deployments=["vast-csi-controller-nfs"],
        stuck_rollouts=["vast-csi-controller-nfs"],
    )

    assert rc != 0
    assert list(helm_upgrades(calls)) == ["osac-csi-backends"]
    assert storage_classes(calls) == []


def test_waits_only_for_the_vast_nfs_controller(tmp_path):
    rc, output, calls = run_playbook(
        tmp_path, [NFS_TIER], hub_deployments=["trident-csi-controller"],
        unavailable=["trident-csi-controller"],
    )

    assert rc == 0, output
    assert storage_classes(calls) == ["osac-tenant-a-gold"]


def test_installs_the_charts_named_by_the_environment(tmp_path):
    rc, output, calls = run_playbook(tmp_path, [NFS_TIER])

    assert rc == 0, output
    charts = {c["params"]["release_name"] if c["params"].get("release_name") else c["params"]["name"]:
              (c["params"]["chart_ref"], c["params"]["chart_version"])
              for c in calls if c["module"] == "helm"}
    assert charts == {
        "osac-csi-backends": (CHARTS["OSAC_CSI_BACKENDS_CHART_REF"], "1.2.4"),
        "osac-csi-node": (CHARTS["OSAC_CSI_DRIVER_CHART_REF"], "1.2.3"),
    }


@pytest.mark.parametrize("missing", ["OSAC_CSI_DRIVER_CHART_VERSION", "OSAC_CSI_BACKENDS_CHART_VERSION"])
def test_fails_without_a_chart_version(tmp_path, missing):
    charts = {k: v for k, v in CHARTS.items() if k != missing}
    rc, output, calls = run_playbook(tmp_path, [NFS_TIER, OTHER_TIER], charts=charts)

    assert rc != 0
    assert missing in output
    assert [c for c in calls if c["module"] == "helm"] == []
    assert storage_classes(calls) == ["osac-tenant-a-silver"]


def test_installs_nothing_without_a_vast_nfs_tier(tmp_path):
    rc, output, calls = run_playbook(tmp_path, [OTHER_TIER])

    assert rc == 0, output
    assert helm_upgrades(calls) == {}
    assert storage_classes(calls) == ["osac-tenant-a-silver"]


def test_installs_nothing_when_the_csi_install_job_did_not_run(tmp_path):
    _, _, calls = run_playbook(tmp_path, [NFS_TIER], guest_values=None)

    assert helm_upgrades(calls) == {}


@pytest.mark.parametrize("release", ["osac-csi-backends", "osac-csi-node"])
def test_failed_install_keeps_the_other_tiers_and_fails_the_job(tmp_path, release):
    rc, output, calls = run_playbook(
        tmp_path, [NFS_TIER, OTHER_TIER], helm_fails=[release],
    )

    assert rc != 0
    assert storage_classes(calls) == ["osac-tenant-a-silver"]
    assert "these tiers have no StorageClass: gold" in " ".join(output.split())
    assert f"helm failed for {release}" in output


def test_failed_install_of_the_only_tier_creates_no_storage_class(tmp_path):
    rc, output, calls = run_playbook(tmp_path, [NFS_TIER], helm_fails=["osac-csi-node"])

    assert rc != 0
    assert storage_classes(calls) == []
    assert "helm failed for osac-csi-node" in output
