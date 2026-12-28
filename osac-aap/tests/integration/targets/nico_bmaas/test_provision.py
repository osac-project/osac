"""Exercise the bare-metal create playbook against the test Kubernetes API."""

import base64
import os
import sys
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

import pytest
import yaml
from kubernetes import client, config


FIXTURES = Path(__file__).resolve().parents[2] / "fixtures/nico"
sys.path.insert(0, str(FIXTURES))

from fake_nico import (  # noqa: E402
    API_PATH, BMI_API_VERSION, BMI_NAME, CLAIM_LABEL, MACHINE,
    bare_metal_instance, claimed_machine, definition, expected_payload, run_cleanup, run_provisioning, serve_nico,
)

GROUP, VERSION = BMI_API_VERSION.split("/")
INSTANCE_PATH = f"{API_PATH}/instance"


@pytest.fixture
def cluster():
    kubeconfig = os.environ.get("OSAC_NICO_TEST_KUBECONFIG")
    if not kubeconfig:
        pytest.skip("Set OSAC_NICO_TEST_KUBECONFIG to the prepared Kind test kubeconfig")
    with config.new_client_from_config(config_file=kubeconfig) as api_client:
        core = client.CoreV1Api(api_client)
        namespace = core.create_namespace(
            client.V1Namespace(metadata=client.V1ObjectMeta(generate_name="nico-bmaas-")),
        ).metadata.name
        try:
            yield core, client.CustomObjectsApi(api_client), namespace, {
                "KUBECONFIG": kubeconfig,
                "K8S_AUTH_KUBECONFIG": kubeconfig,
            }
        finally:
            core.delete_namespace(namespace)


def create_bmi(objects, namespace, params=None):
    resource = bare_metal_instance(params)
    resource["metadata"] = {
        "name": BMI_NAME, "namespace": namespace, "annotations": resource["metadata"]["annotations"],
    }
    resource["spec"]["selector"] = {"hostSelector": {"pool": "nico-test"}}
    return objects.create_namespaced_custom_object(GROUP, VERSION, namespace, "baremetalinstances", resource)


def instance_requests(nico):
    return [body for method, path, _, body in nico.writes if (method, path) == ("POST", INSTANCE_PATH)]


def test_creates_and_resumes_an_instance_with_user_data(tmp_path, cluster):
    core, objects, namespace, environment = cluster
    user_data = "#cloud-config\nssh_authorized_keys:\n  - caller-key\n"
    bmi = create_bmi(objects, namespace, {
        "userDataSecret": "first-boot", "sshPublicKey": "ssh-ed25519 new-key",
        "imageFirstBoot": {"format": "cloud-config"},
    })
    uid = bmi["metadata"]["uid"]
    owner = client.V1OwnerReference(
        api_version=BMI_API_VERSION, kind="BareMetalInstance", name=BMI_NAME, uid=uid, controller=True,
    )
    core.create_namespaced_secret(
        namespace,
        client.V1Secret(
            metadata=client.V1ObjectMeta(name="first-boot", owner_references=[owner], annotations=bmi["metadata"]["annotations"]),
            data={"userdata": base64.b64encode(user_data.encode()).decode()},
        ),
    )
    with serve_nico(tmp_path / "provider") as nico:
        nico.machines = [claimed_machine(uid=uid)]
        nico.instance_statuses = ["Provisioning", "Ready"]

        result = run_provisioning(tmp_path / "create", nico, resource=bmi, environment=environment)
        retry = run_provisioning(tmp_path / "resume", nico, resource=bmi, environment=environment)

        assert result.returncode == retry.returncode == 0, result.stdout + retry.stdout
        [request] = instance_requests(nico)
        assert yaml.safe_load(request["userData"])["ssh_authorized_keys"] == ["caller-key", "ssh-ed25519 new-key"]
        original = core.read_namespaced_secret("first-boot", namespace)
        assert base64.b64decode(original.data["userdata"]).decode() == user_data
        assert request["machineId"] == MACHINE
        assert request["labels"] == {CLAIM_LABEL: uid}
        assert request["machineLabelSelector"] == {CLAIM_LABEL: uid}


def test_concurrent_jobs_resume_the_same_instance(tmp_path, cluster):
    _, objects, namespace, environment = cluster
    bmi = create_bmi(objects, namespace)
    uid = bmi["metadata"]["uid"]
    with serve_nico(tmp_path / "provider") as nico:
        nico.machines = [claimed_machine(uid=uid)]
        nico.definitions = [definition(expected_payload(uid))]
        with ThreadPoolExecutor(max_workers=2) as pool:
            jobs = [
                pool.submit(run_provisioning, tmp_path / name, nico, resource=bmi, environment=environment)
                for name in ("first-job", "second-job")
            ]
            for job in jobs:
                result = job.result()
                assert result.returncode == 0, result.stdout

        assert len(instance_requests(nico)) == 1
        [allocation] = nico.instances.values()
        assert nico.machines[0]["instanceId"] == allocation["id"]
        assert allocation["labels"] == {CLAIM_LABEL: uid}


@pytest.mark.parametrize("interruption", ["before_create", "lost_response"])
def test_retry_uses_the_original_claim_after_an_interruption(tmp_path, cluster, interruption):
    _, objects, namespace, environment = cluster
    bmi = create_bmi(objects, namespace)
    uid = bmi["metadata"]["uid"]
    with serve_nico(tmp_path / "provider") as nico:
        nico.machines = [claimed_machine(uid=uid)]
        if interruption == "before_create":
            nico.fail_machine_read_after_os_preparation = True
        else:
            nico.instance_create_outcome = "lost"
            nico.withhold_instance_association = True

        failed = run_provisioning(tmp_path / "interrupted", nico, resource=bmi, environment=environment, readiness_timeout=3)
        assert failed.returncode != 0, failed.stdout
        [prepared_os] = nico.definitions
        assert nico.machines[0]["labels"] == {CLAIM_LABEL: uid}
        assert len(instance_requests(nico)) == (1 if interruption == "lost_response" else 0)

        nico.instance_create_outcome = None
        nico.withhold_instance_association = False
        if interruption == "lost_response":
            pending = run_provisioning(
                tmp_path / "pending", nico, resource=bmi, environment=environment, readiness_timeout=3,
            )
            assert pending.returncode != 0
            assert len(instance_requests(nico)) == 1
            [allocation] = nico.instances.values()
            nico.add_instance(allocation)

        retry = run_provisioning(tmp_path / "retry", nico, resource=bmi, environment=environment)
        assert retry.returncode == 0, retry.stdout
        [request] = instance_requests(nico)
        assert request["machineId"] == MACHINE
        assert request["operatingSystemId"] == prepared_os["id"]
        assert nico.definitions == [prepared_os]
        assert len(nico.instances) == 1
        persisted_bmi = objects.get_namespaced_custom_object(GROUP, VERSION, namespace, "baremetalinstances", BMI_NAME)
        assert persisted_bmi["metadata"]["uid"] == uid
        assert persisted_bmi["spec"]["externalHostID"] == MACHINE


@pytest.mark.parametrize("change", ["claim", "delete"])
def test_live_bmi_change_during_image_preparation_prevents_create(tmp_path, cluster, change):
    _, objects, namespace, environment = cluster
    bmi = create_bmi(objects, namespace)
    uid = bmi["metadata"]["uid"]
    with serve_nico(tmp_path / "provider") as nico:
        nico.machines = [claimed_machine(uid=uid)]

        def change_bmi():
            if change == "claim":
                objects.patch_namespaced_custom_object(
                    GROUP, VERSION, namespace, "baremetalinstances", BMI_NAME,
                    {"spec": {"externalHostID": "replacement-machine"}},
                )
            else:
                objects.delete_namespaced_custom_object(GROUP, VERSION, namespace, "baremetalinstances", BMI_NAME)

        nico.before_os_create = change_bmi
        result = run_provisioning(tmp_path / "changed-bmi", nico, resource=bmi, environment=environment)

        assert result.returncode != 0, result.stdout
        assert "still holds the Machine claim" in result.stdout
        assert len(nico.definitions) == 1
        assert instance_requests(nico) == []


def test_cleanup_retains_the_claim_for_bmf_after_sanitization(tmp_path, cluster):
    _, objects, namespace, environment = cluster
    bmi = create_bmi(objects, namespace)
    uid = bmi["metadata"]["uid"]
    args = GROUP, VERSION, namespace, "baremetalinstances", BMI_NAME
    objects.patch_namespaced_custom_object(*args, {"metadata": {"finalizers": ["osac.openshift.io/test-cleanup"]}})
    try:
        with serve_nico(tmp_path / "provider") as nico:
            nico.machines = [claimed_machine(uid=uid)]
            result = run_provisioning(tmp_path / "create", nico, resource=bmi, environment=environment)
            assert result.returncode == 0, result.stdout
            objects.delete_namespaced_custom_object(*args)
            deleting = objects.get_namespaced_custom_object(*args)
            nico.sanitize_states = ["Cleaning", "Ready"]
            for name in ("delete", "repeat"):
                result = run_cleanup(tmp_path / name, nico, resource=deleting, environment=environment)
                assert result.returncode == 0, result.stdout
                assert not nico.instances and not nico.definitions
                assert nico.machines[0]["labels"] == {CLAIM_LABEL: uid}
                assert objects.get_namespaced_custom_object(*args)["spec"]["externalHostID"] == MACHINE
    finally:
        objects.patch_namespaced_custom_object(*args, {"metadata": {"finalizers": []}})
