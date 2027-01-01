"""Unit coverage for VAST VIP-pool gateway validation before provider calls."""

import json
import os
import subprocess
from pathlib import Path

import pytest

OSAC_AAP = Path(__file__).resolve().parents[2]
PLAYBOOK = OSAC_AAP / "tests/unit/fixtures/vast_gateway_validation.yml"


def run_validation(
    extra_vars: dict[str, str], workspace_tmp: Path
) -> subprocess.CompletedProcess[str]:
    workspace_tmp.mkdir(parents=True, exist_ok=True)
    env = {
        **os.environ,
        "HOME": str(workspace_tmp),
        "TMPDIR": str(workspace_tmp),
        "ANSIBLE_LOCAL_TEMP": str(workspace_tmp / "ansible-tmp"),
        "ANSIBLE_REMOTE_TEMP": str(workspace_tmp / "ansible-tmp"),
    }
    result = subprocess.run(
        [
            "ansible-playbook",
            "-i",
            "localhost,",
            str(PLAYBOOK),
            "--extra-vars",
            json.dumps(extra_vars),
        ],
        cwd=OSAC_AAP,
        capture_output=True,
        check=False,
        env=env,
        text=True,
    )
    return result


@pytest.mark.parametrize(
    ("gateway", "supernet", "should_pass"),
    [
        ("10.100.0.1", "10.100.0.0/24", True),
        ("10.101.0.1", "10.100.0.0/24", False),
        ("not-an-ip", "10.100.0.0/24", False),
        ("10.100.0.1/24", "10.100.0.0/24", False),
        ("2001:db8::1", "2001:db8::/64", False),
        ("", "10.100.0.0/24", True),
        ("10.101.0.1", "", True),
    ],
)
def test_vip_gateway_is_checked_against_the_supernet(
    gateway: str, supernet: str, should_pass: bool, tmp_path: Path
) -> None:
    result = run_validation(
        {
            "endpoint_value": "https://storage.example.com:8443",
            "expected_endpoint": "storage.example.com:8443",
            "vast_storage_vip_pool_gw_ip": gateway,
            "vast_storage_vip_pool_supernet": supernet,
        },
        tmp_path / "ansible-workspace",
    )

    output = result.stdout + result.stderr
    assert (result.returncode == 0) is should_pass, output
    if not should_pass:
        assert "VAST_VIP_POOL_GW_IP must be a valid IPv4 address within" in output


@pytest.mark.parametrize(
    ("endpoint", "expected"),
    [
        ("https://storage.example.com:8443", "storage.example.com:8443"),
        ("http://storage.example.com:8443", "storage.example.com:8443"),
        ("storage.example.com:8443", "storage.example.com:8443"),
    ],
)
def test_legacy_vast_endpoints_are_normalized_before_api_use(
    endpoint: str, expected: str, tmp_path: Path
) -> None:
    result = run_validation(
        {
            "endpoint_value": endpoint,
            "expected_endpoint": expected,
            "vast_storage_vip_pool_gw_ip": "",
            "vast_storage_vip_pool_supernet": "10.100.0.0/24",
        },
        tmp_path / "ansible-workspace",
    )
    assert result.returncode == 0, result.stdout + result.stderr


@pytest.mark.parametrize(
    "endpoint",
    [
        "https://storage.example.com/api",
        "https://storage.example.com?tenant=one",
        "https://storage.example.com#fragment",
        "https://user:password@storage.example.com",
        "ftp://storage.example.com",
        "storage example.com",
        "https://storage.example.com:abc",
        "https://storage.example.com:",
        "https://storage.example.com:0",
        "https://storage.example.com:65536",
    ],
)
def test_malformed_vast_endpoints_fail_before_api_use(
    endpoint: str, tmp_path: Path
) -> None:
    result = run_validation(
        {
            "endpoint_value": endpoint,
            "expected_endpoint": "unused",
            "vast_storage_vip_pool_gw_ip": "",
            "vast_storage_vip_pool_supernet": "10.100.0.0/24",
        },
        tmp_path / "ansible-workspace",
    )
    assert result.returncode != 0, result.stdout + result.stderr
    assert "resolved VAST endpoint must be an HTTP(S) URL or host[:port]" in (
        result.stdout + result.stderr
    )
