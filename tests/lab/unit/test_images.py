from __future__ import annotations

import json

import pytest

from tests.lab import REPO_ROOT
from tests.lab.__main__ import main
from tests.lab.images import image_values, load_components, split_image


def test_every_component_file_exists():
    for c in load_components():
        assert (REPO_ROOT / str(c["containerfile"])).is_file(), c["var"]


def test_component_keys_and_vars_are_mapped():
    keys = {"var", "image_key", "containerfile", "context", "build_type", "build_by_default", "required_for_branch"}
    for c in load_components():
        assert set(c) == keys
        image_values({str(c["var"]): "quay.io/x/y:1"})  # no ValueError


def test_required_components():
    assert {c["var"] for c in load_components() if c["required_for_branch"]} == {
        "fulfillment_service_image",
        "osac_operator_image",
        "osac_aap_image",
    }


@pytest.mark.parametrize(
    "image,expected",
    [
        ("quay.io/osac/svc:on-pr-abc", ("quay.io/osac/svc", "on-pr-abc")),
        ("localhost/component-0:123", ("localhost/component-0", "123")),
        ("localhost:5000/osac/svc", ("localhost:5000/osac/svc", "latest")),
        ("localhost:5000/osac/svc:v1", ("localhost:5000/osac/svc", "v1")),
        ("quay.io/osac/svc", ("quay.io/osac/svc", "latest")),
    ],
)
def test_split_image(image: str, expected: tuple[str, str]):
    assert split_image(image) == expected


def test_local_images_are_not_pulled():
    v = image_values(
        {"fulfillment_service_image": "localhost/component-0:9", "osac_aap_image": "localhost/component-2:9"}
    )
    assert v["service"]["images"]["service"] == {  # type: ignore[index]
        "repository": "localhost/component-0",
        "tag": "9",
        "pullPolicy": "IfNotPresent",
    }
    assert v["dbMigrate"] == {"image": "localhost/component-0:9"}
    assert v["aap"] == {
        "bootstrap": {"image": "localhost/component-2:9"},
        "configAsCode": {"eeImage": "localhost/component-2:9", "eeImagePull": "missing"},
    }


def test_registry_images_always_pull():
    v = image_values({"osac_operator_image": "quay.io/x/op:1"})
    assert v["operator"]["image"]["pullPolicy"] == "Always"  # type: ignore[index]


def test_registry_aap_image_keeps_pull_default():
    assert "eeImagePull" not in image_values({"osac_aap_image": "quay.io/x/ee:1"})["aap"]["configAsCode"]  # type: ignore[index]


def test_metering_images_merge():
    v = image_values({"metering_service_image": "q/m:1", "metering_echo_adapter_image": "q/e:2"})
    assert v["metering"]["image"]["tag"] == "1"  # type: ignore[index]
    assert v["metering"]["echoAdapter"]["image"]["tag"] == "2"  # type: ignore[index]


def test_bmf_image():
    assert image_values({"bmf_operator_image": "q/b:4"})["bmf"]["image"]["tag"] == "4"  # type: ignore[index]


def test_empty_values_are_ignored():
    assert image_values({"osac_ui_image": ""}) == {}


def test_unknown_var_is_rejected():
    with pytest.raises(ValueError, match="nope_image"):
        image_values({"nope_image": "q/x:1"})


def test_image_values_command(capsys: pytest.CaptureFixture[str]):
    assert main(["image-values", "--images-json", '{"osac_ui_image": "q/ui:3"}']) == 0
    assert json.loads(capsys.readouterr().out) == {"ui": {"images": {"ui": "q/ui:3"}}}


@pytest.mark.parametrize("payload", ['{"x": "y"}', "not json", "[1]"])
def test_image_values_command_rejects_bad_input(payload: str, capsys: pytest.CaptureFixture[str]):
    assert main(["image-values", "--images-json", payload]) == 2
    assert capsys.readouterr().err
