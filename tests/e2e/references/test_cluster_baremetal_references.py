from __future__ import annotations

import logging
import re
import subprocess
from collections.abc import Generator
from typing import Any
from uuid import uuid4

import pytest

from tests.e2e.core.caas_versions import ensure_caas_disk_image_version
from tests.e2e.core.grpc_client import PRIVATE_API, PUBLIC_API, GRPCClient
from tests.e2e.core.helpers import (
    assert_grpc_field_violation,
    bmi_instance_type_for_tests,
    registered_ssh_key_secret,
    wait_for_bmi_grpc_removal,
)
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import env

logger = logging.getLogger(__name__)

_ENV_SKIP_PATTERNS = [re.compile(r"no instance type")]
_FABRIC_MANAGER_SKIP_PATTERN = re.compile(r"require a fabric manager")

# A BareMetalInstance requires at least one authentication method (ssh_key or
# user_data) at create time, otherwise the resulting host would be inaccessible.
_TEST_SSH_PUBLIC_KEY = (
    "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIG8K1ZuSC7tmzxD5LJJXwkCfStVEjzXWYCFhJaLBxWAn test@example.com"
)


def _create_cluster_or_skip(grpc: GRPCClient, *, catalog_item: str, name: str, version: str, hardware_type: str) -> str:
    try:
        response = grpc.call(
            service=f"{PUBLIC_API}.Clusters/Create",
            data={
                "object": {
                    "metadata": {"name": name},
                    "spec": {
                        "catalog_item": {"name": catalog_item, "tenant": "shared"},
                        "version": {"name": version, "tenant": "shared"},
                        "node_sets": {
                            "workers": {
                                "size": 1,
                                "bare_metal": {"instance_type": {"name": hardware_type, "tenant": "shared"}},
                            }
                        },
                    },
                }
            },
        )
        return response["object"]["id"]
    except subprocess.CalledProcessError as exc:
        output = (exc.stdout or "") + (exc.stderr or "")
        for pat in _ENV_SKIP_PATTERNS:
            if pat.search(output):
                pytest.skip(f"Cluster creation not viable in this environment: {output.strip()}")
        raise


def _create_bmi_or_skip(grpc: GRPCClient, *, data: dict[str, Any]) -> dict[str, Any]:
    try:
        return grpc.call(service=f"{PUBLIC_API}.BareMetalInstances/Create", data=data)
    except subprocess.CalledProcessError as exc:
        output = (exc.stdout or "") + (exc.stderr or "")
        if _FABRIC_MANAGER_SKIP_PATTERN.search(output):
            pytest.skip("BMI creation requires a fabric manager, which is not available in this environment")
        raise


@pytest.fixture(scope="module")
def cluster_template(private_grpc: GRPCClient) -> str:
    configured = env("OSAC_CLUSTER_TEMPLATE", "")
    if configured:
        return configured
    response: dict[str, Any] = private_grpc.call(service=f"{PRIVATE_API}.ClusterTemplates/List")
    items = response.get("items", [])
    assert items, "No ClusterTemplates found; set OSAC_CLUSTER_TEMPLATE or deploy a template"
    return items[0]["metadata"]["name"]


@pytest.fixture(scope="module")
def cluster_version(private_grpc: GRPCClient) -> str:
    return ensure_caas_disk_image_version(private_grpc)


@pytest.fixture(scope="module")
def shared_cluster_bmit(private_grpc: GRPCClient) -> Generator[str, None, None]:
    name = f"ref-worker-{uuid4().hex[:8]}"
    bmi_type_id = private_grpc.ensure_bare_metal_instance_type(name=name, tenant="shared")
    try:
        yield name
    finally:
        try:
            private_grpc.call(service=f"{PRIVATE_API}.BareMetalInstanceTypes/Delete", data={"id": bmi_type_id})
        except subprocess.CalledProcessError:
            logger.warning("Failed to cleanup shared BMIT %s", bmi_type_id)


@pytest.fixture(scope="session")
def bmi_template(private_grpc: GRPCClient) -> str:
    configured = env("OSAC_BMI_TEMPLATE", "")
    if configured:
        return configured
    response: dict[str, Any] = private_grpc.call(service=f"{PRIVATE_API}.BareMetalInstanceTemplates/List")
    items = response.get("items", [])
    assert items, "No BareMetalInstanceTemplates found; set OSAC_BMI_TEMPLATE or deploy a template"
    return items[0]["metadata"]["name"]


@pytest.fixture(scope="module")
def ref_bmi_disk_image(grpc: GRPCClient) -> Generator[str, None, None]:
    tag = uuid4().hex[:8]
    name = f"ref-bmi-di-{tag}"
    disk_image_id = grpc.create_disk_image(name=name, source_ref="oci://quay.io/osac-project/fedora-cloud-bmi:44")
    try:
        yield name
    finally:
        try:
            grpc.delete_disk_image(disk_image_id=disk_image_id)
        except subprocess.CalledProcessError:
            logger.warning("Failed to cleanup BMI disk image %s", name)


@pytest.fixture(scope="session")
def bmi_instance_type(private_grpc: GRPCClient, bmi_template: str) -> Generator[str, None, None]:
    yield from bmi_instance_type_for_tests(
        private_grpc, template_name=bmi_template, configured=env("OSAC_BMI_INSTANCE_TYPE", "").strip()
    )


class TestClusterBareMetalReferences:
    """OSAC-3110: Cluster and bare metal resource reference tests."""

    @pytest.mark.requires_caas
    def test_cluster_provisioning_chain_by_name(
        self,
        private_grpc: GRPCClient,
        grpc: GRPCClient,
        cluster_template: str,
        cluster_version: str,
        shared_cluster_bmit: str,
    ):
        tag = uuid4().hex[:8]
        cat_name = f"ref-cl-cat-{tag}"

        cat_id = private_grpc.create_cluster_catalog_item(name=cat_name, template=cluster_template, api=PRIVATE_API)
        cluster_id: str | None = None
        try:
            cat_response = grpc.get_cluster_catalog_item(catalog_item_id=cat_id)
            tmpl_ref = cat_response["object"]["template"]
            assert tmpl_ref.get("name") == cluster_template
            assert tmpl_ref.get("id"), "template.id should be auto-populated in catalog item"

            cluster_id = _create_cluster_or_skip(
                grpc,
                catalog_item=cat_name,
                name=f"ref-cl-{tag}",
                version=cluster_version,
                hardware_type=shared_cluster_bmit,
            )
            cluster = grpc.get_cluster(cluster_id=cluster_id)
            spec = cluster["object"]["spec"]
            cat_ref = spec.get("catalog_item", spec.get("catalogItem", {}))
            assert cat_ref.get("name") == cat_name
            assert cat_ref.get("id") == cat_id
        finally:
            if cluster_id:
                try:
                    grpc.call(service=f"{PUBLIC_API}.Clusters/Delete", data={"id": cluster_id})
                except subprocess.CalledProcessError:
                    logger.warning("Failed to cleanup cluster %s", cluster_id)
            try:
                private_grpc.delete_cluster_catalog_item(catalog_item_id=cat_id, api=PRIVATE_API)
            except subprocess.CalledProcessError:
                logger.warning("Failed to cleanup cluster catalog item %s", cat_id)

    @pytest.mark.requires_bmaas
    def test_baremetal_instance_chain_by_name(
        self,
        private_grpc: GRPCClient,
        grpc: GRPCClient,
        jwt_cli_user: OsacCLI,
        bmi_template: str,
        bmi_instance_type: str,
        ref_bmi_disk_image: str,
    ):
        tag = uuid4().hex[:8]
        cat_name = f"ref-bmi-cat-{tag}"

        cat_id = private_grpc.create_baremetal_instance_catalog_item(
            name=cat_name, title=cat_name, description="Reference test", template=bmi_template, api=PRIVATE_API
        )
        bmi_id: str | None = None
        try:
            with registered_ssh_key_secret(jwt_cli_user, _TEST_SSH_PUBLIC_KEY, f"e2e-ref-bmi-key-{tag}") as key_name:
                try:
                    cat_response: dict[str, Any] = private_grpc.call(
                        service=f"{PRIVATE_API}.BareMetalInstanceCatalogItems/Get", data={"id": cat_id}
                    )
                    tmpl_ref = cat_response["object"]["template"]
                    assert tmpl_ref.get("name") == bmi_template
                    assert tmpl_ref.get("id"), "template.id should be auto-populated in BMI catalog item"

                    bmi_response: dict[str, Any] = _create_bmi_or_skip(
                        grpc,
                        data={
                            "object": {
                                "metadata": {"name": f"ref-bmi-{tag}"},
                                "spec": {
                                    "catalog_item": {"name": cat_name, "tenant": "shared"},
                                    "instance_type": {"name": bmi_instance_type, "tenant": "shared"},
                                    "disk_image": {"name": ref_bmi_disk_image},
                                    "ssh_key": {"name": key_name},
                                },
                            }
                        },
                    )
                    bmi_id = bmi_response["object"]["id"]
                    spec = bmi_response["object"]["spec"]
                    cat_ref = spec.get("catalog_item", spec.get("catalogItem", {}))
                    assert cat_ref.get("name") == cat_name
                    assert cat_ref.get("id") == cat_id
                    instance_type_ref = spec.get("instance_type", spec.get("instanceType", {}))
                    assert instance_type_ref.get("name") == bmi_instance_type
                    ssh_key_ref = spec.get("ssh_key", spec.get("sshKey", {}))
                    assert ssh_key_ref.get("name") == key_name
                    assert ssh_key_ref.get("id"), "the reference must be canonicalized to the Secret ID"
                finally:
                    if bmi_id:
                        try:
                            grpc.delete_baremetal_instance(bmi_id=bmi_id)
                            wait_for_bmi_grpc_removal(grpc=grpc, uuid=bmi_id)
                        except subprocess.CalledProcessError:
                            logger.warning("Failed to cleanup BMI %s", bmi_id)
        finally:
            try:
                private_grpc.delete_baremetal_instance_catalog_item(item_id=cat_id, api=PRIVATE_API)
            except subprocess.CalledProcessError:
                logger.warning("Failed to cleanup BMI catalog item %s", cat_id)

    @pytest.mark.requires_caas
    def test_cross_tenant_cluster_template_reference(
        self,
        private_grpc: GRPCClient,
        jwt_grpc_tenant1: GRPCClient,
        cluster_template: str,
        cluster_version: str,
        shared_cluster_bmit: str,
    ):
        tag = uuid4().hex[:8]
        cat_name = f"ref-xt-cl-cat-{tag}"

        cat_id = private_grpc.create_cluster_catalog_item(name=cat_name, template=cluster_template, api=PRIVATE_API)
        cluster_id: str | None = None
        try:
            cluster_id = _create_cluster_or_skip(
                jwt_grpc_tenant1,
                catalog_item=cat_name,
                name=f"ref-xt-cl-{tag}",
                version=cluster_version,
                hardware_type=shared_cluster_bmit,
            )
            cluster = jwt_grpc_tenant1.get_cluster(cluster_id=cluster_id)
            spec = cluster["object"]["spec"]
            cat_ref = spec.get("catalog_item", spec.get("catalogItem", {}))
            assert cat_ref.get("name") == cat_name
            assert cat_ref.get("id") == cat_id
        finally:
            if cluster_id:
                try:
                    jwt_grpc_tenant1.call(service=f"{PUBLIC_API}.Clusters/Delete", data={"id": cluster_id})
                except subprocess.CalledProcessError:
                    logger.warning("Failed to cleanup cross-tenant cluster %s", cluster_id)
            try:
                private_grpc.delete_cluster_catalog_item(catalog_item_id=cat_id, api=PRIVATE_API)
            except subprocess.CalledProcessError:
                logger.warning("Failed to cleanup cross-tenant catalog item %s", cat_id)

    @pytest.mark.requires_caas
    def test_non_shared_hardware_type_creation_is_rejected(self, private_grpc: GRPCClient):
        bmit_id: str | None = None
        try:
            with pytest.raises(subprocess.CalledProcessError) as exc_info:
                bmit_id = private_grpc.create_bare_metal_instance_type(
                    name=f"ref-tenant2-worker-{uuid4().hex[:8]}", tenant="tenant2"
                )
            assert_grpc_field_violation(exc_info, field_path="metadata.tenant")
        finally:
            if bmit_id:
                private_grpc.call(service=f"{PRIVATE_API}.BareMetalInstanceTypes/Delete", data={"id": bmit_id})

    @pytest.mark.requires_caas
    def test_unknown_shared_hardware_type_is_not_selectable_for_caas(
        self, jwt_grpc_tenant1: GRPCClient, cluster_template: str, cluster_version: str
    ):
        tag = uuid4().hex[:8]
        type_name = f"ref-missing-worker-{tag}"
        cluster_id: str | None = None
        try:
            # A direct tenant request must resolve hardware in shared; a missing type is invalid.
            with pytest.raises(subprocess.CalledProcessError) as exc_info:
                response = jwt_grpc_tenant1.call(
                    service=f"{PUBLIC_API}.Clusters/Create",
                    data={
                        "object": {
                            "metadata": {"name": f"ref-tenant2-cl-{tag}"},
                            "spec": {
                                "template": {"name": cluster_template, "tenant": "shared"},
                                "version": {"name": cluster_version, "tenant": "shared"},
                                "node_sets": {
                                    "workers": {
                                        "size": 1,
                                        "bare_metal": {"instance_type": {"name": type_name, "tenant": "shared"}},
                                    }
                                },
                            },
                        }
                    },
                )
                cluster_id = response["object"]["id"]
            assert_grpc_field_violation(
                exc_info, field_path='object.spec.node_sets["workers"].bare_metal.instance_type'
            )
        finally:
            if cluster_id:
                jwt_grpc_tenant1.call(service=f"{PUBLIC_API}.Clusters/Delete", data={"id": cluster_id})

    @pytest.mark.requires_caas
    def test_invalid_cluster_template_name_returns_error(self, private_grpc: GRPCClient):
        tag = uuid4().hex[:8]
        with pytest.raises(subprocess.CalledProcessError) as exc_info:
            private_grpc.create_cluster_catalog_item(
                name=f"ref-bad-cat-{tag}", template="nonexistent-template", api=PRIVATE_API
            )
        assert_grpc_field_violation(exc_info, field_path="template")
