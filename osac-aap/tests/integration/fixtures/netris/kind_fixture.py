#!/usr/bin/env python3
"""Run a per-test Netris fake inside an isolated Kind cluster.

The ``run`` command starts the existing fake behind a ClusterIP Service,
forwards its admin API to loopback for the profile command, and removes the
fixture resources after that command exits.
"""

from __future__ import annotations

import argparse
import base64
import json
import os
import re
import secrets
import socket
import ssl
import subprocess
import sys
import tempfile
import threading
import time
import uuid
from pathlib import Path
from typing import IO, Any
from urllib.error import URLError
from urllib.request import HTTPSHandler, ProxyHandler, Request, build_opener

PORT = 8080
FIXTURE_DIR = Path(__file__).resolve().parent
FAKE_NETRIS = FIXTURE_DIR / "fake_netris.py"
RESOURCE_TYPES = ("secret", "configmap", "service", "deployment")
RUN_ID_LABEL = "osac.openshift.io/test-run-id"


def _validate_dns_label(value: str, field: str) -> None:
    if len(value) > 63 or not re.fullmatch(r"[a-z0-9](?:[-a-z0-9]*[a-z0-9])?", value):
        raise ValueError(f"{field} must be a DNS label of at most 63 characters")


def _metadata(name: str, namespace: str, labels: dict[str, str]) -> dict[str, Any]:
    return {"name": name, "namespace": namespace, "labels": labels}


def _generate_tls_material(name: str, namespace: str) -> tuple[str, str]:
    """Create a short-lived self-signed certificate for this fake service."""
    with tempfile.TemporaryDirectory(prefix="osac-netris-tls-") as directory:
        certificate_path = Path(directory) / "tls.crt"
        private_key_path = Path(directory) / "tls.key"
        try:
            subprocess.run(
                [
                    "openssl",
                    "req",
                    "-x509",
                    "-newkey",
                    "rsa:2048",
                    "-nodes",
                    "-days",
                    "1",
                    "-keyout",
                    str(private_key_path),
                    "-out",
                    str(certificate_path),
                    "-subj",
                    f"/CN={name}.{namespace}.svc.cluster.local",
                    "-addext",
                    f"subjectAltName=DNS:{name}.{namespace}.svc.cluster.local,IP:127.0.0.1",
                ],
                capture_output=True,
                check=True,
                text=True,
                timeout=30,
            )
        except (OSError, subprocess.SubprocessError) as error:
            raise RuntimeError("could not create the Netris fixture TLS certificate with openssl") from error

        return (
            certificate_path.read_text(encoding="utf-8"),
            private_key_path.read_text(encoding="utf-8"),
        )


def build_resources(
    name: str,
    namespace: str,
    image: str,
    pull_policy: str = "IfNotPresent",
    run_id: str | None = None,
    *,
    tls_certificate: str,
    tls_private_key: str,
) -> list[dict[str, Any]]:
    """Build the namespaced HTTPS resources for one isolated fake Netris server."""
    _validate_dns_label(name, "name")
    _validate_dns_label(namespace, "namespace")
    if not image.strip():
        raise ValueError("image must not be empty")
    if run_id is None:
        run_id = uuid.uuid4().hex

    labels = {
        "app.kubernetes.io/name": "netris-fake",
        "app.kubernetes.io/instance": name,
        "app.kubernetes.io/managed-by": "osac-aap-test-fixture",
        RUN_ID_LABEL: run_id,
    }
    metadata = _metadata(name, namespace, labels)
    fake_source = FAKE_NETRIS.read_text(encoding="utf-8")

    tls_secret = {
        "apiVersion": "v1",
        "kind": "Secret",
        "metadata": metadata,
        "type": "kubernetes.io/tls",
        "data": {
            "tls.crt": base64.b64encode(tls_certificate.encode()).decode("ascii"),
            "tls.key": base64.b64encode(tls_private_key.encode()).decode("ascii"),
        },
    }
    config_map = {
        "apiVersion": "v1",
        "kind": "ConfigMap",
        "metadata": metadata,
        "data": {"fake_netris.py": fake_source},
    }
    service = {
        "apiVersion": "v1",
        "kind": "Service",
        "metadata": metadata,
        "spec": {
            "type": "ClusterIP",
            "selector": labels,
            "ports": [{"name": "https", "port": PORT, "protocol": "TCP", "targetPort": "https"}],
        },
    }
    deployment = {
        "apiVersion": "apps/v1",
        "kind": "Deployment",
        "metadata": metadata,
        "spec": {
            "replicas": 1,
            "selector": {"matchLabels": labels},
            "template": {
                "metadata": {"labels": labels},
                "spec": {
                    "automountServiceAccountToken": False,
                    "securityContext": {
                        "runAsNonRoot": True,
                        "runAsUser": 1000,
                        "runAsGroup": 1000,
                        "fsGroup": 1000,
                        "seccompProfile": {"type": "RuntimeDefault"},
                    },
                    "containers": [
                        {
                            "name": "netris-fake",
                            "image": image,
                            "imagePullPolicy": pull_policy,
                            "command": ["python3", "/fixture/fake_netris.py"],
                            "args": [
                                "--host",
                                "0.0.0.0",
                                "--port",
                                str(PORT),
                                "--port-file",
                                "/state/port",
                                "--state-file",
                                "/state/state.json",
                                "--tls-cert-file",
                                "/tls/tls.crt",
                                "--tls-key-file",
                                "/tls/tls.key",
                            ],
                            "env": [{"name": "PYTHONDONTWRITEBYTECODE", "value": "1"}],
                            "ports": [{"name": "https", "containerPort": PORT, "protocol": "TCP"}],
                            "readinessProbe": {
                                "httpGet": {
                                    "path": "/__admin/state",
                                    "port": "https",
                                    "scheme": "HTTPS",
                                },
                                "periodSeconds": 2,
                                "timeoutSeconds": 1,
                                "failureThreshold": 30,
                            },
                            "resources": {
                                "requests": {"cpu": "10m", "memory": "32Mi"},
                                "limits": {"cpu": "250m", "memory": "128Mi"},
                            },
                            "securityContext": {
                                "allowPrivilegeEscalation": False,
                                "capabilities": {"drop": ["ALL"]},
                                "readOnlyRootFilesystem": True,
                            },
                            "volumeMounts": [
                                {"name": "fixture", "mountPath": "/fixture", "readOnly": True},
                                {"name": "state", "mountPath": "/state"},
                                {"name": "tls", "mountPath": "/tls", "readOnly": True},
                            ],
                        }
                    ],
                    "volumes": [
                        {
                            "name": "fixture",
                            "configMap": {
                                "name": name,
                                "defaultMode": 0o444,
                                "items": [{"key": "fake_netris.py", "path": "fake_netris.py"}],
                            },
                        },
                        {"name": "state", "emptyDir": {}},
                        {
                            "name": "tls",
                            "secret": {"secretName": name, "defaultMode": 0o440},
                        },
                    ],
                },
            },
        },
    }
    return [tls_secret, config_map, service, deployment]


class NetrisKindFixture:
    """Manage one fake Netris instance in a Kubernetes namespace."""

    def __init__(
        self,
        name: str,
        namespace: str,
        image: str | None,
        kubectl: str = "kubectl",
        kubeconfig: str | None = None,
        readiness_timeout: int = 120,
        pull_policy: str = "IfNotPresent",
    ) -> None:
        _validate_dns_label(name, "name")
        _validate_dns_label(namespace, "namespace")
        if image is not None and not image.strip():
            raise ValueError("image must not be empty")
        if readiness_timeout < 1:
            raise ValueError("readiness timeout must be positive")
        self.name = name
        self.namespace = namespace
        self.image = image
        self.kubectl = kubectl
        self.kubeconfig = kubeconfig
        self.readiness_timeout = readiness_timeout
        self.pull_policy = pull_policy
        self._run_id = uuid.uuid4().hex
        self._created_resources: list[str] | None = None
        self._port_forward: subprocess.Popen[str] | None = None
        self._port_forward_log: IO[str] | None = None
        self._admin_keepalive_stop = threading.Event()
        self._admin_keepalive_thread: threading.Thread | None = None
        self.admin_url: str | None = None
        self.tls_certificate: str | None = None

    @property
    def service_url(self) -> str:
        return f"https://{self.name}.{self.namespace}.svc.cluster.local:{PORT}"

    def _kubectl_command(self, *args: str) -> list[str]:
        command = [self.kubectl]
        if self.kubeconfig:
            command.extend(["--kubeconfig", self.kubeconfig])
        return [*command, "--namespace", self.namespace, *args]

    def _run_kubectl(
        self,
        *args: str,
        input_text: str | None = None,
        timeout: int | None = None,
    ) -> subprocess.CompletedProcess[str]:
        command = self._kubectl_command(*args)
        result = subprocess.run(
            command,
            input=input_text,
            text=True,
            capture_output=True,
            check=False,
            timeout=timeout,
        )
        if result.returncode:
            message = result.stderr.strip() or result.stdout.strip() or "command failed"
            raise RuntimeError(f"kubectl {' '.join(args[:2])} failed: {message}")
        return result

    def _delete(self, resources: list[str], *, run_id: str | None = None) -> None:
        if not resources:
            return
        resource_types = ",".join(
            dict.fromkeys(resource.split("/", 1)[0] for resource in resources)
        )
        selector = (
            "app.kubernetes.io/managed-by=osac-aap-test-fixture,"
            f"app.kubernetes.io/instance={self.name}"
        )
        if run_id is not None:
            selector += f",{RUN_ID_LABEL}={run_id}"
        result = subprocess.run(
            self._kubectl_command(
                "delete",
                resource_types,
                "--selector",
                selector,
                "--cascade=foreground",
                "--ignore-not-found=true",
                "--wait=true",
            ),
            text=True,
            capture_output=True,
            check=False,
            timeout=self.readiness_timeout,
        )
        if result.returncode:
            message = result.stderr.strip() or result.stdout.strip() or "command failed"
            raise RuntimeError(f"kubectl delete failed: {message}")

    def start(self) -> str:
        if self._created_resources is not None:
            raise RuntimeError("this fake Netris fixture has already been started")
        if not self.image:
            raise ValueError("image is required to start the fake Netris fixture")

        self._created_resources = []
        try:
            tls_certificate, tls_private_key = _generate_tls_material(self.name, self.namespace)
            self.tls_certificate = tls_certificate
            for resource in build_resources(
                self.name,
                self.namespace,
                self.image,
                self.pull_policy,
                self._run_id,
                tls_certificate=tls_certificate,
                tls_private_key=tls_private_key,
            ):
                kind = resource["kind"].lower()
                self._run_kubectl(
                    "create",
                    "-f",
                    "-",
                    input_text=json.dumps(resource),
                    timeout=self.readiness_timeout,
                )
                self._created_resources.append(f"{kind}/{self.name}")
            self._run_kubectl(
                "rollout",
                "status",
                f"deployment/{self.name}",
                f"--timeout={self.readiness_timeout}s",
                timeout=self.readiness_timeout + 5,
            )
            return self.service_url
        except Exception as error:
            self._created_resources = [
                f"{kind}/{self.name}" for kind in RESOURCE_TYPES
            ]
            try:
                self._delete(self._created_resources, run_id=self._run_id)
                self._created_resources.clear()
            except Exception as cleanup_error:
                raise RuntimeError(
                    f"{error}; fixture cleanup also failed: {cleanup_error}"
                ) from error
            raise

    def start_admin_forward(self) -> str:
        if self._created_resources is None or not self._created_resources:
            raise RuntimeError("start the fake Netris fixture before forwarding its admin API")
        with socket.socket() as listener:
            listener.bind(("127.0.0.1", 0))
            local_port = listener.getsockname()[1]

        self.admin_url = f"https://127.0.0.1:{local_port}"
        self._port_forward_log = tempfile.TemporaryFile(mode="w+t")
        command = self._kubectl_command(
            "port-forward",
            f"service/{self.name}",
            f"{local_port}:{PORT}",
            "--address=127.0.0.1",
        )
        try:
            self._port_forward = subprocess.Popen(
                command,
                stdout=self._port_forward_log,
                stderr=self._port_forward_log,
                text=True,
            )
            self._wait_for_admin()
            self._admin_keepalive_thread = threading.Thread(
                target=self._keep_admin_forward_alive,
                args=(self._admin_keepalive_stop,),
                daemon=True,
                name=f"{self.name}-admin-keepalive",
            )
            self._admin_keepalive_thread.start()
        except Exception:
            self.stop_port_forward()
            raise
        return self.admin_url

    def _wait_for_admin(self) -> None:
        assert self.admin_url
        if not self.tls_certificate:
            raise RuntimeError("the fake Netris admin certificate is unavailable")
        deadline = time.monotonic() + self.readiness_timeout
        opener = build_opener(
            ProxyHandler({}),
            HTTPSHandler(context=ssl.create_default_context(cadata=self.tls_certificate)),
        )
        while time.monotonic() < deadline:
            if self._port_forward and self._port_forward.poll() is not None:
                raise RuntimeError(f"kubectl port-forward exited: {self._port_forward_output()}")
            try:
                request = Request(f"{self.admin_url}/__admin/state")
                with opener.open(request, timeout=1) as response:
                    if response.status == 200:
                        return
            except (OSError, URLError):
                time.sleep(0.2)
        raise RuntimeError(
            f"Netris fake admin API did not become ready at {self.admin_url}: "
            f"{self._port_forward_output()}"
        )

    def _keep_admin_forward_alive(self, stop_event: threading.Event, interval: float = 30) -> None:
        """Keep the loopback tunnel active while a profile runs for several minutes."""
        assert self.admin_url
        if not self.tls_certificate:
            return
        opener = build_opener(
            ProxyHandler({}),
            HTTPSHandler(context=ssl.create_default_context(cadata=self.tls_certificate)),
        )
        while not stop_event.wait(interval):
            if not self._port_forward or self._port_forward.poll() is not None:
                return
            try:
                with opener.open(Request(f"{self.admin_url}/__admin/state"), timeout=5) as response:
                    if response.status != 200:
                        continue
            except (OSError, URLError):
                continue

    def _port_forward_output(self) -> str:
        if not self._port_forward_log:
            return ""
        self._port_forward_log.flush()
        self._port_forward_log.seek(0)
        return self._port_forward_log.read().strip()

    def stop_port_forward(self) -> None:
        self._admin_keepalive_stop.set()
        if self._admin_keepalive_thread:
            self._admin_keepalive_thread.join(timeout=5)
            self._admin_keepalive_thread = None
        if self._port_forward:
            if self._port_forward.poll() is None:
                self._port_forward.terminate()
                try:
                    self._port_forward.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    self._port_forward.kill()
                    self._port_forward.wait(timeout=5)
            self._port_forward = None
        if self._port_forward_log:
            self._port_forward_log.close()
            self._port_forward_log = None

    def stop(self) -> None:
        if self._created_resources is None:
            resources = [f"{kind}/{self.name}" for kind in RESOURCE_TYPES]
            run_id = None
        else:
            resources = list(self._created_resources)
            run_id = self._run_id
        self._delete(resources, run_id=run_id)
        if self._created_resources is not None:
            self._created_resources.clear()

    def consumer_environment(self) -> dict[str, str]:
        if not self.admin_url:
            raise RuntimeError("the fake Netris admin port-forward is not ready")
        if not self.tls_certificate:
            raise RuntimeError("the fake Netris admin CA certificate is unavailable")
        environment = os.environ.copy()
        environment.update(
            {
                "NETRIS_CONTROLLER_URL": self.service_url,
                "NETRIS_USERNAME": "osac",
                "NETRIS_PASSWORD": secrets.token_urlsafe(32),
                "NETRIS_FAKE_ADMIN_URL": self.admin_url,
                "NETRIS_FAKE_ADMIN_CA": self.tls_certificate,
                "NETRIS_FAKE_NAME": self.name,
                "NETRIS_FAKE_NAMESPACE": self.namespace,
            }
        )
        return environment

    def __enter__(self) -> NetrisKindFixture:
        try:
            self.start()
            self.start_admin_forward()
        except BaseException:
            self.stop_port_forward()
            try:
                self.stop()
            except Exception as cleanup_error:
                print(f"Netris fake cleanup failed: {cleanup_error}", file=sys.stderr)
            raise
        return self

    def __exit__(self, exc_type: Any, exc: Any, traceback: Any) -> bool:
        errors = []
        try:
            self.stop_port_forward()
        except Exception as error:
            errors.append(error)
        try:
            self.stop()
        except Exception as error:
            errors.append(error)
        if errors:
            message = "; ".join(str(error) for error in errors)
            if exc is None:
                raise RuntimeError(f"Netris fake cleanup failed: {message}")
            print(f"Netris fake cleanup failed: {message}", file=sys.stderr)
        return False


def run_profile_command(fixture: NetrisKindFixture, command: list[str]) -> int:
    """Run one profile command with fixture settings and unconditional cleanup."""
    with fixture:
        print(f"Netris fake available at {fixture.service_url}", file=sys.stderr)
        result = subprocess.run(command, env=fixture.consumer_environment(), check=False)
        return result.returncode


def _add_common_arguments(
    parser: argparse.ArgumentParser,
    *,
    include_image: bool,
    require_name: bool = False,
) -> None:
    parser.add_argument("--namespace", required=True, help="existing isolated test namespace")
    parser.add_argument("--name", required=require_name, help="fixture resource name")
    if include_image:
        parser.add_argument(
            "--image",
            required=True,
            help="AAP execution-environment image available to Kind",
        )
        parser.add_argument(
            "--pull-policy",
            default="IfNotPresent",
            choices=["Always", "IfNotPresent", "Never"],
        )
    parser.add_argument("--kubectl", default="kubectl", help="kubectl executable")
    parser.add_argument("--kubeconfig", help="optional kubeconfig for the isolated Kind cluster")
    parser.add_argument(
        "--readiness-timeout",
        type=int,
        default=120,
        help="startup timeout in seconds",
    )


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=__doc__)
    subparsers = parser.add_subparsers(dest="action", required=True)
    start = subparsers.add_parser("start", help="create the fake endpoint")
    _add_common_arguments(start, include_image=True, require_name=True)

    stop = subparsers.add_parser("stop", help="delete one named fake endpoint")
    _add_common_arguments(stop, include_image=False, require_name=True)

    run = subparsers.add_parser("run", help="run a command with a temporary fixture")
    _add_common_arguments(run, include_image=True)
    run.add_argument("command", nargs=argparse.REMAINDER, help="profile command after --")
    return parser


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    name = args.name or f"netris-fake-{uuid.uuid4().hex[:10]}"
    if args.action == "run" and args.command and args.command[0] == "--":
        args.command = args.command[1:]
    if args.action == "run" and not args.command:
        print("run requires a command after --", file=sys.stderr)
        return 2

    try:
        fixture = NetrisKindFixture(
            name=name,
            namespace=args.namespace,
            image=getattr(args, "image", None),
            kubectl=args.kubectl,
            kubeconfig=args.kubeconfig,
            readiness_timeout=args.readiness_timeout,
            pull_policy=getattr(args, "pull_policy", "IfNotPresent"),
        )
        if args.action == "start":
            url = fixture.start()
            print(json.dumps({"name": name, "namespace": args.namespace, "url": url}))
            return 0
        if args.action == "stop":
            fixture.stop()
            return 0
        return run_profile_command(fixture, args.command)
    except (OSError, RuntimeError, ValueError, subprocess.SubprocessError) as error:
        print(f"Netris fake fixture error: {error}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
