# VMaaS CLI guest console tests

Run these tests against a deployed VMaaS environment with a Fedora
KubeVirt template, tenant credentials, Fulfillment access, and access to
the hub and workload clusters. The AAP VM template needs access to
Fulfillment user-data Secrets. The runner needs the OSAC CLI, OpenSSL, and
Tesseract with English language data. For VNC, install Node.js 22 with npm
and the UI workspace's pinned pnpm 10.34.5. The Node.js installers are
available from the [Node.js download page](https://nodejs.org/en/download).

Install pnpm, then set up the workspace and Chromium from the repository
root:

```bash
npm install --global pnpm@10.34.5
cd osac-ui
pnpm install --frozen-lockfile
pnpm --filter @osac/playwright exec playwright install chromium
```

From the repository root:

```bash
OSAC_E2E_CLI_CONSOLE=1 uv run pytest -n 0 \
  tests/e2e/vmaas/sanity/test_cli_console.py
```

Each test creates a distinct guest and user-data Secret. It authenticates
through the OSAC CLI, disconnects, reconnects, and verifies a new command
result from the guest shell. The VNC case connects noVNC through Playwright
to the CLI's loopback proxy.
The fixture removes the VM and Secret after the test.
