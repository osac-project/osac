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
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

const (
	vmsFixtureView   = `[{"id":70,"name":"view-acme-abc123-gold","tenant_id":42,"tenant_name":"acme","nqn":"nqn.2026-01.test:array1.view70","protocols":["BLOCK"]}]`
	vmsFixtureVolume = `{"id":300,"name":"pvc-1","view_id":70,"tenant_id":42,"size":1073741824,"nguid":"e8238fa6bf3300002ba489310079f0ab"}`
)

func backendBlockSecret(backend, endpoint string) *corev1.Secret {
	s := fullSecret()
	s.Name = "vast-tenant-backend-config-acme-" + backend
	s.Labels = map[string]string{osacTenantKey: "acme", osacStorageProviderLabel: "vast", osacStorageBackendIDLabel: backend}
	s.UID = types.UID("fixture-" + backend)
	s.Data[secretKeyVastEndpoint] = []byte(endpoint)
	s.Data[secretKeyVASTTenantID] = []byte("42")
	return s
}

func TestReadVASTSecretTenantID(t *testing.T) {
	for _, tc := range []struct {
		name, raw  string
		absent     bool
		wantID     int64
		wantReject bool
	}{
		{name: "positive", raw: "42", wantID: 42},
		{name: "largest supported ID", raw: "9223372036854775807", wantID: 1<<63 - 1},
		{name: "absent legacy ID", absent: true},
		{name: "present empty", wantReject: true},
		{name: "malformed", raw: "invalid-fixture-value", wantReject: true},
		{name: "overflow", raw: "9223372036854775808", wantReject: true},
		{name: "zero", raw: "0", wantReject: true},
		{name: "negative", raw: "-1", wantReject: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			secret := backendBlockSecret("be-001", "vms.example.test")
			if tc.absent {
				delete(secret.Data, secretKeyVASTTenantID)
			} else {
				secret.Data[secretKeyVASTTenantID] = []byte(tc.raw)
			}
			creds, err := readVASTSecret(secret, v1alpha1.VolumeProtocolBlock)
			if tc.wantReject {
				if err == nil || err.Error() != "VAST block hub Secret key vast_tenant_id must be a positive 64-bit integer" {
					t.Fatal("expected a sanitized block tenant ID configuration error")
				}
			} else if err != nil || creds.tenantID != tc.wantID {
				t.Fatal("block tenant ID did not match the expected value")
			}
			if _, err := readVASTSecret(secret, v1alpha1.VolumeProtocolNFS); err != nil {
				t.Fatal("legacy NFS rejected a Secret based on its block tenant ID")
			}
		})
	}
}

func TestVASTBlockBackendSelection(t *testing.T) {
	for _, tc := range []struct {
		name, backend        string
		second, missingLabel bool
		wantError            string
	}{
		{name: "unique legacy prefix"},
		{name: "unique old labeled backend without ID", missingLabel: true},
		{name: "known amid two backends", backend: "be-001", second: true},
		{name: "unbound amid two backends", second: true, wantError: "multiple"},
		{name: "missing known backend", backend: "be-003", second: true, wantError: "no VAST block"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			primary := backendBlockSecret("be-001", "first.example.test")
			primary.Name = "vast-tenant-config-acme-be-001"
			if tc.missingLabel {
				delete(primary.Labels, osacStorageBackendIDLabel)
			}
			alias := primary.DeepCopy()
			alias.Name = "vast-tenant-config-acme"
			alias.Data[secretKeyVastEndpoint] = []byte("alias.example.test")
			marked := primary.DeepCopy()
			marked.Name = "migrating-alias"
			marked.Labels[osacPrefix+"/storage-config-alias"] = "true"
			otherTenant := primary.DeepCopy()
			otherTenant.Name = "other-tenant"
			otherTenant.Labels[osacTenantKey] = "different"
			otherProvider := primary.DeepCopy()
			otherProvider.Name = "other-provider"
			otherProvider.Labels[osacStorageProviderLabel] = "netapp"
			otherNamespace := primary.DeepCopy()
			otherNamespace.Namespace = "different"
			builder := fake.NewClientBuilder().WithObjects(primary, alias, marked, otherTenant, otherProvider, otherNamespace)
			if tc.second {
				builder.WithObjects(backendBlockSecret("be-002", "second.example.test"))
			}
			p := &VastVendorProvisioner{reader: builder.Build(), configNamespace: primary.Namespace}
			creds, err := p.readBlockCreds(t.Context(), "acme", tc.backend, "")
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("selection error = %v, want %q", err, tc.wantError)
				}
			} else if err != nil || creds.vastEndpoint != "first.example.test" {
				t.Fatalf("did not resolve expected block backend: %v", err)
			}
		})
	}
}

type fixtureTest interface {
	Helper()
	Cleanup(func())
	TempDir() string
	Fatalf(string, ...any)
	Errorf(string, ...any)
}

type vastBlockFixture struct {
	host, caFile          string
	view, volumes         atomic.Pointer[string]
	authStatus            atomic.Int32
	volumeStatus          atomic.Int32
	volumeGets, authCalls atomic.Int32
	redirect              atomic.Pointer[string]
	volumeName            atomic.Pointer[string]
}

func startVASTBlockFixture(t fixtureTest) *vastBlockFixture {
	t.Helper()
	f := &vastBlockFixture{}
	f.setView(vmsFixtureView)
	f.setVolumes("[" + vmsFixtureVolume + "]")
	name := "pvc-1"
	f.volumeName.Store(&name)
	f.authStatus.Store(http.StatusOK)
	f.volumeStatus.Store(http.StatusOK)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Tenant-Name") != "acme" {
			t.Errorf("VMS fixture received wrong tenant")
			http.Error(w, "tenant required", http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/api/v1/token/":
			f.authCalls.Add(1)
			if r.Method != http.MethodPost {
				t.Errorf("VMS authentication was not a POST")
			}
			var auth struct{ Username, Password string }
			credentialFixture := fullSecret().Data
			if json.NewDecoder(r.Body).Decode(&auth) != nil || auth.Username != string(credentialFixture[secretKeyManagerUsername]) ||
				auth.Password != string(credentialFixture[secretKeyManagerPassword]) {
				t.Errorf("VMS authentication did not use the original tenant credentials")
			}
			if redirect := f.redirect.Load(); redirect != nil {
				http.Redirect(w, r, *redirect, http.StatusTemporaryRedirect)
				return
			}
			w.WriteHeader(int(f.authStatus.Load()))
			_, _ = io.WriteString(w, `{"access":"fixture-bearer"}`)
		case "/api/v5/views/", "/api/v5/volumes/":
			if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer fixture-bearer" || r.URL.Query().Get("page_size") != "2" {
				t.Errorf("VMS resource lookup was not a bounded authenticated GET")
			}
			if r.URL.Path == "/api/v5/views/" {
				if r.URL.Query().Get("name") != "view-acme-abc123-gold" || r.URL.Query().Get("tenant_name") != "acme" {
					t.Errorf("VMS view query did not use the original request")
				}
				_, _ = io.WriteString(w, *f.view.Load())
			} else {
				f.volumeGets.Add(1)
				if r.URL.Query().Get("name") != *f.volumeName.Load() {
					t.Errorf("VMS volume query did not use the exact original name")
				}
				w.WriteHeader(int(f.volumeStatus.Load()))
				_, _ = io.WriteString(w, *f.volumes.Load())
			}
		default:
			t.Errorf("unexpected VMS fixture path %q", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	f.host = strings.TrimPrefix(server.URL, "https://")
	f.caFile = filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(f.caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
		t.Fatalf("write fixture CA: %v", err)
	}
	return f
}

func (f *vastBlockFixture) setVolumes(response string) { f.volumes.Store(&response) }
func (f *vastBlockFixture) setView(response string)    { f.view.Store(&response) }

func TestVASTBlockLookup(t *testing.T) {
	fixture := startVASTBlockFixture(t)
	secret := backendBlockSecret("be-001", "https://"+fixture.host)
	store := fake.NewClientBuilder().WithObjects(secret).Build()
	p, err := NewVastVendorProvisioner(store, secret.Namespace, perProtocolEndpoints())
	if err != nil {
		t.Fatal(err)
	}
	if err := p.ConfigureBlockRecovery("be-001="+fixture.host, fixture.caFile); err != nil {
		t.Fatal(err)
	}
	creds, err := p.readBlockCreds(t.Context(), "acme", "be-001", "")
	if err != nil {
		t.Fatal(err)
	}
	identity := v1alpha1.VASTBlockCreateIdentity{
		BackendID: "be-001", EndpointKey: vastEndpointKey(fixture.host), Tenant: "acme", TenantID: 42,
		Subsystem: "view-acme-abc123-gold", Name: "pvc-1", ProviderName: "pvc-1", SizeBytes: bytesPerGiB,
	}
	if err := p.blockRecovery.prepare(t.Context(), &identity, creds); err != nil {
		t.Fatal(err)
	}
	if identity.ViewID != 70 || identity.ViewNQN == "" || identity.TLSKey == "" {
		t.Fatal("original VMS target was not pinned")
	}

	for _, tc := range []struct {
		name, response string
		found          bool
		wantError      error
	}{
		{"exact array", "[" + vmsFixtureVolume + "]", true, nil},
		{"exact page", `{"count":1,"next":null,"results":[` + vmsFixtureVolume + `]}`, true, nil},
		{"empty", "[]", false, nil},
		{"ambiguous", "[" + vmsFixtureVolume + "," + vmsFixtureVolume + "]", false, errVASTRecoveryMultiple},
		{"incomplete page", `{"count":1,"next":"https://other.example.test/","results":[` + vmsFixtureVolume + `]}`, false, errVASTRecoveryInvalid},
		{"not first page", `{"count":1,"previous":"/api/v5/volumes/","results":[` + vmsFixtureVolume + `]}`, false, errVASTRecoveryInvalid},
		{"missing response identity", strings.Replace(vmsFixtureVolume, `"view_id":70,`, "", 1), false, errVASTRecoveryInvalid},
		{"missing view ID", "[" + strings.Replace(vmsFixtureVolume, `"view_id":70,`, "", 1) + "]", false, errVASTRecoveryInvalid},
		{"missing NGUID", "[" + strings.Replace(vmsFixtureVolume, `"e8238fa6bf3300002ba489310079f0ab"`, `""`, 1) + "]", false, errVASTRecoveryInvalid},
		{"wrong name suffix", "[" + strings.Replace(vmsFixtureVolume, "pvc-1", "else/pvc-1", 1) + "]", false, errVASTRecoveryIdentity},
		{"wrong tenant", "[" + strings.Replace(vmsFixtureVolume, `"tenant_id":42`, `"tenant_id":43`, 1) + "]", false, errVASTRecoveryIdentity},
		{"wrong view", "[" + strings.Replace(vmsFixtureVolume, `"view_id":70`, `"view_id":71`, 1) + "]", false, errVASTRecoveryIdentity},
		{"wrong size", "[" + strings.Replace(vmsFixtureVolume, "1073741824", "2147483648", 1) + "]", false, errVASTRecoveryIdentity},
		{"bounded response", "[" + strings.Repeat(" ", vastVMSResponseLimit) + "]", false, errVASTRecoveryInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture.setVolumes(tc.response)
			found, err := p.lookupVASTBlock(t.Context(), &identity)
			if !errors.Is(err, tc.wantError) || found != tc.found {
				t.Fatalf("lookup found=%v err=%v, want %v %v", found, err, tc.found, tc.wantError)
			}
		})
	}
	verifyVASTBlockLookupTransport(t, fixture, p, store, secret, &identity)
}

func TestVASTBlockLookupUsesFullProviderName(t *testing.T) {
	fixture := startVASTBlockFixture(t)
	providerName := "osac/volumes/pvc-1"
	fixture.volumeName.Store(&providerName)
	secret := backendBlockSecret("be-001", fixture.host)
	p, err := NewVastVendorProvisioner(fake.NewClientBuilder().WithObjects(secret).Build(), secret.Namespace, perProtocolEndpoints())
	if err != nil {
		t.Fatal(err)
	}
	if err := p.ConfigureBlockRecovery("be-001="+fixture.host, fixture.caFile); err != nil {
		t.Fatal(err)
	}
	identity := v1alpha1.VASTBlockCreateIdentity{
		BackendID: "be-001", EndpointKey: vastEndpointKey(fixture.host), Tenant: "acme", TenantID: 42,
		Subsystem: "view-acme-abc123-gold", Name: "pvc-1", ProviderName: providerName, SizeBytes: bytesPerGiB,
	}
	creds, err := p.boundBlockCreds(t.Context(), identity.Tenant, &identity)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.blockRecovery.prepare(t.Context(), &identity, creds); err != nil {
		t.Fatal(err)
	}
	if found, err := p.lookupVASTBlock(t.Context(), &identity); found || !errors.Is(err, errVASTRecoveryIdentity) {
		t.Fatalf("ungrouped volume accepted: found=%v err=%v", found, err)
	}
	fixture.setVolumes("[" + strings.Replace(vmsFixtureVolume, identity.Name, providerName, 1) + "]")
	if found, err := p.lookupVASTBlock(t.Context(), &identity); !found || err != nil {
		t.Fatalf("full provider name did not match: found=%v err=%v", found, err)
	}
}

func verifyVASTBlockLookupTransport(t *testing.T, fixture *vastBlockFixture, p *VastVendorProvisioner, store client.Client, secret *corev1.Secret, identity *v1alpha1.VASTBlockCreateIdentity) {
	t.Helper()
	fixture.setVolumes("[" + vmsFixtureVolume + "]")
	fixture.setView(strings.Replace(vmsFixtureView, "array1", "array2", 1))
	if found, err := p.lookupVASTBlock(t.Context(), identity); found || !errors.Is(err, errVASTRecoveryIdentity) {
		t.Fatalf("changed view identity accepted: found=%v err=%v", found, err)
	}
	fixture.setView(vmsFixtureView)
	fixture.authStatus.Store(http.StatusUnauthorized)
	if found, err := p.lookupVASTBlock(t.Context(), identity); found || err == nil || !strings.Contains(err.Error(), "HTTP 401") {
		t.Fatalf("wrong authentication handling: found=%v err=%v", found, err)
	}
	fixture.authStatus.Store(http.StatusOK)
	fixture.volumeStatus.Store(http.StatusServiceUnavailable)
	if found, err := p.lookupVASTBlock(t.Context(), identity); found || err == nil || !strings.Contains(err.Error(), "HTTP 503") {
		t.Fatalf("wrong provider error handling: found=%v err=%v", found, err)
	}
	fixture.volumeStatus.Store(http.StatusOK)
	var redirected atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirected.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(receiver.Close)
	fixture.redirect.Store(&receiver.URL)
	if found, err := p.lookupVASTBlock(t.Context(), identity); found || err == nil || redirected.Load() != 0 {
		t.Fatalf("redirect not blocked: found=%v err=%v received=%d", found, err, redirected.Load())
	}
	fixture.redirect.Store(nil)
	calls := fixture.authCalls.Load()
	p.blockRecovery.roots = x509.NewCertPool()
	if found, err := p.lookupVASTBlock(t.Context(), identity); found || err == nil || fixture.authCalls.Load() != calls {
		t.Fatalf("untrusted TLS endpoint received an authentication request")
	}
	if err := p.ConfigureBlockRecovery("be-001="+fixture.host, fixture.caFile); err != nil {
		t.Fatal(err)
	}
	changedKey := *identity
	changedKey.TLSKey = strings.Repeat("0", 64)
	if found, err := p.lookupVASTBlock(t.Context(), &changedKey); found || err == nil || fixture.authCalls.Load() != calls {
		t.Fatalf("unexpected TLS key received an authentication request")
	}
	key := client.ObjectKeyFromObject(secret)
	current := &corev1.Secret{}
	if err := store.Get(t.Context(), key, current); err != nil {
		t.Fatal(err)
	}
	current.Data[secretKeyVastEndpoint] = []byte("different.example.test")
	if err := store.Update(t.Context(), current); err != nil {
		t.Fatal(err)
	}
	if found, err := p.lookupVASTBlock(t.Context(), identity); found || err == nil || fixture.authCalls.Load() != calls {
		t.Fatalf("changed endpoint was contacted or accepted")
	}
	p.dial = func(context.Context, string) (vendorCSIClient, func() error, error) {
		t.Error("delete dialed CSI after the management endpoint changed")
		return nil, nil, errors.New("unexpected CSI dial")
	}
	if err := p.DeleteVolume(t.Context(), VendorDeleteVolumeRequest{
		Provider: "vast", Protocol: v1alpha1.VolumeProtocolBlock, Tenant: "acme",
		VendorVolumeID: "pvc-1", VASTBlockCreate: identity,
	}); err == nil || fixture.authCalls.Load() != calls {
		t.Fatal("delete accepted a changed endpoint")
	}
}

func TestVASTBlockRejectsLegacyDeleteWithoutBinding(t *testing.T) {
	csi := &fakeCSIClient{}
	p, _ := newProvisioner(t, csi, fullSecret())
	err := p.DeleteVolume(context.Background(), VendorDeleteVolumeRequest{
		VendorVolumeID: "pvc-legacy", Provider: "vast", Tenant: "acme",
	})
	if err == nil || csi.dials != 0 {
		t.Fatalf("legacy volume reached CSI without an original backend binding")
	}
}

func TestVASTBlockCredentialReplacement(t *testing.T) {
	for _, tc := range []struct {
		name, tenant, backend, tenantID string
		checkpointTenantID              int64
		allowed                         bool
	}{
		{"rotated credentials on original scope", "acme", "be-001", "42", 42, true},
		{"other tenant's Secret", "other", "be-001", "42", 42, false},
		{"other backend on original endpoint", "acme", "be-002", "42", 42, false},
		{"replacement VMS tenant with same name", "acme", "be-001", "43", 42, false},
		{"malformed replacement for unknown tenant ID", "acme", "be-001", "invalid-fixture-value", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			secret := backendBlockSecret(tc.backend, "vms.example.test")
			secret.UID = "replacement-fixture"
			secret.Labels[osacTenantKey] = tc.tenant
			secret.Data[secretKeyVASTTenantID] = []byte(tc.tenantID)
			secret.Data[secretKeyManagerPassword] = []byte("rotated-fixture-value")
			p := &VastVendorProvisioner{
				reader: fake.NewClientBuilder().WithObjects(secret).Build(), configNamespace: secret.Namespace,
			}
			identity := &v1alpha1.VASTBlockCreateIdentity{
				Tenant: "acme", TenantID: tc.checkpointTenantID, BackendID: "be-001", SecretUID: "original-fixture",
				EndpointKey: vastEndpointKey("vms.example.test"),
			}
			creds, err := p.boundBlockCreds(t.Context(), identity.Tenant, identity)
			if !tc.allowed {
				if err == nil {
					t.Fatal("replacement Secret changed the bound target")
				}
				return
			}
			if err != nil || creds.password != string(secret.Data[secretKeyManagerPassword]) {
				t.Fatal("recovery did not accept rotated credentials for the original target")
			}
		})
	}
}
