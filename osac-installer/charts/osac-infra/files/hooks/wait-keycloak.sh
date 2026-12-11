#!/usr/bin/env bash
set -euo pipefail

source "$(dirname "${BASH_SOURCE[0]}")/ensure-mcp-exchange-secret.sh"

echo "Waiting for keycloak-service deployment..."
oc wait --for=condition=Available deploy/keycloak-service -n keycloak --timeout=600s

ensure_mcp_exchange_secret keycloak keycloak-client-secrets

echo "Keycloak is ready."
