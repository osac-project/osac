/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package controller

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/rest"
)

func maasSearchGPUs(ctx context.Context, client *maasSearchClient, cluster, identity string) (*privatev1.MaasGPUInventory, error) {
	attempted, inventory, answered, err := client.FetchGPUs(ctx, cluster, identity)
	if err != nil && ctx.Err() != nil {
		return nil, err
	}
	if attempted && err == nil {
		client.CacheGPUs(cluster, identity, inventory, answered)
	}
	cached := client.CachedGPUs(cluster, identity)
	if err != nil && cached != nil {
		return cached, nil
	}
	return cached, err
}

func writeMaaSSearchResponse(t *testing.T, writer http.ResponseWriter, request *http.Request, body []byte) {
	t.Helper()
	if _, err := writer.Write(body); err != nil && request.Context().Err() == nil {
		t.Errorf("write Search test response: %v", err)
	}
}

type maaSRoundTripperFunc func(*http.Request) (*http.Response, error)

func (f maaSRoundTripperFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

type maaSReadCloser struct {
	io.Reader
	closeErr error
}

func (body maaSReadCloser) Close() error { return body.closeErr }

func TestDiscoverMaaSSearchEndpointFindsSecureServiceRoute(t *testing.T) {
	remote := maasSearchRemote(
		maasSearchRoute("other-service", "other", "other.example"),
		maasSearchRoute(maasSearchServiceName, "search-search-api", "search.example"),
	)

	endpoint, err := discoverMaaSSearchEndpoint(context.Background(), remote)
	require.NoError(t, err)
	require.Equal(t, "https://search.example/searchapi/graphql", endpoint)
}

func TestDiscoverMaaSSearchEndpointSkipsEdgeTerminatedRoute(t *testing.T) {
	preferred := maasSearchRoute(maasSearchServiceName, maasSearchServiceName, "edge.example")
	require.NoError(t, unstructured.SetNestedField(preferred.Object, "edge", "spec", "tls", "termination"))
	valid := maasSearchRoute(maasSearchServiceName, "search-api", "search.example")
	remote := maasSearchRemote(preferred, valid)

	endpoint, err := discoverMaaSSearchEndpoint(context.Background(), remote)
	require.NoError(t, err)
	require.Equal(t, "https://search.example/searchapi/graphql", endpoint)
}

func TestDiscoverMaaSSearchEndpointUsesAdmittedHostForSubdomainRoute(t *testing.T) {
	route := maasSearchRoute(maasSearchServiceName, maasSearchServiceName, "")
	require.NoError(t, unstructured.SetNestedField(route.Object, "search", "spec", "subdomain"))
	ingresses, found, err := unstructured.NestedSlice(route.Object, "status", "ingress")
	require.NoError(t, err)
	require.True(t, found)
	ingresses[0].(map[string]any)["host"] = "search.apps.example.com"
	secondIngress := map[string]any{
		"host":       "z-search.apps.example.com",
		"conditions": []any{map[string]any{"type": "Admitted", "status": workloadClusterStatusTrue}},
		"routerName": "default",
	}
	ingresses = append(ingresses, secondIngress)
	require.NoError(t, unstructured.SetNestedSlice(route.Object, ingresses, "status", "ingress"))

	endpoint, err := discoverMaaSSearchEndpoint(t.Context(), maasSearchRemote(route))

	require.NoError(t, err)
	require.Equal(t, "https://search.apps.example.com/searchapi/graphql", endpoint)
}

func TestDiscoverMaaSSearchEndpointSkipsUnsafeRouteWhenSafeCandidateExists(t *testing.T) {
	unsafe := maasSearchRoute(maasSearchServiceName, maasSearchServiceName, "unsafe.example")
	ingresses, found, err := unstructured.NestedSlice(unsafe.Object, "status", "ingress")
	require.NoError(t, err)
	require.True(t, found)
	ingresses[0].(map[string]any)["routerName"] = "shared-router"
	require.NoError(t, unstructured.SetNestedSlice(unsafe.Object, ingresses, "status", "ingress"))
	safe := maasSearchRoute(maasSearchServiceName, "safe-search", "safe.example")
	sharedRouter := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "operator.openshift.io/v1", "kind": "IngressController",
		"metadata": map[string]any{"name": "shared-router", "namespace": maasIngressControllerNamespace},
		"spec":     map[string]any{"routeAdmission": map[string]any{"namespaceOwnership": "InterNamespaceAllowed"}},
	}}

	endpoint, err := discoverMaaSSearchEndpoint(t.Context(), maasSearchRemote(unsafe, safe, sharedRouter))

	require.NoError(t, err)
	require.Equal(t, "https://safe.example/searchapi/graphql", endpoint)
}

func TestValidateMaaSSearchRouteDetectsBackendChange(t *testing.T) {
	remote := maasSearchRemote(
		maasSearchRoute(maasSearchServiceName, maasSearchServiceName, "search.example"),
	)
	endpoint := "https://search.example/searchapi/graphql"
	require.NoError(t, validateMaaSSearchRoute(t.Context(), remote, endpoint))

	route, err := remote.Resource(maasSearchRouteGVR).Namespace(maasSearchNamespace).Get(
		t.Context(), maasSearchServiceName, metav1.GetOptions{},
	)
	require.NoError(t, err)
	require.NoError(t, unstructured.SetNestedField(route.Object, "other-service", "spec", "to", "name"))
	_, err = remote.Resource(maasSearchRouteGVR).Namespace(maasSearchNamespace).Update(
		t.Context(), route, metav1.UpdateOptions{},
	)
	require.NoError(t, err)
	require.ErrorContains(t, validateMaaSSearchRoute(t.Context(), remote, endpoint), "no longer targets")
}

func TestDiscoverMaaSSearchEndpointSkipsRouteWithUnrelatedPath(t *testing.T) {
	preferred := maasSearchRoute(maasSearchServiceName, maasSearchServiceName, "health.example")
	require.NoError(t, unstructured.SetNestedField(preferred.Object, "/healthz", "spec", "path"))
	valid := maasSearchRoute(maasSearchServiceName, "search-api", "search.example")
	require.NoError(t, unstructured.SetNestedField(valid.Object, "/searchapi", "spec", "path"))
	remote := maasSearchRemote(preferred, valid)

	endpoint, err := discoverMaaSSearchEndpoint(context.Background(), remote)
	require.NoError(t, err)
	require.Equal(t, "https://search.example/searchapi/graphql", endpoint)
}

func TestDiscoverMaaSSearchEndpointAcceptsActiveSearchAlternateBackend(t *testing.T) {
	route := maasSearchRoute("inactive-primary", "search-route", "search.example")
	require.NoError(t, unstructured.SetNestedField(route.Object, int64(0), "spec", "to", "weight"))
	require.NoError(t, unstructured.SetNestedSlice(route.Object, []any{
		map[string]any{"kind": "Service", "name": maasSearchServiceName, "weight": int64(100)},
	}, "spec", "alternateBackends"))

	endpoint, err := discoverMaaSSearchEndpoint(t.Context(), maasSearchRemote(route))

	require.NoError(t, err)
	require.Equal(t, "https://search.example/searchapi/graphql", endpoint)
}

func TestRoutePathAllowsOnlyPathsThatMatchTheGraphQLEndpoint(t *testing.T) {
	for _, test := range []struct {
		path string
		want bool
	}{
		{path: "/searchapi", want: true},
		{path: "/searchapi/", want: true},
		{path: "/searchapi/graphql", want: true},
		{path: "/searchapi/graphql/", want: false},
	} {
		t.Run(test.path, func(t *testing.T) {
			require.Equal(t, test.want, routePathAllowsMaaSSearch(test.path))
		})
	}
}

func TestMaaSGPUSharingDoesNotInferDisabledMIG(t *testing.T) {
	sharing := maasGPUSharing(map[string]string{"nvidia.com/mig.strategy": "none"})
	require.Empty(t, sharing.GetStrategy())
	require.Equal(t, "none", sharing.GetMigStrategy())

	explicit := maasGPUSharing(map[string]string{
		"nvidia.com/gpu.sharing-strategy": "time-slicing",
		"nvidia.com/mig.strategy":         "none",
	})
	require.Equal(t, "time-slicing", explicit.GetStrategy())
}

func TestDiscoverMaaSSearchEndpointRejectsNonSearchAlternateBackend(t *testing.T) {
	preferred := maasSearchRoute(maasSearchServiceName, maasSearchServiceName, "unsafe.example")
	require.NoError(t, unstructured.SetNestedSlice(preferred.Object, []any{
		map[string]any{"kind": "Service", "name": "other-service", "weight": int64(10)},
	}, "spec", "alternateBackends"))
	valid := maasSearchRoute(maasSearchServiceName, "search-api", "search.example")
	remote := maasSearchRemote(preferred, valid)

	endpoint, err := discoverMaaSSearchEndpoint(context.Background(), remote)
	require.NoError(t, err)
	require.Equal(t, "https://search.example/searchapi/graphql", endpoint,
		"a Route that can forward authenticated requests to another Service must not be used")
}

func TestDiscoverMaaSSearchEndpointRejectsMoreSpecificConflictingRoute(t *testing.T) {
	search := maasSearchRoute(maasSearchServiceName, "search-api", "search.example")
	require.NoError(t, unstructured.SetNestedField(search.Object, "/searchapi", "spec", "path"))
	conflict := maasSearchRoute("other-service", "other", "search.example")
	unstructured.RemoveNestedField(conflict.Object, "spec", "host")
	require.NoError(t, unstructured.SetNestedField(conflict.Object, "search.example", "spec", "subdomain"))
	require.NoError(t, unstructured.SetNestedField(conflict.Object, maasSearchGraphQLPath, "spec", "path"))
	remote := maasSearchRemote(search, conflict)

	endpoint, err := discoverMaaSSearchEndpoint(context.Background(), remote)

	require.ErrorContains(t, err, "ACM Search Route conflicts with a Route that can serve non-Search content")
	require.NotContains(t, err.Error(), "search.example")
	require.NotContains(t, err.Error(), "https://search.example/searchapi/graphql")
	require.Equal(t, []any{"route", "search-api", "namespace", maasSearchNamespace, "path", maasSearchGraphQLPath},
		maaSSearchRouteConflictLogFields(err))
	require.Empty(t, endpoint)
}

func TestDiscoverMaaSSearchEndpointIgnoresHTTPOnlyConflictingRoute(t *testing.T) {
	search := maasSearchRoute(maasSearchServiceName, "search-api", "search.example")
	require.NoError(t, unstructured.SetNestedField(search.Object, "/searchapi", "spec", "path"))
	conflict := maasSearchRouteWithoutTLS("other-service", "other", "search.example")
	require.NoError(t, unstructured.SetNestedField(conflict.Object, maasSearchGraphQLPath, "spec", "path"))
	remote := maasSearchRemote(search, conflict)

	endpoint, err := discoverMaaSSearchEndpoint(context.Background(), remote)
	require.NoError(t, err)
	require.Equal(t, "https://search.example/searchapi/graphql", endpoint)
}

func TestDiscoverMaaSSearchEndpointAllowsLessSpecificConflictingRoute(t *testing.T) {
	search := maasSearchRoute(maasSearchServiceName, "search-api", "search.example")
	require.NoError(t, unstructured.SetNestedField(search.Object, "/searchapi", "spec", "path"))
	conflict := maasSearchRoute("other-service", "root-route", "search.example")
	require.NoError(t, unstructured.SetNestedField(conflict.Object, "/", "spec", "path"))
	remote := maasSearchRemote(search, conflict)

	endpoint, err := discoverMaaSSearchEndpoint(context.Background(), remote)

	require.NoError(t, err)
	require.Equal(t, "https://search.example/searchapi/graphql", endpoint,
		"the more-specific Search Route wins for the GraphQL path")
}

func TestDiscoverMaaSSearchEndpointSkipsUnadmittedPreferredRoute(t *testing.T) {
	preferred := maasSearchRoute(maasSearchServiceName, maasSearchServiceName, "pending.example")
	require.NoError(t, unstructured.SetNestedField(preferred.Object, []any{}, "status", "ingress"))
	valid := maasSearchRoute(maasSearchServiceName, "search-api", "search.example")
	remote := maasSearchRemote(preferred, valid)

	endpoint, err := discoverMaaSSearchEndpoint(context.Background(), remote)

	require.NoError(t, err)
	require.Equal(t, "https://search.example/searchapi/graphql", endpoint)
}

func TestDiscoverMaaSSearchEndpointSkipsWhenRouteHasNoUsableURL(t *testing.T) {
	remote := maasSearchRemote(
		maasSearchRoute(maasSearchServiceName, "missing-host", ""),
		maasSearchRouteWithoutTLS(maasSearchServiceName, "http-only", "search.example"),
	)

	endpoint, err := discoverMaaSSearchEndpoint(context.Background(), remote)
	require.NoError(t, err)
	require.Empty(t, endpoint)
}

func TestDiscoverMaaSSearchEndpointSkipsHTTPRouteBeforeCheckingOwnership(t *testing.T) {
	remote := maasSearchRemoteWithNamespaceOwnership("InterNamespaceAllowed",
		maasSearchRouteWithoutTLS(maasSearchServiceName, "http-only", "search.example"),
	)

	endpoint, err := discoverMaaSSearchEndpoint(t.Context(), remote)

	require.NoError(t, err)
	require.Empty(t, endpoint)
}

func TestDiscoverMaaSSearchEndpointRejectsCrossNamespaceRouteOwnership(t *testing.T) {
	remote := maasSearchRemoteWithNamespaceOwnership("InterNamespaceAllowed",
		maasSearchRoute(maasSearchServiceName, maasSearchServiceName, "search.example"),
	)
	endpoint, err := discoverMaaSSearchEndpoint(t.Context(), remote)
	require.ErrorContains(t, err, "InterNamespaceAllowed")
	require.Empty(t, endpoint)
}

func TestDiscoverMaaSSearchEndpointUsesTheAdmittingIngressController(t *testing.T) {
	route := maasSearchRoute(maasSearchServiceName, maasSearchServiceName, "search.example")
	ingresses, found, err := unstructured.NestedSlice(route.Object, "status", "ingress")
	require.NoError(t, err)
	require.True(t, found)
	ingresses[0].(map[string]any)["routerName"] = "shard"
	require.NoError(t, unstructured.SetNestedSlice(route.Object, ingresses, "status", "ingress"))
	shardIngressController := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "operator.openshift.io/v1",
		"kind":       "IngressController",
		"metadata":   map[string]any{"name": "shard", "namespace": maasIngressControllerNamespace},
		"spec": map[string]any{"routeAdmission": map[string]any{
			"namespaceOwnership": "InterNamespaceAllowed",
		}},
	}}
	remote := maasSearchRemote(route, shardIngressController)
	endpoint, err := discoverMaaSSearchEndpoint(t.Context(), remote)
	require.ErrorContains(t, err, "serving IngressController \"shard\"")
	require.Empty(t, endpoint)
}

func TestDiscoverMaaSSearchEndpointAcceptsDefaultStrictRouteOwnership(t *testing.T) {
	ingressController := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "operator.openshift.io/v1",
		"kind":       "IngressController",
		"metadata":   map[string]any{"name": "default", "namespace": maasIngressControllerNamespace},
		"spec":       map[string]any{},
	}}
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), ingressController,
		maasSearchRoute(maasSearchServiceName, maasSearchServiceName, "search.example"))

	endpoint, err := discoverMaaSSearchEndpoint(t.Context(), remote)

	require.NoError(t, err)
	require.Equal(t, "https://search.example/searchapi/graphql", endpoint)
}

func TestMaaSSearchRouteRequiresAnActiveSearchBackend(t *testing.T) {
	zeroWeight := maasSearchRoute(maasSearchServiceName, "search", "search.example")
	require.NoError(t, unstructured.SetNestedField(zeroWeight.Object, int64(0), "spec", "to", "weight"))
	valid, err := maasSearchRouteHasOnlySearchBackends(zeroWeight)
	require.NoError(t, err)
	require.False(t, valid)

	withSearchAlternate := zeroWeight.DeepCopy()
	require.NoError(t, unstructured.SetNestedSlice(withSearchAlternate.Object, []any{
		map[string]any{"kind": "Service", "name": maasSearchServiceName, "weight": int64(100)},
	}, "spec", "alternateBackends"))
	valid, err = maasSearchRouteHasOnlySearchBackends(withSearchAlternate)
	require.NoError(t, err)
	require.True(t, valid)

	withInactiveAlternate := maasSearchRoute(maasSearchServiceName, "search", "search.example")
	require.NoError(t, unstructured.SetNestedSlice(withInactiveAlternate.Object, []any{
		map[string]any{"kind": "Service", "name": "inactive-other", "weight": int64(0)},
	}, "spec", "alternateBackends"))
	valid, err = maasSearchRouteHasOnlySearchBackends(withInactiveAlternate)
	require.NoError(t, err)
	require.True(t, valid)
}

func TestMaaSGPUInventoryPreservesExplicitSharingStrategy(t *testing.T) {
	inventory := maasGPUInventory([]maasSearchNode{
		{
			name: "time-sliced-mig-node",
			labels: map[string]string{
				"nvidia.com/gpu.product":          "explicit",
				"nvidia.com/gpu.sharing-strategy": "time-slicing",
				"nvidia.com/mig.strategy":         "single",
			},
		},
		{
			name: "mig-node",
			labels: map[string]string{
				"nvidia.com/gpu.product":  "inferred",
				"nvidia.com/mig.strategy": "single",
			},
		},
	})

	require.Len(t, inventory.GetNodes(), 2)
	nodeSharing := make(map[string][]string, len(inventory.GetNodes()))
	for _, node := range inventory.GetNodes() {
		nodeSharing[node.GetProduct()] = []string{node.GetSharing().GetStrategy(), node.GetSharing().GetMigStrategy()}
	}
	require.Equal(t, []string{"time-slicing", "single"}, nodeSharing["explicit"])
	require.Equal(t, []string{"mig", "single"}, nodeSharing["inferred"])

	configurationSharing := make(map[string][]string, len(inventory.GetConfigurations()))
	for _, configuration := range inventory.GetConfigurations() {
		configurationSharing[configuration.GetProduct()] = []string{
			configuration.GetSharing().GetStrategy(), configuration.GetSharing().GetMigStrategy(),
		}
	}
	require.Equal(t, []string{"time-slicing", "single"}, configurationSharing["explicit"])
	require.Equal(t, []string{"mig", "single"}, configurationSharing["inferred"])
}

func TestMaaSGPUInventoryDoesNotSplitConfigurationsByUnrenderedMIGCapability(t *testing.T) {
	base := map[string]string{
		"nvidia.com/gpu.product":          "NVIDIA-L4",
		"nvidia.com/gpu.count":            "1",
		"nvidia.com/gpu.memory":           "23034",
		"nvidia.com/gpu.sharing-strategy": "time-slicing",
		"nvidia.com/gpu.replicas":         "4",
	}
	other := maps.Clone(base)
	other["nvidia.com/mig.capable"] = "true"

	inventory := maasGPUInventory([]maasSearchNode{
		{name: "node-a", labels: base},
		{name: "node-b", labels: other},
	})

	require.Len(t, inventory.GetConfigurations(), 1)
	require.Equal(t, int32(2), inventory.GetConfigurations()[0].GetNodeCount())
}

func maasSearchRoute(service, name, host string) *unstructured.Unstructured {
	route := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "route.openshift.io/v1",
		"kind":       "Route",
		"metadata": map[string]any{
			"name": name, "namespace": maasSearchNamespace,
		},
		"spec": map[string]any{
			"host": host,
			"to":   map[string]any{"kind": "Service", "name": service},
			"tls":  map[string]any{"termination": "reencrypt"},
		},
		"status": map[string]any{"ingress": []any{map[string]any{
			"host":       host,
			"routerName": "default",
			"conditions": []any{map[string]any{"type": "Admitted", "status": "True"}},
		}}},
	}}
	return route
}

func maasSearchRemote(objects ...runtime.Object) *dynamicfake.FakeDynamicClient {
	return maasSearchRemoteWithNamespaceOwnership("Strict", objects...)
}

func maasSearchRemoteWithNamespaceOwnership(ownership string, objects ...runtime.Object) *dynamicfake.FakeDynamicClient {
	ingressController := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "operator.openshift.io/v1",
		"kind":       "IngressController",
		"metadata":   map[string]any{"name": "default", "namespace": maasIngressControllerNamespace},
		"spec": map[string]any{"routeAdmission": map[string]any{
			"namespaceOwnership": ownership,
		}},
	}}
	return dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), append([]runtime.Object{ingressController}, objects...)...)
}

func maasSearchRouteWithoutTLS(service, name, host string) *unstructured.Unstructured {
	route := maasSearchRoute(service, name, host)
	unstructured.RemoveNestedField(route.Object, "spec", "tls")
	return route
}

func TestNewMaaSSearchClientIsOptionalAndRequiresHTTPS(t *testing.T) {
	client, err := newMaaSSearchClient("", nil)
	require.NoError(t, err)
	require.Nil(t, client)

	_, err = newMaaSSearchClient("http://search.example/graphql", &rest.Config{Host: "https://hub.example"})
	require.ErrorContains(t, err, "ACM Search endpoint must be an https URL")
}

func TestNewMaaSSearchClientVerifiesTLSForInsecureHubConfig(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writeMaaSSearchResponse(t, writer, request, []byte(`{"data":{"searchResult":[{"items":[]}]}}`))
	}))
	defer server.Close()
	caFile := filepath.Join(t.TempDir(), "service-ca.crt")
	require.NoError(t, os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{
		Type: "CERTIFICATE", Bytes: server.Certificate().Raw,
	}), 0o600))

	client, err := newMaaSSearchClientWithCA(server.URL, &rest.Config{
		Host: server.URL, TLSClientConfig: rest.TLSClientConfig{Insecure: true, ServerName: "hub.example"},
	}, caFile)
	require.NoError(t, err)
	require.NotNil(t, client)
	require.NotSame(t, http.DefaultClient, client.http)
	require.Equal(t, 15*time.Second, client.http.Timeout)
	require.NotNil(t, client.http.CheckRedirect)
	_, err = maasSearchGPUs(context.Background(), client, "hub-cluster", "cluster-identity")
	require.NoError(t, err, "the Search service CA must permit verified access")
}

func TestNewMaaSSearchClientCombinesSystemAndHubCAs(t *testing.T) {
	var requests atomic.Int32
	searchServer := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		writeMaaSSearchResponse(t, writer, request, []byte(`{"data":{"searchResult":[{"items":[]}]}}`))
	}))
	defer searchServer.Close()
	hubTLSCertificate, hubCertificate := newMaaSTestTLSCertificate(t)
	hubServer := httptest.NewUnstartedServer(http.NotFoundHandler())
	hubServer.TLS = &tls.Config{Certificates: []tls.Certificate{hubTLSCertificate}}
	hubServer.StartTLS()
	defer hubServer.Close()

	previousSystemCertPool := maasSearchSystemCertPool
	t.Cleanup(func() { maasSearchSystemCertPool = previousSystemCertPool })
	hubCA := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: hubCertificate.Raw})
	maasSearchSystemCertPool = func() (*x509.CertPool, error) { return x509.NewCertPool(), nil }
	client, err := newMaaSSearchClientWithCA(searchServer.URL, &rest.Config{
		Host: hubServer.URL, TLSClientConfig: rest.TLSClientConfig{CAData: hubCA},
	}, "")
	require.NoError(t, err)
	_, err = maasSearchGPUs(t.Context(), client, "hub-cluster", "cluster-identity")
	require.Error(t, err, "the Search server certificate is distinct from the Hub CA")
	require.Zero(t, requests.Load(), "the Hub CA alone must not trust the Search endpoint")

	maasSearchSystemCertPool = func() (*x509.CertPool, error) {
		pool := x509.NewCertPool()
		pool.AddCert(searchServer.Certificate())
		return pool, nil
	}
	client, err = newMaaSSearchClientWithCA(searchServer.URL, &rest.Config{
		Host: hubServer.URL, TLSClientConfig: rest.TLSClientConfig{CAData: hubCA},
	}, "")
	require.NoError(t, err)
	_, err = maasSearchGPUs(t.Context(), client, "hub-cluster", "cluster-identity")
	require.NoError(t, err, "Search Route trust must include system roots as well as the Hub API CA")
	require.EqualValues(t, 1, requests.Load())
}

func newMaaSTestTLSCertificate(t *testing.T) (tls.Certificate, *x509.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "different-hub-certificate"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA:                  true,
		BasicConstraintsValid: true,
		DNSNames:              []string{"localhost"},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	certificate, err := tls.X509KeyPair(
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}),
	)
	require.NoError(t, err)
	parsed, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	return certificate, parsed
}

func TestNewMaaSSearchClientDoesNotSendHubTokenToUntrustedSearchTLS(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		requests.Add(1)
	}))
	defer server.Close()
	client, err := newMaaSSearchClientWithCA(server.URL, &rest.Config{
		Host: server.URL, BearerToken: "hub-token", TLSClientConfig: rest.TLSClientConfig{Insecure: true},
	}, "")
	require.NoError(t, err)
	require.NotNil(t, client)
	_, err = maasSearchGPUs(context.Background(), client, "hub-cluster", "cluster-identity")
	require.Error(t, err)
	require.Zero(t, requests.Load(), "TLS verification must fail before the Hub token reaches the endpoint")
}

func TestNewMaaSSearchClientUsesPrivateTransportForBearerAuth(t *testing.T) {
	defaultTransport := http.DefaultTransport.(*http.Transport)
	defaultTLSConfig := defaultTransport.Clone().TLSClientConfig
	client, err := newMaaSSearchClientWithCA("https://search.example/graphql", &rest.Config{
		Host: "https://hub.example", BearerToken: "hub-token",
	}, "")
	require.NoError(t, err)
	require.NotNil(t, client)
	require.NotSame(t, defaultTransport, client.http.Transport)
	require.Equal(t, defaultTLSConfig, defaultTransport.TLSClientConfig,
		"adding Search roots must not mutate the process-wide default transport")
}

func TestMaaSSearchTrustIDChangesWhenServiceCABundleChanges(t *testing.T) {
	_, firstCA := newMaaSTestTLSCertificate(t)
	_, secondCA := newMaaSTestTLSCertificate(t)
	caFile := filepath.Join(t.TempDir(), "service-ca.crt")
	writeCA := func(certificate *x509.Certificate) {
		t.Helper()
		data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate.Raw})
		require.NoError(t, os.WriteFile(caFile, data, 0o600))
	}
	config := &rest.Config{Host: "https://hub.example"}
	writeCA(firstCA)
	first, err := newMaaSSearchClientWithCA("https://search.example/graphql", config, caFile)
	require.NoError(t, err)
	writeCA(secondCA)
	second, err := newMaaSSearchClientWithCA("https://search.example/graphql", config, caFile)
	require.NoError(t, err)
	require.NotEqual(t, first.SearchTrustID(), second.SearchTrustID(),
		"a changed CA certificate must invalidate the existing Search transport")
	writeCA(secondCA)
	third, err := newMaaSSearchClientWithCA("https://search.example/graphql", config, caFile)
	require.NoError(t, err)
	require.Equal(t, second.SearchTrustID(), third.SearchTrustID(), "unchanged trust may reuse the existing client")
}

func TestMaaSGPUCachePrunesEntriesAfterTheyCanNoLongerBeUsed(t *testing.T) {
	now := time.Now()
	client := &maasSearchClient{
		cache: make(map[maasGPUCacheKey]maasGPUCacheEntry),
		now:   func() time.Time { return now },
	}
	client.cache[maasGPUCacheKey{cluster: "old-empty", identity: "id"}] = maasGPUCacheEntry{
		fetched: now.Add(-maasGPUCacheTTL),
	}
	client.cache[maasGPUCacheKey{cluster: "old-inventory", identity: "id"}] = maasGPUCacheEntry{
		fetched: now.Add(-maasGPUCacheTTL), answered: now.Add(-maasGPUCacheMaxStale),
		value: privatev1.MaasGPUInventory_builder{Total: 1}.Build(),
	}
	client.cache[maasGPUCacheKey{cluster: "recent", identity: "id"}] = maasGPUCacheEntry{
		fetched: now.Add(-time.Second), answered: now.Add(-time.Second),
		value: privatev1.MaasGPUInventory_builder{Total: 2}.Build(),
	}
	client.cache[maasGPUCacheKey{cluster: "recent-failure", identity: "id"}] = maasGPUCacheEntry{
		fetched: now.Add(-time.Second), answered: now.Add(-maasGPUCacheMaxStale - time.Second),
		value: privatev1.MaasGPUInventory_builder{Total: 3}.Build(), err: errors.New("Search unavailable"),
	}

	client.CachedGPUs("recent", "id")
	require.Len(t, client.cache, 2, "a recent failure entry must preserve its retry backoff after stale inventory expires")
	require.Contains(t, client.cache, maasGPUCacheKey{cluster: "recent", identity: "id"})
	require.Contains(t, client.cache, maasGPUCacheKey{cluster: "recent-failure", identity: "id"})
}

func TestMaaSGPUCacheRefreshAfterTracksCacheExpiry(t *testing.T) {
	now := time.Now()
	client := &maasSearchClient{
		cache: make(map[maasGPUCacheKey]maasGPUCacheEntry),
		now:   func() time.Time { return now },
	}
	key := maasGPUCacheKey{cluster: "spoke", identity: "identity"}
	client.cache[key] = maasGPUCacheEntry{fetched: now.Add(-20 * time.Second), err: errors.New("Search unavailable")}
	require.Equal(t, maasGPUCacheTTL-20*time.Second, client.RefreshAfter(key.cluster, key.identity))
	client.cache[key] = maasGPUCacheEntry{
		fetched: now.Add(-maasGPUCacheTTL), answered: now.Add(-time.Minute),
		value: privatev1.MaasGPUInventory_builder{Total: 1}.Build(), err: errors.New("Search unavailable"),
	}
	staleAfter, hasStale := client.StaleAfter(key.cluster, key.identity)
	require.True(t, hasStale)
	require.Equal(t, maasGPUCacheMaxStale-time.Minute, staleAfter,
		"the next reconciliation is scheduled for the original answer's expiry")

	now = now.Add(maasGPUCacheTTL)
	require.Zero(t, client.RefreshAfter(key.cluster, key.identity), "an expired failure can be queried immediately")

	client.CacheGPUs("empty", "identity", nil, time.Time{})
	require.Equal(t, maasGPUCacheTTL, client.RefreshAfter("empty", "identity"),
		"a successful empty result also schedules a refresh at cache expiry")
}

func TestMaaSSearchClientRequestsGPUInventoryInOneBoundedQuery(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var query maasSearchRequest
		if err := json.NewDecoder(request.Body).Decode(&query); err != nil {
			t.Errorf("decode Search request: %v", err)
			writer.WriteHeader(http.StatusBadRequest)
			return
		}
		requests.Add(1)
		if len(query.Variables.Input) != 1 || query.Variables.Input[0].Limit != -1 {
			t.Errorf("Search input = %#v, want one input with limit -1", query.Variables.Input)
			writer.WriteHeader(http.StatusBadRequest)
			return
		}
		padding := strings.Repeat("x", 16<<20+1)
		body, err := json.Marshal(map[string]any{"data": map[string]any{
			"searchResult": []any{map[string]any{"items": []map[string]string{
				{"cluster": "hub-cluster", "name": "node-b", "label": "nvidia.com/gpu.count=1", "condition": "Ready=True", "padding": padding},
				{"cluster": "other-cluster", "name": "ignored", "label": "nvidia.com/gpu.count=1", "condition": "Ready=True"},
				{"cluster": "hub-cluster", "name": "node-a", "label": "nvidia.com/gpu.count=2", "condition": "Ready=False"},
			}}},
		}})
		if err != nil {
			t.Errorf("marshal Search response: %v", err)
			return
		}
		writeMaaSSearchResponse(t, writer, request, body)
	}))
	defer server.Close()
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	client, err := newMaaSSearchClientWithCA(server.URL, &rest.Config{
		Host: server.URL, TLSClientConfig: rest.TLSClientConfig{CAData: certificate},
	}, "")
	require.NoError(t, err)

	inventory, err := maasSearchGPUs(t.Context(), client, "hub-cluster", "identity")
	require.NoError(t, err)
	require.EqualValues(t, 1, requests.Load())
	require.Equal(t, int32(2), inventory.GetNodeCount())
	require.Equal(t, "node-a", inventory.GetNodes()[0].GetName())
	require.Equal(t, "node-b", inventory.GetNodes()[1].GetName())
}

func TestMaaSGPUCacheFreshResultRequiresRecentSuccess(t *testing.T) {
	now := time.Now()
	client := &maasSearchClient{cache: make(map[maasGPUCacheKey]maasGPUCacheEntry), now: func() time.Time { return now }}
	require.False(t, client.HasFreshResult("missing", "identity"))
	client.CacheGPUs("empty", "identity", nil, time.Time{})
	require.True(t, client.HasFreshResult("empty", "identity"), "a successful empty result is still fresh")
	client.cache[maasGPUCacheKey{cluster: "failed", identity: "identity"}] = maasGPUCacheEntry{
		fetched: now, err: errors.New("Search unavailable"),
	}
	require.False(t, client.HasFreshResult("failed", "identity"), "a recent failed query is not a successful cache result")
	client.cache[maasGPUCacheKey{cluster: "stale", identity: "identity"}] = maasGPUCacheEntry{fetched: now.Add(-maasGPUCacheTTL)}
	require.False(t, client.HasFreshResult("stale", "identity"))
}

func TestMaaSSearchErrorsDoNotExposeEndpoint(t *testing.T) {
	const endpoint = "https://private-search.example/searchapi/graphql"
	client := &maasSearchClient{
		url: endpoint,
		http: &http.Client{Transport: maaSRoundTripperFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("dial tcp private-search.example:443: connection refused")
		})},
	}
	_, err := client.queryNodes(t.Context(), "hub-cluster")
	require.Error(t, err)
	require.Contains(t, err.Error(), "connection refused")
	require.NotContains(t, err.Error(), "private-search.example")
	require.NotContains(t, err.Error(), endpoint)
}

func TestMaaSSearchTimeoutErrorsDoNotExposeEndpoint(t *testing.T) {
	const endpoint = "https://private-search.example/searchapi/graphql"
	client := &maasSearchClient{
		url: endpoint,
		http: &http.Client{Transport: maaSRoundTripperFunc(func(*http.Request) (*http.Response, error) {
			return nil, context.DeadlineExceeded
		})},
	}
	_, err := client.queryNodes(t.Context(), "hub-cluster")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.NotContains(t, err.Error(), "private-search.example")
	require.NotContains(t, err.Error(), endpoint)
}

func TestMaaSSearchWrappedTimeoutErrorRedactsEndpointHost(t *testing.T) {
	const endpoint = "https://private-search.example:4010/searchapi/graphql"
	requestErr := &url.Error{
		Op: "Get", URL: endpoint,
		Err: errors.Join(context.DeadlineExceeded, errors.New("dial private-search.example:4010 timed out")),
	}

	err := sanitizeMaaSSearchError(requestErr, endpoint)

	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.NotContains(t, err.Error(), "private-search.example")
	require.NotContains(t, err.Error(), endpoint)
	require.Contains(t, err.Error(), "<Search host>")
}

func TestMaaSSearchReportsResponseBodyCloseFailure(t *testing.T) {
	const endpoint = "https://search.example/searchapi/graphql"
	closeErr := errors.New("body close failed")
	client := &maasSearchClient{
		url: endpoint,
		http: &http.Client{Transport: maaSRoundTripperFunc(func(request *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header),
				Body:    maaSReadCloser{Reader: strings.NewReader(`{"data":{"searchResult":[{"items":[]}]}}`), closeErr: closeErr},
				Request: request,
			}, nil
		})},
	}
	_, err := client.queryNodes(t.Context(), "hub-cluster")
	require.ErrorIs(t, err, closeErr)
}

func TestMaaSSearchClientUsesHubCredentialsAndMapsGPUInventory(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		if got := request.Header.Get("Authorization"); got != "Bearer hub-token" {
			t.Errorf("Authorization = %q, want hub token", got)
			writer.WriteHeader(http.StatusUnauthorized)
			return
		}
		var body struct {
			Query     string `json:"query"`
			Variables struct {
				Input []struct {
					Filters []struct {
						Property string   `json:"property"`
						Values   []string `json:"values"`
					} `json:"filters"`
					Limit int `json:"limit"`
				} `json:"input"`
			} `json:"variables"`
		}
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Errorf("decode request body: %v", err)
			writer.WriteHeader(http.StatusBadRequest)
			return
		}
		if !strings.Contains(body.Query, "search(input: $input)") || len(body.Variables.Input) != 1 {
			t.Errorf("unexpected Search query or variables: %#v", body)
			writer.WriteHeader(http.StatusBadRequest)
			return
		}
		filters := body.Variables.Input[0].Filters
		clusterFilter := struct {
			Property string   `json:"property"`
			Values   []string `json:"values"`
		}{Property: "cluster", Values: []string{"hub-cluster"}}
		foundCluster := false
		for _, filter := range filters {
			if filter.Property == clusterFilter.Property && strings.Join(filter.Values, ",") == strings.Join(clusterFilter.Values, ",") {
				foundCluster = true
			}
		}
		if !foundCluster {
			t.Errorf("cluster filter missing: %#v", filters)
			writer.WriteHeader(http.StatusBadRequest)
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		writeMaaSSearchResponse(t, writer, request, []byte(`{"data":{"searchResult":[{"items":[{"cluster":"hub-cluster","name":"node-a","label":"nvidia.com/gpu.product=NVIDIA-L4;nvidia.com/gpu.count=2;nvidia.com/gpu.memory=23034;nvidia.com/gpu.compute.major=8;nvidia.com/gpu.compute.minor=9;nvidia.com/cuda.driver.major=550;nvidia.com/cuda.driver.minor=90;nvidia.com/cuda.driver.rev=7;nvidia.com/cuda.runtime.major=12;nvidia.com/cuda.runtime.minor=4;nvidia.com/gpu.replicas=1;node.kubernetes.io/instance-type=gpu.large","condition":"Ready=True"},{"cluster":"other-cluster","name":"node-b","label":"nvidia.com/gpu.count=1","condition":"Ready=True"}]}]}}`))
	}))
	defer server.Close()

	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	_, err := x509.ParseCertificate(server.Certificate().Raw)
	require.NoError(t, err)
	client, err := newMaaSSearchClientWithCA(server.URL, &rest.Config{
		Host:            server.URL,
		BearerToken:     "hub-token",
		TLSClientConfig: rest.TLSClientConfig{CAData: certificate},
	}, "")
	require.NoError(t, err)
	client.now = func() time.Time { return time.Unix(0, 0) }

	inventory, err := maasSearchGPUs(context.Background(), client, "hub-cluster", "cluster-identity")
	require.NoError(t, err)
	require.Equal(t, int32(2), inventory.GetTotal())
	require.Equal(t, int32(1), inventory.GetNodeCount())
	require.Len(t, inventory.GetNodes(), 1)
	node := inventory.GetNodes()[0]
	require.Equal(t, "node-a", node.GetName())
	require.Equal(t, "NVIDIA-L4", node.GetProduct())
	require.Equal(t, int32(2), node.GetCount())
	require.Equal(t, int64(23034), node.GetMemoryMib())
	require.Equal(t, "8.9", node.GetComputeCapability())
	require.Equal(t, "550.90.7", node.GetDriverVersion())
	require.Equal(t, "12.4", node.GetCudaRuntimeVersion())
	require.Equal(t, "gpu.large", node.GetInstanceType())
	require.True(t, node.GetReady())
	require.Len(t, inventory.GetConfigurations(), 1)
	require.Equal(t, int32(1), inventory.GetConfigurations()[0].GetNodeCount())

	// A fresh cached result is reused without making another request and is
	// returned as a deep copy, not as a mutable view into the cache.
	node.SetName("mutated")
	cached, err := maasSearchGPUs(context.Background(), client, "hub-cluster", "cluster-identity")
	require.NoError(t, err)
	require.EqualValues(t, 1, requests.Load())
	require.Equal(t, "node-a", cached.GetNodes()[0].GetName())
}

func TestMaaSSearchClientKeepsOnlyRecentlyAnsweredInventoryOnFailure(t *testing.T) {
	var statusCode atomic.Int32
	statusCode.Store(http.StatusOK)
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		requestStatus := int(statusCode.Load())
		writer.WriteHeader(requestStatus)
		if requestStatus == http.StatusOK {
			writeMaaSSearchResponse(t, writer, request, []byte(`{"data":{"searchResult":[{"items":[{"cluster":"hub-cluster","name":"node-a","label":"nvidia.com/gpu.count=1","condition":"Ready=True"}]}]}}`))
		}
	}))
	defer server.Close()
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	client, err := newMaaSSearchClientWithCA(server.URL, &rest.Config{Host: server.URL,
		TLSClientConfig: rest.TLSClientConfig{CAData: certificate},
	}, "")
	require.NoError(t, err)
	now := time.Now()
	client.now = func() time.Time { return now }

	attempted, first, answeredAt, err := client.FetchGPUs(context.Background(), "hub-cluster", "cluster-identity")
	require.NoError(t, err)
	require.True(t, attempted)
	require.NotNil(t, first)
	now = now.Add(25 * time.Second) // Simulate the post-query ownership check before caching the response.
	client.CacheGPUs("hub-cluster", "cluster-identity", first, answeredAt)
	statusCode.Store(http.StatusServiceUnavailable)
	now = now.Add(maasGPUCacheTTL)
	attempted, _, _, refreshErr := client.FetchGPUs(context.Background(), "hub-cluster", "cluster-identity")
	require.True(t, attempted)
	require.ErrorContains(t, refreshErr, http.StatusText(http.StatusServiceUnavailable),
		"callers should observe a failed refresh even while the previous answer remains usable")
	stale, err := maasSearchGPUs(context.Background(), client, "hub-cluster", "cluster-identity")
	require.NoError(t, err)
	require.Equal(t, first.GetTotal(), stale.GetTotal())

	now = answeredAt.Add(maasGPUCacheMaxStale - time.Second)
	require.NotNil(t, client.CachedGPUs("hub-cluster", "cluster-identity"),
		"the Search answer remains usable just before its stale limit")
	now = answeredAt.Add(maasGPUCacheMaxStale)
	_, err = maasSearchGPUs(context.Background(), client, "hub-cluster", "cluster-identity")
	require.ErrorContains(t, err, http.StatusText(http.StatusServiceUnavailable))
	requestsAfterExpiry := requests.Load()
	now = now.Add(time.Second)
	_, err = maasSearchGPUs(context.Background(), client, "hub-cluster", "cluster-identity")
	require.ErrorContains(t, err, http.StatusText(http.StatusServiceUnavailable))
	require.Equal(t, requestsAfterExpiry, requests.Load(), "a failed query should be retried only after the cache backoff")
}

func TestMaaSSearchClientCachesInitialFailureAsFailure(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		writer.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	client, err := newMaaSSearchClientWithCA(server.URL, &rest.Config{
		Host: server.URL, TLSClientConfig: rest.TLSClientConfig{CAData: certificate},
	}, "")
	require.NoError(t, err)
	client.now = func() time.Time { return time.Unix(0, 0) }

	_, err = maasSearchGPUs(context.Background(), client, "hub-cluster", "cluster-identity")
	require.ErrorContains(t, err, http.StatusText(http.StatusServiceUnavailable))
	_, err = maasSearchGPUs(context.Background(), client, "hub-cluster", "cluster-identity")
	require.ErrorContains(t, err, http.StatusText(http.StatusServiceUnavailable))
	require.EqualValues(t, 1, requests.Load(), "the cached failure must remain an error without another query")
}

func TestMaaSSearchClientRequiresSearchResultButAcceptsEmptyResults(t *testing.T) {
	for _, test := range []struct {
		name      string
		body      string
		wantError string
	}{
		{name: "missing result", body: `{"data":{}}`, wantError: "omitted searchResult"},
		{name: "missing items", body: `{"data":{"searchResult":[{}]}}`, wantError: "omitted items"},
		{name: "explicitly empty result", body: `{"data":{"searchResult":[]}}`},
		{name: "explicitly empty items", body: `{"data":{"searchResult":[{"items":[]}]}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writeMaaSSearchResponse(t, writer, request, []byte(test.body))
			}))
			defer server.Close()
			certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
			client, err := newMaaSSearchClientWithCA(server.URL, &rest.Config{
				Host: server.URL, TLSClientConfig: rest.TLSClientConfig{CAData: certificate},
			}, "")
			require.NoError(t, err)

			inventory, err := maasSearchGPUs(t.Context(), client, "hub-cluster", "identity")
			if test.wantError != "" {
				require.ErrorContains(t, err, test.wantError)
				require.Nil(t, inventory)
				return
			}
			require.NoError(t, err)
			require.Nil(t, inventory, "an explicit empty result clears the inventory")
		})
	}
}

func TestMaaSSearchClientCacheIsScopedToClusterIdentity(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		writeMaaSSearchResponse(t, writer, request, []byte(`{"data":{"searchResult":[{"items":[{"cluster":"hub-cluster","name":"node-a","label":"nvidia.com/gpu.count=1","condition":"Ready=True"}]}]}}`))
	}))
	defer server.Close()
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	client, err := newMaaSSearchClientWithCA(server.URL, &rest.Config{
		Host: server.URL, TLSClientConfig: rest.TLSClientConfig{CAData: ca},
	}, "")
	require.NoError(t, err)
	client.now = func() time.Time { return time.Unix(0, 0) }

	_, err = maasSearchGPUs(t.Context(), client, "hub-cluster", "identity-a")
	require.NoError(t, err)
	_, err = maasSearchGPUs(t.Context(), client, "hub-cluster", "identity-b")
	require.NoError(t, err)
	_, err = maasSearchGPUs(t.Context(), client, "hub-cluster", "identity-a")
	require.NoError(t, err)
	require.EqualValues(t, 2, requests.Load(), "a replacement identity must query Search instead of reusing the old cluster's inventory")
}

func TestMaaSSearchClientDoesNotCacheCallerCancellation(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		writeMaaSSearchResponse(t, writer, request, []byte(`{"data":{"searchResult":[{"items":[]}]}}`))
	}))
	defer server.Close()
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	client, err := newMaaSSearchClientWithCA(server.URL, &rest.Config{
		Host: server.URL, TLSClientConfig: rest.TLSClientConfig{CAData: ca},
	}, "")
	require.NoError(t, err)
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = maasSearchGPUs(canceled, client, "hub-cluster", "identity-a")
	require.ErrorIs(t, err, context.Canceled)
	_, err = maasSearchGPUs(t.Context(), client, "hub-cluster", "identity-a")
	require.NoError(t, err)
	require.EqualValues(t, 1, requests.Load(), "the live retry must perform a new query")
}

func TestMaaSSearchClientDoesNotReturnInventoryExpiredDuringFailedRefresh(t *testing.T) {
	var requests atomic.Int32
	refreshStarted := make(chan struct{}, 1)
	release := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if requests.Add(1) == 1 {
			writeMaaSSearchResponse(t, writer, request, []byte(`{"data":{"searchResult":[{"items":[{"cluster":"hub-cluster","name":"node-a","label":"nvidia.com/gpu.count=1","condition":"Ready=True"}]}]}}`))
			return
		}
		refreshStarted <- struct{}{}
		select {
		case <-release:
		case <-request.Context().Done():
			return
		}
		writer.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	client, err := newMaaSSearchClientWithCA(server.URL, &rest.Config{
		Host: server.URL, TLSClientConfig: rest.TLSClientConfig{CAData: certificate},
	}, "")
	require.NoError(t, err)
	base := time.Now()
	var fakeNow atomic.Int64
	fakeNow.Store(base.UnixNano())
	client.now = func() time.Time { return time.Unix(0, fakeNow.Load()) }

	_, err = maasSearchGPUs(t.Context(), client, "hub-cluster", "cluster-identity")
	require.NoError(t, err)
	fakeNow.Store(base.Add(maasGPUCacheTTL).UnixNano())
	type queryResult struct {
		inventory *privatev1.MaasGPUInventory
		err       error
	}
	result := make(chan queryResult, 1)
	go func() {
		inventory, err := maasSearchGPUs(t.Context(), client, "hub-cluster", "cluster-identity")
		result <- queryResult{inventory: inventory, err: err}
	}()
	select {
	case <-refreshStarted:
	case <-time.After(maasTestWatchdog(t)):
		t.Fatal("Search refresh did not start")
	}
	fakeNow.Store(base.Add(maasGPUCacheMaxStale + time.Second).UnixNano())
	close(release)
	select {
	case result := <-result:
		require.ErrorContains(t, result.err, http.StatusText(http.StatusServiceUnavailable))
		require.Nil(t, result.inventory, "expired GPU inventory must not be returned alongside the refresh error")
	case <-time.After(maasTestWatchdog(t)):
		t.Fatal("Search refresh did not finish")
	}
	_, err = maasSearchGPUs(t.Context(), client, "hub-cluster", "cluster-identity")
	require.ErrorContains(t, err, http.StatusText(http.StatusServiceUnavailable))
	require.EqualValues(t, 2, requests.Load(), "a recent failure entry must enforce the retry backoff")
}
