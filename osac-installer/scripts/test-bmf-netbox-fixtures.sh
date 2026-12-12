#!/usr/bin/env bash
set -euo pipefail

: "${NS:?NS is required}"

bmf_dir=../bare-metal-fulfillment-operator
testdata="$bmf_dir/test/integration/testdata"
wiremock_image=$(python3 "$bmf_dir/test/wiremock/image.py" resolve)
wiremock_pull_policy=IfNotPresent
if [[ "$wiremock_image" == localhost/wiremock:* ]]; then
    wiremock_pull_policy=Never
fi
printf 'BMF Kind WireMock image: %s\n' "$wiremock_image"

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

descriptors=$(mktemp)
trap 'rm -f -- "$descriptors"' EXIT
go -C "$bmf_dir" run ./test/integration/testdata/secretapifixture > "$descriptors"
kubectl create configmap bmf-secret-api-fixture-descriptors -n "$NS" \
    --from-file=osac.dsc="$descriptors" --dry-run=client -o yaml \
    | annotate_fixture_resource | kubectl apply --server-side -n "$NS" -f -

# Recreate the fixtures for each run so that claims and scripted responses cannot carry over.
kubectl delete -n "$NS" deployment/bmf-netbox-fixture pod/bmf-secret-api-fixture --ignore-not-found
token=$(openssl rand -hex 24)
sed -e "s|@WIREMOCK_IMAGE@|$wiremock_image|" -e "s/@WIREMOCK_PULL_POLICY@/$wiremock_pull_policy/" \
    -e "s/@NETBOX_TOKEN@/$token/" "$testdata/netbox.yaml" \
    | kubectl apply -n "$NS" -f -
sed -e "s|@WIREMOCK_IMAGE@|$wiremock_image|" -e "s/@WIREMOCK_PULL_POLICY@/$wiremock_pull_policy/" \
    -e "s/@NAMESPACE@/$NS/g" "$testdata/secret-api.yaml" \
    | kubectl apply -n "$NS" -f -

kubectl wait -n "$NS" --for=condition=Ready pod/bmf-secret-api-fixture --timeout=3m
kubectl rollout status -n "$NS" deployment/bmf-netbox-fixture --timeout=3m
