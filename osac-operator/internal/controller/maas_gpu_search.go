/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package controller

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	neturl "net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const (
	maasSearchNamespace          = "open-cluster-management"
	maasSearchServiceName        = "search-search-api"
	maasSearchBackendKind        = "Service"
	maasSearchGraphQLPath        = "/searchapi/graphql"
	maasGPUCacheTTL              = time.Minute
	maasGPUCacheMaxStale         = 5 * time.Minute
	maasGPUQueryTimeout          = 10 * time.Second
	maasGPUQueryMaxResponseBytes = 64 << 20
	maasSearchKindProperty       = "kind"
	maasSearchRouteAdmitted      = "Admitted"
	maasSearchServiceCAPath      = "/var/run/secrets/kubernetes.io/serviceaccount/service-ca.crt"
)

var maasSearchRouteGVR = schema.GroupVersionResource{Group: "route.openshift.io", Version: "v1", Resource: "routes"}
var maasIngressControllerGVR = schema.GroupVersionResource{Group: "operator.openshift.io", Version: "v1", Resource: "ingresscontrollers"}

const maasIngressControllerNamespace = "openshift-ingress-operator"

var maasSearchSystemCertPool = x509.SystemCertPool

var maasGPULabelKeys = []string{
	"nvidia.com/gpu.product", "nvidia.com/gpu.count", "nvidia.com/gpu.memory", "nvidia.com/gpu.family",
	"nvidia.com/gpu.compute.major", "nvidia.com/gpu.compute.minor", "nvidia.com/cuda.driver-version.full",
	"nvidia.com/cuda.driver.major", "nvidia.com/cuda.driver.minor", "nvidia.com/cuda.driver.rev",
	"nvidia.com/cuda.runtime-version.full", "nvidia.com/cuda.runtime.major", "nvidia.com/cuda.runtime.minor",
	"nvidia.com/gpu.sharing-strategy", "nvidia.com/gpu.replicas",
	"nvidia.com/mig.strategy", "nvidia.com/gpu.machine", "node.kubernetes.io/instance-type",
}

type maasGPUSearch interface {
	CachedGPUs(string, string) *privatev1.MaasGPUInventory
	HasFreshResult(string, string) bool
	FetchGPUs(context.Context, string, string) (bool, *privatev1.MaasGPUInventory, time.Time, error)
	CacheGPUs(string, string, *privatev1.MaasGPUInventory, time.Time)
	RefreshAfter(string, string) time.Duration
	StaleAfter(string, string) (time.Duration, bool)
	SearchTrustID() [sha256.Size]byte
}

type maaSSearchRouteConflictError struct {
	name, namespace, path string
}

func (e *maaSSearchRouteConflictError) Error() string {
	return "ACM Search Route conflicts with a Route that can serve non-Search content"
}

func maaSSearchRouteConflictLogFields(err error) []any {
	var conflict *maaSSearchRouteConflictError
	if !errors.As(err, &conflict) {
		return nil
	}
	return []any{"route", conflict.name, "namespace", conflict.namespace, "path", conflict.path}
}

type maaSSanitizedError struct {
	message string
	cause   error
}

func (e maaSSanitizedError) Error() string { return e.message }

func (e maaSSanitizedError) Unwrap() error { return e.cause }

type maasGPUCacheKey struct {
	cluster  string
	identity string
}

type maasSearchClient struct {
	url      string
	http     *http.Client
	mu       sync.Mutex
	querySem chan struct{}
	cache    map[maasGPUCacheKey]maasGPUCacheEntry
	now      func() time.Time
	trustID  [sha256.Size]byte
}

type maasGPUCacheEntry struct {
	fetched  time.Time
	answered time.Time
	value    *privatev1.MaasGPUInventory
	err      error
}

func discoverMaaSSearchEndpoint(ctx context.Context, remote dynamic.Interface) (string, error) {
	routes, err := remote.Resource(maasSearchRouteGVR).Namespace(maasSearchNamespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return "", nil
		}
		return "", fmt.Errorf("list ACM Search Routes: %w", err)
	}
	type candidate struct {
		route *unstructured.Unstructured
		host  string
	}
	var matching []candidate
	var ownershipErr error
	for i := range routes.Items {
		route := &routes.Items[i]
		routePath, pathFound, err := unstructured.NestedString(route.Object, "spec", "path")
		if err != nil {
			return "", fmt.Errorf("read Route %q path: %w", route.GetName(), err)
		}
		if pathFound && !routePathAllowsMaaSSearch(routePath) {
			continue
		}
		tls, found, err := unstructured.NestedMap(route.Object, "spec", "tls")
		if err != nil {
			return "", fmt.Errorf("read Route %q TLS configuration: %w", route.GetName(), err)
		}
		if !found || len(tls) == 0 {
			continue
		}
		termination, _ := tls["termination"].(string)
		if termination != "reencrypt" && termination != "passthrough" {
			continue
		}
		safeBackends, err := maasSearchRouteHasOnlySearchBackends(route)
		if err != nil {
			return "", fmt.Errorf("read Route %q alternate backends: %w", route.GetName(), err)
		}
		if !safeBackends {
			continue
		}
		hosts, err := maasSearchRouteHosts(route)
		if err != nil {
			return "", fmt.Errorf("read Route %q host: %w", route.GetName(), err)
		}
		for _, host := range hosts {
			routers, err := maasSearchRouteAdmittedRouters(route, host)
			if err != nil {
				return "", fmt.Errorf("read Route %q admission status: %w", route.GetName(), err)
			}
			if len(routers) == 0 {
				continue
			}
			if err := validateMaaSSearchRouteNamespaceOwnership(ctx, remote, routers); err != nil {
				if ownershipErr == nil {
					ownershipErr = fmt.Errorf("validate Route %q router ownership: %w", route.GetName(), err)
				}
				continue
			}
			matching = append(matching, candidate{route: route, host: host})
		}
	}
	if len(matching) == 0 {
		if ownershipErr != nil {
			return "", ownershipErr
		}
		return "", nil
	}
	sort.Slice(matching, func(i, j int) bool {
		iPreferred := matching[i].route.GetName() == maasSearchServiceName
		jPreferred := matching[j].route.GetName() == maasSearchServiceName
		if iPreferred != jPreferred {
			return iPreferred
		}
		if matching[i].route.GetName() != matching[j].route.GetName() {
			return matching[i].route.GetName() < matching[j].route.GetName()
		}
		return matching[i].host < matching[j].host
	})
	var conflictingRoute *unstructured.Unstructured
	for _, candidate := range matching {
		conflict, err := maasSearchRouteHasConflictingHostPath(routes.Items, candidate.route, candidate.host)
		if err != nil {
			return "", err
		}
		if conflict {
			conflictingRoute = candidate.route
			continue
		}
		return (&neturl.URL{Scheme: httpsScheme, Host: candidate.host, Path: maasSearchGraphQLPath}).String(), nil
	}
	if conflictingRoute != nil {
		return "", &maaSSearchRouteConflictError{
			name: conflictingRoute.GetName(), namespace: conflictingRoute.GetNamespace(), path: maasSearchGraphQLPath,
		}
	}
	return "", nil
}

func maasSearchRouteHosts(route *unstructured.Unstructured) ([]string, error) {
	host, found, err := unstructured.NestedString(route.Object, "spec", "host")
	if err != nil {
		return nil, err
	}
	if found && host != "" {
		return []string{host}, nil
	}
	subdomain, found, err := unstructured.NestedString(route.Object, "spec", "subdomain")
	if err != nil || !found || subdomain == "" {
		return nil, err
	}
	ingresses, found, err := unstructured.NestedSlice(route.Object, "status", "ingress")
	if err != nil || !found {
		return nil, err
	}
	var hosts []string
	for _, raw := range ingresses {
		ingress, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		ingressHost, _ := ingress["host"].(string)
		if ingressHost == "" {
			continue
		}
		conditions, _ := ingress["conditions"].([]any)
		for _, rawCondition := range conditions {
			condition, ok := rawCondition.(map[string]any)
			if ok && condition["type"] == maasSearchRouteAdmitted && condition["status"] == workloadClusterStatusTrue {
				if !slices.Contains(hosts, ingressHost) {
					hosts = append(hosts, ingressHost)
				}
				break
			}
		}
	}
	sort.Strings(hosts)
	return hosts, nil
}

func validateMaaSSearchRouteNamespaceOwnership(
	ctx context.Context, remote dynamic.Interface, routers []string,
) error {
	for _, router := range routers {
		ingress, err := remote.Resource(maasIngressControllerGVR).Namespace(maasIngressControllerNamespace).Get(
			ctx, router, metav1.GetOptions{},
		)
		if apierrors.IsNotFound(err) {
			return fmt.Errorf("serving IngressController %q is unavailable; refusing to send Hub credentials to Search", router)
		}
		if err != nil {
			return fmt.Errorf("get serving IngressController %q before GPU Search: %w", router, err)
		}
		ownership, found, err := unstructured.NestedString(ingress.Object, "spec", "routeAdmission", "namespaceOwnership")
		if err != nil {
			return fmt.Errorf("read IngressController %q route namespace ownership: %w", router, err)
		}
		// OpenShift defaults an omitted namespaceOwnership to Strict.
		if found && ownership != "" && ownership != "Strict" {
			return fmt.Errorf("serving IngressController %q route namespace ownership is %q, not Strict; refusing to send Hub credentials to Search",
				router, ownership)
		}
	}
	return nil
}

func validateMaaSSearchRoute(ctx context.Context, remote dynamic.Interface, expectedEndpoint string) error {
	endpoint, err := discoverMaaSSearchEndpoint(ctx, remote)
	if err != nil {
		return fmt.Errorf("revalidate ACM Search Route before sending Hub credentials: %w", err)
	}
	if endpoint == "" || endpoint != expectedEndpoint {
		return fmt.Errorf("ACM Search Route no longer targets the discovered Search service")
	}
	return nil
}

func maasSearchRouteHasConflictingHostPath(routes []unstructured.Unstructured, selected *unstructured.Unstructured, host string) (bool, error) {
	selectedRouters, err := maasSearchRouteAdmittedRouters(selected, host)
	if err != nil {
		return false, fmt.Errorf("read selected Route %q admission status: %w", selected.GetName(), err)
	}
	selectedPath, found, err := unstructured.NestedString(selected.Object, "spec", "path")
	if err != nil {
		return false, fmt.Errorf("read selected Route %q path: %w", selected.GetName(), err)
	}
	if !found || selectedPath == "" {
		selectedPath = "/"
	}
	for i := range routes {
		route := &routes[i]
		if route.GetName() == selected.GetName() {
			continue
		}
		routePath, found, err := unstructured.NestedString(route.Object, "spec", "path")
		if err != nil {
			return false, fmt.Errorf("read Route %q path: %w", route.GetName(), err)
		}
		if found && !routePathAllowsMaaSSearch(routePath) {
			continue
		}
		tls, found, err := unstructured.NestedMap(route.Object, "spec", "tls")
		if err != nil {
			return false, fmt.Errorf("read Route %q TLS configuration: %w", route.GetName(), err)
		}
		if !found || len(tls) == 0 {
			continue
		}
		routers, err := maasSearchRouteAdmittedRouters(route, host)
		if err != nil {
			return false, fmt.Errorf("read Route %q admission status: %w", route.GetName(), err)
		}
		if len(routers) == 0 {
			continue
		}
		sharedRouter := false
		for _, router := range routers {
			if slices.Contains(selectedRouters, router) {
				sharedRouter = true
				break
			}
		}
		if !sharedRouter || routePathSpecificity(routePath) < routePathSpecificity(selectedPath) {
			continue
		}
		searchOnly, err := maasSearchRouteHasOnlySearchBackends(route)
		if err != nil {
			return false, fmt.Errorf("read Route %q backends: %w", route.GetName(), err)
		}
		if !searchOnly {
			return true, nil
		}
	}
	return false, nil
}

func routePathSpecificity(routePath string) int {
	return len(strings.TrimRight(routePath, "/"))
}

func maasSearchRouteAdmittedRouters(route *unstructured.Unstructured, host string) ([]string, error) {
	ingresses, found, err := unstructured.NestedSlice(route.Object, "status", "ingress")
	if err != nil || !found {
		return nil, err
	}
	var routers []string
	for _, raw := range ingresses {
		ingress, ok := raw.(map[string]any)
		if !ok || ingress["host"] != host {
			continue
		}
		conditions, ok := ingress["conditions"].([]any)
		if !ok {
			continue
		}
		for _, rawCondition := range conditions {
			condition, ok := rawCondition.(map[string]any)
			if ok && condition["type"] == maasSearchRouteAdmitted && condition["status"] == workloadClusterStatusTrue {
				router, _ := ingress["routerName"].(string)
				if router == "" {
					return nil, errors.New("admitted Route ingress has no routerName")
				}
				if !slices.Contains(routers, router) {
					routers = append(routers, router)
				}
			}
		}
	}
	return routers, nil
}

func maasSearchRouteHasOnlySearchBackends(route *unstructured.Unstructured) (bool, error) {
	primary, found, err := unstructured.NestedString(route.Object, "spec", "to", "name")
	if err != nil {
		return false, err
	}
	primaryKind, _, err := unstructured.NestedString(route.Object, "spec", "to", "kind")
	if err != nil {
		return false, err
	}
	if primaryKind == "" {
		primaryKind = maasSearchBackendKind
	}
	primaryWeight, weightFound, err := unstructured.NestedInt64(route.Object, "spec", "to", "weight")
	if err != nil {
		return false, err
	}
	if !weightFound {
		primaryWeight = 100
	}
	activeSearchBackend := false
	if primaryWeight != 0 {
		if !found || primaryKind != maasSearchBackendKind || primary != maasSearchServiceName {
			return false, nil
		}
		activeSearchBackend = true
	}
	alternates, _, err := unstructured.NestedSlice(route.Object, "spec", "alternateBackends")
	if err != nil {
		return false, err
	}
	for i, raw := range alternates {
		backend, ok := raw.(map[string]any)
		if !ok {
			return false, fmt.Errorf("alternate backend %d is not an object", i)
		}
		name, ok := backend["name"].(string)
		if !ok || name == "" {
			return false, fmt.Errorf("alternate backend %d has no service name", i)
		}
		kind, _ := backend["kind"].(string)
		if kind == "" {
			kind = maasSearchBackendKind
		}
		weight := int64(100)
		if rawWeight, hasWeight := backend["weight"]; hasWeight {
			switch value := rawWeight.(type) {
			case int:
				weight = int64(value)
			case int32:
				weight = int64(value)
			case int64:
				weight = value
			default:
				return false, fmt.Errorf("alternate backend %d weight is not an integer", i)
			}
		}
		if weight != 0 {
			if kind != maasSearchBackendKind || name != maasSearchServiceName {
				return false, nil
			}
			activeSearchBackend = true
		}
	}
	return activeSearchBackend, nil
}

func routePathAllowsMaaSSearch(routePath string) bool {
	if routePath == "" || routePath == "/" {
		return true
	}
	return routePath == maasSearchGraphQLPath || strings.HasPrefix(
		maasSearchGraphQLPath, strings.TrimSuffix(routePath, "/")+"/",
	)
}

func newMaaSSearchClient(endpoint string, config *rest.Config) (*maasSearchClient, error) {
	return newMaaSSearchClientWithCA(endpoint, config, maasSearchServiceCAPath)
}

func newMaaSSearchClientWithCA(endpoint string, config *rest.Config, caFile string) (*maasSearchClient, error) {
	if endpoint == "" {
		return nil, nil
	}
	parsed, err := neturl.Parse(endpoint)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return nil, errors.New("ACM Search endpoint must be an https URL")
	}
	if config == nil {
		return nil, errors.New("MaaS Hub kubeconfig is required for ACM Search authentication")
	}
	searchConfig := rest.CopyConfig(config)
	searchConfig.Timeout = 15 * time.Second
	// A Hub kubeconfig may disable verification for the Hub API. Never carry
	// that setting to Search while sending the Hub bearer token.
	searchConfig.TLSClientConfig.Insecure = false
	searchConfig.TLSClientConfig.ServerName = ""
	hubCAFile, err := maaSSearchCAFile(searchConfig.TLSClientConfig.CAFile, "MaaS Hub CA")
	if err != nil {
		return nil, err
	}
	searchCAFile, err := maaSSearchCAFile(caFile, "ACM Search service CA")
	if err != nil {
		return nil, err
	}
	roots, err := maaSSearchRootCertPool(hubCAFile, searchConfig.TLSClientConfig.CAData, searchCAFile)
	if err != nil {
		return nil, err
	}
	trustID := maaSSearchTrustID(hubCAFile, searchConfig.TLSClientConfig.CAData, searchCAFile)
	searchConfig.TLSClientConfig.CAFile = ""
	searchConfig.TLSClientConfig.CAData = nil
	tlsConfig, err := rest.TLSConfigFor(searchConfig)
	if err != nil {
		return nil, fmt.Errorf("configure ACM Search TLS: %w", err)
	}
	if tlsConfig == nil {
		tlsConfig = &tls.Config{}
	}
	tlsConfig.RootCAs = roots
	baseTransport, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, errors.New("configure ACM Search base transport")
	}
	searchTransport := baseTransport.Clone()
	searchTransport.TLSClientConfig = tlsConfig
	searchTransport.DisableCompression = searchConfig.DisableCompression
	if searchConfig.Proxy != nil {
		searchTransport.Proxy = searchConfig.Proxy
	}
	if searchConfig.Dial != nil {
		searchTransport.DialContext = searchConfig.Dial
	}
	wrappedTransport, err := rest.HTTPWrappersForConfig(searchConfig, searchTransport)
	if err != nil {
		return nil, fmt.Errorf("configure ACM Search credentials: %w", err)
	}
	httpClient := &http.Client{Transport: wrappedTransport, Timeout: searchConfig.Timeout}
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return errors.New("ACM Search redirect refused")
	}
	return &maasSearchClient{
		url: endpoint, http: httpClient, querySem: make(chan struct{}, 1),
		cache: make(map[maasGPUCacheKey]maasGPUCacheEntry), now: time.Now, trustID: trustID,
	}, nil
}

func (c *maasSearchClient) SearchTrustID() [sha256.Size]byte {
	if c == nil {
		return [sha256.Size]byte{}
	}
	return c.trustID
}

func maaSSearchCAFile(filename, source string) ([]byte, error) {
	if filename == "" {
		return nil, nil
	}
	data, err := os.ReadFile(filename)
	if os.IsNotExist(err) && source == "ACM Search service CA" {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", source, err)
	}
	return data, nil
}

func maaSSearchTrustID(hubCAFile, hubCAData, searchCAFile []byte) [sha256.Size]byte {
	var framed []byte
	add := func(name string, data []byte) {
		framed = append(framed, name...)
		framed = append(framed, 0)
		var length [8]byte
		binary.BigEndian.PutUint64(length[:], uint64(len(data)))
		framed = append(framed, length[:]...)
		framed = append(framed, data...)
	}
	add("hub-ca-file", hubCAFile)
	add("hub-ca-data", hubCAData)
	add("search-ca-file", searchCAFile)
	// SystemCertPool.Subjects does not expose system roots, so its result cannot
	// identify changes to the effective system trust set. Hash the mutable CA
	// inputs directly; system roots come from the immutable container image.
	return sha256.Sum256(framed)
}

func maaSSearchRootCertPool(hubCAFile, hubCAData, searchCAFile []byte) (*x509.CertPool, error) {
	roots, err := maasSearchSystemCertPool()
	if err != nil || roots == nil {
		roots = x509.NewCertPool()
	}
	appendCA := func(data []byte, source string) error {
		if len(data) > 0 && !roots.AppendCertsFromPEM(data) {
			return fmt.Errorf("%s contains no PEM certificates", source)
		}
		return nil
	}
	if len(hubCAFile) > 0 {
		if err := appendCA(hubCAFile, "MaaS Hub CA"); err != nil {
			return nil, err
		}
	}
	if err := appendCA(hubCAData, "MaaS Hub CA"); err != nil {
		return nil, err
	}
	if err := appendCA(searchCAFile, "ACM Search service CA"); err != nil {
		return nil, err
	}
	return roots, nil
}

func (c *maasSearchClient) CachedGPUs(cluster, identity string) *privatev1.MaasGPUInventory {
	if c == nil || cluster == "" {
		return nil
	}
	entry, ok := c.cachedEntry(maasGPUCacheKey{cluster: cluster, identity: identity})
	if !ok {
		return nil
	}
	now := c.now()
	if entry.err == nil && now.Sub(entry.fetched) < maasGPUCacheTTL {
		return cloneMaaSGPUs(entry.value)
	}
	if !entry.answered.IsZero() && now.Sub(entry.answered) < maasGPUCacheMaxStale {
		return cloneMaaSGPUs(entry.value)
	}
	return nil
}

func (c *maasSearchClient) HasFreshResult(cluster, identity string) bool {
	if c == nil || cluster == "" {
		return false
	}
	entry, ok := c.cachedEntry(maasGPUCacheKey{cluster: cluster, identity: identity})
	return ok && entry.err == nil && c.cacheFresh(entry, c.now())
}

// FetchGPUs performs Search work without publishing a successful result. The
// caller verifies the ManagedCluster identity before putting it in the cache.
func (c *maasSearchClient) FetchGPUs(ctx context.Context, cluster, identity string) (bool, *privatev1.MaasGPUInventory, time.Time, error) {
	if c == nil || cluster == "" {
		return false, nil, time.Time{}, nil
	}
	key := maasGPUCacheKey{cluster: cluster, identity: identity}
	if entry, ok := c.cachedEntry(key); ok && c.cacheFresh(entry, c.now()) {
		return false, nil, time.Time{}, entry.err
	}
	select {
	case c.querySem <- struct{}{}:
		defer func() { <-c.querySem }()
	case <-ctx.Done():
		return false, nil, time.Time{}, ctx.Err()
	}
	previous, cached := c.cachedEntry(key)
	if cached && c.cacheFresh(previous, c.now()) {
		return false, nil, time.Time{}, previous.err
	}
	queryCtx, cancel := context.WithTimeout(ctx, maasGPUQueryTimeout)
	defer cancel()
	nodes, err := c.queryNodes(queryCtx, cluster)
	if err != nil {
		if ctx.Err() != nil {
			return true, nil, time.Time{}, err
		}
		failedAt := c.now()
		entry := maasGPUCacheEntry{fetched: failedAt, answered: previous.answered, value: previous.value, err: err}
		c.mu.Lock()
		c.cache[key] = entry
		c.pruneCacheLocked(failedAt)
		c.mu.Unlock()
		// The caller can still reconcile from the cached answer, but should log
		// and retry the failed refresh. The cached answer may expire before the
		// caller reads it.
		return true, nil, time.Time{}, err
	}
	return true, maasGPUInventory(nodes), c.now(), nil
}

func (c *maasSearchClient) CacheGPUs(cluster, identity string, value *privatev1.MaasGPUInventory, answered time.Time) {
	if c == nil || cluster == "" {
		return
	}
	if value == nil {
		answered = time.Time{}
	} else if answered.IsZero() {
		answered = c.now()
	}
	finished := c.now()
	c.mu.Lock()
	c.cache[maasGPUCacheKey{cluster: cluster, identity: identity}] = maasGPUCacheEntry{
		fetched: finished, answered: answered, value: cloneMaaSGPUs(value),
	}
	c.pruneCacheLocked(finished)
	c.mu.Unlock()
}

func (c *maasSearchClient) cachedEntry(key maasGPUCacheKey) (maasGPUCacheEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pruneCacheLocked(c.now())
	entry, ok := c.cache[key]
	return entry, ok
}

func (c *maasSearchClient) cacheFresh(entry maasGPUCacheEntry, now time.Time) bool {
	return now.Sub(entry.fetched) < maasGPUCacheTTL
}

func (c *maasSearchClient) RefreshAfter(cluster, identity string) time.Duration {
	entry, ok := c.cachedEntry(maasGPUCacheKey{cluster: cluster, identity: identity})
	if !ok {
		return 0
	}
	remaining := maasGPUCacheTTL - c.now().Sub(entry.fetched)
	if remaining < 0 {
		return 0
	}
	return remaining
}

func (c *maasSearchClient) StaleAfter(cluster, identity string) (time.Duration, bool) {
	entry, ok := c.cachedEntry(maasGPUCacheKey{cluster: cluster, identity: identity})
	if !ok || entry.value == nil || entry.answered.IsZero() {
		return 0, false
	}
	remaining := maasGPUCacheMaxStale - c.now().Sub(entry.answered)
	if remaining < 0 {
		return 0, true
	}
	return remaining, true
}

func (c *maasSearchClient) pruneCacheLocked(now time.Time) {
	for key, entry := range c.cache {
		fetchExpired := now.Sub(entry.fetched) >= maasGPUCacheTTL
		answerExpired := entry.answered.IsZero() || now.Sub(entry.answered) >= maasGPUCacheMaxStale
		if fetchExpired && answerExpired {
			delete(c.cache, key)
		}
	}
}

func cloneMaaSGPUs(value *privatev1.MaasGPUInventory) *privatev1.MaasGPUInventory {
	if value == nil {
		return nil
	}
	return proto.Clone(value).(*privatev1.MaasGPUInventory)
}

type maasSearchRequest struct {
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

type maasSearchResponse struct {
	Data struct {
		Results *[]struct {
			Items *[]struct {
				Cluster   string `json:"cluster"`
				Name      string `json:"name"`
				Label     string `json:"label"`
				Condition string `json:"condition"`
			} `json:"items"`
		} `json:"searchResult"`
	} `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

func (c *maasSearchClient) queryNodes(ctx context.Context, cluster string) (nodes []maasSearchNode, queryErr error) {
	defer func() {
		if queryErr != nil {
			queryErr = sanitizeMaaSSearchError(queryErr, c.url)
		}
	}()
	const query = `query mySearch($input: [SearchInput]) { searchResult: search(input: $input) { items } }`
	filters := []struct {
		Property string   `json:"property"`
		Values   []string `json:"values"`
	}{
		{Property: maasSearchKindProperty, Values: []string{"Node"}},
		{Property: "label", Values: []string{"nvidia.com/gpu.present=true"}},
		{Property: "cluster", Values: []string{cluster}},
	}
	request := maasSearchRequest{Query: query}
	request.Variables.Input = append(request.Variables.Input, struct {
		Filters []struct {
			Property string   `json:"property"`
			Values   []string `json:"values"`
		} `json:"filters"`
		Limit int `json:"limit"`
	}{Filters: filters, Limit: -1})
	body, err := json.Marshal(request)
	if err != nil {
		return nil, fmt.Errorf("marshal ACM Search request: %w", err)
	}
	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("build ACM Search request: %w", err)
	}
	httpRequest.Header.Set("Content-Type", "application/json")
	httpRequest.Header.Set("Accept", "application/json")
	response, err := c.http.Do(httpRequest)
	if err != nil {
		return nil, fmt.Errorf("query ACM Search: %w", err)
	}
	data, readErr := io.ReadAll(io.LimitReader(response.Body, maasGPUQueryMaxResponseBytes+1))
	closeErr := response.Body.Close()
	if readErr != nil {
		return nil, fmt.Errorf("read ACM Search response: %w", readErr)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("close ACM Search response: %w", closeErr)
	}
	if len(data) > maasGPUQueryMaxResponseBytes {
		return nil, fmt.Errorf("ACM Search response exceeded %d MiB", maasGPUQueryMaxResponseBytes>>20)
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ACM Search returned %s", response.Status)
	}
	var result maasSearchResponse
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, fmt.Errorf("decode ACM Search response: %w", err)
	}
	if len(result.Errors) > 0 {
		return nil, fmt.Errorf("ACM Search: %s", result.Errors[0].Message)
	}
	if result.Data.Results == nil {
		return nil, errors.New("ACM Search response omitted searchResult")
	}
	for i, searchResult := range *result.Data.Results {
		if searchResult.Items == nil {
			return nil, fmt.Errorf("ACM Search response searchResult[%d] omitted items", i)
		}
		for _, item := range *searchResult.Items {
			if item.Cluster != cluster || item.Name == "" {
				continue
			}
			nodes = append(nodes, maasSearchNode{
				name: item.Name, labels: parseMaaSSearchLabels(item.Label), ready: searchPair(item.Condition, "Ready") == workloadClusterStatusTrue,
			})
		}
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].name < nodes[j].name })
	return nodes, nil
}

func sanitizeMaaSSearchError(err error, endpoint string) error {
	wrappedURL := false
	var urlErr *neturl.Error
	if errors.As(err, &urlErr) {
		err = urlErr.Err
		wrappedURL = true
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		if wrappedURL {
			return maaSSanitizedError{message: redactMaaSSearchEndpoint(err.Error(), endpoint), cause: err}
		}
		return err
	}
	original := err
	message := redactMaaSSearchEndpoint(err.Error(), endpoint)
	if !wrappedURL && message == original.Error() {
		return original
	}
	return maaSSanitizedError{message: message, cause: original}
}

func redactMaaSSearchEndpoint(message, endpoint string) string {
	if parsed, parseErr := neturl.Parse(endpoint); parseErr == nil {
		message = strings.ReplaceAll(message, parsed.String(), "<Search endpoint>")
		if parsed.Host != "" {
			message = strings.ReplaceAll(message, parsed.Host, "<Search host>")
		}
		if parsed.Hostname() != "" {
			message = strings.ReplaceAll(message, parsed.Hostname(), "<Search host>")
		}
	}
	return message
}

type maasSearchNode struct {
	name   string
	labels map[string]string
	ready  bool
}

func parseMaaSSearchLabels(value string) map[string]string {
	keep := make(map[string]struct{}, len(maasGPULabelKeys))
	for _, key := range maasGPULabelKeys {
		keep[key] = struct{}{}
	}
	result := map[string]string{}
	for _, pair := range strings.Split(value, ";") {
		key, labelValue, ok := strings.Cut(strings.TrimSpace(pair), "=")
		if !ok {
			continue
		}
		if _, ok := keep[key]; ok {
			result[key] = labelValue
		}
	}
	return result
}

func searchPair(value, key string) string {
	for _, pair := range strings.Split(value, ";") {
		name, item, ok := strings.Cut(strings.TrimSpace(pair), "=")
		if ok && name == key {
			return item
		}
	}
	return ""
}

type maasGPUConfigKey struct {
	product, sharing, migStrategy string
	memory, perNode, replicas     int64
}

func maasGPUInventory(nodes []maasSearchNode) *privatev1.MaasGPUInventory {
	if len(nodes) == 0 {
		return nil
	}
	inventory := privatev1.MaasGPUInventory_builder{NodeCount: int32(len(nodes))}.Build()
	configurations := make(map[maasGPUConfigKey]*privatev1.MaasGPUConfiguration)
	for _, node := range nodes {
		labels := node.labels
		count := parseMaaSInt32(labels["nvidia.com/gpu.count"])
		memory := parseMaaSInt64(labels["nvidia.com/gpu.memory"])
		sharing := maasGPUSharing(labels)
		gpuNode := privatev1.MaasGPUNode_builder{
			Name: node.name, Vendor: "NVIDIA", Product: labels["nvidia.com/gpu.product"], Count: count,
			MemoryMib: memory, Family: labels["nvidia.com/gpu.family"],
			Sharing: privatev1.MaasGPUSharing_builder{
				Strategy: sharing.GetStrategy(), Replicas: sharing.GetReplicas(), MigStrategy: sharing.GetMigStrategy(),
			}.Build(),
			Ready:        node.ready,
			InstanceType: labels["nvidia.com/gpu.machine"],
		}.Build()
		major, minor := labels["nvidia.com/gpu.compute.major"], labels["nvidia.com/gpu.compute.minor"]
		if major != "" && minor != "" {
			gpuNode.SetComputeCapability(major + "." + minor)
		}
		driver := labels["nvidia.com/cuda.driver-version.full"]
		if driver == "" && labels["nvidia.com/cuda.driver.major"] != "" {
			driver = joinMaaSVersion(labels["nvidia.com/cuda.driver.major"], labels["nvidia.com/cuda.driver.minor"], labels["nvidia.com/cuda.driver.rev"])
		}
		gpuNode.SetDriverVersion(driver)
		runtimeVersion := labels["nvidia.com/cuda.runtime-version.full"]
		if runtimeVersion == "" && labels["nvidia.com/cuda.runtime.major"] != "" {
			runtimeVersion = joinMaaSVersion(labels["nvidia.com/cuda.runtime.major"], labels["nvidia.com/cuda.runtime.minor"])
		}
		gpuNode.SetCudaRuntimeVersion(runtimeVersion)
		if gpuNode.GetInstanceType() == "" {
			gpuNode.SetInstanceType(labels["node.kubernetes.io/instance-type"])
		}
		inventory.Nodes = append(inventory.Nodes, gpuNode)
		inventory.Total = saturatingMaaSAdd(inventory.Total, count)
		key := maasGPUConfigKey{
			product: gpuNode.GetProduct(), memory: memory, perNode: int64(count),
			sharing: sharing.GetStrategy(), migStrategy: sharing.GetMigStrategy(), replicas: int64(sharing.GetReplicas()),
		}
		configuration := configurations[key]
		if configuration == nil {
			configuration = privatev1.MaasGPUConfiguration_builder{
				Product: key.product, MemoryMib: key.memory, GpusPerNode: int32(key.perNode),
				Sharing: proto.Clone(sharing).(*privatev1.MaasGPUSharing),
			}.Build()
			configurations[key] = configuration
			inventory.Configurations = append(inventory.Configurations, configuration)
		}
		configuration.NodeCount++
	}
	sort.Slice(inventory.Configurations, func(i, j int) bool {
		a, b := inventory.Configurations[i], inventory.Configurations[j]
		if a.GetNodeCount() != b.GetNodeCount() {
			return a.GetNodeCount() > b.GetNodeCount()
		}
		if a.GetProduct() != b.GetProduct() {
			return a.GetProduct() < b.GetProduct()
		}
		if a.GetGpusPerNode() != b.GetGpusPerNode() {
			return a.GetGpusPerNode() > b.GetGpusPerNode()
		}
		if a.GetMemoryMib() != b.GetMemoryMib() {
			return a.GetMemoryMib() > b.GetMemoryMib()
		}
		if a.GetSharing().GetStrategy() != b.GetSharing().GetStrategy() {
			return a.GetSharing().GetStrategy() < b.GetSharing().GetStrategy()
		}
		if a.GetSharing().GetMigStrategy() != b.GetSharing().GetMigStrategy() {
			return a.GetSharing().GetMigStrategy() < b.GetSharing().GetMigStrategy()
		}
		return a.GetSharing().GetReplicas() > b.GetSharing().GetReplicas()
	})
	return inventory
}

func maasGPUSharing(labels map[string]string) *privatev1.MaasGPUSharing {
	strategy := labels["nvidia.com/gpu.sharing-strategy"]
	migStrategy := labels["nvidia.com/mig.strategy"]
	if strategy == "" && (migStrategy == "single" || migStrategy == "mixed") {
		strategy = "mig"
	}
	replicas := parseMaaSInt32(labels["nvidia.com/gpu.replicas"])
	if replicas < 1 {
		replicas = 1
	}
	return privatev1.MaasGPUSharing_builder{
		Strategy: strategy, Replicas: replicas, MigStrategy: migStrategy,
	}.Build()
}

func parseMaaSInt32(value string) int32 {
	parsed, err := strconv.ParseInt(value, 10, 32)
	if err != nil || parsed < 0 {
		return 0
	}
	return int32(parsed)
}

func parseMaaSInt64(value string) int64 {
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil || parsed < 0 {
		return 0
	}
	return parsed
}

func joinMaaSVersion(parts ...string) string {
	if len(parts) == 0 || parts[0] == "" {
		return ""
	}
	result := parts[0]
	for _, part := range parts[1:] {
		if part != "" {
			result += "." + part
		}
	}
	return result
}

func saturatingMaaSAdd(a, b int32) int32 {
	if b > 0 && a > math.MaxInt32-b {
		return math.MaxInt32
	}
	return a + b
}
