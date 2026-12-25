#!/usr/bin/env python3
"""Verify the OSAC-managed LVMCluster renders the requested worker devices."""

from __future__ import annotations

import json
import pathlib
import subprocess
import tempfile
from typing import Any

import yaml

INSTALLER = pathlib.Path(__file__).resolve().parents[1]
INFRA_CHART = INSTALLER / "charts/osac-infra"
LVMS_CONFIG = ("ConfigMap", "osac-infra-lvms-config")
DEFAULT_DEVICE_PATH = "/dev/sample-osac-disk"
PROFILE_VALUES = {
    "vmaas-ci": (INSTALLER / "values/vmaas-ci/infra.yaml", ["/dev/sdb", "/dev/vdb"]),
    "bmaas-ci": (INSTALLER / "values/bmaas-ci/infra.yaml", ["/dev/sdb", "/dev/vdb"]),
    "caas-ci": (INSTALLER / "values/caas-ci/infra.yaml", ["/dev/sdb"]),
    "full-ci": (INSTALLER / "values/full-ci/infra.yaml", ["/dev/vdb"]),
}
WORKER_LABEL = "node-role.kubernetes.io/worker"
BY_ID_PATH = "/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_osac-lvms-data"


def render(chart: pathlib.Path, *args: str) -> list[dict[str, Any]]:
    command = ["helm", "template", "osac-infra", str(chart), *args]
    result = subprocess.run(command, check=False, capture_output=True, text=True)
    if result.returncode:
        raise RuntimeError(f"Helm render failed: {' '.join(command)}\n{result.stderr}")
    return [doc for doc in yaml.safe_load_all(result.stdout) if isinstance(doc, dict)]


def find_resource(docs: list[dict[str, Any]], kind: str, name: str) -> dict[str, Any]:
    matches = [doc for doc in docs if doc.get("kind") == kind and doc.get("metadata", {}).get("name") == name]
    assert len(matches) == 1, f"expected one {kind}/{name}, found {len(matches)}"
    return matches[0]


def device_selector(docs: list[dict[str, Any]]) -> dict[str, list[str]]:
    config_map = find_resource(docs, *LVMS_CONFIG)
    lvm_cluster = yaml.safe_load(config_map["data"]["config.yaml"])
    device_classes = lvm_cluster["spec"]["storage"]["deviceClasses"]
    assert len(device_classes) == 1 and device_classes[0]["name"] == "vg1"
    device_class = device_classes[0]
    assert device_class["nodeSelector"] == {
        "nodeSelectorTerms": [{"matchExpressions": [{"key": WORKER_LABEL, "operator": "Exists"}]}]
    }
    return device_class["deviceSelector"]


def main() -> None:
    disabled = render(INFRA_CHART)
    assert not any(
        doc.get("kind") == LVMS_CONFIG[0] and doc.get("metadata", {}).get("name") == LVMS_CONFIG[1] for doc in disabled
    ), "LVMS configuration must remain disabled by default"

    default = render(INFRA_CHART, "--set", "lvms.enabled=true")
    assert device_selector(default) == {"optionalPaths": [DEFAULT_DEVICE_PATH]}
    for profile, (values_file, expected_paths) in PROFILE_VALUES.items():
        enabled = render(INFRA_CHART, "--values", str(values_file))
        assert device_selector(enabled) == {"optionalPaths": expected_paths}, profile

    caas_values = str(PROFILE_VALUES["caas-ci"][0])
    with tempfile.TemporaryDirectory(prefix="lvms-values-") as temp_dir:
        values_file = pathlib.Path(temp_dir) / "lvms.json"
        cases = [
            ({"paths": [BY_ID_PATH], "optionalPaths": []}, {"paths": [BY_ID_PATH]}),
            ({"optionalPaths": []}, {"optionalPaths": []}),
            ({"paths": [BY_ID_PATH]}, "clear lvms.deviceSelector.optionalPaths"),
            ({"paths": [], "optionalPaths": []}, "/lvms/deviceSelector/paths"),
            ({"paths": ["/dev/sdb"], "optionalPaths": []}, "does not match pattern"),
        ]
        for selector, expected in cases:
            values_file.write_text(json.dumps({"lvms": {"deviceSelector": selector}}), encoding="utf-8")
            args = ("--values", caas_values, "--values", str(values_file))
            if isinstance(expected, str):
                try:
                    render(INFRA_CHART, *args)
                except RuntimeError as exc:
                    assert expected in str(exc)
                else:
                    raise AssertionError(f"Helm accepted {selector}")
            else:
                assert device_selector(render(INFRA_CHART, *args)) == expected
    print("LVMS required and optional device path render checks passed.")


if __name__ == "__main__":
    main()
