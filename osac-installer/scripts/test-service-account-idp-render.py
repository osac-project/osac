#!/usr/bin/env python3
"""Check service-account management credentials and Keycloak permissions."""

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
INFRA = INSTALLER / "charts/osac-infra"
INFRAMODE = INSTALLER / "values/vcluster-ci/inframode.yaml"


def render(chart, *args):
    return subprocess.run(
        ["helm", "template", "test", str(chart), *args],
        check=True, capture_output=True, text=True, timeout=120,
    ).stdout.split("\n---\n")


def check_reader_reconciliation(infra, reader):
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
        secret = state / "secret"
        if Path(sys.argv[0]).name == "oc":
            if args[0] == "get":
                print("42 " + (secret.read_text() if secret.exists() else ""), end="")
            else:
                patch = json.load(sys.stdin)
                assert patch["metadata"]["resourceVersion"] == "42"
                if os.environ.get("READER_TEST_CONFLICT"):
                    sys.exit(1)
                assert not secret.exists()
                secret.write_text(patch["data"]["osac-aap-secret-reader"])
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
            clients = [{"clientId": "osac-aap-secret-reader", "id": "reader-id"}]
            print(json.dumps(clients if os.environ.get("READER_TEST_EXISTING") else []))
        elif "--data-binary" in args:
            client = json.load(sys.stdin)
            assert client.pop("secret") == base64.b64decode(secret.read_text()).decode()
            (state / "client").write_text(json.dumps(client))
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
        stored_secret = (state / "secret").read_text()
        assert len(stored_secret) == 32
        assert json.loads((state / "client").read_text()) == {key: value for key, value in reader.items() if key != "secret"}

        subprocess.run(hook, env={**env, "READER_TEST_EXISTING": "1"}, check=True, timeout=30)
        assert (state / "secret").read_text() == stored_secret
        clients = "https://keycloak:443/admin/realms/osac/clients"
        requests = calls.read_text().splitlines()
        assert f"POST {clients}" in requests
        assert f"PUT {clients}/reader-id" in requests
        assert requests[-3:] == [
            f"DELETE {clients}/reader-id/optional-client-scopes/service_account-id",
            f"PUT {clients}/reader-id/default-client-scopes/osac-api-id",
            f"PUT {clients}/reader-id/default-client-scopes/service_account-id",
        ]


def render_docs(chart, release, *args):
    """Render a chart and return parsed documents (run-mode checks need structure)."""
    result = subprocess.run(
        ["helm", "template", release, str(chart), *args],
        check=True, capture_output=True, text=True, timeout=120,
    )
    return [doc for doc in yaml.safe_load_all(result.stdout) if doc]


def render_fails(chart, release, *args):
    """Render expecting helm to fail; return stderr for the message check."""
    result = subprocess.run(
        ["helm", "template", release, str(chart), *args],
        check=False, capture_output=True, text=True, timeout=120,
    )
    assert result.returncode, f"render must fail: {args}"
    return result.stderr


def check_run_realm_mode():
    """The per-run infra mode renders only the run's realm machinery (OSAC-8709).

    Layering values/vcluster-ci/inframode.yaml onto charts/osac-infra turns
    every shared component off and derives the realm from the release name
    (<run>-infra), so a per-run release owns exactly its realm create and
    realm delete hook Jobs plus the ConfigMaps and RBAC they mount -- nothing
    of the shared install. The create Job preserves the runner script's
    semantics: delete-then-import of the SAME realm.json (helm substitutes
    the per-run placeholders; the Job strips the ids and resolves the
    admin-credential placeholders from the mounted Secret), then the shared
    set-passwords script parametrized by REALM. Both Jobs must refuse the
    reserved realm names even though the render already does.
    """
    docs = render_docs(
        INFRA, "t1-infra", "--namespace", "keycloak",
        "-f", str(INFRAMODE),
        "--set-string", "runRealmClusterDomain=apps.example.com",
    )
    assert sorted((doc["kind"], doc["metadata"]["name"]) for doc in docs) == [
        ("ConfigMap", "t1-infra-realm"),
        ("ConfigMap", "t1-infra-realm-scripts"),
        ("Job", "t1-infra-realm-create"),
        ("Job", "t1-infra-realm-delete"),
        ("Role", "t1-infra-realm"),
        ("RoleBinding", "t1-infra-realm"),
        ("ServiceAccount", "t1-infra-realm"),
    ], "run mode must render only the realm Jobs and their mounts/RBAC"
    for doc in docs:
        assert doc["metadata"]["namespace"] == "keycloak", doc["metadata"]["name"]

    realm_json = next(
        doc for doc in docs if doc["kind"] == "ConfigMap" and doc["metadata"]["name"] == "t1-infra-realm"
    )["data"]["realm.json"]
    realm = json.loads(realm_json)
    assert realm["realm"] == "t1", "the realm name must derive from the release name"
    clients = {client["clientId"]: client for client in realm["clients"]}
    for client_id in (
        "osac-controller", "osac-admin", "osac-csi-driver",
        "osac-ui-backend", "osac-aap-secret-reader",
    ):
        secret = clients[client_id].get("secret", "")
        assert secret and not secret.startswith("__OSAC_"), (
            f"the {client_id} client secret must be minted at render time"
        )
    assert clients["osac-ui"]["rootUrl"] == "https://osac-ui-t1.apps.example.com", (
        "the osac-ui client must carry the run's browser-facing URL"
    )
    # The admin credentials come from the mounted Secret, not helm: their
    # placeholders survive the render for the Job to resolve, and so do the
    # ids (owned by the shared realm's import; the Job strips them).
    assert realm["users"][0]["username"] == "__OSAC_REALM_ADMIN_USERNAME__"
    assert realm["users"][0]["credentials"][0]["value"] == "__OSAC_REALM_ADMIN_PASSWORD__"
    assert "id" in realm

    scripts = next(
        doc for doc in docs if doc["kind"] == "ConfigMap" and doc["metadata"]["name"] == "t1-infra-realm-scripts"
    )["data"]
    run_script = scripts["run-realm.sh"]
    # Belt and suspenders behind the runner's RESERVED_RUN_NAMES guard.
    assert 'case "${REALM}" in' in run_script and "osac|master|default)" in run_script, (
        "the realm Jobs must refuse the reserved realm names"
    )
    assert "admin/realms/${REALM}\"" in run_script, "the driver must target the run's realm"
    assert "-w '%{http_code}'" in run_script, "HTTP status must be checked explicitly"
    assert '"${status}" == "201"' in run_script, "the import must require HTTP 201"
    assert "${REALM}-realm-secrets" in run_script, "the Job must write the mirrored secrets Secret"
    # The delete half must remove that Secret too: it is not a release
    # resource, so the uninstall does not touch it and a survivor would
    # outlive the run (the runner's verification scan names it a leftover).
    delete_function = run_script[run_script.index("delete_realm()"):]
    assert 'oc delete secret "${REALM}-realm-secrets"' in delete_function, (
        "the delete half must remove the mirrored secrets Secret"
    )
    # ONE source for the post-import logic: the same set-passwords script the
    # shared devFixtures hook renders, taking REALM from the environment.
    assert scripts["set-passwords.sh"] == (
        next(
            doc for doc in render_docs(
                INFRA, "test", "--set", "keycloak.devFixtures.enabled=true"
            ) if doc["kind"] == "ConfigMap" and doc["metadata"]["name"] == "keycloak-password-setup"
        )["data"]["set-passwords.sh"]
    ), "the run-mode realm Job must run the shared set-passwords script verbatim"

    jobs = {doc["metadata"]["name"]: doc for doc in docs if doc["kind"] == "Job"}
    create = jobs["t1-infra-realm-create"]
    assert create["metadata"]["annotations"]["helm.sh/hook"] == "post-install,post-upgrade"
    assert create["metadata"]["annotations"]["helm.sh/hook-delete-policy"] == "before-hook-creation"
    delete = jobs["t1-infra-realm-delete"]
    assert delete["metadata"]["annotations"]["helm.sh/hook"] == "pre-delete"
    assert delete["metadata"]["annotations"]["helm.sh/hook-delete-policy"] == "before-hook-creation"
    for name, action in (("t1-infra-realm-create", "create"), ("t1-infra-realm-delete", "delete")):
        pod_spec = jobs[name]["spec"]["template"]["spec"]
        # The Jobs must run as the release's own ServiceAccount: the Role
        # grants the secret create/delete the script needs, and the
        # namespace default service account has neither.
        assert pod_spec["serviceAccountName"] == "t1-infra-realm", (
            f"{name} must use the release's realm ServiceAccount"
        )
        env = {
            entry["name"]: entry.get("value", "")
            for entry in pod_spec["containers"][0]["env"]
        }
        assert env["REALM"] == "t1", f"{name} must carry the run's realm"
        assert env["ACTION"] == action, f"{name} must run the {action} half"
        volumes = {volume["name"]: volume for volume in pod_spec["volumes"]}
        assert volumes["keycloak-ca"]["secret"]["secretName"] == "keycloak-tls-cert", (
            f"{name} must verify TLS with the shared install's existing CA Secret"
        )

    # The render-time guards fail loudly before anything reaches a cluster.
    stderr = render_fails(
        INFRA, "t1-infra", "--namespace", "keycloak", "-f", str(INFRAMODE),
        "--set-string", "runRealmClusterDomain=apps.example.com",
        "--set-string", "runRealm=osac",
    )
    assert "runRealm \"osac\" is reserved" in stderr
    stderr = render_fails(
        INFRA, "t1-infra", "--namespace", "keycloak", "-f", str(INFRAMODE),
        "--set-string", "runRealmClusterDomain=apps.example.com",
        "--set-string", "runRealm=Bad-Name",
    )
    assert "must be 1-12 lowercase letters and digits" in stderr
    stderr = render_fails(
        INFRA, "t1-infra", "--namespace", "keycloak", "-f", str(INFRAMODE),
    )
    assert "runRealmClusterDomain must be set when runRealm is set" in stderr

    # Without runRealm the chart keeps rendering exactly the shared install:
    # no run-mode resource may appear.
    shared = render_docs(INFRA, "osac-infra", "--namespace", "osac-infra")
    assert not any("-realm-create" in doc["metadata"]["name"] or "-realm-delete" in doc["metadata"]["name"]
                   for doc in shared if doc.get("kind") == "Job"), (
        "the default render must not contain the run-mode realm Jobs"
    )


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
        "create-client", "view-clients",
    }
    assert set(controller["clientRoles"]["realm-management"]) == expected
    assert controller["serviceAccountClientId"] == "osac-controller"
    static_realm = json.loads(STATIC_REALM.read_text())
    static_controller = next(u for u in static_realm["users"] if u["username"] == "service-account-osac-controller")
    assert set(static_controller["clientRoles"]["realm-management"]) == expected
    for candidate in (realm, static_realm):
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
    setup_documents = [d for d in documents if "kind: ConfigMap\n" in d and "  name: keycloak-password-setup\n" in d]
    assert len(setup_documents) == 1
    setup_document = setup_documents[0]
    setup_script = textwrap.dedent(setup_document.split("  set-passwords.sh: |\n", 1)[1])
    assert "ensure_controller_idp_roles" in setup_script
    assert "role-mappings/clients/${realm_management_id}" in setup_script
    assert 'keycloak_curl -sf -X DELETE' in setup_script
    assert 'roles/view-clients' in setup_script
    assert 'roles/manage-clients' in setup_script
    assert "ensure_service_account_registration_policies" in setup_script
    assert 'admin/realms/${REALM}/components/${component_id}' in setup_script
    assert "ensure_service_account_registration_token_policy" in setup_script
    assert "client-policies/profiles" in setup_script
    assert "registration-access-token-rotation-disabled" in setup_script
    assert "client-policies/policies" in setup_script
    assert '"condition": "client-updater-context"' in setup_script
    assert '"update-client-source": ["ByRegistrationAccessToken"]' in setup_script
    assert 'curl --cacert "${KEYCLOAK_CA_FILE}" "$@"' in setup_script
    assert "curl -k" not in setup_script
    # ONE source: the shared script takes its realm from the environment and
    # defaults to the shared osac realm, so the run-mode Job reuses it.
    assert 'REALM="${REALM:-osac}"' in setup_script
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
    publication_hook = next(
        d for d in production_docs if "kind: Job\n" in d and "  name: osac-infra-create-creds\n" in d
    )
    assert 'helm.sh/hook-weight: "17"' in publication_hook
    external_docs = render(infra, "--set", "keycloak.enabled=false")
    assert not any("osac-infra-reconcile-aap-reader" in d for d in external_docs)
    check_reader_reconciliation(infra, reader)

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
    bootstrap = next(d for d in reader_docs if "kind: Job\n" in d and "name: OSAC_AAP_SECRET_READER_CLIENT_SECRET" in d)
    assert bootstrap.count("name: aap-fulfillment-secret-reader") == 2
    assert "key: client-secret" in bootstrap
    without_vmaas = render(platform, "-f", values, "--set", "global.services.vmaas.enabled=false")
    assert any("--enable-vmaas=false" in d and "  name: fulfillment-grpc-server\n" in d for d in without_vmaas)
    assert any("OSAC_AAP_SECRET_READER_ISSUER_URL" in d for d in without_vmaas)
    assert any("kind: Job\n" in d and "name: OSAC_AAP_SECRET_READER_CLIENT_SECRET" in d for d in without_vmaas)
    check_run_realm_mode()
    print("Service-account IDP rendering passed.")


if __name__ == "__main__":
    check()
