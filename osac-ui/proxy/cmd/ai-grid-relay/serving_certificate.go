package main

import (
	"crypto/tls"
	"fmt"
	"sync"
)

// loadServingCertificate validates the startup pair and then reads the
// projected Secret at each new TLS handshake. A brief key/cert mismatch
// during rotation must not replace the last usable pair.
func loadServingCertificate(certFile, keyFile string) (func(*tls.ClientHelloInfo) (*tls.Certificate, error), error) {
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("load AI Grid serving certificate: %w", err)
	}
	var mu sync.Mutex
	current := &pair
	return func(_ *tls.ClientHelloInfo) (*tls.Certificate, error) {
		mu.Lock()
		defer mu.Unlock()
		if next, err := tls.LoadX509KeyPair(certFile, keyFile); err == nil {
			current = &next
		}
		return current, nil
	}, nil
}
