package bridge

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestNewRESTProxyPreservesPathAndAuthorization(t *testing.T) {
	var gotPath string
	var gotAuthorization string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuthorization = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		if _, err := io.WriteString(w, `{"tenant":"tenant1","state":"SPEND_STATE_FUNDED"}`); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer upstream.Close()

	proxy, err := NewRESTProxy(upstream.URL, nil)
	if err != nil {
		t.Fatalf("NewRESTProxy: %v", err)
	}

	request := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodGet,
		"/api/fulfillment/v1/spend_status/tenant1",
		nil,
	)
	request.Header.Set("Authorization", "Bearer token")
	recorder := httptest.NewRecorder()

	proxy.ServeHTTP(recorder, request)

	if gotPath != "/api/fulfillment/v1/spend_status/tenant1" {
		t.Errorf("upstream path = %q, want the annotated REST path", gotPath)
	}
	if gotAuthorization != "Bearer token" {
		t.Errorf("upstream Authorization = %q, want the client token", gotAuthorization)
	}
	if recorder.Code != http.StatusOK {
		t.Errorf("status = %d, want %d", recorder.Code, http.StatusOK)
	}
	wantBody := `{"tenant":"tenant1","state":"SPEND_STATE_FUNDED"}`
	if body := recorder.Body.String(); body != wantBody {
		t.Errorf("body = %q, want the upstream JSON unchanged", body)
	}
}

func TestNewRESTProxyBoundsAStalledUpstream(t *testing.T) {
	stalled := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer stalled.Close()

	proxy, err := newRESTProxy(stalled.URL, nil, 50*time.Millisecond)
	if err != nil {
		t.Fatalf("newRESTProxy: %v", err)
	}

	request := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodGet,
		"/api/fulfillment/v1/spend_status/tenant1",
		nil,
	)
	recorder := httptest.NewRecorder()

	done := make(chan struct{})
	go func() {
		proxy.ServeHTTP(recorder, request)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the proxy did not bound a stalled upstream request")
	}

	if recorder.Code != http.StatusBadGateway {
		t.Errorf("status = %d, want %d", recorder.Code, http.StatusBadGateway)
	}
}

func TestNewRESTProxyRejectsURLWithoutHost(t *testing.T) {
	if _, err := NewRESTProxy("fulfillment-internal-api:8001", nil); err == nil {
		t.Fatal("NewRESTProxy accepted a URL without a scheme")
	}
}
