// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package cpo

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/types"
)

var _ = Describe("Management Route TLS listener", func() {
	It("serves the certificate selected by Route hostname", func(ctx SpecContext) {
		host := "oauth.hcp.localhost"
		server, address, roots, cancel := startManagementTLSServer(ctx, host)
		DeferCleanup(cancel)

		dialer := &tls.Dialer{Config: &tls.Config{
			ServerName: host, RootCAs: roots, MinVersion: tls.VersionTLS12,
		}}
		connection, err := dialer.DialContext(ctx, "tcp", address)
		Expect(err).NotTo(HaveOccurred())

		tlsConnection, ok := connection.(*tls.Conn)
		Expect(ok).To(BeTrue())
		Expect(tlsConnection.ConnectionState().VerifiedChains).NotTo(BeEmpty())
		Expect(connection.Close()).To(Succeed())
		Expect(server).NotTo(BeNil())
	})

	It("rejects a hostname without an installed Route certificate", func(ctx SpecContext) {
		_, address, roots, cancel := startManagementTLSServer(ctx, "oauth.hcp.localhost")
		DeferCleanup(cancel)

		dialer := &tls.Dialer{Config: &tls.Config{
			ServerName: "unknown.hcp.localhost", RootCAs: roots,
		}}

		connection, err := dialer.DialContext(ctx, "tcp", address)
		if connection != nil {
			_ = connection.Close()
		}

		Expect(err).To(HaveOccurred())
	})

	It("replaces and removes certificates with their Route identity", func() {
		server := NewRouteTLSServer()
		route := types.NamespacedName{Namespace: "hcp", Name: "oauth"}
		first, _ := managementTestCertificate("oauth.hcp.localhost")
		second, _ := managementTestCertificate("oauth-next.hcp.localhost")

		Expect(server.SetCertificate(route, "oauth.hcp.localhost", first)).To(Succeed())
		Expect(server.SetCertificate(route, "oauth-next.hcp.localhost", second)).To(Succeed())
		_, err := server.certificateFor("oauth.hcp.localhost")
		Expect(err).To(HaveOccurred())
		_, err = server.certificateFor("oauth-next.hcp.localhost")
		Expect(err).NotTo(HaveOccurred())

		server.RemoveRoute(route)
		_, err = server.certificateFor("oauth-next.hcp.localhost")
		Expect(err).To(HaveOccurred())
	})

	It("keeps current certificates when another Route owns the requested hostname", func() {
		server := NewRouteTLSServer()
		oauthRoute := types.NamespacedName{Namespace: "hcp", Name: "oauth"}
		konnectivityRoute := types.NamespacedName{Namespace: "hcp", Name: "konnectivity"}
		oauthCertificate, _ := managementTestCertificate("oauth.hcp.localhost")
		konnectivityCertificate, _ := managementTestCertificate("konnectivity.hcp.localhost")

		Expect(server.SetCertificate(oauthRoute, "oauth.hcp.localhost", oauthCertificate)).To(Succeed())
		Expect(server.SetCertificate(konnectivityRoute, "konnectivity.hcp.localhost", konnectivityCertificate)).To(Succeed())
		Expect(server.SetCertificate(
			oauthRoute, "konnectivity.hcp.localhost", oauthCertificate,
		)).To(MatchError(ContainSubstring("already served")))

		_, err := server.certificateFor("oauth.hcp.localhost")
		Expect(err).NotTo(HaveOccurred())
		_, err = server.certificateFor("konnectivity.hcp.localhost")
		Expect(err).NotTo(HaveOccurred())
	})

	It("normalizes Route hostnames for SNI lookup", func() {
		Expect(normalizeRouteHost("OAuth.HCP.Localhost.")).To(Equal("oauth.hcp.localhost"))
	})
})

// startManagementTLSServer installs one Route identity and serves it on a local listener.
func startManagementTLSServer(
	ctx SpecContext, host string,
) (*RouteTLSServer, string, *x509.CertPool, context.CancelFunc) {
	server := NewRouteTLSServer()
	certificate, root := managementTestCertificate(host)
	Expect(server.SetCertificate(types.NamespacedName{Namespace: "hcp", Name: "route"}, host, certificate)).To(Succeed())

	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	Expect(err).NotTo(HaveOccurred())

	serverContext, cancel := context.WithCancel(ctx)
	finished := make(chan error, 1)
	go func() {
		finished <- server.Serve(serverContext, listener)
	}()

	DeferCleanup(func() {
		cancel()

		select {
		case err := <-finished:
			Expect(err).NotTo(HaveOccurred())
		case <-time.After(time.Second):
			Fail("Route TLS listener did not stop")
		}
	})

	roots := x509.NewCertPool()
	roots.AddCert(root)

	return server, listener.Addr().String(), roots, cancel
}

// managementTestCertificate creates a self-signed TLS identity for one Route host.
func managementTestCertificate(host string) (tls.Certificate, *x509.Certificate) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	Expect(err).NotTo(HaveOccurred())

	now := time.Now()
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: host},
		DNSNames:              []string{host},
		NotBefore:             now.Add(-time.Minute),
		NotAfter:              now.Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	Expect(err).NotTo(HaveOccurred())

	certificatePEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	certificate, err := tls.X509KeyPair(certificatePEM, keyPEM)
	Expect(err).NotTo(HaveOccurred())
	parsed, err := x509.ParseCertificate(der)
	Expect(err).NotTo(HaveOccurred())

	return certificate, parsed
}
