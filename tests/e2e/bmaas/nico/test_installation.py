"""OSAC-8771. Verify deployed NICo configuration and shared catalog access."""

from tests.e2e.bmaas.nico.setup import Offering, Site, field, requires_nico
from tests.e2e.core.grpc_client import PRIVATE_API, PUBLIC_API, GRPCClient
from tests.e2e.core.runner import env

pytestmark = requires_nico


def test_nico_installation_and_catalog(
    nico_site: Site,
    offering: Offering,
    private_grpc: GRPCClient,
    jwt_grpc_tenant1: GRPCClient,
    jwt_grpc_tenant2: GRPCClient,
) -> None:
    request = {"id": offering.type_id}
    host_type = private_grpc.call(service=f"{PRIVATE_API}.BareMetalInstanceTypes/Get", data=request)["object"]
    selector = field(host_type["spec"], "host_label_selector")
    assert field(selector, "match_labels") == {"instanceTypeId": nico_site.type_id}
    for tenant in (jwt_grpc_tenant1, jwt_grpc_tenant2):
        catalog = tenant.call(service=f"{PUBLIC_API}.BareMetalInstanceCatalogItems/Get", data={"id": offering.item_id})[
            "object"
        ]
        assert catalog["published"]
        fields = catalog["fields"]
        assert field(fields, "disk_image")["locked"]["id"] == offering.image_id
        assert field(fields, "instance_type")["locked"]["id"] == offering.type_id
        image = tenant.get_disk_image(disk_image_id=offering.image_id)["object"]["spec"]
        assert field(image, "source_type") == "SOURCE_TYPE_HTTP_URL"
        assert field(image, "source_ref") == offering.source
        assert field(image, "sha256_digest") == offering.digest
        boot = field(image, "first_boot")
        if version := env("OSAC_NICO_IGNITION_VERSION", ""):
            assert boot == {"format": "DISK_IMAGE_FIRST_BOOT_FORMAT_IGNITION", "version": version}
        else:
            assert boot == {"format": "DISK_IMAGE_FIRST_BOOT_FORMAT_CLOUD_CONFIG"}
        host_type = tenant.call(service=f"{PUBLIC_API}.BareMetalInstanceTypes/Get", data={"id": offering.type_id})[
            "object"
        ]
        assert host_type["id"] == offering.type_id
        assert field(host_type["spec"], "host_label_selector") is None
