#!/usr/bin/env bash
set -euo pipefail

: "${NS:?NS is required}"

bmf_dir=../bare-metal-fulfillment-operator
testdata="$bmf_dir/test/integration/testdata"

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
