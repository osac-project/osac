#!/usr/bin/env python3
"""Check service-account management credentials and Keycloak permissions."""

import base64
import json
import os
from pathlib import Path
import subprocess
import tempfile
import textwrap

import yaml

INSTALLER = Path(__file__).resolve().parents[1]
SERVICE = INSTALLER.parent / "fulfillment-service/charts/service"
STATIC_REALM = INSTALLER / "prerequisites/keycloak/service/files/realm.json"


def render(chart, *args):
    return subprocess.run(
        ["helm", "template", "test", str(chart), *args],
        check=True, capture_output=True, text=True, timeout=120,
    ).stdout.split("\n---\n")


def check_service_client_reconciliation(infra, clients):
    hooks = infra / "files/hooks"
    # The test drives the real hook with stubs for Kubernetes and Keycloak.
    stub = textwrap.dedent(r"""
        #!/usr/bin/env python3
        import base64
        import json
        import os
        from pathlib import Path
        import sys

        state = Path(os.environ["READER_TEST_STATE"])
        args = sys.argv[1:]
        if Path(sys.argv[0]).name == "oc":
            if args[0] == "get":
                query = args[args.index("-o") + 1]
                key = query.split("{.data.", 1)[1].split("}", 1)[0]
                existing = os.environ.get("READER_TEST_EXISTING")
                data = {
                    "osac-aap-secret-reader": (
                        base64.b64encode(b"existing-reader-fixture").decode() if existing else ""
                    ),
                }
                version = "43" if existing else "42"
                print(version + "|" + data.get(key, ""), end="")
            else:
                patch = json.load(sys.stdin)
                assert patch["metadata"]["resourceVersion"] == "42"
                if os.environ.get("READER_TEST_CONFLICT"):
                    sys.exit(1)
                if os.environ.get("READER_TEST_EXISTING"):
                    sys.exit("existing Secret should not be patched")
                assert set(patch["data"]) == {"osac-aap-secret-reader"}
                reader_secret = base64.b64decode(patch["data"]["osac-aap-secret-reader"]).decode()
                assert len(reader_secret) == 24
                (state / "reader-secret").write_text(reader_secret)
                print("secret/keycloak-client-secrets patched")
            sys.exit()

        url = next(arg for arg in args if arg.startswith("https://"))
        method = args[args.index("--request") + 1] if "--request" in args else "GET"
        with (state / "calls").open("a") as calls:
            print(f"{method} {url}", file=calls)
        if url.endswith("/token"):
            print('{"access_token":"fixture-admin-token"}')
            sys.exit()

        header = Path(args[args.index("--header") + 1][1:]).read_text()
        assert header == "Authorization: Bearer fixture-admin-token\n"
        if url.endswith("/clients") and method == "GET":
            client_id = next(arg.removeprefix("clientId=") for arg in args if arg.startswith("clientId="))
            existing = [{"clientId": client_id, "id": client_id + "-id"}]
            print(json.dumps(existing if os.environ.get("READER_TEST_EXISTING") else []))
        elif "--data-binary" in args:
            client = json.load(sys.stdin)
            client_secret = client.pop("secret")
            if client["clientId"] == "osac-aap-secret-reader":
                if os.environ.get("READER_TEST_EXISTING"):
                    assert client_secret == "existing-reader-fixture"
                else:
                    assert client_secret == (state / "reader-secret").read_text()
            elif os.environ.get("READER_TEST_EXISTING"):
                raise AssertionError(f"unexpected client {client['clientId']}")
            else:
                assert len(client_secret) == 24
            (state / ("client-" + client["clientId"])).write_text(json.dumps(client))
        elif method == "GET":
            scopes = {
                "client-scopes": ["basic", "profile", "osac-api", "service_account"],
                "default-client-scopes": ["basic", "profile"],
                "optional-client-scopes": ["service_account"],
            }
            print(json.dumps([{"name": name, "id": name + "-id"} for name in scopes[url.rsplit("/", 1)[-1]]]))
    """).lstrip()

    with tempfile.TemporaryDirectory() as directory:
        state = Path(directory)
        for name in ("oc", "curl"):
            command = state / name
            command.write_text(stub)
            command.chmod(0o700)
        env = {
            **os.environ,
            "PATH": directory + os.pathsep + os.environ["PATH"],
            "REALM_RAW_PATH": str(infra / "files/realm.json"),
            "READER_TEST_STATE": directory,
        }
        hook = ["bash", str(hooks / "reconcile-aap-reader-client.sh")]
        calls = state / "calls"
        result = subprocess.run(hook, env={**env, "READER_TEST_CONFLICT": "1"}, capture_output=True, timeout=30)
        assert result.returncode != 0 and not calls.exists()

        subprocess.run(hook, env=env, check=True, timeout=30)
        assert (state / "reader-secret").is_file()
        for client in clients:
            expected = {key: value for key, value in client.items() if key != "secret"}
            actual = json.loads((state / ("client-" + client["clientId"])).read_text())
            assert actual == expected

        subprocess.run(hook, env={**env, "READER_TEST_EXISTING": "1"}, check=True, timeout=30)
        clients_url = "https://keycloak:443/admin/realms/osac/clients"
        requests = calls.read_text().splitlines()
        for client in clients:
            client_url = clients_url + "/" + client["clientId"] + "-id"
            assert f"POST {clients_url}" in requests
            assert f"PUT {client_url}" in requests
            assert f"DELETE {client_url}/optional-client-scopes/service_account-id" in requests
            assert f"PUT {client_url}/default-client-scopes/osac-api-id" in requests
            assert f"PUT {client_url}/default-client-scopes/service_account-id" in requests


def check_notifications_client_reconciliation(infra, client):
    """Drive reconcile-notifications-client.sh with stubs for Kubernetes and
    Keycloak. The hook is the upgrade path for the osac-notifications client:
    Keycloak's --import-realm skips existing realms, so it must create the
    client, the realm role and the service-account grant on a realm that
    predates them, and reconcile to the stored state when they exist."""
    hooks = infra / "files/hooks"
    stub = textwrap.dedent(r"""
        #!/usr/bin/env python3
        import base64
        import json
        import os
        import sys
        from pathlib import Path

        state = Path(os.environ["NOTIFICATIONS_TEST_STATE"])
        args = sys.argv[1:]
        existing = os.environ.get("NOTIFICATIONS_TEST_EXISTING")
        if Path(sys.argv[0]).name == "oc":
            if args[0] == "get":
                query = args[args.index("-o") + 1]
                key = query.split("{.data.", 1)[1].split("}", 1)[0]
                data = {
                    "osac-notifications": (
                        base64.b64encode(b"existing-notifications-fixture").decode() if existing else ""
                    ),
                }
                version = "43" if existing else "42"
                print(version + "|" + data.get(key, ""), end="")
            else:
                patch = json.load(sys.stdin)
                assert patch["metadata"]["resourceVersion"] == "42"
                if os.environ.get("NOTIFICATIONS_TEST_CONFLICT"):
                    sys.exit(1)
                if existing:
                    sys.exit("existing Secret should not be patched")
                assert set(patch["data"]) == {"osac-notifications"}
                secret = base64.b64decode(patch["data"]["osac-notifications"]).decode()
                assert len(secret) == 24
                (state / "notifications-secret").write_text(secret)
                print("secret/keycloak-client-secrets patched")
            sys.exit()

        url = next(arg for arg in args if arg.startswith("https://"))
        method = args[args.index("--request") + 1] if "--request" in args else "GET"
        with (state / "calls").open("a") as calls:
            print(f"{method} {url}", file=calls)
        if url.endswith("/realms/osac") and "--header" not in args:
            # The readiness probe before the admin token exchange.
            sys.exit()
        if url.endswith("/token"):
            print('{"access_token":"fixture-admin-token"}')
            sys.exit()

        header = Path(args[args.index("--header") + 1][1:]).read_text()
        assert header == "Authorization: Bearer fixture-admin-token\n"
        admin_url = "https://keycloak:443/admin/realms/osac"
        clients_url = admin_url + "/clients"
        roles_url = admin_url + "/roles"
        scope_names = [
            "web-origins", "acr", "profile", "roles", "basic", "email",
            "address", "phone", "organization", "offline_access", "microprofile-jwt",
            "service_account",
        ]
        if url == clients_url and method == "GET":
            client_id = next(arg.removeprefix("clientId=") for arg in args if arg.startswith("clientId="))
            if existing or (state / "client-created").is_file():
                print(json.dumps([{"clientId": client_id, "id": client_id + "-id"}]))
            else:
                print("[]")
        elif "--data-binary" in args and url.startswith(clients_url):
            upserted = json.load(sys.stdin)
            client_secret = upserted.pop("secret")
            assert upserted["clientId"] == "osac-notifications"
            if existing:
                assert client_secret == "existing-notifications-fixture"
            else:
                assert client_secret == (state / "notifications-secret").read_text()
            (state / "client-created").write_text("upserted")
            (state / "client-osac-notifications").write_text(json.dumps(upserted))
        elif url == admin_url + "/client-scopes":
            print(json.dumps([{"name": name, "id": name + "-id"} for name in scope_names]))
        elif url.endswith("/default-client-scopes") or url.endswith("/optional-client-scopes"):
            # The existing client carries a wrong scope set so the
            # reconciliation has real associations to remove and add.
            current = ["basic", "profile"] if url.endswith("/default-client-scopes") else ["service_account"]
            print(json.dumps([{"name": name, "id": name + "-id"} for name in current]))
        elif url == roles_url + "/osac-notifications":
            if not existing and not (state / "role-created").is_file():
                sys.exit(1)  # 404: the realm role is missing before the hook creates it
            print(json.dumps({"id": "osac-notifications-role-id", "name": "osac-notifications"}))
        elif url.endswith("/service-account-user"):
            print('{"id":"osac-notifications-user-id"}')
        elif url.endswith("/role-mappings/realm") and method == "GET":
            if existing or (state / "role-granted").is_file():
                print(json.dumps([{"id": "osac-notifications-role-id", "name": "osac-notifications"}]))
            else:
                print("[]")
        elif url.endswith("/role-mappings/realm") and method == "POST":
            roles = json.load(sys.stdin)
            assert [role["name"] for role in roles] == ["osac-notifications"]
            (state / "role-granted").write_text("granted")
        elif url == roles_url and method == "POST":
            role = json.load(sys.stdin)
            assert role["name"] == "osac-notifications"
            (state / "role-created").write_text("created")
    """).lstrip()

    with tempfile.TemporaryDirectory() as directory:
        state = Path(directory)
        for name in ("oc", "curl"):
            command = state / name
            command.write_text(stub)
            command.chmod(0o700)
        env = {
            **os.environ,
            "PATH": directory + os.pathsep + os.environ["PATH"],
            "REALM_RAW_PATH": str(infra / "files/realm.json"),
            "NOTIFICATIONS_TEST_STATE": directory,
        }
        hook = ["bash", str(hooks / "reconcile-notifications-client.sh")]
        calls = state / "calls"
        clients_url = "https://keycloak:443/admin/realms/osac/clients"
        roles_url = "https://keycloak:443/admin/realms/osac/roles"
        user_url = "https://keycloak:443/admin/realms/osac/users/osac-notifications-user-id"

        # A resourceVersion conflict on the Secret patch fails the hook
        # before any Keycloak admin call.
        result = subprocess.run(
            hook, env={**env, "NOTIFICATIONS_TEST_CONFLICT": "1"}, capture_output=True, timeout=30)
        assert result.returncode != 0
        assert not calls.exists() or not any("/admin/" in r for r in calls.read_text().splitlines())

        # Fresh install: the missing key is generated and patched, and the
        # client, realm role and service-account grant are created.
        subprocess.run(hook, env=env, check=True, timeout=30)
        assert (state / "notifications-secret").is_file()
        expected = {key: value for key, value in client.items() if key != "secret"}
        assert json.loads((state / "client-osac-notifications").read_text()) == expected
        assert (state / "role-created").is_file()
        assert (state / "role-granted").is_file()
        requests = calls.read_text().splitlines()
        assert f"POST {clients_url}" in requests
        assert f"POST {roles_url}" in requests
        assert f"POST {user_url}/role-mappings/realm" in requests
        assert not any(r.startswith(f"PUT {clients_url}/") for r in requests)
        calls.unlink()

        # Upgrade: the stored key is reused without patching, the existing
        # client is updated, its scope associations are reconciled, and the
        # existing realm role and service-account grant are left alone.
        subprocess.run(hook, env={**env, "NOTIFICATIONS_TEST_EXISTING": "1"}, check=True, timeout=30)
        requests = calls.read_text().splitlines()
        client_url = clients_url + "/osac-notifications-id"
        assert f"PUT {client_url}" in requests
        for name in ("web-origins", "acr", "roles", "email"):
            assert f"PUT {client_url}/default-client-scopes/{name}-id" in requests
        assert f"DELETE {client_url}/optional-client-scopes/service_account-id" in requests
        for name in ("address", "phone", "organization", "offline_access", "microprofile-jwt"):
            assert f"PUT {client_url}/optional-client-scopes/{name}-id" in requests
        assert f"POST {roles_url}" not in requests
        assert f"POST {user_url}/role-mappings/realm" not in requests


def check():
    documents = render(SERVICE, "-f", str(SERVICE / "ci-values.yaml"))
    consumers = set()
    for document in documents:
        if "kind: Deployment\n" not in document:
            continue
        if "ci-idp-credentials" not in document:
            continue
        name = document.split("  name: ", 1)[1].splitlines()[0]
        consumers.add(name)
        if name == "fulfillment-controller":
            assert (
                "  strategy:\n    type: RollingUpdate\n"
            ) in document
        assert "name: idp-credentials" in document, name
        assert f"mountPath: /etc/{name}/idp\n          readOnly: true" in document, name
        for flag in (
            "--idp-url=https://idp.ci.example.com",
            "--auth-issuer-url=https://issuer.ci.example.com",
            f"--idp-client-id-file=/etc/{name}/idp/client-id",
            f"--idp-client-secret-file=/etc/{name}/idp/client-secret",
            f"--ca-file=/etc/{name}/tls/cas",
        ):
            assert flag in document, (name, flag)
    assert consumers == {"fulfillment-controller"}, consumers
    documents = render(INSTALLER / "charts/osac-infra", "--set", "keycloak.devFixtures.enabled=true")
    realm_documents = [d for d in documents if "kind: ConfigMap\n" in d and "  name: keycloak-realm\n" in d]
    assert len(realm_documents) == 1
    realm = json.loads(textwrap.dedent(realm_documents[0].split("  realm.json: |\n", 1)[1]))
    controller = next(u for u in realm["users"] if u["username"] == "service-account-osac-controller")
    expected = {
        "manage-realm", "manage-users", "view-realm", "view-users",
        "manage-identity-providers", "view-identity-providers",
        "create-client", "view-clients", "manage-clients",
    }
    assert set(controller["clientRoles"]["realm-management"]) == expected
    assert controller["serviceAccountClientId"] == "osac-controller"
    static_realm = json.loads(STATIC_REALM.read_text())
    static_controller = next(u for u in static_realm["users"] if u["username"] == "service-account-osac-controller")
    assert set(static_controller["clientRoles"]["realm-management"]) == expected
    for candidate in (realm, static_realm):
        assert not any(client["clientId"] == "osac-tenant-project-provisioner" for client in candidate["clients"])
        assert not any(user["username"] == "service-account-osac-tenant-project-provisioner" for user in candidate["users"])
        registrants = {
            user["username"] for user in candidate["users"]
            if "create-client" in user.get("clientRoles", {}).get("realm-management", [])
        }
        assert registrants == {"service-account-osac-controller"}, registrants
        policies = candidate["components"]["org.keycloak.services.clientregistration.policy.ClientRegistrationPolicy"]
        authenticated = {p["providerId"]: p for p in policies if p["subType"] == "authenticated"}
        assert {
            "oidc-hardcoded-claim-mapper",
            "oidc-audience-mapper",
            "oidc-usersessionmodel-note-mapper",
        }.issubset(set(authenticated["allowed-protocol-mappers"]["config"]["allowed-protocol-mapper-types"]))
        assert "service_account" in authenticated["allowed-client-templates"]["config"]["allowed-client-scopes"]
        anonymous = {p["providerId"]: p for p in policies if p["subType"] == "anonymous"}
        assert not {
            "oidc-hardcoded-claim-mapper",
            "oidc-audience-mapper",
            "oidc-usersessionmodel-note-mapper",
        }.intersection(set(anonymous["allowed-protocol-mappers"]["config"]["allowed-protocol-mapper-types"]))
        assert "service_account" not in anonymous["allowed-client-templates"]["config"].get("allowed-client-scopes", [])
        assert candidate["attributes"]["allowedProtocolMapperTypesForClientAdministrators"] == \
            "oidc-hardcoded-claim-mapper,oidc-audience-mapper"
    setup_documents = [d for d in documents if "kind: ConfigMap\n" in d and "  name: keycloak-password-setup\n" in d]
    assert len(setup_documents) == 1
    setup_document = setup_documents[0]
    setup_script = textwrap.dedent(setup_document.split("  set-passwords.sh: |\n", 1)[1])
    assert "ensure_controller_idp_roles" in setup_script
    assert "role-mappings/clients/${realm_management_id}" in setup_script
    assert 'roles/view-clients' in setup_script
    assert 'roles/manage-clients' in setup_script
    assert "ensure_service_account_registration_policies" in setup_script
    assert 'admin/realms/osac/components/${component_id}' in setup_script
    assert "ensure_service_account_registration_token_policy" in setup_script
    assert "client-policies/profiles" in setup_script
    assert "registration-access-token-rotation-disabled" in setup_script
    assert "client-policies/policies" in setup_script
    assert '"condition": "client-updater-context"' in setup_script
    assert '"update-client-source": ["ByRegistrationAccessToken"]' in setup_script
    assert 'curl --cacert "${KEYCLOAK_CA_FILE}" "$@"' in setup_script
    assert "curl -k" not in setup_script
    subprocess.run(["bash", "-n"], input=setup_script, check=True, text=True)
    setup_jobs = [d for d in documents if "kind: Job\n" in d and "  name: keycloak-set-passwords\n" in d]
    assert len(setup_jobs) == 1
    assert "mountPath: /etc/keycloak/ca" in setup_jobs[0]
    assert "secretName: keycloak-tls-cert" in setup_jobs[0]
    reader_id = "osac-aap-secret-reader"
    reader = next(client for client in realm["clients"] if client["clientId"] == reader_id)
    assert reader["serviceAccountsEnabled"] is True
    assert reader["publicClient"] is False
    assert reader["fullScopeAllowed"] is False
    assert reader["standardFlowEnabled"] is False
    assert reader["directAccessGrantsEnabled"] is False
    assert reader["secret"] == "__OSAC_AAP_SECRET_READER_CLIENT_SECRET__"
    assert {"osac-api", "service_account"}.issubset(reader["defaultClientScopes"])
    reader_user = next(u for u in realm["users"] if u["username"] == "service-account-" + reader_id)
    assert reader_user["serviceAccountClientId"] == reader_id
    assert not any(reader_user.get(field) for field in ("groups", "clientRoles", "realmRoles"))
    assert not any(client["clientId"] == "osac-tenant-project-provisioner" for client in realm["clients"])

    infra = INSTALLER / "charts/osac-infra"
    production_docs = render(infra, "--set", "keycloak.realmOverwrite=false")
    reader_hook = next(
        d for d in production_docs
        if "kind: Job\n" in d and "  name: osac-infra-reconcile-aap-reader\n" in d
    )
    assert not any("  name: keycloak-set-passwords\n" in d for d in production_docs)
    assert "helm.sh/hook: post-install,post-upgrade" in reader_hook
    assert 'helm.sh/hook-weight: "16"' in reader_hook
    assert "name: keycloak-realm" in reader_hook
    assert "secretName: keycloak-admin-credentials" in reader_hook
    keycloak_scripts = next(
        d for d in production_docs if "kind: ConfigMap\n" in d and "  name: keycloak-init-scripts\n" in d
    )
    assert "ensure-keycloak-client-secret.sh" in keycloak_scripts
    assert "ensure_system_project_provisioner_secret" not in keycloak_scripts
    assert "reconcile_client osac-tenant-project-provisioner" not in keycloak_scripts
    publication_hook = next(
        d for d in production_docs if "kind: Job\n" in d and "  name: osac-infra-create-creds\n" in d
    )
    hook_scripts = next(
        d for d in production_docs if "kind: ConfigMap\n" in d and "  name: osac-infra-hook-scripts\n" in d
    )
    publish_script = textwrap.dedent(hook_scripts.split("  create-controller-credentials.sh: |\n", 1)[1])
    assert "osac-tenant-project-provisioner" not in publish_script
    publication_role = next(
        d for d in production_docs
        if "kind: ClusterRole\n" in d and "  name: osac-infra-create-creds\n" in d
    )
    assert "resourceNames: [keycloak-client-secrets, fulfillment-controller-credentials, osac-notifications-credentials]" in publication_role
    assert 'helm.sh/hook-weight: "17"' in publication_hook
    external_docs = render(infra, "--set", "keycloak.enabled=false")
    assert not any("osac-infra-reconcile-aap-reader" in d for d in external_docs)
    assert not any("osac-infra-reconcile-notifications" in d for d in external_docs)
    check_service_client_reconciliation(infra, [reader])
    notifications_client = next(c for c in realm["clients"] if c["clientId"] == "osac-notifications")
    assert notifications_client["serviceAccountsEnabled"] is True
    check_notifications_client_reconciliation(infra, notifications_client)

    platform = INSTALLER / "charts/osac"
    values = str(platform / "ci/default-values.yaml")
    reader_docs = render(
        platform,
        "-f", values,
        "--set", "service.auth.issuerUrl=https://issuer.example/realms/osac",
        "--set", "aap.configAsCode.fulfillmentInternalApiUrl=https://fulfillment.example",
    )
    config = next(d for d in reader_docs if "kind: ConfigMap\n" in d and "  name: aap-fulfillment-secret-reader\n" in d)
    assert "OSAC_AAP_SECRET_READER_CLIENT_ID" not in config
    assert 'OSAC_AAP_SECRET_READER_ISSUER_URL: "https://issuer.example/realms/osac"' in config
    assert 'OSAC_AAP_SECRET_READER_API_URL: "https://fulfillment.example"' in config
    assert "CLIENT_SECRET" not in config
    deployment = next(d for d in reader_docs if "kind: Deployment\n" in d and "  name: fulfillment-grpc-server\n" in d)
    assert "--aap-secret-reader-client-id" not in deployment
    assert "--grpc-authn-trusted-token-issuers=https://issuer.example/realms/osac" in deployment
    assert "--aap-secret-reader-issuer" not in deployment
    controller_deployment = next(
        d for d in reader_docs if "kind: Deployment\n" in d and "  name: fulfillment-controller\n" in d
    )
    assert "--system-project-provisioner-secret-file" not in controller_deployment
    assert "--system-project-provisioning-enabled" not in controller_deployment
    assert "name: fulfillment-controller-credentials" in controller_deployment
    assert "--system-project-provisioning-enabled" not in deployment
    bootstrap = next(d for d in reader_docs if "kind: Job\n" in d and "name: OSAC_AAP_SECRET_READER_CLIENT_SECRET" in d)
    job = yaml.safe_load(bootstrap)
    pod = job["spec"]["template"]["spec"]
    # The identity init container must mirror the exact reader values the
    # bootstrap container consumes (bootstrapIdentityScript folds these env
    # vars): a mirror bound to the wrong source key would leave the recorded
    # identity unchanged on reader rotation, so assert each one structurally
    # instead of counting occurrences of the reader object name.
    init_env = {
        e["name"]: e
        for e in next(
            c for c in pod["initContainers"] if c["name"] == "bootstrap-state"
        )["env"]
    }
    for name, kind, key in (
        ("OSAC_AAP_SECRET_READER_CLIENT_SECRET", "secretKeyRef", "client-secret"),
        (
            "OSAC_AAP_SECRET_READER_ISSUER_URL",
            "configMapKeyRef",
            "OSAC_AAP_SECRET_READER_ISSUER_URL",
        ),
        (
            "OSAC_AAP_SECRET_READER_API_URL",
            "configMapKeyRef",
            "OSAC_AAP_SECRET_READER_API_URL",
        ),
    ):
        assert init_env[name]["valueFrom"][kind] == {
            "name": "aap-fulfillment-secret-reader",
            "key": key,
            "optional": True,
        }
    main = next(c for c in pod["containers"] if c["name"] == "bootstrap")
    assert {"configMapRef": {"name": "aap-fulfillment-secret-reader", "optional": True}} in main["envFrom"]
    main_env = {e["name"]: e for e in main["env"]}
    assert main_env["OSAC_AAP_SECRET_READER_CLIENT_SECRET"]["valueFrom"]["secretKeyRef"] == {
        "name": "aap-fulfillment-secret-reader",
        "key": "client-secret",
        "optional": True,
    }
    without_vmaas = render(platform, "-f", values, "--set", "global.services.vmaas.enabled=false")
    assert any("--enable-vmaas=false" in d and "  name: fulfillment-grpc-server\n" in d for d in without_vmaas)
    assert any("OSAC_AAP_SECRET_READER_ISSUER_URL" in d for d in without_vmaas)
    assert any("kind: Job\n" in d and "name: OSAC_AAP_SECRET_READER_CLIENT_SECRET" in d for d in without_vmaas)
    print("Service-account IDP rendering passed.")


if __name__ == "__main__":
    check()
