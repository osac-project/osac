"""A provider task's no_log failure text must not reach the per-pair failure summary.

This covers the summary only, not the whole job log: ansible-core 2.20 prints the
failed provider task's own error despite no_log (ansible/ansible#87950).
"""

import json
import os
import subprocess
import sys
from pathlib import Path

OSAC_AAP = Path(__file__).resolve().parents[2]
FIXTURE_SECRET = "token-that-must-stay-hidden"

LEAKY_ENSURE = """---
- name: Fail with a credential in a no_log task
  ansible.builtin.fail:
    msg: "login failed with token=%s"
  no_log: true
""" % FIXTURE_SECRET


def test_no_log_failure_text_stays_out_of_the_summary(tmp_path):
    role = tmp_path / "ansible_collections/osac/templates/roles/leaky_storage/tasks"
    role.mkdir(parents=True)
    (role.parents[2] / "galaxy.yml").write_text("namespace: osac\nname: templates\nversion: 0.1.0\n")
    (role / "ensure_storage_class.yaml").write_text(LEAKY_ENSURE)

    playbook = tmp_path / "pair-failure.json"
    playbook.write_text(
        json.dumps(
            [
                {
                    "name": "Dispatch to a provider whose no_log task fails",
                    "hosts": "localhost",
                    "gather_facts": False,
                    "vars": {
                        "ansible_connection": "local",
                        "ansible_python_interpreter": sys.executable,
                    },
                    "tasks": [
                        {
                            "name": "Run ensure_storage_class",
                            "block": [
                                {
                                    "name": "Include storage_provider",
                                    "ansible.builtin.include_role": {"name": "osac.service.storage_provider"},
                                    "vars": {
                                        "storage_provider_action": "ensure_storage_class",
                                        "storage_provider_csi_backends_enabled": False,
                                        "storage_provider_tiers": [
                                            {"name": "gold", "protocol": "nfs", "provider": "leaky",
                                             "backend_id": "be-leaky"},
                                        ],
                                        "tenant_name": "tenant-leaky",
                                        "tenant_namespace": "osac-tenants",
                                    },
                                }
                            ],
                            "rescue": [
                                {
                                    "name": "Show the failure message",
                                    "ansible.builtin.debug": {
                                        "msg": "FAILMSG: {{ ansible_failed_result.msg | default('') }}"
                                    },
                                }
                            ],
                        }
                    ],
                }
            ]
        )
    )

    environment = {
        **os.environ,
        "ANSIBLE_CONFIG": str(OSAC_AAP / "ansible.cfg"),
        "ANSIBLE_COLLECTIONS_PATH": f"{tmp_path}:{OSAC_AAP / 'collections'}:{OSAC_AAP / 'vendor'}",
        "ANSIBLE_FORCE_COLOR": "false",
        "ANSIBLE_STDOUT_CALLBACK": "default",
    }
    result = subprocess.run(
        ["ansible-playbook", "-i", "localhost,", str(playbook)],
        cwd=OSAC_AAP,
        env=environment,
        capture_output=True,
        text=True,
        timeout=90,
        check=False,
    )
    output = result.stdout + result.stderr
    failure_lines = [line for line in output.splitlines() if "FAILMSG:" in line]
    shown = [line.replace(FIXTURE_SECRET, "<redacted>") for line in failure_lines]

    # Checks the summary only: ansible-core 2.20 prints the failed provider task's
    # own error by itself, before the summary is built.
    assert any("leaky/be-leaky" in line for line in shown), shown
    assert sum(FIXTURE_SECRET in line for line in failure_lines) == 0, shown
