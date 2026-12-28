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

The per-run AAP release (<run>-aap, values/vcluster-ci/aap.yaml) moves the
osac-aap subchart out of the in-vcluster install: installed during
vcluster-up, its config-as-code bootstrap overlaps install-osac's rollout
instead of running as install-osac's post-install hook after every workload
turned Ready. This test pins both halves of the split: the in-vcluster
render renders NO AAP subchart object (the umbrella's publish-templates
hook stays, now polling for the backgrounded bootstrap's outputs), and the
aap render contains exactly the AAP machinery the in-vcluster install used
to carry -- the bootstrap, create-token and deprovision hook Jobs, the
config-as-code Secrets, the instance groups, the ServiceAccounts and the
secret-reader ConfigMap -- with the suite layers contributing their own
instance-group settings.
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
# The aap release's namespace inside the run's vcluster: the release
# namespace the bootstrap's staged inputs (admin password, vcluster token,
# secret reader) live in.
OSAC_NAMESPACE = "osac"
SHARE_RELEASE = f"{INSTANCE_ID}-share"
AAP_RELEASE = f"{INSTANCE_ID}-aap"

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


def render_aap(suite: str = "vmaas", *extra: str) -> list[dict[str, Any]]:
    """Render the per-run AAP release the way its install command does.

    The aap install (scripts/vcluster/vcluster-run.sh's install-aap phase,
    backgrounded) layers the same stack the install command uses -- the
    suite profile, the run layer and the suite's run delta -- plus the
    per-run overlay, with the aap mode (values/vcluster-ci/aap.yaml) last
    so its component switches win. It installs into the vcluster's osac
    namespace under the <run>-aap release name the bootstrap, token and
    deprovision Jobs' fullname derive from.
    """
    command = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        AAP_RELEASE,
        str(CHART),
        "--namespace",
        OSAC_NAMESPACE,
        "--values",
        str(INSTALLER / f"values/{suite}-ci/instance.yaml"),
        "--values",
        str(INSTALLER / "values/vcluster-ci/instance.yaml"),
    ]
    if suite != "vmaas":
        command += ["--values", str(INSTALLER / f"values/vcluster-ci/{suite}.yaml")]
    command += [
        *OVERLAY_SETS,
        "--values",
        str(INSTALLER / "values/vcluster-ci/aap.yaml"),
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
    # The AAP split: aap.enabled=false in the run layer means the main
    # render carries NONE of the AAP machinery -- every object below moves
    # to the <run>-aap release (check_aap_release), and a leftover here
    # would collide with that release's objects at install time ("rendered
    # manifests contain a resource that already exists").
    for name in (
        # The subchart's fullname-derived hook Jobs and RBAC.
        "osac-aap-bootstrap", "osac-aap-create-token", "osac-aap-deprovision",
        "osac-aap-bootstrap-state", "osac-aap-read-admin-secret",
        "osac-aap-record-bootstrap-state",
        # The subchart's literal-named objects.
        "config-as-code-ig", "cluster-fulfillment-ig", "network-fulfillment-ig",
        "storage-operations-ig", "publish-templates-ig",
        "osac-sa", "osac-clusterorder-reader", "template-publisher",
        "osac-fulfillment-trust-sync",
    ):
        assert not [doc for doc in docs if doc.get("metadata", {}).get("name") == name], (
            f"{name} must not render in the in-vcluster install: the AAP machinery "
            "lives in the <run>-aap release"
        )
    # The umbrella's publish-templates hook STAYS with the in-vcluster
    # install (it needs the fulfillment API); the aap release must never
    # run it (its post-install wait on the fulfillment API would block the
    # bootstrap it exists to overlap).
    assert resource(docs, "Job", "osac-publish-templates") is not None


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
            expected_acl("topic", f"{INSTANCE_ID}.notifications.", "prefix", ["Create", "Write", "Describe", "DescribeConfigs"]),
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

    # The CaaS DNS guard must also stay out of the share release when a
    # suite profile enables the cluster-fulfillment instance group: the
    # bmaas overlay carries clusterFulfillment.enabled=true into the
    # share command's layering, and the guard validates against the
    # in-vcluster fulfillment API and ConfigMap — both unreachable from
    # the outer cluster's osac-kafka namespace (live-verified: the
    # guard rendered in the share release and failed the reconcile).
    bmaas_share = render_share(
        "--set", "aap.instanceGroups.clusterFulfillment.enabled=true",
    )
    guard_names = {
        doc["metadata"]["name"]
        for doc in bmaas_share
        if "caas-dns-guard" in doc.get("metadata", {}).get("name", "")
    }
    assert not guard_names, (
        "the CaaS DNS guard must not render in the share release even with clusterFulfillment enabled: "
        f"{guard_names}"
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
    """(d) The publish-templates hook polls (bounded) for the job credential.

    Container groups reference the <instanceId>-vcluster credential; a
    missing one means every AAP job pod launches credential-less on the
    AAP's own cluster and hangs pending. The <run>-aap release installs the
    bootstrap in the background during vcluster-up, so this hook (which
    runs in the in-vcluster install, after its workloads turn Ready) can
    start before the bootstrap created the credential: the check must be a
    bounded poll that fails loudly when the budget is exhausted, not a
    fail-fast refusal. Installs whose bootstrap ran in the same release
    (every non-vcluster install) pass on the first attempt.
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
    assert "POLL_ATTEMPTS=60" in script and "POLL_INTERVAL=10" in script, (
        "the publish-templates hook must bound its credential poll (60 x 10s)"
    )
    assert "did not become available within" in script, (
        "the publish-templates hook must fail loudly when the poll budget is exhausted"
    )
    assert "exit 1" in script

    # Without an instance id there is no derived credential to verify, so
    # the poll does not render; only the token fetch (whose Secret the
    # same release's create-token hook owns) remains.
    without_id = render_no_id()
    hook = resource(without_id, "Job", "osac-publish-templates")
    script = hook["spec"]["template"]["spec"]["containers"][0]["command"][-1]
    assert "JOB_CREDENTIAL=" not in script, (
        "the publish-templates hook must not reference a job credential without an instance id"
    )
    assert "POLL_ATTEMPTS" not in script, (
        "the credential poll must not render without an instance id"
    )
    assert "osac-aap-api-token secret is missing" in script, (
        "the no-credential shape must still fail loudly on a missing token Secret"
    )


def check_aap_release() -> None:
    """(c++) The aap release renders exactly the run's AAP machinery.

    values/vcluster-ci/aap.yaml turns every other component off; the render
    the backgrounded install-aap phase applies must contain exactly the
    osac-aap subchart's objects plus the umbrella's secret-reader ConfigMap
    (the bootstrap's realm input: the issuer the AAP's secret-reader
    credential authenticates against). Anything else would deploy alongside
    install-osac's objects and helm would refuse the duplicate. The
    literal-named objects keep the names the in-vcluster install used to
    create them, so every consumer -- the operator's token Secret, the
    publish-templates hook's ServiceAccount, the AAP job pods' envFrom --
    resolves them unchanged; only the fullname-derived hook Jobs re-name
    to <run>-aap (they are internal to the subchart and die with the
    vcluster).
    """
    docs = render_aap()

    expected = {
        ("ServiceAccount", "osac-sa"),
        ("ServiceAccount", "osac-clusterorder-reader"),
        ("ServiceAccount", "osac-fulfillment-trust-sync"),
        ("ServiceAccount", "template-publisher"),
        ("ServiceAccount", f"{AAP_RELEASE}-bootstrap"),
        ("ClusterRoleBinding", f"osac-sa-{OSAC_NAMESPACE}"),
        # The umbrella's secret-reader ConfigMap: config-as-code registers
        # the AAP's secret-reader credential against the run's realm.
        ("ConfigMap", "aap-fulfillment-secret-reader"),
        ("ConfigMap", "cluster-fulfillment-ig"),
        ("ConfigMap", "network-fulfillment-ig"),
        ("ConfigMap", "storage-operations-ig"),
        ("ConfigMap", "publish-templates-ig"),
        ("ConfigMap", f"{AAP_RELEASE}-bootstrap-state"),
        ("Job", f"{AAP_RELEASE}-bootstrap"),
        ("Job", f"{AAP_RELEASE}-create-token"),
        ("Job", f"{AAP_RELEASE}-deprovision"),
        ("Role", "osac-clusterorder-reader"),
        ("Role", f"{AAP_RELEASE}-read-admin-secret"),
        ("Role", f"{AAP_RELEASE}-record-bootstrap-state"),
        ("RoleBinding", "osac-clusterorder-reader"),
        ("RoleBinding", f"{AAP_RELEASE}-read-admin-secret"),
        ("RoleBinding", f"{AAP_RELEASE}-record-bootstrap-state"),
        ("Secret", "cluster-fulfillment-ig"),
        ("Secret", "config-as-code-ig"),
        ("Secret", "network-fulfillment-ig"),
        ("Secret", "storage-operations-ig"),
    }
    rendered = {(doc["kind"], doc["metadata"]["name"]) for doc in docs}
    assert rendered == expected, (
        f"the aap render must contain exactly the run's AAP machinery:\n"
        f"extra: {sorted(rendered - expected)}\n"
        f"missing: {sorted(expected - rendered)}"
    )

    # Everything namespaced lands in the release namespace (the vcluster's
    # osac), where the bootstrap's staged inputs live.
    for doc in docs:
        if doc["kind"] != "ClusterRoleBinding":
            assert doc["metadata"].get("namespace") == OSAC_NAMESPACE, (
                f"{doc['kind']}/{doc['metadata']['name']} must land in {OSAC_NAMESPACE}"
            )

    # The hook Jobs: the bootstrap (weight 10) and the create-token hook
    # (weight 15, so it runs after the bootstrap created the job
    # credential) fire post-install; the deprovision fires pre-delete.
    bootstrap = resource(docs, "Job", f"{AAP_RELEASE}-bootstrap")
    assert bootstrap["metadata"]["annotations"]["helm.sh/hook"] == "post-install,post-upgrade"
    assert bootstrap["metadata"]["annotations"]["helm.sh/hook-weight"] == "10"
    token = resource(docs, "Job", f"{AAP_RELEASE}-create-token")
    assert token["metadata"]["annotations"]["helm.sh/hook-weight"] == "15"
    deprovision = resource(docs, "Job", f"{AAP_RELEASE}-deprovision")
    assert deprovision["metadata"]["annotations"]["helm.sh/hook"] == "pre-delete"

    # The bootstrap Job: the pinned image (the floating-tag guard below
    # refuses anything else), the staged inputs as env, the external AAP
    # verified through the CA bundle.
    container = bootstrap["spec"]["template"]["spec"]["containers"][0]
    assert container["image"] == "quay.io/example/osac-aap:vc-e2e-render-test", (
        "the bootstrap job must run the pinned bootstrap image"
    )
    env = {entry["name"]: entry for entry in container["env"]}
    assert env["AAP_VCLUSTER_BEARER_TOKEN"]["valueFrom"]["secretKeyRef"] == {
        "name": "aap-vcluster-token", "key": "token", "optional": True,
    }, "the bootstrap must read the vcluster token from the staged Secret"
    assert env["AAP_PASSWORD"]["valueFrom"]["secretKeyRef"] == {
        "name": "osac-aap-admin-password", "key": "password",
    }, "the bootstrap must read the AAP admin password from the staged Secret"
    assert env["OSAC_AAP_SECRET_READER_CLIENT_SECRET"]["valueFrom"]["secretKeyRef"]["name"] == \
        "aap-fulfillment-secret-reader", \
        "the bootstrap must read the realm's secret-reader client Secret"
    assert env["SSL_CERT_FILE"]["value"] == "/etc/ca-bundle/bundle.pem"
    assert env["REQUESTS_CA_BUNDLE"]["value"] == "/etc/ca-bundle/bundle.pem"

    # The config-as-code Secret: the run's identity, the derived job
    # credential, the vcluster credential wiring and the schedule toggle.
    cac = resource(docs, "Secret", "config-as-code-ig")["stringData"]
    assert cac["AAP_JOB_CREDENTIAL"] == f"{INSTANCE_ID}-vcluster"
    assert cac["AAP_VCLUSTER_CREDENTIAL_SECRET"] == "aap-vcluster-token"
    assert cac["AAP_ORGANIZATION_NAME"] == INSTANCE_ID
    assert cac["AAP_PREFIX"] == INSTANCE_ID
    assert cac["OSAC_INSTANCE_ID"] == INSTANCE_ID
    assert cac["AAP_HOSTNAME"] == "https://osac-aap.example.com", (
        "the config-as-code base URL must follow aap.gatewayUrl/aap.controllerUrl"
    )
    assert cac["OSAC_AAP_SCHEDULES_ENABLED"] == "false", (
        "the vcluster-ci profile disables the recurring schedules"
    )
    assert cac["OSAC_PUBLISH_TEMPLATES_ENABLED"] == "true", (
        "the aap release must keep the AAP-side publish-templates machinery: "
        "install-osac's publish-templates hook launches the job template it creates"
    )

    # The umbrella's secret-reader ConfigMap: the run's realm as the issuer.
    reader = resource(docs, "ConfigMap", "aap-fulfillment-secret-reader")["data"]
    assert reader["OSAC_AAP_SECRET_READER_ISSUER_URL"] == \
        f"https://keycloak-keycloak.{CLUSTER_DOMAIN}/realms/{INSTANCE_ID}"
    assert reader["OSAC_AAP_SECRET_READER_API_URL"] == "https://fulfillment-internal-api:8001"

    # The instance-group ConfigMap the AAP's publish-templates job pods
    # read their env from (installed by the in-vcluster release's hook).
    publish_ig = resource(docs, "ConfigMap", "publish-templates-ig")["data"]
    assert publish_ig["OSAC_TEMPLATE_COLLECTIONS"] == "osac.templates"
    assert publish_ig["OSAC_FULFILLMENT_SERVICE_URI"] == "https://fulfillment-internal-api:8001"


def check_aap_deprovision_hook() -> None:
    """(d) The aap release renders the deprovision as a pre-delete hook Job.

    The down flow's `helm uninstall <run>-aap` fires it while the release's
    Secrets still exist -- pre-delete, not post-delete: the config-as-code
    Secret holds the creation environment and the admin-password Secret
    holds the AAP login. It must reuse the bootstrap job's image (the
    collection build that provisioned the objects) and replay the creation
    environment verbatim, so the remove path cannot drift from the create
    path. It needs no ServiceAccount or init containers: it only talks to
    the AAP API over HTTPS, and the Secrets it references are kubelet-
    resolved env, not oc-polled.
    """
    docs = render_aap()
    job = resource(docs, "Job", f"{AAP_RELEASE}-deprovision")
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
    assert env["AAP_VCLUSTER_BEARER_TOKEN"]["valueFrom"]["secretKeyRef"] == {
        "name": "aap-vcluster-token",
        "key": "token",
        "optional": True,
    }, "the deprovision needs the same vcluster bearer token the bootstrap had"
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
    disabled = render_aap("vmaas", "--set", "aap.bootstrap.enabled=false")
    assert not [doc for doc in of_kind(disabled, "Job") if doc["metadata"]["name"] == f"{AAP_RELEASE}-deprovision"], (
        "the deprovision job must be gated on aap.bootstrap.enabled"
    )


def check_floating_image_guard() -> None:
    """(d) The aap release refuses a floating bootstrap image at render time.

    The floating :latest tracks main, which predates the vcluster credential
    and schedule-toggle mechanisms; a stale bootstrap image silently ignores
    the env vars the chart renders and the run half-installs. The guard
    belongs to the <run>-aap release now: that release renders the osac-aap
    subchart, and install-aap must fail (into its log file, before anything
    consumes its outputs) rather than half-configure the shared AAP.
    """
    for floating in ("ghcr.io/osac-project/osac-aap:latest", "quay.io/example/osac-aap"):
        command = [
            os.environ.get("HELM_BIN", "helm"),
            "template",
            AAP_RELEASE,
            str(CHART),
            "--namespace",
            OSAC_NAMESPACE,
            "--values",
            str(INSTALLER / "values/vmaas-ci/instance.yaml"),
            "--values",
            str(INSTALLER / "values/vcluster-ci/instance.yaml"),
            *OVERLAY_SETS,
            "--values",
            str(INSTALLER / "values/vcluster-ci/aap.yaml"),
            "--set",
            f"aap.bootstrap.image={floating}",
        ]
        result = subprocess.run(command, check=False, capture_output=True, text=True)
        assert result.returncode and "floating reference" in result.stderr, (
            f"the aap release render must reject the floating bootstrap image {floating}"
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

    # The AAP-side derived names live in the <run>-aap release's render now
    # (check_aap_release pins its identity block): the job credential must
    # still default to <instanceId>-vcluster there.
    # The vcluster bearer-token Secret wiring: set, the env var reaches the
    # bootstrap job; with an explicit jobCredential naming a pre-provisioned
    # credential, the cross-field check no longer demands the Secret, and
    # the job mounts no token (the playbook's assert is the backstop).
    with_secret = render_aap()
    bootstrap = resource(with_secret, "Job", f"{AAP_RELEASE}-bootstrap")
    bootstrap_env = [
        env["name"]
        for container in bootstrap["spec"]["template"]["spec"]["containers"]
        for env in container.get("env", [])
    ]
    assert "AAP_VCLUSTER_BEARER_TOKEN" in bootstrap_env, (
        "the bootstrap job must mount the vcluster bearer token when the secret is configured"
    )
    preprovisioned = render_aap(
        "vmaas",
        "--set", "aap.configAsCode.jobCredential=preprovisioned-cred",
        "--set", "aap.configAsCode.vclusterCredential.secretName=",
    )
    config_as_code = resource(preprovisioned, "Secret", "config-as-code-ig")
    assert config_as_code["stringData"]["AAP_JOB_CREDENTIAL"] == "preprovisioned-cred"
    assert "AAP_VCLUSTER_CREDENTIAL_SECRET" not in config_as_code["stringData"]
    bootstrap = resource(preprovisioned, "Job", f"{AAP_RELEASE}-bootstrap")
    bootstrap_env = [
        env["name"]
        for container in bootstrap["spec"]["template"]["spec"]["containers"]
        for env in container.get("env", [])
    ]
    assert "AAP_VCLUSTER_BEARER_TOKEN" not in bootstrap_env, (
        "the bootstrap job must not mount a vcluster bearer token when the "
        "credential names a pre-provisioned one"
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
    assert not [doc for doc in of_kind(bmaas, "Job") if doc["metadata"]["name"] == "seed-cluster-versions"], (
        "the bmaas layer must not seed cluster versions"
    )

    caas = render("caas")
    resource(caas, "Deployment", "bmf-operator-controller-manager")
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

    # The suite instance-group settings reach the aap release through the
    # same layering: the <run>-aap render carries each suite's
    # cluster-fulfillment config verbatim (the AAP jobs read it from the
    # instance group), on the same object set as vmaas.
    vmaas_aap = render_aap()
    bmaas_aap = render_aap("bmaas")
    caas_aap = render_aap("caas")
    for suite, docs in (("bmaas", bmaas_aap), ("caas", caas_aap)):
        assert {(d["kind"], d["metadata"]["name"]) for d in docs} == \
            {(d["kind"], d["metadata"]["name"]) for d in vmaas_aap}, (
                f"the {suite} aap render must carry exactly the vmaas aap render's objects"
            )
        assert resource(docs, "ConfigMap", "cluster-fulfillment-ig")["data"]["DNS_CLASS"] == \
            "dns.route53.dns", f"the {suite} aap render must carry the cluster fulfillment config"
    assert resource(bmaas_aap, "ConfigMap", "cluster-fulfillment-ig")["data"].get(
        "HOSTED_CLUSTER_CONTROLLER_AVAILABILITY_POLICY") is None, (
        "the bmaas suite carries no hosted-cluster availability policy"
    )
    caas_cluster_cfg = resource(caas_aap, "ConfigMap", "cluster-fulfillment-ig")["data"]
    assert caas_cluster_cfg["HOSTED_CLUSTER_CONTROLLER_AVAILABILITY_POLICY"] == "SingleReplica"
    assert caas_cluster_cfg["HOSTED_CLUSTER_INFRASTRUCTURE_AVAILABILITY_POLICY"] == "SingleReplica"


def main() -> None:
    check_base_profile()
    check_remote_users()
    check_remote_routes()
    check_share_release()
    check_aap_release()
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
