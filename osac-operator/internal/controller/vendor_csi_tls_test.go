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

package controller

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	csi "github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

func TestVASTNFSRequiresVerifiedTLS(t *testing.T) {
	serverCert, ca := vendorCSITestCertificate(t, "localhost", time.Now().Add(time.Hour))
	wrongHostCert, wrongHostCA := vendorCSITestCertificate(t, "other.example.test", time.Now().Add(time.Hour))
	expiredCert, expiredCA := vendorCSITestCertificate(t, "localhost", time.Now().Add(-time.Minute))
	_, otherCA := vendorCSITestCertificate(t, "localhost", time.Now().Add(time.Hour))

	for _, tc := range []struct {
		name       string
		cert       *tls.Certificate
		ca         []byte
		maxVersion uint16
		wantRPC    bool
		rotate     bool
	}{
		{name: "trusted", cert: &serverCert, ca: ca, wantRPC: true},
		{name: "TLS 1.2 only", cert: &serverCert, ca: ca, maxVersion: tls.VersionTLS12},
		{name: "untrusted CA", cert: &serverCert, ca: otherCA},
		{name: "wrong name", cert: &wrongHostCert, ca: wrongHostCA},
		{name: "expired", cert: &expiredCert, ca: expiredCA},
		{name: "missing CA file", cert: &serverCert},
		{name: "empty CA bundle", cert: &serverCert, ca: []byte{}},
		{name: "invalid CA bundle", cert: &serverCert, ca: []byte("not a CA certificate")},
		{name: "missing server certificate", cert: &tls.Certificate{}, ca: ca},
		{name: "plaintext listener", ca: ca},
		{name: "trust rotation", cert: &serverCert, ca: otherCA, rotate: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			endpoint, receiver := startVendorCSITestServer(t, tc.cert, tc.maxVersion)
			caFile := filepath.Join(t.TempDir(), "ca.crt")
			if tc.ca != nil {
				if err := os.WriteFile(caFile, tc.ca, 0600); err != nil {
					t.Fatal(err)
				}
			}
			p, err := NewVastVendorProvisioner(fake.NewClientBuilder().Build(), "osac-system",
				map[string]string{"vast/nfs": endpoint}, caFile)
			if err != nil {
				t.Fatal(err)
			}

			run := func(wantRPC bool) {
				t.Helper()
				cfg := &VASTNFSConfig{
					ManagementEndpoint: "vms.example.test",
					StorageTenant:      "acme",
					Username:           "fixture-user",
					Password:           fixtureVendorPreparedPassword,
					RootExport:         "/acme",
					ViewPolicy:         "acme-policy",
					NFSAddress:         "nfs.example.test",
				}
				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
				defer cancel()
				_, createErr := p.CreateVolume(ctx, VendorCreateVolumeRequest{
					Name: "fixture-volume", Provider: "vast", Protocol: v1alpha1.VolumeProtocolNFS,
					SizeGiB: 1, AccessMode: v1alpha1.VolumeAccessModeReadWriteMany, VASTNFSConfig: cfg,
				})
				deleteErr := p.DeleteVolume(ctx, VendorDeleteVolumeRequest{
					VendorVolumeID: "fixture-volume", Provider: "vast",
					Protocol: v1alpha1.VolumeProtocolNFS, VASTNFSConfig: cfg,
				})
				if (createErr == nil) != wantRPC || (deleteErr == nil) != wantRPC {
					t.Errorf("create err = %v, delete err = %v, want success = %t", createErr, deleteErr, wantRPC)
				}
				var wantCalls int32
				if wantRPC {
					wantCalls = 2
				}
				if calls := receiver.calls.Load(); calls != wantCalls {
					t.Errorf("CSI receiver saw %d requests, want %d", calls, wantCalls)
				}
				if receiver.invalid.Load() {
					t.Error("CSI receiver saw a request without TLS 1.3 or the expected fixture credentials")
				}
			}
			run(tc.wantRPC)
			if tc.rotate {
				if err := os.WriteFile(caFile, ca, 0600); err != nil {
					t.Fatal(err)
				}
				run(true)
			}
		})
	}
}

type vendorCSITestReceiver struct {
	csi.UnimplementedControllerServer
	calls   atomic.Int32
	invalid atomic.Bool
}

func (r *vendorCSITestReceiver) record(ctx context.Context, requestSecrets map[string]string) {
	r.calls.Add(1)
	p, ok := peer.FromContext(ctx)
	if !ok {
		r.invalid.Store(true)
		return
	}
	tlsInfo, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || tlsInfo.State.Version != tls.VersionTLS13 || tlsInfo.State.NegotiatedProtocol != "h2" ||
		requestSecrets["username"] != "fixture-user" || requestSecrets["password"] != fixtureVendorPreparedPassword {
		r.invalid.Store(true)
	}
}

func (r *vendorCSITestReceiver) CreateVolume(ctx context.Context, req *csi.CreateVolumeRequest) (*csi.CreateVolumeResponse, error) {
	r.record(ctx, req.GetSecrets())
	return &csi.CreateVolumeResponse{Volume: &csi.Volume{VolumeId: req.GetName()}}, nil
}

func (r *vendorCSITestReceiver) DeleteVolume(ctx context.Context, req *csi.DeleteVolumeRequest) (*csi.DeleteVolumeResponse, error) {
	r.record(ctx, req.GetSecrets())
	return &csi.DeleteVolumeResponse{}, nil
}

func startVendorCSITestServer(t *testing.T, cert *tls.Certificate, maxVersion uint16) (string, *vendorCSITestReceiver) {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var options []grpc.ServerOption
	if cert != nil {
		config := &tls.Config{MinVersion: tls.VersionTLS12, MaxVersion: maxVersion}
		if len(cert.Certificate) != 0 {
			config.Certificates = []tls.Certificate{*cert}
		}
		options = append(options, grpc.Creds(credentials.NewTLS(config)))
	}
	server := grpc.NewServer(options...)
	receiver := &vendorCSITestReceiver{}
	csi.RegisterControllerServer(server, receiver)
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(listener) }()
	t.Cleanup(func() {
		server.Stop()
		if err := <-serveErr; err != nil && err != grpc.ErrServerStopped {
			t.Errorf("serve vendor CSI test: %v", err)
		}
	})
	return net.JoinHostPort("localhost", strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)), receiver
}

type vendorCSITestHelper interface {
	Helper()
	Fatal(args ...any)
}

func vendorCSITestCertificate(t vendorCSITestHelper, dnsName string, expires time.Time) (tls.Certificate, []byte) {
	t.Helper()
	now := time.Now()
	caPublic, caKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Hour), NotAfter: now.Add(2 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, caPublic, caKey)
	if err != nil {
		t.Fatal(err)
	}
	leafPublic, leafKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2), NotBefore: now.Add(-time.Hour), NotAfter: expires,
		DNSNames: []string{dnsName}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, ca, leafPublic, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{leafDER}, PrivateKey: leafKey},
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
}
