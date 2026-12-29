"""Supply the live hub resource read for tests of networking dispatch."""

import os
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
UID = "network-playbook-test-uid"


def mock_guard_read(tmp_path, job_vars, env):
    metadata = job_vars.setdefault("resource", {}).setdefault("metadata", {})
    metadata.setdefault("name", "test-resource")
    metadata.setdefault("namespace", "test-namespace")
    metadata.setdefault("uid", UID)
    collections = tmp_path / "collections"
    relative = Path("ansible_collections/kubernetes/core")
    source = ROOT / "vendor" / relative
    target = collections / relative
    modules = target / "plugins/modules"
    modules.mkdir(parents=True, exist_ok=True)
    for subdir, skip in (("", "plugins"), ("plugins", "modules"), ("plugins/modules", "k8s_info.py")):
        for entry in (source / subdir).iterdir():
            link = target / subdir / entry.name
            if entry.name != skip and not link.exists():
                link.symlink_to(entry)
    mock = ROOT / "tests/unit/fixtures/provisioning_guard/collections" / relative / "plugins/modules/k8s_info.py"
    if not (modules / mock.name).exists():
        (modules / mock.name).symlink_to(mock)
    (tmp_path / "guard-read").unlink(missing_ok=True)
    env.update({
        "ANSIBLE_COLLECTIONS_PATH": os.pathsep.join(
            str(path) for path in (collections, ROOT / "collections", ROOT / "vendor")
        ),
        "OSAC_TEST_GUARD_UID": metadata["uid"],
        "OSAC_TEST_GUARD_READ": str(tmp_path / "guard-read"),
    })
    return job_vars
