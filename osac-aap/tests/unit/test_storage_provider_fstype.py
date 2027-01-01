"""Emit actual Ansible StorageClasses across discovered providers and dispatch routes."""

import copy
import importlib.util
import json
import ssl
import subprocess
import threading

import pytest
import yaml

from .storage_provider_cases import (
    BLOCK_CREATORS, CASES, CONTRACTS, CREATORS, LOCAL, assert_success,
    created_classes, discover_cases, run_provider,
)
from .storage_runner import OSAC_AAP, run_tasks

FSTYPE = "csi.storage.k8s.io/fstype"
OPAQUE = " Opaque:FS/9 "
NETAPP_CREATORS = [case for case in BLOCK_CREATORS if case.role == "netapp_storage"]


@pytest.mark.parametrize("case", CASES, ids=lambda case: case.id)
def test_every_discovered_dispatch_emits_declared_protocols(tmp_path, case):
    result, calls = run_provider(tmp_path, case)
    assert_success(result)
    classes = created_classes(calls)
    assert len(classes) == len(case.protocols)
    contract = CONTRACTS[case.role]
    tier_parameter = contract.get("tier_parameter")
    tier_label = contract.get("tier_label", "osac.openshift.io/storage-tier")
    for protocol in case.protocols:
        emitted = next(
            entry for entry in classes
            if (entry["parameters"][tier_parameter] if tier_parameter
                else entry["metadata"]["labels"][tier_label]) == protocol
        )
        assert emitted["provisioner"] == contract.get(f"{protocol}_provisioner", contract["provisioner"])
        if protocol == "block" and "driver_chart" not in contract:
            assert emitted["parameters"][FSTYPE] == "ext4"
            if case.mode == "shared":
                assert emitted["parameters"]["storagePools"] == "fixture:.*"
            elif case.mode == "dedicated":
                assert emitted["parameters"]["selector"].endswith(";tier=block")
                assert "storagePools" not in emitted["parameters"]
        else:
            assert not any(key == FSTYPE or key.lower() == "fstype" for key in emitted["parameters"])
            if protocol == "nfs":
                assert contract["nfs_parameters"].items() <= emitted["parameters"].items()
            if case.role == "vast_storage":
                assert emitted["volumeBindingMode"] == "Immediate"


def test_unknown_provider_fails_coverage(tmp_path):
    metadata = tmp_path / "uncovered_storage/meta"
    metadata.mkdir(parents=True)
    (metadata / "osac.yaml").write_text(yaml.safe_dump({"template_type": "storage_provider"}))
    with pytest.raises(AssertionError, match="Uncovered storage provider: uncovered_storage"):
        discover_cases(tmp_path)


def test_nfs_only_discovery_does_not_require_block(tmp_path):
    metadata = tmp_path / "nfs_only_storage/meta"
    metadata.mkdir(parents=True)
    (metadata / "osac.yaml").write_text(yaml.safe_dump({
        "template_type": "storage_provider",
    }))
    cases = discover_cases(tmp_path, {"nfs_only_storage": {
        "modes": ["default"], "protocols": ["nfs"], "provisioner": "fixture.nfs", "nfs_parameters": {},
    }}, dispatch_name="""
    {% set _csi_managed = [] -%}
    {% set _clean = _current_provider | replace('-', '_') -%}
    osac.templates.{{ _clean if _clean.endswith('_storage') else _clean ~ '_storage' }}
    """)
    assert cases
    assert all(case.protocols == ("nfs",) for case in cases)
    assert not [case for case in cases if "block" in case.protocols]


def test_missing_protocol_fixture_fails_coverage():
    contracts = copy.deepcopy(CONTRACTS)
    contracts["lvms_storage"].pop("protocols")
    with pytest.raises(AssertionError, match="Missing protocol fixture: lvms_storage"):
        discover_cases(contracts=contracts)


@pytest.fixture(scope="module", params=BLOCK_CREATORS, ids=lambda case: case.id)
def snapshot(request, tmp_path_factory):
    case = request.param
    directory = tmp_path_factory.mktemp(case.id)
    result, calls = run_provider(directory, case, protocols=("block",), names=("existing",))
    assert_success(result)
    classes = created_classes(calls)
    assert len(classes) == 1
    assert classes[0]["parameters"][FSTYPE] == "ext4"
    return case, json.loads((directory / "objects.json").read_text()), classes[0]


def test_partial_creates_only_new_filesystem_selection(tmp_path, snapshot):
    case, objects, existing = snapshot
    result, calls = run_provider(tmp_path, case, protocols=("block", "block"), names=("existing", "new"),
                                 existing=objects, environment={"OSAC_STORAGE_BLOCK_FSTYPE": "xfs"})
    assert_success(result)
    classes = created_classes(calls)
    new = [entry for entry in classes if entry["metadata"]["name"] != existing["metadata"]["name"]]
    assert len(new) == 1
    assert new[0]["parameters"][FSTYPE] == "xfs"
    assert classes == new
    assert not [call for call in calls if call.get("state") == "absent"]


@pytest.mark.parametrize("labels", ["absent", "null", "wrong", "correct"])
def test_existing_class_label_drift_is_read_only(tmp_path, snapshot, labels):
    case, original_objects, original = snapshot
    objects = copy.deepcopy(original_objects)
    existing = next(entry for entry in objects if entry["kind"] == "StorageClass")
    expected_labels = {
        "app.kubernetes.io/managed-by": "osac-aap",
        "osac.openshift.io/tenant": "fstype-test",
        "osac.openshift.io/storage-tier": "existing",
    }
    assert expected_labels.items() <= existing["metadata"]["labels"].items()
    if labels == "absent":
        existing["metadata"].pop("labels")
    elif labels == "null":
        existing["metadata"]["labels"] = None
    elif labels == "wrong":
        existing["metadata"]["labels"] = {key: "other" for key in expected_labels}
        existing["metadata"]["labels"]["osac.openshift.io/tenant"] = None
    existing["metadata"].update({"uid": "fixture-uid", "resourceVersion": "7",
                                 "annotations": {"fixture/private": "do-not-log-object-fields"}})
    existing["parameters"].pop(FSTYPE)
    unrelated = copy.deepcopy(existing)
    unrelated["metadata"]["name"] = "unrequested-class"
    objects.append(unrelated)
    result, calls = run_provider(
        tmp_path, case, protocols=("block", "block"), names=("existing", "new"), existing=objects,
        environment={"OSAC_STORAGE_BLOCK_FSTYPE": "xfs"},
        overrides={"storage_provider_target_kubeconfig": "/fixture/label-target",
                   "storage_provider_target_kubeconfig_insecure": True},
    )
    assert_success(result)
    (created,) = created_classes(calls)
    assert created["metadata"]["name"] != original["metadata"]["name"]
    assert created["parameters"][FSTYPE] == "xfs"
    class_calls = [call for call in calls if (call.get("definition") or {}).get("kind") == "StorageClass"
                   or call["kind"] == "StorageClass"]
    assert [call for call in class_calls if call["module"] != "k8s_info"] == [
        call for call in class_calls if call.get("definition") == created
    ]
    reads = [call for call in class_calls if call["module"] == "k8s_info"]
    named_reads = [call for call in reads if call.get("name")]
    assert {call["name"] for call in named_reads} == {existing["metadata"]["name"], created["metadata"]["name"]}
    assert all(not call["label_selectors"] for call in named_reads)
    assert all(
        call["label_selectors"] == ["osac.openshift.io/tenant=fstype-test",
                                    "osac.openshift.io/storage-tier"]
        for call in reads if call["label_selectors"]
    )
    assert all(call["kubeconfig"] == "/fixture/label-target" and call["validate_certs"] is False
               for call in class_calls)
    retained = json.loads((tmp_path / "objects.json").read_text())
    assert [entry for entry in retained if entry.get("kind") == "StorageClass"
            and entry["metadata"]["name"] == existing["metadata"]["name"]] == [existing]
    assert unrelated in retained
    warnings = [line for line in result.stdout.splitlines() if "WARNING: StorageClass" in line]
    assert len(warnings) == (0 if labels == "correct" else 1)
    if warnings:
        assert existing["metadata"]["name"] in warnings[0]
        assert all(f"{key}={value}" in warnings[0] for key, value in expected_labels.items())
        assert "left unchanged" in warnings[0] and "restored manually" in warnings[0]
        assert created["metadata"]["name"] not in warnings[0]
    assert "do-not-log-object-fields" not in result.stdout


@pytest.mark.parametrize("entries, results", [
    ([], []),
    ([], [{"item": "unrequested", "resources": [{"metadata": {"labels": None}}]}]),
    ([{"name": "expected", "tier": "gold"}], []),
    ([{"name": "expected", "tier": "gold"}], [{"item": "expected"}]),
    ([{"name": "expected", "tier": "gold"}], [{"item": "expected", "resources": []}]),
])
def test_label_warning_ignores_empty_entries_and_missing_objects(tmp_path, entries, results):
    result, calls = run_tasks(tmp_path, [{
        "name": "Check label warnings with no matching class",
        "ansible.builtin.include_role": {
            "name": "osac.service.storage_provider", "tasks_from": "warn_existing_storage_class_labels",
        },
    }], {"_storage_provider_sc_entries": entries, "_storage_provider_sc_results": results})
    assert_success(result)
    assert not calls
    assert "WARNING: StorageClass" not in result.stdout


def test_all_existing_unlabeled_vast_skips_invalid_fstype(tmp_path):
    case = next(case for case in BLOCK_CREATORS if case.role == "vast_storage")
    seed = tmp_path / "seed"
    result, _ = run_provider(seed, case, protocols=("block",), names=("existing",))
    assert_success(result)
    objects = json.loads((seed / "objects.json").read_text())
    existing = next(entry for entry in objects if entry["kind"] == "StorageClass")
    existing["metadata"].pop("labels")
    existing["parameters"].pop(FSTYPE)
    target = tmp_path / "ensure"
    result, calls = run_provider(
        target, case, protocols=("block",), names=("existing",), existing=objects,
        overrides={"storage_provider_block_fstype": []}, expected=[existing["metadata"]["name"]],
    )
    assert_success(result)
    # The tier-served lookup adds one label-selector read to the name-based
    # existence check before the short-circuit.
    assert len(calls) == 2 and all(call["module"] == "k8s_info" for call in calls)
    assert [call["name"] for call in calls if call.get("name")] == [existing["metadata"]["name"]]
    assert "WARNING: StorageClass" in result.stdout
    assert json.loads((target / "objects.json").read_text()) == objects


def test_named_storage_class_lookup_failure_is_not_missing(tmp_path, snapshot):
    case, objects, existing = snapshot
    result, calls = run_provider(
        tmp_path, case, protocols=("block",), names=("existing",), existing=objects,
        environment={"OSAC_STORAGE_FAIL_READS": json.dumps([existing["metadata"]["name"]])},
    )
    assert result.returncode != 0
    assert "StorageClass read denied by fixture" in result.stdout
    assert all(call["module"] == "k8s_info" for call in calls)
    assert not created_classes(calls)


@pytest.mark.parametrize("new_protocol", ["block", "nfs"])
def test_vast_existing_nfs_is_unchanged_with_missing_sibling(tmp_path, new_protocol):
    case = next(case for case in BLOCK_CREATORS if case.role == "vast_storage")
    result, calls = run_provider(tmp_path / "seed", case, protocols=("nfs",), names=("existing",))
    assert_success(result)
    (existing,) = created_classes(calls)
    assert FSTYPE not in existing["parameters"]
    existing["metadata"].pop("labels")
    target = tmp_path / "ensure"
    result, calls = run_provider(
        target, case, protocols=("nfs", new_protocol), names=("existing", "new"), existing=[existing],
        overrides={"storage_provider_block_fstype": "xfs" if new_protocol == "block" else []},
    )
    assert_success(result)
    (created,) = created_classes(calls)
    assert created["metadata"]["name"] == f"vast-{new_protocol}-fstype-test-new"
    assert created["parameters"].get(FSTYPE) == ("xfs" if new_protocol == "block" else None)
    class_calls = [call for call in calls if call["kind"] == "StorageClass"
                   or (call.get("definition") or {}).get("kind") == "StorageClass"]
    named_class_calls = [call for call in class_calls if call.get("name")]
    assert [call["name"] for call in named_class_calls[:2]] == [existing["metadata"]["name"], created["metadata"]["name"]]
    assert all(call["module"] == "k8s_info" or call.get("definition") == created for call in class_calls)
    assert not [call for call in calls if call.get("state") == "absent"]
    assert "WARNING: StorageClass " + existing["metadata"]["name"] in result.stdout
    retained = json.loads((target / "objects.json").read_text())
    assert [entry for entry in retained if entry.get("kind") == "StorageClass"
            and entry["metadata"]["name"] == existing["metadata"]["name"]] == [existing]
    reads = [call["name"] for call in class_calls if call["module"] == "k8s_info" and call.get("name")]
    assert reads == [existing["metadata"]["name"], created["metadata"]["name"]] + (
        [created["metadata"]["name"]] if new_protocol == "block" else []
    )


def test_vast_detects_existing_block_deleted_during_creation(tmp_path):
    case = next(case for case in BLOCK_CREATORS if case.role == "vast_storage")
    result, calls = run_provider(tmp_path / "seed", case, protocols=("block",), names=("gold",))
    assert_success(result)
    gold = created_classes(calls)[0]
    gold["parameters"].pop(FSTYPE)
    gold_name = gold["metadata"]["name"]
    silver_name = gold_name.removesuffix("gold") + "silver"
    result, calls = run_provider(
        tmp_path / "disappear", case, protocols=("block", "block"), names=("gold", "silver"), existing=[gold],
        environment={"OSAC_STORAGE_DELETE_ON_CREATE": json.dumps({silver_name: gold_name})},
    )
    assert [entry["metadata"]["name"] for entry in created_classes(calls)] == [silver_name]
    write = next(call for call in calls if (call.get("definition") or {}).get("kind") == "StorageClass")
    names = [entry["metadata"]["name"] for entry in write["objects"] if entry.get("kind") == "StorageClass"]
    assert gold_name not in names
    assert silver_name in names
    assert result.returncode != 0
    assert "VAST block StorageClasses missing at completion" in result.stdout
    assert gold_name in result.stdout
    assert [call["name"] for call in calls if call["module"] == "k8s_info"
            and call["kind"] == "StorageClass" and call.get("name")] == [
        gold_name, silver_name, gold_name, silver_name,
    ]
    assert not [call for call in calls if call.get("state") == "absent"]


def test_each_new_consumer_rejects_invalid_before_writes(tmp_path, snapshot):
    case, _, _ = snapshot
    result, calls = run_provider(tmp_path, case, protocols=("block",),
                                 overrides={"storage_provider_block_fstype": {"bad": "type"}})
    assert result.returncode != 0
    assert "must be a nonempty string" in result.stdout
    assert all(call["module"] == "k8s_info" for call in calls)


@pytest.mark.parametrize("original", [None, "ext4"])
def test_existing_filesystem_and_absence_survive_unused_bad_override(tmp_path, snapshot, original):
    case, original_objects, existing = snapshot
    objects = copy.deepcopy(original_objects)
    for entry in objects:
        if entry.get("kind") == "StorageClass":
            entry["parameters"].pop(FSTYPE, None)
            if original is not None:
                entry["parameters"][FSTYPE] = original
    expected = [existing["metadata"]["name"]]
    result, calls = run_provider(tmp_path, case, protocols=("block",), names=("existing",), existing=objects,
                                 overrides={"storage_provider_block_fstype": {"bad": "unused"}}, expected=expected)
    assert_success(result)
    assert not [call for call in calls if call.get("state") == "absent"]
    assert not created_classes(calls)
    assert [entry for entry in json.loads((tmp_path / "objects.json").read_text())
            if entry["kind"] == "StorageClass"] == [entry for entry in objects if entry["kind"] == "StorageClass"]
    if case.role == "vast_storage":
        # The tier-served lookup adds one label-selector read to the
        # name-based existence check before the short-circuit.
        assert len(calls) == 2
        assert all(call["module"] == "k8s_info" for call in calls)


@pytest.mark.parametrize("value", ["", [], ["xfs"], {"not": "a string"}, 123, True, 1.5, None])
def test_invalid_consumed_override_fails_before_writes(tmp_path, value):
    case = next(case for case in BLOCK_CREATORS if case.role == "lvms_storage")
    result, calls = run_provider(tmp_path, case, overrides={"storage_provider_block_fstype": value})
    assert result.returncode != 0
    assert "must be a nonempty string" in result.stdout
    assert all(call["module"] == "k8s_info" for call in calls)


@pytest.mark.parametrize("value", [OPAQUE, "   ", "123", "False", "None", "[]", "{}"])
def test_opaque_string_override_precedes_environment(tmp_path, value):
    case = next(case for case in BLOCK_CREATORS if case.role == "lvms_storage")
    result, calls = run_provider(tmp_path, case, overrides={"storage_provider_block_fstype": value},
                                 environment={"OSAC_STORAGE_BLOCK_FSTYPE": "environment-value"})
    assert_success(result)
    assert type(created_classes(calls)[0]["parameters"][FSTYPE]) is str
    assert created_classes(calls)[0]["parameters"][FSTYPE] == value


@pytest.mark.parametrize("case", [case for case in BLOCK_CREATORS if "nfs" in case.protocols],
                         ids=lambda case: case.id)
def test_nfs_and_existing_block_ignore_invalid_setting(tmp_path, case):
    result, calls = run_provider(tmp_path / "seed", case, protocols=("block",), names=("existing",))
    assert_success(result)
    existing = created_classes(calls)[0]
    result, calls = run_provider(tmp_path / "nfs", case, protocols=("block", "nfs"), names=("existing", "new"),
                                 existing=[existing], overrides={"storage_provider_block_fstype": ["xfs"]})
    assert_success(result)
    classes = created_classes(calls)
    assert len(classes) == 1
    assert FSTYPE not in classes[0]["parameters"]
    if case.role == "vast_storage":
        assert classes[0]["parameters"]["root_export"].endswith("/new")
        assert classes[0]["parameters"]["view_policy"] == "osac-fstype-test-nfs"
        assert classes[0]["volumeBindingMode"] == "Immediate"
        assert [call["name"] for call in calls if call["module"] == "k8s_info"
                and call["kind"] == "StorageClass" and call.get("name")] == [
            existing["metadata"]["name"], classes[0]["metadata"]["name"],
        ]


@pytest.mark.parametrize("case", [case for case in CREATORS if "nfs" in case.protocols], ids=lambda case: case.id)
def test_nfs_only_ignores_invalid_setting(tmp_path, case):
    result, calls = run_provider(tmp_path, case, protocols=("nfs",),
                                 overrides={"storage_provider_block_fstype": ["xfs"]})
    assert_success(result)
    assert len(created_classes(calls)) == 1
    assert FSTYPE not in created_classes(calls)[0]["parameters"]


def test_empty_environment_fails_at_consumer(tmp_path):
    result, calls = run_provider(tmp_path, BLOCK_CREATORS[0], protocols=("block",),
                                 environment={"OSAC_STORAGE_BLOCK_FSTYPE": ""})
    assert result.returncode != 0
    assert "must be a nonempty string" in result.stdout
    assert not created_classes(calls)


@pytest.fixture(scope="module")
def file_policy_driver():
    chart = OSAC_AAP.parent / CONTRACTS["osac_csi_storage"]["driver_chart"]
    result = subprocess.run(
        ["helm", "template", "fixture", str(chart), "--show-only", "templates/csidriver.yaml"],
        capture_output=True, text=True, timeout=30, check=False,
    )
    assert_success(result)
    driver = yaml.safe_load(result.stdout)
    assert driver["kind"] == "CSIDriver"
    assert driver["spec"]["fsGroupPolicy"] == "File"
    return driver


def file_policy_class(case, protocol):
    if case == LOCAL:
        parameters = {"osac.tier": protocol, "tenant": "fstype-test"}
        labels = {"app.kubernetes.io/managed-by": "osac-aap",
                  "osac.openshift.io/tenant": "fstype-test", "osac.openshift.io/storage-tier": protocol}
    else:
        parameters = {"osac.tier": protocol}
        labels = {"osac.openshift.io/managed-by": "osac-csi-driver"}
    definition = {
        "apiVersion": "storage.k8s.io/v1", "kind": "StorageClass",
        "metadata": {"name": f"osac-fstype-test-{protocol}", "labels": labels},
        "provisioner": CONTRACTS["osac_csi_storage"]["provisioner"], "parameters": parameters,
        "reclaimPolicy": "Delete", "volumeBindingMode": "WaitForFirstConsumer" if case == LOCAL else "Immediate",
    }
    if case != LOCAL:
        definition["allowVolumeExpansion"] = False
    return definition


def served_csi_class(tier_name):
    return {
        "apiVersion": "storage.k8s.io/v1", "kind": "StorageClass",
        "metadata": {"name": f"osac-fstype-test-{tier_name}", "labels": {
            "app.kubernetes.io/managed-by": "osac-aap",
            "osac.openshift.io/tenant": "fstype-test",
            "osac.openshift.io/storage-tier": tier_name}},
        "provisioner": "csi.osac.openshift.io",
        "parameters": {"osac.tier": tier_name, "tenant": "fstype-test"},
        "reclaimPolicy": "Delete", "volumeBindingMode": "WaitForFirstConsumer",
    }


@pytest.mark.parametrize("case", [case for case in CREATORS if case.role in ("vast_storage", "pure_storage")],
                         ids=lambda case: case.id)
def test_served_tiers_skip_provider_class_creation(tmp_path, case):
    served = [served_csi_class(protocol) for protocol in case.protocols]
    expected = [f"osac-fstype-test-{protocol}" for protocol in case.protocols]
    result, calls = run_provider(tmp_path, case, existing=served, expected=expected)
    assert_success(result)
    assert not created_classes(calls)
    assert not [call for call in calls if call.get("state") == "absent"]
    if case.role == "vast_storage":
        # The provisioning block runs for served tiers (the short-circuit
        # checks vast-* names only), reconciling views, policies, and QoS.
        # Only the StorageClass creation skips served tiers. The VMS fixture
        # does not record calls, so assert on the block's CSI Secret
        # reconciliation instead — it only runs when the block is entered.
        assert [call for call in calls
                if call["module"] == "k8s"
                and call.get("state") == "present"
                and (call.get("definition") or {}).get("kind") == "Secret"], \
            "expected the provisioning block's CSI Secret reconciliation for served tiers"


def test_served_pure_tiers_do_not_require_the_pure_driver(tmp_path):
    case = next(case for case in CREATORS if case.role == "pure_storage")
    served = [served_csi_class(protocol) for protocol in case.protocols]
    expected = [f"osac-fstype-test-{protocol}" for protocol in case.protocols]
    result, calls = run_provider(tmp_path, case, existing=served, expected=expected,
                                 include_csi_driver=False)
    assert_success(result)
    assert not created_classes(calls)


@pytest.mark.parametrize("case", [case for case in CASES if "driver_chart" in CONTRACTS[case.role]] + [LOCAL],
                         ids=lambda case: case.id)
def test_file_policy_routes_preserve_baseline_reapplication(tmp_path, case, file_policy_driver):
    expected = [file_policy_class(case, protocol) for protocol in case.protocols]
    assert all(entry["provisioner"] == file_policy_driver["metadata"]["name"] for entry in expected)
    variables = {"storage_provider_block_fstype": {"unused": "invalid type"}}
    result, calls = run_provider(tmp_path / "create", case, overrides=variables)
    assert_success(result)
    assert created_classes(calls) == expected
    objects = [entry for entry in json.loads((tmp_path / "create/objects.json").read_text())
               if entry["kind"] == "StorageClass"]
    managed_by_label = "app.kubernetes.io/managed-by" if case == LOCAL else "osac.openshift.io/managed-by"
    for entry in objects:
        entry["metadata"]["labels"][managed_by_label] = "stale"
    result, calls = run_provider(tmp_path / "reapply", case, existing=objects, overrides=variables)
    assert_success(result)
    assert not [call for call in calls if call.get("state") == "absent"]
    if case == LOCAL:
        assert created_classes(calls) == expected
    else:
        assert created_classes(calls) == []


@pytest.mark.parametrize("field", ["osac.tier", FSTYPE])
def test_local_baseline_rejects_immutable_parameter_drift(tmp_path, field, file_policy_driver):
    existing = file_policy_class(LOCAL, "block")
    assert existing["provisioner"] == file_policy_driver["metadata"]["name"]
    existing["parameters"][field] = "incompatible"
    result, calls = run_provider(tmp_path, LOCAL, existing=[existing])
    assert result.returncode != 0
    assert "incompatible" in result.stdout
    assert not created_classes(calls)


@pytest.mark.parametrize("case", NETAPP_CREATORS, ids=lambda case: case.id)
@pytest.mark.parametrize("existing_fstype", [None, "ext4"])
def test_native_trident_leaves_existing_class_and_creates_missing_sibling(tmp_path, case, existing_fstype):
    result, calls = run_provider(tmp_path / "seed", case, protocols=("block",), names=("existing",))
    assert_success(result)
    original = created_classes(calls)[0]
    existing = copy.deepcopy(original)
    existing["metadata"] = {"name": original["metadata"]["name"], "uid": "fixture-uid", "resourceVersion": "7"}
    existing["parameters"]["selector"] = "tier=legacy"
    if existing_fstype is None:
        existing["parameters"].pop(FSTYPE)
    else:
        existing["parameters"][FSTYPE] = existing_fstype

    target = tmp_path / "ensure"
    target_kubeconfig = "/fixture/netapp-workload"
    overrides = {
        "storage_provider_target_kubeconfig": target_kubeconfig,
        "storage_provider_target_kubeconfig_insecure": True,
    }
    if existing_fstype is None:
        overrides["storage_provider_block_fstype"] = OPAQUE
    env_fstype = OPAQUE if existing_fstype else "xfs"
    result, calls = run_provider(
        target, case, protocols=("block", "block"), names=("existing", "new"), existing=[existing],
        environment={"OSAC_STORAGE_BLOCK_FSTYPE": env_fstype}, overrides=overrides,
    )
    assert_success(result)
    (created,) = created_classes(calls)
    assert created["metadata"]["name"] != existing["metadata"]["name"]
    assert created["parameters"]["backendType"] == "ontap-san"
    assert created["parameters"][FSTYPE] == OPAQUE
    if case.mode == "shared":
        assert created["parameters"]["selector"] == "tier=new"
        assert created["parameters"]["storagePools"] == "fixture:.*"
    else:
        assert created["parameters"]["selector"].endswith(";tier=new")
        assert "storagePools" not in created["parameters"]
    class_calls = [call for call in calls if (call.get("definition") or {}).get("kind") == "StorageClass"
                   or call["kind"] == "StorageClass"]
    assert all(call["kubeconfig"] == target_kubeconfig and call["validate_certs"] is False for call in class_calls)
    assert not [call for call in class_calls if call["state"] == "absent"]
    retained = json.loads((target / "objects.json").read_text())
    assert [entry for entry in retained if entry["metadata"]["name"] == existing["metadata"]["name"]] == [existing]


@pytest.mark.parametrize("case", NETAPP_CREATORS, ids=lambda case: case.id)
def test_native_trident_preserves_existing_immutable_mismatches(tmp_path, case):
    seed = tmp_path / "seed"
    result, _ = run_provider(seed, case, names=("existing",))
    assert_success(result)
    objects = json.loads((seed / "objects.json").read_text())
    existing = next(entry for entry in objects if entry["kind"] == "StorageClass")
    existing["metadata"].update({"uid": "fixture-uid", "resourceVersion": "7"})
    existing["parameters"].update({"selector": "tier=legacy", FSTYPE: "xfs"})
    if case.mode == "shared":
        existing["parameters"]["storagePools"] = "legacy:.*"

    target = tmp_path / "ensure"
    result, calls = run_provider(
        target, case, names=("existing",), existing=objects, expected=[existing["metadata"]["name"]],
    )
    assert_success(result)
    class_calls = [call for call in calls if (call.get("definition") or {}).get("kind") == "StorageClass"
                   or call["kind"] == "StorageClass"]
    assert class_calls
    assert all(call["module"] == "k8s_info" for call in class_calls)
    retained = json.loads((target / "objects.json").read_text())
    assert [entry for entry in retained if entry["kind"] == "StorageClass"] == [existing]


@pytest.fixture
def vms_server(tmp_path):
    spec = importlib.util.spec_from_file_location("fstype_mock_vms", OSAC_AAP / "tests/integration/mock_vms_server.py")
    mock = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mock)
    certificate = tmp_path / "fixture.crt"
    key = tmp_path / "fixture.key"
    subprocess.run(
        [
            "openssl",
            "req",
            "-x509",
            "-newkey",
            "rsa:2048",
            "-nodes",
            "-days",
            "1",
            "-subj",
            "/CN=localhost",
            "-keyout",
            str(key),
            "-out",
            str(certificate),
        ],
        check=True,
        capture_output=True,
    )
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    context.minimum_version = ssl.TLSVersion.TLSv1_2
    context.load_cert_chain(certificate, key)
    server = mock.ThreadingHTTPServer(("127.0.0.1", 0), mock.MockVmsHandler)
    server.socket = context.wrap_socket(server.socket, server_side=True)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    try:
        yield f"127.0.0.1:{server.server_port}", mock.CALL_LOG
    finally:
        server.shutdown()
        server.server_close()
        thread.join(timeout=5)


def test_vast_native_block_refuses_credentials_only_before_provider_operations(tmp_path, vms_server):
    endpoint, requests = vms_server
    case = next(case for case in BLOCK_CREATORS if case.role == "vast_storage")
    result, calls = run_provider(
        tmp_path / "ensure", case, protocols=("block",), overrides={
            "storage_provider_backend_connections": {"fixture": {"endpoint": endpoint}},
            "storage_provider_block_fstype": [],
        },
    )
    assert result.returncode != 0
    assert "StorageClass provisioning is not supported without admin credentials" in result.stdout
    assert not calls
    assert not requests


@pytest.mark.parametrize("case", BLOCK_CREATORS, ids=lambda case: case.id)
@pytest.mark.parametrize("action", ["teardown_backend", "teardown_cluster_storage"])
def test_teardown_does_not_consume_invalid_filesystem(tmp_path, case, action, vms_server):
    endpoint, requests = vms_server
    result, calls = run_provider(tmp_path, case, action=action, overrides={
        "storage_provider_block_fstype": ["xfs"],
        "storage_provider_backend_connections": {"fixture": {
            "endpoint": endpoint, "username": "fixture", "password": "fixture-only",
        }},
    })
    assert_success(result)
    assert not created_classes(calls)
    if case.role in ("lvms_storage", "vast_storage"):
        if action == "teardown_backend":
            assert any(call.get("state") == "absent" and call.get("kind") == "Secret" for call in calls)
            if case.role == "vast_storage":
                assert any(request["path"].startswith("/api/views/") for request in requests)
                secret_lists = [call for call in calls if call.get("kind") == "Secret" and call.get("name") is None]
                assert any(call["resources"][0]["metadata"]["name"] for call in secret_lists if call.get("resources"))
        else:
            assert any(call.get("kind") == "StorageClass" for call in calls)
