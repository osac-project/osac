#!/usr/bin/env python3
"""Verify the vcluster-ci renders: remote KafkaUsers, remote Routes, suite layers.

The per-run scripts (scripts/vcluster/) extract this run's outer-cluster
objects by rendering the osac chart with the vcluster-ci profile layers plus
kafka.remoteUsers.enabled or service.remoteRoutes.enabled. This test pins
those renders: the plain profile produces no Route and no KafkaUser, the
remoteUsers render produces exactly the three run-prefixed Strimzi
KafkaUsers with the lab-verified ACL shapes (and no in-cluster copy-secret
Job), and the remoteRoutes render produces exactly the four Routes pointing
at the vcluster syncer's service names in the run's host namespace.

The share release (<run>-share, values/vcluster-ci/share.yaml) replaces the
extraction delivery: one outer-cluster release rendering only the run's
remote share. This test also pins that render: exactly the KafkaUsers
(carrying the run-identity label the old post-apply loop added), the
KafkaTopics, the four Routes and the post-install route-reconcile hook Job
with its RBAC -- and nothing else.
"""

from __future__ import annotations

import os
import pathlib
import subprocess
import sys
from typing import Any

import yaml

INSTALLER = pathlib.Path(__file__).resolve().parents[1]
CHART = INSTALLER / "charts/osac"

# The run id the tests render with: it prefixes every extracted name.
INSTANCE_ID = "t1"
CLUSTER_DOMAIN = "apps.example.com"
HOST_NAMESPACE = f"vc-{INSTANCE_ID}"
# The share release's namespace on the outer cluster: the shared Kafka's.
KAFKA_NAMESPACE = "osac-kafka"
SHARE_RELEASE = f"{INSTANCE_ID}-share"

# Values the per-run overlay and the run setup supply at extraction time.
# They are render-only here, like the hostnames: the pinned extraction
# command passes them (or the overlay carries them), and the chart contract
# under test is what renders around them. global.eventTopicPrefix is
# deliberately absent: the chart derives <instanceId>.events. for runs and
# osac.events. otherwise, and the KafkaUser ACL assertions below pin that.
OVERLAY_SETS = (
    "--set-string",
    f"global.instanceId={INSTANCE_ID}",
    "--set-string",
    f"global.clusterDomain={CLUSTER_DOMAIN}",
    "--set",
    f"service.externalHostname=fulfillment-api-{INSTANCE_ID}.{CLUSTER_DOMAIN}",
    "--set",
    f"service.internalHostname=fulfillment-internal-api-{INSTANCE_ID}.{CLUSTER_DOMAIN}",
    "--set",
    f"ui.externalHostname=osac-ui-{INSTANCE_ID}.{CLUSTER_DOMAIN}",
    # The shared AAP and the run's realm: run-setup outputs the real ones.
    "--set",
    "aap.controllerUrl=https://osac-aap.example.com",
    # The overlay always wires the vcluster credential secret; the
    # cross-field check in the aap chart requires it with an instanceId.
    "--set",
    "aap.configAsCode.vclusterCredential.secretName=aap-vcluster-token",
    # Real runs always pin the bootstrap image to the build under test
    # (the images override locally, COMPONENT_BUILD_RESULTS in CI); the
    # chart rejects a floating tag for vcluster runs.
    "--set",
    "aap.bootstrap.image=quay.io/example/osac-aap:vc-e2e-render-test",
    "--set",
    f"ui.auth.oidcIssuerURL=https://keycloak-keycloak.{CLUSTER_DOMAIN}/realms/{INSTANCE_ID}",
)


def render_no_id() -> list[dict[str, Any]]:
    """Render without an instanceId: the shared-install shape."""
    command = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        "osac",
        str(CHART),
        "--values",
        str(INSTALLER / "values/vmaas-ci/instance.yaml"),
        "--values",
        str(INSTALLER / "values/vcluster-ci/instance.yaml"),
        "--set-string",
        f"global.clusterDomain={CLUSTER_DOMAIN}",
        "--set",
        f"service.externalHostname=fulfillment-api-{CLUSTER_DOMAIN}",
        "--set",
        f"service.internalHostname=fulfillment-internal-api-{CLUSTER_DOMAIN}",
        "--set",
        f"ui.externalHostname=osac-ui-{CLUSTER_DOMAIN}",
        "--set",
        "aap.controllerUrl=https://osac-aap.example.com",
        "--set",
        f"ui.auth.oidcIssuerURL=https://keycloak-keycloak.{CLUSTER_DOMAIN}/realms/osac",
    ]
    result = subprocess.run(command, capture_output=True, text=True, timeout=300)
    if result.returncode != 0:
        raise RuntimeError(f"Helm render failed: {' '.join(command)}\n{result.stderr}")
    return [doc for doc in yaml.safe_load_all(result.stdout) if doc]


def render(suite: str, *extra: str) -> list[dict[str, Any]]:
    """Render the osac chart the way one suite's install does.

    The install layers the suite's profile
    (values/<suite>-ci/instance.yaml), the run layer
    (values/vcluster-ci/instance.yaml) and the suite's run delta
    (values/vcluster-ci/<suite>.yaml) -- except for vmaas, whose profile is
    the base the run layer already sits on, so it has no delta.
    """
    command = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        "osac",
        str(CHART),
        "--values",
        str(INSTALLER / f"values/{suite}-ci/instance.yaml"),
        "--values",
        str(INSTALLER / "values/vcluster-ci/instance.yaml"),
    ]
    if suite != "vmaas":
        command += ["--values", str(INSTALLER / f"values/vcluster-ci/{suite}.yaml")]
    command += [*OVERLAY_SETS, *extra]
    result = subprocess.run(command, check=False, capture_output=True, text=True)
    if result.returncode:
        raise RuntimeError(f"Helm render failed: {' '.join(command)}\n{result.stderr}")
    return [doc for doc in yaml.safe_load_all(result.stdout) if isinstance(doc, dict)]


def render_share(*extra: str) -> list[dict[str, Any]]:
    """Render the share release the way its install command does.

    The share install (values/vcluster-ci/share.yaml) layers the run layer
    (values/vcluster-ci/instance.yaml) and the share mode -- never the suite
    profiles, which contribute nothing to the share objects -- against the
    outer cluster's osac-kafka namespace, under the <run>-share release
    name the reconcile hook's RBAC and fullname derive from.
    """
    command = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        SHARE_RELEASE,
        str(CHART),
        "--namespace",
        KAFKA_NAMESPACE,
        "--values",
        str(INSTALLER / "values/vcluster-ci/instance.yaml"),
        "--values",
        str(INSTALLER / "values/vcluster-ci/share.yaml"),
        *OVERLAY_SETS,
        "--set-string",
        f"service.remoteRoutes.namespace={HOST_NAMESPACE}",
        *extra,
    ]
    result = subprocess.run(command, check=False, capture_output=True, text=True)
    if result.returncode:
        raise RuntimeError(f"Helm render failed: {' '.join(command)}\n{result.stderr}")
    return [doc for doc in yaml.safe_load_all(result.stdout) if isinstance(doc, dict)]


def resource(docs: list[dict[str, Any]], kind: str, name: str) -> dict[str, Any]:
    matches = [doc for doc in docs if doc.get("kind") == kind and doc.get("metadata", {}).get("name") == name]
    assert len(matches) == 1, f"expected one {kind}/{name}, found {len(matches)}"
    return matches[0]


def of_kind(docs: list[dict[str, Any]], kind: str) -> list[dict[str, Any]]:
    return [doc for doc in docs if doc.get("kind") == kind]


def env_value(deployment: dict[str, Any], name: str, default: str = "") -> str:
    """One container env value, or default when the chart leaves it to the binary."""
    for container in deployment["spec"]["template"]["spec"]["containers"]:
        for env in container.get("env", []):
            if env["name"] == name:
                return env.get("value", "")
    return default


def env_secret_name(deployment: dict[str, Any], name: str, default: str = "") -> str:
    """The Secret name one container env pulls through secretKeyRef."""
    for container in deployment["spec"]["template"]["spec"]["containers"]:
        for env in container.get("env", []):
            if env["name"] == name:
                ref = env.get("valueFrom", {}).get("secretKeyRef", {})
                return ref.get("name", "")
    return default


def arg_value(deployment: dict[str, Any], prefix: str) -> str:
    """One container command argument's value, by its --flag= prefix."""
    for container in deployment["spec"]["template"]["spec"]["containers"]:
        for arg in container.get("command", []):
            if isinstance(arg, str) and arg.startswith(prefix):
                return arg[len(prefix):]
    raise AssertionError(f"no container command argument starts with {prefix}")


def volume_secret_names(deployment: dict[str, Any], volume: str) -> list[str]:
    """Secret names a projected volume pulls in, in render order."""
    for vol in deployment["spec"]["template"]["spec"]["volumes"]:
        if vol["name"] != volume:
            continue
        names = []
        for source in vol.get("projected", {}).get("sources", []):
            if "secret" in source:
                names.append(source["secret"]["name"])
        return names
    raise AssertionError(f"deployment has no {volume} volume")


def acl(resource_acl: dict[str, Any]) -> dict[str, Any]:
    """Normalize one Strimzi ACL entry for comparison."""
    return {
        "resource": dict(resource_acl["resource"], name=str(resource_acl["resource"]["name"])),
        "operations": list(resource_acl["operations"]),
        "host": resource_acl["host"],
    }


def expected_acl(resource_type: str, name: str, pattern: str, operations: list[str]) -> dict[str, Any]:
    return {
        "resource": {"type": resource_type, "name": name, "patternType": pattern},
        "operations": operations,
        "host": "*",
    }


def check_kafka_user(
    docs: list[dict[str, Any]],
    name: str,
    acls: list[dict[str, Any]],
) -> None:
    user = resource(docs, "KafkaUser", name)
    metadata = user["metadata"]
    assert metadata["namespace"] == "osac-kafka", f"{name} must land in the Kafka namespace"
    assert metadata["labels"]["strimzi.io/cluster"] == "osac-kafka", f"{name} must target the shared cluster"
    assert metadata["labels"]["osac.openshift.io/instance"] == INSTANCE_ID, (
        f"{name} must bake the run-identity label: the share release's uninstall scopes by it"
    )
    spec = user["spec"]
    assert spec["authentication"] == {"type": "scram-sha-512"}, f"{name} must use SCRAM-SHA-512"
    assert spec["authorization"]["type"] == "simple", f"{name} must use simple authorization"
    rendered = [acl(entry) for entry in spec["authorization"]["acls"]]
    assert rendered == acls, f"{name} ACLs mismatch:\nrendered: {rendered}\nexpected: {acls}"


def check_base_profile() -> None:
    """(a) The plain vcluster-ci render produces no Route and no KafkaUser."""
    docs = render("vmaas")
    assert not of_kind(docs, "Route"), "the vcluster variant must render no Route by itself"
    assert not of_kind(docs, "KafkaUser"), "the shared Kafka renders no KafkaUser by itself"
    # The in-cluster copy-secret Job must not appear either: kafka.enabled is
    # false in the vcluster-ci profile.
    assert not [doc for doc in of_kind(docs, "Job") if "copy-fulfillment-kafka" in doc["metadata"]["name"]], (
        "the copy-fulfillment-kafka Job must not render with kafka.enabled=false"
    )
    # The share gate defaults off: no share-release artifact renders.
    assert not [doc for doc in docs if "route-reconcile" in doc.get("metadata", {}).get("name", "")], (
        "the share release's reconcile Job must not render outside share mode"
    )
    # The suite layer keeps VMaaS on and BMF off.
    assert not [doc for doc in docs if doc.get("metadata", {}).get("name") == "bmf-operator-controller-manager"], (
        "the vmaas suite layer must not deploy the BMF operator"
    )


def check_remote_users() -> None:
    """(b) kafka.remoteUsers.enabled renders exactly the three run-prefixed KafkaUsers."""
    docs = render("vmaas", "--set", "kafka.remoteUsers.enabled=true")
    users = of_kind(docs, "KafkaUser")
    assert sorted(user["metadata"]["name"] for user in users) == [
        f"{INSTANCE_ID}-fulfillment-service",
        f"{INSTANCE_ID}-osac-metering",
        f"{INSTANCE_ID}-osac-metering-echo-adapter",
    ], f"unexpected KafkaUsers: {[user['metadata']['name'] for user in users]}"
    assert not of_kind(docs, "Route"), "remoteUsers must not render Routes"

    check_kafka_user(
        docs,
        f"{INSTANCE_ID}-fulfillment-service",
        [
            expected_acl("topic", f"{INSTANCE_ID}.events.", "prefix", ["Create", "Write", "Read", "Describe", "DescribeConfigs"]),
            expected_acl("group", f"{INSTANCE_ID}.system.", "prefix", ["Read", "Describe"]),
            expected_acl("cluster", "kafka-cluster", "literal", ["IdempotentWrite"]),
        ],
    )
    check_kafka_user(
        docs,
        f"{INSTANCE_ID}-osac-metering",
        [
            expected_acl("topic", f"{INSTANCE_ID}.events.", "prefix", ["Read", "Describe"]),
            expected_acl("topic", f"{INSTANCE_ID}.metering.heartbeat.", "prefix", ["Create", "Read", "Write", "Describe", "DescribeConfigs"]),
            expected_acl("topic", f"{INSTANCE_ID}.metering.dlq.", "prefix", ["Create", "Describe", "DescribeConfigs"]),
        ],
    )
    check_kafka_user(
        docs,
        f"{INSTANCE_ID}-osac-metering-echo-adapter",
        [
            expected_acl("topic", f"{INSTANCE_ID}.metering.heartbeat.", "prefix", ["Read", "Describe"]),
            expected_acl("topic", f"{INSTANCE_ID}.metering.inference", "literal", ["Read", "Describe"]),
            expected_acl("topic", "osac.metering.inference", "prefix", ["Read", "Describe"]),
            expected_acl("topic", f"{INSTANCE_ID}.metering.dlq.", "prefix", ["Write", "Describe"]),
            expected_acl("topic", f"{INSTANCE_ID}.metering.inference.dlq", "literal", ["Write", "Describe"]),
            expected_acl("group", f"{INSTANCE_ID}-osac-metering-echo-adapter", "literal", ["Read"]),
        ],
    )
    # No in-cluster copy-secret Job in the remote render.
    assert not [doc for doc in of_kind(docs, "Job") if "copy-fulfillment-kafka" in doc["metadata"]["name"]], (
        "the remoteUsers render must not produce the in-cluster copy-secret Job"
    )


def check_route(
    docs: list[dict[str, Any]],
    name: str,
    host: str,
    service: str,
    port: str,
    termination: str,
    insecure_policy: str,
) -> None:
    route = resource(docs, "Route", name)
    metadata = route["metadata"]
    assert metadata["namespace"] == HOST_NAMESPACE, f"{name} must land in {HOST_NAMESPACE}"
    assert metadata["labels"]["osac.openshift.io/instance"] == INSTANCE_ID, f"{name} must carry the instance label"
    spec = route["spec"]
    assert spec["host"] == host, f"{name} host mismatch: {spec['host']}"
    assert spec["to"] == {"kind": "Service", "name": service, "weight": 100}, f"{name} backend mismatch"
    assert spec["port"]["targetPort"] == port, f"{name} port mismatch"
    assert spec["tls"] == {
        "termination": termination,
        "insecureEdgeTerminationPolicy": insecure_policy,
    }, f"{name} TLS mismatch: {spec['tls']}"
    assert spec["wildcardPolicy"] == "None", f"{name} wildcardPolicy mismatch"


def check_remote_routes() -> None:
    """(c) service.remoteRoutes.enabled renders exactly the four outer-cluster Routes."""
    docs = render(
        "vmaas",
        "--set",
        "service.remoteRoutes.enabled=true",
        "--set-string",
        f"service.remoteRoutes.namespace={HOST_NAMESPACE}",
    )
    routes = of_kind(docs, "Route")
    assert sorted(route["metadata"]["name"] for route in routes) == [
        "fulfillment-api",
        "fulfillment-internal-api",
        "osac-metering-echo-adapter",
        "osac-ui",
    ], f"unexpected Routes: {[route['metadata']['name'] for route in routes]}"
    assert not of_kind(docs, "KafkaUser"), "remoteRoutes must not render KafkaUsers"

    check_route(
        docs,
        "fulfillment-api",
        f"fulfillment-api-{INSTANCE_ID}.{CLUSTER_DOMAIN}",
        f"fulfillment-api-x-osac-x-{INSTANCE_ID}",
        "external-api",
        "passthrough",
        "None",
    )
    check_route(
        docs,
        "fulfillment-internal-api",
        f"fulfillment-internal-api-{INSTANCE_ID}.{CLUSTER_DOMAIN}",
        f"fulfillment-internal-api-x-osac-x-{INSTANCE_ID}",
        "internal-api",
        "passthrough",
        "None",
    )
    check_route(
        docs,
        "osac-ui",
        f"osac-ui-{INSTANCE_ID}.{CLUSTER_DOMAIN}",
        f"osac-ui-x-osac-x-{INSTANCE_ID}",
        "http",
        "edge",
        "Redirect",
    )
    check_route(
        docs,
        "osac-metering-echo-adapter",
        f"osac-metering-echo-adapter-{INSTANCE_ID}.{CLUSTER_DOMAIN}",
        f"osac-metering-echo-adapter-x-osac-x-{INSTANCE_ID}",
        "http",
        "edge",
        "Allow",
    )


def check_share_release() -> None:
    """(c+) The share release renders exactly the run's remote share.

    values/vcluster-ci/share.yaml turns every component off; the render the
    share install applies must contain exactly the run's KafkaUsers (with
    the run-identity label baked in, replacing the post-apply labeling
    loop), its KafkaTopics, its four Routes and the post-install
    route-reconcile hook Job with its RBAC. Anything else would be deployed
    into the outer cluster's osac-kafka namespace.
    """
    docs = render_share()

    reconcile = f"{SHARE_RELEASE}-osac-route-reconcile"
    expected = {
        ("KafkaUser", f"{INSTANCE_ID}-fulfillment-service"),
        ("KafkaUser", f"{INSTANCE_ID}-osac-metering"),
        ("KafkaUser", f"{INSTANCE_ID}-osac-metering-echo-adapter"),
        *[
            ("KafkaTopic", f"{INSTANCE_ID}.events.{tenant}")
            for tenant in ("osac", "shared", "system", "tenant1", "tenant2")
        ],
        # The run's inference topics: the adapters' consumer group
        # subscribes to the inference topic, so it must exist and be
        # run-scoped before the group forms.
        ("KafkaTopic", f"{INSTANCE_ID}.metering.inference"),
        ("KafkaTopic", f"{INSTANCE_ID}.metering.inference.dlq"),
        ("Route", "fulfillment-api"),
        ("Route", "fulfillment-internal-api"),
        ("Route", "osac-ui"),
        ("Route", "osac-metering-echo-adapter"),
        ("Job", reconcile),
        ("ServiceAccount", reconcile),
        ("Role", reconcile),
        ("RoleBinding", reconcile),
    }
    rendered = {(doc["kind"], doc["metadata"]["name"]) for doc in docs}
    assert rendered == expected, (
        f"the share render must contain exactly the run's share:\n"
        f"extra: {sorted(rendered - expected)}\n"
        f"missing: {sorted(expected - rendered)}"
    )

    # The reconcile Job runs on the outer OpenShift cluster: a pinned
    # runAsUser/fsGroup outside the namespace's pre-allocated UID range
    # makes the SCC refuse the pod outright (live-verified: the Job sat
    # 15 minutes in FailedCreate until its deadline killed it).
    reconcile_doc = resource(docs, "Job", reconcile)
    pod_sc = reconcile_doc["spec"]["template"]["spec"].get("securityContext", {})
    assert "runAsUser" not in pod_sc and "fsGroup" not in pod_sc, (
        "the reconcile Job must let the SCC assign UIDs, not pin them"
    )
    assert pod_sc.get("seccompProfile", {}).get("type") == "RuntimeDefault", (
        "the reconcile Job's pod must satisfy PodSecurity restricted"
    )

    # The Kafka CRs land in the shared Kafka namespace with the run-identity
    # label (the old post-apply labeling loop) baked into the users too.
    for doc in [*of_kind(docs, "KafkaUser"), *of_kind(docs, "KafkaTopic")]:
        assert doc["metadata"]["namespace"] == KAFKA_NAMESPACE, (
            f"{doc['metadata']['name']} must land in {KAFKA_NAMESPACE}"
        )
        assert doc["metadata"]["labels"]["osac.openshift.io/instance"] == INSTANCE_ID, (
            f"{doc['metadata']['name']} must carry the run-identity label"
        )

    # The four Routes keep the pinned shapes of the render they replace:
    # hosts, predicted syncer backends, TLS terminations.
    check_route(
        docs,
        "fulfillment-api",
        f"fulfillment-api-{INSTANCE_ID}.{CLUSTER_DOMAIN}",
        f"fulfillment-api-x-osac-x-{INSTANCE_ID}",
        "external-api",
        "passthrough",
        "None",
    )
    check_route(
        docs,
        "fulfillment-internal-api",
        f"fulfillment-internal-api-{INSTANCE_ID}.{CLUSTER_DOMAIN}",
        f"fulfillment-internal-api-x-osac-x-{INSTANCE_ID}",
        "internal-api",
        "passthrough",
        "None",
    )
    check_route(
        docs,
        "osac-ui",
        f"osac-ui-{INSTANCE_ID}.{CLUSTER_DOMAIN}",
        f"osac-ui-x-osac-x-{INSTANCE_ID}",
        "http",
        "edge",
        "Redirect",
    )
    check_route(
        docs,
        "osac-metering-echo-adapter",
        f"osac-metering-echo-adapter-{INSTANCE_ID}.{CLUSTER_DOMAIN}",
        f"osac-metering-echo-adapter-x-osac-x-{INSTANCE_ID}",
        "http",
        "edge",
        "Allow",
    )

    # The reconcile hook Job: a post-install/post-upgrade hook in the
    # release namespace, running the cliImage with the release's own
    # ServiceAccount.
    job = resource(docs, "Job", reconcile)
    assert job["metadata"]["namespace"] == KAFKA_NAMESPACE, (
        "the reconcile Job must run in the release namespace on the outer cluster"
    )
    annotations = job["metadata"]["annotations"]
    assert annotations["helm.sh/hook"] == "post-install,post-upgrade", (
        "the reconcile Job must fire on install and on the post-install-osac re-run"
    )
    assert annotations["helm.sh/hook-weight"] == "10"
    assert annotations["helm.sh/hook-delete-policy"] == "before-hook-creation,hook-succeeded"
    pod = job["spec"]["template"]["spec"]
    assert pod["serviceAccountName"] == reconcile
    container = pod["containers"][0]
    assert container["command"][:3] == ["/bin/bash", "-euo", "pipefail"], (
        "the reconcile Job must run its script under strict bash"
    )
    script = container["command"][-1]

    # The RBAC: the ServiceAccount lives in the release namespace, the Role
    # and RoleBinding are scoped to the run's host namespace and grant
    # exactly the route patching and service discovery the script does.
    assert resource(docs, "ServiceAccount", reconcile)["metadata"]["namespace"] == KAFKA_NAMESPACE
    role = resource(docs, "Role", reconcile)
    assert role["metadata"]["namespace"] == HOST_NAMESPACE, (
        "the reconcile Role must be scoped to the run's host namespace"
    )
    granted = {
        (tuple(rule["apiGroups"]), tuple(rule["resources"]), tuple(sorted(rule["verbs"])))
        for rule in role["rules"]
    }
    assert (("route.openshift.io",), ("routes",), ("get", "list", "patch")) in granted, (
        "the reconcile Role must allow reading and patching the run's Routes"
    )
    assert ((("",), ("services",), ("get", "list"))) in granted, (
        "the reconcile Role must allow listing services for backend discovery"
    )
    binding = resource(docs, "RoleBinding", reconcile)
    assert binding["metadata"]["namespace"] == HOST_NAMESPACE
    assert binding["subjects"] == [
        {"kind": "ServiceAccount", "name": reconcile, "namespace": KAFKA_NAMESPACE}
    ], "the RoleBinding must bind the release namespace's ServiceAccount"

    # The script carries both phases of publish-routes.sh: label-scoped route
    # discovery, the syncer's -x- name with the ambiguity check, the
    # predicted-name fallback for the pre-install render, and the Admitted
    # wait that gates the console-proxy's JWKS fetch.
    assert f"osac.openshift.io/instance=${{INSTANCE_ID}}" in script, (
        "the reconcile script must select the run's Routes by the instance label"
    )
    assert '"${component}-x-"*' in script, (
        "the reconcile script must discover the syncer's -x- suffixed service"
    )
    assert "ambiguously" in script, "the reconcile script must fail on an ambiguous service match"
    assert "-x-osac-x-${INSTANCE_ID}" in script, (
        "the reconcile script must fall back to the syncer's predicted service name"
    )
    assert "conditions[?(@.type==\"Admitted\")].status" in script, (
        "the reconcile script must wait for the router to admit the Routes"
    )
    assert "did not report Admitted=True within 120s" in script, (
        "the reconcile script must fail loudly when a Route never admits"
    )


def check_aap_identity() -> None:
    """(d) The operator's AAP organization and template prefix follow global.instanceId."""
    with_id = render("vmaas")
    operator = resource(with_id, "Deployment", "osac-operator")
    assert env_value(operator, "OSAC_AAP_ORGANIZATION") == INSTANCE_ID, (
        "the operator's AAP organization must resolve to global.instanceId"
    )
    assert env_value(operator, "OSAC_AAP_TEMPLATE_PREFIX") == INSTANCE_ID, (
        "the operator's AAP template prefix must resolve to global.instanceId"
    )

    # Without an instance id the identity stays "osac": the prefix env keeps
    # its literal default and the organization env stays unset for the
    # manager binary's own "osac" default.
    without_id = render("vmaas", "--set-string", "global.instanceId=", "--set-string", "global.eventTopicPrefix=")
    operator = resource(without_id, "Deployment", "osac-operator")
    assert env_value(operator, "OSAC_AAP_TEMPLATE_PREFIX") == "osac"
    assert env_value(operator, "OSAC_AAP_ORGANIZATION", default="osac") == "osac"


def check_publish_hook_credential_guard() -> None:
    """(d) The publish-templates hook verifies the job credential exists before launching.

    Container groups reference the <instanceId>-vcluster credential; a missing
    one means every AAP job pod launches credential-less on the AAP's own
    cluster and hangs pending. The hook must fail loudly instead -- checking
    the credential is a run-time guard against a stale or misbehaving
    bootstrap image, which silently skips creating it.
    """
    with_id = render("vmaas")
    hook = resource(with_id, "Job", "osac-publish-templates")
    script = hook["spec"]["template"]["spec"]["containers"][0]["command"][-1]
    assert f'JOB_CREDENTIAL="{INSTANCE_ID}-vcluster"' in script, (
        "the publish-templates hook must resolve the derived job credential"
    )
    assert "credentials/?name=${JOB_CREDENTIAL}" in script, (
        "the publish-templates hook must verify the job credential in the AAP before launching"
    )

    # Without an instance id there is no derived credential to verify.
    without_id = render_no_id()
    hook = resource(without_id, "Job", "osac-publish-templates")
    script = hook["spec"]["template"]["spec"]["containers"][0]["command"][-1]
    assert "JOB_CREDENTIAL=" not in script, (
        "the publish-templates hook must not reference a job credential without an instance id"
    )


def check_aap_deprovision_hook() -> None:
    """(d) The aap chart renders the deprovision as a pre-delete hook Job.

    The down flow's `helm uninstall osac` fires it while the release's
    Secrets still exist -- pre-delete, not post-delete: the config-as-code
    Secret holds the creation environment and the admin-password Secret
    holds the AAP login. It must reuse the bootstrap job's image (the
    collection build that provisioned the objects) and replay the creation
    environment verbatim, so the remove path cannot drift from the create
    path. It needs no ServiceAccount or init containers: it only talks to
    the AAP API over HTTPS, and the Secrets it references are kubelet-
    resolved env, not oc-polled.
    """
    docs = render("vmaas")
    job = resource(docs, "Job", "osac-aap-deprovision")
    annotations = job["metadata"]["annotations"]
    assert annotations["helm.sh/hook"] == "pre-delete", (
        "the deprovision job must run before helm removes the release's Secrets"
    )
    assert annotations["helm.sh/hook-weight"] == "-10"
    assert annotations["helm.sh/hook-delete-policy"] == "before-hook-creation"
    assert annotations["helm.sh/hook-output-log-policy"] == "hook-failed"

    pod_spec = job["spec"]["template"]["spec"]
    container = pod_spec["containers"][0]
    assert container["image"] == "quay.io/example/osac-aap:vc-e2e-render-test", (
        "the deprovision job must run the same image as the bootstrap job"
    )
    assert container["args"] == ["ansible-playbook", "osac.config_as_code.deprovision"]
    assert container["envFrom"] == [{"secretRef": {"name": "config-as-code-ig"}}], (
        "the deprovision must replay the creation environment verbatim"
    )
    env = {entry["name"]: entry for entry in container["env"]}
    assert env["AAP_PASSWORD"]["valueFrom"]["secretKeyRef"] == {
        "name": "osac-aap-admin-password",
        "key": "password",
    }
    # The vcluster-ci render targets an external AAP, so the job verifies
    # it through the mounted CI CA bundle.
    assert env["SSL_CERT_FILE"]["value"] == "/etc/ca-bundle/bundle.pem"
    assert env["REQUESTS_CA_BUNDLE"]["value"] == "/etc/ca-bundle/bundle.pem"
    assert "serviceAccountName" not in pod_spec, (
        "the deprovision job talks to the AAP API, not Kubernetes"
    )
    assert "initContainers" not in pod_spec, (
        "at uninstall time the Secrets the job references already exist"
    )

    # The same gate as the bootstrap job: a release that never ran
    # config-as-code has nothing to deprovision.
    disabled = render("vmaas", "--set", "aap.bootstrap.enabled=false")
    assert not [doc for doc in of_kind(disabled, "Job") if doc["metadata"]["name"] == "osac-aap-deprovision"], (
        "the deprovision job must be gated on aap.bootstrap.enabled"
    )


def check_floating_image_guard() -> None:
    """(d) A vcluster run refuses a floating bootstrap image at render time.

    The floating :latest tracks main, which predates the vcluster credential
    and schedule-toggle mechanisms; a stale bootstrap image silently ignores
    the env vars the chart renders and the run half-installs.
    """
    for floating in ("ghcr.io/osac-project/osac-aap:latest", "quay.io/example/osac-aap"):
        command = [
            os.environ.get("HELM_BIN", "helm"),
            "template",
            "osac",
            str(CHART),
            "--values",
            str(INSTALLER / "values/vmaas-ci/instance.yaml"),
            "--values",
            str(INSTALLER / "values/vcluster-ci/instance.yaml"),
            *OVERLAY_SETS,
            "--set",
            f"aap.bootstrap.image={floating}",
        ]
        result = subprocess.run(command, check=False, capture_output=True, text=True)
        assert result.returncode and "floating reference" in result.stderr, (
            f"a vcluster render must reject the floating bootstrap image {floating}"
        )


def check_derived_names() -> None:
    """(d+) Every run-named value derives from global.instanceId, and falls back without one."""
    issuer = f"https://keycloak-keycloak.{CLUSTER_DOMAIN}/realms/{INSTANCE_ID}"
    with_id = render("vmaas")

    grpc = resource(with_id, "Deployment", "fulfillment-grpc-server")
    assert volume_secret_names(grpc, "kafka") == [f"{INSTANCE_ID}-fulfillment-service-kafka"], (
        "the kafka connection secret must derive from global.instanceId"
    )
    assert volume_secret_names(grpc, "database") == [f"{INSTANCE_ID}-db-config", f"{INSTANCE_ID}-db-client-cert"], (
        "the database connection secrets must derive off osac.pgPrefix"
    )
    assert arg_value(grpc, "--kafka-topic-prefix=") == f"{INSTANCE_ID}.events.", (
        "an empty eventTopicPrefix must default to <instanceId>.events."
    )
    assert arg_value(grpc, "--vault-namespace=") == INSTANCE_ID, (
        "the vault namespace must default to global.instanceId"
    )
    assert arg_value(grpc, "--grpc-authn-trusted-token-issuers=") == issuer, (
        "the issuer realm must derive from global.instanceId"
    )

    controller = resource(with_id, "Deployment", "fulfillment-controller")
    for volume in ("credentials", "idp-credentials", "vault-credentials"):
        assert volume_secret_names(controller, volume) == [f"{INSTANCE_ID}-fulfillment-controller-credentials"], (
            f"the controller's {volume} must derive from global.instanceId"
        )

    operator = resource(with_id, "Deployment", "osac-operator")
    assert env_secret_name(operator, "OSAC_FULFILLMENT_CLIENT_ID") == f"{INSTANCE_ID}-fulfillment-controller-credentials", (
        "the operator's controller-credentials secret must derive from global.instanceId"
    )

    metering = resource(with_id, "Deployment", "osac-metering")
    assert volume_secret_names(metering, "database") == [
        f"{INSTANCE_ID}-db-metering-config",
        f"{INSTANCE_ID}-db-metering-client-cert",
    ], "the metering database secrets must derive off osac.pgPrefix"
    assert env_value(metering, "KAFKA_EVENT_TOPIC_PREFIX") == f"{INSTANCE_ID}.events.", (
        "metering's topic prefix must default to <instanceId>.events."
    )

    ui = resource(with_id, "Deployment", "osac-ui")
    assert env_secret_name(ui, "OIDC_SERVICE_CLIENT_ID") == f"{INSTANCE_ID}-osac-ui-backend-credentials", (
        "the UI backend credentials secret must derive from global.instanceId"
    )

    operator_config = resource(with_id, "ConfigMap", "osac-fulfillment-config")
    assert operator_config["data"]["OSAC_FULFILLMENT_ISSUER_URL"] == issuer
    assert operator_config["data"]["OSAC_FULFILLMENT_CLIENT_ID_SECRET_NAME"] == f"{INSTANCE_ID}-fulfillment-controller-credentials"

    config_as_code = resource(with_id, "Secret", "config-as-code-ig")
    assert config_as_code["stringData"]["AAP_JOB_CREDENTIAL"] == f"{INSTANCE_ID}-vcluster", (
        "the AAP job credential must default to <instanceId>-vcluster"
    )
    assert config_as_code["stringData"]["OSAC_INSTANCE_ID"] == INSTANCE_ID

    # Without an instance id every derived name falls back to the unprefixed
    # default, so this profile renders exactly like vmaas-ci.
    without_id = render("vmaas", "--set-string", "global.instanceId=", "--set-string", "global.eventTopicPrefix=")
    grpc = resource(without_id, "Deployment", "fulfillment-grpc-server")
    assert volume_secret_names(grpc, "kafka") == ["fulfillment-service-kafka"]
    assert volume_secret_names(grpc, "database") == ["osac-db-config", "osac-db-client-cert"]
    assert arg_value(grpc, "--kafka-topic-prefix=") == "osac.events."
    assert arg_value(grpc, "--vault-namespace=") == "osac"
    assert arg_value(grpc, "--grpc-authn-trusted-token-issuers=") == f"https://keycloak-keycloak.{CLUSTER_DOMAIN}/realms/osac"

    controller = resource(without_id, "Deployment", "fulfillment-controller")
    assert volume_secret_names(controller, "credentials") == ["fulfillment-controller-credentials"]

    operator = resource(without_id, "Deployment", "osac-operator")
    assert env_secret_name(operator, "OSAC_FULFILLMENT_CLIENT_ID") == "fulfillment-controller-credentials"

    metering = resource(without_id, "Deployment", "osac-metering")
    assert volume_secret_names(metering, "database") == ["osac-db-metering-config", "osac-db-metering-client-cert"]
    assert env_value(metering, "KAFKA_EVENT_TOPIC_PREFIX") == "osac.events."

    ui = resource(without_id, "Deployment", "osac-ui")
    assert env_secret_name(ui, "OIDC_SERVICE_CLIENT_ID") == "osac-ui-backend-credentials"

    operator_config = resource(without_id, "ConfigMap", "osac-fulfillment-config")
    assert operator_config["data"]["OSAC_FULFILLMENT_ISSUER_URL"] == f"https://keycloak-keycloak.{CLUSTER_DOMAIN}/realms/osac"
    assert operator_config["data"]["OSAC_FULFILLMENT_CLIENT_ID_SECRET_NAME"] == "fulfillment-controller-credentials"

    config_as_code = resource(without_id, "Secret", "config-as-code-ig")
    assert "AAP_JOB_CREDENTIAL" not in config_as_code["stringData"], (
        "without an instance id no AAP job credential is derived"
    )

    # The vcluster bearer-token Secret wiring: set, the env var reaches the
    # config-as-code secret and the bootstrap job; unset, neither appears.
    with_secret = render(
        "vmaas",
        "--set-string",
        f"aap.configAsCode.vclusterCredential.secretName={INSTANCE_ID}-vcluster-token",
    )
    config_as_code = resource(with_secret, "Secret", "config-as-code-ig")
    assert config_as_code["stringData"]["AAP_VCLUSTER_CREDENTIAL_SECRET"] == f"{INSTANCE_ID}-vcluster-token"
    bootstrap = next(doc for doc in with_secret if doc.get("kind") == "Job" and "bootstrap" in doc["metadata"]["name"])
    bootstrap_env = [
        env["name"]
        for container in bootstrap["spec"]["template"]["spec"]["containers"]
        for env in container.get("env", [])
    ]
    assert "AAP_VCLUSTER_BEARER_TOKEN" in bootstrap_env, (
        "the bootstrap job must mount the vcluster bearer token when the secret is configured"
    )
    # Without the credential secret configured, the bootstrap job does
    # not mount the token env (the playbook's assert is the backstop).
    # The cross-field check means an instanceId render without the secret
    # fails outright, so probe the no-instanceId shape: no derived
    # credential, no token env.
    plain = render_no_id()
    bootstrap = next(doc for doc in plain if doc.get("kind") == "Job" and "bootstrap" in doc["metadata"]["name"])
    bootstrap_env = [
        env["name"]
        for container in bootstrap["spec"]["template"]["spec"]["containers"]
        for env in container.get("env", [])
    ]
    assert "AAP_VCLUSTER_BEARER_TOKEN" not in bootstrap_env, (
        "the bootstrap job must not mount a vcluster bearer token by default"
    )


def check_hook_scc_shapes() -> None:
    """(d) Hook pods never carry the required-scc annotation in a vcluster render.

    helm renders a vcluster install against plain Kubernetes, so the
    UID-pinning security context renders too; if the openshift.io/required-scc
    annotation rides along, the host cluster's SCC admission rejects the
    pinned 1000/1000 and the synced hook pod stays Pending forever
    (live-verified: create-network-class SyncError). Without the annotation
    the host admits the pod through nonroot-v2.
    """
    with_id = render("vmaas")
    for name in ("create-network-class", "register-local-storage"):
        job = resource(with_id, "Job", name)
        annotations = job["spec"]["template"]["metadata"].get("annotations", {})
        assert "openshift.io/required-scc" not in annotations, (
            f"the {name} hook must not pin an SCC in a vcluster render: the host "
            "would reject the pinned UIDs the annotation's UID-range enforcement forbids"
        )
        context = job["spec"]["template"]["spec"]["securityContext"]
        assert context.get("runAsUser") == 1000 and context.get("fsGroup") == 1000, (
            f"the {name} hook must pin non-root UIDs when rendering for non-OpenShift"
        )


def check_db_drop_hook() -> None:
    """(f) The db-drop post-delete hook mirrors db-init's declarations.

    The drop of the run's databases is db-init's inverse: same
    declarations, same connection machinery, colocated in the chart so
    the inverse cannot drift from the create. Every db-drop resource
    must carry the post-delete hook annotation (the drop fires on helm
    uninstall, never on bare namespace deletion), keep db-init's hook
    weights, and the Job must run the drop script with db-init's env
    contract -- failing loudly when a database survives.
    """
    docs = render("vmaas")
    weights = {
        ("Certificate", "osac-db-drop"): "-5",
        ("Job", "osac-db-drop"): "5",
        ("ConfigMap", "osac-db-drop-scripts"): "-6",
        ("ServiceAccount", "osac-db-drop"): "-6",
        ("Role", "osac-db-drop"): "-6",
        ("RoleBinding", "osac-db-drop"): "-6",
    }
    for (kind, name), weight in weights.items():
        doc = resource(docs, kind, name)
        annotations = doc["metadata"]["annotations"]
        assert annotations["helm.sh/hook"] == "post-delete", (
            f"{kind}/{name} must be a post-delete hook"
        )
        assert annotations["helm.sh/hook-weight"] == weight, (
            f"{kind}/{name} must keep db-init's hook weight {weight}"
        )

    job = resource(docs, "Job", "osac-db-drop")
    container = job["spec"]["template"]["spec"]["containers"][0]
    assert container["command"] == ["/bin/bash", "/scripts/db-drop.sh"], (
        "the db-drop Job must run the chart's drop script"
    )
    env = {entry["name"]: entry.get("value", "") for entry in container["env"]}
    assert env["INSTANCE_PREFIX"] == INSTANCE_ID, (
        "the drop must target the run's own prefix, like db-init"
    )
    assert env["PGUSER"] == "postgres"

    scripts = resource(docs, "ConfigMap", "osac-db-drop-scripts")["data"]["db-drop.sh"]
    assert "DROP DATABASE IF EXISTS" in scripts and "WITH (FORCE)" in scripts, (
        "the drop script must drop both databases with WITH (FORCE)"
    )
    assert "SELECT 1 FROM pg_database WHERE datname IN" in scripts, (
        "the drop script must verify absence and fail the hook on a survivor"
    )


def check_suite_layers() -> None:
    """(e) The bmaas and caas layers select their suite's toggles."""

    # bmf.metal3.namespace and bmf.env.aapTemplatePrefix derive from
    # global.instanceId in the suite layers, so no per-run --set is needed.
    bmaas = render("bmaas")
    resource(bmaas, "Deployment", "bmf-operator-controller-manager")
    resource(bmaas, "ConfigMap", "cluster-fulfillment-ig")
    assert not [doc for doc in of_kind(bmaas, "Job") if doc["metadata"]["name"] == "seed-cluster-versions"], (
        "the bmaas layer must not seed cluster versions"
    )

    caas = render("caas")
    resource(caas, "Deployment", "bmf-operator-controller-manager")
    resource(caas, "ConfigMap", "cluster-fulfillment-ig")
    resource(caas, "Job", "seed-cluster-versions")

    # Both suites derive the run's BMF wiring from global.instanceId.
    for suite, docs in (("bmaas", bmaas), ("caas", caas)):
        bmf = resource(docs, "Deployment", "bmf-operator-controller-manager")
        assert env_value(bmf, "OSAC_AAP_TEMPLATE_PREFIX") == INSTANCE_ID, (
            f"the {suite} layer must derive the BMF AAP template prefix from global.instanceId"
        )
        volumes = bmf["spec"]["template"]["spec"]["volumes"]
        secret_api = next(v for v in volumes if v["name"] == "secret-api-client-credentials")
        assert secret_api["secret"]["secretName"] == f"{INSTANCE_ID}-fulfillment-controller-credentials", (
            f"the {suite} layer must derive the BMF credentials secret from global.instanceId"
        )
        inventory = resource(docs, "Secret", "osac-inventory-config")
        metal3_namespace = inventory["stringData"]["inventory.yaml"].split("namespace: ")[-1].strip().strip('"')
        assert metal3_namespace == f"{INSTANCE_ID}-hosts", (
            f"the {suite} layer must derive the metal3 namespace from global.instanceId"
        )

    # Both layers still render no ingress or Kafka users of their own.
    for suite, docs in (("bmaas", bmaas), ("caas", caas)):
        assert not of_kind(docs, "Route"), f"the {suite} layer must not render Routes by itself"
        assert not of_kind(docs, "KafkaUser"), f"the {suite} layer must not render KafkaUsers by itself"


def main() -> None:
    check_base_profile()
    check_remote_users()
    check_remote_routes()
    check_share_release()
    check_aap_identity()
    check_publish_hook_credential_guard()
    check_aap_deprovision_hook()
    check_floating_image_guard()
    check_hook_scc_shapes()
    check_db_drop_hook()
    check_derived_names()
    check_suite_layers()
    print("vcluster render checks passed.")


if __name__ == "__main__":
    try:
        main()
    except AssertionError as exc:
        print(f"FAILED: {exc}", file=sys.stderr)
        sys.exit(1)
