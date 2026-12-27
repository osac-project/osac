package api

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/ai-grid-cloud/ai-grid-provider-console/bff/internal/hubauth"
	"github.com/ai-grid-cloud/ai-grid-provider-console/bff/internal/identity"
)

func TestHubAuthChecksOSACAdminBeforeStartingAFlow(t *testing.T) {
	svc, err := hubauth.New(hubauth.Config{
		OAuthURL:      "https://oauth.example",
		ClientID:      "grid",
		RedirectURL:   "https://grid.example/oauth/callback",
		ReturnDefault: "https://ui.example/extensions/ai-grid/monitoring",
		APIURL:        "https://api.example",
	})
	if err != nil {
		t.Fatal(err)
	}
	app := &App{isPlugin: true, logger: slog.Default(), hubAuth: svc}
	statusPath := APIPrefix + "/hub-auth"
	get := func(handler http.Handler, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}
	rec := get(app.Handler(), statusPath)
	if rec.Code != http.StatusUnauthorized || rec.Header().Get(hubauth.ChallengeHeader) != "" {
		t.Fatalf("unauthenticated status request returned %d and headers %v", rec.Code, rec.Header())
	}

	for _, tc := range []struct {
		name      string
		admin     bool
		status    int
		challenge string
	}{
		{"non-admin", false, http.StatusForbidden, ""},
		{"provider admin", true, http.StatusUnauthorized, "required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			authenticate := func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					id := identity.NewPlugin("fixture", "example-admin", "", nil, tc.admin)
					id.Subject = "example-subject"
					id.PreferredUsername = "example-admin"
					next.ServeHTTP(w, r.WithContext(identity.WithIdentity(r.Context(), id)))
				})
			}
			rec := get(app.handler(authenticate, app.requireOSACAdmin, nil), statusPath)
			if rec.Code != tc.status || rec.Header().Get(hubauth.ChallengeHeader) != tc.challenge {
				t.Fatalf("got %d and headers %v", rec.Code, rec.Header())
			}
		})
	}

	if rec := get(app.Handler(), "/oauth/callback"); rec.Code != http.StatusBadRequest {
		t.Fatalf("OAuth callback should reject an absent state without OSAC authentication, got %d", rec.Code)
	}
	app.hubAuth = nil
	if rec := get(app.Handler(), "/oauth/callback"); rec.Code != http.StatusNotFound {
		t.Fatalf("disabled OAuth callback returned %d", rec.Code)
	}
}

func TestHubGrantCanBeReusedAcrossVerifiedSessionsForTheSameAccount(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"access_token":"fixture-hub-token","expires_in":60}`))
	})
	mux.HandleFunc("/apis/user.openshift.io/v1/users/~", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture-hub-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"metadata":{"name":"example-admin"}}`))
	})
	hub := httptest.NewTLSServer(mux)
	t.Cleanup(hub.Close)
	svc, err := hubauth.New(hubauth.Config{
		OAuthURL:      hub.URL,
		ClientID:      "grid",
		RedirectURL:   "https://grid.example/oauth/callback",
		ReturnDefault: "https://ui.example/extensions/ai-grid/monitoring",
		APIURL:        hub.URL,
		HTTPClient:    hub.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	app := &App{isPlugin: true, logger: slog.Default(), hubAuth: svc}
	status := func(id identity.Identity) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, APIPrefix+"/hub-auth", nil)
		handler := app.handler(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				next.ServeHTTP(w, r.WithContext(identity.WithIdentity(r.Context(), id)))
			})
		}, app.requireOSACAdmin, nil)
		handler.ServeHTTP(rec, req)
		return rec
	}
	firstSession := identity.NewPlugin("first-session-token", "example-admin", "", nil, true)
	firstSession.Subject = "example-subject"
	firstSession.PreferredUsername = "example-admin"
	challenge := status(firstSession)
	var body hubauth.AuthRequired
	if err := json.Unmarshal(challenge.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	authURL, err := url.Parse(body.AuthorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	callback := httptest.NewRecorder()
	app.Handler().ServeHTTP(callback, httptest.NewRequest(http.MethodGet, "/oauth/callback?code=fixture&state="+authURL.Query().Get("state"), nil))
	if callback.Code != http.StatusFound {
		t.Fatalf("callback returned %d: %s", callback.Code, callback.Body.String())
	}

	newSession := identity.NewPlugin("second-session-token", "example-admin", "", nil, true)
	newSession.Subject = firstSession.Subject
	newSession.PreferredUsername = firstSession.PreferredUsername
	if rec := status(newSession); rec.Code != http.StatusOK || rec.Header().Get(hubauth.ChallengeHeader) != "" {
		t.Fatalf("another session for the same account returned %d and headers %v", rec.Code, rec.Header())
	}
	newSession.Subject = "another-subject"
	if rec := status(newSession); rec.Code != http.StatusUnauthorized || rec.Header().Get(hubauth.ChallengeHeader) != "required" {
		t.Fatalf("a different account returned %d and headers %v", rec.Code, rec.Header())
	}
}
