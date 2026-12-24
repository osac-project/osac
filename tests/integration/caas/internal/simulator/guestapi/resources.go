// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package guestapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/netip"
	"strings"
	"time"

	jsonpatch "github.com/evanphx/json-patch/v5"
	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/version"
)

type apiObject struct {
	APIVersion  string                     `json:"apiVersion"`
	Kind        string                     `json:"kind"`
	Metadata    metav1.ObjectMeta          `json:"metadata"`
	Spec        map[string]json.RawMessage `json:"spec,omitempty"`
	Status      map[string]json.RawMessage `json:"status,omitempty"`
	AddressType string                     `json:"addressType,omitempty"`
	Endpoints   json.RawMessage            `json:"endpoints,omitempty"`
	Ports       json.RawMessage            `json:"ports,omitempty"`
}

func (o *apiObject) clone() *apiObject {
	if o == nil {
		return nil
	}

	copy := *o
	copy.Metadata = *o.Metadata.DeepCopy()
	copy.Spec = maps.Clone(o.Spec)
	copy.Status = maps.Clone(o.Status)
	copy.Endpoints = bytes.Clone(o.Endpoints)
	copy.Ports = bytes.Clone(o.Ports)

	return &copy
}

type resourceKey struct {
	apiVersion string
	namespace  string
	resource   string
	name       string
}

type resourceRoute struct {
	apiVersion string
	resource   string
	kind       string
	namespaced bool
}

var guestResources = []resourceRoute{
	{apiVersion: "v1", resource: "namespaces", kind: "Namespace"},
	{apiVersion: "v1", resource: "nodes", kind: "Node"},
	{apiVersion: "v1", resource: "pods", kind: "Pod", namespaced: true},
	{apiVersion: "v1", resource: "services", kind: "Service", namespaced: true},
	{apiVersion: "discovery.k8s.io/v1", resource: "endpointslices", kind: "EndpointSlice", namespaced: true},
	{apiVersion: "operators.coreos.com/v1", resource: "operatorgroups", kind: "OperatorGroup", namespaced: true},
	{apiVersion: "operators.coreos.com/v1alpha1", resource: "subscriptions", kind: "Subscription", namespaced: true},
	{apiVersion: "metallb.io/v1beta1", resource: "metallbs", kind: "MetalLB", namespaced: true},
	{apiVersion: "metallb.io/v1beta1", resource: "ipaddresspools", kind: "IPAddressPool", namespaced: true},
	{apiVersion: "metallb.io/v1beta1", resource: "l2advertisements", kind: "L2Advertisement", namespaced: true},
}

func initialResources() map[resourceKey]*apiObject {
	pod := &apiObject{
		APIVersion: "v1",
		Kind:       "Pod",
		Metadata: metav1.ObjectMeta{
			Name:      "konnectivity-agent-simulator",
			Namespace: "kube-system",
			Labels:    map[string]string{"app": "konnectivity-agent"},
		},
		Status: map[string]json.RawMessage{"phase": json.RawMessage(`"Running"`)},
	}
	node := &apiObject{
		APIVersion: "v1",
		Kind:       "Node",
		Metadata:   metav1.ObjectMeta{Name: "guest-worker-simulator"},
		Status: map[string]json.RawMessage{
			"conditions": json.RawMessage(`[ { "type": "Ready", "status": "True" } ]`),
		},
	}

	return map[resourceKey]*apiObject{
		{apiVersion: "v1", namespace: "kube-system", resource: "pods", name: "konnectivity-agent-simulator"}: pod,
		{apiVersion: "v1", resource: "nodes", name: "guest-worker-simulator"}:                                node,
	}
}

func (s *Server) serveKubernetesAPI(w http.ResponseWriter, request *http.Request) {
	if request.Method == http.MethodGet && serveDiscovery(w, request.URL.Path) {
		return
	}

	resourcePath, ok := parseResourcePath(request.URL.Path)
	if !ok {
		writeStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound, "the requested API path is not served")
		return
	}

	route, ok := lookupResource(resourcePath.apiVersion, resourcePath.resource)
	if !ok || (route.namespaced && resourcePath.namespace == "") ||
		(!route.namespaced && resourcePath.namespace != "") {
		writeStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound, "the requested resource is not served")
		return
	}

	if resourcePath.subresource != "" {
		writeStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound, "the requested subresource is not served")
		return
	}

	switch request.Method {
	case http.MethodGet:
		if resourcePath.name == "" {
			s.listResources(w, request, route, resourcePath.namespace)
			return
		}

		s.getResource(w, route, resourcePath.namespace, resourcePath.name)
	case http.MethodPost:
		if resourcePath.name != "" {
			writeStatus(
				w,
				http.StatusMethodNotAllowed,
				metav1.StatusReasonMethodNotAllowed,
				"create requires a resource collection path",
			)

			return
		}

		s.createResource(w, request, route, resourcePath.namespace)
	case http.MethodPatch:
		if resourcePath.name == "" {
			writeStatus(w, http.StatusMethodNotAllowed, metav1.StatusReasonMethodNotAllowed, "patch requires a resource name")
			return
		}

		s.patchResource(w, request, route, resourcePath.namespace, resourcePath.name)
	case http.MethodPut:
		if resourcePath.name == "" {
			writeStatus(w, http.StatusMethodNotAllowed, metav1.StatusReasonMethodNotAllowed, "update requires a resource name")
			return
		}

		s.replaceResource(w, request, route, resourcePath.namespace, resourcePath.name)
	case http.MethodDelete:
		if resourcePath.name == "" {
			writeStatus(w, http.StatusMethodNotAllowed, metav1.StatusReasonMethodNotAllowed, "delete requires a resource name")
			return
		}

		s.deleteResource(w, route, resourcePath.namespace, resourcePath.name)
	default:
		writeStatus(
			w,
			http.StatusMethodNotAllowed,
			metav1.StatusReasonMethodNotAllowed,
			"the requested HTTP method is not served",
		)
	}
}

func serveDiscovery(w http.ResponseWriter, path string) bool {
	switch path {
	case "/version":
		writeJSON(w, http.StatusOK, version.Info{Major: "1", Minor: "30", GitVersion: "v1.30.0-caas-simulator"})
		return true
	case "/api":
		writeJSON(w, http.StatusOK, metav1.APIVersions{
			TypeMeta: discoveryTypeMeta("APIVersions"),
			Versions: []string{"v1"},
		})

		return true
	case "/api/v1":
		writeJSON(w, http.StatusOK, apiResourceList("v1"))
		return true
	case "/apis":
		writeJSON(w, http.StatusOK, apiGroupList())
		return true
	}

	if !strings.HasPrefix(path, "/apis/") {
		return false
	}

	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch len(parts) {
	case 2:
		group := apiGroup(parts[1])
		if group == nil {
			return false
		}

		writeJSON(w, http.StatusOK, *group)

		return true
	case 3:
		groupVersion := parts[1] + "/" + parts[2]
		if !hasGroupVersion(groupVersion) {
			return false
		}

		writeJSON(w, http.StatusOK, apiResourceList(groupVersion))

		return true
	default:
		return false
	}
}

func apiGroupList() metav1.APIGroupList {
	return metav1.APIGroupList{
		TypeMeta: discoveryTypeMeta("APIGroupList"),
		Groups: []metav1.APIGroup{
			*apiGroup("operators.coreos.com"),
			*apiGroup("metallb.io"),
		},
	}
}

func apiGroup(name string) *metav1.APIGroup {
	versions := map[string][]string{
		"operators.coreos.com": {"v1", "v1alpha1"},
		"metallb.io":           {"v1beta1"},
		"discovery.k8s.io":     {"v1"},
	}

	groupVersions, exists := versions[name]
	if !exists {
		return nil
	}

	group := &metav1.APIGroup{
		TypeMeta: discoveryTypeMeta("APIGroup"),
		Name:     name,
	}
	for _, version := range groupVersions {
		group.Versions = append(group.Versions, metav1.GroupVersionForDiscovery{
			GroupVersion: name + "/" + version,
			Version:      version,
		})
	}

	group.PreferredVersion = group.Versions[0]

	return group
}

func hasGroupVersion(groupVersion string) bool {
	for _, route := range guestResources {
		if route.apiVersion == groupVersion {
			return true
		}
	}

	return false
}

func apiResourceList(groupVersion string) metav1.APIResourceList {
	result := metav1.APIResourceList{
		TypeMeta:     discoveryTypeMeta("APIResourceList"),
		GroupVersion: groupVersion,
	}
	for _, route := range guestResources {
		if route.apiVersion != groupVersion {
			continue
		}

		verbs := metav1.Verbs{"get", "list"}
		if route.resource != "pods" {
			verbs = append(verbs, "create", "patch", "update", "delete")
		}

		result.APIResources = append(result.APIResources, metav1.APIResource{
			Name: route.resource, SingularName: strings.TrimSuffix(route.resource, "s"), Namespaced: route.namespaced,
			Kind: route.kind, Verbs: verbs,
		})
	}

	return result
}

func discoveryTypeMeta(kind string) metav1.TypeMeta {
	return metav1.TypeMeta{APIVersion: "v1", Kind: kind}
}

type resourcePath struct {
	apiVersion  string
	namespace   string
	resource    string
	name        string
	subresource string
}

func parseResourcePath(path string) (resourcePath, bool) {
	parsed := resourcePath{}

	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) < 2 {
		return resourcePath{}, false
	}

	var rest []string

	switch parts[0] {
	case "api":
		parsed.apiVersion, rest = parts[1], parts[2:]
	case "apis":
		if len(parts) < 3 {
			return resourcePath{}, false
		}

		parsed.apiVersion, rest = parts[1]+"/"+parts[2], parts[3:]
	default:
		return resourcePath{}, false
	}

	if len(rest) == 0 {
		return resourcePath{}, false
	}

	if rest[0] == "namespaces" && len(rest) >= 3 {
		parsed.namespace, parsed.resource = rest[1], rest[2]
		rest = rest[3:]
	} else {
		parsed.resource = rest[0]
		rest = rest[1:]
	}

	if parsed.resource == "namespaces" && parsed.namespace == "" && len(rest) > 0 {
		parsed.name, rest = rest[0], rest[1:]
	}

	if len(rest) > 0 {
		parsed.name = rest[0]
		rest = rest[1:]
	}

	if len(rest) > 0 {
		parsed.subresource = rest[0]
	}

	return parsed, true
}

func lookupResource(apiVersion, resource string) (resourceRoute, bool) {
	for _, route := range guestResources {
		if route.apiVersion == apiVersion && route.resource == resource {
			return route, true
		}
	}

	return resourceRoute{}, false
}

func (s *Server) listResources(w http.ResponseWriter, request *http.Request, route resourceRoute, namespace string) {
	selector, err := labels.Parse(request.URL.Query().Get("labelSelector"))
	if err != nil {
		writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "invalid label selector")
		return
	}

	s.resourceMu.RLock()

	items := make([]apiObject, 0)

	for key, object := range s.resources {
		if key.apiVersion != route.apiVersion || key.resource != route.resource ||
			(route.namespaced && key.namespace != namespace) || !selector.Matches(labels.Set(object.Metadata.Labels)) {
			continue
		}

		items = append(items, *object.clone())
	}

	s.resourceMu.RUnlock()

	list := struct {
		APIVersion string          `json:"apiVersion"`
		Kind       string          `json:"kind"`
		Metadata   metav1.ListMeta `json:"metadata"`
		Items      []apiObject     `json:"items"`
	}{
		APIVersion: route.apiVersion,
		Kind:       route.kind + "List",
		Metadata:   metav1.ListMeta{ResourceVersion: "1"},
		Items:      items,
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) getResource(w http.ResponseWriter, route resourceRoute, namespace, name string) {
	s.resourceMu.RLock()

	key := resourceKey{
		apiVersion: route.apiVersion,
		namespace:  namespace,
		resource:   route.resource,
		name:       name,
	}

	object := s.resources[key]
	if object != nil {
		object = object.clone()
	}

	s.resourceMu.RUnlock()

	if object == nil {
		writeStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound,
			fmt.Sprintf("%s %q not found", route.kind, name))
		return
	}

	if route.kind == "Service" && namespace == "openshift-ingress" && name == "external-ingress" {
		s.applyLoadBalancerAddress(object)
	}

	writeJSON(w, http.StatusOK, object)
}

func (s *Server) createResource(w http.ResponseWriter, request *http.Request, route resourceRoute, namespace string) {
	object, err := decodeObject(request.Body)
	if err != nil {
		writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "request body must be a Kubernetes object")
		return
	}

	if object.Kind != route.kind {
		writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest,
			fmt.Sprintf("resource kind must be %s", route.kind))
		return
	}

	object.APIVersion = route.apiVersion
	if namespace != "" {
		object.Metadata.Namespace = namespace
	}

	if object.Metadata.Name == "" {
		writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "metadata.name is required")
		return
	}

	key := resourceKey{
		apiVersion: route.apiVersion,
		namespace:  object.Metadata.Namespace,
		resource:   route.resource,
		name:       object.Metadata.Name,
	}

	s.resourceMu.Lock()
	if _, exists := s.resources[key]; exists {
		s.resourceMu.Unlock()
		writeStatus(w, http.StatusConflict, metav1.StatusReasonAlreadyExists,
			fmt.Sprintf("%s %q already exists", route.kind, object.Metadata.Name))
		return
	}

	s.setResourceMetadata(object)
	s.resources[key] = object.clone()
	s.resourceMu.Unlock()

	if route.kind == "Service" && object.Metadata.Namespace == "openshift-ingress" &&
		object.Metadata.Name == "external-ingress" {
		s.applyLoadBalancerAddress(object)
		s.resourceMu.Lock()
		s.resources[key] = object.clone()
		s.resourceMu.Unlock()
		s.ensureIngressEndpointSlice()
	}

	writeJSON(w, http.StatusCreated, object)
}

func (s *Server) patchResource(
	w http.ResponseWriter,
	request *http.Request,
	route resourceRoute,
	namespace, name string,
) {
	patch, err := io.ReadAll(request.Body)
	if err != nil {
		writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "unable to read patch body")
		return
	}

	key := resourceKey{apiVersion: route.apiVersion, namespace: namespace, resource: route.resource, name: name}

	s.resourceMu.Lock()

	current := s.resources[key]
	if current == nil {
		s.resourceMu.Unlock()
		writeStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound,
			fmt.Sprintf("%s %q not found", route.kind, name))
		return
	}

	original, err := json.Marshal(current)
	if err != nil {
		s.resourceMu.Unlock()
		writeStatus(w, http.StatusInternalServerError, metav1.StatusReasonInternalError, "unable to encode current object")
		return
	}

	patched, err := jsonpatch.MergePatch(original, patch)
	if err != nil {
		s.resourceMu.Unlock()
		writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "invalid merge patch")
		return
	}

	updated := &apiObject{}
	if err = json.Unmarshal(patched, updated); err != nil {
		s.resourceMu.Unlock()
		writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "patch result is not a Kubernetes object")
		return
	}

	updated.APIVersion = route.apiVersion
	updated.Kind = route.kind
	updated.Metadata.Namespace = namespace
	updated.Metadata.Name = name
	s.setResourceMetadata(updated)
	s.resources[key] = updated.clone()
	s.resourceMu.Unlock()
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) replaceResource(
	w http.ResponseWriter,
	request *http.Request,
	route resourceRoute,
	namespace, name string,
) {
	object, err := decodeObject(request.Body)
	if err != nil {
		writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "request body must be a Kubernetes object")
		return
	}

	key := resourceKey{apiVersion: route.apiVersion, namespace: namespace, resource: route.resource, name: name}

	s.resourceMu.Lock()
	if s.resources[key] == nil {
		s.resourceMu.Unlock()
		writeStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound,
			fmt.Sprintf("%s %q not found", route.kind, name))
		return
	}

	object.APIVersion = route.apiVersion
	object.Kind = route.kind
	object.Metadata.Namespace = namespace
	object.Metadata.Name = name
	s.setResourceMetadata(object)
	s.resources[key] = object.clone()
	s.resourceMu.Unlock()
	writeJSON(w, http.StatusOK, object)
}

func (s *Server) deleteResource(w http.ResponseWriter, route resourceRoute, namespace, name string) {
	key := resourceKey{apiVersion: route.apiVersion, namespace: namespace, resource: route.resource, name: name}

	s.resourceMu.Lock()
	if s.resources[key] == nil {
		s.resourceMu.Unlock()
		writeStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound,
			fmt.Sprintf("%s %q not found", route.kind, name))
		return
	}

	delete(s.resources, key)

	if route.kind == "Service" && namespace == "openshift-ingress" && name == "external-ingress" {
		delete(s.resources, resourceKey{
			apiVersion: "discovery.k8s.io/v1", namespace: "openshift-ingress", resource: "endpointslices",
			name: "external-ingress-simulator",
		})
	}

	s.resourceMu.Unlock()
	writeJSON(w, http.StatusOK, metav1.Status{Status: metav1.StatusSuccess, Code: 200})
}

func (s *Server) ensureIngressEndpointSlice() {
	endpointSlice := &apiObject{
		APIVersion: "discovery.k8s.io/v1",
		Kind:       "EndpointSlice",
		Metadata: metav1.ObjectMeta{
			Name:      "external-ingress-simulator",
			Namespace: "openshift-ingress",
			Labels:    map[string]string{"kubernetes.io/service-name": "external-ingress"},
		},
		AddressType: "IPv4",
		Endpoints:   json.RawMessage(`[{"addresses":["192.0.2.11"],"conditions":{"ready":true}}]`),
		Ports: json.RawMessage(`[
			{"name":"http","port":80,"protocol":"TCP"},
			{"name":"https","port":443,"protocol":"TCP"}
		]`),
	}

	s.resourceMu.Lock()
	defer s.resourceMu.Unlock()

	key := resourceKey{
		apiVersion: "discovery.k8s.io/v1", namespace: "openshift-ingress", resource: "endpointslices",
		name: "external-ingress-simulator",
	}

	s.setResourceMetadata(endpointSlice)
	s.resources[key] = endpointSlice
}

func (s *Server) setResourceMetadata(object *apiObject) {
	s.resourceVersion++

	if object.Metadata.UID == "" {
		object.Metadata.UID = types.UID(uuid.NewString())
	}

	if object.Metadata.CreationTimestamp.IsZero() {
		object.Metadata.CreationTimestamp = metav1.NewTime(time.Now())
	}

	object.Metadata.ResourceVersion = fmt.Sprintf("%d", s.resourceVersion)
}

func (s *Server) applyLoadBalancerAddress(service *apiObject) {
	serviceType := rawString(service.Spec["type"])
	poolName := service.Metadata.Annotations["metallb.universe.tf/address-pool"]
	if serviceType != "LoadBalancer" || poolName == "" {
		return
	}

	address := s.ingressAddress(poolName)
	if address == "" {
		return
	}

	service.Status = maps.Clone(service.Status)
	if service.Status == nil {
		service.Status = make(map[string]json.RawMessage)
	}

	service.Status["loadBalancer"] = mustJSON(corev1.LoadBalancerStatus{
		Ingress: []corev1.LoadBalancerIngress{{IP: address}},
	})
}

func (s *Server) ingressAddress(poolName string) string {
	s.resourceMu.RLock()
	defer s.resourceMu.RUnlock()

	for key, object := range s.resources {
		if key.apiVersion != "metallb.io/v1beta1" || key.namespace != "metallb-system" ||
			key.resource != "ipaddresspools" || key.name != poolName {
			continue
		}

		var addresses []string

		err := json.Unmarshal(object.Spec["addresses"], &addresses)
		if err != nil || len(addresses) == 0 {
			continue
		}

		candidate, _, _ := strings.Cut(addresses[0], "-")

		address, err := netip.ParseAddr(candidate)
		if err == nil && address.Is4() {
			return address.String()
		}
	}

	return ""
}

func decodeObject(body io.Reader) (*apiObject, error) {
	object := &apiObject{}
	decoder := json.NewDecoder(body)
	if err := decoder.Decode(object); err != nil {
		return nil, err
	}

	return object, nil
}

func rawString(value json.RawMessage) string {
	var result string

	_ = json.Unmarshal(value, &result)
	return result
}

func mustJSON(value any) json.RawMessage {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}

	return encoded
}

func writeStatus(w http.ResponseWriter, code int, reason metav1.StatusReason, message string) {
	writeJSON(w, code, metav1.Status{
		APIVersion: "v1", Kind: "Status",
		Status:  metav1.StatusFailure,
		Reason:  reason,
		Message: message,
		Code:    kubeStatusCode(code),
	})
}

func kubeStatusCode(code int) int32 {
	switch code {
	case http.StatusBadRequest:
		return http.StatusBadRequest
	case http.StatusNotFound:
		return http.StatusNotFound
	case http.StatusMethodNotAllowed:
		return http.StatusMethodNotAllowed
	case http.StatusConflict:
		return http.StatusConflict
	default:
		return http.StatusInternalServerError
	}
}

func writeJSON(w http.ResponseWriter, code int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(value)
}
