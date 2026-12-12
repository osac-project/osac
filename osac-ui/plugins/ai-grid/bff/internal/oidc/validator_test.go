package oidc

import (
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func TestValidateConcurrentRequestsDuringJWKSOutage(t *testing.T) {
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	refreshStarted := make(chan struct{})
	releaseRefresh := make(chan struct{})
	var refreshRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if refreshRequests.Add(1) == 1 {
			close(refreshStarted)
		}
		select {
		case <-releaseRefresh:
			w.WriteHeader(http.StatusServiceUnavailable)
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	defer func() {
		select {
		case <-releaseRefresh:
		default:
			close(releaseRefresh)
		}
	}()
	issuer := server.URL
	validator := &Validator{
		issuer:        issuer,
		clientID:      "osac-ui",
		jwksURL:       issuer + "/jwks",
		http:          server.Client(),
		keys:          map[string]*rsa.PublicKey{"cached": &privateKey.PublicKey},
		keysExpireAt:  time.Now().Add(-time.Minute),
		lastRefreshAt: time.Now().Add(-keyCacheAge),
	}
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.RegisteredClaims{
		Issuer:    issuer,
		Subject:   "provider",
		Audience:  jwt.ClaimStrings{"osac-ui"},
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Minute)),
	})
	token.Header["kid"] = "cached"
	raw, err := token.SignedString(privateKey)
	if err != nil {
		t.Fatal(err)
	}

	const callers = 8
	results := make(chan error, callers)
	for range callers {
		go func() {
			_, err := validator.Validate(t.Context(), raw)
			results <- err
		}()
	}

	select {
	case <-refreshStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("JWKS refresh did not start")
	}
	timeout := time.NewTimer(3 * time.Second)
	defer timeout.Stop()
	for range callers {
		select {
		case err := <-results:
			if err != nil {
				t.Fatal(err)
			}
		case <-timeout.C:
			t.Fatal("requests with a cached signing key blocked on JWKS")
		}
	}
	validator.mu.Lock()
	refresh := validator.refresh
	validator.mu.Unlock()
	if refresh == nil {
		t.Fatal("JWKS refresh finished before the endpoint was released")
	}

	close(releaseRefresh)
	select {
	case <-refresh.done:
	case <-time.After(3 * time.Second):
		t.Fatal("failed JWKS refresh did not finish")
	}

	for range callers {
		if _, err := validator.Validate(t.Context(), raw); err != nil {
			t.Fatalf("cached signing key failed after a JWKS error: %v", err)
		}
	}
	token.Header["kid"] = "unknown"
	rawUnknownKey, err := token.SignedString(privateKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := validator.Validate(t.Context(), rawUnknownKey); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unknown signing key returned %v, want %v", err, ErrUnavailable)
	}
	validator.mu.Lock()
	retrying := validator.refresh != nil
	validator.mu.Unlock()
	if got := refreshRequests.Load(); got != 1 || retrying {
		t.Fatalf("JWKS requests = %d, retry in progress = %t, want one request and no retry", got, retrying)
	}
}
