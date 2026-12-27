"""Run an Ansible test and clean up ComputeInstances created by that run."""

import os
from pathlib import Path
import subprocess
import sys
import uuid

from kubernetes import client, config
from kubernetes.client.exceptions import ApiException


RUN_LABEL = "osac.openshift.io/test-fixture-run"
FIXTURE_FINALIZER = "osac.openshift.io/computeinstance-aap"
RESOURCE = ("osac.openshift.io", "v1alpha1", "osac-system", "computeinstances")


def cleanup_fixtures(api, run_id):
    objects = api.list_namespaced_custom_object(*RESOURCE, label_selector=f"{RUN_LABEL}={run_id}")
    for obj in objects["items"]:
        original = obj["metadata"]
        name = original["name"]
        uid = original["uid"]
        try:
            api.delete_namespaced_custom_object(*RESOURCE, name, body={"preconditions": {"uid": uid}})
            # The deletion request can remove the object immediately. If it
            # remains, release only the test workflow's own finalizer.
            current = api.get_namespaced_custom_object(*RESOURCE, name)["metadata"]
            if current["uid"] != uid or current.get("labels", {}).get(RUN_LABEL) != run_id:
                continue
            finalizers = current.get("finalizers", [])
            if FIXTURE_FINALIZER in finalizers:
                api.patch_namespaced_custom_object(*RESOURCE, name, {
                    "metadata": {
                        "resourceVersion": current["resourceVersion"],
                        "finalizers": [value for value in finalizers if value != FIXTURE_FINALIZER],
                    },
                })
        except ApiException as err:
            if err.status != 404:
                raise


def main():
    kubeconfig = os.environ.get("K8S_AUTH_KUBECONFIG") or os.environ.get("KUBECONFIG")
    config.load_kube_config(config_file=kubeconfig)
    api = client.CustomObjectsApi()
    run_id = uuid.uuid4().hex
    try:
        return subprocess.run(
            [str(Path(sys.executable).with_name("ansible-playbook")), *sys.argv[1:]],
            env={**os.environ, "OSAC_COMPUTE_FIXTURE_RUN": run_id},
        ).returncode
    finally:
        cleanup_fixtures(api, run_id)


if __name__ == "__main__":
    raise SystemExit(main())
