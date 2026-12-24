// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package routeadmission

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	routev1 "github.com/openshift/api/route/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

var _ = Describe("Route admission", func() {
	var (
		ctx      context.Context
		c        client.Client
		r        *Reconciler
		route    *routev1.Route
		service  *corev1.Service
		endSlice *discoveryv1.EndpointSlice
	)

	BeforeEach(func() {
		ctx = context.Background()
		scheme := runtime.NewScheme()
		Expect(routev1.Install(scheme)).To(Succeed())
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		Expect(discoveryv1.AddToScheme(scheme)).To(Succeed())

		route = &routev1.Route{
			Namespace: "hcp", Name: "oauth",
			Spec: routev1.RouteSpec{
				Host: "oauth-openshift.hcp.localhost",
				To:   routev1.RouteTargetReference{Kind: "Service", Name: "oauth-openshift"},
				Port: &routev1.RoutePort{TargetPort: intstr.FromString("https")},
				TLS:  &routev1.TLSConfig{Termination: routev1.TLSTerminationPassthrough},
			},
		}
		service = &corev1.Service{
			Namespace: "hcp", Name: "oauth-openshift",
			Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{
				{Name: "https", Port: 6443, TargetPort: intstr.FromInt32(9443)},
				{Name: "route-probe", Port: 443, TargetPort: intstr.FromInt32(9443)},
			}},
		}
		endSlice = &discoveryv1.EndpointSlice{
			Namespace: "hcp", Name: "oauth-openshift", Labels: map[string]string{
				discoveryv1.LabelServiceName: service.Name,
			},
			AddressType: discoveryv1.AddressTypeIPv4,
			Ports:       []discoveryv1.EndpointPort{{Name: new("https"), Port: new(int32(9443))}},
			Endpoints: []discoveryv1.Endpoint{
				{Addresses: []string{"10.0.0.9"}, Conditions: discoveryv1.EndpointConditions{Ready: new(false)}},
			},
		}
		c = fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&routev1.Route{}).
			WithObjects(route, service, endSlice).Build()
		r = &Reconciler{Client: c}
	})

	It("waits for a ready endpoint before admitting a Route", func() {
		request := reconcile.Request{Namespace: route.Namespace, Name: route.Name}
		_, err := r.Reconcile(ctx, request)
		Expect(err).NotTo(HaveOccurred())
		Expect(c.Get(ctx, request.NamespacedName, route)).To(Succeed())
		Expect(route.Status.Ingress).To(BeEmpty())

		endSlice.Endpoints[0].Conditions.Ready = new(true)
		Expect(c.Update(ctx, endSlice)).To(Succeed())
		_, err = r.Reconcile(ctx, request)
		Expect(err).NotTo(HaveOccurred())
		Expect(c.Get(ctx, request.NamespacedName, route)).To(Succeed())
		Expect(route.Status.Ingress).To(ContainElement(HaveField("RouterName", routerName)))
		Expect(route.Status.Ingress).To(ContainElement(HaveField("Host", route.Spec.Host)))
	})

	It("preserves other routers' status and removes its entry when the backend is unavailable", func() {
		route.Status.Ingress = []routev1.RouteIngress{{
			Host: route.Spec.Host, RouterName: "another-router",
			Conditions: []routev1.RouteIngressCondition{{Type: routev1.RouteAdmitted, Status: corev1.ConditionTrue}},
		}}
		endSlice.Endpoints[0].Conditions.Ready = new(true)
		Expect(c.Update(ctx, endSlice)).To(Succeed())
		Expect(c.Status().Update(ctx, route)).To(Succeed())

		request := reconcile.Request{Namespace: route.Namespace, Name: route.Name}
		_, err := r.Reconcile(ctx, request)
		Expect(err).NotTo(HaveOccurred())
		Expect(c.Get(ctx, request.NamespacedName, route)).To(Succeed())
		Expect(route.Status.Ingress).To(HaveLen(2))
		Expect(route.Status.Ingress).To(ContainElement(HaveField("RouterName", routerName)))
		Expect(route.Status.Ingress).To(ContainElement(HaveField("RouterName", "another-router")))

		endSlice.Endpoints[0].Conditions.Ready = new(false)
		Expect(c.Update(ctx, endSlice)).To(Succeed())
		_, err = r.Reconcile(ctx, request)
		Expect(err).NotTo(HaveOccurred())
		Expect(c.Get(ctx, request.NamespacedName, route)).To(Succeed())
		Expect(route.Status.Ingress).To(HaveLen(1))
		Expect(route.Status.Ingress[0].RouterName).To(Equal("another-router"))
	})

	It("does not admit Routes outside the local passthrough boundary", func() {
		route.Spec.Host = "oauth.example.test"
		request := reconcile.Request{Namespace: route.Namespace, Name: route.Name}
		_, err := r.Reconcile(ctx, request)
		Expect(err).NotTo(HaveOccurred())
		Expect(c.Get(ctx, request.NamespacedName, route)).To(Succeed())
		Expect(route.Status.Ingress).To(BeEmpty())

		route.Spec.Host = "oauth-openshift.hcp.localhost"
		route.Spec.TLS.Termination = routev1.TLSTerminationEdge
		Expect(c.Update(ctx, route)).To(Succeed())
		_, err = r.Reconcile(ctx, request)
		Expect(err).NotTo(HaveOccurred())
		Expect(c.Get(ctx, request.NamespacedName, route)).To(Succeed())
		Expect(route.Status.Ingress).To(BeEmpty())
	})

	It("maps EndpointSlice changes to Routes by the Service-name label", func() {
		requests := r.routesForBackend(ctx, endSlice)
		Expect(requests).To(ConsistOf(reconcile.Request{
			Namespace: route.Namespace, Name: route.Name,
		}))
	})
})
