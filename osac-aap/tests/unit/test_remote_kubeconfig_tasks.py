"""Infrastructure tasks reach the remote cluster.

In remote mode the hub (where OSAC's resources live and the job runs) and the
cluster that hosts the infrastructure differ. Every Kubernetes call in these
task files passes the remote kubeconfig, except the calls on hub objects.
"""

from pathlib import Path

import pytest
import yaml

OSAC = Path(__file__).parents[2] / "collections/ansible_collections/osac"
REMOTE = "{{ remote_cluster_kubeconfig | default(omit) }}"
MODULES = ("kubernetes.core.k8s", "kubernetes.core.k8s_info", "kubernetes.core.k8s_json_patch")

# Task file -> the tasks in it that act on hub objects.
TASK_FILES = {
    "service/roles/cluster_working_namespace/tasks/main.yml": set(),
    "service/roles/external_access/tasks/caas_api_dns_create.yaml": set(),
    "service/roles/hosted_cluster/tasks/create_hosted_cluster.yaml": set(),
    "service/roles/hosted_cluster/tasks/delete_hosted_cluster.yaml": {
        "Wait for baremetalworker to finish deleting workers",
    },
    "service/roles/hosted_cluster/tasks/register_managed_cluster.yaml": set(),
    "service/roles/manage_agents/tasks/attach_and_approve_all_new_agents.yml": set(),
    "service/roles/manage_agents/tasks/detach_and_unlabel_all_removed_agents.yml": set(),
    "service/roles/manage_agents/tasks/select_and_label_new_agents.yml": set(),
    "service/roles/manage_agents/tasks/unbind_agents_for_reclaim.yml": set(),
    "service/roles/manage_agents/tasks/wait_for_agents_to_be_removed.yml": set(),
    "service/roles/retrieve_kubeconfig/tasks/main.yaml": set(),
    "steps/roles/cluster_infra/tasks/create.yaml": {
        "Step - Create BareMetalPool",
        "Wait for BareMetalInstances to be allocated",
    },
    "templates/roles/bm_host_provisioning/tasks/create_metal3.yaml": {"Fetch userDataSecret"},
    "templates/roles/bm_host_provisioning/tasks/delete_metal3.yaml": set(),
}


def k8s_calls(tasks):
    for task in tasks or []:
        for section in ("block", "rescue", "always"):
            yield from k8s_calls(task.get(section))
        for module in MODULES:
            if module in task:
                yield task["name"], task[module]


@pytest.mark.parametrize("path", sorted(TASK_FILES))
def test_infrastructure_calls_pass_the_remote_kubeconfig(path):
    hub_tasks = TASK_FILES[path]
    calls = list(k8s_calls(yaml.safe_load((OSAC / path).read_text())))

    assert calls
    for name, args in calls:
        if name in hub_tasks:
            assert "kubeconfig" not in args, name
        else:
            assert args.get("kubeconfig") == REMOTE, name
