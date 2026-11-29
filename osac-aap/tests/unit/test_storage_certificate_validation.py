"""Storage provider TLS policy and VAST Requests environment handling."""

from pathlib import Path

import pytest
import requests
import yaml
from ansible.parsing.dataloader import DataLoader
from ansible.template import Templar

_ROLES = (
    Path(__file__).parents[2] / "collections/ansible_collections/osac/templates/roles"
)


def _defaults(provider):
    return yaml.safe_load((_ROLES / f"{provider}_storage/defaults/main.yaml").read_text())


@pytest.mark.parametrize("provider", ["vast", "netapp"])
@pytest.mark.parametrize(
    ("value", "expected"),
    [(None, True), ("", True), ("true", True), ("unexpected", True), ("false", False), (" FALSE ", False)],
)
def test_shared_certificate_validation(monkeypatch, provider, value, expected):
    if value is None:
        monkeypatch.delenv("OSAC_STORAGE_VALIDATE_CERTS", raising=False)
    else:
        monkeypatch.setenv("OSAC_STORAGE_VALIDATE_CERTS", value)

    templar = Templar(loader=DataLoader(), variables={})
    assert templar.template(_defaults(provider)[f"{provider}_storage_validate_certs"]) is expected


@pytest.mark.parametrize("validate", [True, False])
def test_vms_client_respects_tls_policy_with_worker_ca_bundle(monkeypatch, validate):
    bundle = "/etc/ca-bundle/bundle.pem"
    monkeypatch.setenv("REQUESTS_CA_BUNDLE", bundle)
    monkeypatch.setenv("CURL_CA_BUNDLE", bundle)
    templar = Templar(loader=DataLoader(), variables={"vast_storage_validate_certs": validate})
    overrides = templar.template(_defaults("vast")["_vast_vms_tls_environment"])
    for key, value in overrides.items():
        monkeypatch.setenv(key, value)

    with requests.Session() as session:
        # The vendored VMS client sets Session.verify and leaves the per-call
        # verify argument unset. Compute the effective setting without I/O.
        session.verify = validate
        settings = session.merge_environment_settings("https://vms.example.test", {}, None, None, None)
    assert settings["verify"] == (bundle if validate else False)
