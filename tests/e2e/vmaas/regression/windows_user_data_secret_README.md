# Windows user-data Secret E2E coverage

Run the regression cases from the repository root with a compatible deployed
VMaaS environment:

```bash
uv run pytest -n 0 tests/e2e/vmaas/regression/test_windows_user_data_secret.py
```

The standard VMaaS sanity selection does not run this regression file; a run
must select the regression tier or the `regression` marker explicitly. The
cases authenticate as the Keycloak tenant1 user through the shared
`jwt_grpc_tenant1` fixture, which drives grpcurl against the public
Fulfillment API, PostgreSQL and Vault of the deployed stack. The operator,
AAP and providers are not exercised: the cases prove the installed public
API validation contract, not Windows guest boot or GUI behavior.

These tests create and delete Secrets in the configured deployment. Check the
target before a run; an uncertain creation or failed cleanup can require
manual inspection.

| Case | Coverage | Test location |
| --- | --- | --- |
| TC-FR2-05 | Deployed public `Secrets/Create` as the tenant1 user (`jwt_grpc_tenant1`, grpcurl) rejects a zero-length `userdata` value that survived the gateway encoding with the fixed `requires a non-empty data["userdata"]` message and leaves no Secret (name-filtered List) | Regression: [test_windows_user_data_secret.py](test_windows_user_data_secret.py), `test_empty_userdata_value_is_rejected` |
| TC-FR2-06 | A well-formed `<unattend>` document of exactly 65,536 bytes passes the installed gateway and database, is accepted, returned byte-exact by `Secrets/Get`, and deleted afterwards | Regression: [test_windows_user_data_secret.py](test_windows_user_data_secret.py), `test_windows_user_data_secret_size_boundary[accepted-65536-bytes]` |
| TC-FR2-06 | A malformed 65,537-byte value is refused with `exceeds the maximum of 65536 bytes`, not a malformed-XML message, and leaves no Secret | Regression: [test_windows_user_data_secret.py](test_windows_user_data_secret.py), `test_windows_user_data_secret_size_boundary[rejected-65537-bytes]` |
| TC-FR2-07 | UTF-16LE bytes with a `FF FE` BOM pass the gateway unchanged and are refused by the server with the fixed unsupported-encoding message that echoes no submitted bytes; no Secret persists | Regression: [test_windows_user_data_secret.py](test_windows_user_data_secret.py), `test_windows_user_data_secret_non_utf8_is_rejected[utf-16le-with-bom]` |
| TC-FR2-07 | Raw invalid UTF-8 bytes (`FF 80` followed by an XML tag) are refused the same content-free way; no Secret persists | Regression: [test_windows_user_data_secret.py](test_windows_user_data_secret.py), `test_windows_user_data_secret_non_utf8_is_rejected[raw-invalid-utf-8]` |
| TC-NFR1-03 | A `<!ENTITY ... SYSTEM "file:///etc/hostname">` directive is refused with `prohibited XML directive`; the message contains neither the unique sentinel nor the entity URI, and no Secret persists | Regression: [test_windows_user_data_secret.py](test_windows_user_data_secret.py), `test_file_entity_directive_rejection_is_content_free` |
