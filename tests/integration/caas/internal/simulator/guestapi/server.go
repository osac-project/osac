// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

// Package guestapi serves the TLS boundary used to verify simulated CaaS API publication.
package guestapi

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	listenPort         = "6443"
	caCertificateAge   = 10 * 365 * 24 * time.Hour
	leafCertificateAge = 365 * 24 * time.Hour
	authorityName      = "osac-provider-simulator-guest-api-ca"
	managedByLabel     = "app.kubernetes.io/managed-by"
	managedByValue     = "osac-provider-simulator"
)

// Server serves a TLS-only guest API endpoint using the persisted simulator test CA.
type Server struct {
	caCertificate   *x509.Certificate
	caKey           *ecdsa.PrivateKey
	caBundle        []byte
	mu              sync.Mutex
	certificates    map[string]*tls.Certificate
	resources       map[resourceKey]*apiObject
	resourceMu      sync.RWMutex
	resourceVersion int64
}

// NewServer creates a local certificate authority for simulated API TLS handshakes.
func NewServer() (*Server, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate guest API CA key: %w", err)
	}

	serial, err := randomSerial()
	if err != nil {
		return nil, fmt.Errorf("generate guest API CA serial number: %w", err)
	}

	now := time.Now()
	root := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "OSAC CaaS test API root"},
		NotBefore:             now.Add(-time.Minute),
		NotAfter:              now.Add(caCertificateAge),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
	}

	encoded, err := x509.CreateCertificate(rand.Reader, root, root, &key.PublicKey, key)
	if err != nil {
		return nil, fmt.Errorf("create guest API CA certificate: %w", err)
	}

	certificate, err := x509.ParseCertificate(encoded)
	if err != nil {
		return nil, fmt.Errorf("parse guest API CA certificate: %w", err)
	}

	return serverWithCA(certificate, key, pemCertificate(encoded)), nil
}

// EnsureServer loads the stable API root from a Kubernetes Secret or creates it once.
func EnsureServer(ctx context.Context, kubeClient client.Client, namespace string) (*Server, error) {
	key := client.ObjectKey{Namespace: namespace, Name: authorityName}
	secret := &corev1.Secret{}
	if err := kubeClient.Get(ctx, key, secret); err == nil {
		return serverFromSecret(secret)
	} else if !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("read guest API CA Secret: %w", err)
	}

	server, err := NewServer()
	if err != nil {
		return nil, err
	}

	privateKey, err := x509.MarshalPKCS8PrivateKey(server.caKey)
	if err != nil {
		return nil, fmt.Errorf("encode guest API CA key: %w", err)
	}

	secret = &corev1.Secret{
		Namespace: namespace,
		Name:      authorityName,
		Labels:    map[string]string{managedByLabel: managedByValue},
		Type:      corev1.SecretTypeTLS,
		Data: map[string][]byte{
			corev1.TLSCertKey:       server.CertificateAuthority(),
			corev1.TLSPrivateKeyKey: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privateKey}),
		},
	}
	if err := kubeClient.Create(ctx, secret); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			return nil, fmt.Errorf("create guest API CA Secret: %w", err)
		}

		secret = &corev1.Secret{}
		if getErr := kubeClient.Get(ctx, key, secret); getErr != nil {
			return nil, fmt.Errorf("read concurrently created guest API CA Secret: %w", getErr)
		}

		return serverFromSecret(secret)
	}

	return server, nil
}

// serverFromSecret validates and loads a simulator-owned CA keypair.
func serverFromSecret(secret *corev1.Secret) (*Server, error) {
	if secret.Labels[managedByLabel] != managedByValue {
		return nil, fmt.Errorf("guest API CA Secret %s/%s is not owned by the simulator",
			secret.Namespace, secret.Name)
	}

	pair, err := tls.X509KeyPair(secret.Data[corev1.TLSCertKey], secret.Data[corev1.TLSPrivateKeyKey])
	if err != nil {
		return nil, fmt.Errorf("parse guest API CA Secret: %w", err)
	}

	if pair.Leaf == nil {
		pair.Leaf, err = x509.ParseCertificate(pair.Certificate[0])
		if err != nil {
			return nil, fmt.Errorf("parse guest API CA certificate: %w", err)
		}
	}

	if !pair.Leaf.IsCA || pair.Leaf.CheckSignatureFrom(pair.Leaf) != nil {
		return nil, fmt.Errorf("guest API CA Secret must contain a self-signed CA certificate")
	}

	key, ok := pair.PrivateKey.(*ecdsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("guest API CA Secret key must use ECDSA")
	}

	return serverWithCA(pair.Leaf, key, bytes.Clone(secret.Data[corev1.TLSCertKey])), nil
}

// serverWithCA creates a TLS endpoint around an already validated certificate authority.
func serverWithCA(certificate *x509.Certificate, key *ecdsa.PrivateKey, bundle []byte) *Server {
	return &Server{
		caCertificate: certificate,
		caKey:         key,
		caBundle:      bytes.Clone(bundle),
		certificates:  make(map[string]*tls.Certificate),
		resources:     initialResources(),
	}
}

// CertificateAuthority returns the public root trusted by generated guest kubeconfigs.
func (s *Server) CertificateAuthority() []byte {
	return bytes.Clone(s.caBundle)
}

// Run listens on the simulator Pod IP for management API TLS probes.
func (s *Server) Run(ctx context.Context, podIP string) error {
	address := net.JoinHostPort(podIP, listenPort)

	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", address)
	if err != nil {
		return fmt.Errorf("listen for guest API probes on %s: %w", address, err)
	}
	defer listener.Close()

	return s.Serve(ctx, listener)
}

// Serve handles TLS probes on a listener and shuts down when its context ends.
func (s *Server) Serve(ctx context.Context, listener net.Listener) error {
	server := &http.Server{
		Handler:           http.HandlerFunc(s.serveKubernetesAPI),
		TLSConfig:         &tls.Config{GetCertificate: s.certificate, MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: 5 * time.Second,
	}
	serveDone := make(chan struct{})

	go func() {
		select {
		case <-ctx.Done():
			shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()

			_ = server.Shutdown(shutdown)
		case <-serveDone:
		}
	}()

	err := server.Serve(tls.NewListener(listener, server.TLSConfig))

	close(serveDone)

	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}

	return err
}

// certificate selects a leaf certificate whose DNS name matches the client's SNI.
func (s *Server) certificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	name := strings.TrimSuffix(strings.ToLower(hello.ServerName), ".")
	if name == "" || len(name) > 253 || net.ParseIP(name) != nil || strings.ContainsAny(name, " /\\:") {
		return nil, fmt.Errorf("guest API probe requires a DNS server name")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if certificate := s.certificates[name]; certificate != nil {
		return certificate, nil
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate guest API certificate key: %w", err)
	}

	serial, err := randomSerial()
	if err != nil {
		return nil, fmt.Errorf("generate guest API certificate serial number: %w", err)
	}

	now := time.Now()
	leaf := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: name},
		DNSNames:     []string{name},
		NotBefore:    now.Add(-time.Minute),
		NotAfter:     now.Add(leafCertificateAge),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}

	encoded, err := x509.CreateCertificate(rand.Reader, leaf, s.caCertificate, &key.PublicKey, s.caKey)
	if err != nil {
		return nil, fmt.Errorf("create guest API certificate: %w", err)
	}

	parsed, err := x509.ParseCertificate(encoded)
	if err != nil {
		return nil, fmt.Errorf("parse guest API certificate: %w", err)
	}

	certificate := &tls.Certificate{
		Certificate: [][]byte{encoded, s.caCertificate.Raw},
		PrivateKey:  key,
		Leaf:        parsed,
	}
	s.certificates[name] = certificate

	return certificate, nil
}

// randomSerial returns a positive serial number suitable for a test certificate.
func randomSerial() (*big.Int, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, err
	}

	return serial.Add(serial, big.NewInt(1)), nil
}

// pemCertificate encodes one X.509 certificate for kubeconfig trust data.
func pemCertificate(encoded []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: encoded})
}
