# Local OSAC setup for AI Grid model management

This guide builds a local OSAC instance with the AI Grid model management
changes, registers an ACM hub and its workload clusters, and exercises model
create, list, get, and delete through the `osac` CLI.

The commands use a local Kind `dev-full` cluster. Replace the example names,
repository URL, branch, and Quay namespace with values for your environment.
The Git repository configured for OSAC writes must be the same repository and
branch watched by Argo CD. OSAC needs read and write access to that branch.

## Prerequisites

- Git, Go, Kind, Helm, `kubectl`, `oc`, and the OSAC CLI build dependencies.
  The commands below use Podman; set `CONTAINER_TOOL` and
  `KIND_EXPERIMENTAL_PROVIDER` for your installed container runtime.
- A Git catalog repository and a token with read and write access if it is
  private.
- A Quay namespace where you can push the Fulfillment image. The container
  tool must already have registry push credentials configured.
- Access to an ACM hub kubeconfig and permission to register the hub and
  workload clusters in OSAC. The OSAC Fulfillment pod must be able to reach the
  hub API.
- The hub must already manage the workload clusters. Choose an existing
  namespace on the hub for OSAC cluster orders.

Do not put kubeconfig contents or Git tokens in this guide or in shell
commands. Keep kubeconfigs and token files outside the repository.

## 1. Clone OSAC and apply the implementation PRs

Clone the upstream repository, update `main`, and create a temporary local
integration branch:

```bash
git clone https://github.com/osac-project/osac.git
cd osac
git switch main
git pull --ff-only origin main
git switch -c local-ai-grid-models
```

Apply Yuval's implementation PR first, then the Models API PR:

```bash
git fetch origin pull/2274/head:yuval-pr-2274
git merge --no-edit yuval-pr-2274

git fetch origin pull/2543/head:models-api-pr
git merge --no-edit models-api-pr
```

PR #2274 adds hub and workload-cluster registration. PR #2543 adds model
management. If either PR has already been merged into `main`, skip fetching and
merging that PR. These commands only change the local integration branch.

## 2. Set local values

Use your own Kind cluster name, Quay namespace, and AI Grid catalog repository.
The following values are examples:

```bash
export KIND_CLUSTER_NAME=osac-dev
export NS=osac
export KUBECONFIG="$HOME/.kube/${KIND_CLUSTER_NAME}-kind-root.kubeconfig"
export CONTAINER_TOOL=podman
export KIND_EXPERIMENTAL_PROVIDER=podman

export QUAY_NAMESPACE=quay.io/your-quay-username
export IMAGE_TAG=latest
export AI_GRID_GIT_URL=https://github.com/your-org/your-ai-grid-catalog.git
export AI_GRID_GIT_BRANCH=main
export AI_GRID_GIT_TOKEN_FILE="$HOME/.secrets/ai-grid-catalog-token"
```

For your Quay account, set `QUAY_NAMESPACE=quay.io/ganeshmurthy`. If the
catalog repository is public, the token Secret steps below can be skipped.

## 3. Build and push the Fulfillment image

The Models API and its CLI commands are in Fulfillment. Build and push
that image when you need the code from these PRs in the cluster. This builds
one image; it does not build the other OSAC images.

```bash
IMAGE_REPOSITORY="${QUAY_NAMESPACE}/fulfillment-service"
IMAGE="${IMAGE_REPOSITORY}:${IMAGE_TAG}"

"$CONTAINER_TOOL" build -t "$IMAGE" -f fulfillment-service/Containerfile .
"$CONTAINER_TOOL" push "$IMAGE"
```

Build the CLI from the same checkout and put it on your `PATH`:

```bash
mkdir -p bin
(cd fulfillment-service && go build -o ../bin/osac ./cmd/osac)
export PATH="$PWD/bin:$PATH"
```

## 4. Start with a fresh local Kind install

If a Kind cluster with this name exists and you want to erase it, uninstall
removes that cluster and all data stored in it. Skip this command for a first
install or when keeping existing local state. This does not delete resources
from the remote ACM hub or workload clusters.

```bash
make -C osac-installer uninstall \
  PLATFORM=kind PROFILE=dev-full NS="$NS" \
  KIND_CLUSTER_NAME="$KIND_CLUSTER_NAME"
```

Install the local infrastructure:

```bash
make -C osac-installer install-infra \
  PLATFORM=kind PROFILE=dev-full NS="$NS" \
  KIND_CLUSTER_NAME="$KIND_CLUSTER_NAME"
```

## 5. Configure the catalog and install OSAC

For a private catalog, first create the token Secret in the OSAC namespace.
The token file should contain only the Git token and should be readable only
by your account.

```bash
chmod 600 "$AI_GRID_GIT_TOKEN_FILE"

kubectl --kubeconfig="$KUBECONFIG" \
  create namespace "$NS" --dry-run=client -o yaml \
  | kubectl --kubeconfig="$KUBECONFIG" apply -f -

kubectl --kubeconfig="$KUBECONFIG" -n "$NS" \
  create secret generic ai-grid-git-token \
  --from-file=token="$AI_GRID_GIT_TOKEN_FILE" \
  --dry-run=client -o yaml \
  | kubectl --kubeconfig="$KUBECONFIG" apply -f -
```

Install OSAC with MaaS enabled, the catalog configured, and the Fulfillment
image set to your Quay repository:

```bash
EXTRA_HELM_ARGS="--set global.services.maas.enabled=true \
--set-string service.images.service.repository=${IMAGE_REPOSITORY} \
--set-string service.images.service.tag=${IMAGE_TAG} \
--set-string service.images.service.pullPolicy=Always \
--set-string service.aiGrid.git.url=${AI_GRID_GIT_URL} \
--set-string service.aiGrid.git.branch=${AI_GRID_GIT_BRANCH} \
--set-string service.aiGrid.git.token.secretName=ai-grid-git-token \
--set-string service.aiGrid.git.token.secretKey=token"

make -C osac-installer install-osac \
  PLATFORM=kind PROFILE=dev-full NS="$NS" \
  KIND_CLUSTER_NAME="$KIND_CLUSTER_NAME" \
  EXTRA_HELM_ARGS="$EXTRA_HELM_ARGS"
```

For a public catalog, omit the token Secret creation and remove the two
`service.aiGrid.git.token` settings from `EXTRA_HELM_ARGS`.

## 6. Finish the local dev-full setup

Install the dev-full bootstrap with the KubeVirt/CDI/Multus installation hook
disabled. This keeps the local identity and catalog bootstrap needed for the
CLI workflow without installing that optional stack.

```bash
make -C osac-installer install-devstack \
  PLATFORM=kind PROFILE=dev-full NS="$NS" \
  KIND_CLUSTER_NAME="$KIND_CLUSTER_NAME" \
  DEVSTACK_HELM_ARGS='--set virt.enabled=false'
```

## 7. Log in to the local OSAC API

Log in to the local private API. The first login opens the device-auth flow in
a browser:

```bash
osac login --private --insecure \
  https://fulfillment-internal-api.osac.localhost:8443
```

## 8. Register the ACM hub and workload clusters

Set these values to match the ACM hub and managed clusters available to you:

```bash
export AI_GRID_HUB_NAME=ai-grid-hub
export AI_GRID_HUB_KUBECONFIG=/path/to/acm-hub.kubeconfig
export AI_GRID_HUB_ORDERS_NAMESPACE=ai-grid-orders
```

The orders namespace must already exist on the hub. Register it as an OSAC Hub
for WorkloadCluster source references. Model and Subscription status
reconciliation identifies the AI Grid control plane through the registered
`MAAS_HUB` WorkloadCluster; the OSAC Hub does not need an `ai-grid=true` label.

```bash
osac create hub \
  --name "$AI_GRID_HUB_NAME" \
  --kubeconfig "$AI_GRID_HUB_KUBECONFIG" \
  --namespace "$AI_GRID_HUB_ORDERS_NAMESPACE"

osac hub list
```

For each workload cluster, set the AI Grid labels on its ACM `ManagedCluster`
and register it with OSAC. Use the role label appropriate for the cluster; this
example registers an inference cluster:

```bash
export MANAGED_CLUSTER_NAME=inference-cluster
export OSAC_WORKLOAD_CLUSTER_NAME=inference-cluster

oc --kubeconfig="$AI_GRID_HUB_KUBECONFIG" \
  label managedcluster "$MANAGED_CLUSTER_NAME" \
  ai-grid/enabled=true ai-grid/role=inference --overwrite

osac workload-cluster create \
  --name "$OSAC_WORKLOAD_CLUSTER_NAME" \
  --source-hub "$AI_GRID_HUB_NAME" \
  --managed-cluster-name "$MANAGED_CLUSTER_NAME" \
  --supported-workloads maas

osac workload-cluster list
osac get model-placement-clusters
osac get models
```

Repeat the registration commands for each workload cluster. A cluster appears
in `placement-clusters` when it is available and its ACM labels match the AI
Grid inference placement rules. An empty model list is valid if the catalog
has no models.

## 9. Create and delete a model through the CLI

This smoke test creates an unplaced catalog entry. It verifies CLI and Git
catalog writes without asking Argo CD to deploy a model:

```bash
cat <<'JSON' | osac create model -f -
{
  "id": "local-model-smoke-test",
  "metadata": {
    "name": "local-model-smoke-test"
  },
  "spec": {
    "source_uri": "hf://HuggingFaceTB/SmolLM2-135M-Instruct",
    "serving_profile": "default",
    "replicas": 1,
    "placement": {
      "clusters": []
    }
  }
}
JSON
```

Verify the model, then delete the smoke-test entry:

```bash
osac get model local-model-smoke-test
osac get models
osac delete model local-model-smoke-test
osac get models
```

The API writes model changes to the configured catalog branch. For deployment
tests, configure Argo CD to watch that same repository and branch. Deleting a
placed model removes its desired deployment from the catalog; Argo CD then
reconciles the removal on the workload cluster.

## Extending this guide

Keep this runbook focused on the currently available CLI workflow. Add
instructions for additional AI Grid capabilities when their implementation
and validation steps are available.
