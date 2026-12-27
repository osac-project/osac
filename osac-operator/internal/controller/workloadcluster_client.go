/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package controller

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

func workloadClusterClient(
	ctx context.Context, secrets privatev1.SecretsClient, secretID string,
) (int32, [sha256.Size]byte, *rest.Config, dynamic.Interface, error) {
	if secretID == "" {
		return 0, [sha256.Size]byte{}, nil, nil, errors.New("WorkloadCluster has no kubeconfig Secret reference")
	}
	response, err := secrets.Get(ctx, privatev1.SecretsGetRequest_builder{Id: secretID}.Build())
	if err != nil {
		return 0, [sha256.Size]byte{}, nil, nil, fmt.Errorf("read WorkloadCluster kubeconfig Secret: %w", err)
	}
	secret := response.GetObject()
	if secret == nil || len(secret.GetData()["kubeconfig"]) == 0 {
		return 0, [sha256.Size]byte{}, nil, nil, errors.New("WorkloadCluster kubeconfig Secret has no kubeconfig data")
	}
	kubeconfig := secret.GetData()["kubeconfig"]
	decoded, err := clientcmd.Load(kubeconfig)
	if err != nil {
		return 0, [sha256.Size]byte{}, nil, nil, fmt.Errorf("decode WorkloadCluster kubeconfig: %w", err)
	}
	if err := rejectWorkloadClusterKubeconfigFileReferences(decoded); err != nil {
		return 0, [sha256.Size]byte{}, nil, nil, err
	}
	config, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
	if err != nil {
		return 0, [sha256.Size]byte{}, nil, nil, fmt.Errorf("parse WorkloadCluster kubeconfig: %w", err)
	}
	if err := validateWorkloadClusterKubeconfigCredentials(config); err != nil {
		return 0, [sha256.Size]byte{}, nil, nil, err
	}
	remote, err := dynamic.NewForConfig(config)
	if err != nil {
		return 0, [sha256.Size]byte{}, nil, nil, fmt.Errorf("create WorkloadCluster client: %w", err)
	}
	return secret.GetMetadata().GetVersion(), sha256.Sum256(kubeconfig), rest.CopyConfig(config), remote, nil
}

func rejectWorkloadClusterKubeconfigFileReferences(config *clientcmdapi.Config) error {
	for _, cluster := range config.Clusters {
		if cluster.CertificateAuthority != "" {
			return errors.New("WorkloadCluster kubeconfig cannot reference a CA file")
		}
	}
	for _, authInfo := range config.AuthInfos {
		switch {
		case authInfo.ClientCertificate != "":
			return errors.New("WorkloadCluster kubeconfig cannot reference a client certificate file")
		case authInfo.ClientKey != "":
			return errors.New("WorkloadCluster kubeconfig cannot reference a client key file")
		case authInfo.TokenFile != "":
			return errors.New("WorkloadCluster kubeconfig cannot reference a bearer token file")
		}
	}
	return nil
}

func validateWorkloadClusterKubeconfigCredentials(config *rest.Config) error {
	switch {
	case config.ExecProvider != nil:
		return errors.New("WorkloadCluster kubeconfig cannot use an exec credential plugin")
	case config.AuthProvider != nil:
		return errors.New("WorkloadCluster kubeconfig cannot use an auth provider")
	case config.BearerTokenFile != "":
		return errors.New("WorkloadCluster kubeconfig cannot reference a bearer token file")
	case config.TLSClientConfig.CertFile != "":
		return errors.New("WorkloadCluster kubeconfig cannot reference a client certificate file")
	case config.TLSClientConfig.KeyFile != "":
		return errors.New("WorkloadCluster kubeconfig cannot reference a client key file")
	case config.TLSClientConfig.CAFile != "":
		return errors.New("WorkloadCluster kubeconfig cannot reference a CA file")
	default:
		return nil
	}
}
