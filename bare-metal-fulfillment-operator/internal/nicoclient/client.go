/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package nicoclient provides a narrow HTTP client for the subset of the NVIDIA
// NICo (Infra Controller) REST API used by the inventory adapter.
//
// It deliberately models only machines and labels. Keeping the surface small
// lets the inventory adapter depend on a consumer-side interface and lets the
// upstream generated SDK be adopted later without touching adapter code.
package nicoclient

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultPageSize is the largest page the NICo API accepts for machine lists.
	DefaultPageSize = 100

	defaultHTTPTimeout = 30 * time.Second
	maxGETAttempts     = 3
	initialBackoff     = 200 * time.Millisecond
	maxPages           = 1000
	tokenRefreshSkew   = 30 * time.Second
	fallbackTokenTTL   = 5 * time.Minute
)

// MachineStatusReady is the NICo machine status for an unassigned, allocatable
// machine. A non-null instanceId precludes Ready status.
const MachineStatusReady = "Ready"

// Config holds the settings needed to reach one NICo organization.
type Config struct {
	// URL is the NICo REST API base URL, for example
	// https://nico-rest-api.nico.svc.cluster.local.
	URL string

	// Org is the NICo organization name used in the request path.
	Org string

	// TokenURL is the OIDC token endpoint used for the client credentials grant.
	TokenURL string

	// ClientID and ClientSecret authenticate the client credentials grant.
	ClientID     string
	ClientSecret string

	// ClientSecretFile optionally supplies ClientSecret from a file. When set it
	// takes precedence over ClientSecret.
	ClientSecretFile string

	// CAFile optionally supplies a PEM bundle used to verify the NICo endpoint.
	CAFile string

	// AllowInsecureHTTP permits a plain http:// base URL. Intended for local
	// development stacks only.
	AllowInsecureHTTP bool
}

// MachineQuery filters the machine list endpoint.
type MachineQuery struct {
	SiteID         string
	InstanceTypeID string
	Status         []string
}

// Machine is the subset of the NICo Machine resource the inventory adapter uses.
type Machine struct {
	ID                string             `json:"id"`
	SiteID            string             `json:"siteId,omitempty"`
	InstanceTypeID    string             `json:"instanceTypeId,omitempty"`
	InstanceID        *string            `json:"instanceId,omitempty"`
	TenantID          *string            `json:"tenantId,omitempty"`
	SerialNumber      string             `json:"serialNumber,omitempty"`
	Status            string             `json:"status,omitempty"`
	Labels            map[string]string  `json:"labels,omitempty"`
	MachineInterfaces []MachineInterface `json:"machineInterfaces,omitempty"`
	Metadata          *MachineMetadata   `json:"metadata,omitempty"`
}

// Assigned reports whether an Instance currently holds the machine.
func (m *Machine) Assigned() bool {
	return m.InstanceID != nil && *m.InstanceID != ""
}

// MachineInterface is an administrative interface of a machine.
type MachineInterface struct {
	MACAddress string `json:"macAddress,omitempty"`
	Hostname   string `json:"hostname,omitempty"`
	IsPrimary  bool   `json:"isPrimary,omitempty"`
}

// MachineMetadata is the provider-only machine detail block.
type MachineMetadata struct {
	NetworkInterfaces []NetworkInterface `json:"networkInterfaces,omitempty"`
}

// NetworkInterface is an Ethernet interface reported by the machine.
type NetworkInterface struct {
	MACAddress string `json:"macAddress,omitempty"`
}

// APIError is a non-success response from the NICo API.
type APIError struct {
	StatusCode int
	Source     string
	Message    string
	Retryable  *bool
}

func (e *APIError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("nico API returned status %d", e.StatusCode)
	}
	return fmt.Sprintf("nico API returned status %d: %s", e.StatusCode, e.Message)
}

// IsNotFound reports whether err is a NICo 404 response.
func IsNotFound(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound
}

// Client is a concurrency-safe NICo REST client.
type Client struct {
	baseURL *url.URL
	org     string
	http    *http.Client
	cfg     Config

	mu          sync.Mutex
	token       string
	tokenExpiry time.Time
}

// New validates cfg and returns a client.
func New(cfg Config) (*Client, error) {
	if cfg.URL == "" {
		return nil, errors.New("nico url is required")
	}
	base, err := url.Parse(cfg.URL)
	if err != nil {
		return nil, fmt.Errorf("invalid nico url: %w", err)
	}
	if base.Scheme != "https" && !(cfg.AllowInsecureHTTP && base.Scheme == "http") {
		return nil, fmt.Errorf("nico url must use https (got %q); set allowInsecureHTTP for local development", base.Scheme)
	}
	if cfg.Org == "" {
		return nil, errors.New("nico org is required")
	}
	if cfg.TokenURL == "" {
		return nil, errors.New("nico tokenUrl is required")
	}
	tokenURL, err := url.Parse(cfg.TokenURL)
	if err != nil {
		return nil, fmt.Errorf("invalid nico tokenUrl: %w", err)
	}
	if tokenURL.Scheme != "https" && !(cfg.AllowInsecureHTTP && tokenURL.Scheme == "http") {
		return nil, fmt.Errorf("nico tokenUrl must use https (got %q)", tokenURL.Scheme)
	}
	if cfg.ClientID == "" {
		return nil, errors.New("nico clientId is required")
	}
	if cfg.ClientSecret == "" && cfg.ClientSecretFile == "" {
		return nil, errors.New("nico clientSecret or clientSecretFile is required")
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	if cfg.CAFile != "" {
		pemData, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return nil, fmt.Errorf("reading nico ca file: %w", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pemData) {
			return nil, fmt.Errorf("nico ca file %q contains no valid certificates", cfg.CAFile)
		}
		transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}

	return &Client{
		baseURL: base,
		org:     cfg.Org,
		http:    &http.Client{Timeout: defaultHTTPTimeout, Transport: transport},
		cfg:     cfg,
	}, nil
}

// ListMachines returns every machine matching query, following pagination.
func (c *Client) ListMachines(ctx context.Context, query MachineQuery) ([]Machine, error) {
	var machines []Machine
	for page := 1; page <= maxPages; page++ {
		params := url.Values{}
		params.Set("pageNumber", fmt.Sprint(page))
		params.Set("pageSize", fmt.Sprint(DefaultPageSize))
		if query.SiteID != "" {
			params.Set("siteId", query.SiteID)
		}
		if query.InstanceTypeID != "" {
			params.Set("instanceTypeId", query.InstanceTypeID)
		}
		for _, status := range query.Status {
			params.Add("status", status)
		}

		var batch []Machine
		if err := c.doGET(ctx, "/machine", params, &batch); err != nil {
			return nil, err
		}
		machines = append(machines, batch...)
		if len(batch) < DefaultPageSize {
			return machines, nil
		}
	}
	return machines, fmt.Errorf("machine listing exceeded %d pages", maxPages)
}

// GetMachine returns one machine. includeMetadata requests provider-only detail
// such as BMC and NIC inventory.
func (c *Client) GetMachine(ctx context.Context, machineID string, includeMetadata bool) (*Machine, error) {
	if machineID == "" {
		return nil, errors.New("machine id is required")
	}
	params := url.Values{}
	if includeMetadata {
		params.Set("includeMetadata", "true")
	}
	var machine Machine
	if err := c.doGET(ctx, "/machine/"+url.PathEscape(machineID), params, &machine); err != nil {
		return nil, err
	}
	return &machine, nil
}

// PatchMachineLabels replaces the machine label set. The NICo API overwrites
// existing labels, so callers must send the complete desired set.
func (c *Client) PatchMachineLabels(ctx context.Context, machineID string, labels map[string]string) (*Machine, error) {
	if machineID == "" {
		return nil, errors.New("machine id is required")
	}
	body := struct {
		Labels map[string]string `json:"labels"`
	}{Labels: labels}

	var machine Machine
	if err := c.do(ctx, http.MethodPatch, "/machine/"+url.PathEscape(machineID), nil, body, &machine); err != nil {
		return nil, err
	}
	return &machine, nil
}

// doGET performs a GET with bounded retries on transient failures.
func (c *Client) doGET(ctx context.Context, path string, params url.Values, out any) error {
	var lastErr error
	for attempt := 1; attempt <= maxGETAttempts; attempt++ {
		if err := c.do(ctx, http.MethodGet, path, params, nil, out); err != nil {
			lastErr = err
			if !isRetryable(err) || attempt == maxGETAttempts {
				return err
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(initialBackoff * time.Duration(attempt)):
			}
			continue
		}
		return nil
	}
	return lastErr
}

func (c *Client) do(ctx context.Context, method, path string, params url.Values, body, out any) error {
	token, err := c.accessToken(ctx)
	if err != nil {
		return err
	}
	status, payload, err := c.doOnce(ctx, method, path, params, body, token)
	if err != nil {
		return err
	}

	if status == http.StatusUnauthorized {
		token, err = c.refreshToken(ctx)
		if err != nil {
			return err
		}
		status, payload, err = c.doOnce(ctx, method, path, params, body, token)
		if err != nil {
			return err
		}
	}

	if status < 200 || status > 299 {
		return decodeAPIError(status, payload)
	}
	if out == nil || len(payload) == 0 {
		return nil
	}
	if err := json.Unmarshal(payload, out); err != nil {
		return fmt.Errorf("decoding nico response: %w", err)
	}
	return nil
}

// doOnce performs a single request and always closes the response body, so a
// retry cannot leak the previous connection.
func (c *Client) doOnce(ctx context.Context, method, path string, params url.Values, body any, token string) (int, []byte, error) {
	resp, err := c.send(ctx, method, path, params, body, token)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, fmt.Errorf("reading nico response: %w", err)
	}
	return resp.StatusCode, payload, nil
}

func (c *Client) send(ctx context.Context, method, path string, params url.Values, body any, token string) (*http.Response, error) {
	ref := *c.baseURL
	ref.Path = strings.TrimSuffix(ref.Path, "/") + "/v2/org/" + url.PathEscape(c.org) + "/nico" + path
	if params != nil {
		ref.RawQuery = params.Encode()
	}

	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("encoding nico request: %w", err)
		}
		reader = bytes.NewReader(encoded)
	}

	req, err := http.NewRequestWithContext(ctx, method, ref.String(), reader)
	if err != nil {
		return nil, fmt.Errorf("building nico request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("calling nico API: %w", err)
	}
	return resp, nil
}

func (c *Client) accessToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && time.Now().Before(c.tokenExpiry.Add(-tokenRefreshSkew)) {
		return c.token, nil
	}
	return c.fetchTokenLocked(ctx)
}

func (c *Client) refreshToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.fetchTokenLocked(ctx)
}

func (c *Client) fetchTokenLocked(ctx context.Context) (string, error) {
	secret := c.cfg.ClientSecret
	if c.cfg.ClientSecretFile != "" {
		data, err := os.ReadFile(c.cfg.ClientSecretFile)
		if err != nil {
			return "", fmt.Errorf("reading nico client secret: %w", err)
		}
		secret = strings.TrimSpace(string(data))
	}
	if secret == "" {
		return "", errors.New("nico client secret is empty")
	}

	form := url.Values{}
	form.Set("grant_type", "client_credentials")

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("building nico token request: %w", err)
	}
	req.SetBasicAuth(c.cfg.ClientID, secret)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("requesting nico access token: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("reading nico token response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", fmt.Errorf("nico token request failed with status %d", resp.StatusCode)
	}

	var tokenResp struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(payload, &tokenResp); err != nil {
		return "", fmt.Errorf("decoding nico token response: %w", err)
	}
	if tokenResp.AccessToken == "" {
		return "", errors.New("nico token response did not include an access token")
	}

	ttl := time.Duration(tokenResp.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = fallbackTokenTTL
	}
	c.token = tokenResp.AccessToken
	c.tokenExpiry = time.Now().Add(ttl)
	return c.token, nil
}

func decodeAPIError(statusCode int, payload []byte) error {
	apiErr := &APIError{StatusCode: statusCode}
	var body struct {
		Source    string `json:"source"`
		Message   string `json:"message"`
		Retryable *bool  `json:"retryable"`
	}
	if err := json.Unmarshal(payload, &body); err == nil {
		apiErr.Source = body.Source
		apiErr.Message = body.Message
		apiErr.Retryable = body.Retryable
	}
	return apiErr
}

func isRetryable(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	if apiErr.Retryable != nil {
		return *apiErr.Retryable
	}
	return apiErr.StatusCode == http.StatusTooManyRequests || apiErr.StatusCode >= 500
}
