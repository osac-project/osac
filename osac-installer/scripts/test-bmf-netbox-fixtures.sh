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
mkdir "$fixture_dir/grpc"
go -C "$bmf_dir" run ./test/integration/testdata/secretapifixture > "$fixture_dir/grpc/osac.dsc"
grpc_artifact=wiremock-grpc-extension-standalone
grpc_version=0.11.0
curl --fail --silent --show-error --location --retry 3 --max-time 120 \
    --output "$fixture_dir/grpc.jar" \
    "https://repo.maven.apache.org/maven2/org/wiremock/$grpc_artifact/$grpc_version/$grpc_artifact-$grpc_version.jar"
grpc_checksum=$(openssl dgst -sha256 -r "$fixture_dir/grpc.jar")
if [[ "${grpc_checksum%% *}" != f1e1f822abe07eaff012e059dec5c0aec1e23c8fb3bb3978064a894849e82840 ]]; then
    echo "WireMock gRPC extension checksum mismatch" >&2
    exit 1
fi

# Recreate the fixtures for each run so that claims and scripted responses cannot carry over.
kubectl delete -n "$NS" deployment/bmf-netbox-fixture pod/bmf-secret-api-fixture --ignore-not-found
token=$(openssl rand -hex 24)
wiremock_image=$(cat "$bmf_dir/test/wiremock/image.txt")
sed -e "s|@WIREMOCK_IMAGE@|$wiremock_image|" -e "s/@NETBOX_TOKEN@/$token/" "$testdata/netbox.yaml" \
    | kubectl apply -n "$NS" -f -
sed -e "s/@NAMESPACE@/$NS/g" -e "s|@WIREMOCK_IMAGE@|$wiremock_image|" "$testdata/secret-api.yaml" \
    | kubectl apply -n "$NS" -f -

# Stage the extension and API descriptors before starting WireMock.
kubectl wait -n "$NS" --for=jsonpath='{.status.phase}'=Running pod/bmf-secret-api-fixture --timeout=2m
tar -C "$fixture_dir" -cf - grpc.jar grpc \
    | kubectl exec -i -n "$NS" bmf-secret-api-fixture -- /bin/sh -ec \
        'tar -xf - -C /work && touch /work/ready'
kubectl wait -n "$NS" --for=condition=Ready pod/bmf-secret-api-fixture --timeout=60s
kubectl rollout status -n "$NS" deployment/bmf-netbox-fixture --timeout=3m
