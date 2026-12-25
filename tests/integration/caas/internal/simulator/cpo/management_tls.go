// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package cpo

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/types"
)

const routeTLSListenerPort = 9443

// RouteTLSServer serves TLS certificates for simulated management Routes.
type RouteTLSServer struct {
	mu           sync.RWMutex
	certificates map[string]tls.Certificate
	routes       map[types.NamespacedName]string
}

// NewRouteTLSServer creates a listener with no published Route certificates.
func NewRouteTLSServer() *RouteTLSServer {
	return &RouteTLSServer{
		certificates: make(map[string]tls.Certificate),
		routes:       make(map[types.NamespacedName]string),
	}
}

// SetCertificate publishes the TLS identity for one Route and removes its prior hostname.
func (s *RouteTLSServer) SetCertificate(route types.NamespacedName, host string, certificate tls.Certificate) error {
	host = normalizeRouteHost(host)
	if host == "" || len(certificate.Certificate) == 0 || certificate.PrivateKey == nil {
		return fmt.Errorf("route hostname and TLS key pair are required")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	for owner, current := range s.routes {
		if owner != route && current == host {
			return fmt.Errorf("route hostname %q is already served by %s", host, owner)
		}
	}

	if current, exists := s.routes[route]; exists && current != host {
		delete(s.certificates, current)
	}

	s.routes[route] = host
	s.certificates[host] = certificate

	return nil
}

// RemoveRoute removes the TLS identity after its native Route is deleted.
func (s *RouteTLSServer) RemoveRoute(route types.NamespacedName) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if host, exists := s.routes[route]; exists {
		delete(s.certificates, host)
		delete(s.routes, route)
	}
}

// Run listens on the Route probe port until the simulator is stopped.
func (s *RouteTLSServer) Run(ctx context.Context) error {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", fmt.Sprintf(":%d", routeTLSListenerPort))
	if err != nil {
		return fmt.Errorf("listen for management Route TLS probes: %w", err)
	}

	return s.Serve(ctx, listener)
}

// Serve accepts TLS probes on an already-open listener.
func (s *RouteTLSServer) Serve(ctx context.Context, listener net.Listener) error {
	serverTLS := &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			return s.certificateFor(hello.ServerName)
		},
	}

	stopped := make(chan struct{})

	go func() {
		select {
		case <-ctx.Done():
			_ = listener.Close()
		case <-stopped:
		}
	}()

	var connections sync.WaitGroup

	defer func() {
		close(stopped)

		_ = listener.Close()

		connections.Wait()
	}()

	for {
		connection, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}

			return fmt.Errorf("accept management Route TLS probe: %w", err)
		}

		connections.Go(func() {
			defer connection.Close()

			_ = connection.SetDeadline(time.Now().Add(10 * time.Second))

			tlsConnection := tls.Server(connection, serverTLS)
			_ = tlsConnection.HandshakeContext(ctx)
		})
	}
}

// certificateFor returns the certificate whose DNS name matches the TLS SNI.
func (s *RouteTLSServer) certificateFor(serverName string) (*tls.Certificate, error) {
	host := normalizeRouteHost(serverName)

	s.mu.RLock()
	certificate, exists := s.certificates[host]
	s.mu.RUnlock()

	if !exists {
		return nil, fmt.Errorf("no simulated TLS certificate for Route host %q", host)
	}

	return &certificate, nil
}

// normalizeRouteHost makes SNI comparisons case-insensitive and ignores a final dot.
func normalizeRouteHost(host string) string {
	return strings.TrimSuffix(strings.ToLower(host), ".")
}
