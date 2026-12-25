// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package cpo

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/netip"

	routev1 "github.com/openshift/api/route/v1"
	hypershiftv1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	"github.com/openshift/hypershift/support/certs"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/osac-project/osac/tests/integration/caas/internal/simulator/kube"
)

const (
	managementRouteProbePortName = "route-probe"
	oauthServiceName             = "oauth-openshift"
	oauthRouteName               = "oauth"
	oauthRootCASecretName        = "root-ca"
	oauthServingSecretName       = "oauth-server-crt"
	konnectivityServiceName      = "konnectivity-server"
	konnectivityRouteName        = "konnectivity-server"
	konnectivityCASecretName     = "konnectivity-cluster-serving-signer"
	konnectivityServingSecret    = "konnectivity-cluster"
	ignitionServingSecretName    = "ignition-server"
)

// ensureManagementRoutes publishes native OAuth and Konnectivity Routes and probe backends.
func (r *HostedControlPlaneReconciler) ensureManagementRoutes(
	ctx context.Context, cp *hypershiftv1.HostedControlPlane,
) error {
	if err := r.ensureOAuthRoute(ctx, cp); err != nil {
		return err
	}

	return r.ensureKonnectivityRoute(ctx, cp)
}

// ensureOAuthRoute reconciles the native OAuth Service, public Route, serving CA and TLS endpoint.
func (r *HostedControlPlaneReconciler) ensureOAuthRoute(
	ctx context.Context, cp *hypershiftv1.HostedControlPlane,
) error {
	strategy := publishingStrategy(cp, hypershiftv1.OAuthServer)
	routeKey := types.NamespacedName{Namespace: cp.Namespace, Name: oauthRouteName}
	if strategy == nil || strategy.Type != hypershiftv1.Route {
		r.removeRouteCertificate(routeKey)
		return nil
	}

	service := &corev1.Service{Namespace: cp.Namespace, Name: oauthServiceName}
	if err := r.ensureNativeService(ctx, cp, service, func(current *corev1.Service) error {
		reconcileOAuthService(current)
		return addRouteProbePort(current)
	}); err != nil {
		return err
	}

	route := &routev1.Route{Namespace: cp.Namespace, Name: oauthRouteName}
	if err := r.ensureNativeRoute(ctx, cp, route, func(current *routev1.Route) error {
		return reconcileManagementRoute(current, cp, routeHostname(strategy), r.DefaultIngressDomain, oauthServiceName, "")
	}); err != nil {
		return err
	}

	if err := r.APIReader.Get(ctx, client.ObjectKeyFromObject(route), route); err != nil {
		return err
	}

	if _, disabled := cp.Annotations[hypershiftv1.DisablePKIReconciliationAnnotation]; disabled || route.Spec.Host == "" {
		return nil
	}

	rootCA, err := r.ensurePKISecret(ctx, cp, oauthRootCASecretName, func(secret *corev1.Secret) error {
		secret.Type = corev1.SecretTypeOpaque
		return certs.ReconcileSelfSignedCA(secret, "root-ca", "openshift")
	})
	if err != nil {
		return err
	}

	servingCert, err := r.ensurePKISecret(ctx, cp, oauthServingSecretName, func(secret *corev1.Secret) error {
		secret.Type = corev1.SecretTypeOpaque
		return certs.ReconcileSignedCert(secret, rootCA, "openshift-oauth", []string{"openshift"},
			[]x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
			corev1.TLSCertKey, corev1.TLSPrivateKeyKey, certs.CASignerCertMapKey, []string{route.Spec.Host}, nil)
	})
	if err != nil {
		return err
	}

	if err := r.publishRouteCertificate(route, servingCert); err != nil {
		return err
	}

	return r.ensureRouteProbeEndpoint(ctx, cp, service.Name)
}

// ensureKonnectivityRoute reconciles the native Konnectivity Route and its externally named certificate.
func (r *HostedControlPlaneReconciler) ensureKonnectivityRoute(
	ctx context.Context, cp *hypershiftv1.HostedControlPlane,
) error {
	strategy := publishingStrategy(cp, hypershiftv1.Konnectivity)
	routeKey := types.NamespacedName{Namespace: cp.Namespace, Name: konnectivityRouteName}
	if strategy == nil || strategy.Type != hypershiftv1.Route {
		r.removeRouteCertificate(routeKey)
		return nil
	}

	service := &corev1.Service{Namespace: cp.Namespace, Name: konnectivityServiceName}
	if err := r.ensureNativeService(ctx, cp, service, func(current *corev1.Service) error {
		reconcileKonnectivityService(current)
		return addRouteProbePort(current)
	}); err != nil {
		return err
	}

	route := &routev1.Route{Namespace: cp.Namespace, Name: konnectivityRouteName}
	if err := r.ensureNativeRoute(ctx, cp, route, func(current *routev1.Route) error {
		return reconcileManagementRoute(
			current, cp, routeHostname(strategy), r.DefaultIngressDomain, konnectivityServiceName, "roundrobin",
		)
	}); err != nil {
		return err
	}

	if err := r.APIReader.Get(ctx, client.ObjectKeyFromObject(route), route); err != nil {
		return err
	}

	if _, disabled := cp.Annotations[hypershiftv1.DisablePKIReconciliationAnnotation]; disabled || route.Spec.Host == "" {
		return nil
	}

	caSecret, err := r.ensurePKISecret(ctx, cp, konnectivityCASecretName, func(secret *corev1.Secret) error {
		secret.Type = corev1.SecretTypeOpaque
		return certs.ReconcileSelfSignedCA(secret, "konnectivity-signer", "kubernetes")
	})
	if err != nil {
		return err
	}

	servingCert, err := r.ensurePKISecret(ctx, cp, konnectivityServingSecret, func(secret *corev1.Secret) error {
		secret.Type = corev1.SecretTypeOpaque

		return certs.ReconcileSignedCert(secret, caSecret, "konnectivity-server", []string{"kubernetes"},
			[]x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, corev1.TLSCertKey, corev1.TLSPrivateKeyKey,
			certs.CASignerCertMapKey, []string{
				"konnectivity-server", "konnectivity-server." + cp.Namespace + ".svc",
				"konnectivity-server." + cp.Namespace + ".svc.cluster.local", route.Spec.Host,
			}, nil)
	})
	if err != nil {
		return err
	}

	if err := r.publishRouteCertificate(route, servingCert); err != nil {
		return err
	}

	return r.ensureRouteProbeEndpoint(ctx, cp, service.Name)
}

// reconcileOAuthService applies the pinned OAuth Service fields before adding the simulator probe port.
func reconcileOAuthService(service *corev1.Service) {
	if service.Spec.Selector == nil {
		service.Spec.Selector = map[string]string{
			"app": oauthServiceName, hypershiftv1.ControlPlaneComponentLabel: oauthServiceName,
		}
	}

	service.Spec.Type = corev1.ServiceTypeClusterIP
	policy := corev1.IPFamilyPolicyPreferDualStack

	service.Spec.IPFamilyPolicy = &policy
	if len(service.Spec.Ports) == 0 {
		service.Spec.Ports = []corev1.ServicePort{{}}
	}

	port := &service.Spec.Ports[0]
	port.Name = "https"
	port.Port = 6443
	port.Protocol = corev1.ProtocolTCP
	port.TargetPort = intstr.FromInt(6443)
}

// reconcileKonnectivityService applies the pinned Konnectivity Service fields before the probe port.
func reconcileKonnectivityService(service *corev1.Service) {
	service.Spec.Selector = map[string]string{
		"app": "kube-apiserver", hypershiftv1.ControlPlaneComponentLabel: "kube-apiserver",
	}
	service.Spec.Type = corev1.ServiceTypeClusterIP
	if len(service.Spec.Ports) == 0 {
		service.Spec.Ports = []corev1.ServicePort{{}}
	}

	port := &service.Spec.Ports[0]
	port.Name = "https"
	port.Port = 8091
	port.Protocol = corev1.ProtocolTCP
	port.TargetPort = intstr.FromInt(8091)
}

// reconcileManagementRoute writes the shared native passthrough Route fields and HCP owner reference.
func reconcileManagementRoute(
	route *routev1.Route, cp *hypershiftv1.HostedControlPlane, hostname, defaultIngressDomain, serviceName, balance string,
) error {
	owner := *metav1.NewControllerRef(cp, hypershiftv1.GroupVersion.WithKind("HostedControlPlane"))
	ownerFound := false

	for i := range route.OwnerReferences {
		if route.OwnerReferences[i].UID == owner.UID && route.OwnerReferences[i].Kind == owner.Kind {
			route.OwnerReferences[i] = owner
			ownerFound = true
			break
		}
	}

	if !ownerFound {
		route.OwnerReferences = append(route.OwnerReferences, owner)
	}

	if hostname != "" {
		route.Spec.Host = hostname
	} else if route.Spec.Host == "" {
		route.Spec.Host = shortenedRouteHostname(route.Name, route.Namespace, defaultIngressDomain)
	}

	route.Spec.To = routev1.RouteTargetReference{Kind: "Service", Name: serviceName}
	route.Spec.TLS = &routev1.TLSConfig{
		Termination:                   routev1.TLSTerminationPassthrough,
		InsecureEdgeTerminationPolicy: routev1.InsecureEdgeTerminationPolicyNone,
	}
	if route.Annotations != nil {
		delete(route.Annotations, hypershiftv1.ExternalDNSHostnameAnnotation)
	}

	if balance != "" {
		if route.Annotations == nil {
			route.Annotations = make(map[string]string)
		}

		route.Annotations["haproxy.router.openshift.io/balance"] = balance
	}

	return nil
}

// ensureNativeService applies one pinned HyperShift service reconciler with CPO ownership checks.
func (r *HostedControlPlaneReconciler) ensureNativeService(
	ctx context.Context,
	cp *hypershiftv1.HostedControlPlane,
	desired *corev1.Service,
	reconcileService func(*corev1.Service) error,
) error {
	current := &corev1.Service{}

	err := r.APIReader.Get(ctx, client.ObjectKeyFromObject(desired), current)
	create := apierrors.IsNotFound(err)
	if err != nil && !create {
		return err
	}

	if create {
		current = desired.DeepCopy()
	} else if !ownsControlPlane(current, cp) {
		return fmt.Errorf("service %s/%s belongs to another control plane", current.Namespace, current.Name)
	}

	before := current.DeepCopy()
	if err := controllerutil.SetControllerReference(cp, current, r.Client.Scheme()); err != nil {
		return err
	}

	if err := reconcileService(current); err != nil {
		return err
	}

	if create {
		return r.Client.Create(ctx, current)
	}

	if equality.Semantic.DeepEqual(before.Spec, current.Spec) &&
		equality.Semantic.DeepEqual(before.Labels, current.Labels) &&
		equality.Semantic.DeepEqual(before.Annotations, current.Annotations) &&
		equality.Semantic.DeepEqual(before.OwnerReferences, current.OwnerReferences) {
		return nil
	}

	return r.Client.Patch(ctx, current, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
}

// ensureNativeRoute applies one pinned HyperShift route reconciler without replacing router status.
func (r *HostedControlPlaneReconciler) ensureNativeRoute(
	ctx context.Context,
	cp *hypershiftv1.HostedControlPlane,
	desired *routev1.Route,
	reconcileRoute func(*routev1.Route) error,
) error {
	current := &routev1.Route{}

	err := r.APIReader.Get(ctx, client.ObjectKeyFromObject(desired), current)
	create := apierrors.IsNotFound(err)
	if err != nil && !create {
		return err
	}

	if create {
		current = desired.DeepCopy()
	} else if !ownsControlPlane(current, cp) {
		return fmt.Errorf("route %s/%s belongs to another control plane", current.Namespace, current.Name)
	}

	before := current.DeepCopy()
	if err := reconcileRoute(current); err != nil {
		return err
	}

	if create {
		return r.Client.Create(ctx, current)
	}

	if equality.Semantic.DeepEqual(before.Spec, current.Spec) &&
		equality.Semantic.DeepEqual(before.Labels, current.Labels) &&
		equality.Semantic.DeepEqual(before.Annotations, current.Annotations) &&
		equality.Semantic.DeepEqual(before.OwnerReferences, current.OwnerReferences) {
		return nil
	}

	return r.Client.Patch(ctx, current, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
}

// ownsControlPlane accepts an unowned object for native adoption and rejects another HCP's object.
func ownsControlPlane(object metav1.Object, cp *hypershiftv1.HostedControlPlane) bool {
	controller := metav1.GetControllerOf(object)
	if controller != nil && !kube.MatchesController(object, cp, hypershiftv1.GroupVersion.WithKind("HostedControlPlane")) {
		return false
	}

	owner := kube.OwnerReference(object, "HostedControlPlane")

	return owner == nil || kube.MatchesOwner(object, cp, hypershiftv1.GroupVersion.WithKind("HostedControlPlane"))
}

// ensurePKISecret creates or updates an HCP-owned serving secret using pinned HyperShift PKI logic.
func (r *HostedControlPlaneReconciler) ensurePKISecret(
	ctx context.Context,
	cp *hypershiftv1.HostedControlPlane,
	name string,
	reconcileSecret func(*corev1.Secret) error,
) (*corev1.Secret, error) {
	current := &corev1.Secret{Namespace: cp.Namespace, Name: name}

	err := r.APIReader.Get(ctx, client.ObjectKeyFromObject(current), current)
	create := apierrors.IsNotFound(err)
	if err != nil && !create {
		return nil, err
	}

	if !create && !ownsControlPlane(current, cp) {
		return nil, fmt.Errorf("secret %s/%s belongs to another control plane", current.Namespace, current.Name)
	}

	if current.DeletionTimestamp != nil {
		return nil, fmt.Errorf("secret %s/%s is terminating", current.Namespace, current.Name)
	}

	before := current.DeepCopy()
	if err := controllerutil.SetControllerReference(cp, current, r.Client.Scheme()); err != nil {
		return nil, err
	}

	if err := reconcileSecret(current); err != nil {
		return nil, err
	}

	if create {
		return current, r.Client.Create(ctx, current)
	}

	if equality.Semantic.DeepEqual(before, current) {
		return current, nil
	}

	return current, r.Client.Patch(ctx, current, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
}

// ensureRouteProbeEndpoint publishes a ready simulator backend for the native Route target Service.
func (r *HostedControlPlaneReconciler) ensureRouteProbeEndpoint(
	ctx context.Context, cp *hypershiftv1.HostedControlPlane, serviceName string,
) error {
	address, err := netip.ParseAddr(r.SimulatorPodIP)
	if err != nil || !address.Is4() {
		return fmt.Errorf("simulator Pod IP must be an IPv4 address")
	}

	service := &corev1.Service{}
	key := types.NamespacedName{Namespace: cp.Namespace, Name: serviceName}
	if err := r.APIReader.Get(ctx, key, service); err != nil {
		return err
	}

	if !ownsControlPlane(service, cp) {
		return fmt.Errorf("service %s/%s belongs to another control plane", key.Namespace, key.Name)
	}

	endpointSlice := &discoveryv1.EndpointSlice{
		Namespace: cp.Namespace, Name: "caas-route-" + serviceName,
	}

	err = r.APIReader.Get(ctx, client.ObjectKeyFromObject(endpointSlice), endpointSlice)
	create := apierrors.IsNotFound(err)
	if err != nil && !create {
		return err
	}

	if create {
		endpointSlice = &discoveryv1.EndpointSlice{
			Namespace: cp.Namespace, Name: "caas-route-" + serviceName,
		}
		if err := controllerutil.SetControllerReference(cp, endpointSlice, r.Client.Scheme()); err != nil {
			return err
		}
	} else if !kube.MatchesController(endpointSlice, cp, hypershiftv1.GroupVersion.WithKind("HostedControlPlane")) {
		return fmt.Errorf(
			"EndpointSlice %s/%s belongs to another HostedControlPlane",
			endpointSlice.Namespace,
			endpointSlice.Name,
		)
	}

	before := endpointSlice.DeepCopy()
	if endpointSlice.Labels == nil {
		endpointSlice.Labels = make(map[string]string)
	}

	endpointSlice.Labels[discoveryv1.LabelServiceName] = service.Name
	endpointSlice.Labels[discoveryv1.LabelManagedBy] = "osac-provider-simulator"
	endpointSlice.AddressType = discoveryv1.AddressTypeIPv4

	endpointSlice.Ports = make([]discoveryv1.EndpointPort, 0, len(service.Spec.Ports))
	for _, servicePort := range service.Spec.Ports {
		protocol := servicePort.Protocol
		if protocol == "" {
			protocol = corev1.ProtocolTCP
		}

		port := int32(routeTLSListenerPort)
		endpointPort := discoveryv1.EndpointPort{Protocol: &protocol, Port: &port}

		if servicePort.Name != "" {
			name := servicePort.Name
			endpointPort.Name = &name
		}

		endpointSlice.Ports = append(endpointSlice.Ports, endpointPort)
	}

	endpointSlice.Endpoints = []discoveryv1.Endpoint{{
		Addresses:  []string{address.String()},
		Conditions: discoveryv1.EndpointConditions{Ready: new(true)},
	}}
	if create {
		return r.Client.Create(ctx, endpointSlice)
	}

	if equality.Semantic.DeepEqual(before.Labels, endpointSlice.Labels) &&
		before.AddressType == endpointSlice.AddressType &&
		equality.Semantic.DeepEqual(before.Ports, endpointSlice.Ports) &&
		equality.Semantic.DeepEqual(before.Endpoints, endpointSlice.Endpoints) {
		return nil
	}

	return r.Client.Patch(ctx, endpointSlice, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
}

// addRouteProbePort exposes the simulator listener on the standard HTTPS Route hostname.
func addRouteProbePort(service *corev1.Service) error {
	for _, port := range service.Spec.Ports {
		if port.Name == managementRouteProbePortName {
			if port.Port != 443 || port.TargetPort != intstr.FromInt(routeTLSListenerPort) {
				return fmt.Errorf("service %s/%s has a conflicting Route probe port", service.Namespace, service.Name)
			}

			return nil
		}

		if port.Port == 443 {
			return fmt.Errorf("service %s/%s already uses port 443", service.Namespace, service.Name)
		}
	}

	service.Spec.Ports = append(service.Spec.Ports, corev1.ServicePort{
		Name: managementRouteProbePortName, Port: 443, Protocol: corev1.ProtocolTCP,
		TargetPort: intstr.FromInt(routeTLSListenerPort),
	})

	return nil
}

// routeHostname returns the configured Route hostname when one is present.
func routeHostname(strategy *hypershiftv1.ServicePublishingStrategy) string {
	if strategy.Route == nil {
		return ""
	}

	return strategy.Route.Hostname
}

// publishRouteCertificate installs the Route's HCP-owned TLS identity in the listener.
func (r *HostedControlPlaneReconciler) publishRouteCertificate(route *routev1.Route, secret *corev1.Secret) error {
	if r.RouteTLS == nil {
		return fmt.Errorf("route TLS server is required")
	}

	certificate, err := tls.X509KeyPair(secret.Data[corev1.TLSCertKey], secret.Data[corev1.TLSPrivateKeyKey])
	if err != nil {
		return fmt.Errorf("parse serving certificate %s/%s: %w", secret.Namespace, secret.Name, err)
	}

	return r.RouteTLS.SetCertificate(
		types.NamespacedName{Namespace: route.Namespace, Name: route.Name}, route.Spec.Host, certificate,
	)
}

// removeRouteCertificate stops serving TLS after the HCP no longer publishes a Route.
func (r *HostedControlPlaneReconciler) removeRouteCertificate(route types.NamespacedName) {
	if r.RouteTLS != nil {
		r.RouteTLS.RemoveRoute(route)
	}
}

// ensureIgnitionServingCertificate signs the passthrough Route host using the ignition CA.
func (r *HostedControlPlaneReconciler) ensureIgnitionServingCertificate(
	ctx context.Context, cp *hypershiftv1.HostedControlPlane, route *routev1.Route,
) error {
	if route.Spec.Host == "" {
		return nil
	}

	ca := &corev1.Secret{}
	if err := r.APIReader.Get(ctx, client.ObjectKey{Namespace: cp.Namespace, Name: ignitionCASecretName}, ca); err != nil {
		return err
	}

	if !ownsControlPlane(ca, cp) {
		return fmt.Errorf("secret %s/%s belongs to another control plane", ca.Namespace, ca.Name)
	}

	servingCert, err := r.ensurePKISecret(ctx, cp, ignitionServingSecretName, func(secret *corev1.Secret) error {
		secret.Type = corev1.SecretTypeTLS

		return certs.ReconcileSignedCert(
			secret, ca, "ignition-server", []string{"openshift"}, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
			corev1.TLSCertKey, corev1.TLSPrivateKeyKey, "", []string{route.Spec.Host}, nil,
			func(options *certs.CAOpts) {
				options.CASignerCertMapKey = corev1.TLSCertKey
				options.CASignerKeyMapKey = corev1.TLSPrivateKeyKey
			},
		)
	})
	if err != nil {
		return err
	}

	return r.publishRouteCertificate(route, servingCert)
}

// removePublishedRouteCertificates clears the listener identities when an HCP is deleted.
func (r *HostedControlPlaneReconciler) removePublishedRouteCertificates(cp *hypershiftv1.HostedControlPlane) {
	for _, name := range []string{"oauth", "konnectivity-server", "ignition-server"} {
		r.removeRouteCertificate(types.NamespacedName{Namespace: cp.Namespace, Name: name})
	}
}
