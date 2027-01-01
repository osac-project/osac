"""Confirm both the registered key and first-boot payload reached the guest."""

from __future__ import annotations

import base64
import json

import yaml

from tests.e2e.core.failures import E2EFailure, Kind
from tests.e2e.core.runner import StuckState, env, poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.networking.bmaas.guest_ssh import ssh_unchecked

MARKER = "/etc/osac-nico-test"


def user_data(marker: str) -> str:
    version = env("OSAC_NICO_IGNITION_VERSION", "")
    if not version:
        return "#cloud-config\n" + yaml.safe_dump({"write_files": [{"path": MARKER, "content": marker}]})
    source = "data:;base64," + base64.b64encode(marker.encode()).decode()
    return json.dumps(
        {
            "ignition": {"version": version},
            "storage": {"files": [{"path": MARKER, "mode": 420, "contents": {"source": source}}]},
        }
    )


def verify_guest(host: str, bmi_id: str, marker: str, previous_boot: str = "") -> str:
    def read_boot() -> str:
        out, rc = ssh_unchecked(
            host, f'cat {MARKER} && echo && . /etc/os-release && echo "$ID" && cat /proc/sys/kernel/random/boot_id'
        )
        lines = out.splitlines()
        if rc or len(lines) < 3:
            return ""
        assert lines[0] == marker, "guest first-boot marker differs"
        assert lines[1] == env("OSAC_NICO_GUEST_OS_ID"), "guest image differs"
        return lines[2]

    try:
        return poll_until(
            fn=read_boot,
            until=lambda boot: bool(boot) and boot != previous_boot,
            description="NICo guest login, image and first-boot marker",
            resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
            resource_id=bmi_id,
            retries=90,
            delay=10,
        )
    except StuckState as exc:
        raise E2EFailure(Kind.TEST_SSH_FAILED, "NICo guest verification timed out", ids={"bmi": bmi_id}) from exc
