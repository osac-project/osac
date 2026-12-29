"""Contract tests for the conformance configuration loader."""

from __future__ import annotations

from collections.abc import Callable
from dataclasses import replace
from pathlib import Path

import pytest
import yaml

from tests.conformance.cli import redactor_for_config
from tests.conformance.config import Config, load_config
from tests.conformance.errors import ConfigError

_REDACTION_MARKER_D = "redaction-marker-d"
_REDACTION_MARKER_B = "redaction-marker-b"
_REDACTION_MARKER_C = "redaction-marker-c"
_REDACTION_MARKER_E = "redaction-marker-e"
_REDACTION_MARKER_F = "redaction-marker-f"
_REDACTION_MARKER_G = "redaction-marker-g"


def _write(path: Path, data: dict[str, object]) -> Path:
    path.write_text(yaml.safe_dump(data, sort_keys=False))
    return path


def _valid_data() -> dict[str, object]:
    return {
        "profiles": ["vm", "netris"],
        "target": {
            "namespace": "osac-devel",
            "kubeconfig": "/config/target-hub.kubeconfig",
            "apiURL": "https://fulfillment.example.test",
            "publicApiURL": "https://fulfillment-api.example.test",
            "tokenFile": "/config/target-token",
        },
    }


def test_loads_common_keys(tmp_path: Path) -> None:
    cfg = load_config(_write(tmp_path / "conformance.yaml", _valid_data()))

    assert cfg.profiles == ("vm", "netris")
    assert cfg.target_namespace == "osac-devel"
    assert cfg.target_api_url == "https://fulfillment.example.test"
    assert cfg.target_public_api_url == "https://fulfillment-api.example.test"
    assert cfg.target_kubeconfig == Path("/config/target-hub.kubeconfig")


def test_public_api_url_defaults_to_api_url_for_other_profiles(tmp_path: Path) -> None:
    data = _valid_data()
    data["profiles"] = ["netris"]
    del data["target"]["publicApiURL"]

    cfg = load_config(_write(tmp_path / "conformance.yaml", data))

    assert cfg.target_public_api_url == cfg.target_api_url


@pytest.mark.parametrize("profile", ["vm", "baremetal", "networking"])
def test_public_api_url_is_required_for_networking_profiles(tmp_path: Path, profile: str) -> None:
    data = _valid_data()
    data["profiles"] = [profile]
    del data["target"]["publicApiURL"]

    with pytest.raises(ConfigError) as exc:
        load_config(_write(tmp_path / "conformance.yaml", data))

    assert "target.publicApiURL is required" in "\n".join(exc.value.checks)


def test_target_namespace_defaults_to_osac(tmp_path: Path) -> None:
    data = _valid_data()
    del data["target"]["namespace"]  # type: ignore[index]

    cfg = load_config(_write(tmp_path / "conformance.yaml", data))

    assert cfg.target_namespace == "osac"


def test_public_token_file_is_optional(tmp_path: Path) -> None:
    cfg = load_config(_write(tmp_path / "conformance.yaml", _valid_data()))

    assert cfg.target_public_token_file is None


def test_public_token_file_is_loaded(tmp_path: Path) -> None:
    data = _valid_data()
    data["target"]["publicTokenFile"] = "/config/public-token"  # type: ignore[index]

    cfg = load_config(_write(tmp_path / "conformance.yaml", data))

    assert cfg.target_public_token_file == Path("/config/public-token")


def test_tenant2_token_file_is_optional(tmp_path: Path) -> None:
    cfg = load_config(_write(tmp_path / "conformance.yaml", _valid_data()))

    assert cfg.target_tenant2_token_file is None


def test_tenant2_token_file_is_loaded(tmp_path: Path) -> None:
    data = _valid_data()
    data["target"]["tenant2TokenFile"] = "/config/tenant2-token"  # type: ignore[index]

    cfg = load_config(_write(tmp_path / "conformance.yaml", data))

    assert cfg.target_tenant2_token_file == Path("/config/tenant2-token")


def test_tenant2_token_file_must_differ_from_public_token_file(tmp_path: Path) -> None:
    data = _valid_data()
    data["target"]["publicTokenFile"] = "/config/public-token"  # type: ignore[index]
    data["target"]["tenant2TokenFile"] = "/config/public-token"  # type: ignore[index]

    with pytest.raises(ConfigError) as exc:
        load_config(_write(tmp_path / "conformance.yaml", data))

    assert "two distinct identities" in "\n".join(exc.value.checks)


def test_public_token_file_must_differ_from_private_token_file(tmp_path: Path) -> None:
    data = _valid_data()
    data["target"]["tokenFile"] = "/config/shared-token"  # type: ignore[index]
    data["target"]["publicTokenFile"] = "/config/shared-token"  # type: ignore[index]

    with pytest.raises(ConfigError) as exc:
        load_config(_write(tmp_path / "conformance.yaml", data))

    assert "two distinct identities" in "\n".join(exc.value.checks)


def test_token_files_with_the_same_contents_are_rejected(tmp_path: Path) -> None:
    public_token = tmp_path / "public-token"
    tenant2_token = tmp_path / "tenant2-token"
    public_token.write_text("same-token")
    tenant2_token.write_text("same-token")
    data = _valid_data()
    data["target"]["publicTokenFile"] = str(public_token)  # type: ignore[index]
    data["target"]["tenant2TokenFile"] = str(tenant2_token)  # type: ignore[index]

    with pytest.raises(ConfigError) as exc:
        load_config(_write(tmp_path / "conformance.yaml", data))

    assert "must not repeat the token" in "\n".join(exc.value.checks)


def test_environment_entries_are_loaded(tmp_path: Path) -> None:
    data = _valid_data()
    data["environment"] = {"OSAC_VM_KUBECONFIG": "/config/vm.kubeconfig", "OSAC_JWT_PASSWORD": "secret"}

    cfg = load_config(_write(tmp_path / "conformance.yaml", data))

    assert cfg.environment == {"OSAC_VM_KUBECONFIG": "/config/vm.kubeconfig", "OSAC_JWT_PASSWORD": "secret"}


def test_environment_defaults_to_empty(tmp_path: Path) -> None:
    cfg = load_config(_write(tmp_path / "conformance.yaml", _valid_data()))

    assert cfg.environment == {}


@pytest.mark.parametrize(
    ("environment", "message"),
    [
        ({"OSAC_CONFORMANCE_CONFIG": "/tmp/other"}, "internal variable"),
        ({"KUBECONFIG": "/tmp/other"}, "set target.kubeconfig instead"),
        ({"OSAC_NAMESPACE": "other"}, "set target.namespace instead"),
        ({"OSAC_FULFILLMENT_ADDRESS": "other:443"}, "set target.publicApiURL instead"),
        ({"OSAC_FULFILLMENT_PRIVATE_ADDRESS": "other:443"}, "set target.apiURL instead"),
        ({"1BAD": "x"}, "valid environment variable names"),
        ({"OSAC_FLAG": 1}, "must be a string"),
        (["OSAC_FLAG"], "must be a mapping"),
    ],
    ids=[
        "internal",
        "kubeconfig",
        "namespace",
        "public-address",
        "private-address",
        "invalid-name",
        "non-string",
        "not-mapping",
    ],
)
def test_environment_validation(tmp_path: Path, environment: object, message: str) -> None:
    data = _valid_data()
    data["environment"] = environment

    with pytest.raises(ConfigError) as exc:
        load_config(_write(tmp_path / "conformance.yaml", data))

    assert message in "\n".join(exc.value.checks)


def test_profiles_are_deduplicated(tmp_path: Path) -> None:
    data = _valid_data()
    data["profiles"] = ["generic", "vm", "generic"]

    cfg = load_config(_write(tmp_path / "conformance.yaml", data))

    assert cfg.profiles == ("generic", "vm")


def _add_unknown_top_level_keys(data: dict[str, object]) -> None:
    data["frobnicate"] = {}
    data["timeouts"] = {"delete": "30m"}


def _add_unknown_target_keys(data: dict[str, object]) -> None:
    data["target"]["caFile"] = "/config/api-ca.pem"  # type: ignore[index]
    data["target"]["aap"] = {"url": "https://aap.example.test", "tokenFile": "/config/aap-token"}  # type: ignore[index]


@pytest.mark.parametrize("mutate", [_add_unknown_top_level_keys, _add_unknown_target_keys], ids=["top-level", "target"])
def test_unknown_keys_are_ignored(tmp_path: Path, mutate: Callable[[dict[str, object]], None]) -> None:
    baseline = load_config(_write(tmp_path / "baseline.yaml", _valid_data()))
    data = _valid_data()
    mutate(data)
    loaded = load_config(_write(tmp_path / "conformance.yaml", data))

    # Only the config file path differs, so every parsed field must match the
    # baseline: the unknown keys were dropped, not partially interpreted.
    assert replace(loaded, path=baseline.path) == baseline


def test_missing_required_target_key_is_a_config_error(tmp_path: Path) -> None:
    data = _valid_data()
    del data["target"]["apiURL"]  # type: ignore[index]

    with pytest.raises(ConfigError) as exc:
        load_config(_write(tmp_path / "conformance.yaml", data))

    assert "target.apiURL" in "\n".join(exc.value.checks)


def test_profiles_must_be_a_list_of_strings(tmp_path: Path) -> None:
    data = _valid_data()
    data["profiles"] = "vm"

    with pytest.raises(ConfigError) as exc:
        load_config(_write(tmp_path / "conformance.yaml", data))

    assert "profiles" in "\n".join(exc.value.checks)


def test_missing_config_file_is_a_config_error(tmp_path: Path) -> None:
    with pytest.raises(ConfigError) as exc:
        load_config(tmp_path / "missing.yaml")

    assert "missing.yaml" in "\n".join(exc.value.checks)


def test_redactor_covers_api_and_kubeconfig_credentials(tmp_path: Path) -> None:
    token = tmp_path / "token"
    token.write_text(_REDACTION_MARKER_D)
    hub = tmp_path / "hub.kubeconfig"
    hub.write_text(
        yaml.safe_dump(
            {
                "users": [{"user": {"token": _REDACTION_MARKER_D, "password": _REDACTION_MARKER_B}}],
                "clusters": [{"cluster": {"server": "https://api.hub.example.test"}}],
            }
        )
    )
    public_token = tmp_path / "public-token"
    public_token.write_text(_REDACTION_MARKER_C)
    tenant2_token = tmp_path / "tenant2-token"
    tenant2_token.write_text(_REDACTION_MARKER_F)

    config = Config(
        path=tmp_path / "conformance.yaml",
        profiles=("generic",),
        target_namespace="osac",
        target_kubeconfig=hub,
        target_api_url="https://api.target.example.test",
        target_public_api_url="https://public.target.example.test",
        target_token_file=token,
        target_public_token_file=public_token,
        target_tenant2_token_file=tenant2_token,
        environment={},
    )

    text = redactor_for_config(config).text(
        f"{_REDACTION_MARKER_D} {_REDACTION_MARKER_B} {_REDACTION_MARKER_C} {_REDACTION_MARKER_F} "
        "api.hub.example.test api.target.example.test public.target.example.test"
    )

    assert _REDACTION_MARKER_D not in text
    assert _REDACTION_MARKER_B not in text
    assert _REDACTION_MARKER_C not in text
    assert _REDACTION_MARKER_F not in text
    assert "api.hub.example.test" not in text
    assert "api.target.example.test" not in text
    assert "public.target.example.test" not in text


def test_redactor_covers_environment_secrets(tmp_path: Path) -> None:
    config = Config(
        path=tmp_path / "conformance.yaml",
        profiles=("generic",),
        target_namespace="osac",
        target_kubeconfig=tmp_path / "hub.kubeconfig",
        target_api_url="https://api.target.example.test",
        target_token_file=tmp_path / "token",
        target_public_token_file=None,
        target_tenant2_token_file=None,
        environment={
            "OSAC_JWT_PASSWORD": _REDACTION_MARKER_D,
            "OSAC_API_KEY": _REDACTION_MARKER_E,
            "DOCKER_AUTH_CONFIG": _REDACTION_MARKER_G,
            "OSAC_KEYCLOAK_URL": "https://keycloak.example.test",
            "OSAC_NAMESPACE": "osac",
        },
    )

    text = redactor_for_config(config).text(
        f"{_REDACTION_MARKER_D} {_REDACTION_MARKER_E} {_REDACTION_MARKER_G} https://keycloak.example.test osac"
    )
    tokens = text.split()

    assert _REDACTION_MARKER_D not in tokens
    assert _REDACTION_MARKER_E not in tokens
    assert _REDACTION_MARKER_G not in tokens
    # Compare exact tokens: CodeQL treats a URL substring check as an unsafe
    # sanitization guard, even when the check only asserts a value survived.
    assert tokens.count("https://keycloak.example.test") == 1
    assert tokens.count("osac") == 1


def test_redactor_ignores_undecodable_token_files(tmp_path: Path) -> None:
    token = tmp_path / "token"
    token.write_bytes(b"\xff\xfe\x00")

    config = Config(
        path=tmp_path / "conformance.yaml",
        profiles=("generic",),
        target_namespace="osac",
        target_kubeconfig=tmp_path / "hub.kubeconfig",
        target_api_url="https://api.target.example.test",
        target_token_file=token,
        target_public_token_file=None,
        target_tenant2_token_file=None,
        environment={},
    )

    # Best-effort redaction must not replace the configuration diagnostic with
    # a UnicodeDecodeError when a token file is not valid UTF-8.
    redactor_for_config(config)


def test_configured_paths_are_canonicalized(tmp_path: Path) -> None:
    data = _valid_data()
    data["target"]["tokenFile"] = "/config/./target-token"  # type: ignore[index]
    data["target"]["publicTokenFile"] = "/config/./public-token"  # type: ignore[index]

    cfg = load_config(_write(tmp_path / "conformance.yaml", data))

    assert cfg.target_token_file == Path("/config/target-token")
    assert cfg.target_public_token_file == Path("/config/public-token")


@pytest.mark.parametrize("key", ["kubeconfig", "tokenFile", "publicTokenFile", "tenant2TokenFile"])
def test_parent_directory_traversal_is_a_config_error(tmp_path: Path, key: str) -> None:
    data = _valid_data()
    data["target"][key] = "/config/../outside/credential"  # type: ignore[index]

    with pytest.raises(ConfigError) as exc:
        load_config(_write(tmp_path / "conformance.yaml", data))

    assert f"target.{key}" in "\n".join(exc.value.checks)


@pytest.mark.parametrize("key", ["apiURL", "publicApiURL"])
@pytest.mark.parametrize("url", ["https://[", "not-a-url"])
def test_target_urls_must_parse(tmp_path: Path, key: str, url: str) -> None:
    data = _valid_data()
    data["target"][key] = url  # type: ignore[index]

    with pytest.raises(ConfigError) as exc:
        load_config(_write(tmp_path / "conformance.yaml", data))

    assert f"target.{key} must be an absolute URL with a host" in "\n".join(exc.value.checks)


def test_a_declared_release_is_ignored(tmp_path: Path) -> None:
    data = _valid_data()
    data["osacRelease"] = "9.9.9"

    cfg = load_config(_write(tmp_path / "conformance.yaml", data))

    assert not hasattr(cfg, "osac_release")


@pytest.mark.parametrize("key", ["apiURL", "publicApiURL"])
def test_target_urls_reject_an_invalid_port(tmp_path: Path, key: str) -> None:
    data = _valid_data()
    data["target"][key] = "https://fulfillment.example.test:notaport"  # type: ignore[index]

    with pytest.raises(ConfigError) as exc:
        load_config(_write(tmp_path / "conformance.yaml", data))

    assert f"target.{key} must have a valid port" in "\n".join(exc.value.checks)


@pytest.mark.parametrize("key", ["apiURL", "publicApiURL"])
@pytest.mark.parametrize("url", ["http://fulfillment.example.test", "ftp://fulfillment.example.test"])
def test_target_urls_must_use_https(tmp_path: Path, key: str, url: str) -> None:
    data = _valid_data()
    data["target"][key] = url  # type: ignore[index]

    with pytest.raises(ConfigError) as exc:
        load_config(_write(tmp_path / "conformance.yaml", data))

    assert f"target.{key} must use https" in "\n".join(exc.value.checks)
