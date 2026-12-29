"""The status controller of the openperouter_evpn Kind target."""

from __future__ import annotations

import copy
import importlib.util
import sys
from pathlib import Path
from types import SimpleNamespace

FILES = Path(__file__).resolve().parents[1] / "integration/targets/openperouter_evpn/files"
sys.path.insert(0, str(FILES))
_spec = importlib.util.spec_from_file_location("status_controller", FILES / "status_controller.py")
sc = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(sc)

POLICY = "NodeNetworkConfigurationPolicy/sn"


class FakeCluster:
    """Objects by plural and name; a write replaces the object."""

    def __init__(self) -> None:
        meta = {"name": "sn", "generation": 1}
        network = {"metadata": {"name": "sn", "labels": {"osac.openshift.io/tenant": "t"}}}
        self.objects = {sc.CUDNS[2]: {"sn": network, "other": {"metadata": {"name": "other"}}}, sc.POLICIES[2]: {"sn": {"metadata": dict(meta)}}, sc.ENACTMENTS[2]: {},
                        sc.L2VNIS[2]: {"sn": {"metadata": {"name": "sn"}, "spec": {"vni": 5}}}, sc.NODE_STATES[2]: {}}
        self.writes = 0

    def list_node(self, label_selector: str) -> SimpleNamespace:
        assert label_selector == "kubevirt.io/schedulable=true"
        return SimpleNamespace(items=[SimpleNamespace(metadata=SimpleNamespace(name=n)) for n in ("a", "b")])

    def list_cluster_custom_object(self, _group: str, _version: str, plural: str) -> dict:
        return {"items": copy.deepcopy(list(self.objects[plural].values()))}

    def create_cluster_custom_object(self, group: str, version: str, plural: str, body: dict) -> None:
        self.replace_cluster_custom_object(group, version, plural, body["metadata"]["name"], body)

    def replace_cluster_custom_object(self, _group, _version, plural, name, body) -> None:
        self.objects[plural][name] = body
        self.writes += 1

    replace_cluster_custom_object_status = replace_cluster_custom_object

    def delete_cluster_custom_object(self, _group, _version, plural, name) -> None:
        del self.objects[plural][name]

    def bridges(self) -> dict:
        return {name: [i["name"] for i in s["status"]["currentState"]["interfaces"]]
                for name, s in self.objects[sc.NODE_STATES[2]].items()}

    def generations(self) -> dict:
        return {name: e["status"]["policyGeneration"] for name, e in self.objects[sc.ENACTMENTS[2]].items()}


def reconcile(cluster: FakeCluster, holds: dict | None = None) -> None:
    sc.reconcile(cluster, cluster, holds or {}, "t")


def test_everything_becomes_ready_and_then_stays_unwritten() -> None:
    cluster = FakeCluster()
    reconcile(cluster)
    assert cluster.objects[sc.CUDNS[2]]["sn"]["status"] == {"conditions": sc.CREATED}
    assert "status" not in cluster.objects[sc.CUDNS[2]]["other"]
    assert cluster.objects[sc.POLICIES[2]]["sn"]["status"] == {"conditions": sc.AVAILABLE}
    assert cluster.generations() == {"a.sn": 1, "b.sn": 1}
    writes = cluster.writes
    reconcile(cluster)
    assert cluster.writes == writes


def test_a_held_enactment_keeps_the_previous_generation() -> None:
    cluster = FakeCluster()
    reconcile(cluster)
    cluster.objects[sc.POLICIES[2]]["sn"]["metadata"]["generation"] = 2
    reconcile(cluster, {POLICY: {"enactments": {"b": None}}})
    assert cluster.generations() == {"a.sn": 2, "b.sn": 1}
    reconcile(cluster)
    assert cluster.generations() == {"a.sn": 2, "b.sn": 2}


def test_held_conditions_replace_the_ready_ones() -> None:
    cluster, held = FakeCluster(), [{"type": "Degraded", "status": "True"}]
    reconcile(cluster, {POLICY: {"conditions": held, "enactments": {"a": held}}, "ClusterUserDefinedNetwork/sn": {"conditions": []}})
    assert cluster.objects[sc.POLICIES[2]]["sn"]["status"] == {"conditions": held}
    assert cluster.objects[sc.ENACTMENTS[2]]["a.sn"]["status"]["conditions"] == held
    assert cluster.objects[sc.ENACTMENTS[2]]["b.sn"]["status"]["conditions"] == sc.AVAILABLE


def test_nodes_have_the_bridge_of_every_l2vni_unless_held() -> None:
    cluster = FakeCluster()
    reconcile(cluster, {"L2VNI/sn": {"no_bridge": ["b"]}})
    assert cluster.bridges() == {"a": ["br-hs-5"], "b": []}
    reconcile(cluster)
    assert cluster.bridges() == {"a": ["br-hs-5"], "b": ["br-hs-5"]}


def test_the_holds_are_reported_as_used_after_a_pass(tmp_path: Path) -> None:
    cluster, holds = FakeCluster(), tmp_path / "holds.json"
    holds.write_text('{"L2VNI/sn": {"no_bridge": ["b"]}}')
    sc.run_pass(cluster, cluster, holds, "t")
    assert cluster.bridges() == {"a": ["br-hs-5"], "b": []}
    assert (tmp_path / "holds.json.used").read_text() == holds.read_text()


def test_the_enactments_go_with_their_policy() -> None:
    cluster = FakeCluster()
    reconcile(cluster)
    cluster.objects[sc.POLICIES[2]].clear()
    reconcile(cluster)
    assert cluster.generations() == {}
