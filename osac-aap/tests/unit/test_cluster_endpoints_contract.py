"""Verify the ClusterOrder-owned endpoint task and AAP launch contracts."""

import json
import os
import secrets
import subprocess
import sys
from pathlib import Path

import dns.name
import dns.rcode
import dns.rdatatype
import pytest
import yaml

from .rfc2136_fake_server import FakeRFC2136Server

AAP_ROOT = Path(__file__).resolve().parents[2]
COLLECTIONS = AAP_ROOT / "collections/ansible_collections/osac"
TASKS = COLLECTIONS / "service/roles/cluster_endpoints/tasks"
METALLB_TASKS = COLLECTIONS / "service/roles/metallb_ingress/tasks"
ROUTE53_DNS_TASKS = AAP_ROOT / "collections/ansible_collections/dns/route53/roles/dns/tasks"
PLAYBOOK = AAP_ROOT / "playbook_osac_cluster_endpoints.yml"
TEST_FIXTURES = AAP_ROOT / "tests/unit/fixtures/cluster_endpoints"
ANSIBLE_PLAYBOOK = Path(sys.executable).parent / "ansible-playbook"


def load(path: Path):
    return yaml.safe_load(path.read_text())


def named(tasks: list[dict]) -> dict[str, dict]:
    return {task["name"]: task for task in tasks}


def test_endpoint_playbook_has_a_fixed_task_allowlist_and_rejects_extra_vars() -> None:
    play = load(PLAYBOOK)[0]
    assert "hostedClusterName" in str(play["vars"]["hosted_cluster_name"])
    assert "osac_job_vars.hosted_cluster_name" in str(play["vars"]["hosted_cluster_name"])
    pre_tasks = named(play["pre_tasks"])
    validation = pre_tasks["Check the endpoint task input"]
    allowed = validation["vars"]["cluster_endpoint_tasks"]

    assert allowed == [
        "configure_guest_ingress",
        "publish_public_dns_api",
        "remove_public_dns_api",
        "publish_public_dns_ingress",
        "remove_public_dns_ingress",
        "initialize_public_dns_api",
        "initialize_public_dns_ingress",
        "activate_replacement_public_dns_api",
        "activate_replacement_public_dns_ingress",
    ]
    assert "osac_job_vars.task" in str(validation["ansible.builtin.assert"]["that"])
    extra_vars_guard = pre_tasks["Reject unapproved extra variables"]
    assert "launch_extra_vars" in str(extra_vars_guard)
    assert "osac_job_vars" in str(extra_vars_guard)

    dispatch = play["tasks"][0]["ansible.builtin.include_role"]
    assert dispatch == {
        "name": "osac.service.cluster_endpoints",
        "tasks_from": "main.yaml",
    }
    endpoint_tasks = load(TASKS / "main.yaml")
    publication_preflight = named(endpoint_tasks)["Validate the DNS domain before publishing ClusterOrder records"]
    assert (
        "osac_job_vars.task in ['publish_public_dns_api', 'publish_public_dns_ingress']"
    ) in publication_preflight["when"]
    publication_assert = publication_preflight["block"][0]["ansible.builtin.assert"]
    assert "hosted_cluster_base_domain" in str(publication_assert["that"])
    assert "external_access_supported_base_domains" in str(
        publication_assert["that"]
    )
    preflight_error = publication_preflight["rescue"][0]["ansible.builtin.set_stats"]["data"]["osac_error"]
    assert preflight_error["retryable"] is False
    assert "rejected before DNS writes" in preflight_error["message"]
    dispatch = endpoint_tasks[-1]["block"]
    assert dispatch[0]["ansible.builtin.include_tasks"] == (
        "{{ osac_job_vars.task }}.yaml"
    )
    rescue = endpoint_tasks[-1]["rescue"]
    retryable_error = rescue[0]["ansible.builtin.set_stats"]["data"]["osac_error"]
    assert retryable_error["retryable"] is True
    assert "OSAC will retry" in retryable_error["message"]


def test_guest_ingress_uses_the_hosted_control_plane_service_network_kubeconfig() -> None:
    play = load(PLAYBOOK)[0]
    assert "osac_job_vars.hosted_control_plane_api_server_url" in str(
        play["vars"]["hosted_control_plane_api_server_url"]
    )
    tasks = load(TASKS / "configure_guest_ingress.yaml")
    by_name = named(tasks)

    ingress_inputs = by_name["Require the reserved ingress address and in-hub API endpoint"][
        "ansible.builtin.assert"
    ]["that"]
    assert "ingress_allocated_address is ansible.utils.ipv4" in ingress_inputs

    secret_lookup = by_name["Read the service-network admin kubeconfig"][
        "kubernetes.core.k8s_info"
    ]
    assert secret_lookup["kind"] == "Secret"
    assert secret_lookup["name"] == "service-network-admin-kubeconfig"
    require_secret = by_name["Require the service-network admin kubeconfig Secret"]
    assert require_secret["ansible.builtin.assert"]["that"] == [
        "_cluster_endpoint_kubeconfig_secret.resources | length == 1"
    ]
    assert "no_log" not in require_secret
    fail_msg = require_secret["ansible.builtin.assert"]["fail_msg"]
    assert "was not found" in fail_msg
    assert "hosted_control_plane_namespace" not in fail_msg
    configure = by_name["Configure guest ingress with the reserved address"]
    assert configure["ansible.builtin.include_role"]["name"] == (
        "osac.service.metallb_ingress"
    )
    assert "ingress_allocated_address" in str(configure["vars"])
    wait = by_name["Wait for the guest ingress Service to report the reserved address"]
    assert wait["until"]
    assert "ingress_allocated_address" in str(wait["until"])
    assert wait["no_log"] is True

    rewrite = by_name["Point the service-network kubeconfig at the in-hub API Service"]
    rewrite_expression = str(rewrite["ansible.builtin.set_fact"]["_cluster_endpoint_admin_kubeconfig"])
    assert "hosted_control_plane_api_server_url" in rewrite_expression
    assert "tls-server-name" in rewrite_expression
    assert rewrite["no_log"] is True


def test_metallb_tasks_do_not_log_the_admin_kubeconfig() -> None:
    for task_file in ("configure_metallb_ingress.yml", "configure_bgp.yml"):
        for task in load(METALLB_TASKS / task_file):
            module = task.get("kubernetes.core.k8s") or task.get("kubernetes.core.k8s_info")
            if module and "metallb_ingress_admin_kubeconfig" in str(module.get("kubeconfig")):
                assert task.get("no_log") is True, task["name"]


def test_dns_tasks_enforce_supported_domain_and_record_conventions() -> None:
    for task_name, record_name in (
        ("publish_public_dns_api", "api-int."),
        ("remove_public_dns_api", "api-int."),
        ("publish_public_dns_ingress", "*.apps."),
        ("remove_public_dns_ingress", "*.apps."),
    ):
        tasks = load(TASKS / f"{task_name}.yaml")
        text = str(tasks)
        dns_operation = next(
            task
            for task in tasks
            if "ansible.builtin.include_role" in task
            and "{{ dns_class }}" in str(task["ansible.builtin.include_role"])
        )
        assert record_name in text
        assert "hosted_cluster_base_domain" in text
        assert "external_access_supported_base_domains" in text
        assert "lookup('env'" not in text
        if task_name in {"publish_public_dns_api", "remove_public_dns_api"}:
            assert dns_operation["loop_control"]["label"] == "api-dns-record"
            assert "{{" not in dns_operation["loop_control"]["label"]
        if task_name.startswith("remove_"):
            domain_guard = next(
                task
                for task in tasks
                if "ansible.builtin.assert" in task
            )
            assert "_cluster_endpoint_dns_domain in _cluster_endpoint_dns_supported_domains" in str(
                domain_guard["ansible.builtin.assert"]["that"]
            )
            assert "when" not in dns_operation
        else:
            assert "when" in dns_operation
            assert "_cluster_endpoint_dns_domain in _cluster_endpoint_dns_supported_domains" in str(
                dns_operation["when"]
            )

    wait = load(TASKS / "wait_public_dns.yaml")[-1]
    assert wait["loop_control"]["label"] == "endpoint-dns-wait"
    assert wait["no_log"] is True


def test_dns_publication_waits_for_records_using_the_configured_authoritative_server() -> None:
    expectations = {
        "publish_public_dns_api": [
            "api.{{ hosted_cluster_name }}.{{ hosted_cluster_base_domain }}",
            "api-int.{{ hosted_cluster_name }}.{{ hosted_cluster_base_domain }}",
        ],
        "publish_public_dns_ingress": [
            "default-router.apps.{{ hosted_cluster_name }}.{{ _cluster_endpoint_dns_domain }}",
        ],
    }

    for task_name, expected_records in expectations.items():
        tasks = load(TASKS / f"{task_name}.yaml")
        wait = next(task for task in tasks if task["name"].startswith("Wait for "))
        assert wait["ansible.builtin.include_tasks"] == "wait_public_dns.yaml"
        assert wait["vars"]["_cluster_endpoint_wait_address"] == "{{ external_ip.address }}"
        assert all(record in str(tasks) for record in expected_records)
    lookup, wait = load(TASKS / "wait_public_dns.yaml")
    assert wait["ansible.builtin.include_role"]["name"] == "osac.service.wait_for"
    assert wait["ansible.builtin.include_role"]["tasks_from"] == "wait_for_dns"
    assert "dns_server" in wait["vars"]["wait_for_dns_server"]
    assert "_cluster_endpoint_zone_ns.stdout_lines" in wait["vars"]["wait_for_dns_server"]
    assert "external_access_dns_wait_use_authoritative" in str(lookup["when"])
    assert "_cluster_endpoint_dns_zone" in str(lookup["ansible.builtin.command"])
    assert lookup["failed_when"] is False


def test_cluster_endpoints_job_uses_cluster_fulfillment_without_generic_dispatch() -> None:
    controller = load(
        COLLECTIONS / "config_as_code/roles/aap/vars/controller.yml"
    )
    template = next(
        item
        for item in controller["controller_templates"]
        if item["name"] == "{{ aap_prefix }}-cluster-endpoints"
    )

    assert template["playbook"] == "osac-aap/playbook_osac_cluster_endpoints.yml"
    assert template["inventory"] == "{{ aap_prefix }}-cluster-fulfillment"
    assert template["instance_groups"] == ["{{ aap_prefix }}-cluster-fulfillment-ig"]
    assert template["prevent_instance_group_fallback"] is True
    assert template["ask_labels_on_launch"] is True
    assert template["timeout"] == 3600


def test_route53_dns_task_names_do_not_log_record_names() -> None:
    for action in ("create", "delete"):
        task = load(ROUTE53_DNS_TASKS / f"{action}.yaml")[0]
        assert task["name"] == f"{'Create' if action == 'create' else 'Delete'} DNS record via Route 53"
        assert "{{" not in task["name"]
        assert task["no_log"] is True


def _run_endpoint_playbook(
    tmp_path: Path, task: str, inputs: dict, env: dict, *,
    flags: tuple[str, ...] = (), include_uid: bool = True,
) -> subprocess.CompletedProcess:
    metadata = dict(inputs.get("cluster_order", {}).get("metadata", {
        "name": "order-a", "namespace": "osac-system",
    }))
    if include_uid:
        metadata["uid"] = "endpoint-test-uid"
    inputs = {"resource": {"kind": "ClusterOrder", "metadata": metadata}, **inputs}
    extra_vars = tmp_path / "extra-vars.json"
    extra_vars.write_text(json.dumps({"osac_job_vars": {"task": task, **inputs}}))
    test_collection_path = TEST_FIXTURES / "collections"
    environ = {
        **os.environ,
        "ANSIBLE_COLLECTIONS_PATH": os.pathsep.join(
            (str(test_collection_path), str(AAP_ROOT / "vendor"), str(AAP_ROOT / "collections"))
        ),
        "ANSIBLE_ROLES_PATH": str(TEST_FIXTURES / "roles"),
        "ANSIBLE_LOCALHOST_WARNING": "False",
        "ANSIBLE_INVENTORY_UNPARSED_WARNING": "False",
        "ANSIBLE_NOCOLOR": "1",
        "ANSIBLE_PYTHON_INTERPRETER": sys.executable,
        "ANSIBLE_STDOUT_CALLBACK": "ansible.posix.json",
        "ANSIBLE_SHOW_CUSTOM_STATS": "true",
    }
    environ.update(env)
    for key in ("KUBECONFIG", "K8S_AUTH_KUBECONFIG", "K8S_AUTH_HOST", "K8S_AUTH_API_KEY"):
        environ.pop(key, None)

    return subprocess.run(
        [
            str(ANSIBLE_PLAYBOOK),
            "-i",
            "localhost,",
            "-c",
            "local",
            str(PLAYBOOK),
            "-e",
            f"@{extra_vars}",
            *flags,
        ],
        cwd=AAP_ROOT,
        env=environ,
        capture_output=True,
        text=True,
        timeout=60,
        check=False,
    )


def _custom_stats(proc: subprocess.CompletedProcess) -> dict:
    output = proc.stdout.strip()
    if not output:
        return {}
    if not output.startswith("{"):
        output = output[output.index("\n{\n") + 1:]
    return json.loads(output).get("global_custom_stats") or {}


@pytest.mark.parametrize("dns_class", ["dns.route53.dns", "dns.rfc2136.dns"])
def test_actual_playbook_binds_controller_ingress_inputs_without_cluster_access(tmp_path: Path, dns_class: str) -> None:
    address = "192.0.2.81"
    fixture_token = secrets.token_urlsafe(32)
    proc = _run_endpoint_playbook(
        tmp_path,
        "configure_guest_ingress",
        {
            "cluster_order": {
                "metadata": {"name": "order-a", "namespace": "osac-system"},
                "status": {
                    "clusterReference": {
                        "namespace": "cluster-a",
                        "hostedClusterName": "hosted-order-a",
                    }
                },
            },
            "hosted_control_plane_namespace": "cluster-a-hcp",
            "hosted_control_plane_api_server_url": "https://kube-apiserver.cluster-a-hcp.svc:6443",
            "ingress_allocated_address": address,
        },
        {
            "DNS_CLASS": dns_class,
            "OSAC_TEST_HCP_NAMESPACE": "cluster-a-hcp",
            "OSAC_TEST_HCP_API_URL": "https://kube-apiserver.cluster-a-hcp.svc:6443",
            "OSAC_TEST_INGRESS_ADDRESS": address,
            "OSAC_TEST_KUBECONFIG_TOKEN": fixture_token,
        },
    )

    output = proc.stdout + proc.stderr
    if fixture_token in output:
        raise AssertionError("actual endpoint playbook output exposed the kubeconfig token")
    if proc.returncode != 0:
        safe_stdout = proc.stdout.replace(fixture_token, "[REDACTED]")
        safe_stderr = proc.stderr.replace(fixture_token, "[REDACTED]")
        raise AssertionError(
            f"actual endpoint playbook failed:\n{safe_stdout}\n{safe_stderr}"
        )


def test_actual_playbook_reports_missing_service_network_kubeconfig(tmp_path: Path) -> None:
    proc = _run_endpoint_playbook(
        tmp_path,
        "configure_guest_ingress",
        {
            "cluster_order": {
                "metadata": {"name": "order-a", "namespace": "osac-system"},
                "status": {
                    "clusterReference": {
                        "namespace": "cluster-a",
                        "hostedClusterName": "hosted-order-a",
                    }
                },
            },
            "hosted_control_plane_namespace": "cluster-a-hcp",
            "hosted_control_plane_api_server_url": "https://kube-apiserver.cluster-a-hcp.svc:6443",
            "ingress_allocated_address": "192.0.2.81",
        },
        {
            "OSAC_TEST_HCP_NAMESPACE": "cluster-a-hcp",
            "OSAC_TEST_INGRESS_ADDRESS": "192.0.2.81",
            "OSAC_TEST_KUBECONFIG_MISSING": "1",
        },
    )

    output = proc.stdout + proc.stderr
    assert proc.returncode != 0, "playbook accepted a missing kubeconfig Secret"
    assert "Secret service-network-admin-kubeconfig was not found" in output
    assert "cluster-a-hcp" not in output
    assert _custom_stats(proc)["osac_error"]["retryable"] is True


def test_actual_playbook_binds_controller_api_dns_input_before_provider_access(tmp_path: Path) -> None:
    capture = tmp_path / "dns-input.json"
    address = "192.0.2.82"
    proc = _run_endpoint_playbook(
        tmp_path,
        "publish_public_dns_api",
        {
            "cluster_order": {
                "metadata": {"name": "order-a", "namespace": "osac-system"},
                "status": {
                    "clusterReference": {
                        "namespace": "cluster-a",
                        "hostedClusterName": "replacement-hosted-order-a",
                    }
                },
            },
            "hosted_cluster_name": "published-hosted-order-a",
            "external_ip": {"address": address},
            "hosted_cluster_base_domain": "example.test",
            "dns_endpoint": None,
        },
        {
            "EXTERNAL_ACCESS_BASE_DOMAIN": "legacy.example.test",
            "EXTERNAL_ACCESS_SUPPORTED_BASE_DOMAINS": "example.test,legacy.example.test",
            "DNS_CLASS": "test_dns",
            "OSAC_TEST_DNS_CAPTURE": str(capture),
        },
    )

    assert proc.returncode != 0, "test DNS role should stop before provider access"
    assert capture.exists(), f"DNS role was not reached:\n{proc.stdout}\n{proc.stderr}"
    assert json.loads(capture.read_text()) == {
        "record": "api.published-hosted-order-a.example.test",
        "value": address,
    }
    assert _custom_stats(proc)["osac_error"]["retryable"] is True


def test_actual_playbook_rejects_unsupported_dns_publication_and_cleanup(
    tmp_path: Path,
) -> None:
    cluster_order = {
        "metadata": {"name": "order-a", "namespace": "osac-system"},
        "status": {"clusterReference": {"namespace": "cluster-a"}},
    }
    for task in (
        "publish_public_dns_api",
        "publish_public_dns_ingress",
        "remove_public_dns_api",
        "remove_public_dns_ingress",
    ):
        task_dir = tmp_path / task
        task_dir.mkdir()
        capture = task_dir / "dns-input.json"
        proc = _run_endpoint_playbook(
            task_dir,
            task,
            {"cluster_order": cluster_order, "hosted_cluster_base_domain": "example.test"},
            {
                "EXTERNAL_ACCESS_BASE_DOMAIN": "example.test",
                "EXTERNAL_ACCESS_SUPPORTED_BASE_DOMAINS": "other.test",
                "DNS_CLASS": "test_dns",
                "OSAC_TEST_DNS_CAPTURE": str(capture),
            },
        )

        if task.startswith("publish_"):
            assert proc.returncode != 0, f"{task} accepted an unsupported base domain"
            assert "EXTERNAL_ACCESS_SUPPORTED_BASE_DOMAINS" in proc.stdout + proc.stderr
            assert not capture.exists(), f"{task} reached the DNS provider role"
            error = _custom_stats(proc)["osac_error"]
            assert error["retryable"] is False
            assert "rejected before DNS writes" in error["message"]
        else:
            assert proc.returncode != 0, f"{task} accepted an unsupported base domain"
            assert "EXTERNAL_ACCESS_SUPPORTED_BASE_DOMAINS" in proc.stdout + proc.stderr
            assert not capture.exists(), f"{task} reached the DNS provider role"
            assert _custom_stats(proc)["osac_error"]["retryable"] is True


def test_deleting_cluster_order_blocks_dns_publication(tmp_path: Path) -> None:
    proc = _run_endpoint_playbook(
        tmp_path,
        "publish_public_dns_api",
        {"cluster_order": {"metadata": {"name": "order-a", "namespace": "osac-system"}}},
        {"OSAC_TEST_ORDER_DELETING": "1"},
    )
    assert proc.returncode != 0
    assert "is absent, has been replaced, or is being deleted" in proc.stdout
    assert "Run the endpoint task" not in proc.stdout
    assert "osac_error" not in _custom_stats(proc)


def test_endpoint_payload_without_snapshot_uid_stops_before_lookup(tmp_path: Path) -> None:
    proc = _run_endpoint_playbook(
        tmp_path,
        "publish_public_dns_api",
        {"cluster_order": {"metadata": {"name": "order-a", "namespace": "osac-system"}}},
        {},
        include_uid=False,
    )
    assert proc.returncode != 0
    assert "Resource namespace, name, and UID are required" in proc.stdout
    assert "Read the current resource before provisioning" not in proc.stdout


def test_endpoint_guard_reports_a_retryable_hub_read_failure(tmp_path: Path) -> None:
    proc = _run_endpoint_playbook(
        tmp_path,
        "publish_public_dns_api",
        {"cluster_order": {"metadata": {"name": "order-a", "namespace": "osac-system"}}},
        {"OSAC_TEST_ORDER_READ_ERROR": "1"},
    )
    assert proc.returncode != 0
    assert "Run the endpoint task" not in proc.stdout
    assert "fake hub transport failure" not in proc.stdout + proc.stderr
    assert _custom_stats(proc)["osac_error"] == {
        "message": "Could not read the original resource from the hub API.",
        "retryable": True,
    }


BIND_HOST = "contract-cluster"
BIND_BASE = "hosted.example.test"
BIND_ATTEMPT = "e53f37a8-1ed9-41d5-8487-72dd8ef260db"
BIND_ADDRESS = "192.0.2.175"


def _bind_request(
    tmp_path, server, task, operation, *,
    kind="api", generation=1, predecessor=None, flags=(), inputs=None, env=None,
):
    identity = {
        "kind": kind,
        "operation": operation,
        "generation": generation,
        "attempt_id": BIND_ATTEMPT,
    }
    if predecessor is not None:
        identity["predecessor_generation"] = predecessor
    proc = _run_endpoint_playbook(
        tmp_path, task,
        {
            "hosted_cluster_name": BIND_HOST,
            "hosted_cluster_base_domain": BIND_BASE,
            "dns_endpoint": identity,
            "external_ip": {"address": BIND_ADDRESS} if operation == "publish" else {},
            **(inputs or {}),
        },
        {
            "DNS_CLASS": "dns.rfc2136.dns",
            "DNS_ZONE": "",
            "DNS_RFC2136_SERVER": "127.0.0.1",
            "DNS_RFC2136_PORT": str(server.ports["tcp"]),
            "DNS_RFC2136_PROTOCOL": "tcp",
            "DNS_RFC2136_KEY_NAME": server.state.key.name.to_text(),
            "DNS_RFC2136_KEY_ALGORITHM": "hmac-sha256",
            "DNS_RFC2136_KEY_SECRET": server.secret,
            "EXTERNAL_ACCESS_BASE_DOMAIN": "legacy.example.test",
            "EXTERNAL_ACCESS_SUPPORTED_BASE_DOMAINS": BIND_BASE,
            **(env or {}),
        },
        flags=flags,
    )
    for hidden in (server.secret, BIND_HOST, BIND_BASE, BIND_ADDRESS):
        assert hidden not in proc.stdout + proc.stderr, "ClusterOrder DNS job exposed backend data"
    return proc, identity


@pytest.mark.parametrize("zone", ["", "example.test"])
def test_bind_job_uses_persisted_domain_or_explicit_parent_zone(tmp_path, zone):
    with FakeRFC2136Server(f"{zone or BIND_BASE}.", "contract-key.") as server:
        proc, identity = _bind_request(
            tmp_path, server, "initialize_public_dns_api", "initialize", env={"DNS_ZONE": zone},
        )
        assert proc.returncode == 0, proc.stdout + proc.stderr
        assert _custom_stats(proc) == {"osac_result": {"dns_endpoint": {**identity, "status": "active"}}}
        assert len(server.state.applied_updates) == 1


def test_bind_job_distinguishes_domain_rejection_from_other_failures(tmp_path):
    with FakeRFC2136Server(f"{BIND_BASE}.", "contract-key.") as server:
        env = {"EXTERNAL_ACCESS_SUPPORTED_BASE_DOMAINS": "legacy.example.test"}
        proc, identity = _bind_request(tmp_path, server, "initialize_public_dns_api", "initialize", env=env)
        assert proc.returncode != 0
        stats = _custom_stats(proc)
        assert stats["osac_dns_rejection"] == {**identity, "status": "pre_write_rejected"}
        assert stats["osac_error"]["retryable"] is False
        assert "osac_result" not in stats

        for task, operation, options in (
            ("initialize_public_dns_api", "initialize", {"inputs": {"hosted_cluster_base_domain": None}}),
            ("initialize_public_dns_api", "initialize", {"inputs": {"dns_endpoint": None}}),
            ("initialize_public_dns_api", "initialize", {"flags": ("--check",)}),
            ("publish_public_dns_api", "publish", {}),
            ("remove_public_dns_api", "revoke_and_remove", {}),
        ):
            proc, _ = _bind_request(tmp_path, server, task, operation, env=env, **options)
            assert proc.returncode != 0
            assert not {"osac_dns_rejection", "osac_result"} & _custom_stats(proc).keys()
        assert not server.state.requests


def test_bind_initialization_with_lost_acknowledgment_does_not_emit_pre_write_proof(tmp_path):
    with FakeRFC2136Server(f"{BIND_BASE}.", "contract-key.") as server:
        server.state.drop_ack = True
        proc, _ = _bind_request(tmp_path, server, "initialize_public_dns_api", "initialize")
        marker = dns.name.from_text(f"_osac-publish-api.{BIND_HOST}.{BIND_BASE}.")
        assert server.state.records[(marker, dns.rdatatype.TXT)][1] == {'"active:1"'}
        assert proc.returncode != 0
        stats = _custom_stats(proc)
        assert stats["osac_error"]["retryable"] is True
        assert not {"osac_dns_rejection", "osac_result"} & stats.keys()


@pytest.mark.parametrize("task,operation,kind,generation", [
    ("initialize_public_dns_api", "publish", "api", 1),
    ("initialize_public_dns_api", "initialize", "ingress", 1),
    ("initialize_public_dns_api", "initialize", "api", True),
    ("initialize_public_dns_api", "initialize", "api", "1"),
    ("activate_replacement_public_dns_api", "activate_replacement", "api", 2),
])
def test_bind_job_rejects_inconsistent_launch_inputs(tmp_path, task, operation, kind, generation):
    with FakeRFC2136Server(f"{BIND_BASE}.", "contract-key.") as server:
        proc, _ = _bind_request(tmp_path, server, task, operation, kind=kind, generation=generation)
        assert proc.returncode != 0
        stats = _custom_stats(proc)
        assert not {"osac_dns_rejection", "osac_result"} & stats.keys()
        assert stats["osac_error"]["retryable"] is False
        assert not server.state.requests


@pytest.mark.parametrize("address", [
    None, "192.0.2.300", "not-an-address", "2001:db8::1", "192.0.2.175/24", "1234", 1234,
])
def test_bind_job_rejects_a_publish_address_before_dns(tmp_path, address):
    with FakeRFC2136Server(f"{BIND_BASE}.", "contract-key.") as server:
        proc, _ = _bind_request(
            tmp_path, server, "publish_public_dns_api", "publish",
            inputs={"external_ip": {} if address is None else {"address": address}},
        )
        assert proc.returncode != 0
        stats = _custom_stats(proc)
        assert stats["osac_error"]["retryable"] is False
        assert not {"osac_result", "osac_dns_rejection"} & stats.keys()
        assert not server.state.requests


def test_bind_job_exposes_verified_cleanup_only_after_acknowledgment(tmp_path):
    with FakeRFC2136Server(f"{BIND_BASE}.", "contract-key.") as server:
        server.state.drop_ack = True
        args = (tmp_path, server, "remove_public_dns_ingress", "revoke_and_remove")
        proc, identity = _bind_request(*args, kind="ingress")
        assert proc.returncode != 0
        assert len(server.state.applied_updates) == 1
        assert _custom_stats(proc)["osac_error"]["retryable"] is True
        assert "osac_result" not in _custom_stats(proc)
        proc, _ = _bind_request(*args, kind="ingress")
        assert proc.returncode == 0, proc.stdout + proc.stderr
        assert _custom_stats(proc) == {"osac_result": {"dns_endpoint": {**identity, "status": "cleanup_verified"}}}


def test_bind_job_does_not_expose_cleanup_when_readback_is_refused(tmp_path):
    with FakeRFC2136Server(f"{BIND_BASE}.", "contract-key.") as server:
        def refuse_readback(_request, response):
            if server.state.applied_updates:
                response.set_rcode(dns.rcode.REFUSED)

        server.state.query_override = refuse_readback
        proc, _ = _bind_request(tmp_path, server, "remove_public_dns_api", "revoke_and_remove")
        assert proc.returncode != 0
        assert len(server.state.applied_updates) == 1
        assert "REFUSED" in proc.stdout
        assert _custom_stats(proc)["osac_error"]["retryable"] is True
        assert "osac_result" not in _custom_stats(proc)


def test_bind_job_activates_only_against_supplied_predecessor(tmp_path):
    with FakeRFC2136Server(f"{BIND_BASE}.", "contract-key.") as server:
        server.state.seed(f"_osac-publish-api.{BIND_HOST}.{BIND_BASE}.", "TXT", '"revoked:1"')
        proc, identity = _bind_request(
            tmp_path, server, "activate_replacement_public_dns_api", "activate_replacement",
            generation=2, predecessor=1,
        )
        identity.pop("predecessor_generation")
        assert proc.returncode == 0, proc.stdout + proc.stderr
        assert _custom_stats(proc)["osac_result"]["dns_endpoint"] == {**identity, "status": "active"}


@pytest.mark.parametrize(("kind", "names"), [
    ("api", ["api", "api-int"]),
    ("ingress", ["default-router.apps"]),
])
@pytest.mark.parametrize("ready", [True, False])
def test_bind_publication_preserves_unsigned_readiness_and_redacts_output(tmp_path, kind, names, ready):
    # Double the resolver CLI while retaining the signed traffic to the primary.
    dig = tmp_path / "dig"
    capture = tmp_path / "dig-args"
    dig.write_text(
        '#!/bin/sh\n'
        'printf "%s\\n" "$*" >> "$OSAC_TEST_DIG_CAPTURE"\n'
        'printf "%s 60 IN A %s\\n" "$4" "$OSAC_TEST_DIG_ADDRESS"\n'
    )
    dig.chmod(0o755)
    inventory = tmp_path / "inventory.ini"
    inventory.write_text("[all]\nlocalhost wait_for_dns_retries=1 wait_for_dns_delay=0\n")
    env = {
        "PATH": f"{tmp_path}{os.pathsep}{os.environ['PATH']}",
        "DNS_SERVER": "192.0.2.53",
        "EXTERNAL_ACCESS_DNS_WAIT_USE_AUTHORITATIVE": "true",
        "OSAC_TEST_DIG_CAPTURE": str(capture),
        "OSAC_TEST_DIG_ADDRESS": BIND_ADDRESS if ready else "192.0.2.199",
    }
    with FakeRFC2136Server(f"{BIND_BASE}.", "contract-key.") as server:
        server.state.seed(f"_osac-publish-{kind}.{BIND_HOST}.{BIND_BASE}.", "TXT", '"active:1"')
        proc, identity = _bind_request(
            tmp_path, server, f"publish_public_dns_{kind}", "publish",
            kind=kind, env=env, flags=("-vv", "-i", str(inventory)),
        )
        assert (proc.returncode == 0) is ready, proc.stdout + proc.stderr
        stats = _custom_stats(proc)
        if ready:
            assert stats["osac_result"]["dns_endpoint"] == {**identity, "status": "published"}
        else:
            assert stats["osac_error"]["retryable"] is True
            assert not {"osac_result", "osac_dns_rejection"} & stats.keys()
            names = names[:1] * 2
        assert len(server.state.applied_updates) == 1
    assert capture.read_text().splitlines() == [
        f"@192.0.2.53 +noall +answer {name}.{BIND_HOST}.{BIND_BASE}" for name in names
    ]


@pytest.mark.parametrize("backend", ["dns.rfc2136.dns", "dns.noop.dns"])
def test_publication_discovers_authoritative_resolver_for_parent_zone(tmp_path, monkeypatch, backend):
    monkeypatch.delenv("DNS_SERVER", raising=False)
    dig = tmp_path / "dig"
    capture = tmp_path / "dig-args"
    dig.write_text(
        '#!/bin/sh\n'
        'printf "%s\\n" "$*" >> "$OSAC_TEST_DIG_CAPTURE"\n'
        'if [ "$1" = "+short" ]; then\n'
        '    printf "ns.example.test.\\n"\n'
        'else\n'
        '    printf "%s 60 IN A %s\\n" "$4" "$OSAC_TEST_DIG_ADDRESS"\n'
        'fi\n'
    )
    dig.chmod(0o755)
    env = {
        "PATH": f"{tmp_path}{os.pathsep}{os.environ['PATH']}",
        "DNS_CLASS": backend,
        "DNS_ZONE": "example.test",
        "EXTERNAL_ACCESS_DNS_WAIT_USE_AUTHORITATIVE": "true",
        "EXTERNAL_ACCESS_SUPPORTED_BASE_DOMAINS": BIND_BASE,
        "OSAC_TEST_DIG_CAPTURE": str(capture),
        "OSAC_TEST_DIG_ADDRESS": BIND_ADDRESS,
    }
    task = "publish_public_dns_api"
    if backend == "dns.rfc2136.dns":
        with FakeRFC2136Server("example.test.", "contract-key.") as server:
            server.state.seed(f"_osac-publish-api.{BIND_HOST}.{BIND_BASE}.", "TXT", '"active:1"')
            proc, identity = _bind_request(tmp_path, server, task, "publish", env=env)
            assert proc.returncode == 0, proc.stdout + proc.stderr
            assert _custom_stats(proc)["osac_result"]["dns_endpoint"] == {**identity, "status": "published"}
    else:
        proc = _run_endpoint_playbook(
            tmp_path, task,
            {
                "hosted_cluster_name": BIND_HOST,
                "hosted_cluster_base_domain": BIND_BASE,
                "external_ip": {"address": BIND_ADDRESS},
            },
            env,
        )
        assert proc.returncode == 0, proc.stdout + proc.stderr
        assert not _custom_stats(proc)

    assert capture.read_text().splitlines() == [
        "+short NS example.test",
        f"@ns.example.test. +noall +answer api.{BIND_HOST}.{BIND_BASE}",
        f"@ns.example.test. +noall +answer api-int.{BIND_HOST}.{BIND_BASE}",
    ]


def test_marker_aware_payload_cannot_fall_back_to_legacy_publish(tmp_path):
    with FakeRFC2136Server(f"{BIND_BASE}.", "contract-key.") as server:
        proc, _ = _bind_request(
            tmp_path, server, "publish_public_dns_api", "publish",
            env={"DNS_CLASS": "dns.noop.dns"},
        )
        assert proc.returncode != 0
        assert "backend selection is not supported" in proc.stdout
        stats = _custom_stats(proc)
        assert stats["osac_error"]["retryable"] is False
        assert "osac_result" not in stats
        assert not server.state.requests


def test_marker_aware_payload_cannot_dispatch_guest_ingress(tmp_path):
    with FakeRFC2136Server(f"{BIND_BASE}.", "contract-key.") as server:
        proc, _ = _bind_request(tmp_path, server, "configure_guest_ingress", "publish")
        assert proc.returncode != 0
        assert "backend selection is not supported" in proc.stdout
        assert "Read the service-network admin kubeconfig" not in proc.stdout
        stats = _custom_stats(proc)
        assert stats["osac_error"]["retryable"] is False
        assert "osac_result" not in stats
        assert not server.state.requests


def test_bind_publish_address_assertion_is_boolean_typed(tmp_path):
    # ansible-core 2.20 rejects non-Boolean assert conditions.
    tasks = load(TASKS / "bind_dns.yaml")
    launch_check = next(
        task["block"] for task in tasks if task.get("name") == "Run the ClusterOrder BIND operation"
    )
    check = next(
        task for task in launch_check
        if task.get("name") == "Check the persisted BIND endpoint launch data"
    )
    condition = next(
        that for that in check["ansible.builtin.assert"]["that"] if "external_ip.address" in that
    )
    playbook = tmp_path / "types.yml"
    playbook.write_text(
        "- hosts: localhost\n"
        "  gather_facts: false\n"
        "  vars:\n"
        "    _bind_task: {operation: publish}\n"
        "    osac_job_vars: {external_ip: {address: '192.0.2.175'}}\n"
        "  tasks:\n"
        "    - name: Report the address condition type\n"
        "      ansible.builtin.debug:\n"
        "        msg: \"{{ (" + condition + ") | type_debug }}\"\n"
    )
    result = subprocess.run(
        [
            str(ANSIBLE_PLAYBOOK), "-i", "localhost,", "-c", "local", str(playbook),
        ],
        cwd=AAP_ROOT,
        env={
            **os.environ,
            "ANSIBLE_COLLECTIONS_PATH": os.pathsep.join(
                (str(AAP_ROOT / "vendor"), str(AAP_ROOT / "collections"))
            ),
            "ANSIBLE_NOCOLOR": "1",
        },
        capture_output=True,
        text=True,
        timeout=60,
        check=False,
    )
    assert result.returncode == 0, result.stdout + result.stderr
    assert '"msg": "bool"' in result.stdout
