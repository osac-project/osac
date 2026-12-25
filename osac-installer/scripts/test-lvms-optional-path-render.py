#!/usr/bin/env python3
"""Verify the OSAC-managed LVMCluster deviceSelector rendering.

Profiles that still select by drive letter must keep optionalPaths only.
BMaaS CI must render a required paths entry with the stable by-id disk and
must not keep a drive-letter fallback (OSAC-8349).
"""

from __future__ import annotations

import pathlib
import shutil
import subprocess
import tempfile
from typing import Any

import yaml

INSTALLER = pathlib.Path(__file__).resolve().parents[1]
INFRA_CHART = INSTALLER / "charts/osac-infra"
LVMS_CONFIG = ("ConfigMap", "osac-infra-lvms-config")
DEFAULT_DEVICE_PATH = "/dev/sample-osac-disk"
BMAAS_LVMS_BY_ID = "/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_osac-lvms-data"
# Profiles that still use optionalPaths (drive-letter allowlists).
OPTIONAL_PATH_PROFILES = {
    "vmaas-ci": (
        INSTALLER / "values/vmaas-ci/infra.yaml",
        ["/dev/sdb", "/dev/vdb"],
    ),
    "caas-ci": (INSTALLER / "values/caas-ci/infra.yaml", ["/dev/sdb"]),
    "full-ci": (INSTALLER / "values/full-ci/infra.yaml", ["/dev/vdb"]),
}
WORKER_LABEL = "node-role.kubernetes.io/worker"


def render(chart: pathlib.Path, *args: str) -> list[dict[str, Any]]:
    command = ["helm", "template", "osac-infra", str(chart), *args]
    result = subprocess.run(command, check=False, capture_output=True, text=True)
    if result.returncode:
        raise RuntimeError(f"Helm render failed: {' '.join(command)}\n{result.stderr}")
    return [doc for doc in yaml.safe_load_all(result.stdout) if isinstance(doc, dict)]


def find_resource(docs: list[dict[str, Any]], kind: str, name: str) -> dict[str, Any]:
    matches = [
        doc
        for doc in docs
        if doc.get("kind") == kind and doc.get("metadata", {}).get("name") == name
    ]
    assert len(matches) == 1, f"expected one {kind}/{name}, found {len(matches)}"
    return matches[0]


def device_class_from_docs(docs: list[dict[str, Any]]) -> dict[str, Any]:
    config_map = find_resource(docs, *LVMS_CONFIG)
    lvm_cluster = yaml.safe_load(config_map["data"]["config.yaml"])
    device_classes = lvm_cluster["spec"]["storage"]["deviceClasses"]
    assert len(device_classes) == 1 and device_classes[0]["name"] == "vg1"
    device_class = device_classes[0]
    assert device_class["nodeSelector"] == {
        "nodeSelectorTerms": [
            {"matchExpressions": [{"key": WORKER_LABEL, "operator": "Exists"}]}
        ]
    }
    return device_class


def main() -> None:
    with tempfile.TemporaryDirectory(prefix="lvms-optional-path-chart-") as temp_dir:
        chart = pathlib.Path(temp_dir) / "osac-infra"
        templates = chart / "templates"
        templates.mkdir(parents=True)
        (chart / "Chart.yaml").write_text(
            "apiVersion: v2\nname: osac-infra\ntype: application\nversion: 0.0.1\n",
            encoding="utf-8",
        )
        shutil.copy2(INFRA_CHART / "values.yaml", chart / "values.yaml")
        shutil.copy2(INFRA_CHART / "templates/_helpers.tpl", templates / "_helpers.tpl")
        shutil.copy2(INFRA_CHART / "templates/lvms.yaml", templates / "lvms.yaml")

        disabled = render(chart)
        assert not any(
            doc.get("kind") == LVMS_CONFIG[0]
            and doc.get("metadata", {}).get("name") == LVMS_CONFIG[1]
            for doc in disabled
        ), "LVMS configuration must remain disabled by default"

        default_enabled = render(chart, "--set", "lvms.enabled=true")
        assert device_class_from_docs(default_enabled)["deviceSelector"] == {
            "optionalPaths": [DEFAULT_DEVICE_PATH]
        }, "chart default must keep the sample optional path"

        for profile, (values_file, expected_paths) in OPTIONAL_PATH_PROFILES.items():
            enabled = render(chart, "--values", str(values_file))
            assert device_class_from_docs(enabled)["deviceSelector"] == {
                "optionalPaths": expected_paths
            }, f"{profile} must use only its explicit optional paths {expected_paths}"

        bmaas = render(chart, "--values", str(INSTALLER / "values/bmaas-ci/infra.yaml"))
        bmaas_selector = device_class_from_docs(bmaas)["deviceSelector"]
        assert bmaas_selector == {
            "paths": [BMAAS_LVMS_BY_ID]
        }, (
            "bmaas-ci must require the stable by-id path only "
            f"(got {bmaas_selector})"
        )
        assert "optionalPaths" not in bmaas_selector, (
            "bmaas-ci must not keep a drive-letter optionalPaths fallback"
        )

        # paths-only override must render without optionalPaths.
        paths_values = pathlib.Path(temp_dir) / "paths-only.yaml"
        paths_values.write_text(
            "lvms:\n"
            "  enabled: true\n"
            "  deviceSelector:\n"
            "    paths:\n"
            "      - /dev/disk/by-id/example\n"
            "    optionalPaths: []\n",
            encoding="utf-8",
        )
        paths_only = render(chart, "--values", str(paths_values))
        assert device_class_from_docs(paths_only)["deviceSelector"] == {
            "paths": ["/dev/disk/by-id/example"]
        }, "explicit paths must render when optionalPaths is empty"

    print("LVMS deviceSelector render checks passed.")


if __name__ == "__main__":
    main()
