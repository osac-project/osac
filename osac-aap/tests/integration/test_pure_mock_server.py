#!/usr/bin/env python3
"""Standalone test for mock FlashBlade server realm token authorization and DELETE by name.

Starts a mock FlashBlade server on an OS-assigned localhost port and tests:
1. Realm token authorization for file-systems
2. DELETE by name support for file-systems and other resources

Usage:
    python3 test_pure_mock_server.py
"""

import json
import re
import requests
import select
import subprocess
import sys
import time
from pathlib import Path


def start_mock_server():
    """Start the mock FlashBlade server in the background."""
    script_dir = Path(__file__).parent
    server_script = script_dir / "mock_flashblade_server.py"

    proc = subprocess.Popen(
        [sys.executable, str(server_script), "--port", "0"],
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        text=True,
    )

    # Read the port the child actually bound instead of assuming a shared one.
    port = None
    deadline = time.monotonic() + 10
    while time.monotonic() < deadline and proc.poll() is None:
        ready, _, _ = select.select([proc.stdout], [], [], 0.2)
        if not ready:
            continue
        line = proc.stdout.readline()
        match = re.search(r"MOCK_PORT=(\d+)", line)
        if match:
            port = int(match.group(1))
            break

    if port is None:
        proc.kill()
        try:
            stdout, _ = proc.communicate(timeout=5)
        except subprocess.TimeoutExpired:
            stdout = ""
        raise RuntimeError(
            "Failed to start mock FlashBlade server. Output:\n"
            f"{stdout or 'No output'}"
        )

    base_url = f"http://127.0.0.1:{port}"
    for _ in range(50):
        if proc.poll() is not None:
            break
        try:
            # Use the read-only version probe so startup does not reset state
            # owned by a concurrently running test.
            resp = requests.get(f"{base_url}/api_version", timeout=1)
            if resp.status_code == 200:
                print("✓ Mock FlashBlade server started")
                return proc, base_url
        except (requests.exceptions.ConnectionError,
                requests.exceptions.Timeout):
            time.sleep(0.2)

    # Reap the child before raising so a failed start leaves no zombie.
    proc.kill()
    try:
        stdout, _ = proc.communicate(timeout=5)
    except subprocess.TimeoutExpired:
        # communicate() returns str under text=True, so the fallback must be
        # str too: decoding it here raised AttributeError and lost the report.
        stdout = ""
    error_msg = (
        "Failed to start mock FlashBlade server. Output:\n"
        f"{stdout or 'No output'}"
    )
    raise RuntimeError(error_msg)


def test_realm_token_authorization(base_url):
    """Test that file-systems in a realm require the correct token for access."""
    print("\n=== Testing Realm Token Authorization ===")

    # Reset server state
    requests.get(f"{base_url}/_reset")

    # Create two realms
    realm1 = "tenant-alpha-realm"
    realm2 = "tenant-beta-realm"

    resp = requests.post(
        f"{base_url}/api/2.26/realms?names={realm1}",
        json={"name": realm1}
    )
    assert resp.status_code == 200, f"Failed to create realm1: {resp.text}"
    print(f"✓ Created realm '{realm1}'")

    resp = requests.post(
        f"{base_url}/api/2.26/realms?names={realm2}",
        json={"name": realm2}
    )
    assert resp.status_code == 200, f"Failed to create realm2: {resp.text}"
    print(f"✓ Created realm '{realm2}'")

    # Create admins for each realm (following AAP naming convention)
    admin1_name = f"{realm1}-osac-admin"
    admin2_name = f"{realm2}-osac-admin"

    resp = requests.post(
        f"{base_url}/api/2.26/admins?names={admin1_name}",
        json={
            "name": admin1_name,
            "admin_type": "service-account",
            "management_access_policies": [{"name": f"{realm1}-mgmt-access"}],
        }
    )
    assert resp.status_code == 200, f"Failed to create admin1: {resp.text}"

    resp = requests.post(
        f"{base_url}/api/2.26/admins?names={admin2_name}",
        json={
            "name": admin2_name,
            "admin_type": "service-account",
            "management_access_policies": [{"name": f"{realm2}-mgmt-access"}],
        }
    )
    assert resp.status_code == 200, f"Failed to create admin2: {resp.text}"
    print(f"✓ Created realm admins")

    # Issue API tokens for each realm
    resp = requests.post(
        f"{base_url}/api/2.26/admins/api-tokens?admin_names={admin1_name}"
    )
    assert resp.status_code == 200, f"Failed to issue token1: {resp.text}"
    token1 = resp.json()["items"][0]["api_token"]["token"]
    print("✓ Issued token for realm1")

    resp = requests.post(
        f"{base_url}/api/2.26/admins/api-tokens?admin_names={admin2_name}"
    )
    assert resp.status_code == 200, f"Failed to issue token2: {resp.text}"
    token2 = resp.json()["items"][0]["api_token"]["token"]
    print("✓ Issued token for realm2")

    # Tokens should be different
    assert token1 != token2, "Realm tokens should be unique"
    print(f"✓ Tokens are unique")

    # Create file-system in realm1
    fs1_name = "fs-tenant-alpha-vol1"
    resp = requests.post(
        f"{base_url}/api/2.26/file-systems?names={fs1_name}",
        json={
            "name": fs1_name,
            "provisioned": 10737418240,  # 10 GiB
            "realm": {"name": realm1}
        }
    )
    assert resp.status_code == 200, f"Failed to create fs1: {resp.text}"
    print(f"✓ Created file-system '{fs1_name}' in realm1")

    # Create file-system in realm2
    fs2_name = "fs-tenant-beta-vol1"
    resp = requests.post(
        f"{base_url}/api/2.26/file-systems?names={fs2_name}",
        json={
            "name": fs2_name,
            "provisioned": 10737418240,
            "realm": {"name": realm2}
        }
    )
    assert resp.status_code == 200, f"Failed to create fs2: {resp.text}"
    print(f"✓ Created file-system '{fs2_name}' in realm2")

    # Test: Access fs1 with correct token (token1) - should succeed
    resp = requests.get(
        f"{base_url}/api/2.26/file-systems?names={fs1_name}",
        headers={"x-auth-token": token1}
    )
    assert resp.status_code == 200, f"Should allow access with correct token: {resp.text}"
    assert resp.json()["items"][0]["name"] == fs1_name
    print(f"✓ Allowed access to fs1 with correct token")

    # Test: Access fs1 with wrong token (token2) - should fail
    resp = requests.get(
        f"{base_url}/api/2.26/file-systems?names={fs1_name}",
        headers={"x-auth-token": token2}
    )
    assert resp.status_code == 403, f"Should deny access with wrong token: {resp.text}"
    assert "Access denied" in resp.json()["errors"][0]["message"]
    print(f"✓ Denied access to fs1 with wrong token (403)")

    # Test: Access fs2 with correct token (token2) - should succeed
    resp = requests.get(
        f"{base_url}/api/2.26/file-systems?names={fs2_name}",
        headers={"x-auth-token": token2}
    )
    assert resp.status_code == 200, f"Should allow access with correct token: {resp.text}"
    assert resp.json()["items"][0]["name"] == fs2_name
    print(f"✓ Allowed access to fs2 with correct token")

    # Test: Access fs2 with wrong token (token1) - should fail
    resp = requests.get(
        f"{base_url}/api/2.26/file-systems?names={fs2_name}",
        headers={"x-auth-token": token1}
    )
    assert resp.status_code == 403, f"Should deny access with wrong token: {resp.text}"
    assert "Access denied" in resp.json()["errors"][0]["message"]
    print(f"✓ Denied access to fs2 with wrong token (403)")

    # Test: List all file-systems without filter - should allow (discovery)
    resp = requests.get(f"{base_url}/api/2.26/file-systems")
    assert resp.status_code == 200, f"Should allow unfiltered list: {resp.text}"
    names = [item["name"] for item in resp.json()["items"]]
    assert fs1_name in names
    assert fs2_name in names
    print(f"✓ Allowed unfiltered list (discovery)")

    # Test: PATCH fs1 with correct token - should succeed
    resp = requests.patch(
        f"{base_url}/api/2.26/file-systems?names={fs1_name}",
        headers={"x-auth-token": token1},
        json={"provisioned": 21474836480}  # 20 GiB
    )
    assert resp.status_code == 200, f"Should allow update with correct token: {resp.text}"
    print(f"✓ Allowed update to fs1 with correct token")

    # Test: PATCH fs1 with wrong token - should fail
    resp = requests.patch(
        f"{base_url}/api/2.26/file-systems?names={fs1_name}",
        headers={"x-auth-token": token2},
        json={"provisioned": 32212254720}  # 30 GiB
    )
    assert resp.status_code == 403, f"Should deny update with wrong token: {resp.text}"
    print(f"✓ Denied update to fs1 with wrong token (403)")

    # The denied PATCH must not have changed the filesystem size.
    resp = requests.get(
        f"{base_url}/api/2.26/file-systems?names={fs1_name}",
        headers={"x-auth-token": token1}
    )
    assert resp.status_code == 200, f"Should read fs1 with correct token: {resp.text}"
    assert resp.json()["items"][0]["provisioned"] == 21474836480
    print("✓ Denied PATCH left fs1 at 20 GiB")

    print("\n✓ All realm token authorization tests passed")


def test_delete_filesystem_by_name(base_url):
    """Test DELETE file-system by name with realm authorization."""
    print("\n=== Testing DELETE File-system By Name ===")

    # Reset server state
    requests.get(f"{base_url}/_reset")

    # Create realm and admin
    realm_name = "test-realm"
    admin_name = f"{realm_name}-osac-admin"

    requests.post(
        f"{base_url}/api/2.26/realms?names={realm_name}",
        json={"name": realm_name}
    )
    requests.post(
        f"{base_url}/api/2.26/admins?names={admin_name}",
        json={
            "name": admin_name,
            "admin_type": "service-account",
            "management_access_policies": [{"name": f"{realm_name}-mgmt-access"}],
        }
    )
    print(f"✓ Created realm '{realm_name}' and admin")

    # Issue token
    resp = requests.post(
        f"{base_url}/api/2.26/admins/api-tokens?admin_names={admin_name}"
    )
    token = resp.json()["items"][0]["api_token"]["token"]
    print("✓ Issued token")

    # Create file-system
    fs_name = "test-fs-to-delete"
    resp = requests.post(
        f"{base_url}/api/2.26/file-systems?names={fs_name}",
        json={
            "name": fs_name,
            "provisioned": 10737418240,
            "realm": {"name": realm_name}
        }
    )
    assert resp.status_code == 200, f"Failed to create file-system: {resp.text}"
    print(f"✓ Created file-system '{fs_name}'")

    # Verify it exists
    resp = requests.get(
        f"{base_url}/api/2.26/file-systems?names={fs_name}",
        headers={"x-auth-token": token}
    )
    assert resp.status_code == 200, "File-system should exist"

    # Test: DELETE with wrong token - should fail
    resp = requests.delete(
        f"{base_url}/api/2.26/file-systems?names={fs_name}",
        headers={"x-auth-token": "wrong-token"}
    )
    assert resp.status_code == 403, f"Should deny delete with wrong token: {resp.text}"
    print(f"✓ Denied delete with wrong token (403)")

    # Test: DELETE with correct token - should succeed
    resp = requests.delete(
        f"{base_url}/api/2.26/file-systems?names={fs_name}",
        headers={"x-auth-token": token}
    )
    assert resp.status_code == 200, f"Should allow delete with correct token: {resp.text}"
    print(f"✓ Allowed delete with correct token")

    # Test: Verify file-system is gone
    resp = requests.get(f"{base_url}/api/2.26/file-systems?names={fs_name}")
    assert resp.status_code == 400, "File-system should not exist after delete"
    print(f"✓ File-system removed successfully")

    # Test: DELETE non-existent file-system - should fail
    resp = requests.delete(
        f"{base_url}/api/2.26/file-systems?names={fs_name}",
        headers={"x-auth-token": token}
    )
    assert resp.status_code == 404, "Should return 404 for non-existent resource"
    print(f"✓ Returns 404 for non-existent resource")

    print("\n✓ All DELETE by name tests passed")


def test_delete_other_resources_by_name(base_url):
    """Test DELETE by name for non-filesystem resources (no auth required)."""
    print("\n=== Testing DELETE Other Resources By Name ===")

    # Reset server state
    requests.get(f"{base_url}/_reset")

    # Create a realm
    realm_name = "realm-to-delete"
    resp = requests.post(
        f"{base_url}/api/2.26/realms?names={realm_name}",
        json={"name": realm_name}
    )
    assert resp.status_code == 200
    print(f"✓ Created realm '{realm_name}'")

    # Verify it exists
    resp = requests.get(f"{base_url}/api/2.26/realms?names={realm_name}")
    assert resp.status_code == 200

    # DELETE by name
    resp = requests.delete(f"{base_url}/api/2.26/realms?names={realm_name}")
    assert resp.status_code == 200, f"Should allow delete realms by name: {resp.text}"
    print(f"✓ Deleted realm by name")

    # Verify it's gone
    resp = requests.get(f"{base_url}/api/2.26/realms?names={realm_name}")
    assert resp.status_code == 400, "Realm should not exist after delete"
    print(f"✓ Realm removed successfully")

    # Create and delete an NFS export policy
    policy_name = "policy-to-delete"
    resp = requests.post(
        f"{base_url}/api/2.26/nfs-export-policies?names={policy_name}",
        json={"name": policy_name}
    )
    assert resp.status_code == 200
    print(f"✓ Created NFS policy '{policy_name}'")

    resp = requests.delete(f"{base_url}/api/2.26/nfs-export-policies?names={policy_name}")
    assert resp.status_code == 200
    print(f"✓ Deleted NFS policy by name")

    resp = requests.get(f"{base_url}/api/2.26/nfs-export-policies?names={policy_name}")
    assert resp.status_code == 400
    print(f"✓ NFS policy removed successfully")

    print("\n✓ All other resource DELETE tests passed")


def main():
    """Run all tests."""
    print("Starting mock FlashBlade server tests...")

    proc = None
    try:
        proc, base_url = start_mock_server()

        test_realm_token_authorization(base_url)
        test_delete_filesystem_by_name(base_url)
        test_delete_other_resources_by_name(base_url)

        print("\n" + "=" * 50)
        print("✓ All tests passed successfully!")
        print("=" * 50)

        return 0

    except AssertionError as e:
        print(f"\n✗ Test failed: {e}")
        return 1
    except Exception as e:
        print(f"\n✗ Error: {e}")
        import traceback
        traceback.print_exc()
        return 1
    finally:
        if proc:
            proc.kill()
            proc.wait()
            print("\n✓ Mock server stopped")


if __name__ == "__main__":
    sys.exit(main())
