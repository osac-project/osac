# VMaaS SSH-key registry test coverage

Run the regression cases from the repository root with a compatible deployed
VMaaS environment:

```bash
uv run pytest -n 0 tests/e2e/vmaas/regression/ssh_key_registry/
```

The standard VMaaS sanity selection does not run this regression directory.
The suite uses the E2E tenant and user fixtures, the OSAC CLI, `ssh-keygen`,
the public and private Fulfillment APIs, and hub Kubernetes access. Some
project and catalog cases require the VM fixtures to belong to `tenant1` and
skip otherwise. The guest and log-inspection cases also need
`OSAC_VM_KUBECONFIG` with TLS verification; guest authentication needs `ssh`
and `virtctl`. Direct guest access additionally needs a ready ExternalIPPool
when provider networking is enabled, or an existing MetalLB pool when it is
disabled. Missing guest prerequisites or a missing suitable pool can skip the
guest check; inspect the pytest results for skips before claiming coverage.

These tests create and delete Secrets, ComputeInstances, projects, and other
resources in the configured deployment. The shared E2E session fixtures also
prepare tenants and users. Check the target and fixture ownership before a run;
an uncertain creation or failed route cleanup can require manual inspection.

TC-10 records whether deleting an in-use SSH key is accepted or rejected by
default. Set `OSAC_E2E_SSH_KEY_EXPECT_IN_USE_GUARD=true` to require rejection
when testing a deployment that promises an in-use deletion guard.

The Ansible `TC-01-SSH` label corresponds to TC-01 below. Its TC-07 wrapper
dispatches TC-07a, TC-07b and TC-07c, which have separate pytest coverage.
TC-11's Ignition row remains unimplemented; no Ignition-specific guest is
exercised by this suite.

| Case | Coverage | Test location |
| --- | --- | --- |
| TC-01 | SSH-key Secret lifecycle and duplicate names | Regression: [test_secret_registry.py](test_secret_registry.py), `test_ssh_key_secret_lifecycle` |
| TC-02 | Default-project SSH-key reference and VM projection | Sanity: [test_compute_instance_registered_ssh_key.py](../../sanity/test_compute_instance_registered_ssh_key.py), `test_compute_instance_resolves_registered_ssh_key` |
| TC-03, TC-04 | Named-project VM selects a default-project or named-project SSH key | Regression: [test_authorization.py](test_authorization.py), `test_named_project_vm_selects_registered_key` |
| TC-05 | Same-name project keys and cross-project VM selection | Regression: [test_authorization.py](test_authorization.py), `test_same_key_name_in_different_projects` |
| TC-06 | Catalog default, override, locked and absent SSH-key policies through gRPC and CLI | Regression: [test_ssh_key_vm_lifecycle.py](test_ssh_key_vm_lifecycle.py), `test_catalog_ssh_key_policy_observation` |
| TC-07a | VM creation is denied after destination-project access is revoked while key-project access remains | Regression: [test_authorization.py](test_authorization.py), `test_destination_project_access_is_required_for_vm_creation` (skipped for OSAC-8682) |
| TC-08 | VM creation with an inaccessible project-owned key is denied while destination-project access remains; restored key-project access returns the same key | Regression: [test_authorization.py](test_authorization.py), `test_inaccessible_project_key_is_denied_with_destination_access` |
| TC-07b | Cross-tenant key isolation and non-disclosing errors | Regression: [test_authorization.py](test_authorization.py), `test_cross_tenant_keys_are_not_disclosed` |
| TC-07c | Shared-tenant Secret and shared VM key reference rejection | Regression: [test_secret_registry.py](test_secret_registry.py), `test_shared_tenant_rejects_ssh_key`; [test_ssh_key_vm_lifecycle.py](test_ssh_key_vm_lifecycle.py), `test_shared_ssh_key_reference_is_rejected` |
| TC-09a | Invalid SSH-key Secret payloads | Regression: [test_secret_registry.py](test_secret_registry.py), `test_invalid_ssh_key_secret_is_rejected` |
| TC-09b | Missing, deleted and wrong-type VM SSH-key references; bounded hub CR absence checks | Regression: [test_ssh_key_vm_lifecycle.py](test_ssh_key_vm_lifecycle.py), `test_unusable_ssh_key_references_are_rejected` |
| TC-10 | SSH-key selectors, immutable references and in-use deletion | Regression: [test_ssh_key_vm_lifecycle.py](test_ssh_key_vm_lifecycle.py), `test_ssh_key_reference_cannot_be_changed` |
| TC-11 | Registered-key projection and guest access, keyless Linux and Windows rejection | Sanity: [test_compute_instance_registered_ssh_key.py](../../sanity/test_compute_instance_registered_ssh_key.py); regression: [test_guest_access.py](test_guest_access.py), `test_registered_key_authenticates_to_guest`; [test_ssh_key_vm_lifecycle.py](test_ssh_key_vm_lifecycle.py), `test_linux_vm_without_registered_key`, `test_windows_image_rejects_ssh_key` |
| TC-12 | SSH-key injection, tunnel and direct-network login, unrelated-key denial | Regression: [test_guest_access.py](test_guest_access.py), `test_registered_key_authenticates_to_guest` |
| TC-13 | SSH-key update observations and old/new VM injection (policy pending) | Regression: [test_ssh_key_vm_lifecycle.py](test_ssh_key_vm_lifecycle.py), `test_key_update_observation` |
| NFR-SSH-01 | SSH-key injection and material in CLI, available service and the test VM's AAP provision-job output | Regression: [test_secret_registry.py](test_secret_registry.py), `test_cli_output_hides_private_key_and_invalid_payload`; [test_ssh_key_vm_lifecycle.py](test_ssh_key_vm_lifecycle.py), `test_deployed_logs_hide_ssh_key_material` |
| NFR-SSH-02 | Non-disclosing errors for inaccessible and missing keys | Regression: [test_authorization.py](test_authorization.py), `test_inaccessible_project_key_is_denied_with_destination_access`, `test_cross_tenant_keys_are_not_disclosed` |
