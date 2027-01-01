#!/usr/bin/env python3
"""Verify the OSAC-managed LVMCluster uses only its optional worker allowlist."""

from __future__ import annotations

import json
import os
import pathlib
import shutil
import subprocess
import tempfile
from typing import Any

import yaml

INSTALLER = pathlib.Path(__file__).resolve().parents[1]
DEPS_CHART = INSTALLER / "charts/osac-deps"
INFRA_CHART = INSTALLER / "charts/osac-infra"
LVMS_HOOK = INFRA_CHART / "files/hooks/configure-lvms.sh"
LVMS_CONFIG = ("ConfigMap", "osac-infra-lvms-config")
LVMS_NAMESPACE = "openshift-lvm-storage"
DEFAULT_DEVICE_PATH = "/dev/sample-osac-disk"
PROFILE_VALUES = {
    "vmaas-ci": (
        INSTALLER / "values/vmaas-ci/infra.yaml",
        ["/dev/sda", "/dev/sdb", "/dev/vdb"],
    ),
    "bmaas-ci": (
        INSTALLER / "values/bmaas-ci/infra.yaml",
        ["/dev/sda", "/dev/sdb", "/dev/vdb"],
    ),
    "caas-ci": (
        INSTALLER / "values/caas-ci/infra.yaml",
        ["/dev/sda", "/dev/sdb", "/dev/vdb"],
    ),
    "full-ci": (INSTALLER / "values/full-ci/infra.yaml", ["/dev/vdb"]),
}
WORKER_LABEL = "node-role.kubernetes.io/worker"


def render(
    chart: pathlib.Path, *args: str, release_name: str = "osac-infra"
) -> list[dict[str, Any]]:
    command = ["helm", "template", release_name, str(chart), *args]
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

        deps_chart = pathlib.Path(temp_dir) / "osac-deps"
        deps_templates = deps_chart / "templates"
        deps_templates.mkdir(parents=True)
        (deps_chart / "Chart.yaml").write_text(
            "apiVersion: v2\nname: osac-deps\ntype: application\nversion: 0.0.1\n",
            encoding="utf-8",
        )
        shutil.copy2(DEPS_CHART / "values.yaml", deps_chart / "values.yaml")
        shutil.copy2(
            DEPS_CHART / "templates/_helpers.tpl", deps_templates / "_helpers.tpl"
        )
        shutil.copy2(DEPS_CHART / "templates/lvms.yaml", deps_templates / "lvms.yaml")

        deps = render(
            deps_chart, "--set", "lvms.enabled=true", release_name="osac-deps"
        )
        namespace = find_resource(deps, "Namespace", LVMS_NAMESPACE)
        operator_group = find_resource(deps, "OperatorGroup", "lvms-operator")
        subscription = find_resource(deps, "Subscription", "lvms-operator")
        assert namespace["metadata"]["name"] == LVMS_NAMESPACE
        assert operator_group["metadata"]["namespace"] == LVMS_NAMESPACE
        assert operator_group["spec"]["targetNamespaces"] == [LVMS_NAMESPACE]
        assert subscription["metadata"]["namespace"] == LVMS_NAMESPACE

        disabled = render(chart)
        assert not any(
            doc.get("kind") == LVMS_CONFIG[0]
            and doc.get("metadata", {}).get("name") == LVMS_CONFIG[1]
            for doc in disabled
        ), "LVMS configuration must remain disabled by default"

        render_cases = [
            ("chart default", ("--set", "lvms.enabled=true"), [DEFAULT_DEVICE_PATH])
        ]
        render_cases.extend(
            (
                profile,
                ("--values", str(values_file)),
                expected_path,
            )
            for profile, (values_file, expected_path) in PROFILE_VALUES.items()
        )
        for profile, values_args, expected_paths in render_cases:
            enabled = render(chart, *values_args)
            config_map = find_resource(enabled, *LVMS_CONFIG)
            lvm_cluster = yaml.safe_load(config_map["data"]["config.yaml"])
            assert lvm_cluster["metadata"]["namespace"] == LVMS_NAMESPACE
            device_classes = lvm_cluster["spec"]["storage"]["deviceClasses"]
            assert len(device_classes) == 1 and device_classes[0]["name"] == "vg1"

            device_class = device_classes[0]
            assert device_class["nodeSelector"] == {
                "nodeSelectorTerms": [
                    {"matchExpressions": [{"key": WORKER_LABEL, "operator": "Exists"}]}
                ]
            }
            assert device_class["deviceSelector"] == {
                "optionalPaths": expected_paths
            }, f"{profile} must use only its explicit optional paths {expected_paths}"

        # Exercise the readiness hook against a harmless oc stub and verify the
        # command targets match the namespace rendered by both charts.
        bin_dir = pathlib.Path(temp_dir) / "bin"
        bin_dir.mkdir()
        oc_stub = bin_dir / "oc"
        oc_stub.write_text(
            "#!/usr/bin/env python3\n"
            "import json, os, sys\n"
            "args = sys.argv[1:]\n"
            "with open(os.environ['OC_CALLS'], 'a', encoding='utf-8') as calls:\n"
            "    calls.write(json.dumps(args) + '\\n')\n"
            "if args[:2] == ['get', 'csv']:\n"
            "    print('Succeeded' if any(a.startswith('jsonpath=') for a in args) "
            "else 'lvms-operator')\n"
            "elif args[:2] == ['get', 'sc'] and args[2:4] == ['--ignore-not-found', 'lvms-vg1']:\n"
            "    print('storageclass.storage.k8s.io/lvms-vg1')\n",
            encoding="utf-8",
        )
        oc_stub.chmod(0o755)
        calls_file = pathlib.Path(temp_dir) / "oc-calls.jsonl"
        hook_env = os.environ.copy()
        hook_env["PATH"] = str(bin_dir) + os.pathsep + hook_env.get("PATH", "")
        hook_env["OC_CALLS"] = str(calls_file)
        subprocess.run(
            ["bash", str(LVMS_HOOK)],
            check=True,
            capture_output=True,
            text=True,
            env=hook_env,
        )
        hook_calls = [
            json.loads(line)
            for line in calls_file.read_text(encoding="utf-8").splitlines()
        ]
        namespace_args = [
            call[index + 1]
            for call in hook_calls
            for index, argument in enumerate(call[:-1])
            if argument == "-n"
        ]
        assert namespace_args and set(namespace_args) == {LVMS_NAMESPACE}, (
            f"configure-lvms.sh must query the operator only in {LVMS_NAMESPACE}, "
            f"got {namespace_args}"
        )
    print("LVMS namespace and optional-path render checks passed.")


if __name__ == "__main__":
    main()
