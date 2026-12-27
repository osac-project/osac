package hubauth

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPKCEChallenge(t *testing.T) {
	verifier, err := generateCodeVerifier()
	if err != nil {
		t.Fatal(err)
	}
	if len(verifier) < 32 {
		t.Fatalf("verifier too short: %q", verifier)
	}
	ch := codeChallenge(verifier)
	if ch == "" || ch == verifier {
		t.Fatalf("challenge = %q", ch)
	}
}

func TestSanitizeReturnTo(t *testing.T) {
	fb := "https://ui.example.com/ai-grid"
	cases := []struct {
		raw, fallback, want string
	}{
		{"", fb, fb},
		{"", "", "/"},
		{"/plugins/ai-grid?tab=monitoring#panel", fb, "https://ui.example.com/plugins/ai-grid?tab=monitoring#panel"},
		{"//evil", fb, fb},
		{"https://ui.example.com/plugins/ai-grid", fb, "https://ui.example.com/plugins/ai-grid"},
		{"https://evil.example.com/phish", fb, fb},
		{"https://ui.example.com:9443/plugins/ai-grid", fb, fb},
		{"https://attacker@ui.example.com/plugins/ai-grid", fb, fb},
		{"http://insecure", fb, fb},
		{"javascript:alert(1)", fb, fb},
	}
	for _, tc := range cases {
		if got := sanitizeReturnTo(tc.raw, tc.fallback); got != tc.want {
			t.Errorf("sanitizeReturnTo(%q,%q)=%q want %q", tc.raw, tc.fallback, got, tc.want)
		}
	}
}

func TestIdentitiesMatch(t *testing.T) {
	if !identitiesMatch("alice", "alice", "osac") {
		t.Fatal("exact")
	}
	if !identitiesMatch("alice", "osac:alice", "osac") {
		t.Fatal("federated prefix")
	}
	if identitiesMatch("alice", "bob", "osac") {
		t.Fatal("mismatch")
	}
	if identitiesMatch("alice", "other:alice", "osac") {
		t.Fatal("wrong idp prefix")
	}
	if identitiesMatch("Alice", "alice", "osac") {
		t.Fatal("distinct usernames must not match")
	}
}

func TestHandleStatusAndCallback(t *testing.T) {
	var tokenValid atomic.Bool
	tokenValid.Store(true)
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("grant_type") != "authorization_code" || r.Form.Get("code") == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"sha256~hubtoken","expires_in":3600}`))
	})
	mux.HandleFunc("/apis/user.openshift.io/v1/users/~", func(w http.ResponseWriter, r *http.Request) {
		if !tokenValid.Load() || r.Header.Get("Authorization") != "Bearer sha256~hubtoken" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"kind":"User","apiVersion":"user.openshift.io/v1","metadata":{"name":"osac:provider-admin"}}`))
	})
	tokenSrv := httptest.NewServer(mux)
	t.Cleanup(tokenSrv.Close)

	svc, err := newTestService(tokenSrv.URL, "https://ui.example.com/plugins/ai-grid")
	if err != nil {
		t.Fatal(err)
	}
	svc.client = tokenSrv.Client()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/hub-auth?returnTo="+url.QueryEscape("https://ui.example.com/plugins/ai-grid"), nil)
	rec := httptest.NewRecorder()
	caller := Caller{Subject: "test-osac-id", Username: "provider-admin"}
	svc.HandleStatus(rec, req, caller)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status code = %d body %s", rec.Code, rec.Body.String())
	}
	var body AuthRequired
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Code != CodeHUBAuthRequired || body.AuthorizationURL == "" {
		t.Fatalf("body = %+v", body)
	}
	u, err := url.Parse(body.AuthorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	state := u.Query().Get("state")
	if state == "" || u.Query().Get("code_challenge") == "" || u.Query().Get("idp") != "osac" {
		t.Fatalf("authorize query = %v", u.Query())
	}

	cb := httptest.NewRequest(http.MethodGet, "/oauth/callback?code=abc&state="+url.QueryEscape(state), nil)
	cbRec := httptest.NewRecorder()
	svc.HandleCallback(cbRec, cb)
	if cbRec.Code != http.StatusFound {
		t.Fatalf("callback code = %d body %s", cbRec.Code, cbRec.Body.String())
	}
	loc := cbRec.Header().Get("Location")
	if loc != "https://ui.example.com/plugins/ai-grid" {
		t.Fatalf("Location = %q", loc)
	}
	tok, ok := svc.HubToken(caller)
	if !ok || tok != "sha256~hubtoken" {
		t.Fatalf("HubToken = %q %v", tok, ok)
	}

	rec2 := httptest.NewRecorder()
	svc.HandleStatus(rec2, httptest.NewRequest(http.MethodGet, "/api/v1/hub-auth", nil), caller)
	if rec2.Code != http.StatusOK {
		t.Fatalf("second status = %d", rec2.Code)
	}
	replay := httptest.NewRecorder()
	svc.HandleCallback(replay, cb)
	if replay.Code != http.StatusBadRequest {
		t.Fatalf("callback state was reusable: %d", replay.Code)
	}
	tokenValid.Store(false)
	expired := httptest.NewRecorder()
	svc.HandleStatus(expired, httptest.NewRequest(http.MethodGet, "/api/v1/hub-auth", nil), caller)
	if expired.Code != http.StatusUnauthorized || expired.Header().Get(ChallengeHeader) != "required" {
		t.Fatalf("expected a fresh challenge for the rejected token, got %d", expired.Code)
	}
	if _, ok := svc.HubToken(caller); ok {
		t.Fatal("rejected hub token stayed cached")
	}
}

func TestHandleStatusUsesTheTokenPublishedByAConcurrentCallback(t *testing.T) {
	checkingOldToken := make(chan struct{})
	rejectOldToken := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"access_token":"new-hub-token","expires_in":60}`))
	})
	mux.HandleFunc("/apis/user.openshift.io/v1/users/~", func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "Bearer old-hub-token":
			close(checkingOldToken)
			select {
			case <-rejectOldToken:
			case <-r.Context().Done():
			}
			w.WriteHeader(http.StatusUnauthorized)
		case "Bearer new-hub-token":
			_, _ = w.Write([]byte(`{"metadata":{"name":"provider-admin"}}`))
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	svc, err := newTestService(srv.URL, "https://ui.example.com/ai-grid")
	if err != nil {
		t.Fatal(err)
	}
	caller := Caller{Subject: "test-osac-id", Username: "provider-admin"}
	authURL, err := svc.beginFlow(caller, svc.cfg.ReturnDefault)
	if err != nil {
		t.Fatal(err)
	}
	redirect, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	svc.cache.Set(caller, "old-hub-token", time.Minute)
	status := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.HandleStatus(status, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/hub-auth", nil), caller)
	}()
	select {
	case <-checkingOldToken:
	case <-done:
		t.Fatalf("status completed before checking the old token: %d", status.Code)
	}
	callback := httptest.NewRecorder()
	svc.HandleCallback(callback, httptest.NewRequest(http.MethodGet, "/oauth/callback?code=fixture&state="+redirect.Query().Get("state"), nil))
	close(rejectOldToken)
	<-done
	if callback.Code != http.StatusFound {
		t.Fatalf("callback returned %d: %s", callback.Code, callback.Body.String())
	}
	if status.Code != http.StatusOK || status.Header().Get(ChallengeHeader) != "" {
		t.Fatalf("status returned %d and headers %v after callback", status.Code, status.Header())
	}
	// A request that saw an empty cache before the callback must also skip challenge creation.
	if authURL, err := svc.beginFlow(caller, svc.cfg.ReturnDefault); err != nil || authURL != "" {
		t.Fatalf("began a flow for the authenticated caller: %q, %v", authURL, err)
	}
}

func TestHandleCallbackRejectsIdentityMismatch(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":60}`))
	})
	mux.HandleFunc("/apis/user.openshift.io/v1/users/~", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"kind":"User","apiVersion":"user.openshift.io/v1","metadata":{"name":"osac:eve"}}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	svc, err := newTestService(srv.URL, "https://ui.example.com/ai-grid")
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	svc.HandleStatus(rec, httptest.NewRequest(http.MethodGet, "/api/v1/hub-auth", nil), Caller{Subject: "alice-id", Username: "alice"})
	var body AuthRequired
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	state, _ := url.Parse(body.AuthorizationURL)
	cbRec := httptest.NewRecorder()
	svc.HandleCallback(cbRec, httptest.NewRequest(http.MethodGet, "/oauth/callback?code=x&state="+state.Query().Get("state"), nil))
	if cbRec.Code != http.StatusForbidden {
		t.Fatalf("got %d %s", cbRec.Code, cbRec.Body.String())
	}
	if _, ok := svc.HubToken(Caller{Subject: "alice-id", Username: "alice"}); ok {
		t.Fatal("must not cache on mismatch")
	}
}

func TestHandleCallbackRejectsBadState(t *testing.T) {
	svc, err := newTestService("https://oauth.example.com", "https://ui.example.com/ai-grid")
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	svc.HandleCallback(rec, httptest.NewRequest(http.MethodGet, "/oauth/callback?code=x&state=nope", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("got %d", rec.Code)
	}
}

func TestPendingFlowExpiry(t *testing.T) {
	svc, err := newTestService("https://oauth.example.com", "https://ui.example.com/ai-grid")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1000, 0)
	svc.now = func() time.Time { return now }
	if !svc.putFlowIfUnauthenticated("s1", pendingFlow{Verifier: "v", Caller: Caller{Subject: "sub", Username: "test-user"}, ReturnTo: "/"}) {
		t.Fatal("expected a pending flow")
	}
	now = now.Add(flowTTL + time.Second)
	if _, ok := svc.takeFlow("s1"); ok {
		t.Fatal("expected expired flow")
	}
}

func TestDisabledHubAuth(t *testing.T) {
	svc, err := New(Config{})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	svc.HandleStatus(rec, httptest.NewRequest(http.MethodGet, "/api/v1/hub-auth", nil), Caller{})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("disabled status = %d %s", rec.Code, rec.Body.String())
	}
}

func TestNewRequiresHTTPS(t *testing.T) {
	_, err := New(Config{
		OAuthURL:      "http://oauth.example.com",
		ClientID:      "c",
		RedirectURL:   "https://bff.example.com/oauth/callback",
		ReturnDefault: "https://ui.example.com/",
		APIURL:        "https://api.example.com:6443",
	})
	if err == nil {
		t.Fatal("expected error for http oauth url")
	}
}

func TestNewRequiresAPIURL(t *testing.T) {
	_, err := New(Config{
		OAuthURL:      "https://oauth.example.com",
		ClientID:      "c",
		RedirectURL:   "https://bff.example.com/oauth/callback",
		ReturnDefault: "https://ui.example.com/",
	})
	if err == nil || !strings.Contains(err.Error(), "hub API URL") {
		t.Fatalf("expected hub API URL required, got %v", err)
	}
}

type oauthRoundTripper func(*http.Request) (*http.Response, error)

func (f oauthRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestOAuthExchangeDoesNotFollowRedirects(t *testing.T) {
	calls := 0
	client := &http.Client{Transport: oauthRoundTripper(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Host != "oauth.example" {
			t.Errorf("token request redirected off the configured OAuth origin: %s", r.URL.Host)
		}
		return &http.Response{
			StatusCode: http.StatusTemporaryRedirect,
			Header:     http.Header{"Location": []string{"https://other.example/token"}},
			Body:       io.NopCloser(strings.NewReader("")),
		}, nil
	})}
	svc, err := New(Config{
		OAuthURL:      "https://oauth.example",
		ClientID:      "grid",
		RedirectURL:   "https://grid.example/oauth/callback",
		ReturnDefault: "https://ui.example/monitoring",
		APIURL:        "https://api.example",
		HTTPClient:    client,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.exchangeCode(t.Context(), "fixture-code", "fixture-verifier"); err == nil {
		t.Fatal("redirect yielded a token")
	}
	if calls != 1 {
		t.Fatalf("issued %d token requests, want 1", calls)
	}
}

// newTestService builds an enabled Service against an httptest (http) OAuth+API URL.
// APIURL matches oauthURL so token and users/~ share one test server.
func newTestService(oauthURL, returnDefault string) (*Service, error) {
	s := &Service{
		cfg: Config{
			OAuthURL:      oauthURL,
			ClientID:      "ai-grid-proxy",
			ClientSecret:  "secret",
			IdP:           "osac",
			RedirectURL:   "https://bff.example.com/oauth/callback",
			ReturnDefault: returnDefault,
			APIURL:        oauthURL,
		},
		cache:  NewTokenCache(),
		flows:  map[string]pendingFlow{},
		now:    time.Now,
		client: http.DefaultClient,
		log:    slogDiscard(),
	}
	return s, nil
}

func slogDiscard() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}
