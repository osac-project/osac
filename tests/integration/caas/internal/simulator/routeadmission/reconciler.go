// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

// Package routeadmission models the OpenShift router's Route status for CaaS-local hosts.
package routeadmission

import (
	"context"
	"strings"
	"time"

	routev1 "github.com/openshift/api/route/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/osac-project/osac/tests/integration/caas/internal/simulator/kube"
)

const routerName = "osac-caas"

// Reconciler admits local passthrough Routes after their Service has a ready backend.
type Reconciler struct {
	Client client.Client
}

// Reconcile publishes this simulated router's admission status for a local Route.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	route := &routev1.Route{}
	if err := r.Client.Get(ctx, req.NamespacedName, route); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	admitted, err := r.hasReadyBackend(ctx, route)
	if err != nil {
		return ctrl.Result{}, err
	}

	before := route.DeepCopy()
	if admitted {
		route.Status.Ingress = admitRouterRoute(route.Status.Ingress, route.Spec.Host)
	} else {
		route.Status.Ingress = removeRouterRoute(route.Status.Ingress)
	}

	if equalIngress(route.Status.Ingress, before.Status.Ingress) {
		return ctrl.Result{}, nil
	}

	return ctrl.Result{}, r.Client.Status().Patch(ctx, route, client.MergeFrom(before))
}

// hasReadyBackend checks the native Route target and its Service's ready EndpointSlices.
func (r *Reconciler) hasReadyBackend(ctx context.Context, route *routev1.Route) (bool, error) {
	if !isLocalPassthroughRoute(route) {
		return false, nil
	}

	service := &corev1.Service{}
	serviceKey := types.NamespacedName{Namespace: route.Namespace, Name: route.Spec.To.Name}
	if err := r.Client.Get(ctx, serviceKey, service); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}

		return false, err
	}

	if service.DeletionTimestamp != nil || len(service.Spec.Ports) == 0 {
		return false, nil
	}

	servicePort, found := routeServicePort(route, service)
	if !found {
		return false, nil
	}

	slices := &discoveryv1.EndpointSliceList{}
	if err := r.Client.List(ctx, slices, client.InNamespace(route.Namespace), client.MatchingLabels{
		discoveryv1.LabelServiceName: service.Name,
	}); err != nil {
		return false, err
	}

	for i := range slices.Items {
		if hasReadyEndpoint(&slices.Items[i], servicePort.Name) {
			return true, nil
		}
	}

	return false, nil
}

// isLocalPassthroughRoute limits admission to the CaaS-local Route contract.
func isLocalPassthroughRoute(route *routev1.Route) bool {
	if route.Spec.Host == "" ||
		!strings.HasSuffix(strings.ToLower(strings.TrimSuffix(route.Spec.Host, ".")), ".localhost") {
		return false
	}

	if route.Spec.TLS == nil || route.Spec.TLS.Termination != routev1.TLSTerminationPassthrough {
		return false
	}

	if route.Spec.To.Name == "" || route.Spec.To.Kind != "" && route.Spec.To.Kind != "Service" {
		return false
	}

	return true
}

// routeServicePort resolves the Route's requested Service port or its default first port.
func routeServicePort(route *routev1.Route, service *corev1.Service) (corev1.ServicePort, bool) {
	if len(service.Spec.Ports) == 0 {
		return corev1.ServicePort{}, false
	}

	if route.Spec.Port == nil {
		return service.Spec.Ports[0], true
	}

	target := route.Spec.Port.TargetPort
	if target.Type == intstr.String && target.StrVal == "" || target.Type == intstr.Int && target.IntVal == 0 {
		return service.Spec.Ports[0], true
	}

	for _, candidate := range service.Spec.Ports {
		if target.Type == intstr.String && candidate.Name == target.StrVal ||
			target.Type == intstr.Int && candidate.Port == target.IntVal {
			return candidate, true
		}
	}

	return corev1.ServicePort{}, false
}

// hasReadyEndpoint requires a ready address and the EndpointSlice port for the Service port.
func hasReadyEndpoint(slice *discoveryv1.EndpointSlice, servicePortName string) bool {
	portReady := false

	for _, port := range slice.Ports {
		if servicePortName == "" || port.Name != nil && *port.Name == servicePortName {
			portReady = port.Port != nil && *port.Port > 0
			if portReady {
				break
			}
		}
	}

	if !portReady {
		return false
	}

	for _, endpoint := range slice.Endpoints {
		if endpoint.Conditions.Ready == nil || *endpoint.Conditions.Ready {
			if len(endpoint.Addresses) > 0 {
				return true
			}
		}
	}

	return false
}

// admitRouterRoute publishes this router's admission entry and preserves other routers.
func admitRouterRoute(ingress []routev1.RouteIngress, host string) []routev1.RouteIngress {
	updated := make([]routev1.RouteIngress, 0, len(ingress)+1)
	found := false

	for _, entry := range ingress {
		if entry.RouterName != routerName {
			updated = append(updated, entry)
			continue
		}

		found = true
		entry.Host = host
		entry.Conditions = []routev1.RouteIngressCondition{{
			Type: routev1.RouteAdmitted, Status: corev1.ConditionTrue,
			Reason: "Admitted", Message: "Route has a ready Service backend",
			LastTransitionTime: &metav1.Time{Time: time.Now()},
		}}
		updated = append(updated, entry)
	}

	if !found {
		updated = append(updated, routev1.RouteIngress{
			Host: host, RouterName: routerName,
			Conditions: []routev1.RouteIngressCondition{{
				Type: routev1.RouteAdmitted, Status: corev1.ConditionTrue,
				Reason: "Admitted", Message: "Route has a ready Service backend",
				LastTransitionTime: &metav1.Time{Time: time.Now()},
			}},
		})
	}

	return updated
}

// removeRouterRoute removes this router's admission entry and preserves other routers.
func removeRouterRoute(ingress []routev1.RouteIngress) []routev1.RouteIngress {
	updated := make([]routev1.RouteIngress, 0, len(ingress))
	for _, entry := range ingress {
		if entry.RouterName != routerName {
			updated = append(updated, entry)
		}
	}

	return updated
}

// equalIngress compares status entries without treating a fresh transition timestamp as a change.
func equalIngress(left, right []routev1.RouteIngress) bool {
	if len(left) != len(right) {
		return false
	}

	for i := range left {
		if left[i].Host != right[i].Host || left[i].RouterName != right[i].RouterName ||
			len(left[i].Conditions) != len(right[i].Conditions) {
			return false
		}

		for j := range left[i].Conditions {
			if left[i].Conditions[j].Type != right[i].Conditions[j].Type ||
				left[i].Conditions[j].Status != right[i].Conditions[j].Status ||
				left[i].Conditions[j].Reason != right[i].Conditions[j].Reason ||
				left[i].Conditions[j].Message != right[i].Conditions[j].Message {
				return false
			}
		}
	}

	return true
}

// routesForBackend enqueues local Routes that target a changed Service.
func (r *Reconciler) routesForBackend(ctx context.Context, object client.Object) []reconcile.Request {
	routes := &routev1.RouteList{}
	if err := r.Client.List(ctx, routes, client.InNamespace(object.GetNamespace())); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "list Routes for backend update", "namespace", object.GetNamespace())
		return nil
	}

	serviceName := object.GetName()
	if endpointSlice, ok := object.(*discoveryv1.EndpointSlice); ok {
		serviceName = endpointSlice.Labels[discoveryv1.LabelServiceName]
	}

	if serviceName == "" {
		return nil
	}

	requests := make([]reconcile.Request, 0)

	for i := range routes.Items {
		route := &routes.Items[i]
		if route.Spec.To.Name == serviceName {
			requests = append(requests, reconcile.Request{
				Namespace: route.Namespace, Name: route.Name,
			})
		}
	}

	return requests
}

// SetupWithManager watches Routes and the backend resources that control admission.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).Named("simulated-openshift-router").
		For(&routev1.Route{}).
		Watches(&corev1.Service{}, handler.EnqueueRequestsFromMapFunc(r.routesForBackend)).
		Watches(&discoveryv1.EndpointSlice{}, handler.EnqueueRequestsFromMapFunc(r.routesForBackend)).
		WithOptions(kube.ControllerOptions()).Complete(r)
}
