#!/usr/bin/env bash
set -euo pipefail

: "${NS:?NS is required}"

bmf_dir=../bare-metal-fulfillment-operator
testdata="$bmf_dir/test/integration/testdata"

create_fixture_resource() {
    kubectl annotate --local -f - -o yaml \
        osac.openshift.io/tenant=system osac.openshift.io/owner-reference=bmf-netbox-integration \
        | kubectl create -n "$NS" -f -
}

namespace=$(kubectl get namespace "$NS" --ignore-not-found -o name)
if [[ -z "$namespace" ]]; then
    kubectl create namespace "$NS" --dry-run=client -o yaml | create_fixture_resource
fi

# On shared Kind setups the credentials may already exist for another suite.
oauth_credentials=$(kubectl get secret -n "$NS" fulfillment-controller-credentials --ignore-not-found -o name)
if [[ -z "$oauth_credentials" ]]; then
    oauth_secret=$(openssl rand -hex 24)
    kubectl create secret generic fulfillment-controller-credentials -n "$NS" \
        --from-literal=client-id=bmf-netbox-fixture --from-literal=client-secret="$oauth_secret" \
        --dry-run=client -o yaml | create_fixture_resource
fi

fixture_dir=$(mktemp -d)
trap 'rm -rf -- "$fixture_dir"' EXIT
arch=$(kubectl get nodes -o jsonpath='{.items[0].status.nodeInfo.architecture}')
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go -C "$bmf_dir" build \
    -o "$fixture_dir/secret-api" ./test/integration/testdata/secretapifixture

# Recreate the fixtures for each run so that claims and scripted responses cannot carry over.
kubectl delete -n "$NS" deployment/bmf-netbox-fixture pod/bmf-secret-api-fixture --ignore-not-found
token=$(openssl rand -hex 24)
wiremock_image=$(cat "$bmf_dir/test/wiremock/image.txt")
sed -e "s|@WIREMOCK_IMAGE@|$wiremock_image|" -e "s/@NETBOX_TOKEN@/$token/" "$testdata/netbox.yaml" \
    | kubectl apply -n "$NS" -f -
sed "s/@NAMESPACE@/$NS/g" "$testdata/secret-api.yaml" | kubectl apply -n "$NS" -f -

# Reuse the BMF image as a runtime for the test-only binary, like the CSP fixture.
kubectl wait -n "$NS" --for=jsonpath='{.status.phase}'=Running pod/bmf-secret-api-fixture --timeout=2m
kubectl exec -i -n "$NS" bmf-secret-api-fixture -- /bin/sh -ec \
    'cat > /work/fixture.tmp && chmod 0755 /work/fixture.tmp && mv /work/fixture.tmp /work/fixture' \
    < "$fixture_dir/secret-api"
kubectl wait -n "$NS" --for=condition=Ready pod/bmf-secret-api-fixture --timeout=60s
kubectl rollout status -n "$NS" deployment/bmf-netbox-fixture --timeout=3m
