#!/usr/bin/env python3
"""Replay the extended-discovery candidate using a test-only Go overlay."""

import argparse
import json
import os
from pathlib import Path
import subprocess
import tempfile


def replace_once(text, old, new):
    if text.count(old) != 1:
        raise ValueError(f"Expected exactly one source fragment: {old!r}")
    return text.replace(old, new, 1)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--observe-finalizer", action="store_true")
    parser.add_argument("--seed", type=int, default=17)
    args = parser.parse_args()
    root = Path(__file__).resolve().parents[3]
    controller = root / "osac-operator/internal/controller"
    aap_path = controller / "computeinstance_dst_aap_test.go"
    scenario_path = controller / "computeinstance_dst_restart_test.go"
    aap = replace_once(
        aap_path.read_text(),
        "createAfter = 35 * time.Second",
        "createAfter = 3*time.Minute + 15*time.Second",
    )
    scenario = replace_once(
        scenario_path.read_text(),
        "s.aap.hideProvisionFor = 15 * time.Second",
        "s.aap.hideProvisionFor = 3 * time.Minute",
    )
    marker = "deprovision started while an accepted provision could still create resources"
    if args.observe_finalizer:
        # Diagnostic continuation only: the finalizer safety oracle stays active.
        aap = replace_once(
            aap,
            '\t\tif a.lateProvision && a.canStillCreate() {\n'
            f'\t\t\ta.sim.fail("{marker}")\n'
            '\t\t}\n',
            "",
        )
        marker = "cleanup finalizer removed"
    revision = subprocess.check_output(
        ["git", "rev-parse", "HEAD"], cwd=root, text=True
    ).strip()
    with tempfile.TemporaryDirectory(prefix="osac-dst-discovery-") as tmp:
        tmp = Path(tmp)
        aap_copy = tmp / aap_path.name
        scenario_copy = tmp / scenario_path.name
        aap_copy.write_text(aap)
        scenario_copy.write_text(scenario)
        overlay = tmp / "overlay.json"
        overlay.write_text(json.dumps({"Replace": {
            str(aap_path): str(aap_copy),
            str(scenario_path): str(scenario_copy),
        }}))
        command = [
            "go", "test", "-overlay", str(overlay), "./internal/controller",
            "-run", "^TestControllers$", "-count=1", "-args",
            "-ginkgo.label-filter=computeinstance-dst", "-ginkgo.fail-on-empty",
            "-ginkgo.no-color", "-ginkgo.seed=17",
            "-ginkgo.focus=recovers a hidden accepted job",
            f"-dst-seed={args.seed}", f"-dst-revision={revision}",
        ]
        result = subprocess.run(
            command, cwd=root / "osac-operator", text=True,
            stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
            env={**os.environ, "KUBEBUILDER_ASSETS": "/nonexistent"},
            timeout=600, check=False,
        )
    print(result.stdout, end="")
    if result.returncode and marker in result.stdout:
        print("REPRODUCED: expected simulation invariant failure (not a real-AAP result).")
        return 1
    if result.returncode == 0:
        print("NOT REPRODUCED: investigate changed behavior or model before drawing conclusions.")
        return 0
    print("INCONCLUSIVE: test failed without the expected invariant marker.")
    return 2


if __name__ == "__main__":
    raise SystemExit(main())
