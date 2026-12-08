# Test the billing UI locally with M360

**Audience:** a reviewer or developer who wants to exercise the billing console
against a live M360 billing provider.

This procedure deploys the `dev-full` Kind profile from the checkout, points
the fulfillment service at an M360 tenant, and runs the UI built from the same
checkout. It takes roughly 30–45 minutes on a warm machine and leaves the
cluster running so you can explore the console.

All commands run from the repository root unless a step says otherwise. The
cluster is disposable: do not run this on a shared cluster.

This configures the provider used by the Billing page, tenant billing status,
and tenant billing assignment. It does not enable the metering-to-M360 usage
adapter. See [Metering and billing](../admin/metering-and-billing.md) if you
also need usage events delivered to M360.

## Prerequisites

- Linux or macOS with a **rootful** Docker or Podman engine. On Linux, the
  `dev-full` profile also needs `/dev/kvm` and
  `fs.inotify.max_user_instances` set to at least 256. If your Linux host is
  below that limit, run `make -C osac-installer ensure-inotify` from the repo
  root; it can prompt for sudo.
- `git`, `make`, `kind`, `helm`, `kubectl`, `jq`, `curl`, `openssl`, and
  `python3` on `PATH`. On Apple Silicon, also install `uv` for the AAP
  execution-environment image build.
- Network access from the host and from the Kind cluster to the M360 host. A
  VPN may be required.
- A valid M360 API token for the team's current UAT tenant.
- No other Kind `dev-full` cluster using host ports 8080 and 8443.

If the `dev-full` preflight fails on your machine, use an existing `dev-full`
environment instead. Set `KUBECONFIG`, `NS`, and `KIND_CLUSTER_NAME` for that
cluster, skip step 3, and continue from [Create the billing credential
Secret](#4-create-the-billing-credential-secret).

## 1. Check out the change

```bash
gh pr checkout 2878
```

If you do not use the GitHub CLI, check out the PR branch in your usual way,
for example:

```bash
git fetch https://github.com/osac-project/osac.git \
  pull/2878/head:OSAC-6887-billing-accounts-ui
git checkout OSAC-6887-billing-accounts-ui
```

## 2. Set the M360 settings

Set the M360 base URL. Use the same M360 UAT host the team uses today; the
path must end with `/api/v1/external`.

```bash
export M360_BASE_URL='https://<m360-host>/api/v1/external'
```

Read the API token without putting it in your shell history. Get a fresh token
from the team's secret store, or copy it from an existing billing-enabled
deployment.

```bash
read -rsp 'M360 API token: ' M360_API_TOKEN; echo
export M360_API_TOKEN
```

Check that the token and network path work before deploying:

```bash
curl -sS -o /dev/null -w '%{http_code}\n' \
  -H "Authorization: Bearer ${M360_API_TOKEN}" \
  "${M360_BASE_URL}/accounts"
```

Expect `200`. A `401` means the token is expired or wrong. A timeout or DNS
error means the host cannot reach M360.

## 3. Install the cluster and infrastructure

Pick a cluster name that does not collide with another checkout:

```bash
export KIND_CLUSTER_NAME=osac-billing
export NS=osac
export KUBECONFIG="${HOME}/.kube/${KIND_CLUSTER_NAME}-kind-root.kubeconfig"
```

If you use Docker instead of Podman, select it for every command in this
guide:

```bash
export KIND_EXPERIMENTAL_PROVIDER=docker
export CONTAINER_TOOL=docker
```

Install the Kind cluster and shared infrastructure. On Linux with rootful
Podman, `make` prompts for your sudo password.

```bash
make -C osac-installer install-infra \
  PLATFORM=kind PROFILE=dev-full NS="${NS}"
```

Confirm the cluster is reachable:

```bash
kubectl get nodes
```

## 4. Create the billing credential Secret

The chart mounts a Kubernetes Secret into the fulfillment gRPC server; the
token never goes into Helm values.

```bash
kubectl create namespace "${NS}" --dry-run=client -o yaml | kubectl apply -f -
kubectl -n "${NS}" create secret generic billing-credentials \
  --from-literal=api-token="${M360_API_TOKEN}" \
  --dry-run=client -o yaml | kubectl apply -f -
```

## 5. Install OSAC with the M360 provider

Billing is off by default: `global.billing.provider` is `null` in
`osac-installer/charts/osac/values.yaml`. The Helm values below switch it on
for this install. Export them once so later upgrades use the same settings:

```bash
export EXTRA_HELM_ARGS="\
--set global.billing.provider.key=m360 \
--set global.billing.provider.baseUrl=${M360_BASE_URL} \
--set global.billing.provider.credentialSecret.name=billing-credentials \
--set global.billing.provider.credentialSecret.key=api-token"
```

Install the OSAC release:

```bash
make -C osac-installer install-osac \
  PLATFORM=kind PROFILE=dev-full NS="${NS}"
```

Wait for the gRPC server and confirm the provider reached the pod:

```bash
kubectl -n "${NS}" rollout status deploy/fulfillment-grpc-server --timeout=10m
kubectl -n "${NS}" get deploy fulfillment-grpc-server \
  -o jsonpath='{.spec.template.spec.containers[0].env[?(@.name=="OSAC_BILLING_PROVIDER")].value}{"\n"}'
```

The last command must print `m360`. An empty line means the billing values did
not reach the install; re-run this step.

## 6. Install the dev stack and the branch UI

Install the dev stack, which adds the UI route, seeded catalog, and the
`tenant1` test tenant:

```bash
make -C osac-installer install-devstack \
  PLATFORM=kind PROFILE=dev-full NS="${NS}"
```

Build the UI from the current checkout and load it into the Kind cluster. This
replaces the published `latest` image, so no registry push is needed.

```bash
make -C osac-ui kind-build-load-image NS="${NS}"
kubectl -n "${NS}" rollout status deploy/osac-ui --timeout=10m
```

The `CONTAINER_TOOL` export from step 3 selects Docker or Podman.

## 7. Sign in and open the Billing page

Open <http://ui.osac.localhost:8080> in a browser.

The billing pages require a cloud provider administrator, not a tenant user.
Sign in as the bundled realm administrator:

```bash
kubectl -n keycloak get secret keycloak-admin-credentials \
  -o jsonpath='{.data.admin-username}' | base64 -d; echo
kubectl -n keycloak get secret keycloak-admin-credentials \
  -o jsonpath='{.data.admin-password}' | base64 -d; echo
```

The defaults are `admin` / `admin`. Then open **Administration → Billing**.

## What to verify

- **Billing page** — the page names M360, shows the account summary cards, the
  linked tenants section, and the accounts table. It must not show **Billing is
  not configured**.
- **Provider health** — if M360 is reachable, the page shows no unavailable
  banner. If it is unreachable, a banner explains that the provider is
  unavailable but the page still loads.
- **Tenant list** — `tenant1` exists from the dev stack and has no billing
  assignment yet. It shows **Billing setup needed** and a billing setup action.
  The setup filter offers **Needs billing setup**.
- **Tenant details** — `tenant1` shows **Billing not linked yet** and a
  **Complete billing setup** button.
- **Complete billing setup** — link an account, then confirm the tenant details
  show **Linked M360 billing account: <name>**, the effective interval, and an
  active tenant state.
- **Edit tenant** — change the linked account and confirm the reassignment
  confirmation before saving.
- **Register tenant** — the wizard has a billing step that lists the M360
  accounts, lets you select one, and shows the selection on the review step.
  You can also register a tenant without an account and complete billing later.

If the M360 tenant has no accounts, the Billing page loads with an empty
accounts table. Ask for an M360 test account, or exercise the **Complete
billing setup** flow later once one exists.

For the assignment flow, prefer an account that already has an External ID in
M360. The accounts table shows it in the **External ID** column, and OSAC uses
that provider-side value to verify the link.

## Troubleshooting

### The Billing page says "Billing is not configured"

Check that the environment variable exists in the running pod:

```bash
kubectl -n "${NS}" get deploy fulfillment-grpc-server \
  -o jsonpath='{.spec.template.spec.containers[0].env[?(@.name=="OSAC_BILLING_PROVIDER")].value}{"\n"}'
```

If it is empty, re-run step 5 with `EXTRA_HELM_ARGS` exported.

### The provider shows as unavailable

The token probably expired. Update the Secret and restart the gRPC server:

```bash
kubectl -n "${NS}" create secret generic billing-credentials \
  --from-literal=api-token="${M360_API_TOKEN}" \
  --dry-run=client -o yaml | kubectl apply -f -
kubectl -n "${NS}" rollout restart deploy/fulfillment-grpc-server
```

To check network reachability from inside the cluster, run a one-shot pod. Any
HTTP response, including `401`, proves DNS and TLS work; a timeout or DNS error
is a routing or VPN problem.

```bash
kubectl -n "${NS}" run m360-reach --rm -it --restart=Never \
  --image=curlimages/curl:latest -- \
  -sS -o /dev/null -w '%{http_code}\n' "${M360_BASE_URL}/accounts"
```

### The browser still shows the old Billing page

Confirm the UI Deployment points at the image tag the installer uses and that
the pod is recent:

```bash
kubectl -n "${NS}" get deploy osac-ui \
  -o jsonpath='{.spec.template.spec.containers[0].image}{"\n"}'
kubectl -n "${NS}" get pods -l app.kubernetes.io/name=osac-ui
```

If the image is right but the pod is old, restart it and hard-refresh the
browser:

```bash
kubectl -n "${NS}" rollout restart deploy/osac-ui
```

### Administration → Billing is missing

Sign in as `admin`, not `tenant1_user`. Tenant users do not see the provider
billing pages. If you changed the realm administrator password, read it from
the `keycloak-admin-credentials` Secret as shown in step 7.

### The UI reports an unknown or unimplemented billing method

The published fulfillment image may predate the billing API used by this UI.
Build and load fulfillment from the same checkout:

```bash
make -C fulfillment-service image-build \
  IMG=ghcr.io/osac-project/fulfillment-service:latest
make -C fulfillment-service kind-load-image \
  IMG=ghcr.io/osac-project/fulfillment-service:latest NS="${NS}"
```

## Clean up

This deletes the Kind cluster and everything on it:

```bash
make -C osac-installer uninstall \
  PLATFORM=kind PROFILE=dev-full NS="${NS}"
```
