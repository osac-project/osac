// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package cpo

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	routev1 "github.com/openshift/api/route/v1"
	hypershiftv1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/osac-project/osac/tests/integration/caas/internal/simulator/kube"
)

var _ = Describe("Management Route publication", func() {
	var (
		cp       *hypershiftv1.HostedControlPlane
		c        client.Client
		r        *HostedControlPlaneReconciler
		routeTLS *RouteTLSServer
		scheme   *runtime.Scheme
	)

	BeforeEach(func() {
		scheme = runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		Expect(discoveryv1.AddToScheme(scheme)).To(Succeed())
		Expect(routev1.Install(scheme)).To(Succeed())
		Expect(hypershiftv1.AddToScheme(scheme)).To(Succeed())

		cp = &hypershiftv1.HostedControlPlane{
			Namespace: "tenant-cluster", Name: "cluster", UID: "hcp-uid",
			Spec: hypershiftv1.HostedControlPlaneSpec{Services: []hypershiftv1.ServicePublishingStrategyMapping{
				{
					Service: hypershiftv1.OAuthServer, Type: hypershiftv1.Route,
					Route: &hypershiftv1.RoutePublishingStrategy{Hostname: "oauth-openshift.tenant-cluster.localhost"},
				},
				{
					Service: hypershiftv1.Konnectivity, Type: hypershiftv1.Route,
					Route: &hypershiftv1.RoutePublishingStrategy{Hostname: "konnectivity-server.tenant-cluster.localhost"},
				},
				{
					Service: hypershiftv1.Ignition, Type: hypershiftv1.Route,
					Route: &hypershiftv1.RoutePublishingStrategy{Hostname: "ignition-server-proxy.tenant-cluster.localhost"},
				},
			}},
		}
		c = fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&routev1.Route{}).Build()
		routeTLS = NewRouteTLSServer()
		r = &HostedControlPlaneReconciler{
			Client: c, APIReader: c, SimulatorPodIP: "10.0.0.20", GuestAPIAddress: "10.0.0.20",
			DefaultIngressDomain: "apps.localhost", RouteTLS: routeTLS,
		}
	})

	It("publishes OAuth and Konnectivity Routes with trusted reachable TLS backends", func(ctx SpecContext) {
		Expect(r.ensureManagementRoutes(ctx, cp)).To(Succeed())

		for _, expected := range []struct {
			serviceName string
			routeName   string
			host        string
			port        int32
			caName      string
			caKey       string
			certName    string
		}{
			{
				serviceName: "oauth-openshift", routeName: "oauth", host: "oauth-openshift.tenant-cluster.localhost",
				port: 6443, caName: oauthRootCASecretName, caKey: "ca.crt", certName: oauthServingSecretName,
			},
			{
				serviceName: "konnectivity-server", routeName: "konnectivity-server",
				host: "konnectivity-server.tenant-cluster.localhost",
				port: 8091, caName: konnectivityCASecretName, caKey: "ca.crt", certName: konnectivityServingSecret,
			},
		} {
			service := &corev1.Service{}
			Expect(c.Get(ctx, types.NamespacedName{Namespace: cp.Namespace, Name: expected.serviceName}, service)).To(Succeed())
			Expect(service.Spec.Ports[0].Port).To(Equal(expected.port))
			Expect(service.Spec.Ports[0].Name).To(Equal("https"))
			Expect(service.Spec.Ports).To(ContainElement(HaveField("Name", managementRouteProbePortName)))
			Expect(kube.MatchesController(service, cp, hypershiftv1.GroupVersion.WithKind("HostedControlPlane"))).To(BeTrue())

			route := &routev1.Route{}
			Expect(c.Get(ctx, types.NamespacedName{Namespace: cp.Namespace, Name: expected.routeName}, route)).To(Succeed())
			Expect(route.Spec.Host).To(Equal(expected.host))
			Expect(route.Spec.To.Name).To(Equal(expected.serviceName))
			Expect(route.Spec.TLS.Termination).To(Equal(routev1.TLSTerminationPassthrough))

			endpointSlice := &discoveryv1.EndpointSlice{}
			Expect(
				c.Get(
					ctx,
					types.NamespacedName{Namespace: cp.Namespace, Name: "caas-route-" + expected.serviceName},
					endpointSlice,
				),
			).To(Succeed())
			Expect(endpointSlice.Endpoints).To(ContainElement(HaveField("Addresses", ContainElement("10.0.0.20"))))
			Expect(*endpointSlice.Endpoints[0].Conditions.Ready).To(BeTrue())
			Expect(*endpointSlice.Ports[0].Port).To(Equal(int32(routeTLSListenerPort)))

			ca := &corev1.Secret{}
			Expect(c.Get(ctx, types.NamespacedName{Namespace: cp.Namespace, Name: expected.caName}, ca)).To(Succeed())

			serving := &corev1.Secret{}
			Expect(c.Get(ctx, types.NamespacedName{Namespace: cp.Namespace, Name: expected.certName}, serving)).To(Succeed())
			verifyRouteCertificate(ctx, routeTLS, route, ca.Data[expected.caKey], serving)
		}
	})

	It("publishes ignition TLS before exposing a ready Route backend", func(ctx SpecContext) {
		Expect(r.ensureIgnition(ctx, cp)).To(Succeed())

		route := &routev1.Route{}
		key := types.NamespacedName{Namespace: cp.Namespace, Name: "ignition-server"}
		Expect(c.Get(ctx, key, route)).To(Succeed())
		Expect(route.Spec.Host).To(Equal("ignition-server-proxy.tenant-cluster.localhost"))
		Expect(route.Status.Ingress).To(BeEmpty())

		ca := &corev1.Secret{}
		caKey := types.NamespacedName{Namespace: cp.Namespace, Name: ignitionCASecretName}
		Expect(c.Get(ctx, caKey, ca)).To(Succeed())

		serving := &corev1.Secret{}
		servingKey := types.NamespacedName{Namespace: cp.Namespace, Name: ignitionServingSecretName}
		Expect(c.Get(ctx, servingKey, serving)).To(Succeed())
		verifyRouteCertificate(ctx, routeTLS, route, ca.Data[corev1.TLSCertKey], serving)

		endpointSlice := &discoveryv1.EndpointSlice{}
		Expect(c.Get(ctx, types.NamespacedName{
			Namespace: cp.Namespace, Name: "caas-route-ignition-server-proxy",
		}, endpointSlice)).To(Succeed())
		Expect(*endpointSlice.Endpoints[0].Conditions.Ready).To(BeTrue())

		// Once admission is observed, reconciliation keeps the published identity stable.
		route.Status.Ingress = []routev1.RouteIngress{{
			Host: route.Spec.Host, RouterName: "osac-caas",
			Conditions: []routev1.RouteIngressCondition{{Type: routev1.RouteAdmitted, Status: corev1.ConditionTrue}},
		}}
		Expect(c.Status().Update(ctx, route)).To(Succeed())
		Expect(r.ensureIgnition(ctx, cp)).To(Succeed())

		updatedServing := &corev1.Secret{}
		Expect(c.Get(ctx, servingKey, updatedServing)).To(Succeed())
		Expect(updatedServing.Data).To(Equal(serving.Data))
	})
})

// verifyRouteCertificate checks the secret's trust chain and the identity served for its Route host.
func verifyRouteCertificate(
	ctx SpecContext, server *RouteTLSServer, route *routev1.Route, caPEM []byte, secret *corev1.Secret,
) {
	roots := x509.NewCertPool()
	Expect(roots.AppendCertsFromPEM(caPEM)).To(BeTrue())

	certificate, err := tls.X509KeyPair(secret.Data[corev1.TLSCertKey], secret.Data[corev1.TLSPrivateKeyKey])
	Expect(err).NotTo(HaveOccurred())
	leaf, err := x509.ParseCertificate(certificate.Certificate[0])
	Expect(err).NotTo(HaveOccurred())
	_, err = leaf.Verify(
		x509.VerifyOptions{Roots: roots, DNSName: route.Spec.Host, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}},
	)
	Expect(err).NotTo(HaveOccurred())

	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	Expect(err).NotTo(HaveOccurred())

	serverContext, cancel := context.WithCancel(ctx)
	finished := make(chan error, 1)
	go func() {
		finished <- server.Serve(serverContext, listener)
	}()

	dialer := &tls.Dialer{Config: &tls.Config{
		ServerName: route.Spec.Host, RootCAs: roots, MinVersion: tls.VersionTLS12,
	}}
	connection, err := dialer.DialContext(ctx, "tcp", listener.Addr().String())
	Expect(err).NotTo(HaveOccurred())
	Expect(connection.Close()).To(Succeed())
	cancel()

	select {
	case err := <-finished:
		Expect(err).NotTo(HaveOccurred())
	case <-time.After(time.Second):
		Fail("Route TLS listener did not stop")
	}
}
