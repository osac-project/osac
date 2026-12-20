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

// Package nico provides a narrow client for the subset of the NVIDIA NICo
// (Infra Controller) REST API used by the inventory adapter.
//
// The REST transport, request paths, and wire types come from NVIDIA's
// generated Go SDK. This package keeps the token cache, bounded GET retries,
// error classification, and the small domain model the adapter consumes.
package nico

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	sdk "github.com/NVIDIA/infra-controller/rest-api/sdk/standard"
	"github.com/NVIDIA/infra-controller/rest-api/sdk/standard/helpers"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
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
const MachineStatusReady = string(sdk.MACHINESTATUS_READY)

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
}

// Machine is the subset of the NICo Machine resource the inventory adapter uses.
type Machine struct {
	ID                       string            `json:"id"`
	SiteID                   string            `json:"siteId,omitempty"`
	InstanceTypeID           string            `json:"instanceTypeId,omitempty"`
	InstanceID               *string           `json:"instanceId,omitempty"`
	TenantID                 *string           `json:"tenantId,omitempty"`
	SerialNumber             string            `json:"serialNumber,omitempty"`
	Status                   string            `json:"status,omitempty"`
	Labels                   map[string]string `json:"labels,omitempty"`
	ControllerMachineID      *string           `json:"controllerMachineId,omitempty"`
	InfrastructureProviderID *string           `json:"infrastructureProviderId,omitempty"`
	// ProviderOrg is the org of the machine's infrastructure provider,
	// read from the includeRelation=InfrastructureProvider response.
	ProviderOrg       string             `json:"providerOrg,omitempty"`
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

// MachineMetadata contains the hardware discovered for a Machine.
type MachineMetadata struct {
	NetworkInterfaces []NetworkInterface `json:"networkInterfaces,omitempty"`
}

// NetworkInterface is an Ethernet interface reported by the machine.
type NetworkInterface struct {
	MACAddress string `json:"macAddress,omitempty"`
}

// InvalidReference identifies a NICo query reference that does not exist.
type InvalidReference string

const (
	InvalidReferenceNone          InvalidReference = ""
	InvalidReferenceInstanceType  InvalidReference = "instance type"
	InvalidReferenceSite          InvalidReference = "site"
	InvalidReferenceMachineLabels InvalidReference = "machine labels"
)

// APIError is a non-success response from the NICo API.
type APIError struct {
	StatusCode int
	Source     string
	Message    string
	Retryable  *bool
	// Reference is set when NICo rejected a query because the named instance
	// type or site does not exist.
	Reference InvalidReference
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

// IsInstanceTypeNotFound reports whether NICo rejected the query because the
// requested Instance Type does not exist.
func IsInstanceTypeNotFound(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Reference == InvalidReferenceInstanceType
}

// IsSiteNotFound reports whether NICo rejected the query because the requested
// Site does not exist.
func IsSiteNotFound(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Reference == InvalidReferenceSite
}

// IsMachineLabelCountExceeded reports whether NICo rejected a Machine label
// update because the label set exceeds its per-Machine limit.
func IsMachineLabelCountExceeded(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Reference == InvalidReferenceMachineLabels
}

// IsConflict reports whether err is a NICo 409 response, meaning another
// power operation is already in progress.
func IsConflict(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusConflict
}

// Client is a concurrency-safe NICo REST client.
type Client struct {
	org         string
	http        *http.Client
	cfg         Config
	machineAPI  *sdk.MachineAPIService
	trayAPI     *sdk.TrayAPIService
	instanceAPI *sdk.InstanceAPIService

	mu    sync.Mutex
	token *oauth2.Token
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
	if !validScheme(base.Scheme) {
		return nil, fmt.Errorf("nico url must use http or https (got %q)", base.Scheme)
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
	if !validScheme(tokenURL.Scheme) {
		return nil, fmt.Errorf("nico tokenUrl must use http or https (got %q)", tokenURL.Scheme)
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

	httpClient := &http.Client{Timeout: defaultHTTPTimeout, Transport: transport}
	sdkConfig := sdk.NewConfiguration()
	sdkConfig.Servers = sdk.ServerConfigurations{{URL: strings.TrimRight(cfg.URL, "/")}}
	sdkConfig.HTTPClient = httpClient

	api := sdk.NewAPIClient(sdkConfig)
	return &Client{
		org:         cfg.Org,
		http:        httpClient,
		cfg:         cfg,
		machineAPI:  api.MachineAPI,
		trayAPI:     api.TrayAPI,
		instanceAPI: api.InstanceAPI,
	}, nil
}

func validScheme(scheme string) bool {
	return scheme == "https" || scheme == "http"
}

// FindReadyMachine chooses a random match from the first page with an eligible Machine.
func (c *Client) FindReadyMachine(ctx context.Context, siteID, instanceTypeID string, matches func(*Machine) bool) (*Machine, error) {
	seen := 0
	for page := 1; page <= maxPages; page++ {
		batch, resp, err := c.listMachines(ctx, siteID, instanceTypeID, page)
		if err != nil {
			return nil, err
		}
		seen += len(batch)
		lastPage := len(batch) < DefaultPageSize
		if resp != nil && resp.Header.Get(helpers.PaginationHeader) != "" {
			pagination, err := helpers.GetPaginationResponse(ctx, resp)
			if err != nil {
				return nil, fmt.Errorf("invalid NICo %s header: %w", helpers.PaginationHeader, err)
			}
			if pagination.Total < 0 {
				return nil, errors.New("invalid NICo X-Pagination total")
			}
			lastPage = seen >= pagination.Total
			if !lastPage && len(batch) == 0 {
				return nil, fmt.Errorf("empty NICo page before advertised total %d", pagination.Total)
			}
		}
		for _, i := range rand.Perm(len(batch)) {
			m := &batch[i]
			// NICo can report InUse if an allocation committed after the list was filtered.
			if m.Status == MachineStatusReady && matches(m) {
				return m, nil
			}
		}
		if lastPage {
			return nil, nil
		}
	}
	return nil, fmt.Errorf("machine listing exceeded %d pages", maxPages)
}

func (c *Client) listMachines(ctx context.Context, siteID, instanceTypeID string, page int) ([]Machine, *http.Response, error) {
	sdkMachines, resp, err := doGET(ctx, c, func(ctx context.Context) ([]sdk.Machine, *http.Response, error) {
		request := c.machineAPI.GetAllMachine(ctx, c.org).
			Status([]string{MachineStatusReady}).
			IsMissingOnSite(false).
			OrderBy("ID_ASC").
			PageNumber(int32(page)).
			PageSize(int32(DefaultPageSize))
		if instanceTypeID != "" {
			request = request.InstanceTypeId([]string{instanceTypeID})
		}
		if siteID != "" {
			request = request.SiteId(siteID).HasInstance(false)
		}
		return request.Execute()
	})
	if err != nil {
		return nil, resp, err
	}
	machines := make([]Machine, len(sdkMachines))
	for i := range sdkMachines {
		machines[i] = machineFromSDK(&sdkMachines[i])
	}
	return machines, resp, nil
}

// GetMachine returns a Machine, optionally with discovered hardware. The
// provider org comes from the machine's infrastructure-provider relation and
// routes power, tray, and provider calls.
func (c *Client) GetMachine(ctx context.Context, machineID string, includeMetadata bool) (*Machine, error) {
	if machineID == "" {
		return nil, errors.New("machine id is required")
	}
	machine, _, err := doGET(ctx, c, func(ctx context.Context) (*Machine, *http.Response, error) {
		return c.getMachine(ctx, machineID, includeMetadata)
	})
	if err != nil {
		return nil, err
	}
	if machine == nil || machine.ID == "" {
		return nil, errors.New("nico machine response was empty")
	}
	return machine, nil
}

// getMachine fetches one Machine. The generated SDK model drops the
// infrastructureProvider relation (the OpenAPI spec does not declare it), so
// the response is decoded here. The token arrives via sdk.ContextAccessToken.
func (c *Client) getMachine(ctx context.Context, machineID string, includeMetadata bool) (*Machine, *http.Response, error) {
	query := url.Values{}
	query.Set("includeRelation", "InfrastructureProvider")
	if includeMetadata {
		query.Set("includeMetadata", "true")
	}
	endpoint := strings.TrimRight(c.cfg.URL, "/") +
		"/v2/org/" + url.PathEscape(c.org) +
		"/nico/machine/" + url.PathEscape(machineID) + "?" + query.Encode()

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, nil, err
	}
	request.Header.Set("Accept", "application/json")
	if token, ok := ctx.Value(sdk.ContextAccessToken).(string); ok && token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := c.http.Do(request)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, response, err
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, response, decodeAPIError(response.StatusCode, body)
	}
	var sdkMachine sdk.Machine
	if err := json.Unmarshal(body, &sdkMachine); err != nil {
		return nil, response, fmt.Errorf("decoding nico machine response: %w", err)
	}
	var relation struct {
		InfrastructureProvider *struct {
			Org string `json:"org"`
		} `json:"infrastructureProvider"`
	}
	if err := json.Unmarshal(body, &relation); err != nil {
		return nil, response, fmt.Errorf("decoding nico machine response: %w", err)
	}
	result := machineFromSDK(&sdkMachine)
	if relation.InfrastructureProvider != nil {
		result.ProviderOrg = relation.InfrastructureProvider.Org
	}
	return &result, response, nil
}

// PatchMachineLabels replaces the machine label set. The NICo API overwrites
// existing labels, so callers must send the complete desired set.
func (c *Client) PatchMachineLabels(ctx context.Context, machineID string, labels map[string]string) (*Machine, error) {
	if machineID == "" {
		return nil, errors.New("machine id is required")
	}
	machine, resp, err := callWithAuthRetry(c, ctx, func(ctx context.Context) (*sdk.Machine, *http.Response, error) {
		return c.machineAPI.UpdateMachine(ctx, c.org, machineID).
			MachineUpdateRequest(sdk.MachineUpdateRequest{Labels: labels}).
			Execute()
	})
	if err != nil {
		return nil, asAPIError(resp, err)
	}
	if machine == nil {
		return nil, errors.New("nico machine response was empty")
	}
	result := machineFromSDK(machine)
	return &result, nil
}

// Machine power actions accepted by the NICo Machine power endpoint.
const (
	// MachinePowerActionOn powers the Machine on.
	MachinePowerActionOn = "On"
	// MachinePowerActionForceOff cuts power immediately (non-graceful; the
	// machine action set has no plain Off) even when an Instance is attached.
	MachinePowerActionForceOff = "ForceOff"
)

// Tray power observations reported for the hardware hosting a Machine.
const (
	TrayPowerStateOn          = "On"
	TrayPowerStateOff         = "Off"
	TrayPowerStatePoweringOn  = "PoweringOn"
	TrayPowerStatePoweringOff = "PoweringOff"
	TrayPowerStateUnknown     = "Unknown"

	// PowerPolicyStatusAvailable marks a readable stored policy; disabled
	// power management reports Available with the
	// PowerManagerDisabled state.
	PowerPolicyStatusAvailable = "Available"
	// PowerPolicyStatusUnavailable marks a policy or managed target that
	// could not be found; it does not prove an intentionally absent policy.
	PowerPolicyStatusUnavailable = "Unavailable"
	// PowerPolicyStatusNotApplicable marks resources without a compute
	// policy, such as managed switches and shelves.
	PowerPolicyStatusNotApplicable = "NotApplicable"

	// PowerPolicyStatePowerManagerDisabled is the stored policy when power
	// management is disabled; it is a policy, not missing information.
	PowerPolicyStatePowerManagerDisabled = "PowerManagerDisabled"
)

// TrayPower is the tray power state as NICo reports it: the live hardware
// observation and the power manager's stored policy are independent sections
// that can describe different instants.
type TrayPower struct {
	// State is the observed state, one of the TrayPowerState values.
	State string
	// DesiredStatus is the stored policy status, one of the
	// PowerPolicyStatus values.
	DesiredStatus string
	// DesiredState is the stored policy when DesiredStatus is Available:
	// On, Off, or PowerManagerDisabled. Empty otherwise.
	DesiredState string
}

// InstanceStatusReady is the NICo instance status for a provisioned Instance.
const InstanceStatusReady = string(sdk.INSTANCESTATUS_READY)

// Instance is the subset of the NICo Instance resource used for restarts.
type Instance struct {
	ID        string            `json:"id,omitempty"`
	MachineID string            `json:"machineId,omitempty"`
	Status    string            `json:"status,omitempty"`
	Labels    map[string]string `json:"labels,omitempty"`
}

// MachinePowerControl applies a Redfish power action to a Machine in the
// provider org. The request acknowledges any attached Instance because BMF
// verifies allocation ownership before requesting a power change.
func (c *Client) MachinePowerControl(ctx context.Context, providerOrg, machineID, action string) error {
	if machineID == "" {
		return errors.New("machine id is required")
	}
	if providerOrg == "" {
		return errors.New("provider org is required")
	}
	acknowledge := true
	_, resp, err := callWithAuthRetry(c, ctx, func(ctx context.Context) (*sdk.MessageResponse, *http.Response, error) {
		return c.machineAPI.MachinePowerControlMachine(ctx, providerOrg, machineID).
			MachinePowerControlRequest(sdk.MachinePowerControlRequest{
				Action:                      action,
				AcknowledgeAttachedInstance: &acknowledge,
			}).
			Execute()
	})
	if err != nil {
		return asAPIError(resp, err)
	}
	return nil
}

// GetTrayPower returns the tray power state of the tray hosting the
// Machine's controller hardware: the live observation and the stored power
// policy, read from the tray power endpoint. The controller machine ID is
// the tray component ID; the site is required.
func (c *Client) GetTrayPower(ctx context.Context, providerOrg, controllerMachineID, siteID string) (*TrayPower, error) {
	if controllerMachineID == "" {
		return nil, errors.New("controller machine id is required")
	}
	if providerOrg == "" {
		return nil, errors.New("provider org is required")
	}
	if siteID == "" {
		return nil, errors.New("site id is required")
	}
	power, _, err := doGET(ctx, c, func(ctx context.Context) (*sdk.TrayPowerState, *http.Response, error) {
		return c.trayAPI.GetTrayPowerState(ctx, providerOrg, controllerMachineID).SiteId(siteID).Execute()
	})
	if err != nil {
		return nil, err
	}
	tray := &TrayPower{}
	if state := power.Actual.State.Get(); state != nil {
		tray.State = *state
	} else if readErr := power.Actual.Error.Get(); readErr != nil {
		return nil, fmt.Errorf("nico tray power read failed: %s", *readErr)
	} else {
		return nil, errors.New("nico tray power response reported no state")
	}
	tray.DesiredStatus = power.Desired.Status
	if state := power.Desired.State.Get(); state != nil {
		tray.DesiredState = *state
	}
	return tray, nil
}

// GetInstance returns the Instance in the tenant org.
func (c *Client) GetInstance(ctx context.Context, tenantOrg, instanceID string) (*Instance, error) {
	if instanceID == "" {
		return nil, errors.New("instance id is required")
	}
	if tenantOrg == "" {
		return nil, errors.New("tenant org is required")
	}
	instance, _, err := doGET(ctx, c, func(ctx context.Context) (*sdk.Instance, *http.Response, error) {
		return c.instanceAPI.GetInstance(ctx, tenantOrg, instanceID).Execute()
	})
	if err != nil {
		return nil, err
	}
	if instance == nil {
		return nil, errors.New("nico instance response was empty")
	}
	result := Instance{ID: instance.Id, Labels: instance.Labels}
	result.Status = string(instance.Status)
	if machineID := instance.MachineId.Get(); machineID != nil {
		result.MachineID = *machineID
	}
	return &result, nil
}

// TriggerInstanceReboot requests a reboot of the tenant's Instance and
// returns without waiting for the Instance to return to Ready.
func (c *Client) TriggerInstanceReboot(ctx context.Context, tenantOrg, instanceID string) error {
	if instanceID == "" {
		return errors.New("instance id is required")
	}
	if tenantOrg == "" {
		return errors.New("tenant org is required")
	}
	reboot := true
	nullableReboot := sdk.NewNullableBool(&reboot)
	_, resp, err := callWithAuthRetry(c, ctx, func(ctx context.Context) (*sdk.Instance, *http.Response, error) {
		return c.instanceAPI.UpdateInstance(ctx, tenantOrg, instanceID).
			InstanceUpdateRequest(sdk.InstanceUpdateRequest{
				TriggerReboot: *nullableReboot,
			}).
			Execute()
	})
	if err != nil {
		return asAPIError(resp, err)
	}
	return nil
}

// doGET performs a GET with bounded retries on transient failures.
func doGET[T any](ctx context.Context, c *Client, call func(context.Context) (T, *http.Response, error)) (T, *http.Response, error) {
	var zero T
	for attempt := 1; ; attempt++ {
		result, resp, err := callWithAuthRetry(c, ctx, call)
		if err == nil {
			return result, resp, nil
		}
		apiErr := asAPIError(resp, err)
		if !isRetryable(apiErr) || attempt == maxGETAttempts {
			return zero, resp, apiErr
		}
		select {
		case <-ctx.Done():
			return zero, resp, ctx.Err()
		case <-time.After(initialBackoff * time.Duration(attempt)):
		}
	}
}

// callWithAuthRetry injects a cached OIDC token and refreshes it once on a 401.
func callWithAuthRetry[T any](c *Client, ctx context.Context, call func(context.Context) (T, *http.Response, error)) (T, *http.Response, error) {
	var zero T
	token, err := c.accessToken(ctx, "")
	if err != nil {
		return zero, nil, err
	}
	result, resp, err := call(context.WithValue(ctx, sdk.ContextAccessToken, token))
	if resp == nil || resp.StatusCode != http.StatusUnauthorized {
		return result, resp, err
	}
	token, err = c.accessToken(ctx, token)
	if err != nil {
		// Return a nil response so the caller's asAPIError does not
		// classify the failure from the stale API 401 — the refresh error
		// is the actual cause and must surface unchanged.
		return zero, nil, err
	}
	return call(context.WithValue(ctx, sdk.ContextAccessToken, token))
}

func (c *Client) accessToken(ctx context.Context, rejected string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != nil && c.token.AccessToken != rejected && time.Now().Add(tokenRefreshSkew).Before(c.token.Expiry) {
		return c.token.AccessToken, nil
	}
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
	grant := clientcredentials.Config{
		ClientID: c.cfg.ClientID, ClientSecret: secret, TokenURL: c.cfg.TokenURL, AuthStyle: oauth2.AuthStyleInHeader,
	}
	token, err := grant.Token(context.WithValue(ctx, oauth2.HTTPClient, c.http))
	if err != nil {
		var response *oauth2.RetrieveError
		if errors.As(err, &response) && response.Response != nil {
			return "", fmt.Errorf("nico token request failed with status %d", response.Response.StatusCode)
		}
		return "", fmt.Errorf("requesting nico access token: %w", err)
	}
	if token.Expiry.IsZero() {
		token.Expiry = time.Now().Add(fallbackTokenTTL)
	}
	c.token = token
	return token.AccessToken, nil
}

func asAPIError(resp *http.Response, err error) error {
	if err == nil {
		return nil
	}
	if apiErr, ok := errors.AsType[*APIError](err); ok {
		return apiErr
	}
	if resp == nil || resp.StatusCode < 300 {
		return err
	}
	var body []byte
	if generic, ok := errors.AsType[*sdk.GenericOpenAPIError](err); ok {
		body = generic.Body()
	}
	return decodeAPIError(resp.StatusCode, body)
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
		if statusCode == http.StatusBadRequest {
			switch {
			case strings.Contains(apiErr.Message, "Could not find Instance Type specified in query"):
				apiErr.Reference = InvalidReferenceInstanceType
			case strings.Contains(apiErr.Message, "Could not find Site specified in query"):
				apiErr.Reference = InvalidReferenceSite
			case strings.Contains(apiErr.Message, "up to 10 key/value pairs can be specified in labels"):
				apiErr.Reference = InvalidReferenceMachineLabels
			}
		}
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

func machineFromSDK(m *sdk.Machine) Machine {
	if m == nil {
		return Machine{}
	}
	machine := Machine{
		ID:             m.Id,
		SiteID:         m.SiteId,
		InstanceTypeID: valueOrZero(m.InstanceTypeId.Get()),
		InstanceID:     m.InstanceId.Get(),
		TenantID:       m.TenantId.Get(),
		SerialNumber:   valueOrZero(m.SerialNumber.Get()),
		Labels:         m.Labels,
	}
	if m.ControllerMachineId != "" {
		machine.ControllerMachineID = &m.ControllerMachineId
	}
	if m.InfrastructureProviderId != "" {
		machine.InfrastructureProviderID = &m.InfrastructureProviderId
	}
	machine.Status = string(m.Status)
	for _, iface := range m.MachineInterfaces {
		machine.MachineInterfaces = append(machine.MachineInterfaces, MachineInterface{
			MACAddress: valueOrZero(iface.MacAddress.Get()),
			Hostname:   valueOrZero(iface.Hostname.Get()),
			IsPrimary:  iface.IsPrimary,
		})
	}
	if m.Metadata != nil {
		metadata := &MachineMetadata{}
		for _, iface := range m.Metadata.NetworkInterfaces {
			metadata.NetworkInterfaces = append(metadata.NetworkInterfaces, NetworkInterface{
				MACAddress: valueOrZero(iface.MacAddress.Get()),
			})
		}
		machine.Metadata = metadata
	}
	return machine
}

func valueOrZero[T any](value *T) T {
	if value == nil {
		var zero T
		return zero
	}
	return *value
}
