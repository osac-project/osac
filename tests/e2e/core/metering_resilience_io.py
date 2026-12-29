"""Read Kafka independently and retain the test reader's billing applications."""

from __future__ import annotations

import base64
import binascii
import json
import re
import sqlite3
import subprocess
import threading
import time
import uuid
from collections.abc import Callable, Iterator
from contextlib import contextmanager, suppress
from dataclasses import dataclass, field
from datetime import UTC, datetime
from pathlib import Path, PurePosixPath
from typing import IO, Any
from urllib.parse import urlsplit

from tests.e2e.core.failures import E2EFailure, Kind
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.runner import CommandFailed, CommandTimedOut, managed_process, run
from tests.e2e.core.sanitize import register_endpoint


def _register_brokers(brokers: str) -> None:
    """Redact every configured broker from command errors and diagnostics."""
    for broker in brokers.split(","):
        if broker := broker.strip():
            register_endpoint(broker)


def _bounded_timeout(deadline: float | None, *, limit: int) -> float:
    if deadline is None:
        return float(limit)
    remaining = deadline - time.monotonic()
    if remaining <= 0:
        raise CommandTimedOut(("Kafka observer",), 0)
    return min(float(limit), remaining)


def _kcat_reason(*diagnostics: str | bytes | None) -> str:
    """Classify Kafka diagnostics without retaining hostnames or payloads."""
    text = " ".join(
        item.decode(errors="replace") if isinstance(item, bytes) else item or "" for item in diagnostics
    ).lower()
    reason = "query_failed"
    for category, signatures in (
        ("authorization", ("authorization failed", "not authorized", "authorizationexception")),
        ("authentication", ("authentication failed", "authentication error", "authenticationexception")),
        ("tls", ("ssl handshake", "sslhandshakeexception", "certificate verify failed")),
        ("offset", ("offset out of range", "offset_out_of_range")),
        ("timeout", ("timed out", "timeout")),
        ("connection", ("connection refused", "broker transport failure", "disconnected", "resolve")),
    ):
        if any(signature in text for signature in signatures):
            reason = category
            break
    return reason


def _kcat_failure(
    returncode: int, args: tuple[str, ...] | list[str], *diagnostics: str | bytes | None
) -> CommandFailed:
    """Retain only an allowlisted reason; Kafka may disclose advertised hosts or payloads."""
    return CommandFailed(returncode, args, stderr=f"Kafka observer failed ({_kcat_reason(*diagnostics)})")


@dataclass(frozen=True, repr=False, eq=False)
class ManagedKafkaCredentials:
    """Credentials used in memory for the temporary, tenant-scoped observer."""

    username: str
    password: str = field(repr=False, compare=False)
    ca_bundle: str = field(repr=False, compare=False)


class TemporaryKafkaConfig:
    """Provision and remove a tenant-scoped Kafka reader for this pytest run."""

    def __init__(
        self,
        *,
        hub: K8sClient,
        namespace: str,
        cluster: str,
        meter_pod: str,
        tenant: str,
        event_topic: str | None = None,
        consumer_group: str | None = None,
    ) -> None:
        if not re.fullmatch(r"[a-z0-9](?:[a-z0-9-]*[a-z0-9])?", namespace) or len(namespace) > 63:
            raise ValueError("invalid Kafka namespace")
        if not re.fullmatch(r"[A-Za-z0-9._-]+", tenant):
            raise ValueError("invalid Kafka tenant")
        self.hub, self.namespace, self.cluster, self.meter_pod, self.tenant = hub, namespace, cluster, meter_pod, tenant
        self.event_topic = event_topic or f"osac.events.{tenant}"
        if not re.fullmatch(r"[A-Za-z0-9._-]+", self.event_topic) or len(self.event_topic) > 249:
            raise ValueError("invalid source event topic")
        if consumer_group is not None and (not consumer_group or not re.fullmatch(r"[A-Za-z0-9._-]+", consumer_group)):
            raise ValueError("invalid consumer group")
        self.consumer_group = consumer_group
        self.run_id = uuid.uuid4().hex
        self.name = f"e2e-metering-reader-{self.run_id}"
        self.attempted = False
        self.uid: str | None = None
        self.secret_owned = False

    def _command(self, *args: str, data: dict[str, Any]) -> str:
        command = [*self.hub.base_args(), *args]
        try:
            result = subprocess.run(command, input=json.dumps(data), capture_output=True, text=True, timeout=120)
        except subprocess.TimeoutExpired:
            raise CommandTimedOut(command, 120) from None
        if result.returncode:
            if args[0] == "create" and "AlreadyExists" in result.stderr:
                self.attempted = False
            raise CommandFailed(result.returncode, command, result.stdout, result.stderr)
        return result.stdout

    def _ca_bundle(self, pod: dict[str, Any]) -> str:
        containers = [c for c in pod.get("spec", {}).get("containers", []) if c.get("name") == "metering"]
        if len(containers) != 1:
            raise RuntimeError("INCONCLUSIVE: cannot identify metering container")
        container = containers[0]
        settings = [e.get("value") for e in container.get("env", []) if e.get("name") == "KAFKA_TLS_CA_CERT"]
        if len(settings) != 1 or not settings[0]:
            raise RuntimeError("INCONCLUSIVE: metering Kafka CA is not directly observable")
        ca_path = PurePosixPath(settings[0])
        mounts = [
            mount
            for mount in container.get("volumeMounts", [])
            if mount.get("mountPath") and ca_path.is_relative_to(PurePosixPath(mount["mountPath"]))
        ]
        if len(mounts) != 1 or mounts[0].get("subPath") or mounts[0].get("subPathExpr"):
            raise RuntimeError("INCONCLUSIVE: cannot identify metering Kafka CA mount")
        mount = mounts[0]
        relative = str(ca_path.relative_to(PurePosixPath(mount["mountPath"])))
        volumes = [v for v in pod["spec"].get("volumes", []) if v.get("name") == mount.get("name")]
        if len(volumes) != 1 or not volumes[0].get("configMap", {}).get("name"):
            raise RuntimeError("INCONCLUSIVE: metering Kafka CA is not in a ConfigMap")
        source = volumes[0]["configMap"]
        items = source.get("items")
        keys = [item.get("key") for item in items if item.get("path") == relative] if items is not None else [relative]
        if len(keys) != 1 or not keys[0]:
            raise RuntimeError("INCONCLUSIVE: cannot identify metering Kafka CA key")
        bundle = self.hub.get_json(resource="configmap", name=source["name"]).get("data", {}).get(keys[0])
        if not isinstance(bundle, str) or "-----BEGIN CERTIFICATE-----" not in bundle:
            raise RuntimeError("INCONCLUSIVE: metering Kafka CA bundle is missing")
        return bundle

    def create(self) -> ManagedKafkaCredentials:
        __tracebackhide__ = True
        pod = self.hub.get_json(resource="pod", name=self.meter_pod)
        ca = self._ca_bundle(pod)
        brokers = [
            entry.get("value")
            for container in pod.get("spec", {}).get("containers", [])
            if container.get("name") == "metering"
            for entry in container.get("env", [])
            if entry.get("name") == "KAFKA_BROKERS"
        ]
        if len(brokers) != 1 or not brokers[0]:
            raise RuntimeError("INCONCLUSIVE: metering Kafka brokers are not directly observable")
        try:
            ports = {int(address.strip().rpartition(":")[2]) for address in brokers[0].split(",")}
        except ValueError:
            raise RuntimeError("INCONCLUSIVE: invalid metering Kafka broker port") from None
        kafka = self.hub.get_json(resource="kafka.kafka.strimzi.io", name=self.cluster, namespace=self.namespace)
        listeners = kafka.get("spec", {}).get("kafka", {}).get("listeners", [])
        if not any(
            listener.get("port") in ports
            and listener.get("tls")
            and listener.get("authentication", {}).get("type") == "scram-sha-512"
            for listener in listeners
        ):
            raise RuntimeError("INCONCLUSIVE: Kafka needs a TLS/SCRAM-SHA-512 listener")
        manifest = {
            "apiVersion": "kafka.strimzi.io/v1",
            "kind": "KafkaUser",
            "metadata": {
                "name": self.name,
                "namespace": self.namespace,
                "labels": {"strimzi.io/cluster": self.cluster, "osac.openshift.io/test-run": self.run_id},
            },
            "spec": {
                "authentication": {"type": "scram-sha-512"},
                "authorization": {
                    "type": "simple",
                    "acls": [
                        {
                            "resource": {"type": "topic", "name": topic, "patternType": "literal"},
                            "operations": ["Read", "Describe"],
                        }
                        for topic in (
                            f"osac.metering.heartbeat.{self.tenant}",
                            f"osac.metering.dlq.{self.tenant}",
                            self.event_topic,
                        )
                    ],
                },
            },
        }
        if self.consumer_group:
            manifest["spec"]["authorization"]["acls"].append(
                {
                    "resource": {"type": "group", "name": self.consumer_group, "patternType": "literal"},
                    "operations": ["Describe"],
                }
            )
        self.attempted = True
        created = json.loads(self._command("create", "-f", "-", "-o", "json", data=manifest))
        self.uid = created.get("metadata", {}).get("uid")
        if not self.uid:
            raise RuntimeError("INCONCLUSIVE: Kafka user creation returned no UID")
        run(
            *self.hub.base_args(),
            "wait",
            f"kafkauser/{self.name}",
            "-n",
            self.namespace,
            "--for=condition=Ready",
            "--timeout=120s",
            timeout=130,
        )
        secret = self.hub.get_json(resource="secret", name=self.name, namespace=self.namespace)
        owners = secret.get("metadata", {}).get("ownerReferences", [])
        if not any(
            owner.get("kind") == "KafkaUser" and owner.get("name") == self.name and owner.get("uid") == self.uid
            for owner in owners
        ):
            raise RuntimeError("INCONCLUSIVE: Kafka reader Secret has an unexpected owner")
        self.secret_owned = True
        try:
            password = base64.b64decode(secret["data"]["password"], validate=True).decode("utf-8")
        except (KeyError, TypeError, ValueError, UnicodeError, binascii.Error):
            raise RuntimeError("INCONCLUSIVE: Kafka reader password is unavailable") from None
        if not password or "\n" in password or "\r" in password:
            raise RuntimeError("INCONCLUSIVE: Kafka reader password is invalid")
        return ManagedKafkaCredentials(username=self.name, password=password, ca_bundle=ca)

    def close(self) -> None:
        if not self.attempted:
            return
        output = run(
            *self.hub.base_args(),
            "get",
            "kafkauser.kafka.strimzi.io",
            self.name,
            "-n",
            self.namespace,
            "--ignore-not-found",
            "-o",
            "json",
            timeout=30,
        )
        if not output:
            return
        metadata = json.loads(output).get("metadata", {})
        uid = metadata.get("uid")
        if (
            not uid
            or metadata.get("labels", {}).get("osac.openshift.io/test-run") != self.run_id
            or (self.uid and self.uid != uid)
        ):
            raise RuntimeError(f"refusing to delete changed Kafka user {self.namespace}/{self.name}")
        self._command(
            "delete",
            "--raw",
            f"/apis/kafka.strimzi.io/v1/namespaces/{self.namespace}/kafkausers/{self.name}",
            "-f",
            "-",
            data={"apiVersion": "v1", "kind": "DeleteOptions", "preconditions": {"uid": uid}},
        )
        run(
            *self.hub.base_args(),
            "wait",
            f"kafkauser/{self.name}",
            "-n",
            self.namespace,
            "--for=delete",
            "--timeout=120s",
            timeout=130,
        )
        if self.secret_owned:
            run(
                *self.hub.base_args(),
                "wait",
                f"secret/{self.name}",
                "-n",
                self.namespace,
                "--for=delete",
                "--timeout=120s",
                timeout=130,
            )


class TemporaryKcatPod:
    """Run the Kafka observer inside the cluster without exposing its password."""

    config_path = "/work/kcat.conf"
    # librdkafka >= 2.6.1 is required for SCRAM authentication with Kafka 4.
    default_image = "docker.io/ueisele/kcat@sha256:d8a5fe246bfeedf57fb3ed7a1155b1c75576014a87f26cb750d4e382847d2926"
    _start_script = """\
set -eu
umask 077
printf '%s' "$KAFKA_CA" > /work/ca.pem
{
    printf '%s\\n' 'security.protocol=SASL_SSL' 'sasl.mechanism=SCRAM-SHA-512'
    printf 'sasl.username=%s\\n' "$KAFKA_USERNAME"
    printf 'sasl.password='
    cat /var/run/kafka/password
    printf '\\n%s\\n' 'ssl.ca.location=/work/ca.pem'
} > /work/kcat.conf
unset KAFKA_CA
exec sleep 2147483647
"""

    def __init__(
        self,
        *,
        hub: K8sClient,
        namespace: str,
        secret_name: str,
        username: str,
        ca_bundle: str,
        image: str | None = None,
    ) -> None:
        if not re.fullmatch(r"[a-z0-9](?:[a-z0-9-]*[a-z0-9])?", namespace) or len(namespace) > 63:
            raise ValueError("invalid Kafka namespace")
        if not secret_name or not username or "-----BEGIN CERTIFICATE-----" not in ca_bundle:
            raise ValueError("Kafka observer credentials or CA are missing")
        self.hub, self.namespace, self.secret_name, self.username = hub, namespace, secret_name, username
        self.ca_bundle = ca_bundle
        self.image = image or self.default_image
        self.run_id = uuid.uuid4().hex
        self.name = f"e2e-kcat-{self.run_id}"
        self.attempted = False
        self.uid: str | None = None
        self.identity: tuple[str, int] | None = None
        self.command_prefix = (*hub.base_args(), "exec", "-n", namespace, self.name, "--")

    def _command(self, *args: str, data: dict[str, Any]) -> str:
        command = [*self.hub.base_args(), *args]
        try:
            result = subprocess.run(command, input=json.dumps(data), capture_output=True, text=True, timeout=120)
        except subprocess.TimeoutExpired:
            raise CommandTimedOut(command, 120) from None
        if result.returncode:
            if args[0] == "create" and re.search(
                r"Error from server \((?:AlreadyExists|Forbidden|Unauthorized|Invalid|BadRequest)\)", result.stderr
            ):
                self.attempted = False
            raise CommandFailed(result.returncode, command, result.stdout, result.stderr)
        return result.stdout

    def _uses_default_image(self) -> bool:
        return self.image.partition("@")[2] == self.default_image.partition("@")[2]

    def _run_as_user(self) -> int | None:
        """Preserve admission-assigned UIDs and make the pinned image non-root."""
        try:
            admitted = json.loads(
                self._command(
                    "create", "--dry-run=server", "-f", "-", "-o", "json", data=self._manifest(run_as_user=None)
                )
            )
        except (CommandFailed, CommandTimedOut, OSError, ValueError):
            raise RuntimeError("INCONCLUSIVE: Kafka observer pod admission check failed") from None
        if not isinstance(admitted, dict):
            raise RuntimeError("INCONCLUSIVE: Kafka observer admission returned an invalid pod")
        spec = admitted.get("spec", {})
        containers = [container for container in spec.get("containers", []) if container.get("name") == "kcat"]
        if len(containers) != 1:
            raise RuntimeError("INCONCLUSIVE: Kafka observer admission returned an invalid container")
        container_uid = containers[0].get("securityContext", {}).get("runAsUser")
        pod_uid = spec.get("securityContext", {}).get("runAsUser")
        admitted_uid = container_uid if container_uid is not None else pod_uid
        if admitted_uid is not None:
            if type(admitted_uid) is not int or not 0 < admitted_uid < 2**32 - 1:
                raise RuntimeError("INCONCLUSIVE: Kafka observer admission assigned an invalid UID")
            # Reapply neither value: the same admission policy assigns it when
            # the real Pod is created, including custom SCC restrictions.
            return None
        # A verified digest has the same filesystem and appuser in any mirror.
        return 1000 if self._uses_default_image() else None

    def _manifest(self, *, run_as_user: int | None) -> dict[str, Any]:
        security_context: dict[str, Any] = {"runAsNonRoot": True, "seccompProfile": {"type": "RuntimeDefault"}}
        if run_as_user is not None:
            security_context["runAsUser"] = run_as_user
        manifest = {
            "apiVersion": "v1",
            "kind": "Pod",
            "metadata": {
                "name": self.name,
                "namespace": self.namespace,
                "labels": {"osac.openshift.io/test-run": self.run_id},
            },
            "spec": {
                "automountServiceAccountToken": False,
                "restartPolicy": "Never",
                "terminationGracePeriodSeconds": 1,
                "securityContext": security_context,
                "containers": [
                    {
                        "name": "kcat",
                        "image": self.image,
                        "imagePullPolicy": "IfNotPresent",
                        "command": ["/bin/sh", "-c", self._start_script],
                        "env": [
                            {"name": "KAFKA_CA", "value": self.ca_bundle},
                            {"name": "KAFKA_USERNAME", "value": self.username},
                        ],
                        "securityContext": {
                            "allowPrivilegeEscalation": False,
                            "readOnlyRootFilesystem": True,
                            "capabilities": {"drop": ["ALL"]},
                        },
                        "readinessProbe": {
                            "exec": {"command": ["/bin/sh", "-c", "test -s /work/kcat.conf && test -s /work/ca.pem"]},
                            "periodSeconds": 2,
                        },
                        "resources": {
                            "requests": {"cpu": "10m", "memory": "32Mi"},
                            "limits": {"cpu": "500m", "memory": "256Mi"},
                        },
                        "volumeMounts": [
                            {"name": "credentials", "mountPath": "/var/run/kafka", "readOnly": True},
                            {"name": "work", "mountPath": "/work"},
                        ],
                    }
                ],
                "volumes": [
                    {"name": "credentials", "secret": {"secretName": self.secret_name, "defaultMode": 0o444}},
                    {"name": "work", "emptyDir": {"medium": "Memory", "sizeLimit": "4Mi"}},
                ],
            },
        }
        if self._uses_default_image():
            manifest["spec"]["nodeSelector"] = {"kubernetes.io/arch": "amd64"}
        return manifest

    def create(self) -> None:
        run_as_user = self._run_as_user()
        self.attempted = True
        created = json.loads(
            self._command("create", "-f", "-", "-o", "json", data=self._manifest(run_as_user=run_as_user))
        )
        metadata = created.get("metadata", {})
        self.uid = metadata.get("uid")
        if (
            not self.uid
            or metadata.get("name") != self.name
            or metadata.get("namespace") != self.namespace
            or metadata.get("labels", {}).get("osac.openshift.io/test-run") != self.run_id
        ):
            raise RuntimeError("INCONCLUSIVE: Kafka observer pod creation returned unexpected ownership")
        try:
            run(
                *self.hub.base_args(),
                "wait",
                f"pod/{self.name}",
                "-n",
                self.namespace,
                "--for=condition=Ready",
                "--timeout=180s",
                timeout=190,
            )
        except (CommandFailed, CommandTimedOut) as exc:
            try:
                pod = self.hub.get_json(resource="pod", name=self.name, namespace=self.namespace)
                statuses = pod.get("status", {}).get("containerStatuses", [])
                reasons = [
                    status.get("state", {}).get("waiting", {}).get("reason")
                    for status in statuses
                    if status.get("state", {}).get("waiting", {}).get("reason")
                ]
            except (CommandFailed, CommandTimedOut):
                reasons = []
            detail = f" ({', '.join(reasons)})" if reasons else ""
            raise E2EFailure(
                Kind.STUCK_STATE,
                f"INCONCLUSIVE: Kafka observer pod {self.namespace}/{self.name} was not ready{detail}; "
                "check pod events and OSAC_RESILIENCE_KCAT_IMAGE",
                ids={"Pod": self.name, "Namespace": self.namespace},
            ) from exc
        self.identity = self._current_identity()
        if self.identity[1] != 0:
            raise RuntimeError("INCONCLUSIVE: Kafka observer container restarted during startup")
        run(*self.command_prefix, "kcat", "-V", timeout=30)
        self.check()

    def _current_identity(self, *, deadline: float | None = None) -> tuple[str, int]:
        # Bound each observer check so it cannot stall the topic readiness deadline.
        pod = json.loads(
            run(
                *self.hub.base_args(),
                "get",
                "pod",
                self.name,
                "-n",
                self.namespace,
                "-o",
                "json",
                timeout=_bounded_timeout(deadline, limit=15),
            )
        )
        metadata, status = pod.get("metadata", {}), pod.get("status", {})
        containers = [item for item in status.get("containerStatuses", []) if item.get("name") == "kcat"]
        if (
            not self.uid
            or metadata.get("uid") != self.uid
            or metadata.get("labels", {}).get("osac.openshift.io/test-run") != self.run_id
            or metadata.get("deletionTimestamp")
            or status.get("phase") != "Running"
            or not any(
                item.get("type") == "Ready" and item.get("status") == "True" for item in status.get("conditions", [])
            )
            or len(containers) != 1
            or not containers[0].get("ready")
            or not containers[0].get("containerID")
            or not isinstance(containers[0].get("restartCount"), int)
        ):
            raise RuntimeError("INCONCLUSIVE: Kafka observer pod was replaced or is not ready")
        return containers[0]["containerID"], containers[0]["restartCount"]

    def check(self, deadline: float | None = None) -> None:
        if self.identity is None or self._current_identity(deadline=deadline) != self.identity:
            raise RuntimeError("INCONCLUSIVE: Kafka observer pod restarted or changed")

    def close(self) -> None:
        if not self.attempted:
            return
        output = run(
            *self.hub.base_args(),
            "get",
            "pod",
            self.name,
            "-n",
            self.namespace,
            "--ignore-not-found",
            "-o",
            "json",
            timeout=30,
        )
        if not output:
            if self.uid is None:
                raise RuntimeError(
                    f"Kafka observer pod creation outcome is uncertain; check {self.namespace}/{self.name}"
                )
            return
        metadata = json.loads(output).get("metadata", {})
        uid = metadata.get("uid")
        if (
            not uid
            or metadata.get("labels", {}).get("osac.openshift.io/test-run") != self.run_id
            or (self.uid and self.uid != uid)
        ):
            raise RuntimeError(f"refusing to delete changed Kafka observer pod {self.namespace}/{self.name}")
        self._command(
            "delete",
            "--raw",
            f"/api/v1/namespaces/{self.namespace}/pods/{self.name}",
            "-f",
            "-",
            data={"apiVersion": "v1", "kind": "DeleteOptions", "preconditions": {"uid": uid}},
        )
        run(
            *self.hub.base_args(),
            "wait",
            f"pod/{self.name}",
            "-n",
            self.namespace,
            "--for=delete",
            "--timeout=120s",
            timeout=130,
        )


class ConsumerLagUnavailable(RuntimeError):
    """A safe, classified reason why a consumer-group offset is unavailable."""

    REASONS = frozenset({"no_ready_broker", "no_committed_offset", "invalid_offset"})

    def __init__(self, message: str, reason: str) -> None:
        super().__init__(message)
        self.reason = reason if reason in self.REASONS else "observation_unavailable"


class ConsumerLagQueryFailed(CommandFailed):
    """A Kafka Admin query failure with only an allowlisted diagnostic retained."""

    def __init__(self, returncode: int, args: tuple[str, ...], output: str) -> None:
        reason = "query_failed"
        text = output.lower()
        for category, signatures in (
            ("group_authorization", ("groupauthorizationexception", "group authorization failed")),
            ("topic_authorization", ("topicauthorizationexception", "topic authorization failed")),
            ("authorization", ("authorizationexception", "not authorized")),
            ("group_no_offsets", ("groupidnotfoundexception",)),
            ("tls", ("sslhandshakeexception", "ssl handshake failed", "certificate_unknown")),
            ("authentication", ("authenticationexception", "authentication failed", "sasl authentication")),
            ("client_unavailable", ("jshell: not found", 'exec: "jshell": executable file not found')),
            ("timeout", ("timeoutexception", "timed out", "timeout expired")),
            (
                "connection",
                ("connection refused", "connection failed", "bootstrap broker disconnected", "unknownhostexception"),
            ),
        ):
            if any(signature in text for signature in signatures):
                reason = category
                break
        self.reason = reason
        super().__init__(returncode, args, stderr=f"Kafka Admin query failed ({reason})")


class KafkaConsumerLag:
    """Read a consumer group's committed position without joining the group."""

    # jshell does not expand a Java-style classpath wildcard. Resolve the
    # broker image's JARs in its shell, then keep the query itself on stdin.
    _JSHELL_COMMAND = """\
set -- "$1"/*.jar
test -e "$1" || { echo 'Kafka client JARs not found' >&2; exit 1; }
classpath=$(printf ':%s' "$@")
exec jshell --class-path "${classpath#:}" --feedback silent -
"""

    @staticmethod
    def _java_string(value: str) -> str:
        __tracebackhide__ = True
        try:
            encoded = base64.b64encode(value.encode("utf-8")).decode("ascii")
        except UnicodeEncodeError:
            raise ValueError("INCONCLUSIVE: unsupported Kafka query text encoding") from None
        return f'new String(Base64.getDecoder().decode("{encoded}"), java.nio.charset.StandardCharsets.UTF_8)'

    @classmethod
    def _script(cls, properties: str, brokers: str, group: str, topic: str) -> str:
        """Query only the selected partition using the broker's Kafka client."""
        # The entire script, including credentials, is sent over stdin. Never put
        # its contents in a command argument, log, artifact, or exception.
        __tracebackhide__ = True
        return f"""\
import java.util.*;
import java.util.concurrent.*;
import java.io.*;
import org.apache.kafka.clients.admin.*;
import org.apache.kafka.common.*;
var properties = new Properties();
properties.load(new StringReader({cls._java_string(properties)}));
properties.setProperty("bootstrap.servers", {cls._java_string(brokers)});
properties.setProperty("request.timeout.ms", "10000");
properties.setProperty("default.api.timeout.ms", "15000");
try (var admin = Admin.create(properties)) {{
    var group = {cls._java_string(group)};
    var partition = new TopicPartition({cls._java_string(topic)}, 0);
    var spec = new ListConsumerGroupOffsetsSpec().topicPartitions(List.of(partition));
    var offsets = admin.listConsumerGroupOffsets(Map.of(group, spec))
        .partitionsToOffsetAndMetadata(group).get(15, TimeUnit.SECONDS);
    var committed = offsets.get(partition);
    var end = admin.listOffsets(Map.of(partition, OffsetSpec.latest())).all().get(15, TimeUnit.SECONDS).get(partition);
    if (end == null) throw new IllegalStateException("missing end offset");
    System.out.println("OSAC_LAG_RESULT " + (committed == null ? "-" : Long.toString(committed.offset()))
        + " " + end.offset());
}} catch (Exception failure) {{
    for (Throwable cause = failure; cause != null; cause = cause.getCause()) {{
        System.out.println("OSAC_LAG_ERROR " + cause.getClass().getName());
    }}
}}
/exit
"""

    @classmethod
    def _cluster_id_script(cls, properties: str, brokers: str) -> str:
        """Query broker cluster identity without reading topics or consumer groups."""
        __tracebackhide__ = True
        return f"""\
import java.util.*;
import java.util.concurrent.*;
import java.io.*;
import org.apache.kafka.clients.admin.*;
var properties = new Properties();
properties.load(new StringReader({cls._java_string(properties)}));
properties.setProperty("bootstrap.servers", {cls._java_string(brokers)});
properties.setProperty("request.timeout.ms", "10000");
properties.setProperty("default.api.timeout.ms", "15000");
try (var admin = Admin.create(properties)) {{
    System.out.println("OSAC_CLUSTER_ID " + admin.describeCluster().clusterId().get(15, TimeUnit.SECONDS));
}} catch (Exception failure) {{
    for (Throwable cause = failure; cause != null; cause = cause.getCause()) {{
        System.out.println("OSAC_LAG_ERROR " + cause.getClass().getName());
    }}
}}
/exit
"""

    def __init__(
        self,
        *,
        hub: K8sClient,
        namespace: str,
        cluster: str,
        brokers: str,
        group: str,
        config: Path | ManagedKafkaCredentials,
    ) -> None:
        _register_brokers(brokers)
        self.hub, self.namespace, self.cluster, self.brokers, self.group, self.config = (
            hub,
            namespace,
            cluster,
            brokers,
            group,
            config,
        )

    def _properties(self) -> str:
        __tracebackhide__ = True
        if isinstance(self.config, ManagedKafkaCredentials):
            username, password, ca_source = self.config.username, self.config.password, self.config.ca_bundle
        else:
            values: dict[str, str] = {}
            for line in self.config.read_text().splitlines():
                if not line.strip() or line.lstrip().startswith("#"):
                    continue
                key, separator, value = line.partition("=")
                if not separator or key.strip() in values:
                    raise ValueError("INCONCLUSIVE: unsupported Kafka config for consumer lag")
                values[key.strip()] = value.strip()
            mechanism = values.get("sasl.mechanism", values.get("sasl.mechanisms", ""))
            username, password = values.get("sasl.username", ""), values.get("sasl.password", "")
            ca_path = values.get("ssl.ca.location", "")
            if (
                values.get("security.protocol", "").upper() != "SASL_SSL"
                or mechanism.upper() != "SCRAM-SHA-512"
                or not username
                or not password
                or not ca_path
            ):
                raise ValueError("INCONCLUSIVE: consumer lag requires a SASL_SSL/SCRAM-SHA-512 Kafka config with CA")
            ca_source = Path(ca_path)
        if not username or not password:
            raise ValueError("INCONCLUSIVE: consumer lag requires a SASL_SSL/SCRAM-SHA-512 Kafka config with CA")
        if any(char in username + password for char in "\r\n\x00"):
            raise ValueError("INCONCLUSIVE: unsupported Kafka credential format")
        ca = ca_source.read_text() if isinstance(ca_source, Path) else ca_source
        if "-----BEGIN CERTIFICATE-----" not in ca:
            raise ValueError("INCONCLUSIVE: Kafka CA bundle is missing")

        def jaas(value: str) -> str:
            return value.replace("\\", "\\\\").replace('"', '\\"')

        setting = (
            "org.apache.kafka.common.security.scram.ScramLoginModule required "
            f'username="{jaas(username)}" password="{jaas(password)}";'
        ).replace("\\", "\\\\")
        escaped_ca = "\\n".join(ca.splitlines())
        properties = (
            "security.protocol=SASL_SSL\nsasl.mechanism=SCRAM-SHA-512\n"
            f"sasl.jaas.config={setting}\nssl.truststore.type=PEM\n"
            f"ssl.truststore.certificates={escaped_ca}\n"
        )
        return properties

    def _query(self, script: str, *, avoid_pod: str | None = None) -> tuple[str, str, tuple[str, ...]]:
        __tracebackhide__ = True
        output = run(
            *self.hub.base_args(),
            "get",
            "pods",
            "-n",
            self.namespace,
            "-l",
            f"strimzi.io/cluster={self.cluster},strimzi.io/broker-role=true",
            "-o",
            "json",
            timeout=15,
        )
        candidates = [
            pod
            for pod in json.loads(output).get("items", [])
            if not pod.get("metadata", {}).get("deletionTimestamp")
            and pod.get("status", {}).get("phase") == "Running"
            and any(
                c.get("type") == "Ready" and c.get("status") == "True"
                for c in pod.get("status", {}).get("conditions", [])
            )
        ]
        preferred = [pod for pod in candidates if pod["metadata"].get("name") != avoid_pod]
        candidates = preferred or candidates
        if not candidates:
            raise ConsumerLagUnavailable("INCONCLUSIVE: no ready Kafka broker for consumer lag", "no_ready_broker")
        pod_name = sorted(pod["metadata"]["name"] for pod in candidates)[0]
        args = (
            *self.hub.base_args(),
            "exec",
            "-i",
            "-n",
            self.namespace,
            pod_name,
            "--",
            "sh",
            "-c",
            self._JSHELL_COMMAND,
            "osac-kafka-lag",
            "/opt/kafka/libs",
        )
        try:
            result = subprocess.run(args, input=script, capture_output=True, text=True, timeout=45, check=True)
        except subprocess.CalledProcessError as exc:
            # Java diagnostics can echo escaped credentials; do not retain them.
            raise ConsumerLagQueryFailed(exc.returncode, args, f"{exc.stdout or ''}\n{exc.stderr or ''}") from None
        except subprocess.TimeoutExpired:
            raise CommandTimedOut(args, 45) from None
        output = f"{result.stdout or ''}\n{result.stderr or ''}"
        return result.stdout or "", output, args

    def sample(self, topic: str, *, avoid_pod: str | None = None) -> dict[str, Any]:
        __tracebackhide__ = True
        script = self._script(self._properties(), self.brokers, self.group, topic)
        stdout, output, args = self._query(script, avoid_pod=avoid_pod)
        errors = [line for line in stdout.splitlines() if line.startswith("OSAC_LAG_ERROR ")]
        if errors:
            failure = ConsumerLagQueryFailed(1, args, "\n".join(errors))
            if failure.reason == "group_no_offsets":
                raise ConsumerLagUnavailable(
                    "INCONCLUSIVE: consumer group has no committed Kafka offset", "no_committed_offset"
                ) from None
            raise failure from None
        matches = [line.split() for line in stdout.splitlines() if line.startswith("OSAC_LAG_RESULT ")]
        if len(matches) != 1 or len(matches[0]) != 3:
            # jshell can exit zero even when compilation or execution failed.
            raise ConsumerLagQueryFailed(1, args, output) from None
        if matches[0][1] == "-":
            raise ConsumerLagUnavailable(
                "INCONCLUSIVE: consumer group has no committed Kafka offset", "no_committed_offset"
            )
        try:
            committed, end = (int(value) for value in matches[0][1:])
        except ValueError:
            raise ConsumerLagUnavailable(
                "INCONCLUSIVE: invalid consumer group offset or lag", "invalid_offset"
            ) from None
        if min(committed, end) < 0 or committed > end:
            raise ConsumerLagUnavailable("INCONCLUSIVE: invalid consumer group offset or lag", "invalid_offset")
        return {
            "group": self.group,
            "topic": topic,
            "partition": 0,
            "committed": committed,
            "end": end,
            "lag": end - committed,
            "observed_at": datetime.now(tz=UTC).isoformat(),
        }

    def cluster_id(self) -> str:
        """Return the cluster ID reached through this observer's bootstrap address."""
        __tracebackhide__ = True
        script = self._cluster_id_script(self._properties(), self.brokers)
        stdout, output, args = self._query(script)
        errors = [line for line in stdout.splitlines() if line.startswith("OSAC_LAG_ERROR ")]
        if errors:
            raise ConsumerLagQueryFailed(1, args, "\n".join(errors)) from None
        matches = [line.split() for line in stdout.splitlines() if line.startswith("OSAC_CLUSTER_ID ")]
        if len(matches) != 1 or len(matches[0]) != 2 or re.fullmatch(r"[A-Za-z0-9_-]+", matches[0][1]) is None:
            raise ConsumerLagQueryFailed(1, args, output) from None
        return matches[0][1]


class KafkaTopicPending(RuntimeError):
    """A tenant topic has not yet been created or become healthy."""

    def __init__(self, topic: str, reason: str) -> None:
        super().__init__(f"INCONCLUSIVE: Kafka topic {topic} {reason}")


class KafkaEvidence:
    """A read-only, partition-specific Kafka observer using a kcat config file."""

    def __init__(
        self,
        *,
        brokers: str,
        config: str,
        prefix: tuple[str, ...] = (),
        check: Callable[[], None] | None = None,
        deadline_check: Callable[[float], None] | None = None,
    ) -> None:
        _register_brokers(brokers)
        self.brokers = brokers
        self.args = (*prefix, "kcat", "-F", config, "-b", brokers)
        self._check = check
        self._deadline_check = deadline_check

    def check(self, *, deadline: float | None = None) -> None:
        if deadline is None:
            if self._check is not None:
                self._check()
            return
        _bounded_timeout(deadline, limit=15)
        if self._deadline_check is not None:
            self._deadline_check(deadline)
        elif self._check is not None:
            raise RuntimeError("INCONCLUSIVE: Kafka observer identity check cannot honor the deadline")
        _bounded_timeout(deadline, limit=15)

    def _run(self, *args: str, timeout: float) -> str:
        __tracebackhide__ = True
        try:
            return run(*self.args, *args, timeout=timeout)
        except CommandFailed as exc:
            raise _kcat_failure(exc.returncode, exc.cmd, exc.stderr, exc.stdout) from None
        except CommandTimedOut as exc:
            raise CommandTimedOut(exc.cmd, exc.timeout) from None

    def verify_topic(
        self, topic: str, *, expected_cluster_id: str | None = None, deadline: float | None = None
    ) -> dict[str, Any]:
        if expected_cluster_id is None:
            self.check(deadline=deadline)
            metadata = json.loads(
                self._run(
                    "-L",
                    "-J",
                    "-t",
                    topic,
                    "-X",
                    "allow.auto.create.topics=false",
                    timeout=_bounded_timeout(deadline, limit=60),
                )
            )
            self.check(deadline=deadline)
        else:
            metadata, actual_cluster_id = self._metadata(topic, brokers=self.brokers, deadline=deadline)
            if actual_cluster_id != expected_cluster_id:
                raise RuntimeError("INCONCLUSIVE: Kafka topic metadata came from a different cluster")
        matches = [item for item in metadata.get("topics", []) if item.get("topic") == topic]
        if len(matches) != 1:
            raise RuntimeError(f"INCONCLUSIVE: cannot inspect Kafka topic {topic}")
        error = matches[0].get("error")
        if error in ("Broker: Unknown topic or partition", "Broker: Leader not available"):
            raise KafkaTopicPending(topic, "is not available yet")
        if error == "Broker: Topic authorization failed":
            raise RuntimeError(f"INCONCLUSIVE: Kafka user is not authorized to inspect {topic}")
        if error:
            raise RuntimeError(f"INCONCLUSIVE: cannot inspect Kafka topic {topic}")
        partitions = matches[0].get("partitions", [])
        if not partitions:
            raise KafkaTopicPending(topic, "has no partition metadata yet")
        if len(partitions) != 1 or partitions[0].get("partition") != 0:
            raise RuntimeError(f"INCONCLUSIVE: {topic} must have one partition")
        partition = partitions[0]
        if partition.get("error") in (
            "Broker: Unknown topic or partition",
            "Broker: Leader not available",
            "Broker: Not leader for partition",
        ):
            raise KafkaTopicPending(topic, "has an unavailable partition")
        if partition.get("error") == "Broker: Topic authorization failed":
            raise RuntimeError(f"INCONCLUSIVE: Kafka user is not authorized to inspect {topic}")
        if partition.get("error"):
            raise RuntimeError(f"INCONCLUSIVE: Kafka partition is unavailable for {topic}")
        if partition.get("leader", -1) < 0:
            raise KafkaTopicPending(topic, "has no leader yet")
        replicas = {entry.get("id") for entry in partition.get("replicas", [])}
        in_sync = {entry.get("id") for entry in partition.get("isrs", [])}
        if None in replicas or None in in_sync:
            raise RuntimeError(f"INCONCLUSIVE: {topic} has invalid replica metadata")
        if not replicas or replicas != in_sync or partition["leader"] not in in_sync:
            raise KafkaTopicPending(topic, "does not have all replicas in sync")
        return partition

    def probe(self, topic: str) -> None:
        """Verify Read access without transferring a topic's retained history."""
        self.check()
        output = self._run(
            "-C",
            "-e",
            "-t",
            topic,
            "-p",
            "0",
            "-o",
            "beginning",
            "-c",
            "1",
            "-f",
            r"%o\n",
            "-X",
            "auto.offset.reset=error",
            "-X",
            "allow.auto.create.topics=false",
            timeout=60,
        )
        self.check()
        if output and re.fullmatch(r"\d+\s*", output) is None:
            raise RuntimeError(f"INCONCLUSIVE: invalid Kafka read probe for {topic}")

    def end_offset(self, topic: str) -> int:
        """Read partition zero's current exclusive end, even after retention."""
        self.check()
        output = self._run("-Q", "-t", f"{topic}:0:-1", "-X", "allow.auto.create.topics=false", timeout=60)
        self.check()
        match = re.fullmatch(rf"{re.escape(topic)} \[0\] offset (\d+)\s*", output)
        if match is None:
            raise RuntimeError(f"INCONCLUSIVE: cannot inspect Kafka end offset for {topic}")
        return int(match.group(1))

    def _metadata(self, topic: str, *, brokers: str, deadline: float | None = None) -> tuple[dict[str, Any], str]:
        """Bind a metadata response to the cluster ID reported by its broker."""
        __tracebackhide__ = True
        _register_brokers(brokers)
        self.check(deadline=deadline)
        # kcat's JSON metadata omits the cluster ID. librdkafka metadata debug
        # emits it on stderr; keep both streams private because they can contain
        # advertised broker hostnames and never save the raw diagnostics.
        args = (
            *self.args[:-1],
            brokers,
            "-L",
            "-J",
            "-t",
            topic,
            "-d",
            "metadata",
            "-X",
            "log.thread.name=true",
            "-X",
            "log.queue=false",
            "-X",
            "log_level=7",
            "-X",
            "allow.auto.create.topics=false",
        )
        try:
            result = subprocess.run(
                args, capture_output=True, text=True, timeout=_bounded_timeout(deadline, limit=60), check=True
            )
        except subprocess.CalledProcessError as exc:
            raise _kcat_failure(exc.returncode, args, exc.stderr, exc.stdout) from None
        except subprocess.TimeoutExpired as exc:
            raise CommandTimedOut(args, exc.timeout) from None
        self.check(deadline=deadline)
        try:
            metadata = json.loads(result.stdout)
            origin = metadata["originating_broker"]["name"]
        except (TypeError, ValueError, KeyError):
            raise RuntimeError("INCONCLUSIVE: Kafka observer metadata is invalid") from None
        ids: set[str] = set()
        origins: set[str] = set()
        for line in (result.stderr or "").splitlines():
            if "|METADATA|" not in line or "ClusterId:" not in line:
                continue
            match = re.search(
                r"\|METADATA\|.*?\[thrd:[^\]]+\]:\s+(\S+):\s+ClusterId:\s*([^,]+),\s*ControllerId:\s*-?\d+\s*$", line
            )
            if match is None or re.fullmatch(r"[A-Za-z0-9_-]+", match[2]) is None:
                raise RuntimeError("INCONCLUSIVE: Kafka observer cluster ID is unavailable or inconsistent")
            origins.add(match[1])
            ids.add(match[2])
        if len(ids) != 1 or not isinstance(origin, str) or origin not in origins:
            raise RuntimeError("INCONCLUSIVE: Kafka observer cluster ID is unavailable or inconsistent")
        return metadata, ids.pop()

    def cluster_id(self, topic: str, *, brokers: str) -> str:
        """Identify one bootstrap endpoint from the observer's own network context."""
        return self._metadata(topic, brokers=brokers)[1]

    def snapshot(self, topic: str, *, offset: int | None = None) -> list[dict[str, Any]]:
        """Read the retained records through the current end of partition zero."""
        self.check()
        output = self._run(
            "-C",
            "-J",
            "-e",
            "-t",
            topic,
            "-p",
            "0",
            "-o",
            "beginning" if offset is None else str(offset),
            "-X",
            "auto.offset.reset=error",
            timeout=60,
        )
        self.check()
        records = [json.loads(line) for line in output.splitlines()]
        self.validate(records, topic=topic, first_offset=offset)
        return records

    def source_snapshot(self, topic: str, *, offset: int | None = None, last: bool = False) -> list[dict[str, Any]]:
        """Capture protobuf values losslessly, including key and Kafka offset."""
        if last and offset is not None:
            raise ValueError("cannot combine an absolute offset with the last-record baseline")
        self.check()
        args = (
            *self.args,
            "-C",
            "-e",
            "-t",
            topic,
            "-p",
            "0",
            "-o",
            "-1" if last else ("beginning" if offset is None else str(offset)),
            "-X",
            "auto.offset.reset=error",
            "-f",
            r"%p\t%o\t%T\t%K\t%S\n%k%s",
            *(("-c", "1") if last else ()),
        )
        try:
            result = subprocess.run(args, capture_output=True, timeout=60, check=True)
        except subprocess.CalledProcessError as exc:
            raise _kcat_failure(exc.returncode, args, exc.stderr, exc.stdout) from None
        except subprocess.TimeoutExpired:
            raise CommandTimedOut(args, 60) from None
        self.check()
        records = self._source_records(result.stdout, topic=topic)
        self.validate(records, topic=topic, first_offset=offset)
        return records

    @staticmethod
    def _source_records(data: bytes, *, topic: str) -> list[dict[str, Any]]:
        """Parse kcat's length-delimited frames without treating protobuf as text."""
        records: list[dict[str, Any]] = []
        position = 0
        while position < len(data):
            end = data.find(b"\n", position)
            if end < 0 or end - position > 100:
                raise ValueError("INCONCLUSIVE: incomplete source Kafka frame header")
            try:
                partition, offset, timestamp, key_size, value_size = (
                    int(part) for part in data[position:end].split(b"\t")
                )
            except ValueError:
                raise ValueError("INCONCLUSIVE: invalid source Kafka frame header") from None
            if key_size < -1 or value_size < -1:
                raise ValueError("INCONCLUSIVE: invalid source Kafka frame size")
            key_length, value_length = max(key_size, 0), max(value_size, 0)
            position = end + 1
            if position + key_length + value_length > len(data):
                raise ValueError("INCONCLUSIVE: incomplete source Kafka frame payload")
            key = data[position : position + key_length]
            position += key_length
            payload = data[position : position + value_length]
            position += value_length
            records.append(
                {
                    "topic": topic,
                    "partition": partition,
                    "offset": offset,
                    "timestamp_ms": timestamp,
                    "key_base64": base64.b64encode(key).decode("ascii") if key_size >= 0 else None,
                    "value_base64": base64.b64encode(payload).decode("ascii") if value_size >= 0 else None,
                }
            )
        return records

    @staticmethod
    def validate(records: list[dict[str, Any]], *, topic: str, first_offset: int | None) -> None:
        expected = first_offset
        for record in records:
            assert record.get("topic") == topic and record.get("partition") == 0, "unexpected Kafka partition"
            offset = record.get("offset")
            assert type(offset) is int and offset >= 0, "Kafka record has an invalid offset"
            if expected is not None:
                assert offset == expected, f"incomplete Kafka capture: expected offset {expected}, got {offset}"
            expected = offset + 1

    @staticmethod
    def payload(record: dict[str, Any]) -> dict[str, Any]:
        payload = record.get("payload")
        if isinstance(payload, str):
            payload = json.loads(payload)
        if not isinstance(payload, dict):
            raise ValueError("Kafka record does not contain a JSON event")
        return payload

    def reader(self, *, topic: str, offset: int, directory: Path) -> DurableReader:
        return DurableReader(self, topic=topic, offset=offset, directory=directory)


class DurableReader:
    """A test billing reader with an atomic SQLite receipt and application log.

    kcat continuously consumes directly from one partition without joining or
    committing a consumer group. SQLite records every offset and applies each
    CloudEvent ID once. This reader does not represent a production provider.
    """

    def __init__(self, kafka: KafkaEvidence, *, topic: str, offset: int, directory: Path) -> None:
        self.kafka, self.topic, self.offset, self.directory = kafka, topic, offset, directory
        self.path = directory / "reader.jsonl"
        self.errors = directory / "reader-diagnostics.txt"
        self.database = sqlite3.connect(directory / "billing-reader.sqlite")
        self.database.executescript(
            "CREATE TABLE receipts (offset INTEGER PRIMARY KEY, event TEXT NOT NULL);"
            "CREATE TABLE applications (event_id TEXT PRIMARY KEY, event TEXT NOT NULL);"
        )
        self._position = 0
        self.process: Any = None
        self._diagnostic_thread: threading.Thread | None = None
        self._last_diagnostic: str | None = None

    def _capture_diagnostics(self, stream: IO[str]) -> None:
        """Continuously drain stderr while retaining only safe error categories."""
        try:
            for line in stream:
                reason = _kcat_reason(line)
                if reason == "query_failed" and not re.search(r"(?i)(?:%3\||\berror\b|\bfatal\b|\bfailed\b)", line):
                    continue
                if (reason == "query_failed" and self._last_diagnostic is not None) or reason == self._last_diagnostic:
                    continue
                self._last_diagnostic = reason
                with suppress(OSError):  # Diagnostics must not affect test results.
                    self.errors.write_text(f"Last observed Kafka reader diagnostic: {reason}\n")
        except (OSError, ValueError):
            pass  # The process may close its stream during teardown.

    @contextmanager
    def running(self) -> Iterator[DurableReader]:
        try:
            self.kafka.check()
            with (
                self.path.open("w") as output,
                managed_process(
                    *self.kafka.args,
                    "-C",
                    "-J",
                    "-u",
                    "-E",
                    "-t",
                    self.topic,
                    "-p",
                    "0",
                    "-o",
                    str(self.offset),
                    "-X",
                    "auto.offset.reset=error",
                    stdout=output,
                    stderr=subprocess.PIPE,
                ) as process,
            ):
                self.process = process
                if process.stderr is not None:
                    self._diagnostic_thread = threading.Thread(
                        target=self._capture_diagnostics, args=(process.stderr,), daemon=True
                    )
                    self._diagnostic_thread.start()
                try:
                    yield self
                finally:
                    # Keep draining until the terminated child has closed its
                    # stderr, then join before managed_process closes the pipe.
                    if process.poll() is None:
                        with suppress(ProcessLookupError):
                            process.terminate()
                    try:
                        process.wait(timeout=10)
                    except subprocess.TimeoutExpired:
                        with suppress(ProcessLookupError):
                            process.kill()
                        with suppress(subprocess.TimeoutExpired):
                            process.wait(timeout=10)
                    if self._diagnostic_thread is not None:
                        self._diagnostic_thread.join(timeout=5)
        finally:
            self.database.close()

    def drain(self) -> None:
        self.kafka.check()
        if self.process is None or (status := self.process.poll()) is not None:
            detail = "not started" if self.process is None else f"exit status {status}"
            if self._diagnostic_thread is not None:
                self._diagnostic_thread.join(timeout=1)
            if self._last_diagnostic:
                detail += f", last diagnostic: {self._last_diagnostic}"
            raise RuntimeError(f"INCONCLUSIVE: Kafka test reader stopped ({detail})")
        with self.path.open() as source:
            source.seek(self._position)
            while True:
                start = source.tell()
                line = source.readline()
                if not line or not line.endswith("\n"):
                    source.seek(start)
                    break
                record = json.loads(line)
                expected = self.offset + self.database.execute("SELECT COUNT(*) FROM receipts").fetchone()[0]
                self.kafka.validate([record], topic=self.topic, first_offset=expected)
                event = self.kafka.payload(record)
                event_id = event.get("id")
                if not isinstance(event_id, str) or not event_id:
                    raise ValueError("Kafka test reader received an event without an ID")
                encoded = json.dumps(event, sort_keys=True, separators=(",", ":"))
                with self.database:
                    self.database.execute("INSERT INTO receipts VALUES (?, ?)", (record["offset"], encoded))
                    existing = self.database.execute(
                        "SELECT event FROM applications WHERE event_id = ?", (event_id,)
                    ).fetchone()
                    if existing is None:
                        self.database.execute("INSERT INTO applications VALUES (?, ?)", (event_id, encoded))
                    elif existing[0] != encoded:
                        raise ValueError(f"Kafka test reader received conflicting payloads for {event_id}")
                self._position = source.tell()
        self.kafka.check()

    def receipts(self) -> list[tuple[int, dict[str, Any]]]:
        self.drain()
        return [
            (offset, json.loads(event))
            for offset, event in self.database.execute("SELECT * FROM receipts ORDER BY offset")
        ]

    def applications(self) -> list[dict[str, Any]]:
        self.drain()
        return [json.loads(row[0]) for row in self.database.execute("SELECT event FROM applications")]

    def snapshot(self) -> tuple[list[tuple[int, dict[str, Any]]], list[dict[str, Any]]]:
        """Read receipts and applications from the same drained ledger state."""
        self.drain()
        receipts = [
            (offset, json.loads(event))
            for offset, event in self.database.execute("SELECT * FROM receipts ORDER BY offset")
        ]
        applications = [json.loads(row[0]) for row in self.database.execute("SELECT event FROM applications")]
        return receipts, applications


def resolve_echo_service(k8s: K8sClient, url: str | None) -> str:
    """Resolve the echo adapter's Service, binding a URL to one Route backend."""
    services = {
        service.get("metadata", {}).get("name"): service
        for service in k8s.list_json(resource="services", namespace=k8s.namespace).get("items", [])
        if service.get("metadata", {}).get("labels", {}).get("app.kubernetes.io/component") == "echo-adapter"
    }
    if url:
        try:
            parsed = urlsplit(url)
            hostname = parsed.hostname
            port = parsed.port
        except ValueError:
            raise ValueError("INCONCLUSIVE: invalid echo adapter URL") from None
        if (
            parsed.scheme not in ("http", "https")
            or not hostname
            or parsed.username is not None
            or parsed.password is not None
            or parsed.path not in ("", "/")
            or parsed.query
            or parsed.fragment
        ):
            raise ValueError("INCONCLUSIVE: invalid echo adapter URL")
        routes = k8s.list_json(resource="routes.route.openshift.io", namespace=k8s.namespace).get("items", [])
        matches = [route for route in routes if route.get("spec", {}).get("host", "").lower() == hostname.lower()]
        if len(matches) != 1:
            raise RuntimeError("INCONCLUSIVE: echo adapter URL does not identify one Route")
        spec = matches[0].get("spec", {})
        target = spec.get("to", {})
        if (
            spec.get("alternateBackends")
            or spec.get("path") not in (None, "", "/")
            or target.get("kind") != "Service"
            or target.get("name") not in services
            or target.get("weight", 100) == 0
            or (port is not None and port != (443 if parsed.scheme == "https" else 80))
        ):
            raise RuntimeError("INCONCLUSIVE: echo adapter Route does not identify one echo Service")
        service = target["name"]
    elif len(services) == 1:
        service = next(iter(services))
    else:
        raise RuntimeError("INCONCLUSIVE: expected one echo-adapter Service")
    if (
        not isinstance(service, str)
        or len(service) > 63
        or not re.fullmatch(r"[a-z0-9](?:[-a-z0-9]*[a-z0-9])?", service)
    ):
        raise RuntimeError("INCONCLUSIVE: invalid echo-adapter Service name")
    return service


class EchoCapture:
    """Persist distinct echo observations and detect replacement or a visible clear.

    A bounded snapshot cannot prove how many times a payload was delivered or
    observe copies evicted between polls. The Kafka reader provides separate,
    continuous offset evidence for the test's usage reconciliation.
    """

    def __init__(self, *, k8s: K8sClient, service: str, directory: Path, cadence: int = 5) -> None:
        self.k8s, self.service, self.directory, self.cadence = k8s, service, directory, cadence
        self.identity = self._identity()
        pod = k8s.get_json(resource="pod", name=self.identity[0])
        containers = [item for item in pod["spec"]["containers"] if item["name"] == "echo-adapter"]
        if len(containers) != 1:
            raise RuntimeError("INCONCLUSIVE: echo adapter container is not unique")
        settings = [item for item in containers[0].get("env", []) if item.get("name") == "ECHO_BUFFER_SIZE"]
        if len(settings) > 1 or (settings and "value" not in settings[0]):
            raise RuntimeError("INCONCLUSIVE: echo adapter buffer size is not directly observable")
        self.capacity = int(settings[0]["value"]) if settings else 1000
        if self.capacity <= 0:
            raise RuntimeError("INCONCLUSIVE: invalid echo adapter buffer size")
        self.previous: list[dict[str, Any]] | None = None
        self.baseline: list[dict[str, Any]] = []
        self.events: list[dict[str, Any]] = []
        self._seen: set[tuple[str, str]] = set()
        self.error: Exception | None = None
        self.stop = threading.Event()
        self.thread: threading.Thread | None = None
        self.finished = False
        self.count = 0

    def _identity(self) -> tuple[str, str, tuple[tuple[str, str, int], ...]]:
        def get(resource: str, name: str) -> dict[str, Any]:
            return json.loads(
                run(*self.k8s.base_args(), "get", resource, name, "-n", self.k8s.namespace, "-o", "json", timeout=5)
            )

        endpoints = get("endpoints", self.service)
        subsets = endpoints.get("subsets", [])
        ready = [address["targetRef"] for subset in subsets for address in subset.get("addresses", [])]
        if len(ready) != 1 or any(item.get("notReadyAddresses") for item in subsets) or ready[0].get("kind") != "Pod":
            raise RuntimeError("INCONCLUSIVE: expected one ready echo-adapter pod")
        pod = get("pod", ready[0]["name"])
        statuses = pod.get("status", {}).get("containerStatuses", [])
        if pod["metadata"]["uid"] != ready[0].get("uid") or not statuses or not all(s.get("ready") for s in statuses):
            raise RuntimeError("INCONCLUSIVE: echo adapter changed or is not ready")
        return (
            pod["metadata"]["name"],
            pod["metadata"]["uid"],
            tuple(sorted((s["name"], s.get("containerID", ""), s.get("restartCount", 0)) for s in statuses)),
        )

    def _read_events(self) -> object:
        """Read the discovered adapter via the authenticated API service proxy."""
        __tracebackhide__ = True
        namespace = self.k8s.namespace
        if len(namespace) > 63 or not re.fullmatch(r"[a-z0-9](?:[a-z0-9-]*[a-z0-9])?", namespace):
            raise ValueError("INCONCLUSIVE: invalid echo adapter namespace")
        path = f"/api/v1/namespaces/{namespace}/services/http:{self.service}:http/proxy/events"
        try:
            result = subprocess.run(
                [*self.k8s.base_args(), "get", "--raw", path], capture_output=True, text=True, timeout=15
            )
        except subprocess.TimeoutExpired:
            failure = "timed out"
            result = None
        except OSError:
            failure = "could not start kubectl"
            result = None
        else:
            failure = (
                "access denied" if result.returncode and "forbidden" in result.stderr.lower() else "request failed"
            )
        if result is None or result.returncode:
            # Command output may contain tenant events; never include it in errors.
            raise RuntimeError(f"INCONCLUSIVE: Kubernetes echo-adapter proxy {failure}")
        try:
            events = json.loads(result.stdout)
        except (TypeError, ValueError):
            events = None
        if events is None:
            raise RuntimeError("INCONCLUSIVE: invalid echo adapter response")
        return events

    def _capture(self) -> None:
        __tracebackhide__ = True
        if self._identity() != self.identity:
            raise RuntimeError("INCONCLUSIVE: echo adapter restarted")
        events = self._read_events()
        if self._identity() != self.identity or not isinstance(events, list) or len(events) > self.capacity:
            raise RuntimeError("INCONCLUSIVE: invalid echo snapshot or changed adapter")
        if any(not isinstance(item, dict) or not isinstance(item.get("id"), str) or not item["id"] for item in events):
            raise RuntimeError("INCONCLUSIVE: echo snapshot has an event without an ID")
        if self.previous is not None and (
            len(events) < len(self.previous)
            or (len(events) < self.capacity and events[: len(self.previous)] != self.previous)
        ):
            raise RuntimeError("INCONCLUSIVE: echo snapshot was cleared or lost its previous contents")
        baseline = self.previous is None
        if baseline:
            self.baseline = list(events)
        for event in events:
            # Do not infer deliveries from overlapping ring snapshots: one
            # retained entry appears repeatedly, and duplicates may be evicted.
            # Keep distinct variants of an ID so conflicts remain observable.
            key = (event["id"], json.dumps(event, sort_keys=True, separators=(",", ":")))
            if key not in self._seen:
                self._seen.add(key)
                if not baseline:
                    self.events.append(event)
        (self.directory / f"echo-{self.count:05d}.json").write_text(json.dumps(events))
        self.count += 1
        self.previous = events

    def _poll(self) -> None:
        while not self.stop.wait(self.cadence):
            try:
                self._capture()
            except Exception as exc:
                self.error = exc
                return

    def check(self) -> None:
        if self.error is not None:
            raise RuntimeError(f"INCONCLUSIVE: echo capture failed: {self.error}") from self.error

    def finish(self) -> None:
        if self.finished:
            return
        self.stop.set()
        if self.thread is not None:
            self.thread.join(timeout=45)
            if self.thread.is_alive():
                raise RuntimeError("INCONCLUSIVE: echo capture did not stop")
        self.check()
        self._capture()
        self.finished = True

    @contextmanager
    def running(self) -> Iterator[EchoCapture]:
        self._capture()
        self.thread = threading.Thread(target=self._poll, daemon=True)
        self.thread.start()
        try:
            yield self
        finally:
            self.finish()
