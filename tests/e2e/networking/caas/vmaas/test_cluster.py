import pytest


@pytest.mark.skip(reason="OSAC-9035: VM worker provisioning is pending")
def test_cluster_create_with_vm_workers() -> None:
    pass
