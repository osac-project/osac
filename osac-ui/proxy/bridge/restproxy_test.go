package bridge

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNewRESTProxyPreservesPathAndAuthorization(t *testing.T) {
	var gotPath string
	var gotAuthorization string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuthorization = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		if _, err := io.WriteString(w, `{"tenant":"tenant1","status":"SPEND_STATE_FUNDED"}`); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer upstream.Close()

	proxy, err := NewRESTProxy(upstream.URL, nil)
	if err != nil {
		t.Fatalf("NewRESTProxy: %v", err)
	}

	request := httptest.NewRequest(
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
	if body := recorder.Body.String(); body != `{"tenant":"tenant1","status":"SPEND_STATE_FUNDED"}` {
		t.Errorf("body = %q, want the upstream JSON unchanged", body)
	}
}

func TestNewRESTProxyRejectsURLWithoutHost(t *testing.T) {
	if _, err := NewRESTProxy("fulfillment-internal-api:8001", nil); err == nil {
		t.Fatal("NewRESTProxy accepted a URL without a scheme")
	}
}
