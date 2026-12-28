# Windows user-data Secret E2E coverage

Run the regression cases from the repository root with a compatible deployed
VMaaS environment:

```bash
uv run pytest -n 0 tests/e2e/vmaas/regression/windows_user_data_secret/test_windows_user_data_secret.py
```

The standard VMaaS sanity selection does not run this regression file; a run
must select the regression tier or the `regression` marker explicitly. The
cases authenticate as Keycloak tenant users and administrators through the
shared `jwt_*` fixtures, driving grpcurl against the public and private
Fulfillment APIs; the CLI round-trip case uses the shared `jwt_cli_user`
fixture and the release-matched `osac` CLI built from the cluster's git
ref. All cases run against the PostgreSQL and Vault of the deployed stack.
The input-rejection cases prove the installed public API validation
contract. The isolation cases additionally use the shared VM fixtures,
whose networking setup waits for operator reconciliation of its own
resources; the rejected VM specs select a WINDOWS-family DiskImage. The
operator, AAP and providers are not exercised beyond that reconciliation:
the cases prove the installed API/CLI contract, not Windows guest boot or
GUI behavior.

These tests create and delete Secrets in the configured deployment. Check the
target before a run; an uncertain creation or failed cleanup can require
manual inspection.

| Case | Coverage | Test location |
| --- | --- | --- |
| TC-FR1-03 | Installed CLI round trip: `jwt_cli_user` creates a Windows user-data Secret from a BOM-prefixed `Unattend.xml` fixture; create prints exactly the fixed created line with no payload echo (plain or base64), get returns a lone JSON object typed `SECRET_TYPE_WINDOWS_USER_DATA` whose `userdata` is byte-identical to the fixture, delete prints the fixed deleted line and removes the Secret | Regression: [test_windows_user_data_secret.py](test_windows_user_data_secret.py), `test_cli_windows_user_data_secret_round_trip` |
| TC-FR2-05 | Deployed public `Secrets/Create` as the tenant1 user (`jwt_grpc_tenant1`, grpcurl) rejects a zero-length `userdata` value that survived the gateway encoding with the fixed `requires a non-empty data["userdata"]` message and leaves no Secret (name-filtered List) | Regression: [test_windows_user_data_secret.py](test_windows_user_data_secret.py), `test_empty_userdata_value_is_rejected` |
| TC-FR2-06 | A well-formed `<unattend>` document of exactly 65,536 bytes passes the installed gateway and database, is accepted, returned byte-exact by `Secrets/Get`, and deleted afterwards | Regression: [test_windows_user_data_secret.py](test_windows_user_data_secret.py), `test_windows_user_data_secret_size_boundary[accepted-65536-bytes]` |
| TC-FR2-06 | A malformed 65,537-byte value is refused with `exceeds the maximum of 65536 bytes`, not a malformed-XML message, and leaves no Secret | Regression: [test_windows_user_data_secret.py](test_windows_user_data_secret.py), `test_windows_user_data_secret_size_boundary[rejected-65537-bytes]` |
| TC-FR2-07 | UTF-16LE bytes with a `FF FE` BOM pass the gateway unchanged and are refused by the server with the fixed unsupported-encoding message that echoes no submitted bytes; no Secret persists | Regression: [test_windows_user_data_secret.py](test_windows_user_data_secret.py), `test_windows_user_data_secret_non_utf8_is_rejected[utf-16le-with-bom]` |
| TC-FR2-07 | Raw invalid UTF-8 bytes (`FF 80` followed by an XML tag) are refused the same content-free way; no Secret persists | Regression: [test_windows_user_data_secret.py](test_windows_user_data_secret.py), `test_windows_user_data_secret_non_utf8_is_rejected[raw-invalid-utf-8]` |
| TC-NFR1-03 | A `<!ENTITY ... SYSTEM "file:///etc/hostname">` directive is refused with `prohibited XML directive`; the message contains neither the unique sentinel nor the entity URI, and no Secret persists | Regression: [test_windows_user_data_secret.py](test_windows_user_data_secret.py), `test_file_entity_directive_rejection_is_content_free` |
| TC-NFR2-03 | Deployed VM create rejects cross-project, shared and other-tenant Windows Secret references with an unknown-ID baseline: all four rows return `InvalidArgument` with the per-row message text (`there is no secret with identifier or name '<id>'` for the project and shared rows, `reference validation failed: object.spec.user_data_source.secret` for the tenant2 and unknown-ID rows), disclose no foreign name, project or content, persist no ComputeInstance, and leave each owner's Secret unchanged; each VM spec selects a WINDOWS-family DiskImage (`windows_disk_image`), and a project-2 fixture, its manager membership and the three foreign Secrets are built and cleaned up by the module fixture | Regression: [test_windows_user_data_secret.py](test_windows_user_data_secret.py), `test_vm_create_rejects_foreign_windows_user_data_secret_references` (parameterized: project, shared, tenant, unknown) |
| TC-FR7-02 | Deployed update cannot change data or type: `data` and `type` update masks on a `SECRET_TYPE_WINDOWS_USER_DATA` Secret return `InvalidArgument` containing `immutable` with no content disclosed, `Secrets/Get` keeps returning the original type and bytes, a `metadata.labels` update succeeds with type and bytes unchanged, and delete followed by Get returns `NotFound` | Regression: [test_windows_user_data_secret.py](test_windows_user_data_secret.py), `test_windows_user_data_secret_updates_are_restricted` |
