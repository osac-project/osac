"""Tests for mock FlashBlade server realm token authorization and DELETE by name.

Verifies that:
1. File systems created in a realm can only be accessed with the correct realm token
2. DELETE by name works for file systems and enforces realm authorization
"""

import json
import pytest
import requests
from pathlib import Path


@pytest.fixture
def mock_fb_url(mock_flashblade_server):
    """Get the mock FlashBlade server URL."""
    return mock_flashblade_server


def test_realm_token_authorization(mock_fb_url):
    """Test that file-systems in a realm require the correct token for access."""
    # Reset server state
    requests.get(f"{mock_fb_url}/_reset")

    # Create two realms
    realm1 = "tenant-alpha-realm"
    realm2 = "tenant-beta-realm"

    resp = requests.post(
        f"{mock_fb_url}/api/2.26/realms?names={realm1}",
        json={"name": realm1}
    )
    assert resp.status_code == 200, f"Failed to create realm1: {resp.text}"

    resp = requests.post(
        f"{mock_fb_url}/api/2.26/realms?names={realm2}",
        json={"name": realm2}
    )
    assert resp.status_code == 200, f"Failed to create realm2: {resp.text}"

    # Create admins for each realm (following AAP naming convention)
    admin1_name = f"{realm1}-osac-admin"
    admin2_name = f"{realm2}-osac-admin"

    resp = requests.post(
        f"{mock_fb_url}/api/2.26/admins?names={admin1_name}",
        json={
            "name": admin1_name,
            "admin_type": "service-account",
            "management_access_policies": [{"name": f"{realm1}-mgmt-access"}],
        }
    )
    assert resp.status_code == 200, f"Failed to create admin1: {resp.text}"

    resp = requests.post(
        f"{mock_fb_url}/api/2.26/admins?names={admin2_name}",
        json={
            "name": admin2_name,
            "admin_type": "service-account",
            "management_access_policies": [{"name": f"{realm2}-mgmt-access"}],
        }
    )
    assert resp.status_code == 200, f"Failed to create admin2: {resp.text}"

    # Issue API tokens for each realm
    resp = requests.post(
        f"{mock_fb_url}/api/2.26/admins/api-tokens?admin_names={admin1_name}"
    )
    assert resp.status_code == 200, f"Failed to issue token1: {resp.text}"
    token1 = resp.json()["items"][0]["api_token"]["token"]

    resp = requests.post(
        f"{mock_fb_url}/api/2.26/admins/api-tokens?admin_names={admin2_name}"
    )
    assert resp.status_code == 200, f"Failed to issue token2: {resp.text}"
    token2 = resp.json()["items"][0]["api_token"]["token"]

    # Tokens should be different
    assert token1 != token2, "Realm tokens should be unique"

    # Create file-system in realm1
    fs1_name = "fs-tenant-alpha-vol1"
    resp = requests.post(
        f"{mock_fb_url}/api/2.26/file-systems?names={fs1_name}",
        json={
            "name": fs1_name,
            "provisioned": 10737418240,  # 10 GiB
            "realm": {"name": realm1}
        }
    )
    assert resp.status_code == 200, f"Failed to create fs1: {resp.text}"

    # Create file-system in realm2
    fs2_name = "fs-tenant-beta-vol1"
    resp = requests.post(
        f"{mock_fb_url}/api/2.26/file-systems?names={fs2_name}",
        json={
            "name": fs2_name,
            "provisioned": 10737418240,
            "realm": {"name": realm2}
        }
    )
    assert resp.status_code == 200, f"Failed to create fs2: {resp.text}"

    # Test 1: Access fs1 with correct token (token1) - should succeed
    resp = requests.get(
        f"{mock_fb_url}/api/2.26/file-systems?names={fs1_name}",
        headers={"x-auth-token": token1}
    )
    assert resp.status_code == 200, f"Should allow access with correct token: {resp.text}"
    assert resp.json()["items"][0]["name"] == fs1_name

    # Test 2: Access fs1 with wrong token (token2) - should fail
    resp = requests.get(
        f"{mock_fb_url}/api/2.26/file-systems?names={fs1_name}",
        headers={"x-auth-token": token2}
    )
    assert resp.status_code == 403, f"Should deny access with wrong token: {resp.text}"
    assert "Access denied" in resp.json()["errors"][0]["message"]

    # Test 3: Access fs2 with correct token (token2) - should succeed
    resp = requests.get(
        f"{mock_fb_url}/api/2.26/file-systems?names={fs2_name}",
        headers={"x-auth-token": token2}
    )
    assert resp.status_code == 200, f"Should allow access with correct token: {resp.text}"
    assert resp.json()["items"][0]["name"] == fs2_name

    # Test 4: Access fs2 with wrong token (token1) - should fail
    resp = requests.get(
        f"{mock_fb_url}/api/2.26/file-systems?names={fs2_name}",
        headers={"x-auth-token": token1}
    )
    assert resp.status_code == 403, f"Should deny access with wrong token: {resp.text}"
    assert "Access denied" in resp.json()["errors"][0]["message"]

    # Test 5: List all file-systems without filter - should allow (discovery)
    resp = requests.get(f"{mock_fb_url}/api/2.26/file-systems")
    assert resp.status_code == 200, f"Should allow unfiltered list: {resp.text}"
    names = [item["name"] for item in resp.json()["items"]]
    assert fs1_name in names
    assert fs2_name in names

    # Test 6: PATCH fs1 with correct token - should succeed
    resp = requests.patch(
        f"{mock_fb_url}/api/2.26/file-systems?names={fs1_name}",
        headers={"x-auth-token": token1},
        json={"provisioned": 21474836480}  # 20 GiB
    )
    assert resp.status_code == 200, f"Should allow update with correct token: {resp.text}"

    # Test 7: PATCH fs1 with wrong token - should fail
    resp = requests.patch(
        f"{mock_fb_url}/api/2.26/file-systems?names={fs1_name}",
        headers={"x-auth-token": token2},
        json={"provisioned": 32212254720}  # 30 GiB
    )
    assert resp.status_code == 403, f"Should deny update with wrong token: {resp.text}"

    # The denied PATCH must not have changed the filesystem size.
    resp = requests.get(
        f"{mock_fb_url}/api/2.26/file-systems?names={fs1_name}",
        headers={"x-auth-token": token1}
    )
    assert resp.status_code == 200, f"Should read fs1 with correct token: {resp.text}"
    assert resp.json()["items"][0]["provisioned"] == 21474836480


def test_delete_filesystem_by_name(mock_fb_url):
    """Test DELETE file-system by name with realm authorization."""
    # Reset server state
    requests.get(f"{mock_fb_url}/_reset")

    # Create realm and admin
    realm_name = "test-realm"
    admin_name = f"{realm_name}-osac-admin"

    requests.post(
        f"{mock_fb_url}/api/2.26/realms?names={realm_name}",
        json={"name": realm_name}
    )
    requests.post(
        f"{mock_fb_url}/api/2.26/admins?names={admin_name}",
        json={
            "name": admin_name,
            "admin_type": "service-account",
            "management_access_policies": [{"name": f"{realm_name}-mgmt-access"}],
        }
    )

    # Issue token
    resp = requests.post(
        f"{mock_fb_url}/api/2.26/admins/api-tokens?admin_names={admin_name}"
    )
    token = resp.json()["items"][0]["api_token"]["token"]

    # Create file-system
    fs_name = "test-fs-to-delete"
    resp = requests.post(
        f"{mock_fb_url}/api/2.26/file-systems?names={fs_name}",
        json={
            "name": fs_name,
            "provisioned": 10737418240,
            "realm": {"name": realm_name}
        }
    )
    assert resp.status_code == 200, f"Failed to create file-system: {resp.text}"

    # Verify it exists
    resp = requests.get(
        f"{mock_fb_url}/api/2.26/file-systems?names={fs_name}",
        headers={"x-auth-token": token}
    )
    assert resp.status_code == 200, "File-system should exist"

    # Test 1: DELETE with wrong token - should fail
    resp = requests.delete(
        f"{mock_fb_url}/api/2.26/file-systems?names={fs_name}",
        headers={"x-auth-token": "wrong-token"}
    )
    assert resp.status_code == 403, f"Should deny delete with wrong token: {resp.text}"

    # Test 2: DELETE with correct token - should succeed
    resp = requests.delete(
        f"{mock_fb_url}/api/2.26/file-systems?names={fs_name}",
        headers={"x-auth-token": token}
    )
    assert resp.status_code == 200, f"Should allow delete with correct token: {resp.text}"

    # Test 3: Verify file-system is gone
    resp = requests.get(f"{mock_fb_url}/api/2.26/file-systems?names={fs_name}")
    assert resp.status_code == 400, "File-system should not exist after delete"

    # Test 4: DELETE non-existent file-system - should fail
    resp = requests.delete(
        f"{mock_fb_url}/api/2.26/file-systems?names={fs_name}",
        headers={"x-auth-token": token}
    )
    assert resp.status_code == 404, "Should return 404 for non-existent resource"


def test_delete_other_resources_by_name(mock_fb_url):
    """Test DELETE by name for non-filesystem resources (no auth required)."""
    # Reset server state
    requests.get(f"{mock_fb_url}/_reset")

    # Create a realm
    realm_name = "realm-to-delete"
    resp = requests.post(
        f"{mock_fb_url}/api/2.26/realms?names={realm_name}",
        json={"name": realm_name}
    )
    assert resp.status_code == 200

    # Verify it exists
    resp = requests.get(f"{mock_fb_url}/api/2.26/realms?names={realm_name}")
    assert resp.status_code == 200

    # DELETE by name
    resp = requests.delete(f"{mock_fb_url}/api/2.26/realms?names={realm_name}")
    assert resp.status_code == 200, f"Should allow delete realms by name: {resp.text}"

    # Verify it's gone
    resp = requests.get(f"{mock_fb_url}/api/2.26/realms?names={realm_name}")
    assert resp.status_code == 400, "Realm should not exist after delete"

    # Create and delete an NFS export policy
    policy_name = "policy-to-delete"
    resp = requests.post(
        f"{mock_fb_url}/api/2.26/nfs-export-policies?names={policy_name}",
        json={"name": policy_name}
    )
    assert resp.status_code == 200

    resp = requests.delete(f"{mock_fb_url}/api/2.26/nfs-export-policies?names={policy_name}")
    assert resp.status_code == 200

    resp = requests.get(f"{mock_fb_url}/api/2.26/nfs-export-policies?names={policy_name}")
    assert resp.status_code == 400


def test_realm_token_resolution_uses_policy_scope(mock_fb_url):
    """Custom admin and policy names still resolve the Realm from policy scope."""
    requests.get(f"{mock_fb_url}/_reset")

    realm_a = "custom-realm-a"
    realm_b = "custom-realm-b"
    for realm in (realm_a, realm_b):
        resp = requests.post(
            f"{mock_fb_url}/api/2.26/realms?names={realm}",
            json={"name": realm}
        )
        assert resp.status_code == 200, f"Failed to create {realm}: {resp.text}"

    tokens = {}
    for realm, admin_name, policy_name in (
        (realm_a, "tenant-a-operator", "realm-a-custom-policy"),
        (realm_b, "tenant-b-operator", "realm-b-custom-policy"),
    ):
        resp = requests.post(
            f"{mock_fb_url}/api/2.26/management-access-policies?names={policy_name}",
            json={
                "name": policy_name,
                "aggregation_strategy": "least-common-permission",
                "rules": [{
                    "role": {"name": "admin"},
                    "scope": {"name": realm, "resource_type": "realms"},
                }],
            }
        )
        assert resp.status_code == 200, f"Failed to create policy: {resp.text}"

        resp = requests.post(
            f"{mock_fb_url}/api/2.26/admins?names={admin_name}",
            json={
                "name": admin_name,
                "admin_type": "service-account",
                "management_access_policies": [{"name": policy_name}],
            }
        )
        assert resp.status_code == 200, f"Failed to create admin: {resp.text}"

        resp = requests.post(
            f"{mock_fb_url}/api/2.26/admins/api-tokens?admin_names={admin_name}"
        )
        assert resp.status_code == 200, f"Failed to issue token: {resp.text}"
        tokens[realm] = resp.json()["items"][0]["api_token"]["token"]

    assert tokens[realm_a] != tokens[realm_b]
    assert realm_a in tokens[realm_a]
    assert realm_b in tokens[realm_b]

    # Bind one filesystem to each Realm so a token can be checked against it.
    for realm, fs_name in ((realm_a, "fs-in-a"), (realm_b, "fs-in-b")):
        resp = requests.post(
            f"{mock_fb_url}/api/2.26/file-systems?names={fs_name}",
            json={"name": fs_name, "realm": {"name": realm}}
        )
        assert resp.status_code == 200, f"Failed to create {fs_name}: {resp.text}"

    allowed = requests.get(
        f"{mock_fb_url}/api/2.26/file-systems?names=fs-in-a",
        headers={"x-auth-token": tokens[realm_a]},
    )
    assert allowed.status_code == 200, allowed.text

    denied = requests.get(
        f"{mock_fb_url}/api/2.26/file-systems?names=fs-in-a",
        headers={"x-auth-token": tokens[realm_b]},
    )
    assert denied.status_code == 403, denied.text
