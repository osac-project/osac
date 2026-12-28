"""Run the shipped network playbook with only its hub identity read simulated."""

import os
from pathlib import Path
import subprocess
import sys
import tempfile

AAP = Path(__file__).resolve().parents[3]
COLLECTION = Path("ansible_collections/kubernetes/core")
ACTION = """from .k8s_info_fixture_real import ActionModule as RealActionModule


class ActionModule(RealActionModule):
    def run(self, tmp=None, task_vars=None):
        if self._task.get_name() == (
            "osac.service.provisioning_guard : Read the current resource before provisioning"
        ):
            job = task_vars["osac_job_vars"]["resource"]
            metadata = job["metadata"]
            args = self._task.args
            if (args["kind"], args["namespace"], args["name"]) != (
                job["kind"], metadata["namespace"], metadata["name"]
            ):
                return {"failed": True, "msg": "guard lookup does not match the provider fixture"}
            return {"changed": False, "resources": [{"metadata": {"uid": metadata["uid"]}}]}
        return super().run(tmp, task_vars)
"""


def main():
    env = os.environ.copy()
    with tempfile.TemporaryDirectory(prefix="osac-network-provider-fixture-") as directory:
        overlay = Path(directory) / COLLECTION
        actions = overlay / "plugins/action"
        actions.mkdir(parents=True)
        vendor = AAP / "vendor" / COLLECTION
        for subdir, skip in (("", "plugins"), ("plugins", "action"), ("plugins/action", "k8s_info.py")):
            for entry in (vendor / subdir).iterdir():
                if entry.name != skip:
                    (overlay / subdir / entry.name).symlink_to(entry)
        (actions / "k8s_info_fixture_real.py").symlink_to(vendor / "plugins/action/k8s_info.py")
        (actions / "k8s_info.py").write_text(ACTION)
        search = env.get("ANSIBLE_COLLECTIONS_PATH") or os.pathsep.join(
            str(AAP / p) for p in ("collections", "vendor")
        )
        env["ANSIBLE_COLLECTIONS_PATH"] = os.pathsep.join((directory, search))
        return subprocess.run(
            [str(Path(sys.executable).with_name("ansible-playbook")), *sys.argv[1:]], env=env
        ).returncode


if __name__ == "__main__":
    raise SystemExit(main())
