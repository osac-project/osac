"""Test double for the hub read before network manager dispatch."""

import os
from pathlib import Path

from ansible.module_utils.basic import AnsibleModule


def main():
    module = AnsibleModule(argument_spec={
        "api_version": {"type": "str"},
        "kind": {"type": "str"},
        "namespace": {"type": "str"},
        "name": {"type": "str"},
        "label_selectors": {"type": "list", "elements": "str"},
        "field_selectors": {"type": "list", "elements": "str"},
        "kubeconfig": {"type": "raw"},
    })
    read = Path(os.environ["OSAC_TEST_GUARD_READ"])
    if read.exists() or os.environ.get("OSAC_TEST_SKIP_GUARD_READ") == "1":
        module.fail_json(msg="mock Kubernetes API unavailable")
    read.touch()
    metadata = {"uid": os.environ["OSAC_TEST_GUARD_UID"]}
    if os.environ.get("OSAC_TEST_GUARD_DELETING") == "1":
        metadata["deletionTimestamp"] = "2026-12-09T00:00:00Z"
    module.exit_json(changed=False, resources=[{"metadata": metadata}])


if __name__ == "__main__":
    main()
