/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package it

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"sync"
	"time"

	vaultapi "github.com/hashicorp/vault/api"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/oauth"
	"github.com/osac-project/osac/fulfillment-service/internal/trust"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	"github.com/osac-project/osac/fulfillment-service/internal/vault"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/transport/spdy"
)

const (
	openBaoNamespace = "osac-infra"
	openBaoTLSName   = "openbao.osac-infra.svc.cluster.local"
	vaultNamespace   = "osac"
)

var _ = Describe("platform-only tenant Vault access", Label("area:core"), func() {
	It("isolates system secrets by tenant and denies tenant access", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()

		address, stopPortForward, err := startOpenBaoPortForward(ctx)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(stopPortForward)

		vaultClient, err := newOpenBaoClient(address, openBaoTLSName, tool.CaPool())
		Expect(err).ToNot(HaveOccurred())
		controllerTokenSource, err := newVaultControllerTokenSource()
		Expect(err).ToNot(HaveOccurred())
		serviceTokenSource := &testTenantVaultTokenSource{
			client: vaultClient, controllerTokenSource: controllerTokenSource,
		}
		secretStore, err := vault.NewVaultSecretStore().
			SetLogger(logger).
			SetAddress(address).
			SetTokenSource(serviceTokenSource).
			SetParentNamespace(vaultNamespace).
			SetCaPool(tool.CaPool()).
			SetTLSServerName(openBaoTLSName).
			Build()
		Expect(err).ToNot(HaveOccurred())

		secretName := "osac-8412-" + uuid.New()
		tenants := []struct {
			name  string
			value string
		}{
			{name: "engineering", value: "engineering-secret"},
			{name: "development", value: "development-secret"},
		}
		DeferCleanup(func() {
			cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cleanupCancel()
			for _, tenant := range tenants {
				err := secretStore.Delete(cleanupCtx, tenant.name, "system", secretName)
				if err == nil {
					continue
				}
				var responseErr *vaultapi.ResponseError
				if errors.As(err, &responseErr) && responseErr.StatusCode == http.StatusNotFound {
					continue
				}
				Expect(err).ToNot(HaveOccurred())
			}
		})

		for _, tenant := range tenants {
			Expect(secretStore.Store(ctx, tenant.name, "system", secretName, map[string][]byte{
				"value": []byte(tenant.value),
			})).To(Succeed())
		}

		for _, tenant := range tenants {
			data, err := secretStore.Fetch(ctx, tenant.name, "system", secretName)
			Expect(err).ToNot(HaveOccurred())
			Expect(data["value"]).To(Equal([]byte(tenant.value)))

			client, err := tenantVaultClient(ctx, vaultClient, serviceTokenSource, tenant.name)
			Expect(err).ToNot(HaveOccurred())
			listed, err := client.Logical().ListWithContext(ctx, "secret/metadata/system")
			Expect(err).ToNot(HaveOccurred())
			Expect(listed).ToNot(BeNil())
			Expect(listed.Data["keys"]).To(ContainElement(secretName))
		}

		tenantTokenSource, err := tool.makeKeycloakTokenSource(ctx, "adam", usersPassword)
		Expect(err).ToNot(HaveOccurred())
		tenantToken, err := tenantTokenSource.Token(ctx)
		Expect(err).ToNot(HaveOccurred())
		claims, err := parseJWTClaims(tenantToken.Access)
		Expect(err).ToNot(HaveOccurred())
		Expect(claims["iss"]).To(Equal(fmt.Sprintf("https://%s/realms/osac", keycloakAddr)))
		Expect(claims["azp"]).To(Equal("osac-cli"))
		Expect(jwtAudiences(claims)).To(ContainElement("osac-api"))
		for _, tenant := range tenants {
			unauthorizedClient, err := vaultClient.Clone()
			Expect(err).ToNot(HaveOccurred())
			unauthorizedClient.SetNamespace(path.Join(vaultNamespace, tenant.name))
			_, err = unauthorizedClient.Logical().WriteWithContext(ctx, "auth/jwt/login", map[string]any{
				"role": vault.ServiceAuthRole,
				"jwt":  tenantToken.Access,
			})
			Expect(err).To(HaveOccurred(), "tenant identity must not obtain the platform Vault role")

			unauthorizedClient.SetToken(tenantToken.Access)
			listed, err := unauthorizedClient.Logical().ListWithContext(ctx, "secret/metadata/system")
			expectVaultAccessDenied(err)
			Expect(listed).To(BeNil())
			secret, err := unauthorizedClient.KVv2("secret").Get(ctx, "system/"+secretName)
			expectVaultAccessDenied(err)
			Expect(secret).To(BeNil())
		}
	})
})

type testTenantVaultTokenSource struct {
	client                *vaultapi.Client
	controllerTokenSource auth.TokenSource
}

func (s *testTenantVaultTokenSource) VaultToken(ctx context.Context, tenant string) (string, error) {
	keycloakToken, err := s.controllerTokenSource.Token(ctx)
	if err != nil {
		return "", fmt.Errorf("failed to obtain controller Keycloak token: %w", err)
	}

	client, err := s.client.Clone()
	if err != nil {
		return "", fmt.Errorf("failed to clone OpenBao client: %w", err)
	}
	client.SetNamespace(path.Join(vaultNamespace, tenant))
	secret, err := client.Logical().WriteWithContext(ctx, "auth/jwt/login", map[string]any{
		"role": vault.ServiceAuthRole,
		"jwt":  keycloakToken.Access,
	})
	if err != nil {
		return "", fmt.Errorf("failed to login to OpenBao for tenant %q: %w", tenant, err)
	}
	if secret == nil || secret.Auth == nil || secret.Auth.ClientToken == "" {
		return "", fmt.Errorf("OpenBao returned no service token for tenant %q", tenant)
	}
	return secret.Auth.ClientToken, nil
}

func (s *testTenantVaultTokenSource) InvalidateTenantToken(string) {}

func newVaultControllerTokenSource() (auth.TokenSource, error) {
	store, err := auth.NewMemoryTokenStore().SetLogger(logger).Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create Vault test token store: %w", err)
	}

	builder := oauth.NewTokenSource().
		SetLogger(logger).
		SetStore(store).
		SetCaPool(tool.CaPool()).
		SetIssuer(fmt.Sprintf("https://%s/realms/osac", keycloakAddr)).
		SetFlow(oauth.CredentialsFlow).
		SetAudience("osac-api").
		SetScopes("openid", "organization").
		SetClientId(controllerClientId).
		SetClientSecret(tool.Secret())
	tokenSource, err := builder.Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create Vault test Keycloak token source: %w", err)
	}
	return tokenSource, nil
}

func newOpenBaoClient(address, serverName string, caPool *trust.CertPool) (*vaultapi.Client, error) {
	config := vaultapi.DefaultConfig()
	config.Address = address
	transport, ok := config.HttpClient.Transport.(*http.Transport)
	if !ok || transport == nil {
		return nil, errors.New("unexpected HTTP transport in OpenBao client config")
	}
	cloned := transport.Clone()
	tlsConfig := cloned.TLSClientConfig
	if tlsConfig == nil {
		tlsConfig = &tls.Config{}
	} else {
		tlsConfig = tlsConfig.Clone()
	}
	tlsConfig.RootCAs = caPool.Pool()
	tlsConfig.ServerName = serverName
	cloned.TLSClientConfig = tlsConfig
	config.HttpClient.Transport = cloned
	return vaultapi.NewClient(config)
}

func tenantVaultClient(ctx context.Context, baseClient *vaultapi.Client,
	tokenSource vault.TenantTokenSource, tenant string) (*vaultapi.Client, error) {
	token, err := tokenSource.VaultToken(ctx, tenant)
	if err != nil {
		return nil, err
	}
	client, err := baseClient.Clone()
	if err != nil {
		return nil, err
	}
	client.SetToken(token)
	client.SetNamespace(path.Join(vaultNamespace, tenant))
	return client, nil
}

func expectVaultAccessDenied(err error) {
	Expect(err).To(HaveOccurred())
	var responseErr *vaultapi.ResponseError
	Expect(errors.As(err, &responseErr)).To(BeTrue(), "expected an OpenBao permission error, got %v", err)
	Expect(responseErr.StatusCode).To(Equal(http.StatusForbidden))
}

func startOpenBaoPortForward(ctx context.Context) (string, func(), error) {
	var podName string
	err := wait.PollUntilContextTimeout(ctx, 2*time.Second, time.Minute, true, func(ctx context.Context) (bool, error) {
		pods, err := tool.KubeClientSet().CoreV1().Pods(openBaoNamespace).List(ctx, metav1.ListOptions{
			LabelSelector: "app=openbao",
		})
		if err != nil {
			return false, nil
		}
		for _, pod := range pods.Items {
			if pod.Status.Phase != corev1.PodRunning {
				continue
			}
			for _, condition := range pod.Status.Conditions {
				if condition.Type == corev1.PodReady && condition.Status == corev1.ConditionTrue {
					podName = pod.Name
					return true, nil
				}
			}
		}
		return false, nil
	})
	if err != nil {
		return "", nil, fmt.Errorf("waiting for a ready OpenBao pod: %w", err)
	}

	restConfig, err := tool.kubeConfig.ClientConfig()
	if err != nil {
		return "", nil, fmt.Errorf("failed to load Kubernetes client config: %w", err)
	}
	transport, upgrader, err := spdy.RoundTripperFor(restConfig)
	if err != nil {
		return "", nil, fmt.Errorf("failed to create OpenBao port-forward transport: %w", err)
	}
	serverURL, err := url.Parse(restConfig.Host)
	if err != nil {
		return "", nil, fmt.Errorf("invalid Kubernetes API URL: %w", err)
	}
	forwardURL := &url.URL{
		Scheme: serverURL.Scheme,
		Host:   serverURL.Host,
		Path:   fmt.Sprintf("/api/v1/namespaces/%s/pods/%s/portforward", openBaoNamespace, podName),
	}
	dialer := spdy.NewDialer(upgrader, &http.Client{Transport: transport}, http.MethodPost, forwardURL)
	stopChan := make(chan struct{})
	readyChan := make(chan struct{})
	forwarder, err := portforward.New(dialer, []string{"0:8200"}, stopChan, readyChan, io.Discard, io.Discard)
	if err != nil {
		return "", nil, fmt.Errorf("failed to create OpenBao port-forward: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- forwarder.ForwardPorts() }()

	select {
	case <-readyChan:
	case forwardErr := <-done:
		if forwardErr != nil {
			return "", nil, fmt.Errorf("OpenBao port-forward stopped before readiness: %w", forwardErr)
		}
		return "", nil, errors.New("OpenBao port-forward stopped before readiness")
	case <-ctx.Done():
		close(stopChan)
		<-done
		return "", nil, ctx.Err()
	}
	ports, err := forwarder.GetPorts()
	if err != nil {
		close(stopChan)
		<-done
		return "", nil, fmt.Errorf("failed to get OpenBao port-forward port: %w", err)
	}
	if len(ports) != 1 {
		close(stopChan)
		<-done
		return "", nil, fmt.Errorf("expected one forwarded OpenBao port, got %d", len(ports))
	}

	var once sync.Once
	stop := func() {
		once.Do(func() {
			close(stopChan)
			select {
			case <-done:
			case <-time.After(5 * time.Second):
			}
		})
	}
	return fmt.Sprintf("https://127.0.0.1:%d", ports[0].Local), stop, nil
}
