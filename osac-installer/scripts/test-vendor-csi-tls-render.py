#!/usr/bin/env python3
"""Check the rendered VAST NFS CSI transport and certificate sources."""

from __future__ import annotations

import pathlib
import subprocess

import yaml

ROOT = pathlib.Path(__file__).resolve().parents[2]
BACKENDS = ROOT / "osac-csi-driver/charts/csi-backends"
OPERATOR = ROOT / "osac-operator/charts/operator"
BLOCK = "vast-csi-controller"
NFS = "vast-csi-controller-nfs"
NFS_CLIENT_LABEL = "osac.openshift.io/vast-nfs-client"


def render(chart: pathlib.Path, *values: str) -> list[dict]:
    command = ["helm", "template", "osac-vendor-test", str(chart), "--namespace", "osac-test"]
    for value in values:
        flag = "--set" if value.endswith(("=true", "=false", "=null")) else "--set-string"
        command.extend((flag, value))
    output = subprocess.run(command, check=True, capture_output=True, text=True).stdout
    return [resource for resource in yaml.safe_load_all(output) if resource]


def resource(manifests: list[dict], kind: str, name: str) -> dict:
    matches = [r for r in manifests if r["kind"] == kind and r["metadata"]["name"] == name]
    assert len(matches) == 1, f"expected one {kind}/{name}, got {len(matches)}"
    return matches[0]


def check_vast_ca_bundle() -> None:
    """Both controllers get the bundle in the only file the VAST driver trusts."""
    values = ("vast.enabled=true", "vast.protocols.block.enabled=true", "vast.protocols.nfs.enabled=true")
    manifests = render(
        BACKENDS, *values,
        "vast.config.caBundle.configMap=vms-ca", "vast.config.caBundle.key=bundle.pem",
    )
    for name in (BLOCK, NFS):
        pod = resource(manifests, "Deployment", name)["spec"]["template"]["spec"]
        vendor = next(c for c in pod["containers"] if c["name"] == "vast-csi")
        assert {"name": "vms-ca-bundle", "mountPath": "/etc/ssl/certs", "readOnly": True} in vendor["volumeMounts"]
        assert {
            "name": "vms-ca-bundle",
            "configMap": {"name": "vms-ca", "items": [{"key": "bundle.pem", "path": "ca-certificates.crt"}]},
        } in pod["volumes"]

    without = render(BACKENDS, *values)
    for name in (BLOCK, NFS):
        pod = resource(without, "Deployment", name)["spec"]["template"]["spec"]
        assert "vms-ca-bundle" not in {volume["name"] for volume in pod.get("volumes") or []}
    assert render(BACKENDS, *values, "vast.config.caBundle=null") == without


def check_vendor() -> None:
    assert not render(BACKENDS, "vast.protocols.nfs.enabled=true")
    block_values = (
        "vast.enabled=true", "vast.protocols.block.enabled=true",
        "vast.config.credentialsSecret=block-test-credentials",
    )
    block_only = render(BACKENDS, *block_values)
    block = resource(block_only, "Deployment", BLOCK)
    block_service = resource(block_only, "Service", BLOCK)
    block_pod = block["spec"]["template"]["spec"]
    assert [c["name"] for c in block_pod["containers"]] == ["vast-csi"]
    block_vendor = block_pod["containers"][0]
    assert any(mount["name"] == "vast-credentials" for mount in block_vendor["volumeMounts"])
    block_volumes = {volume["name"]: volume for volume in block_pod["volumes"]}
    assert block_volumes["vast-credentials"]["secret"]["secretName"] == "block-test-credentials"
    assert "X_CSI_DISABLE_USAGE_STATS" not in {env["name"] for env in block_vendor["env"]}
    assert not any(r["metadata"]["name"].startswith(NFS) for r in block_only)

    mixed = render(BACKENDS, *block_values, "vast.protocols.nfs.enabled=true")
    assert resource(mixed, "Deployment", BLOCK) == block
    assert resource(mixed, "Service", BLOCK) == block_service
    nfs = resource(mixed, "Deployment", NFS)
    service = resource(mixed, "Service", NFS)
    policy = resource(mixed, "NetworkPolicy", NFS)
    assert policy["metadata"]["namespace"] == service["metadata"]["namespace"]
    assert policy["spec"] == {
        "podSelector": {"matchLabels": service["spec"]["selector"]},
        "policyTypes": ["Ingress"],
        "ingress": [{
            "from": [{
                "namespaceSelector": {"matchLabels": {"kubernetes.io/metadata.name": "osac"}},
                "podSelector": {"matchLabels": {NFS_CLIENT_LABEL: "true"}},
            }],
            "ports": [{"port": service["spec"]["ports"][0]["targetPort"], "protocol": "TCP"}],
        }],
    }
    serving_cert_annotation = "service.beta.openshift.io/serving-cert-secret-name"
    assert service["metadata"]["annotations"][serving_cert_annotation] == NFS + "-tls"
    assert service["spec"]["ports"] == [
        {"name": "csi-grpc-tls", "port": 50051, "targetPort": "csi-grpc-tls", "protocol": "TCP"}
    ]
    pod = nfs["spec"]["template"]["spec"]
    containers = {c["name"]: c for c in pod["containers"]}
    assert set(containers) == {"vast-csi", "haproxy"}
    vendor = containers["vast-csi"]
    assert not vendor.get("ports")
    upstream = "tcp://127.0.0.1:50052"
    assert {"name": "CSI_ENDPOINT", "value": upstream} in vendor["env"]
    assert {"name": "X_CSI_DISABLE_USAGE_STATS", "value": "true"} in vendor["env"]
    vendor_mounts = {mount["name"] for mount in vendor.get("volumeMounts", [])}
    assert not {"csi-serving-cert", "vast-credentials"} & vendor_mounts
    assert "vast-credentials" not in {volume["name"] for volume in pod["volumes"]}
    haproxy = containers["haproxy"]
    assert haproxy["image"] == "registry.access.redhat.com/hi/haproxy:3.0.32-1796945064"
    assert haproxy["ports"] == [{"name": "csi-grpc-tls", "containerPort": 8443, "protocol": "TCP"}]
    assert haproxy["securityContext"]["readOnlyRootFilesystem"]
    mounts = {mount["name"]: mount for mount in haproxy["volumeMounts"]}
    assert mounts["csi-serving-cert"] == {
        "name": "csi-serving-cert", "mountPath": "/etc/haproxy/tls", "readOnly": True,
    }
    assert mounts["csi-haproxy-runtime"]["mountPath"] == "/run/haproxy"
    assert "csi-haproxy-runtime" not in {m["name"] for m in vendor.get("volumeMounts", [])}
    assert not pod["automountServiceAccountToken"]

    config = resource(mixed, "ConfigMap", NFS + "-haproxy")["data"]
    assert "rotate-cert.lua" in config
    assert nfs["spec"]["template"]["metadata"]["annotations"]["checksum/haproxy-config"]

    nfs_only = render(
        BACKENDS,
        "vast.enabled=true",
        "vast.protocols.block.enabled=false",
        "vast.protocols.nfs.enabled=true",
        "vast.protocols.nfs.tls.existingSecret=external-csi-cert",
        "vast.protocols.nfs.networkPolicy.operatorNamespace=osac-test",
    )
    assert not any(r["kind"] in ("Deployment", "Service") and r["metadata"]["name"] == BLOCK for r in nfs_only)
    assert serving_cert_annotation not in resource(nfs_only, "Service", NFS)["metadata"].get("annotations", {})
    volumes = resource(nfs_only, "Deployment", NFS)["spec"]["template"]["spec"]["volumes"]
    assert next(v["secret"]["secretName"] for v in volumes if v["name"] == "csi-serving-cert") == "external-csi-cert"
    peer = resource(nfs_only, "NetworkPolicy", NFS)["spec"]["ingress"][0]["from"][0]
    assert peer["namespaceSelector"]["matchLabels"] == {"kubernetes.io/metadata.name": "osac-test"}

    try:
        render(BACKENDS, *block_values, "vast.config.plugin=csi")
    except subprocess.CalledProcessError as error:
        assert "vast.protocols.nfs.enabled=true" in error.stderr
        assert "vendorControllers.vast/nfs" in error.stderr
    else:
        raise AssertionError("legacy VAST NFS plugin must fail with migration instructions")
    legacy_nfs = render(
        BACKENDS, *block_values, "vast.protocols.nfs.enabled=true",
        "vast.protocols.nfs.tls=null", "vast.protocols.nfs.haproxy=null",
    )
    assert legacy_nfs == mixed


def check_operator() -> None:
    route = "vendorControllers.vast/nfs=vast-csi-controller-nfs.osac-csi-backends.svc:50051"
    block_route = "vendorControllers.vast=vast-csi-controller.osac-csi-backends.svc:50051"
    deployment_name = "osac-vendor-test-osac-operator"
    ca_name = deployment_name + "-vendor-csi-ca"
    ca_annotation = "service.beta.openshift.io/inject-cabundle"
    volume_name = "vendor-csi-ca"

    def pod_spec(manifests: list[dict]) -> dict:
        return resource(manifests, "Deployment", deployment_name)["spec"]["template"]["spec"]

    block_only = render(OPERATOR, block_route)
    assert not any(r["metadata"]["name"] == ca_name for r in block_only)
    assert not any(v["name"] == volume_name for v in pod_spec(block_only)["volumes"])
    assert NFS_CLIENT_LABEL not in resource(block_only, "Deployment", deployment_name)["spec"]["template"]["metadata"]["labels"]

    default = render(OPERATOR, route, block_route)
    deployment = resource(default, "Deployment", deployment_name)
    assert deployment["spec"]["template"]["metadata"]["labels"][NFS_CLIENT_LABEL] == "true"
    ca = resource(default, "ConfigMap", ca_name)
    assert ca["metadata"]["namespace"] == "osac-test"
    assert ca["metadata"]["annotations"][ca_annotation] == "true"
    pod = pod_spec(default)
    manager = next(c for c in pod["containers"] if c["name"] == "manager")
    assert {
        "name": "OSAC_VENDOR_CSI_CA_FILE",
        "value": "/etc/vendor-csi-ca/ca.crt",
    } in manager["env"]
    mount = next(m for m in manager["volumeMounts"] if m["name"] == volume_name)
    assert mount == {"name": volume_name, "mountPath": "/etc/vendor-csi-ca", "readOnly": True}
    config_map = next(v["configMap"] for v in pod["volumes"] if v["name"] == volume_name)
    assert config_map == {
        "name": ca_name,
        "optional": True,
        "items": [{"key": "service-ca.crt", "path": "ca.crt"}],
    }

    default_route = render(OPERATOR, "csiInstall.enabled=true")
    deployment = resource(default_route, "Deployment", deployment_name)
    assert deployment["spec"]["template"]["metadata"]["labels"][NFS_CLIENT_LABEL] == "true"
    manager = next(c for c in pod_spec(default_route)["containers"] if c["name"] == "manager")
    assert {
        "name": "OSAC_VENDOR_CONTROLLERS",
        "value": "vast/nfs=vast-csi-controller-nfs.osac-csi-backends.svc:50051",
    } in manager["env"]
    assert {
        "name": "OSAC_VENDOR_CSI_CA_FILE",
        "value": "/etc/vendor-csi-ca/ca.crt",
    } in manager["env"]
    assert any(r["kind"] == "ConfigMap" and r["metadata"]["name"] == ca_name for r in default_route)
    assert any(m["name"] == volume_name for m in manager["volumeMounts"])

    supplied = render(
        OPERATOR,
        route,
        "vendorCSI.tls.caBundle.configMap=external-vendor-ca",
        "vendorCSI.tls.caBundle.key=bundle.pem",
    )
    assert not any(r["metadata"]["name"] == ca_name for r in supplied)
    config_map = next(v["configMap"] for v in pod_spec(supplied)["volumes"] if v["name"] == volume_name)
    assert config_map == {
        "name": "external-vendor-ca",
        "optional": True,
        "items": [{"key": "bundle.pem", "path": "ca.crt"}],
    }
    for missing in ("vendorCSI=null", "vendorCSI.tls=null", "vendorCSI.tls.caBundle=null"):
        assert render(OPERATOR, block_route, missing) == block_only
        assert render(OPERATOR, route, block_route, missing) == default


if __name__ == "__main__":
    check_vendor()
    check_vast_ca_bundle()
    check_operator()
