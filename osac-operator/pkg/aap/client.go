// Package aap provides a client for interacting with the Ansible Automation Platform (AAP) REST API.
package aap

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"
)

// NotFoundError indicates a resource was not found in AAP (HTTP 404).
// This typically happens when querying for jobs that have been purged.
type NotFoundError struct {
	Resource string // e.g., "job 123", "template foo"
	URL      string
}

func (e *NotFoundError) Error() string {
	return fmt.Sprintf("resource not found: %s", e.Resource)
}

// MethodNotAllowedError indicates the requested operation is not allowed (HTTP 405).
// For job cancellation, this typically means the job is already in a terminal state.
type MethodNotAllowedError struct {
	Operation string // e.g., "cancel job 123"
	URL       string
}

func (e *MethodNotAllowedError) Error() string {
	return fmt.Sprintf("method not allowed: %s", e.Operation)
}

const (
	// APIVersion is the AAP API version path
	APIVersion = "v2"

	// AAP template endpoint paths
	JobTemplatesEndpoint         = "job_templates"
	WorkflowJobTemplatesEndpoint = "workflow_job_templates"
)

// BareMetalHostProvisioningTemplateID is the fixed shared Bare Metal InstanceType
// catalog template used to create CaaS worker BMIs. It must match the AAP
// bm_host_provisioning template catalog entry.
const BareMetalHostProvisioningTemplateID = "osac.templates.bm_host_provisioning"

// Client provides an HTTP client for interacting with AAP (Ansible Automation Platform) REST API.
type Client struct {
	baseURL       string
	httpClient    *http.Client
	token         string
	templateCache sync.Map // map[string]*Template - caches template name → template (with ID, name, type)
	orgCache      sync.Map // map[string]int - organization name → ID
}

// queryName is the name filter of AAP list queries and the name field of AAP objects.
const queryName = "name"

// NewClient creates a new AAP API client.
// When insecureSkipVerify is true, TLS certificate verification is disabled (InsecureSkipVerify) for AAP API requests.
func NewClient(baseURL, token string, insecureSkipVerify bool) *Client {
	transport := &http.Transport{}
	if insecureSkipVerify {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	return &Client{
		baseURL: baseURL,
		token:   token,
		httpClient: &http.Client{
			Timeout:   30 * time.Second,
			Transport: transport,
		},
	}
}

// LaunchJobTemplateRequest contains parameters for launching a job template.
type LaunchJobTemplateRequest struct {
	TemplateID    int
	TemplateName  string
	ExtraVars     map[string]any
	CredentialIDs []int
	// Labels are AAP label IDs attached to the job; the template must set
	// ask_labels_on_launch.
	Labels    []int
	Sensitive bool
}

// LaunchJobTemplateResponse contains the response from launching a job template.
type LaunchJobTemplateResponse struct {
	JobID int `json:"id"`
}

// LaunchWorkflowTemplateRequest contains parameters for launching a workflow template.
type LaunchWorkflowTemplateRequest struct {
	TemplateID   int
	TemplateName string
	ExtraVars    map[string]any
	Sensitive    bool
}

// LaunchWorkflowTemplateResponse contains the response from launching a workflow template.
type LaunchWorkflowTemplateResponse struct {
	JobID int `json:"id"`
}

// Job represents an AAP job with status information.
type Job struct {
	ID                     int       `json:"id"`
	Status                 string    `json:"status"`
	Playbook               string    `json:"playbook"`
	ProjectID              int       `json:"project"`
	InstanceGroupID        int       `json:"instance_group"`
	ExecutionEnvironmentID int       `json:"execution_environment"`
	SCMRevision            string    `json:"scm_revision"`
	Created                time.Time `json:"created"`
	Started                time.Time `json:"started"`
	Finished               time.Time `json:"finished"`
	ExtraVars              string    `json:"extra_vars"` // AAP returns this as a JSON-encoded string
	ResultTraceback        string    `json:"result_traceback"`
	// JobExplanation is AAP's explanation of how the job ended, for example
	// the timeout explanation.
	JobExplanation string          `json:"job_explanation"`
	Artifacts      json.RawMessage `json:"artifacts,omitempty"`
}

type jobsPage struct {
	Next    *string `json:"next"`
	Results []Job   `json:"results"`
}

// TemplateType represents the type of AAP template.
type TemplateType string

const (
	TemplateTypeJob      TemplateType = "job_template"
	TemplateTypeWorkflow TemplateType = "workflow_job_template"
)

// Template represents an AAP job template or workflow job template.
type Template struct {
	ID   int          `json:"id"`
	Name string       `json:"name"`
	Type TemplateType `json:"-"` // Type is determined by which endpoint returned the template
}

// LaunchJobTemplate launches a job template and returns the job ID.
func (c *Client) LaunchJobTemplate(ctx context.Context, req LaunchJobTemplateRequest) (*LaunchJobTemplateResponse, error) {
	if req.ExtraVars != nil {
		if err := ValidateProtectedNetrisExtraVars(req.ExtraVars); err != nil {
			return nil, fmt.Errorf("refusing job template launch: %w", err)
		}
	}
	identifier := req.TemplateName
	if req.TemplateID > 0 {
		identifier = fmt.Sprintf("%d", req.TemplateID)
	}
	url := fmt.Sprintf("%s/%s/%s/%s/launch/", c.baseURL, APIVersion, JobTemplatesEndpoint, identifier)

	payload := map[string]any{
		"extra_vars": req.ExtraVars,
	}
	if len(req.CredentialIDs) > 0 {
		payload["credentials"] = req.CredentialIDs
	}
	if len(req.Labels) > 0 {
		payload["labels"] = req.Labels
	}

	// Credential-bearing launches may receive an AAP error response that echoes
	// request data. Treat them as sensitive even when callers omit the flag.
	sensitive := req.Sensitive || len(req.CredentialIDs) > 0
	resp, err := c.doTemplateRequest(ctx, http.MethodPost, url, payload, req.TemplateName, sensitive)
	if err != nil {
		return nil, fmt.Errorf("failed to launch job template: %w", err)
	}

	var launchResp LaunchJobTemplateResponse
	if err := json.Unmarshal(resp, &launchResp); err != nil {
		return nil, fmt.Errorf("failed to parse launch response: %w", err)
	}

	return &launchResp, nil
}

// LaunchWorkflowTemplate launches a workflow template and returns the job ID.
func (c *Client) LaunchWorkflowTemplate(ctx context.Context, req LaunchWorkflowTemplateRequest) (*LaunchWorkflowTemplateResponse, error) {
	if req.ExtraVars != nil {
		if err := ValidateProtectedNetrisExtraVars(req.ExtraVars); err != nil {
			return nil, fmt.Errorf("refusing workflow template launch: %w", err)
		}
	}
	identifier := req.TemplateName
	if req.TemplateID > 0 {
		identifier = fmt.Sprintf("%d", req.TemplateID)
	}
	url := fmt.Sprintf("%s/%s/%s/%s/launch/", c.baseURL, APIVersion, WorkflowJobTemplatesEndpoint, identifier)

	payload := map[string]any{
		"extra_vars": req.ExtraVars,
	}

	resp, err := c.doTemplateRequest(ctx, http.MethodPost, url, payload, req.TemplateName, req.Sensitive)
	if err != nil {
		return nil, fmt.Errorf("failed to launch workflow template: %w", err)
	}

	var launchResp LaunchWorkflowTemplateResponse
	if err := json.Unmarshal(resp, &launchResp); err != nil {
		return nil, fmt.Errorf("failed to parse launch response: %w", err)
	}

	return &launchResp, nil
}

// validateJobID rejects job IDs that do not match the numeric AAP job ID
// format produced by LaunchJobTemplate/LaunchWorkflowTemplate. Job IDs are
// interpolated into request URLs; anything else could alter the request path.
func validateJobID(jobID string) error {
	if _, err := strconv.Atoi(jobID); err != nil {
		return fmt.Errorf("invalid job ID %q", jobID)
	}
	return nil
}

// GetJob retrieves job status by job ID.
func (c *Client) GetJob(ctx context.Context, jobID string) (*Job, error) {
	if err := validateJobID(jobID); err != nil {
		return nil, err
	}
	url := fmt.Sprintf("%s/%s/jobs/%s/", c.baseURL, APIVersion, jobID)

	resp, err := c.doRequest(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to get job: %w", err)
	}

	var job Job
	if err := json.Unmarshal(resp, &job); err != nil {
		return nil, fmt.Errorf("failed to parse job response: %w", err)
	}

	return &job, nil
}

// ListJobsByLabel returns the jobs that carry the AAP label with the given
// name, lowest job ID first. The list entries carry no artifacts; read a job
// with GetJob for its result.
func (c *Client) ListJobsByLabel(ctx context.Context, labelName string) ([]Job, error) {
	return c.listJobs(ctx, url.Values{
		"labels__name": {labelName},
	}, fmt.Sprintf("label %s", labelName), 10)
}

// ListJobsByPlaybook returns retained attempts created since the resource existed,
// oldest first. Jobs from different templates running the same playbook are included.
func (c *Client) ListJobsByPlaybook(ctx context.Context, playbook string, since time.Time) ([]Job, error) {
	if playbook == "" || since.IsZero() {
		return nil, fmt.Errorf("job playbook and creation time must be provided")
	}
	return c.listJobs(ctx, url.Values{
		"playbook":     {playbook},
		"created__gte": {since.UTC().Format(time.RFC3339Nano)},
	}, fmt.Sprintf("playbook %s", playbook), 100)
}

// ListActiveJobsByPlaybook excludes terminal history when checking installation reuse.
func (c *Client) ListActiveJobsByPlaybook(ctx context.Context, playbook string) ([]Job, error) {
	if playbook == "" {
		return nil, fmt.Errorf("job playbook must be provided")
	}
	return c.listJobs(ctx, url.Values{
		"playbook":        {playbook},
		"not__status__in": {"successful,failed,error,canceled"},
	}, fmt.Sprintf("active playbook %s", playbook), 100)
}

// listJobs reads filtered pages in job ID order.
func (c *Client) listJobs(ctx context.Context, query url.Values, description string, maxPages int) ([]Job, error) {
	query.Set("order_by", "id")
	query.Set("page_size", "200")
	jobs := make([]Job, 0)
	lastID := 0
	for range maxPages {
		endpoint := fmt.Sprintf("%s/%s/jobs/?%s", c.baseURL, APIVersion, query.Encode())
		resp, err := c.doRequestWithRedaction(ctx, http.MethodGet, endpoint, nil, true)
		if err != nil {
			return nil, fmt.Errorf("failed to list jobs for %s: %w", description, err)
		}
		var result jobsPage
		if err := json.Unmarshal(resp, &result); err != nil {
			return nil, fmt.Errorf("failed to parse job list for %s: %w", description, err)
		}
		jobs = append(jobs, result.Results...)
		if result.Next == nil || *result.Next == "" {
			return jobs, nil
		}
		if len(result.Results) == 0 || result.Results[len(result.Results)-1].ID <= lastID {
			return nil, fmt.Errorf("job list for %s did not advance past ID %d", description, lastID)
		}
		lastID = result.Results[len(result.Results)-1].ID
		query.Set("id__gt", strconv.Itoa(lastID))
	}
	return nil, fmt.Errorf("job list for %s exceeded %d pages", description, maxPages)
}

type namedObject struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type namedPage struct {
	Count   int           `json:"count"`
	Results []namedObject `json:"results"`
}

// OrganizationID returns the ID of the AAP organization. organization is the
// organization name or its numeric ID.
func (c *Client) OrganizationID(ctx context.Context, organization string) (int, error) {
	if organization == "" {
		return 0, errors.New("AAP organization is not configured")
	}
	if id, err := strconv.Atoi(organization); err == nil && id > 0 {
		return id, nil
	}
	if cached, ok := c.orgCache.Load(organization); ok {
		return cached.(int), nil
	}
	endpoint := fmt.Sprintf("%s/%s/organizations/?%s", c.baseURL, APIVersion, url.Values{queryName: {organization}}.Encode())
	resp, err := c.doRequest(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, fmt.Errorf("failed to look up AAP organization %s: %w", organization, err)
	}
	var page namedPage
	if err := json.Unmarshal(resp, &page); err != nil {
		return 0, fmt.Errorf("failed to parse AAP organization lookup: %w", err)
	}
	if len(page.Results) == 0 {
		return 0, fmt.Errorf("AAP organization %s not found", organization)
	}
	c.orgCache.Store(organization, page.Results[0].ID)
	return page.Results[0].ID, nil
}

// EnsureLabel returns the ID of the AAP label with the given name in the
// organization, creating the label when it is missing. organization is the
// organization name or its numeric ID. Labels are not cached: each label
// names one attempt of one task and is used once.
func (c *Client) EnsureLabel(ctx context.Context, organization, name string) (int, error) {
	orgID, err := c.OrganizationID(ctx, organization)
	if err != nil {
		return 0, err
	}
	query := url.Values{queryName: {name}, "organization": {strconv.Itoa(orgID)}}
	endpoint := fmt.Sprintf("%s/%s/labels/?%s", c.baseURL, APIVersion, query.Encode())
	resp, err := c.doRequest(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, fmt.Errorf("failed to look up AAP label %s: %w", name, err)
	}
	var page namedPage
	if err := json.Unmarshal(resp, &page); err != nil {
		return 0, fmt.Errorf("failed to parse AAP label lookup: %w", err)
	}
	for _, label := range page.Results {
		if label.Name == name {
			return label.ID, nil
		}
	}
	endpoint = fmt.Sprintf("%s/%s/labels/", c.baseURL, APIVersion)
	resp, err = c.doRequest(ctx, http.MethodPost, endpoint, map[string]any{queryName: name, "organization": orgID})
	if err != nil {
		return 0, fmt.Errorf("failed to create AAP label %s: %w", name, err)
	}
	var created namedObject
	if err := json.Unmarshal(resp, &created); err != nil {
		return 0, fmt.Errorf("failed to parse AAP label create response: %w", err)
	}
	return created.ID, nil
}

// CanCancelJobResponse contains the response from checking if a job can be canceled.
type CanCancelJobResponse struct {
	CanCancel bool `json:"can_cancel"`
}

// CanCancelJob checks if a job can be canceled.
// Returns true if the job is in a state that allows cancellation (pending/running).
func (c *Client) CanCancelJob(ctx context.Context, jobID string) (bool, error) {
	if err := validateJobID(jobID); err != nil {
		return false, err
	}
	url := fmt.Sprintf("%s/%s/jobs/%s/cancel/", c.baseURL, APIVersion, jobID)

	resp, err := c.doRequest(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false, fmt.Errorf("failed to check if job can be canceled: %w", err)
	}

	var canCancelResp CanCancelJobResponse
	if err := json.Unmarshal(resp, &canCancelResp); err != nil {
		return false, fmt.Errorf("failed to parse can_cancel response: %w", err)
	}

	return canCancelResp.CanCancel, nil
}

// CancelJob cancels a pending or running job.
// Returns nil if successful (HTTP 202), or an error if the job cannot be canceled (HTTP 405).
// Note: When canceling a job, AAP issues a SIGINT to the ansible-playbook process,
// which causes Ansible to stop dispatching new tasks. Tasks already dispatched to
// remote hosts will run to completion.
func (c *Client) CancelJob(ctx context.Context, jobID string) error {
	if err := validateJobID(jobID); err != nil {
		return err
	}
	url := fmt.Sprintf("%s/%s/jobs/%s/cancel/", c.baseURL, APIVersion, jobID)

	_, err := c.doRequest(ctx, http.MethodPost, url, nil)
	if err != nil {
		return fmt.Errorf("failed to cancel job: %w", err)
	}

	return nil
}

// getTemplateFromEndpoint queries a specific AAP template endpoint by name.
// Returns the template if found, or an error if not found or request failed.
func (c *Client) getTemplateFromEndpoint(ctx context.Context, templateEndpoint, templateName string, templateType TemplateType) (*Template, error) {
	url := fmt.Sprintf("%s/%s/%s/?name=%s", c.baseURL, APIVersion, templateEndpoint, templateName)
	resp, err := c.doRequest(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}

	var result struct {
		Count   int        `json:"count"`
		Results []Template `json:"results"`
	}
	if err := json.Unmarshal(resp, &result); err != nil {
		return nil, fmt.Errorf("failed to parse template lookup response: %w", err)
	}

	if result.Count == 0 {
		return nil, fmt.Errorf("template %s not found", templateName)
	}

	template := result.Results[0]
	template.Type = templateType
	return &template, nil
}

// GetTemplateByName queries AAP to find a template by name.
// Returns the template with its ID, name, and type.
// This method does not use caching.
func (c *Client) GetTemplateByName(ctx context.Context, templateName string) (*Template, error) {
	// Try job template first
	template, lookupErr := c.getTemplateFromEndpoint(ctx, JobTemplatesEndpoint, templateName, TemplateTypeJob)
	if lookupErr == nil {
		return template, nil
	}

	// Try workflow template
	template, lookupErr = c.getTemplateFromEndpoint(ctx, WorkflowJobTemplatesEndpoint, templateName, TemplateTypeWorkflow)
	if lookupErr == nil {
		return template, nil
	}

	return nil, fmt.Errorf("template %s not found as %s or %s", templateName, JobTemplatesEndpoint, WorkflowJobTemplatesEndpoint)
}

// GetTemplate retrieves a template by name with caching.
// Checks cache first, then queries AAP if not cached.
// Returns the template with ID, name, and type.
func (c *Client) GetTemplate(ctx context.Context, templateName string) (*Template, error) {
	// Check cache first
	if cached, ok := c.templateCache.Load(templateName); ok {
		return cached.(*Template), nil
	}

	// Not in cache, query AAP
	template, err := c.GetTemplateByName(ctx, templateName)
	if err != nil {
		return nil, err
	}

	// Store template in cache
	c.templateCache.Store(templateName, template)
	return template, nil
}

// invalidateTemplateCache removes a template from the cache.
// Called internally when template lookups fail to ensure fresh lookups on retry.
func (c *Client) invalidateTemplateCache(templateName string) {
	c.templateCache.Delete(templateName)
}

// ClearTemplateCache removes all templates from the cache.
func (c *Client) ClearTemplateCache() {
	c.templateCache.Range(func(key, value any) bool {
		c.templateCache.Delete(key)
		return true
	})
}

// doTemplateRequest performs an HTTP request for template operations with cache invalidation on 404.
// If the template is not found (404), it invalidates the cache to ensure fresh lookup on retry.
func (c *Client) doTemplateRequest(ctx context.Context, method, url string, payload any, templateName string, sensitive bool) ([]byte, error) {
	resp, err := c.doRequestWithRedaction(ctx, method, url, payload, sensitive)
	if err != nil {
		// If template not found (404), invalidate cache to ensure fresh lookup on retry
		var notFoundErr *NotFoundError
		if errors.As(err, &notFoundErr) {
			c.invalidateTemplateCache(templateName)
		}
		return nil, err
	}
	return resp, nil
}

// doRequest performs an HTTP request with authentication and returns the response body.
func (c *Client) doRequest(ctx context.Context, method, url string, payload any) ([]byte, error) {
	return c.doRequestWithRedaction(ctx, method, url, payload, false)
}

func (c *Client) doRequestWithRedaction(ctx context.Context, method, url string, payload any, sensitive bool) ([]byte, error) {
	log := ctrllog.FromContext(ctx)

	log.V(1).Info("AAP request starting", "method", method, "url", url)

	var body io.Reader
	if payload != nil {
		jsonData, err := json.Marshal(payload)
		if err != nil {
			log.Error(err, "AAP request failed to marshal payload", "method", method, "url", url)
			return nil, fmt.Errorf("failed to marshal payload: %w", err)
		}
		body = bytes.NewBuffer(jsonData)
	}

	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		log.Error(err, "AAP request failed to create request", "method", method, "url", url)
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", c.token))

	resp, err := c.httpClient.Do(req)
	if err != nil {
		log.Error(err, "AAP request failed to send", "method", method, "url", url)
		return nil, fmt.Errorf("failed to send request: %w", err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		log.Error(err, "AAP request failed to read response body", "method", method, "url", url, "status", resp.StatusCode)
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if sensitive {
			log.Info("AAP request returned non-success status", "method", method, "url", url, "status", resp.StatusCode)
			if resp.StatusCode == http.StatusNotFound {
				return nil, &NotFoundError{Resource: url, URL: url}
			}
			if resp.StatusCode == http.StatusMethodNotAllowed {
				return nil, &MethodNotAllowedError{Operation: fmt.Sprintf("%s %s", method, url), URL: url}
			}
			return nil, fmt.Errorf("received non-success status code %d", resp.StatusCode)
		}
		bodyPreview := string(respBody)
		if len(bodyPreview) > 500 {
			bodyPreview = bodyPreview[:500] + "..."
		}
		log.Info("AAP request returned non-success status", "method", method, "url", url, "status", resp.StatusCode, "responseBody", bodyPreview)
		// Return typed error for 404 Not Found
		if resp.StatusCode == http.StatusNotFound {
			return nil, &NotFoundError{
				Resource: url,
				URL:      url,
			}
		}
		// Return typed error for 405 Method Not Allowed
		if resp.StatusCode == http.StatusMethodNotAllowed {
			return nil, &MethodNotAllowedError{
				Operation: fmt.Sprintf("%s %s", method, url),
				URL:       url,
			}
		}
		return nil, fmt.Errorf("received non-success status code %d: %s", resp.StatusCode, string(respBody))
	}

	log.V(1).Info("AAP request succeeded", "method", method, "url", url, "status", resp.StatusCode)
	return respBody, nil
}
