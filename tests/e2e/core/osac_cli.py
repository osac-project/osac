from __future__ import annotations

import re
import shutil
import subprocess
import tempfile
from typing import Any

from tests.e2e.core.conformance import child_cleaner, finish, grpc_status, track_create
from tests.e2e.core.grpc_client import PUBLIC_API, GRPCClient
from tests.e2e.core.runner import run, run_unchecked


class OsacCLI:
    def __init__(
        self,
        *,
        binary: str,
        address: str,
        token_script: str,
        namespace: str,
        default_instance_type: str | None = None,
        default_disk_image: str | None = None,
        default_storage_tier: str | None = None,
        private: bool = False,
    ) -> None:
        self.binary: str = binary
        self.namespace: str = namespace
        self._address: str = address
        self._token_script: str = token_script
        self._private: bool = private
        self._created_secrets: dict[str, str] = {}
        self.default_instance_type: str | None = default_instance_type
        self.default_disk_image: str | None = default_disk_image
        self.default_storage_tier: str | None = default_storage_tier
        # Each OsacCLI instance gets its own config directory so that parallel
        # xdist workers (or multiple CLI fixtures) don't overwrite each other's
        # login credentials via the shared ~/.config/osac/config.json.
        self._config_dir: str = tempfile.mkdtemp(prefix="osac-config-")
        login_args = ["login", "--address", address, "--insecure", "--token-script", token_script]
        if self._private:
            login_args.append("--private")
        self._run(*login_args)

    def close(self) -> None:
        shutil.rmtree(self._config_dir, ignore_errors=True)

    @property
    def config_dir(self) -> str:
        return self._config_dir

    def _run(self, *args: str, timeout: int = 300) -> str:
        __tracebackhide__ = True  # args can hold the login token script
        return run(self.binary, "--config", self._config_dir, *args, timeout=timeout)

    def _run_unchecked(self, *args: str, timeout: int = 300) -> tuple[str, int]:
        __tracebackhide__ = True
        return run_unchecked(self.binary, "--config", self._config_dir, *args, timeout=timeout)

    def relogin(self) -> None:
        login_args = ["login", "--address", self._address, "--insecure", "--token-script", self._token_script]
        if self._private:
            login_args.append("--private")
        self._run(*login_args)

    @staticmethod
    def _parse_uuid(stdout: str) -> str:
        match: re.Match[str] | None = re.search(r"'([^']+)'", stdout)
        assert match is not None, f"Failed to parse UUID from CLI output: {stdout}"
        return match.group(1)

    def create_hub(self, *, hub_id: str, kubeconfig: str) -> None:
        self._run("create", "hub", "--id", hub_id, "--kubeconfig", kubeconfig, "--namespace", self.namespace)

    def create_compute_instance(
        self,
        *,
        template: str,
        name: str | None = None,
        network_attachments: list[dict[str, Any]] | None = None,
        boot_disk_size: int = 20,
        disk_image: str | None = None,
        boot_disk_storage_tier: str | None = None,
        additional_disks: list[dict[str, Any]] | None = None,
        run_strategy: str = "Always",
        user_data: str | None = None,
        user_data_secret_ref: str | None = None,
        instance_type: str | None = None,
        ssh_key: str | None = None,
        external_ip_attachment: bool = False,
        project: str | None = None,
    ) -> str:
        args: list[str] = [
            "create",
            "computeinstance",
            "--template",
            template,
            "--boot-disk-size",
            str(boot_disk_size),
            "--run-strategy",
            run_strategy,
        ]
        if project is not None:
            args.extend(["--project", project])
        if name is not None:
            args.extend(["--name", name])

        effective_instance_type = instance_type if instance_type is not None else self.default_instance_type
        if effective_instance_type is not None:
            args.extend(["--instance-type", effective_instance_type])
        else:
            raise ValueError("instance_type or default_instance_type must be set")

        effective_disk_image = disk_image if disk_image is not None else self.default_disk_image
        if effective_disk_image is not None:
            args.extend(["--disk-image", effective_disk_image])
        else:
            raise ValueError("disk_image or default_disk_image must be set")

        effective_storage_tier = (
            boot_disk_storage_tier if boot_disk_storage_tier is not None else self.default_storage_tier
        )
        if effective_storage_tier is not None:
            args.extend(["--boot-disk-storage-tier", effective_storage_tier])
        else:
            raise ValueError("boot_disk_storage_tier or default_storage_tier must be set")

        # Add additional disks
        if additional_disks is not None:
            if not additional_disks:
                args.extend(["--additional-disk", ""])
            for idx, disk in enumerate(additional_disks):
                if not isinstance(disk, dict):
                    raise ValueError(f"additional_disks[{idx}]: must be a dict, got {type(disk).__name__}")

                size = disk.get("size_gib")
                if not isinstance(size, int) or isinstance(size, bool) or size <= 0:
                    raise ValueError(f"additional_disks[{idx}]: 'size_gib' must be a positive integer, got {size!r}")

                storage_tier_raw = disk.get("storage_tier")
                if isinstance(storage_tier_raw, dict):
                    storage_tier = storage_tier_raw.get("name", "")
                elif isinstance(storage_tier_raw, str):
                    storage_tier = storage_tier_raw
                else:
                    storage_tier = ""
                if not storage_tier.strip():
                    raise ValueError(
                        f"additional_disks[{idx}]: 'storage_tier' must have a non-empty name, got {storage_tier_raw!r}"
                    )

                # Build --additional-disk flag value: size=<GiB>,storage-tier=<name>
                disk_spec = f"size={size},storage-tier={storage_tier}"
                args.extend(["--additional-disk", disk_spec])

        # Add network attachments
        if network_attachments is not None:
            for idx, attachment in enumerate(network_attachments):
                subnet = attachment.get("subnet")
                if not subnet or not isinstance(subnet, str):
                    raise ValueError(f"network_attachments[{idx}]: 'subnet' must be a non-empty string, got {subnet!r}")

                security_groups = attachment.get("security_groups", [])
                if not isinstance(security_groups, list):
                    raise ValueError(
                        f"network_attachments[{idx}]: 'security_groups' must be a list,"
                        f" got {type(security_groups).__name__}"
                    )

                if security_groups and not all(isinstance(sg, str) and sg for sg in security_groups):
                    raise ValueError(f"network_attachments[{idx}]: all security_groups must be non-empty strings")

                # Build network-attachment flag value
                # Format: subnet=<id>,security-groups=<sg1>,<sg2>
                parts = [f"subnet={subnet}"]
                if security_groups:
                    sg_list = ",".join(security_groups)
                    parts.append(f"security-groups={sg_list}")

                args.extend(["--network-attachment", ",".join(parts)])

        if user_data is not None:
            args.extend(["--user-data", user_data])
        if user_data_secret_ref is not None:
            args.extend(["--user-data-secret", user_data_secret_ref])
        if ssh_key is not None:
            args.extend(["--ssh-key", ssh_key])
        if external_ip_attachment:
            args.append("--external-ip-attachment")

        return track_create(
            "ComputeInstance", name or "ComputeInstance", lambda: self._parse_uuid(self._run(*args)), str
        )

    def delete_compute_instance(self, *, uuid: str) -> None:
        self._run("delete", "computeinstance", uuid)

    def edit_compute_instance(self, *, uuid: str) -> subprocess.CompletedProcess[str]:
        """Edit a ComputeInstance and retain stderr for warning assertions."""
        return subprocess.run(
            (self.binary, "--config", self._config_dir, "edit", "--output", "json", "computeinstance", uuid),
            capture_output=True,
            text=True,
            timeout=300,
            check=True,
        )

    def create_instance_type(
        self,
        *,
        name: str,
        vcpus: int,
        memory_gib: int,
        description: str = "",
        gpu_pci_device_selector: str = "",
        gpu_resource_name: str = "",
        gpu_count: int = 0,
    ) -> str:
        args: list[str] = [
            "create",
            "instancetype",
            "--name",
            name,
            "--vcpus",
            str(vcpus),
            "--memory-gib",
            str(memory_gib),
        ]
        if description:
            args.extend(["--description", description])
        if gpu_pci_device_selector:
            args.extend(["--gpu-pci-device-selector", gpu_pci_device_selector])
        if gpu_resource_name:
            args.extend(["--gpu-resource-name", gpu_resource_name])
        if gpu_count:
            args.extend(["--gpu-count", str(gpu_count)])
        return self._parse_uuid(self._run(*args))

    def describe_instance_type(self, *, name: str) -> str:
        return self._run("describe", "instancetype", name)

    def delete_instance_type(self, *, name: str) -> None:
        self._run("delete", "instancetype", name)

    def create_cluster(
        self,
        *,
        template: str,
        name: str | None = None,
        pull_secret: str | None = None,
        ssh_key: str | None = None,
        version: str | None = None,
        node_sets: dict[str, dict[str, Any]] | list[str] | None = None,
        add_on_operators: list[str] | None = None,
        template_parameters: dict[str, str] | None = None,
        template_parameter_files: dict[str, str] | None = None,
    ) -> str:
        args: list[str] = ["create", "cluster", "--template", template]
        if name is not None:
            args.extend(["--name", name])
        if pull_secret is not None:
            args.extend(["--pull-secret", pull_secret])
        if ssh_key is not None:
            args.extend(["--ssh-key", ssh_key])
        if version is not None:
            args.extend(["--version", version])
        if add_on_operators is not None:
            for operator in add_on_operators:
                args.extend(["--add-on-operator", operator])
        if node_sets is not None:
            if isinstance(node_sets, dict):
                for key, val in node_sets.items():
                    args.extend(
                        [
                            "--node-set",
                            f"name={key},size={val['size']},"
                            f"baremetal-instance-type={val['bare_metal']['instance_type']['name']}",
                        ]
                    )
            elif isinstance(node_sets, list):
                for item in node_sets:
                    args.extend(["--node-set", item])
        if template_parameters is not None:
            for key, value in template_parameters.items():
                args.extend(["-p", f"{key}={value}"])
        if template_parameter_files is not None:
            for key, path in template_parameter_files.items():
                args.extend(["-f", f"{key}={path}"])

        return self._parse_uuid(self._run(*args))

    def create_secret(self, *, name: str, from_files: dict[str, str], secret_type: str | None = None) -> None:
        args: list[str] = ["create", "secret", "--name", name]
        if secret_type is not None:
            args.extend(["--type", secret_type])
        for key, path in from_files.items():
            args.extend(["--from-file", f"{key}={path}"])
        if child_cleaner() is None:
            self._run(*args)
            return

        def create() -> str:
            response = self._run(*args)
            match = re.search(r"\(ID: ([^\s)]+)\)", response)
            if match is None:
                raise RuntimeError("could not determine the created Secret ID")
            return match[1]

        self._created_secrets[name] = track_create("Secret", name, create, str)

    def create_workloadcluster(
        self,
        *,
        name: str,
        source_hub: str,
        types: str,
        secret: str | None = None,
        maas_hub: str | None = None,
        managed_cluster_name: str | None = None,
        managed_cluster_labels: list[str] | None = None,
        managed_cluster_annotations: list[str] | None = None,
        hub_accepts_client: bool | None = None,
    ) -> None:
        args = ["create", "workloadcluster", "--name", name, "--source-hub", source_hub, "--types", types]
        for flag, value in (
            ("--secret", secret),
            ("--maas-hub", maas_hub),
            ("--managed-cluster-name", managed_cluster_name),
        ):
            if value is not None:
                args.extend([flag, value])
        for label in managed_cluster_labels or []:
            args.extend(["--managed-cluster-label", label])
        for annotation in managed_cluster_annotations or []:
            args.extend(["--managed-cluster-annotation", annotation])
        if hub_accepts_client is not None:
            args.extend(["--hub-accepts-client", str(hub_accepts_client).lower()])
        self._run(*args)

    def delete_secret(self, *, name: str, grpc: GRPCClient | None = None) -> None:
        if child_cleaner() is None:
            self._run("delete", "secret", name)
            return
        identity = self._created_secrets.get(name)
        if identity is not None:
            if grpc is None:
                raise ValueError("conformance Secret cleanup requires the owning tenant's gRPC client")
            # The generic CLI resolves both IDs and names. Delete this ID
            # directly and use the public RPC, which redacts the response.
            try:
                grpc.call(service=f"{PUBLIC_API}.Secrets/Delete", data={"id": identity})
            except subprocess.CalledProcessError as exc:
                if not grpc_status(exc, "NotFound"):
                    raise
            finish("Secret", identity)
            self._created_secrets.pop(name, None)

    def get(self, resource: str, *, output: str | None = None) -> str:
        args: list[str] = ["get", resource]
        if output is not None:
            args.extend(["-o", output])
        return self._run(*args)

    def get_add_on_operator(self, *, name: str) -> str:
        return self._run("get", "addonoperators", name, "-o", "json")

    def get_cluster_credential(self, credential: str, *, uuid: str) -> str:
        return self._run("get", credential, uuid)

    def get_unchecked(self, resource: str) -> tuple[str, int]:
        return self._run_unchecked("get", resource)

    def create_cluster_with_catalog_item(
        self,
        *,
        catalog_item: str,
        name: str,
        version: str | None = None,
        pull_secret: str | None = None,
        ssh_key: str | None = None,
        add_on_operators: list[str] | None = None,
    ) -> str:
        args = ["create", "cluster", "--catalog-item", catalog_item, "--name", name]
        if version is not None:
            args.extend(["--version", version])
        if pull_secret is not None:
            args.extend(["--pull-secret", pull_secret])
        if ssh_key is not None:
            args.extend(["--ssh-key", ssh_key])
        if add_on_operators is not None:
            for operator in add_on_operators:
                args.extend(["--add-on-operator", operator])
        return self._parse_uuid(self._run(*args))

    def create_compute_instance_with_catalog_item(
        self,
        *,
        catalog_item: str,
        name: str | None = None,
        subnet: str | None = None,
        security_groups: list[str] | None = None,
    ) -> str:
        args: list[str] = ["create", "computeinstance", "--catalog-item", catalog_item]
        if name is not None:
            args.extend(["--name", name])
        if subnet is not None:
            attachment = f"subnet={subnet}"
            if security_groups:
                attachment += f",security-groups={','.join(security_groups)}"
            args.extend(["--network-attachment", attachment])
        return self._parse_uuid(self._run(*args))

    def scale_cluster(self, *, uuid: str, node_set: str, size: int) -> None:
        self._run("scale", "cluster", uuid, "--node-set", node_set, "--size", str(size))

    def delete_cluster(self, *, uuid: str) -> None:
        self._run("delete", "cluster", uuid)

    def create_baremetal_instance(
        self,
        *,
        name: str,
        catalog_item: str,
        instance_type: str | None = None,
        ssh_key: str | None = None,
        disk_image: str | None = None,
        user_data: str | None = None,
        network_attachments: list[str] | None = None,
        external_ip_attachment: bool = False,
        run_strategy: str | None = None,
    ) -> tuple[str, list[str]]:
        args: list[str] = ["create", "baremetalinstance", "--name", name, "--catalog-item", catalog_item]
        if instance_type is not None:
            args.extend(["--set", f"instance_type.name={instance_type}", "--set", "instance_type.tenant=shared"])
        if ssh_key is not None:
            args.extend(["--ssh-key", ssh_key])
        if disk_image is not None:
            args.extend(["--disk-image", disk_image])
        if user_data is not None:
            args.extend(["--user-data", user_data])
        if external_ip_attachment:
            args.extend(["--external-ip-attachment"])
        # CLI accepts Always|Halted (case-insensitive). Used by FR-12 create-time Halted coverage.
        if run_strategy is not None:
            args.extend(["--run-strategy", run_strategy])
        for na in network_attachments or []:
            args.extend(["--network-attachment", na])

        def create() -> tuple[str, list[str]]:
            result = subprocess.run(
                [self.binary, "--config", self._config_dir, *args],
                capture_output=True,
                text=True,
                timeout=300,
                check=True,
            )
            warnings = [
                line.removeprefix("Warning: ") for line in result.stderr.splitlines() if line.startswith("Warning: ")
            ]
            return self._parse_uuid(result.stdout.strip()), warnings

        return track_create("BareMetalInstance", name, create, lambda result: result[0])

    def describe_baremetal_instance(self, *, name: str) -> str:
        return self._run("describe", "baremetalinstance", name)

    def delete_baremetal_instance(self, *, uuid: str) -> None:
        self._run("delete", "baremetalinstance", uuid)
