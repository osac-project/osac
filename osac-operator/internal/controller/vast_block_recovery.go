/*
Copyright 2026 Red Hat Inc.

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

package controller

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

func resolveVASTBlockBackend(ctx context.Context, tiers StorageTiersLister, tier, recorded string) (string, error) {
	if recorded != "" || tiers == nil {
		return recorded, nil
	}
	ctx, cancel := context.WithTimeout(ctx, vastBlockLookupTimeout)
	defer cancel()
	filter, limit := "this.metadata.name == "+strconv.Quote(tier), int32(2)
	response, err := tiers.List(ctx, privatev1.StorageTiersListRequest_builder{Filter: &filter, Limit: &limit}.Build())
	if err != nil || response == nil {
		return "", errors.New("could not resolve the storage tier for VAST block selection")
	}
	items := response.GetItems()
	if response.GetTotal() > 1 || len(items) > 1 {
		return "", errors.New("VAST block storage tier is ambiguous")
	}
	if len(items) == 0 && response.GetTotal() == 0 {
		return "", nil
	}
	if len(items) == 0 || items[0].GetMetadata().GetName() != tier || items[0].GetMetadata().HasDeletionTimestamp() {
		return "", errors.New("storage tier response did not match the VAST block volume")
	}
	spec := items[0].GetSpec()
	if spec.GetProtocol() != privatev1.StorageProtocol_STORAGE_PROTOCOL_UNSPECIFIED && spec.GetProtocol() != privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK {
		return "", errors.New("VAST block volume tier no longer uses block storage")
	}
	backends := spec.GetBackends()
	if len(backends) > 1 {
		return "", errors.New("VAST block storage tier references more than one backend")
	}
	if len(backends) == 1 {
		backend := backends[0].GetBackendId()
		if backend == "" {
			return "", errors.New("VAST block storage tier has an empty backend association")
		}
		return backend, nil
	}
	return "", nil
}

func unresolvedVASTBlockCreate(vol *v1alpha1.Volume) bool {
	return vol.Status.VendorVolumeID == "" && vol.Status.VASTBlockCreate != nil
}

// createVASTBlock hands a definitive CSI success to the normal status path.
// A nil response means this path has already chosen a condition or retry.
func (r *VolumeReconciler) createVASTBlock(
	ctx context.Context, vol *v1alpha1.Volume, observedStatus *v1alpha1.VolumeStatus,
	provisioner VendorProvisioner, request VendorCreateVolumeRequest,
) (*VendorCreateVolumeResponse, ctrl.Result, error) {
	requeue := ctrl.Result{RequeueAfter: vastBlockLookupInterval}
	backend, err := resolveVASTBlockBackend(ctx, r.TiersClient, request.Tier, request.VendorContext[vendorContextBackendIDKey])
	if err != nil {
		setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionFalse, "VASTBlockSelectionBlocked", err.Error())
		return nil, requeue, nil
	}
	if backend != "" {
		if request.VendorContext == nil {
			request.VendorContext = make(map[string]string)
		}
		request.VendorContext[vendorContextBackendIDKey] = backend
	}
	var checkpointErr error
	request.checkpointVASTBlock = func(identity v1alpha1.VASTBlockCreateIdentity) error {
		checkpointErr = r.checkpointVASTBlock(ctx, vol, observedStatus, identity)
		return checkpointErr
	}
	resp, err := provisioner.CreateVolume(ctx, request)
	if checkpointErr != nil {
		return nil, ctrl.Result{}, checkpointErr
	}
	if unresolvedVASTBlockCreate(vol) && (err != nil || resp.Pending || resp.VendorVolumeID == "") {
		setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionFalse, "VASTBlockCreateUncertain",
			"CSI create did not return a durable result. The operator will check the original VAST target read-only.")
		return nil, requeue, nil
	}
	if errors.Is(err, errVASTBlockSecretMissing) && vol.Status.VASTBlockCreate == nil {
		setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionFalse, "VASTBlockSecretMissing",
			"Waiting for an eligible VAST block backend Secret for this volume.")
		return nil, requeue, nil
	}
	if errors.Is(err, errVASTBlockDialUnreachable) && vol.Status.VASTBlockCreate == nil {
		setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionFalse, "VASTBlockControllerUnreachable",
			"Waiting for a connection to the VAST block CSI controller. No create request was sent.")
		return nil, requeue, nil
	}
	if errors.Is(err, errVASTBlockPrepare) || errors.Is(err, ErrVendorControllerEndpointNotConfigured) {
		setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionFalse, "VASTBlockTargetNotReady", err.Error())
		return nil, requeue, nil
	}
	if err != nil {
		result, err := r.failProvisioning(vol, err.Error())
		return nil, result, err
	}
	return &resp, ctrl.Result{}, nil
}

func (r *VolumeReconciler) checkpointVASTBlock(ctx context.Context, vol *v1alpha1.Volume, observedStatus *v1alpha1.VolumeStatus, identity v1alpha1.VASTBlockCreateIdentity) error {
	checkpoint := vol.DeepCopy()
	checkpoint.Status.VASTBlockCreate = &identity
	// A pruned or otherwise unretained checkpoint could leave its condition
	// behind. Start the clock with this checkpoint, before sending CSI create.
	apimeta.RemoveStatusCondition(&checkpoint.Status.Conditions, vastBlockUnresolvedCondition)
	setVASTBlockUnresolvedCondition(checkpoint, r.vastBlockTime(), false)
	if err := r.updateStatusWithConflictRetry(ctx, checkpoint, observedStatus); err != nil {
		return err
	}
	// Compare the final CSI result against the API's normalized checkpoint.
	checkpoint.Status.DeepCopyInto(observedStatus)
	checkpoint.Status.DeepCopyInto(&vol.Status)
	if vol.Status.VASTBlockCreate == nil || *vol.Status.VASTBlockCreate != identity {
		return errors.New("API server did not retain the VAST block create checkpoint")
	}
	return nil
}

func (r *VolumeReconciler) reconcileVASTBlockLookup(ctx context.Context, vol *v1alpha1.Volume) ctrl.Result {
	identity := vol.Status.VASTBlockCreate
	reason := "VASTBlockLookupBlocked"
	message := "Original VAST block identity cannot be verified. Keep the finalizer and verify the vendor outcome."
	if identity != nil && vol.Status.Provider == storageProviderVAST && vol.Status.Protocol == v1alpha1.VolumeProtocolBlock &&
		identity.Tenant == vol.Annotations[osacTenantKey] && identity.Name == vol.Name {
		if provisioner, ok := r.VendorProvisioners[storageProviderVAST].(*VastVendorProvisioner); ok && provisioner != nil {
			found, err := provisioner.lookupVASTBlock(ctx, identity)
			switch {
			case errors.Is(err, errVASTRecoveryTLSKeyMismatch):
				reason, message = vastBlockTLSKeyMismatchReason, vastBlockTLSKeyMismatchMessage
			case err != nil:
				message = fmt.Sprintf("VAST block lookup blocked: %s. Confirm the original backend, VMS route, trust and tenant access before recovery.", err)
			case found:
				reason = "VASTBlockPresenceVerified"
				message = "VMS reports a block volume matching the original backend, tenant, view, name and size. Verify CSI completion before adoption or cleanup."
			default:
				reason = "VASTBlockNotObserved"
				message = "VMS has not observed the exact block volume. The original create may still complete."
			}
		}
	}
	setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionFalse, reason, message)
	if identity != nil {
		setVASTBlockUnresolvedCondition(vol, r.vastBlockTime(), reason == "VASTBlockPresenceVerified")
	}
	return ctrl.Result{RequeueAfter: vastBlockLookupInterval}
}

func (r *VolumeReconciler) vastBlockTime() time.Time {
	if r.vastBlockNow != nil {
		return r.vastBlockNow()
	}
	return time.Now()
}

// The condition stays True while CSI completion is unresolved. Updating its
// reason preserves LastTransitionTime, including across deletion and restart.
func setVASTBlockUnresolvedCondition(vol *v1alpha1.Volume, now time.Time, found bool) {
	reason := "AwaitingCSIResult"
	message := "The original VAST block create has no durable CSI result."
	prior := apimeta.FindStatusCondition(vol.Status.Conditions, vastBlockUnresolvedCondition)
	if !found && prior != nil && prior.Status == metav1.ConditionTrue && !prior.LastTransitionTime.IsZero() &&
		now.Sub(prior.LastTransitionTime.Time) >= vastBlockInvestigationAfter {
		reason = "ManualInvestigationRequired"
		message = "The original VAST block create is still unverified. Investigate the original CSI controller and VMS target."
	}
	apimeta.SetStatusCondition(&vol.Status.Conditions, metav1.Condition{
		Type: vastBlockUnresolvedCondition, Status: metav1.ConditionTrue, Reason: reason, Message: message,
		LastTransitionTime: metav1.NewTime(now),
	})
}

const (
	vastBlockLookupTimeout  = 10 * time.Second
	vastBlockLookupInterval = 30 * time.Second
	vastVMSResponseLimit    = 256 * 1024
	// Give the original request and a transient outage time to clear. This
	// threshold is only for diagnostics and does not change the retry interval.
	vastBlockInvestigationAfter    = time.Hour
	vastBlockUnresolvedCondition   = "VASTBlockCreateUnresolved"
	vastBlockTLSKeyMismatchReason  = "VASTBlockTLSKeyMismatch"
	vastBlockTLSKeyMismatchMessage = "The verified VMS TLS leaf public key differs from the recorded key. Confirm the certificate change with the storage administrator."
)

var (
	errVASTBlockPrepare           = errors.New("VAST block target verification before create failed")
	errVASTBlockSecretMissing     = errors.New("no VAST block backend Secret matches the volume")
	errVASTRecoveryUnbound        = errors.New("original VAST block target was not verified")
	errVASTRecoveryRoute          = errors.New("no approved VMS route matches the original backend and endpoint")
	errVASTRecoveryInvalid        = errors.New("VMS returned an invalid or incomplete lookup result")
	errVASTRecoveryMultiple       = errors.New("VMS returned multiple matching records")
	errVASTRecoveryIdentity       = errors.New("VMS record does not match the original block target")
	errVASTRecoveryTLSKeyMismatch = errors.New("VMS TLS leaf public key does not match the recorded key")
)

// ConfigureBlockRecovery enables direct VMS access only for administrator-approved
// backend=host[:port] routes. It has no effect on the NFS paths. A malformed
// configuration prevents block create rather than silently dropping trust.
func (p *VastVendorProvisioner) ConfigureBlockRecovery(routes, caFile string) error {
	if routes == "" && caFile == "" {
		return nil
	}
	config := &vastBlockVMS{routes: make(map[string]string)}
	config.err = config.configure(routes, caFile)
	p.blockRecovery = config
	return config.err
}

type vastBlockVMS struct {
	routes map[string]string
	roots  *x509.CertPool
	err    error
}

func (v *vastBlockVMS) configure(routes, caFile string) error {
	for entry := range strings.SplitSeq(routes, ",") {
		backend, host, ok := strings.Cut(strings.TrimSpace(entry), "=")
		authority, err := vastVMSAuthority(host)
		if !ok || err != nil || backend == "" || len(validation.IsValidLabelValue(backend)) != 0 || v.routes[backend] != "" {
			return errors.New("invalid VAST block recovery routes; expected unique backend=host[:port] entries")
		}
		v.routes[backend] = authority
	}
	if caFile == "" {
		return nil
	}
	roots, err := x509.SystemCertPool()
	if err != nil {
		return errors.New("could not load system roots for VAST block recovery")
	}
	pem, err := os.ReadFile(caFile)
	if err != nil || !roots.AppendCertsFromPEM(pem) {
		return errors.New("could not load the configured VAST block recovery CA")
	}
	v.roots = roots
	return nil
}

// Use the existing VAST HTTPS origin rules before passing a bare authority to
// either the pinned CSI driver's VMS session or the recovery HTTP client.
func vastVMSAuthority(raw string) (string, error) {
	authority, err := normalizeVASTManagementEndpoint(raw)
	return strings.ToLower(authority), err
}

func vastEndpointKey(authority string) string {
	hash := sha256.Sum256([]byte(authority))
	return hex.EncodeToString(hash[:])
}

func (v *vastBlockVMS) configured(backend string) bool {
	return v != nil && (v.err != nil || v.routes[backend] != "")
}

type vastVMSSession struct {
	client *http.Client
	origin string
	tenant string
	token  string
	// The first verified TLS handshake binds every request in the session.
	// The recovery session starts with the key recorded before CSI create.
	keyMu sync.Mutex
	key   string
}

func (v *vastBlockVMS) session(ctx context.Context, identity *v1alpha1.VASTBlockCreateIdentity, creds tenantCreds) (*vastVMSSession, error) {
	if v == nil {
		return nil, errVASTRecoveryRoute
	}
	if v.err != nil {
		return nil, v.err
	}
	if creds.vastEndpoint == "" || v.routes[identity.BackendID] != creds.vastEndpoint ||
		vastEndpointKey(creds.vastEndpoint) != identity.EndpointKey {
		return nil, errVASTRecoveryRoute
	}
	s := &vastVMSSession{origin: "https://" + creds.vastEndpoint, tenant: identity.Tenant, key: identity.TLSKey}
	transport := &http.Transport{
		DialContext: (&net.Dialer{Timeout: vastBlockLookupTimeout}).DialContext,
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
			RootCAs:    v.roots,
			VerifyConnection: func(state tls.ConnectionState) error {
				hash := sha256.Sum256(state.PeerCertificates[0].RawSubjectPublicKeyInfo)
				key := hex.EncodeToString(hash[:])
				s.keyMu.Lock()
				defer s.keyMu.Unlock()
				if s.key != "" && s.key != key {
					return errVASTRecoveryTLSKeyMismatch
				}
				s.key = key
				return nil
			},
		},
		TLSHandshakeTimeout:    vastBlockLookupTimeout,
		MaxResponseHeaderBytes: 32 * 1024,
	}
	s.client = &http.Client{
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	// CSI v2.6.8 uses the tenant's username/password to exchange for a
	// token. This authentication POST does not touch storage resources.
	payload, _ := json.Marshal(struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}{creds.username, creds.password})
	var result struct {
		Access string `json:"access"`
	}
	if err := s.request(ctx, http.MethodPost, "/api/v1/token/", payload, &result); err != nil {
		s.client.CloseIdleConnections()
		return nil, err
	}
	if result.Access == "" || strings.ContainsAny(result.Access, " \t\r\n") {
		s.client.CloseIdleConnections()
		return nil, errVASTRecoveryInvalid
	}
	s.token = result.Access
	return s, nil
}

func (s *vastVMSSession) request(ctx context.Context, method, path string, body []byte, result any) error {
	req, err := http.NewRequestWithContext(ctx, method, s.origin+path, bytes.NewReader(body))
	if err != nil {
		return errVASTRecoveryInvalid
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Tenant-Name", s.tenant)
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	if s.token != "" {
		req.Header.Set("Authorization", "Bearer "+s.token)
	}
	response, err := s.client.Do(req)
	if err != nil {
		// Do not propagate URLs, TLS peer details or remote error bodies.
		if errors.Is(err, errVASTRecoveryTLSKeyMismatch) {
			return errVASTRecoveryTLSKeyMismatch
		}
		return errors.New("VMS connection or TLS identity verification failed")
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("VMS request failed with HTTP %d", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, vastVMSResponseLimit+1))
	if err != nil || len(data) > vastVMSResponseLimit || json.Unmarshal(data, result) != nil {
		return errVASTRecoveryInvalid
	}
	return nil
}

// VMS v5 returns either a list or a results/count envelope (CSI v2.6.8
// ResourceIterator). Never follow returned links or infer uniqueness from a
// truncated page. Two records are enough to reject the lookup.
func vastVMSList[T any](ctx context.Context, s *vastVMSSession, resource string, query url.Values) ([]T, error) {
	query.Set("page_size", "2")
	var raw json.RawMessage
	if err := s.request(ctx, http.MethodGet, "/api/v5/"+resource+"/?"+query.Encode(), nil, &raw); err != nil {
		return nil, err
	}
	if len(raw) != 0 && raw[0] == '[' {
		var list []T
		if json.Unmarshal(raw, &list) != nil || list == nil {
			return nil, errVASTRecoveryInvalid
		}
		if len(list) > 1 {
			return nil, errVASTRecoveryMultiple
		}
		return list, nil
	}
	var page struct {
		Count    *int   `json:"count"`
		Results  []T    `json:"results"`
		Next     string `json:"next"`
		Previous string `json:"previous"`
	}
	if json.Unmarshal(raw, &page) != nil || page.Count == nil || page.Results == nil {
		return nil, errVASTRecoveryInvalid
	}
	if *page.Count > 1 || len(page.Results) > 1 {
		return nil, errVASTRecoveryMultiple
	}
	if *page.Count != len(page.Results) || page.Next != "" || page.Previous != "" {
		return nil, errVASTRecoveryInvalid
	}
	return page.Results, nil
}

type vastVMSBlockView struct {
	ID         int64    `json:"id"`
	Name       string   `json:"name"`
	TenantID   int64    `json:"tenant_id"`
	TenantName string   `json:"tenant_name"`
	NQN        string   `json:"nqn"`
	Protocols  []string `json:"protocols"`
}

func (s *vastVMSSession) view(ctx context.Context, identity *v1alpha1.VASTBlockCreateIdentity) (vastVMSBlockView, error) {
	views, err := vastVMSList[vastVMSBlockView](ctx, s, "views", url.Values{
		fieldName: {identity.Subsystem}, "tenant_name": {identity.Tenant},
	})
	if err != nil {
		return vastVMSBlockView{}, err
	}
	if len(views) != 1 {
		return vastVMSBlockView{}, errVASTRecoveryIdentity
	}
	view := views[0]
	if view.ID <= 0 || view.NQN == "" || view.Name != identity.Subsystem ||
		view.TenantID != identity.TenantID || view.TenantName != identity.Tenant ||
		!slices.Contains(view.Protocols, "BLOCK") ||
		(identity.ViewID != 0 && (view.ID != identity.ViewID || view.NQN != identity.ViewNQN)) {
		return vastVMSBlockView{}, errVASTRecoveryIdentity
	}
	return view, nil
}

func (v *vastBlockVMS) prepare(ctx context.Context, identity *v1alpha1.VASTBlockCreateIdentity, creds tenantCreds) error {
	if identity.TenantID <= 0 {
		return errVASTRecoveryUnbound
	}
	ctx, cancel := context.WithTimeout(ctx, vastBlockLookupTimeout)
	defer cancel()
	s, err := v.session(ctx, identity, creds)
	if err != nil {
		return err
	}
	defer s.client.CloseIdleConnections()
	view, err := s.view(ctx, identity)
	if err != nil {
		return err
	}
	s.keyMu.Lock()
	defer s.keyMu.Unlock()
	identity.ViewID, identity.ViewNQN, identity.TLSKey = view.ID, view.NQN, s.key
	return nil
}

func (v *vastBlockVMS) verifyTarget(ctx context.Context, identity *v1alpha1.VASTBlockCreateIdentity, creds tenantCreds) error {
	verified := *identity
	return v.prepare(ctx, &verified, creds)
}

func (p *VastVendorProvisioner) lookupVASTBlock(ctx context.Context, identity *v1alpha1.VASTBlockCreateIdentity) (bool, error) {
	if identity.TLSKey == "" || identity.ViewID <= 0 || identity.ViewNQN == "" ||
		identity.TenantID <= 0 || identity.Name == "" || identity.ProviderName == "" || identity.SizeBytes <= 0 {
		return false, errVASTRecoveryUnbound
	}
	ctx, cancel := context.WithTimeout(ctx, vastBlockLookupTimeout)
	defer cancel()
	creds, err := p.boundBlockCreds(ctx, identity.Tenant, identity)
	if err != nil {
		return false, err
	}
	s, err := p.blockRecovery.session(ctx, identity, creds)
	if err != nil {
		return false, err
	}
	defer s.client.CloseIdleConnections()
	if _, err := s.view(ctx, identity); err != nil {
		return false, err
	}
	// EmptyBlockVolumeBuilder sends the full provider name, view ID and
	// requested size. The checkpoint has the name before any group or tier
	// configuration can change.
	type volume struct {
		ID       int64  `json:"id"`
		Name     string `json:"name"`
		ViewID   int64  `json:"view_id"`
		TenantID *int64 `json:"tenant_id"`
		Size     int64  `json:"size"`
		NGUID    string `json:"nguid"`
	}
	volumes, err := vastVMSList[volume](ctx, s, "volumes", url.Values{fieldName: {identity.ProviderName}})
	if err != nil || len(volumes) == 0 {
		return false, err
	}
	match := volumes[0]
	if match.ID <= 0 || match.ViewID <= 0 || match.Size <= 0 || match.NGUID == "" {
		return false, errVASTRecoveryInvalid
	}
	if match.Name != identity.ProviderName || match.ViewID != identity.ViewID || match.Size != identity.SizeBytes ||
		(match.TenantID != nil && *match.TenantID != identity.TenantID) {
		return false, errVASTRecoveryIdentity
	}
	return true, nil
}
