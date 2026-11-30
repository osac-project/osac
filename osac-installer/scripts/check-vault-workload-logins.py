#!/usr/bin/env python3
"""Verify the two real TokenRequest subjects against a prepared disposable backend.

Set VAULT_TOKEN to a Vault token with read access to the parent lifecycle role.
No admin Vault token is needed. The only tokens minted are short-lived test
credentials. Do not print the Kubernetes JWTs or the returned Vault tokens.
"""

import argparse
import http.client
import json
import os
import re
import ssl
import subprocess
from urllib.parse import urlsplit


def check_logins(args: argparse.Namespace) -> None:
    url = urlsplit(args.vault_address)
    if url.scheme != "https" or not url.hostname or url.username or url.password or url.query or url.fragment:
        raise ValueError("vault-address must be an HTTPS URL without credentials, query or fragment")
    for segment in [*args.parent.split("/"), args.tenant]:
        if not re.fullmatch(r"[\w-]+(?:\.[\w-]+)*", segment, flags=re.ASCII):
            raise ValueError("invalid Vault namespace")
    tls = ssl.create_default_context(cafile=args.ca_file)
    auth_path = url.path.rstrip("/") + "/v1/auth/osac-workload"

    def check_parent_subject(expected: str) -> None:
        role_token = os.environ.get("VAULT_TOKEN")
        if not role_token:
            raise RuntimeError("set VAULT_TOKEN to a token with read access to the parent lifecycle role")
        conn = http.client.HTTPSConnection(url.hostname, port=url.port, timeout=15, context=tls)
        try:
            conn.request(
                "GET",
                auth_path + "/role/lifecycle",
                headers={"X-Vault-Namespace": args.parent, "X-Vault-Token": role_token},
            )
            response = conn.getresponse()
            if response.status != 200:
                raise RuntimeError(f"could not read parent lifecycle role in {args.parent!r} (HTTP {response.status})")
            subject = json.loads(response.read(1 << 20))["data"].get("bound_subject")
            if subject != expected:
                raise RuntimeError(
                    f"parent lifecycle role in {args.parent!r}: bound_subject mismatch "
                    f"(expected {expected!r}, got {subject!r}). "
                    "Check that osacNamespace in the infra values matches the platform release namespace."
                )
            print("PASS parent lifecycle role bound_subject")
        finally:
            conn.close()

    def token(account: str, audience: str) -> str:
        return subprocess.run(
            [
                "kubectl",
                "--context",
                args.context,
                "--namespace",
                args.namespace,
                "create",
                "token",
                account,
                "--audience",
                audience,
                "--duration",
                "10m",
            ],
            text=True,
            stdout=subprocess.PIPE,
            check=True,
            timeout=30,
        ).stdout.strip()

    def login(name: str, namespace: str, role: str, jwt: str, allowed: bool) -> None:
        conn = http.client.HTTPSConnection(url.hostname, port=url.port, timeout=15, context=tls)
        try:
            conn.request(
                "POST",
                auth_path + "/login",
                body=json.dumps({"jwt": jwt, "role": role}),
                headers={"Content-Type": "application/json", "X-Vault-Namespace": namespace},
            )
            response = conn.getresponse()
            if allowed and response.status == 200:
                auth = json.loads(response.read(1 << 20))["auth"]
                ttl = auth["lease_duration"]
                if not auth.get("client_token") or not 0 < ttl <= 600:
                    raise RuntimeError(f"{name}: missing or invalid Vault lease")
                print(f"PASS {name}: lease {ttl}s")
            elif not allowed and response.status in (400, 403):
                print(f"PASS {name}: denied (HTTP {response.status})")
            else:
                raise RuntimeError(f"{name}: unexpected HTTP {response.status}")
        finally:
            conn.close()

    parent, child = args.parent, f"{args.parent}/{args.tenant}"
    controller_account = "fulfillment-vault-controller"
    check_parent_subject(f"system:serviceaccount:{args.namespace}:{controller_account}")
    controller = token(controller_account, "osac-vault")
    grpc = token("fulfillment-vault-grpc", "osac-vault")
    login("controller lifecycle", parent, "lifecycle", controller, True)
    login("gRPC tenant", child, "service-access", grpc, True)
    login("gRPC as controller", parent, "lifecycle", grpc, False)
    login("controller as gRPC", child, "service-access", controller, False)
    login("wrong audience", child, "service-access", token("fulfillment-vault-grpc", "osac-vault-test-other"), False)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    for option in ("context", "namespace", "vault-address", "parent", "tenant"):
        parser.add_argument("--" + option, required=True)
    parser.add_argument("--ca-file", help="Vault HTTPS CA file (otherwise use system roots)")
    check_logins(parser.parse_args())
