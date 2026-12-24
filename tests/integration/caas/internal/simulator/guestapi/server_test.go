// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package guestapi

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

var _ = Describe("Guest API TLS endpoint", func() {
	It("returns complete Kubernetes discovery metadata for dynamic clients", func() {
		for _, testCase := range []struct {
			path string
			kind string
		}{
			{path: "/api", kind: "APIVersions"},
			{path: "/api/v1", kind: "APIResourceList"},
			{path: "/apis", kind: "APIGroupList"},
			{path: "/apis/operators.coreos.com", kind: "APIGroup"},
			{path: "/apis/operators.coreos.com/v1", kind: "APIResourceList"},
			{path: "/apis/metallb.io/v1beta1", kind: "APIResourceList"},
			{path: "/apis/discovery.k8s.io", kind: "APIGroup"},
			{path: "/apis/discovery.k8s.io/v1", kind: "APIResourceList"},
		} {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, testCase.path, nil)
			Expect(serveDiscovery(recorder, request.URL.Path)).To(BeTrue(), testCase.path)
			Expect(recorder.Code).To(Equal(http.StatusOK), testCase.path)

			metadata := metav1.TypeMeta{}
			Expect(json.Unmarshal(recorder.Body.Bytes(), &metadata)).To(Succeed())
			Expect(metadata.APIVersion).To(Equal("v1"), testCase.path)
			Expect(metadata.Kind).To(Equal(testCase.kind), testCase.path)
		}
	})

	It("serves trusted TLS certificates for each API hostname", func(ctx SpecContext) {
		server, err := NewServer()
		Expect(err).NotTo(HaveOccurred())

		listener, err := net.Listen("tcp", "127.0.0.1:0")
		Expect(err).NotTo(HaveOccurred())

		defer listener.Close()

		serveContext, stop := context.WithCancel(ctx)
		defer stop()

		serveResult := make(chan error, 1)
		go func() {
			serveResult <- server.Serve(serveContext, listener)
		}()

		roots := x509.NewCertPool()
		Expect(roots.AppendCertsFromPEM(server.CertificateAuthority())).To(BeTrue())

		for _, serverName := range []string{"api.first.example.test", "api.second.example.test"} {
			connection, dialErr := tls.DialWithDialer(&net.Dialer{Timeout: time.Second}, "tcp", listener.Addr().String(),
				&tls.Config{ServerName: serverName, RootCAs: roots, MinVersion: tls.VersionTLS12})
			Expect(dialErr).NotTo(HaveOccurred())

			if dialErr != nil {
				return
			}

			Expect(connection.ConnectionState().PeerCertificates[0].VerifyHostname(serverName)).To(Succeed())
			Expect(connection.Close()).To(Succeed())
		}

		stop()
		Eventually(serveResult).WithTimeout(2 * time.Second).Should(Receive(BeNil()))
	})

	It("serves the guest resources required by managed ingress configuration", func(ctx SpecContext) {
		server, err := NewServer()
		Expect(err).NotTo(HaveOccurred())

		listener, err := net.Listen("tcp", "127.0.0.1:0")
		Expect(err).NotTo(HaveOccurred())

		defer listener.Close()

		serveContext, stop := context.WithCancel(ctx)
		defer stop()

		serveResult := make(chan error, 1)
		go func() { serveResult <- server.Serve(serveContext, listener) }()

		config := &rest.Config{
			Host:               "https://" + listener.Addr().String(),
			ContentType:        "application/json",
			AcceptContentTypes: "application/json",
			CAData:             server.CertificateAuthority(),
			ServerName:         "api.cluster.example.test",
		}
		kubeClient, err := kubernetes.NewForConfig(config)
		Expect(err).NotTo(HaveOccurred())

		pods, err := kubeClient.CoreV1().Pods("kube-system").List(ctx, metav1.ListOptions{
			LabelSelector: "app=konnectivity-agent",
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(pods.Items).To(HaveLen(1))
		Expect(pods.Items[0].Status.Phase).To(Equal(corev1.PodRunning))

		nodes, err := kubeClient.CoreV1().Nodes().List(ctx, metav1.ListOptions{Limit: 100})
		Expect(err).NotTo(HaveOccurred())
		Expect(nodes.Items).To(HaveLen(1))
		Expect(nodes.Items[0].Status.Conditions).To(ContainElement(HaveField("Type", corev1.NodeReady)))

		transport := &http.Transport{TLSClientConfig: &tls.Config{
			RootCAs: x509.NewCertPool(), ServerName: "api.cluster.example.test", MinVersion: tls.VersionTLS12,
		}}

		Expect(transport.TLSClientConfig.RootCAs.AppendCertsFromPEM(server.CertificateAuthority())).To(BeTrue())
		httpClient := &http.Client{Transport: transport, Timeout: time.Second}
		defer transport.CloseIdleConnections()

		_, err = kubeClient.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{
			Name: "metallb-system",
		}, metav1.CreateOptions{})
		Expect(err).NotTo(HaveOccurred())

		Expect(
			createGuestAPIResource(
				ctx,
				httpClient,
				config.Host+"/apis/metallb.io/v1beta1/namespaces/metallb-system/ipaddresspools",
				map[string]any{
					"apiVersion": "metallb.io/v1beta1",
					"kind":       "IPAddressPool",
					"metadata":   map[string]any{"name": "ingress-ipaddresspool"},
					"spec":       map[string]any{"addresses": []string{"198.51.100.18-198.51.100.18"}},
				},
			),
		).To(Succeed())
		Expect(
			createGuestAPIResource(
				ctx,
				httpClient,
				config.Host+"/apis/metallb.io/v1beta1/namespaces/metallb-system/l2advertisements",
				map[string]any{
					"apiVersion": "metallb.io/v1beta1",
					"kind":       "L2Advertisement",
					"metadata":   map[string]any{"name": "ingress-l2-advertisement"},
					"spec":       map[string]any{"ipAddressPools": []string{"ingress-ipaddresspool"}},
				},
			),
		).To(Succeed())

		ingress, err := kubeClient.CoreV1().Services("openshift-ingress").Create(ctx, &corev1.Service{
			Name:        "external-ingress",
			Annotations: map[string]string{"metallb.universe.tf/address-pool": "ingress-ipaddresspool"},
			Spec: corev1.ServiceSpec{
				Type:  corev1.ServiceTypeLoadBalancer,
				Ports: []corev1.ServicePort{{Name: "https", Port: 443}},
			},
		}, metav1.CreateOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(ingress.Status.LoadBalancer.Ingress).To(ConsistOf(corev1.LoadBalancerIngress{IP: "198.51.100.18"}))

		endpointSlices, err := kubeClient.DiscoveryV1().EndpointSlices("openshift-ingress").List(ctx, metav1.ListOptions{
			LabelSelector: "kubernetes.io/service-name=external-ingress",
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(endpointSlices.Items).To(HaveLen(1))
		Expect(endpointSlices.Items[0].AddressType).To(Equal(discoveryv1.AddressTypeIPv4))
		Expect(endpointSlices.Items[0].Endpoints).To(HaveLen(1))
		Expect(endpointSlices.Items[0].Endpoints[0].Conditions.Ready).NotTo(BeNil())
		Expect(*endpointSlices.Items[0].Endpoints[0].Conditions.Ready).To(BeTrue())
		Expect(endpointSlices.Items[0].Ports).To(HaveLen(2))

		response, err := httpClient.Get(config.Host + "/apis/metallb.io/v1beta1")
		Expect(err).NotTo(HaveOccurred())

		defer response.Body.Close()

		Expect(response.StatusCode).To(Equal(http.StatusOK))

		var discovery metav1.APIResourceList

		Expect(json.NewDecoder(response.Body).Decode(&discovery)).To(Succeed())
		Expect(discovery.APIResources).To(ContainElement(HaveField("Name", "ipaddresspools")))

		stop()
		Eventually(serveResult).WithTimeout(2 * time.Second).Should(Receive(BeNil()))
	})

	It("reuses its CA after a simulator restart", func(ctx SpecContext) {
		scheme := runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		kubeClient := fake.NewClientBuilder().WithScheme(scheme).Build()

		first, err := EnsureServer(ctx, kubeClient, "osac")
		Expect(err).NotTo(HaveOccurred())
		second, err := EnsureServer(ctx, kubeClient, "osac")
		Expect(err).NotTo(HaveOccurred())
		Expect(second.CertificateAuthority()).To(Equal(first.CertificateAuthority()))

		certificate, err := second.certificate(&tls.ClientHelloInfo{ServerName: "api.cluster.example.test"})
		Expect(err).NotTo(HaveOccurred())

		roots := x509.NewCertPool()
		Expect(roots.AppendCertsFromPEM(second.CertificateAuthority())).To(BeTrue())
		_, err = certificate.Leaf.Verify(x509.VerifyOptions{
			Roots: roots, DNSName: "api.cluster.example.test", KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		})
		Expect(err).NotTo(HaveOccurred())
	})

	It("refuses an existing CA Secret that is not simulator-owned", func(ctx SpecContext) {
		scheme := runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())

		secret := &corev1.Secret{
			Namespace: "osac",
			Name:      authorityName,
		}
		kubeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(secret).Build()

		_, err := EnsureServer(ctx, kubeClient, "osac")
		Expect(err).To(MatchError(ContainSubstring("not owned by the simulator")))
	})
})

func createGuestAPIResource(ctx context.Context, httpClient *http.Client, endpoint string, object any) error {
	body, err := json.Marshal(object)
	if err != nil {
		return fmt.Errorf("encode guest resource: %w", err)
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create guest resource request: %w", err)
	}

	request.Header.Set("Content-Type", "application/json")

	response, err := httpClient.Do(request)
	if err != nil {
		return fmt.Errorf("create guest resource: %w", err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusCreated {
		return fmt.Errorf("create guest resource returned HTTP %d", response.StatusCode)
	}

	return nil
}
