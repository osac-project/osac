/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package vault

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/osac-project/osac/fulfillment-service/internal/trust"
)

// NewLifecycleClientFromConfig creates a fully wired LifecycleClient from the
// base and lifecycle configuration. The caller provides the CA pool for Vault
// connections. Workload issuer trust is configured separately for tenant mounts.
func NewLifecycleClientFromConfig(
	logger *slog.Logger,
	base BaseConfig,
	lifecycle LifecycleConfig,
	caPool *trust.CertPool,
) (LifecycleClient, error) {
	if err := ValidateBaseConfig(base); err != nil {
		return nil, err
	}
	if err := ValidateLifecycleConfig(lifecycle); err != nil {
		return nil, err
	}

	if base.AuthMode == workloadMode || base.AuthMode == prepareMode {
		if err := lifecycle.Workload.validate(); err != nil {
			return nil, err
		}
		if base.AuthMode == workloadMode && (lifecycle.MountPath != workloadMount || lifecycle.Role != "lifecycle") {
			return nil, fmt.Errorf("workload lifecycle login requires mount osac-workload and role lifecycle")
		}
		if base.AuthMode == prepareMode && lifecycle.MountPath == workloadMount {
			return nil, fmt.Errorf("prepare mode needs a separate legacy mount")
		}
	} else if lifecycle.Workload != (WorkloadTrust{}) {
		return nil, fmt.Errorf("workload trust settings require prepare or workload mode")
	}

	logger.Info("Creating vault authenticator",
		slog.String("endpoint", base.Endpoint),
		slog.String("namespace", base.Namespace),
		slog.String("role", lifecycle.Role),
		slog.String("mount_path", lifecycle.MountPath),
	)

	authBuilder := NewAuthenticator().
		SetLogger(logger).
		SetVaultAddress(base.Endpoint).
		SetVaultNamespace(base.Namespace).
		SetVaultAuthMountPath(lifecycle.MountPath).
		SetVaultRole(lifecycle.Role).
		SetKeycloakIssuerURL(base.KeycloakIssuerURL).
		SetKeycloakClientID(base.KeycloakClientID).
		SetKeycloakClientIDFile(base.KeycloakClientIDFile).
		SetKeycloakClientSecretFile(base.KeycloakClientSecretFile).
		SetKeycloakAudience(base.KeycloakAudience).
		SetCaPool(caPool)
	authBuilder.workloadTokenFile = base.WorkloadTokenFile
	authenticator, err := authBuilder.Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create vault authenticator: %w", err)
	}

	logger.Info("Creating vault lifecycle client",
		slog.String("endpoint", base.Endpoint),
		slog.String("namespace", base.Namespace),
	)

	builder := NewVaultLifecycleClient().
		SetLogger(logger).
		SetAddress(base.Endpoint).
		SetTokenSource(authenticator).
		SetParentNamespace(base.Namespace).
		SetKVMountPath(base.KVMountPath).
		SetTransitMountPath(lifecycle.TransitMountPath).
		SetKeycloakIssuerURL(base.KeycloakIssuerURL).
		SetKeycloakAudience(base.KeycloakAudience).
		SetServiceClientID(base.KeycloakClientID).
		SetServiceClientIDFile(base.KeycloakClientIDFile).
		SetCaPool(caPool)
	builder.mode = base.AuthMode
	builder.workload = lifecycle.Workload
	if lifecycle.Workload.CAFile != "" {
		pem, err := readTrimmedFile(lifecycle.Workload.CAFile)
		if err != nil || pem == "" {
			return nil, fmt.Errorf("cannot load workload issuer CA")
		}
		builder.workloadCA = pem
	}

	if base.CaCertFile != "" {
		caPEM, readErr := readTrimmedFile(base.CaCertFile)
		if readErr != nil {
			return nil, fmt.Errorf(
				"failed to read vault CA cert from file '%s': %w",
				base.CaCertFile, readErr,
			)
		}
		builder.SetCaPEM(caPEM)
	}
	client, err := builder.Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create vault lifecycle client: %w", err)
	}

	return client, nil
}

func readTrimmedFile(file string) (string, error) {
	data, err := os.ReadFile(filepath.Clean(file))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}
