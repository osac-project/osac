"""Storage provider TLS policy and VAST Requests environment handling."""

from pathlib import Path
import ssl

import pytest
import requests
import yaml
from ansible.parsing.dataloader import DataLoader
from ansible.module_utils.urls import make_context
from ansible.template import Templar
from urllib3 import HTTPSConnectionPool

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
    defaults = _defaults("vast")
    templar = Templar(loader=DataLoader(), variables={**defaults, "vast_storage_validate_certs": validate})
    overrides = templar.template(_defaults("vast")["_vast_vms_tls_environment"])
    for key, value in overrides.items():
        monkeypatch.setenv(key, value)

    with requests.Session() as session:
        # The vendored VMS client sets Session.verify and leaves the per-call
        # verify argument unset. Compute the effective setting without I/O.
        session.verify = validate
        settings = session.merge_environment_settings("https://vms.example.test", {}, None, None, None)
    assert settings["verify"] == (bundle if validate else False)


@pytest.mark.parametrize("mount_present", [False, True])
def test_vast_tls_uses_optional_worker_bundle_or_verified_defaults(monkeypatch, tmp_path, mount_present):
    for key in ("OSAC_STORAGE_CA_BUNDLE_PATH", "OSAC_STORAGE_VALIDATE_CERTS", "SSL_CERT_FILE", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE"):
        monkeypatch.delenv(key, raising=False)
    bundle = tmp_path / "bundle.pem"
    if mount_present:
        bundle.write_bytes(Path(requests.certs.where()).read_bytes())
    defaults = {**_defaults("vast"), "_vast_worker_ca_path": str(bundle)}
    templar = Templar(loader=DataLoader(), variables=defaults)

    overrides = templar.template(defaults["_vast_vms_tls_environment"])
    assert overrides == ({"REQUESTS_CA_BUNDLE": str(bundle)} if mount_present else {})
    ca = templar.template(defaults["_vast_uri_ca_path"])
    assert ca == (str(bundle) if mount_present else "")
    context = make_context(cafile=ca or None, validate_certs=templar.template(defaults["vast_storage_validate_certs"]))
    assert context.verify_mode == ssl.CERT_REQUIRED
    assert context.check_hostname


def test_explicit_missing_storage_ca_cannot_fall_back(monkeypatch, tmp_path):
    bundle = str(tmp_path / "missing.pem")
    monkeypatch.setenv("OSAC_STORAGE_CA_BUNDLE_PATH", bundle)
    defaults = {**_defaults("vast"), "vast_storage_validate_certs": True}
    templar = Templar(loader=DataLoader(), variables=defaults)
    requests_ca = templar.template(defaults["_vast_vms_tls_environment"])["REQUESTS_CA_BUNDLE"]
    uri_ca = templar.template(defaults["_vast_uri_ca_path"])
    assert requests_ca == uri_ca == bundle
    with pytest.raises(OSError):
        requests.adapters.HTTPAdapter().cert_verify(HTTPSConnectionPool("vms.example.test"), "https://vms.example.test", requests_ca, None)
    with pytest.raises(OSError):
        make_context(cafile=uri_ca, validate_certs=True)

    netapp = _defaults("netapp")
    monkeypatch.delenv("NETAPP_CA_BUNDLE_PATH", raising=False)
    assert Templar(loader=DataLoader(), variables=netapp).template(netapp["netapp_storage_ca_bundle_path"]) == bundle
