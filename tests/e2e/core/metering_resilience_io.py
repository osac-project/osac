"""Read Kafka independently and retain the test reader's billing applications."""

from __future__ import annotations

import base64
import binascii
import json
import os
import re
import sqlite3
import subprocess
import tempfile
import threading
import uuid
from collections.abc import Callable, Iterator
from contextlib import contextmanager
from datetime import UTC, datetime
from pathlib import Path, PurePosixPath
from typing import Any
from urllib.request import urlopen

from tests.e2e.core.failures import E2EFailure, Kind
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.runner import CommandFailed, CommandTimedOut, managed_process, run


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
        self.directory: tempfile.TemporaryDirectory[str] | None = None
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

    def create(self) -> Path:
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
        self.directory = tempfile.TemporaryDirectory(prefix="osac-metering-kcat-")
        directory = Path(self.directory.name)
        ca_file = directory / "ca.pem"
        ca_file.write_text(ca)
        os.chmod(ca_file, 0o600)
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
        config = directory / "kcat.conf"
        fd = os.open(config, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        with os.fdopen(fd, "w") as output:
            output.write(
                "security.protocol=SASL_SSL\nsasl.mechanism=SCRAM-SHA-512\n"
                f"sasl.username={self.name}\nsasl.password={password}\nssl.ca.location={ca_file}\n"
            )
        return config

    def close(self) -> None:
        try:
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
        finally:
            if self.directory is not None:
                self.directory.cleanup()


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

    def _manifest(self) -> dict[str, Any]:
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
                "securityContext": {"runAsNonRoot": True, "seccompProfile": {"type": "RuntimeDefault"}},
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
        if self.image == self.default_image:
            manifest["spec"]["nodeSelector"] = {"kubernetes.io/arch": "amd64"}
        return manifest

    def create(self) -> None:
        self.attempted = True
        created = json.loads(self._command("create", "-f", "-", "-o", "json", data=self._manifest()))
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

    def _current_identity(self) -> tuple[str, int]:
        pod = self.hub.get_json(resource="pod", name=self.name, namespace=self.namespace)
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

    def check(self) -> None:
        if self.identity is None or self._current_identity() != self.identity:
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
    """A group query failure with only an allowlisted diagnostic retained."""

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
        super().__init__(returncode, args, stderr=f"Kafka group query failed ({reason})")


class KafkaConsumerLag:
    """Read a consumer group's committed position without joining the group."""

    @staticmethod
    def _script(properties: str, brokers: str, group: str, topic: str) -> str:
        """Query only the selected partition using the broker's Kafka client."""
        # The entire script, including credentials, is sent over stdin. Never put
        # its contents in a command argument, log, artifact, or exception.
        __tracebackhide__ = True

        def java_string(value: str) -> str:
            __tracebackhide__ = True
            try:
                encoded = base64.b64encode(value.encode("utf-8")).decode("ascii")
            except UnicodeEncodeError:
                raise ValueError("INCONCLUSIVE: unsupported Kafka query text encoding") from None
            return f'new String(Base64.getDecoder().decode("{encoded}"), java.nio.charset.StandardCharsets.UTF_8)'

        return f"""\
import java.util.*;
import java.util.concurrent.*;
import java.io.*;
import org.apache.kafka.clients.admin.*;
import org.apache.kafka.common.*;
var properties = new Properties();
properties.load(new StringReader({java_string(properties)}));
properties.setProperty("bootstrap.servers", {java_string(brokers)});
properties.setProperty("request.timeout.ms", "10000");
properties.setProperty("default.api.timeout.ms", "15000");
try (var admin = Admin.create(properties)) {{
    var group = {java_string(group)};
    var partition = new TopicPartition({java_string(topic)}, 0);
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

    def __init__(self, *, hub: K8sClient, namespace: str, cluster: str, brokers: str, group: str, config: Path) -> None:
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
        if any(char in username + password for char in "\r\n\x00"):
            raise ValueError("INCONCLUSIVE: unsupported Kafka credential format")
        ca = Path(ca_path).read_text()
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

    def sample(self, topic: str, *, avoid_pod: str | None = None) -> dict[str, Any]:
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
            "jshell",
            "--class-path",
            "/opt/kafka/libs/*",
            "--feedback",
            "silent",
            "-",
        )
        script = self._script(self._properties(), self.brokers, self.group, topic)
        try:
            result = subprocess.run(args, input=script, capture_output=True, text=True, timeout=45, check=True)
        except subprocess.CalledProcessError as exc:
            # Java diagnostics can echo escaped credentials; do not retain them.
            raise ConsumerLagQueryFailed(exc.returncode, args, f"{exc.stdout or ''}\n{exc.stderr or ''}") from None
        except subprocess.TimeoutExpired:
            raise CommandTimedOut(args, 45) from None
        output = f"{result.stdout or ''}\n{result.stderr or ''}"
        errors = [line for line in result.stdout.splitlines() if line.startswith("OSAC_LAG_ERROR ")]
        if errors:
            failure = ConsumerLagQueryFailed(1, args, "\n".join(errors))
            if failure.reason == "group_no_offsets":
                raise ConsumerLagUnavailable(
                    "INCONCLUSIVE: consumer group has no committed Kafka offset", "no_committed_offset"
                ) from None
            raise failure from None
        matches = [line.split() for line in result.stdout.splitlines() if line.startswith("OSAC_LAG_RESULT ")]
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


class KafkaEvidence:
    """A read-only, partition-specific Kafka observer using a kcat config file."""

    def __init__(
        self, *, brokers: str, config: str, prefix: tuple[str, ...] = (), check: Callable[[], None] | None = None
    ) -> None:
        self.brokers = brokers
        self.args = (*prefix, "kcat", "-F", config, "-b", brokers)
        self._check = check

    def check(self) -> None:
        if self._check is not None:
            self._check()

    def verify_topic(self, topic: str) -> dict[str, Any]:
        self.check()
        metadata = json.loads(run(*self.args, "-L", "-J", "-t", topic, timeout=60))
        self.check()
        matches = [item for item in metadata.get("topics", []) if item.get("topic") == topic]
        if len(matches) != 1 or matches[0].get("error"):
            raise RuntimeError(f"INCONCLUSIVE: cannot inspect Kafka topic {topic}")
        partitions = matches[0].get("partitions", [])
        if len(partitions) != 1 or partitions[0].get("partition") != 0 or partitions[0].get("leader", -1) < 0:
            raise RuntimeError(f"INCONCLUSIVE: {topic} must have one healthy partition")
        partition = partitions[0]
        if partition.get("error"):
            raise RuntimeError(f"INCONCLUSIVE: Kafka partition is unavailable for {topic}")
        replicas = {entry.get("id") for entry in partition.get("replicas", [])}
        in_sync = {entry.get("id") for entry in partition.get("isrs", [])}
        if not replicas or None in replicas or replicas != in_sync or partition["leader"] not in in_sync:
            raise RuntimeError(f"INCONCLUSIVE: {topic} does not have all replicas in sync")
        return partition

    def snapshot(self, topic: str, *, offset: int | None = None) -> list[dict[str, Any]]:
        """Read the retained records through the current end of partition zero."""
        self.check()
        output = run(
            *self.args,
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
            # Raw source records may contain private data; never put stdout in an error.
            raise CommandFailed(exc.returncode, args, stderr=exc.stderr) from None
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
        self.errors = directory / "reader.stderr"
        self.database = sqlite3.connect(directory / "billing-reader.sqlite")
        self.database.executescript(
            "CREATE TABLE receipts (offset INTEGER PRIMARY KEY, event TEXT NOT NULL);"
            "CREATE TABLE applications (event_id TEXT PRIMARY KEY, event TEXT NOT NULL);"
        )
        self._position = 0
        self.process: Any = None

    @contextmanager
    def running(self) -> Iterator[DurableReader]:
        try:
            self.kafka.check()
            with (
                self.path.open("w") as output,
                self.errors.open("w") as errors,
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
                    stderr=errors,
                ) as process,
            ):
                self.process = process
                yield self
        finally:
            self.database.close()

    def drain(self) -> None:
        self.kafka.check()
        if self.process is None or self.process.poll() is not None:
            raise RuntimeError(f"INCONCLUSIVE: Kafka test reader stopped; inspect {self.errors}")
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


class EchoCapture:
    """Persist overlapping echo snapshots and detect replacement or rollover."""

    def __init__(self, *, k8s: K8sClient, url: str, directory: Path, cadence: int = 5) -> None:
        self.k8s, self.url, self.directory, self.cadence = k8s, url.rstrip("/"), directory, cadence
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
        self.events: list[dict[str, Any]] = []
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

        endpoints = get("endpoints", "osac-metering-echo-adapter")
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

    def _capture(self) -> None:
        if self._identity() != self.identity:
            raise RuntimeError("INCONCLUSIVE: echo adapter restarted")
        with urlopen(f"{self.url}/events", timeout=15) as response:
            events = json.load(response)
        if self._identity() != self.identity or not isinstance(events, list) or len(events) > self.capacity:
            raise RuntimeError("INCONCLUSIVE: invalid echo snapshot or changed adapter")
        if any(not isinstance(item, dict) or not item.get("id") for item in events):
            raise RuntimeError("INCONCLUSIVE: echo snapshot has an event without an ID")
        if self.previous is None:
            added: list[dict[str, Any]] = []
        elif len(events) < self.capacity:
            if events[: len(self.previous)] != self.previous:
                raise RuntimeError("INCONCLUSIVE: echo snapshot lost its previous contents")
            added = events[len(self.previous) :]
        else:
            overlaps = [
                count
                for count in range(1, min(len(self.previous), len(events)) + 1)
                if self.previous[-count:] == events[:count]
            ]
            if len(overlaps) != 1:
                raise RuntimeError("INCONCLUSIVE: echo snapshots cannot prove continuous buffer coverage")
            added = events[overlaps[0] :]
        (self.directory / f"echo-{self.count:05d}.json").write_text(json.dumps(events))
        self.count += 1
        self.previous = events
        self.events.extend(added)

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
