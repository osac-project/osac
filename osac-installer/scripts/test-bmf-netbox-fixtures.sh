#!/usr/bin/env bash
set -euo pipefail

: "${NS:?NS is required}"

bmf_dir=../bare-metal-fulfillment-operator
testdata="$bmf_dir/test/integration/testdata"

annotate_fixture_resource() {
    kubectl annotate --local -f - -o yaml \
        osac.openshift.io/tenant=system osac.openshift.io/owner-reference=bmf-netbox-integration
}

namespace=$(kubectl get namespace "$NS" --ignore-not-found -o name)
if [[ -z "$namespace" ]]; then
    kubectl create namespace "$NS" --dry-run=client -o yaml \
        | annotate_fixture_resource | kubectl create -f -
fi

# On shared Kind setups the credentials may already exist for another suite.
oauth_credentials=$(kubectl get secret -n "$NS" fulfillment-controller-credentials --ignore-not-found -o name)
if [[ -z "$oauth_credentials" ]]; then
    oauth_secret=$(openssl rand -hex 24)
    kubectl create secret generic fulfillment-controller-credentials -n "$NS" \
        --from-literal=client-id=bmf-netbox-fixture --from-literal=client-secret="$oauth_secret" \
        --dry-run=client -o yaml | annotate_fixture_resource | kubectl create -n "$NS" -f -
fi

# This suite runs without Keycloak (netbox-infra-values.yaml disables it), so
# the osac-infra credentials hook never creates the client Secret the always
# deployed notifications service mounts. Stub it the same way: the service
# only has to start here, and its token exchange against the fixture issuer
# stays lazy. Existing secrets survive, as for the controller above.
notifications_credentials=$(kubectl get secret -n "$NS" osac-notifications-credentials --ignore-not-found -o name)
if [[ -z "$notifications_credentials" ]]; then
    notifications_secret=$(openssl rand -hex 24)
    kubectl create secret generic osac-notifications-credentials -n "$NS" \
        --from-literal=client-id=osac-notifications --from-literal=client-secret="$notifications_secret" \
        --dry-run=client -o yaml | annotate_fixture_resource | kubectl create -n "$NS" -f -
fi

descriptors=$(mktemp)
trap 'rm -f -- "$descriptors"' EXIT
go -C "$bmf_dir" run ./test/integration/testdata/secretapifixture > "$descriptors"
kubectl create configmap bmf-secret-api-fixture-descriptors -n "$NS" \
    --from-file=osac.dsc="$descriptors" --dry-run=client -o yaml \
    | annotate_fixture_resource | kubectl apply --server-side -n "$NS" -f -

# Recreate the fixtures for each run so that claims and scripted responses cannot carry over.
kubectl delete -n "$NS" deployment/bmf-netbox-fixture pod/bmf-secret-api-fixture --ignore-not-found
token=$(openssl rand -hex 24)
wiremock_image=$(cat "$bmf_dir/test/wiremock/image.txt")
sed -e "s|@WIREMOCK_IMAGE@|$wiremock_image|" -e "s/@NETBOX_TOKEN@/$token/" "$testdata/netbox.yaml" \
    | kubectl apply -n "$NS" -f -
sed -e "s/@NAMESPACE@/$NS/g" -e "s|@WIREMOCK_IMAGE@|$wiremock_image|" "$testdata/secret-api.yaml" \
    | kubectl apply -n "$NS" -f -

kubectl wait -n "$NS" --for=condition=Ready pod/bmf-secret-api-fixture --timeout=3m
kubectl rollout status -n "$NS" deployment/bmf-netbox-fixture --timeout=3m
