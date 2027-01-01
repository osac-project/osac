from pathlib import Path

import pytest
import yaml
from ansible.parsing.dataloader import DataLoader
from ansible.plugins.loader import lookup_loader
from ansible.template import Templar


CONFIG_AS_CODE = (
    Path(__file__).resolve().parents[2]
    / "collections/ansible_collections/osac/config_as_code"
)


@pytest.fixture
def controller_config(monkeypatch):
    monkeypatch.setitem(lookup_loader.aliases, "ansible.builtin.env", "env")
    monkeypatch.setenv("AAP_PREFIX", "test-prefix")
    monkeypatch.setenv("AAP_ORGANIZATION_NAME", "test-org")
    for key in (
        "OSAC_AAP_NICO_ENABLED",
        "OSAC_AAP_NICO_API_URL",
        "OSAC_AAP_NICO_ORG",
        "OSAC_AAP_NICO_TOKEN_URL",
        "OSAC_AAP_NICO_CLIENT_ID",
        "OSAC_AAP_NICO_CLIENT_SECRET",
        "OSAC_AAP_SECRET_READER_ISSUER_URL",
        "OSAC_AAP_SECRET_READER_API_URL",
        "OSAC_AAP_SECRET_READER_CLIENT_SECRET",
        "PUREFB_API",
        "PUREFB_URL",
    ):
        monkeypatch.delenv(key, raising=False)

    config = yaml.safe_load((CONFIG_AS_CODE / "roles/aap/defaults/main.yml").read_text()) or {}
    config.update(yaml.safe_load((CONFIG_AS_CODE / "playbooks/vars/config.yml").read_text()))
    config.update(yaml.safe_load((CONFIG_AS_CODE / "roles/aap/vars/controller.yml").read_text()))
    config["omit"] = "__omit__"

    return Templar(loader=DataLoader(), variables=config)
