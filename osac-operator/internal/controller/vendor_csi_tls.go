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
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"

	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

// ErrVendorCSITrustUnavailable reports a missing or invalid local vendor CSI CA bundle.
var ErrVendorCSITrustUnavailable = errors.New("VAST NFS CSI CA bundle is unavailable")

func (p *VastVendorProvisioner) transportCredentials(endpoint string, protocol v1alpha1.VolumeProtocol) (credentials.TransportCredentials, error) {
	switch protocol {
	case v1alpha1.VolumeProtocolBlock:
		return insecure.NewCredentials(), nil
	case v1alpha1.VolumeProtocolNFS:
	default:
		return nil, fmt.Errorf("unsupported vendor CSI protocol %q", protocol)
	}

	host, port, err := net.SplitHostPort(endpoint)
	portNumber, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || portErr != nil || portNumber == 0 ||
		(net.ParseIP(host) == nil && len(validation.IsDNS1123Subdomain(strings.ToLower(host))) != 0) {
		return nil, fmt.Errorf("%w: VAST NFS requires a host and numeric port", ErrVendorControllerEndpointNotConfigured)
	}
	roots, err := loadVendorCSICAPool(p.nfsCAFile)
	if err != nil {
		return nil, err
	}
	return credentials.NewTLS(&tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    roots,
		ServerName: host,
	}), nil
}

func loadVendorCSICAPool(path string) (*x509.CertPool, error) {
	bundle, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%w: read CA file: %w", ErrVendorCSITrustUnavailable, err)
	}
	rest := bytes.TrimSpace(bundle)
	if len(rest) == 0 {
		return nil, fmt.Errorf("%w: empty CA file", ErrVendorCSITrustUnavailable)
	}
	roots := x509.NewCertPool()
	for len(rest) > 0 {
		block, next := pem.Decode(rest)
		if block == nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 {
			return nil, fmt.Errorf("%w: invalid PEM", ErrVendorCSITrustUnavailable)
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil || !cert.IsCA || (cert.KeyUsage != 0 && cert.KeyUsage&x509.KeyUsageCertSign == 0) {
			return nil, fmt.Errorf("%w: invalid CA certificate", ErrVendorCSITrustUnavailable)
		}
		roots.AddCert(cert)
		rest = bytes.TrimSpace(next)
	}
	return roots, nil
}
