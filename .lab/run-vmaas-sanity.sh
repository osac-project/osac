#!/usr/bin/env bash
# Run the vmaas sanity suite against one vcluster run (lab env wiring).
set -euo pipefail
RUN="${1:-labrun1}"
export PATH=$PATH:$HOME/.local/bin:$HOME/go/bin
K=$HOME/.kube/vcluster-lab.kubeconfig
VK=$HOME/projects/osac-full/osac-installer/.vcluster-runs/${RUN}/kubeconfig
DOMAIN=apps.test-infra-cluster-vcluster-lab.redhat.com
LAB=$HOME/projects/osac-full/.lab

ADMIN_PASSWORD=$(kubectl --kubeconfig $K -n keycloak get secret keycloak-admin-credentials -o jsonpath='{.data.admin-password}' | base64 -d)
DEFAULT_USER_PASSWORD=$(kubectl --kubeconfig $K -n keycloak get secret keycloak-admin-credentials -o jsonpath='{.data.default-user-password}' | base64 -d)

export KUBECONFIG=$VK
export OSAC_VM_KUBECONFIG=$K
export OSAC_INSTANCE_ID=$RUN
export OSAC_NAMESPACE=osac
export OSAC_CLUSTER_DOMAIN=$DOMAIN
export OSAC_FULFILLMENT_ADDRESS="fulfillment-api-${RUN}.${DOMAIN}:443"
export OSAC_FULFILLMENT_PRIVATE_ADDRESS="fulfillment-internal-api-${RUN}.${DOMAIN}:443"
export OSAC_KEYCLOAK_URL="https://keycloak-keycloak.${DOMAIN}"
export OSAC_KEYCLOAK_REALM=$RUN
export OSAC_KEYCLOAK_CLIENT_ID=osac-cli
export OSAC_KEYCLOAK_ADMIN_PASSWORD="$ADMIN_PASSWORD"
export OSAC_JWT_PASSWORD="$DEFAULT_USER_PASSWORD"
export METERING_ADAPTER_URL="http://osac-metering-echo-adapter-${RUN}.${DOMAIN}"
export SSL_CERT_FILE=$LAB/ci-ca.pem
export OSAC_TENANT=tenant1
export OSAC_TENANT_USER=tenant1_user
export OSAC_CLI_PATH=$HOME/projects/osac-full/.bin/osac

# Pre-apply the shared Tenant CRs once, serially (the #921 contract).
for tenant in osac shared; do
  for attempt in 1 2 3 4 5; do
    if printf 'apiVersion: osac.openshift.io/v1alpha1\nkind: Tenant\nmetadata:\n  name: %s\n  namespace: %s\nspec: {}\n' \
      "$tenant" "osac" | kubectl --kubeconfig $VK apply -f - >/dev/null 2>&1; then
      echo "Tenant '${tenant}' applied."
      break
    fi
    echo "Tenant '${tenant}' apply failed (attempt ${attempt}/5)."
    sleep 5
  done
done

mkdir -p /tmp/test-output
cd $HOME/projects/osac-full
exec uv run --no-project --with pytest --with pytest-xdist --with pyyaml --with websocket-client --with requests python -m pytest tests/e2e/vmaas/sanity -v --tb=short -o addopts=
