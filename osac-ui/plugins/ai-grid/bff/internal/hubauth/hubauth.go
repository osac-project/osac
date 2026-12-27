// Package hubauth owns hub OpenShift OAuth for the AI Grid BFF when it runs
// as an OSAC UI plugin (OSAC-8173 / Rasit review on osac#2765): silent login,
// callback, token storage. The OSAC proxy only forwards the Keycloak token;
// this package exchanges it for a hub token used for Perses and similar.
package hubauth

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"
)

var errHubTokenRejected = errors.New("the hub rejected the OAuth access token")

const (
	flowTTL             = 10 * time.Minute
	maxCacheTTL         = 8 * time.Hour
	defaultCacheTTL     = 1 * time.Hour
	CodeHUBAuthRequired = "HUB_AUTH_REQUIRED"
	ChallengeHeader     = "X-AI-Grid-Hub-Auth"
)

// Config locates the hub OAuth client the BFF uses.
type Config struct {
	// OAuthURL is the hub OpenShift OAuth base, e.g. https://oauth-openshift.apps...
	OAuthURL string
	ClientID string
	// ClientSecret authenticates the confidential OAuthClient (ai-grid-proxy).
	ClientSecret string
	// IdP is the hub identity provider name (e.g. osac) for silent SSO.
	IdP string
	// RedirectURL is the public BFF callback, e.g. https://<console-route>/oauth/callback.
	RedirectURL string
	// ReturnDefault is the absolute HTTPS URL on the OSAC origin after a successful callback.
	ReturnDefault string
	// APIURL is the hub Kubernetes API base (HUB_API_URL). After token exchange the
	// callback reads GET /apis/user.openshift.io/v1/users/~ — OpenShift OAuth has no
	// userinfo endpoint.
	APIURL string
	// CAFile verifies the hub API (and OAuth) TLS certificate; empty uses system roots
	// or HTTPClient when set.
	CAFile     string
	Logger     *slog.Logger
	HTTPClient *http.Client
}

// Enabled reports whether hub OAuth is configured.
func (c Config) Enabled() bool {
	return strings.TrimSpace(c.OAuthURL) != "" &&
		strings.TrimSpace(c.ClientID) != "" &&
		strings.TrimSpace(c.RedirectURL) != ""
}

// pendingFlow holds PKCE + return path for one authorize round-trip.
// Stored server-side (not a browser cookie) because GET /api/v1/hub-auth is
// often reached via the OSAC plugin proxy while GET /oauth/callback hits the
// BFF Route host directly — different origins cannot share a Set-Cookie.
type pendingFlow struct {
	Verifier  string
	Caller    Caller
	ReturnTo  string
	ExpiresAt time.Time
}

// Service owns authorize URL construction, callback exchange, and the token cache.
type Service struct {
	cfg     Config
	cache   *TokenCache
	client  *http.Client
	log     *slog.Logger
	stateMu sync.Mutex // Serializes challenge creation with callback token publication.
	flows   map[string]pendingFlow
	now     func() time.Time
}

func New(cfg Config) (*Service, error) {
	s := &Service{
		cfg:   cfg,
		cache: NewTokenCache(),
		flows: map[string]pendingFlow{},
		now:   time.Now,
	}
	if !cfg.Enabled() {
		s.client = http.DefaultClient
		s.log = slog.Default()
		return s, nil
	}
	if err := requireHTTPSURL("hub oauth url", cfg.OAuthURL); err != nil {
		return nil, err
	}
	if err := requireHTTPSURL("hub oauth redirect url", cfg.RedirectURL); err != nil {
		return nil, err
	}
	base, _ := url.Parse(cfg.OAuthURL)
	if base.Path != "" && base.Path != "/" {
		return nil, fmt.Errorf("hub oauth url must be the OAuth server origin")
	}
	callback, _ := url.Parse(cfg.RedirectURL)
	if callback.Path != "/oauth/callback" || callback.RawPath != "" {
		return nil, fmt.Errorf("hub oauth redirect url must use /oauth/callback")
	}
	if err := validateReturnDefault(cfg.ReturnDefault); err != nil {
		return nil, err
	}
	if strings.TrimSpace(cfg.APIURL) == "" {
		return nil, fmt.Errorf("hub API URL is required when hub oauth is enabled")
	}
	if err := requireHTTPSURL("hub api url", cfg.APIURL); err != nil {
		return nil, err
	}
	client := cfg.HTTPClient
	if client == nil {
		built, err := httpClientWithCA(cfg.CAFile)
		if err != nil {
			return nil, err
		}
		client = built
	}
	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}
	// Neither exchange credentials nor hub bearer tokens may follow upstream redirects.
	boundedClient := *client
	boundedClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	s.client = &boundedClient
	s.log = log
	return s, nil
}

func httpClientWithCA(caFile string) (*http.Client, error) {
	if strings.TrimSpace(caFile) == "" {
		return http.DefaultClient, nil
	}
	// Lab installs often set SSL_CERT_FILE to the same hub bundle. Prefer
	// DefaultClient so Go's system pool (which honors SSL_CERT_FILE) is used
	// for both OAuth token exchange and users/~ — a custom RootCAs-only pool
	// has failed TLS to oauth-openshift behind hostAliases in the lab.
	if sf := strings.TrimSpace(os.Getenv("SSL_CERT_FILE")); sf != "" && sf == strings.TrimSpace(caFile) {
		return http.DefaultClient, nil
	}
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("read hub CA: %w", err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("hub CA %s holds no certificates", caFile)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	return &http.Client{Transport: transport}, nil
}

func requireHTTPSURL(name, raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("%s must be an HTTPS URL with a host and without credentials, query or fragment", name)
	}
	return nil
}

func (s *Service) Enabled() bool { return s != nil && s.cfg.Enabled() }

// Caller identifies an authenticated OSAC account under the configured issuer.
type Caller struct {
	Subject  string
	Username string
}

func (c Caller) valid() bool {
	return c.Subject != "" && c.Username != "" && strings.TrimSpace(c.Username) == c.Username
}

// HubToken returns a cached hub token for the OSAC account, if any.
func (s *Service) HubToken(caller Caller) (string, bool) {
	if s == nil {
		return "", false
	}
	return s.cache.Get(caller)
}

// AuthRequired is the JSON body when a hub token is missing.
type AuthRequired struct {
	Code             string `json:"code"`
	AuthorizationURL string `json:"authorizationUrl"`
	ReturnTo         string `json:"returnTo,omitempty"`
}

// StatusOK is returned when a hub token is present (or hub OAuth is disabled).
type StatusOK struct {
	OK bool `json:"ok"`
}

type tokenResponse struct {
	AccessToken string `json:"access_token"`
	ExpiresIn   int    `json:"expires_in"`
}

// openShiftUser is the subset of user.openshift.io/v1 User used for identity.
type openShiftUser struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
}

// HandleStatus implements GET /api/v1/hub-auth.
func (s *Service) HandleStatus(w http.ResponseWriter, r *http.Request, caller Caller) {
	if !s.Enabled() {
		writeJSON(w, http.StatusOK, StatusOK{OK: true})
		return
	}
	if !caller.valid() {
		http.Error(w, "not authenticated", http.StatusUnauthorized)
		return
	}
	returnTo := s.resolveReturnTo(r)
	for {
		if token, ok := s.cache.Get(caller); ok {
			// Perses can relay 401 from a datasource while the hub token remains valid.
			hubUser, err := s.hubUsername(r.Context(), token)
			switch {
			case errors.Is(err, errHubTokenRejected):
				s.cache.Invalidate(caller, token)
				continue
			case err != nil:
				s.log.Warn("hub oauth verification failed", "error", err)
				http.Error(w, "hub identity lookup failed", http.StatusBadGateway)
			case !identitiesMatch(caller.Username, hubUser, s.cfg.IdP):
				s.cache.Invalidate(caller, token)
				http.Error(w, "hub identity does not match OSAC user", http.StatusForbidden)
			default:
				writeJSON(w, http.StatusOK, StatusOK{OK: true})
			}
			return
		}
		authURL, err := s.beginFlow(caller, returnTo)
		if err != nil {
			s.log.Error("hub oauth begin failed", "error", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if authURL == "" {
			// A callback published a token after the cache miss.
			continue
		}
		w.Header().Set(ChallengeHeader, "required")
		writeJSON(w, http.StatusUnauthorized, AuthRequired{
			Code:             CodeHUBAuthRequired,
			AuthorizationURL: authURL,
			ReturnTo:         returnTo,
		})
		return
	}
}

func (s *Service) resolveReturnTo(r *http.Request) string {
	fallback := s.cfg.ReturnDefault
	if raw := r.URL.Query().Get("returnTo"); raw != "" {
		return sanitizeReturnTo(raw, fallback)
	}
	// Perses/XHR often omit returnTo; Prefer the OSAC UI Referer when it is an allowed origin.
	if ref := strings.TrimSpace(r.Header.Get("Referer")); ref != "" {
		return sanitizeReturnTo(ref, fallback)
	}
	return sanitizeReturnTo("", fallback)
}

// HandleCallback implements GET /oauth/callback (public).
func (s *Service) HandleCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if !s.Enabled() {
		http.NotFound(w, r)
		return
	}
	state := r.URL.Query().Get("state")
	code := r.URL.Query().Get("code")
	if state == "" || code == "" {
		http.Error(w, "state and code are required", http.StatusBadRequest)
		return
	}
	flow, ok := s.takeFlow(state)
	if !ok {
		s.log.Warn("hub oauth pending flow missing or expired")
		http.Error(w, "invalid or expired state", http.StatusBadRequest)
		return
	}
	tr, err := s.exchangeCode(r.Context(), code, flow.Verifier)
	if err != nil {
		s.log.Error("hub token exchange failed", "error", err)
		http.Error(w, "hub token exchange failed", http.StatusBadGateway)
		return
	}
	hubUser, err := s.hubUsername(r.Context(), tr.AccessToken)
	if err != nil {
		s.log.Error("hub identity lookup failed", "error", err)
		http.Error(w, "hub identity lookup failed", http.StatusBadGateway)
		return
	}
	if !identitiesMatch(flow.Caller.Username, hubUser, s.cfg.IdP) {
		s.log.Warn("hub oauth identity mismatch")
		http.Error(w, "hub identity does not match OSAC user", http.StatusForbidden)
		return
	}
	ttl := defaultCacheTTL
	if tr.ExpiresIn > 0 {
		ttl = time.Duration(min(tr.ExpiresIn, int(maxCacheTTL/time.Second))) * time.Second
	}
	s.stateMu.Lock()
	s.cache.Set(flow.Caller, tr.AccessToken, ttl)
	s.stateMu.Unlock()
	http.Redirect(w, r, flow.ReturnTo, http.StatusFound)
}

func (s *Service) beginFlow(caller Caller, returnTo string) (string, error) {
	verifier, err := generateCodeVerifier()
	if err != nil {
		return "", err
	}
	state, err := generateState()
	if err != nil {
		return "", err
	}
	if !s.putFlowIfUnauthenticated(state, pendingFlow{
		Verifier: verifier,
		Caller:   caller,
		ReturnTo: returnTo,
	}) {
		return "", nil
	}
	params := url.Values{}
	params.Set("response_type", "code")
	params.Set("client_id", s.cfg.ClientID)
	params.Set("redirect_uri", s.cfg.RedirectURL)
	params.Set("state", state)
	params.Set("code_challenge", codeChallenge(verifier))
	params.Set("code_challenge_method", "S256")
	if s.cfg.IdP != "" {
		params.Set("idp", s.cfg.IdP)
	}
	return strings.TrimSuffix(s.cfg.OAuthURL, "/") + "/oauth/authorize?" + params.Encode(), nil
}

func (s *Service) putFlowIfUnauthenticated(state string, flow pendingFlow) bool {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if _, ok := s.cache.Get(flow.Caller); ok {
		return false
	}
	now := s.now()
	for k, f := range s.flows {
		if !now.Before(f.ExpiresAt) {
			delete(s.flows, k)
		}
	}
	flow.ExpiresAt = now.Add(flowTTL)
	s.flows[state] = flow
	return true
}

func (s *Service) takeFlow(state string) (pendingFlow, bool) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	flow, ok := s.flows[state]
	if !ok {
		return pendingFlow{}, false
	}
	delete(s.flows, state)
	if !s.now().Before(flow.ExpiresAt) {
		return pendingFlow{}, false
	}
	if flow.ReturnTo == "" {
		flow.ReturnTo = sanitizeReturnTo("", s.cfg.ReturnDefault)
	}
	return flow, true
}

func (s *Service) exchangeCode(ctx context.Context, code, verifier string) (*tokenResponse, error) {
	params := url.Values{}
	params.Set("grant_type", "authorization_code")
	params.Set("client_id", s.cfg.ClientID)
	params.Set("code", code)
	params.Set("code_verifier", verifier)
	params.Set("redirect_uri", s.cfg.RedirectURL)

	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	tokenURL := strings.TrimSuffix(s.cfg.OAuthURL, "/") + "/oauth/token"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(params.Encode()))
	if err != nil {
		return nil, fmt.Errorf("build hub token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if s.cfg.ClientSecret != "" {
		req.SetBasicAuth(s.cfg.ClientID, s.cfg.ClientSecret)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("hub token request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read hub token response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("hub token endpoint returned HTTP %d", resp.StatusCode)
	}
	var tr tokenResponse
	if err := json.Unmarshal(body, &tr); err != nil {
		return nil, fmt.Errorf("decode hub token response: %w", err)
	}
	if tr.AccessToken == "" {
		return nil, fmt.Errorf("hub token response contained no access_token")
	}
	return &tr, nil
}

func (s *Service) hubUsername(ctx context.Context, accessToken string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// OpenShift OAuth has no userinfo endpoint; the access token is a kube API token.
	userURL := strings.TrimSuffix(s.cfg.APIURL, "/") + "/apis/user.openshift.io/v1/users/~"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, userURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("hub users/~ request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusUnauthorized {
		return "", errHubTokenRejected
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("read hub users/~ response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("hub users/~ returned HTTP %d", resp.StatusCode)
	}
	var user openShiftUser
	if err := json.Unmarshal(body, &user); err != nil {
		return "", fmt.Errorf("decode hub User: %w", err)
	}
	if strings.TrimSpace(user.Metadata.Name) == "" {
		return "", fmt.Errorf("hub User contained no metadata.name")
	}
	return strings.TrimSpace(user.Metadata.Name), nil
}

// identitiesMatch checks the OSAC preferred_username against the hub OpenShift
// user from users/~. Federated IdPs often mint "<idp>:<username>".
func identitiesMatch(osacUser, hubUser, idp string) bool {
	if osacUser == "" || hubUser == "" {
		return false
	}
	if osacUser == hubUser {
		return true
	}
	idp = strings.TrimSpace(idp)
	if idp != "" && hubUser == idp+":"+osacUser {
		return true
	}
	return false
}

func validateReturnDefault(raw string) error {
	if _, ok := absoluteHTTPSURL(raw); !ok {
		return fmt.Errorf("hub oauth return default must be an absolute HTTPS URL on the OSAC origin")
	}
	return nil
}

func absoluteHTTPSURL(raw string) (*url.URL, bool) {
	if strings.ContainsRune(raw, '\\') || strings.ContainsFunc(raw, unicode.IsControl) {
		return nil, false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return nil, false
	}
	return u, true
}

// sanitizeReturnTo accepts only URLs on the configured OSAC origin. A relative
// path is resolved there before leaving the BFF callback host.
func sanitizeReturnTo(raw, fallback string) string {
	origin, ok := absoluteHTTPSURL(fallback)
	if !ok {
		return "/"
	}
	if dest, valid := absoluteHTTPSURL(raw); valid && strings.EqualFold(dest.Host, origin.Host) {
		return dest.String()
	}
	if strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//") &&
		!strings.ContainsRune(raw, '\\') && !strings.ContainsFunc(raw, unicode.IsControl) {
		if rel, err := url.Parse(raw); err == nil && rel.Host == "" && !rel.IsAbs() {
			return origin.ResolveReference(rel).String()
		}
	}
	return fallback
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
