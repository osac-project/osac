"""Image-driven SSH key delivery."""

import json
import sys
from pathlib import Path

import pytest
import yaml

sys.path.insert(0, str(Path(__file__).parents[2] / "collections/ansible_collections/osac/templates/plugins/filter"))

from first_boot import first_boot_with_ssh_key


CLOUD = {"format": "cloud-config"}
IGNITION = {"format": "ignition", "version": "3.5.0"}
KEY = "ssh-ed25519 registered example"


def render(data, declaration=CLOUD, key=KEY):
    return first_boot_with_ssh_key(data, declaration, key)


def test_minimal_cloud_config():
    data = render("")
    assert data.startswith("#cloud-config\n")
    assert yaml.safe_load(data) == {"ssh_authorized_keys": [KEY]}


def test_merges_cloud_config_once():
    data = "#cloud-config\nssh_authorized_keys: [existing]\nwrite_files:\n- content: '{{ literal }} é'\n"
    merged = render(render(data))
    assert yaml.safe_load(merged) == {
        "ssh_authorized_keys": ["existing", KEY],
        "write_files": [{"content": "{{ literal }} é"}],
    }


@pytest.mark.parametrize("version", ["3.4.0", "3.5.0"])
def test_minimal_ignition(version):
    data = render("", {"format": "ignition", "version": version})
    assert json.loads(data) == {
        "ignition": {"version": version},
        "passwd": {"users": [{"name": "core", "sshAuthorizedKeys": [KEY]}]},
    }


def test_preserves_ignition_users_files_and_existing_keys():
    original = {
        "ignition": {"version": "3.5.0"},
        "passwd": {"users": [
            {"name": "other", "sshAuthorizedKeys": ["other-key"]},
            {"name": "core", "groups": ["disk"], "sshAuthorizedKeys": ["existing"]},
        ]},
        "storage": {"files": [{"path": "/etc/example", "mode": 420}]},
    }
    once = render(json.dumps(original), IGNITION)
    original["passwd"]["users"][1]["sshAuthorizedKeys"].append(KEY)
    assert json.loads(render(once, IGNITION)) == original


@pytest.mark.parametrize("data, declaration", [
    ("", None), ("", {}), ("", {"format": "unknown"}), ("", {"format": "cloud-config", "version": ""}),
    ("", {"format": "ignition"}), ("", {"format": "ignition", "version": "3.3.0"}),
    ("#cloud-config\n[]", CLOUD), ("#cloud-config\nusers: []", CLOUD),
    ("#cloud-config\na: 1\na: 2", CLOUD), ("#cloud-config\nssh_authorized_keys: scalar", CLOUD),
    ("#cloud-config\nx: &x [*x]", CLOUD), ("#cloud-config\n---\nfoo: 1\n---\nbar: 2", CLOUD),
    ("## template: jinja\n#cloud-config\nfoo: 1", CLOUD), ("#!/bin/sh\necho test", CLOUD),
    ("{}", IGNITION), ("#cloud-config\n{}", IGNITION),
    ('{"ignition":{"version":"3.4.0"}}', IGNITION),
    ('{"ignition":{"version":"3.5.0","config":{"replace":{"source":"data:,"}}}}', IGNITION),
    ('{"ignition":{"version":"3.5.0","version":"3.5.0"}}', IGNITION),
    ('{"ignition":{"version":"3.5.0"},"passwd":{"users":[{"name":"core","shouldExist":false}]}}', IGNITION),
    ('{"ignition":{"version":"3.5.0"},"passwd":{"users":[{"name":"core"},{"name":"core"}]}}', IGNITION),
    ('{"ignition":{"version":"3.5.0"},"passwd":{"users":[{"name":"core","sshAuthorizedKeys":1}]}}', IGNITION),
])
def test_refuses_to_reinterpret_data(data, declaration):
    with pytest.raises(ValueError):
        render(data, declaration)


@pytest.mark.parametrize("key", ["", "\n", "first\nsecond", None])
def test_requires_one_resolved_key(key):
    with pytest.raises(ValueError):
        render("", CLOUD, key)
