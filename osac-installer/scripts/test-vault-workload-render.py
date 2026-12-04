#!/usr/bin/env python3
"""Check credential and role boundaries at each workload identity rollout step."""

import subprocess
from pathlib import Path

import yaml

INSTALLER = Path(__file__).resolve().parents[1]
PLATFORM = INSTALLER / "charts/osac"
INFRA = INSTALLER / "charts/osac-infra"


def render(chart: Path, *flags: str) -> list[dict]:
    result = subprocess.run(
        ["helm", "template", "check", str(chart), "--namespace", "release", *flags],
        check=True,
        capture_output=True,
        text=True,
    )
    return [obj for obj in yaml.safe_load_all(result.stdout) if obj]


def check_platform(mode: str, grpc_mode: str = "keycloak") -> None:
    flags = [
        "-f",
        str(PLATFORM / "ci/default-values.yaml"),
        "--set",
        "global.clusterDomain=example.com",
        "--set",
        f"service.vault.authMode={mode},service.vault.prepareGrpcAuthMode={grpc_mode}",
        "--set",
        "service.vault.workloadIssuer=https://issuer.example",
    ]
    if mode == "workload":
        flags.extend(["--set-json", "service.vault.credentials=[]", "--set-string", "service.vault.keycloakClientId="])
    docs = render(PLATFORM, *flags)
    controller_account = "fulfillment-vault-controller"
    controller_accounts = [
        d["metadata"] for d in docs if d["kind"] == "ServiceAccount" and d["metadata"]["name"] == controller_account
    ]
    if mode == "keycloak":
        assert not controller_accounts
    else:
        (account,) = controller_accounts
        assert account["namespace"] == "release"
        assert account["annotations"]["osac.openshift.io/vault-lifecycle-bound-subject"] == (
            f"system:serviceaccount:release:{controller_account}"
        )
    for component, suffix in [("controller", "controller"), ("grpc-server", "grpc")]:
        name = "fulfillment-" + component
        (dep,) = [d for d in docs if d["kind"] == "Deployment" and d["metadata"]["name"] == name]
        pod = dep["spec"]["template"]["spec"]
        container = pod["containers"][0]
        args = container["command"] + container.get("args", [])
        volumes = {v["name"]: v for v in pod["volumes"]}
        workload = mode == "workload" or (mode == "prepare" and suffix == "grpc" and grpc_mode == "workload")
        assert ("vault-credentials" in volumes) != workload
        assert ("vault-identity" in volumes) == workload
        assert any(a.startswith("--vault-keycloak-client-secret-file=") for a in args) != workload
        if workload:
            sa = "fulfillment-vault-" + suffix
            assert pod["serviceAccountName"] == sa
            assert any(d["kind"] == "ServiceAccount" and d["metadata"]["name"] == sa for d in docs)
            (token,) = volumes["vault-identity"]["projected"]["sources"]
            assert token["serviceAccountToken"] == {"audience": "osac-vault", "expirationSeconds": 600, "path": "jwt"}
            (mount,) = [m for m in container["volumeMounts"] if m["name"] == "vault-identity"]
            assert mount["readOnly"] and "subPath" not in mount
            assert f"--vault-workload-token-file={mount['mountPath']}/jwt" in args
            assert not any(a.startswith("--vault-keycloak-") for a in args)
        if component == "controller":
            assert "credentials" in volumes and "idp-credentials" in volumes
            assert ("--vault-workload-namespace=release" in args) == (mode != "keycloak")


def check_bootstrap(mode: str) -> None:
    docs = render(
        INFRA,
        "--set",
        f"bundledVault.enabled=true,bundledVault.authMode={mode}",
        "--set",
        "bundledVault.workloadIssuer=https://issuer.example,osacNamespace=release",
        "--set",
        "bundledVault.keycloakIssuerUrl=https://keycloak.example",
    )
    (script,) = [
        d["data"]["init.sh"] for d in docs if d["kind"] == "ConfigMap" and d["metadata"]["name"] == "openbao-init"
    ]
    subprocess.run(["sh", "-n"], input=script, text=True, check=True)
    assert ("auth/osac-workload/role/lifecycle" in script) == (mode != "keycloak")
    assert ("auth/jwt/role/lifecycle" in script) == (mode != "workload")
    if mode != "keycloak":
        (dep,) = [d for d in docs if d["kind"] == "Deployment" and d["metadata"]["name"] == "openbao"]
        (boot,) = [c for c in dep["spec"]["template"]["spec"]["containers"] if c["name"] == "bootstrap"]
        env = {v["name"]: v.get("value") for v in boot["env"]}
        assert env["WORKLOAD_SUBJECT"] == "system:serviceaccount:release:fulfillment-vault-controller"
        assert 'bound_subject="$WORKLOAD_SUBJECT"' in script and "bound_audiences=osac-vault" in script


if __name__ == "__main__":
    for phase in ("keycloak", "prepare", "workload"):
        check_platform(phase)
        check_bootstrap(phase)
    check_platform("prepare", "workload")
    print("Vault workload identity render contracts passed")
