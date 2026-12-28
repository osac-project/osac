# NICo candidate tests

Use the E2E runner with a dedicated NICo pool, both OSAC test tenants, and a published bare-metal template. Run serially. The installation check registers temporary catalog objects. The workflow also provisions and power cycles two disposable Machines.

Set `OSAC_INVENTORY_BACKEND=nico`. Pass these settings to the runner.

| Setting | Value |
| --- | --- |
| `OSAC_NICO_BMF_DEPLOYMENT` | BMF deployment in the configured OSAC hub namespace |
| `OSAC_NICO_SITE_ID`, `OSAC_NICO_TYPE_ID` | Site and reserved NICo Instance Type UUIDs |
| `OSAC_NICO_POOL_SELECTOR` | JSON object with the expected Machine labels |
| `OSAC_NICO_API_URL`, `OSAC_NICO_ORG`, `OSAC_NICO_CLIENT_ID`, `OSAC_NICO_TOKEN_URL` | Expected non-secret worker settings |
| `OSAC_NICO_AAP_URL`, `OSAC_NICO_AAP_TOKEN_FILE` | HTTPS Controller API root ending in `/api/controller/v2` and a mounted read-only token file |
| `AAP_PREFIX` | Controller object prefix, defaults to `osac` |
| `OSAC_NICO_IMAGE_URL`, `OSAC_NICO_IMAGE_SHA256`, `OSAC_NICO_ARCH` | HTTP(S) image, its digest and architecture (`amd64` by default) |
| `OSAC_NICO_IGNITION_VERSION` | Leave unset for plain cloud-config. For a qualified Ignition image use `3.4.0` or `3.5.0` |
| `OSAC_NICO_OBSERVER_TOKEN_FILE` | Mounted NICo read-only observer token for the tenant and provider Tray API |
| `OSAC_BMH_SSH_HOSTS` | JSON mapping from eligible NICo Machine IDs to routable guest addresses |
| `OSAC_BMI_SSH_USER`, `OSAC_NICO_GUEST_OS_ID` | Default cloud user or `core` for Ignition, and the expected guest `ID` from `/etc/os-release` |

Supply trusted CAs through the runner’s trust store or `REQUESTS_CA_BUNDLE`. Use refreshed token files for long runs. Each observation reads the current token. The suite uses temporary guest keys and does not need a NICo client secret. Run each supported image separately.

```sh
uv run pytest -n 0 tests/e2e/bmaas/nico/test_installation.py
OSAC_NICO_DISPOSABLE=true uv run pytest -n 0 tests/e2e/bmaas/nico/test_tenant_workflow.py
```

The second command requires two healthy hosts, a working Tray API, and the prepared Flat VPC. Run it only where both hosts may be reinstalled. Record the candidate build, site versions, image, power readings, guest result, and resource cleanup with the [qualification report](qualification.md).
