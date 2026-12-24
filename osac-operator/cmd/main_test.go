/*
Copyright 2025.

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

package main

import (
	"context"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2" //nolint:revive,staticcheck
	. "github.com/onsi/gomega"    //nolint:revive,staticcheck

	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	bmfov1alpha1 "github.com/osac-project/osac/bare-metal-fulfillment-operator/api/v1alpha1"
	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/internal/controller"
	"github.com/osac-project/osac/osac-operator/internal/controller/baremetalworker"
	"github.com/osac-project/osac/osac-operator/pkg/provisioning"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
)

func TestMain(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Main Suite")
}

// mockCluster implements cluster.Cluster.Start for testing.
type mockCluster struct {
	cluster.Cluster
	startFunc func(ctx context.Context) error
}

func (m *mockCluster) Start(ctx context.Context) error {
	return m.startFunc(ctx)
}

// mockProvider implements both multicluster.Provider and multicluster.ProviderRunnable.
type mockProvider struct {
	multicluster.Provider
	startFunc func(ctx context.Context, mgr multicluster.Aware) error
}

func (m *mockProvider) Start(ctx context.Context, mgr multicluster.Aware) error {
	return m.startFunc(ctx, mgr)
}

// mockManager implements mcmanager.Manager.Start and GetProvider for testing.
type mockManager struct {
	mcmanager.Manager
	provider  multicluster.Provider
	startFunc func(ctx context.Context) error
}

func (m *mockManager) Start(ctx context.Context) error {
	return m.startFunc(ctx)
}

// GetProvider returns the configured multicluster.Provider for testing.
func (m *mockManager) GetProvider() multicluster.Provider {
	return m.provider
}

var _ = Describe("discovery ignition TLS", func() {
	BeforeEach(func() {
		old, set := os.LookupEnv(envIgnitionTrustIngressCA)
		Expect(os.Unsetenv(envIgnitionTrustIngressCA)).To(Succeed())
		DeferCleanup(func() {
			if set {
				Expect(os.Setenv(envIgnitionTrustIngressCA, old)).To(Succeed())
			} else {
				Expect(os.Unsetenv(envIgnitionTrustIngressCA)).To(Succeed())
			}
		})
	})

	It("rejects an untrusted HTTPS endpoint", func() {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"ignition":true}`))
		}))
		defer srv.Close()

		fetcher, err := newDiscoveryIgnitionFetcher(nil)
		Expect(err).NotTo(HaveOccurred())
		_, err = fetcher.FetchIgnition(context.Background(), srv.URL)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("certificate"))
	})

	It("trusts the ingress CA from the OpenShift ConfigMap", func() {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"ignition":true}`))
		}))
		defer srv.Close()
		Expect(os.Setenv(envIgnitionTrustIngressCA, "true")).To(Succeed())
		bundle := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
		reader := fake.NewClientBuilder().WithScheme(clientgoscheme.Scheme).WithObjects(&corev1.ConfigMap{
			Name: "default-ingress-cert", Namespace: "openshift-config-managed",
			Data: map[string]string{"ca-bundle.crt": string(bundle)},
		}).Build()

		fetcher, err := newDiscoveryIgnitionFetcher(reader)
		Expect(err).NotTo(HaveOccurred())
		body, err := fetcher.FetchIgnition(context.Background(), srv.URL)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(body)).To(Equal(`{"ignition":true}`))
	})

	It("uses the ingress CA for management TLS when discovery trust is disabled", func() {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"management":true}`))
		}))
		defer srv.Close()
		Expect(os.Setenv(envIgnitionTrustIngressCA, "false")).To(Succeed())
		bundle := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
		reader := fake.NewClientBuilder().WithScheme(clientgoscheme.Scheme).WithObjects(&corev1.ConfigMap{
			Name: "default-ingress-cert", Namespace: "openshift-config-managed",
			Data: map[string]string{"ca-bundle.crt": string(bundle)},
		}).Build()

		roots, err := newManagementTrustRootCAs(reader)
		Expect(err).NotTo(HaveOccurred())
		fetcher, err := newDiscoveryIgnitionFetcherWithRoots(roots)
		Expect(err).NotTo(HaveOccurred())
		body, err := fetcher.FetchIgnition(context.Background(), srv.URL)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(body)).To(Equal(`{"management":true}`))
	})

	It("uses system roots when the OpenShift ingress CA ConfigMap is absent", func() {
		reader := fake.NewClientBuilder().WithScheme(clientgoscheme.Scheme).Build()
		roots, err := newManagementTrustRootCAs(reader)
		Expect(err).NotTo(HaveOccurred())
		Expect(roots).NotTo(BeNil())
	})

	It("fails closed when the ingress CA ConfigMap is missing", func() {
		Expect(os.Setenv(envIgnitionTrustIngressCA, "true")).To(Succeed())
		_, err := newDiscoveryIgnitionFetcher(fake.NewClientBuilder().WithScheme(clientgoscheme.Scheme).Build())
		Expect(err).To(HaveOccurred())
	})

	It("fails closed when the ingress CA bundle has no valid certificate", func() {
		Expect(os.Setenv(envIgnitionTrustIngressCA, "true")).To(Succeed())
		reader := fake.NewClientBuilder().WithScheme(clientgoscheme.Scheme).WithObjects(&corev1.ConfigMap{
			Name: "default-ingress-cert", Namespace: "openshift-config-managed",
			Data: map[string]string{"ca-bundle.crt": "invalid"},
		}).Build()
		_, err := newDiscoveryIgnitionFetcher(reader)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("certificate"))
	})
})

var _ = Describe("marker-aware endpoint DNS configuration", func() {
	BeforeEach(func() {
		old, set := os.LookupEnv(envMarkerAwareEndpointDNS)
		Expect(os.Unsetenv(envMarkerAwareEndpointDNS)).To(Succeed())
		DeferCleanup(func() {
			if set {
				Expect(os.Setenv(envMarkerAwareEndpointDNS, old)).To(Succeed())
			} else {
				Expect(os.Unsetenv(envMarkerAwareEndpointDNS)).To(Succeed())
			}
		})
	})

	It("defaults off and accepts an explicit enablement", func() {
		Expect(markerAwareEndpointDNSEnabled()).To(BeFalse())
		Expect(os.Setenv(envMarkerAwareEndpointDNS, "true")).To(Succeed())
		Expect(markerAwareEndpointDNSEnabled()).To(BeTrue())
	})
})

var _ = Describe("ignoreCanceled", func() {
	It("should return nil for context.Canceled", func() {
		Expect(ignoreCanceled(context.Canceled)).To(Succeed())
	})

	It("should preserve wrapped context.Canceled (not a pure cancellation)", func() {
		wrapped := errors.Join(errors.New("something"), context.Canceled)
		Expect(ignoreCanceled(wrapped)).NotTo(Succeed())
	})

	It("should return nil for nil error", func() {
		Expect(ignoreCanceled(nil)).To(Succeed())
	})

	It("should preserve real errors", func() {
		realErr := errors.New("connection refused")
		Expect(ignoreCanceled(realErr)).To(Equal(realErr))
	})
})

var _ = Describe("clusterOrderStallThresholdsFromEnv", func() {
	stallThresholdEnvironmentVariables := []string{
		envClusterPreparingInfrastructureStallThreshold,
		envClusterControlPlaneStartingStallThreshold,
		envClusterWorkersJoiningStallThreshold,
		envClusterWorkersJoiningStallThresholdOverrides,
	}

	BeforeEach(func() {
		type environmentValue struct {
			value string
			set   bool
		}

		originalValues := make(map[string]environmentValue, len(stallThresholdEnvironmentVariables))
		for _, environmentVariable := range stallThresholdEnvironmentVariables {
			value, set := os.LookupEnv(environmentVariable)
			originalValues[environmentVariable] = environmentValue{value: value, set: set}
			Expect(os.Unsetenv(environmentVariable)).To(Succeed())
		}
		DeferCleanup(func() {
			for environmentVariable, originalValue := range originalValues {
				if originalValue.set {
					Expect(os.Setenv(environmentVariable, originalValue.value)).To(Succeed())
					continue
				}
				Expect(os.Unsetenv(environmentVariable)).To(Succeed())
			}
		})
	})

	It("uses production defaults when thresholds are not configured", func() {
		thresholds := clusterOrderStallThresholdsFromEnv()

		Expect(thresholds).To(Equal(controller.DefaultClusterOrderStallThresholds()))
	})

	It("accepts configured thresholds and valid per-host-type worker overrides", func() {
		Expect(os.Setenv(envClusterPreparingInfrastructureStallThreshold, "10m")).To(Succeed())
		Expect(os.Setenv(envClusterControlPlaneStartingStallThreshold, "25m")).To(Succeed())
		Expect(os.Setenv(envClusterWorkersJoiningStallThreshold, "15m")).To(Succeed())
		Expect(os.Setenv(envClusterWorkersJoiningStallThresholdOverrides,
			`{"fast":"5m","slow":"40m","invalid":"not-a-duration","zero":"0s"}`)).To(Succeed())

		thresholds := clusterOrderStallThresholdsFromEnv()

		Expect(thresholds.PreparingInfrastructure).To(Equal(10 * time.Minute))
		Expect(thresholds.ControlPlaneStarting).To(Equal(25 * time.Minute))
		Expect(thresholds.WorkersJoining).To(Equal(15 * time.Minute))
		Expect(thresholds.WorkersJoiningByInstanceType).To(Equal(map[string]time.Duration{
			"fast": 5 * time.Minute,
			"slow": 40 * time.Minute,
		}))
	})

	It("keeps defaults when the worker override configuration is malformed", func() {
		Expect(os.Setenv(envClusterWorkersJoiningStallThresholdOverrides, "not-json")).To(Succeed())

		thresholds := clusterOrderStallThresholdsFromEnv()

		Expect(thresholds).To(Equal(controller.DefaultClusterOrderStallThresholds()))
	})
})

var _ = Describe("bare-metal agent registration timeout", func() {
	BeforeEach(func() {
		value, set := os.LookupEnv(envClusterWorkersAgentRegistrationTimeout)
		Expect(os.Unsetenv(envClusterWorkersAgentRegistrationTimeout)).To(Succeed())
		DeferCleanup(func() {
			if set {
				Expect(os.Setenv(envClusterWorkersAgentRegistrationTimeout, value)).To(Succeed())
			} else {
				Expect(os.Unsetenv(envClusterWorkersAgentRegistrationTimeout)).To(Succeed())
			}
		})
	})

	It("defaults to 45m and accepts positive duration overrides", func() {
		Expect(agentRegistrationTimeoutFromEnv()).To(Equal(baremetalworker.DefaultAgentRegistrationTimeout))
		Expect(os.Setenv(envClusterWorkersAgentRegistrationTimeout, "90m")).To(Succeed())
		Expect(agentRegistrationTimeoutFromEnv()).To(Equal(90 * time.Minute))
		Expect(os.Setenv(envClusterWorkersAgentRegistrationTimeout, "0s")).To(Succeed())
		Expect(agentRegistrationTimeoutFromEnv()).To(Equal(baremetalworker.DefaultAgentRegistrationTimeout))
		Expect(os.Setenv(envClusterWorkersAgentRegistrationTimeout, "not-a-duration")).To(Succeed())
		Expect(agentRegistrationTimeoutFromEnv()).To(Equal(baremetalworker.DefaultAgentRegistrationTimeout))
	})
})

var _ = Describe("cluster upgrade timeouts", func() {
	vars := []string{envClusterUpgradePendingTimeout, envClusterUpgradeControlPlaneTimeout,
		envClusterUpgradeNodePoolPerNodeTimeout}
	BeforeEach(func() {
		for _, variable := range vars {
			value, set := os.LookupEnv(variable)
			Expect(os.Unsetenv(variable)).To(Succeed())
			DeferCleanup(func() {
				if set {
					Expect(os.Setenv(variable, value)).To(Succeed())
				} else {
					Expect(os.Unsetenv(variable)).To(Succeed())
				}
			})
		}
	})

	It("uses defaults and accepts positive duration overrides", func() {
		Expect(clusterUpgradeTimeoutsFromEnv()).To(Equal(controller.DefaultClusterUpgradeTimeouts()))
		Expect(os.Setenv(envClusterUpgradePendingTimeout, "2m")).To(Succeed())
		Expect(os.Setenv(envClusterUpgradeControlPlaneTimeout, "5m")).To(Succeed())
		Expect(os.Setenv(envClusterUpgradeNodePoolPerNodeTimeout, "3m")).To(Succeed())
		Expect(clusterUpgradeTimeoutsFromEnv()).To(Equal(controller.ClusterUpgradeTimeouts{
			Pending: 2 * time.Minute, ControlPlane: 5 * time.Minute, NodePoolPerNode: 3 * time.Minute,
		}))
		Expect(os.Setenv(envClusterUpgradePendingTimeout, "0s")).To(Succeed())
		Expect(clusterUpgradeTimeoutsFromEnv().Pending).To(Equal(10 * time.Minute))
	})
})

var _ = Describe("tenant CSI fulfillment configuration", func() {
	BeforeEach(func() {
		for _, variable := range []string{envFulfillmentEndpoint, envFulfillmentIssuerURL} {
			originalValue, wasSet := os.LookupEnv(variable)
			DeferCleanup(func() {
				if wasSet {
					Expect(os.Setenv(variable, originalValue)).To(Succeed())
					return
				}
				Expect(os.Unsetenv(variable)).To(Succeed())
			})
			Expect(os.Unsetenv(variable)).To(Succeed())
		}
	})

	It("reads endpoint and issuer values from the operator environment", func() {
		Expect(os.Setenv(envFulfillmentEndpoint, "fulfillment-api.example.com:443")).To(Succeed())
		Expect(os.Setenv(envFulfillmentIssuerURL, "https://keycloak.example.com/realms/osac")).To(Succeed())

		endpoint, issuerURL := fulfillmentConfigFromEnv()
		Expect(endpoint).To(Equal("fulfillment-api.example.com:443"))
		Expect(issuerURL).To(Equal("https://keycloak.example.com/realms/osac"))
	})
})

var _ = Describe("setupAddOnOperatorController", func() {
	It("registers the add-on operator controller with the manager", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())

		localManager, err := ctrl.NewManager(&rest.Config{Host: "https://127.0.0.1"}, ctrl.Options{
			Scheme:  scheme,
			Metrics: metricsserver.Options{BindAddress: "0"},
		})
		Expect(err).NotTo(HaveOccurred())
		manager, err := mcmanager.WithMultiCluster(localManager, nil)
		Expect(err).NotTo(HaveOccurred())

		variables := []string{envAAPURL, envAAPToken, envAAPTemplatePrefix, envClusterOrderNamespace}
		originalValues := make(map[string]struct {
			value string
			set   bool
		}, len(variables))
		for _, variable := range variables {
			value, set := os.LookupEnv(variable)
			originalValues[variable] = struct {
				value string
				set   bool
			}{value: value, set: set}
			Expect(os.Unsetenv(variable)).To(Succeed())
		}
		DeferCleanup(func() {
			for variable, originalValue := range originalValues {
				if originalValue.set {
					Expect(os.Setenv(variable, originalValue.value)).To(Succeed())
					continue
				}
				Expect(os.Unsetenv(variable)).To(Succeed())
			}
		})

		Expect(setupAddOnOperatorController(manager, provisioning.DefaultMaxJobHistory)).To(Succeed())
	})
})

var _ = Describe("CSI install configuration", func() {
	BeforeEach(func() {
		variables := []string{
			envCSIInstallEnabled,
			envCSIInstallProvisionTemplate,
			envAAPTemplatePrefix,
			envVMaaSCSIDriverInstallEnabled,
		}
		for _, variable := range variables {
			originalValue, wasSet := os.LookupEnv(variable)
			DeferCleanup(func() {
				if wasSet {
					Expect(os.Setenv(variable, originalValue)).To(Succeed())
					return
				}
				Expect(os.Unsetenv(variable)).To(Succeed())
			})
			Expect(os.Unsetenv(variable)).To(Succeed())
		}
	})

	It("is disabled by default", func() {
		Expect(csiInstallEnabled()).To(BeFalse())
	})

	It("is enabled by OSAC_CSI_INSTALL_ENABLED", func() {
		Expect(os.Setenv(envCSIInstallEnabled, "true")).To(Succeed())
		Expect(csiInstallEnabled()).To(BeTrue())
	})

	It("is disabled by default for the tenant-dispatch CSI driver install gate", func() {
		Expect(vmaasCSIDriverInstallEnabled()).To(BeFalse())
	})

	It("is enabled by OSAC_VMAAS_CSI_DRIVER_INSTALL_ENABLED", func() {
		Expect(os.Setenv(envVMaaSCSIDriverInstallEnabled, "true")).To(Succeed())
		Expect(vmaasCSIDriverInstallEnabled()).To(BeTrue())
	})

	It("derives the template from the AAP template prefix", func() {
		Expect(csiInstallProvisionTemplate()).To(Equal("osac-install-cluster-csi"))
		Expect(os.Setenv(envAAPTemplatePrefix, "acme")).To(Succeed())
		Expect(csiInstallProvisionTemplate()).To(Equal("acme-install-cluster-csi"))
	})

	It("uses OSAC_CSI_INSTALL_AAP_PROVISION_TEMPLATE when set", func() {
		Expect(os.Setenv(envAAPTemplatePrefix, "acme")).To(Succeed())
		Expect(os.Setenv(envCSIInstallProvisionTemplate, "custom-csi-install")).To(Succeed())
		Expect(csiInstallProvisionTemplate()).To(Equal("custom-csi-install"))
	})

	It("registers the CSI install controller with the manager", func() {
		scheme := runtime.NewScheme()
		Expect(osacv1alpha1.AddToScheme(scheme)).To(Succeed())
		localManager, err := ctrl.NewManager(&rest.Config{Host: "https://127.0.0.1"}, ctrl.Options{
			Scheme:  scheme,
			Metrics: metricsserver.Options{BindAddress: "0"},
		})
		Expect(err).NotTo(HaveOccurred())
		manager, err := mcmanager.WithMultiCluster(localManager, nil)
		Expect(err).NotTo(HaveOccurred())

		Expect(setupCSIInstallController(manager, provisioning.DefaultMaxJobHistory)).To(Succeed())
		Expect(setupCSIInstallController(manager, provisioning.DefaultMaxJobHistory)).
			To(MatchError(ContainSubstring("clusterorder-csi-install")))
	})
})

var _ = Describe("startComponents", func() {
	It("should succeed with manager only (no remote cluster or provider)", func() {
		ctx, cancel := context.WithCancel(context.Background())
		mgr := &mockManager{
			startFunc: func(ctx context.Context) error {
				cancel()
				return context.Canceled
			},
		}

		Expect(startComponents(ctx, nil, nil, mgr)).To(Succeed())
	})

	It("should propagate manager errors", func() {
		mgrErr := errors.New("manager failed")
		mgr := &mockManager{
			startFunc: func(ctx context.Context) error {
				return mgrErr
			},
		}

		Expect(startComponents(context.Background(), nil, nil, mgr)).To(MatchError(mgrErr))
	})

	It("should propagate remote cluster errors and cancel manager", func() {
		clusterErr := errors.New("remote cluster unreachable")
		cl := &mockCluster{
			startFunc: func(ctx context.Context) error {
				return clusterErr
			},
		}
		mgr := &mockManager{
			startFunc: func(ctx context.Context) error {
				<-ctx.Done()
				return ctx.Err()
			},
		}

		Expect(startComponents(context.Background(), cl, nil, mgr)).To(MatchError(clusterErr))
	})

	It("should propagate remote provider errors and cancel cluster and manager", func() {
		providerErr := errors.New("provider failed to engage")
		cl := &mockCluster{
			startFunc: func(ctx context.Context) error {
				<-ctx.Done()
				return ctx.Err()
			},
		}
		prov := &mockProvider{
			startFunc: func(ctx context.Context, mgr multicluster.Aware) error {
				return providerErr
			},
		}
		mgr := &mockManager{
			startFunc: func(ctx context.Context) error {
				<-ctx.Done()
				return ctx.Err()
			},
		}

		Expect(startComponents(context.Background(), cl, prov, mgr)).To(MatchError(providerErr))
	})

	It("should shut down all components gracefully on context cancellation", func() {
		ctx, cancel := context.WithCancel(context.Background())

		clusterStopped := make(chan struct{})
		providerStopped := make(chan struct{})
		mgrStopped := make(chan struct{})

		cl := &mockCluster{
			startFunc: func(ctx context.Context) error {
				<-ctx.Done()
				close(clusterStopped)
				return ctx.Err()
			},
		}
		prov := &mockProvider{
			startFunc: func(ctx context.Context, mgr multicluster.Aware) error {
				<-ctx.Done()
				close(providerStopped)
				return ctx.Err()
			},
		}
		mgr := &mockManager{
			startFunc: func(ctx context.Context) error {
				<-ctx.Done()
				close(mgrStopped)
				return ctx.Err()
			},
		}

		done := make(chan error, 1)
		go func() {
			done <- startComponents(ctx, cl, prov, mgr)
		}()

		cancel()

		Eventually(done, 5*time.Second).Should(Receive(BeNil()))
		Eventually(clusterStopped).Should(BeClosed())
		Eventually(providerStopped).Should(BeClosed())
		Eventually(mgrStopped).Should(BeClosed())
	})

	It("should stop provider and manager when cluster fails", func() {
		clusterErr := errors.New("cluster connection lost")

		providerStopped := make(chan struct{})
		mgrStopped := make(chan struct{})

		cl := &mockCluster{
			startFunc: func(ctx context.Context) error {
				time.Sleep(10 * time.Millisecond)
				return clusterErr
			},
		}
		prov := &mockProvider{
			startFunc: func(ctx context.Context, mgr multicluster.Aware) error {
				<-ctx.Done()
				close(providerStopped)
				return ctx.Err()
			},
		}
		mgr := &mockManager{
			startFunc: func(ctx context.Context) error {
				<-ctx.Done()
				close(mgrStopped)
				return ctx.Err()
			},
		}

		Expect(startComponents(context.Background(), cl, prov, mgr)).To(MatchError(clusterErr))
		Eventually(providerStopped, 5*time.Second).Should(BeClosed())
		Eventually(mgrStopped, 5*time.Second).Should(BeClosed())
	})
})

var _ = Describe("parseVendorControllers", func() {
	It("returns an empty map for empty input", func() {
		m, err := parseVendorControllers("")
		Expect(err).ToNot(HaveOccurred())
		Expect(m).To(BeEmpty())
	})

	It("parses a single backend=endpoint pair", func() {
		m, err := parseVendorControllers("vast=vast-csi-controller.osac-csi-backends.svc:50051")
		Expect(err).ToNot(HaveOccurred())
		Expect(m).To(Equal(map[string]string{
			"vast": "vast-csi-controller.osac-csi-backends.svc:50051",
		}))
	})

	It("parses multiple comma-separated pairs", func() {
		m, err := parseVendorControllers("vast=vast.svc:50051,netapp=netapp.svc:50052")
		Expect(err).ToNot(HaveOccurred())
		Expect(m).To(Equal(map[string]string{
			"vast":   "vast.svc:50051",
			"netapp": "netapp.svc:50052",
		}))
	})

	It("trims whitespace around pairs, backends, and endpoints", func() {
		m, err := parseVendorControllers("  vast = vast.svc:50051 ,  netapp=netapp.svc:50052  ")
		Expect(err).ToNot(HaveOccurred())
		Expect(m).To(Equal(map[string]string{
			"vast":   "vast.svc:50051",
			"netapp": "netapp.svc:50052",
		}))
	})

	It("accepts protocol-specific provider routes", func() {
		m, err := parseVendorControllers("vast=vast-block.svc:50051,vast/nfs=vast-nfs.svc:50052")
		Expect(err).ToNot(HaveOccurred())
		Expect(m).To(Equal(map[string]string{
			"vast":     "vast-block.svc:50051",
			"vast/nfs": "vast-nfs.svc:50052",
		}))
	})

	It("skips empty pairs from trailing or doubled commas", func() {
		m, err := parseVendorControllers("vast=vast.svc:50051,,")
		Expect(err).ToNot(HaveOccurred())
		Expect(m).To(Equal(map[string]string{"vast": "vast.svc:50051"}))
	})

	It("preserves ports in endpoints containing an equals sign", func() {
		// SplitN with limit 2 keeps everything after the first '=' as the endpoint.
		m, err := parseVendorControllers("vast=host:50051/path?a=b")
		Expect(err).ToNot(HaveOccurred())
		Expect(m).To(Equal(map[string]string{"vast": "host:50051/path?a=b"}))
	})

	It("errors on a pair missing the equals separator", func() {
		_, err := parseVendorControllers("vast")
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("expected format backend=endpoint"))
	})

	It("errors on an empty backend", func() {
		_, err := parseVendorControllers("=vast.svc:50051")
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("backend and endpoint must not be empty"))
	})

	It("errors on an empty endpoint", func() {
		_, err := parseVendorControllers("vast=")
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("backend and endpoint must not be empty"))
	})
})

var _ = Describe("newVendorProvisionerRegistry", func() {
	It("registers VAST and marks unsupported providers as unimplemented", func() {
		client := fake.NewClientBuilder().Build()
		registry, err := newVendorProvisionerRegistry(
			client,
			client,
			"osac-system",
			map[string]string{
				"vast":     "vast-block.svc:50051",
				"vast/nfs": "vast-nfs.svc:50051",
				"netapp":   "netapp.svc:50052",
			},
			"",
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(registry).To(HaveLen(2))
		Expect(registry["vast"]).To(BeAssignableToTypeOf(&controller.VastVendorProvisioner{}))
		_, registered := registry["netapp"]
		Expect(registered).To(BeTrue())
		Expect(registry["netapp"]).To(BeNil())
	})

	It("passes protocol-specific VAST endpoints to its provisioner", func() {
		endpoints := map[string]string{
			"vast":       "vast-block.svc:50051",
			"vast/block": "vast-block-specific.svc:50051",
			"vast/nfs":   "vast-nfs.svc:50052",
			"pure":       "pure.svc:50053",
		}

		Expect(vastVendorControllerEndpoints(endpoints)).To(Equal(map[string]string{
			"vast":       "vast-block.svc:50051",
			"vast/block": "vast-block-specific.svc:50051",
			"vast/nfs":   "vast-nfs.svc:50052",
		}))
	})

	It("preserves a VAST block-only scoped route", func() {
		Expect(vastVendorControllerEndpoints(map[string]string{
			"vast/block": "vast-block.svc:50051",
		})).To(Equal(map[string]string{"vast/block": "vast-block.svc:50051"}))
	})

	It("registers VAST when only a protocol-specific controller endpoint is configured", func() {
		client := fake.NewClientBuilder().Build()
		registry, err := newVendorProvisionerRegistry(
			client,
			client,
			"osac-system",
			map[string]string{"vast/nfs": "vast-nfs.svc:50051"},
			"",
		)

		Expect(err).ToNot(HaveOccurred())
		Expect(registry).To(HaveLen(1))
		Expect(registry["vast"]).To(BeAssignableToTypeOf(&controller.VastVendorProvisioner{}))
		provisioner := registry["vast"].(*controller.VastVendorProvisioner)
		Expect(provisioner.ValidateRoute("vast", osacv1alpha1.VolumeProtocolNFS)).
			To(MatchError(controller.ErrVendorCSITrustUnavailable))
	})

	It("registers VAST when only the explicit block controller endpoint is configured", func() {
		client := fake.NewClientBuilder().Build()
		registry, err := newVendorProvisionerRegistry(
			client,
			client,
			"osac-system",
			map[string]string{"vast/block": "vast-block.svc:50051"},
			"",
		)

		Expect(err).ToNot(HaveOccurred())
		Expect(registry).To(HaveLen(1))
		Expect(registry["vast"]).To(BeAssignableToTypeOf(&controller.VastVendorProvisioner{}))
	})

	It("registers one VAST provisioner for the block and NFS routes", func() {
		client := fake.NewClientBuilder().Build()
		registry, err := newVendorProvisionerRegistry(client, client, "osac-system",
			map[string]string{"vast": "vast-block.svc:50051", "vast/nfs": "vast-nfs.svc:50052"}, "")
		Expect(err).ToNot(HaveOccurred())
		Expect(registry).To(HaveLen(1))
		Expect(registry["vast"]).To(BeAssignableToTypeOf(&controller.VastVendorProvisioner{}))
	})

	It("registers VAST from a protocol route and LVMS together", func() {
		client := fake.NewClientBuilder().Build()
		registry, err := newVendorProvisionerRegistry(client, client, "osac-system",
			map[string]string{"vast/nfs": "vast-nfs.svc:50051", "lvms": "none"}, "")
		Expect(err).ToNot(HaveOccurred())
		Expect(registry).To(HaveLen(2))
		Expect(registry["vast"]).To(BeAssignableToTypeOf(&controller.VastVendorProvisioner{}))
		Expect(registry["lvms"]).To(BeAssignableToTypeOf(&controller.LvmsVendorProvisioner{}))
	})

	It("seeds an unimplemented provider once for a protocol route", func() {
		client := fake.NewClientBuilder().Build()
		registry, err := newVendorProvisionerRegistry(client, client, "osac-system",
			map[string]string{"netapp/nfs": "netapp-nfs.svc:50051"}, "")
		Expect(err).ToNot(HaveOccurred())
		Expect(registry).To(HaveLen(1))
		provisioner, ok := registry["netapp"]
		Expect(ok).To(BeTrue())
		Expect(provisioner).To(BeNil())
	})

	It("registers LVMS from its configured provider key", func() {
		client := fake.NewClientBuilder().Build()
		registry, err := newVendorProvisionerRegistry(
			client,
			client,
			"osac-system",
			map[string]string{"lvms": "none"},
			"",
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(registry).To(HaveLen(1))
		Expect(registry["lvms"]).To(BeAssignableToTypeOf(&controller.LvmsVendorProvisioner{}))
	})

	It("keeps LVMS registered when VAST initialization fails", func() {
		client := fake.NewClientBuilder().Build()
		registry, err := newVendorProvisionerRegistry(
			client,
			client,
			"",
			map[string]string{"lvms": "none", "vast": "vast.svc:50051"},
			"",
		)

		Expect(err).To(MatchError(ContainSubstring("storage config namespace is required")))
		Expect(registry).To(HaveLen(2))
		Expect(registry["lvms"]).To(BeAssignableToTypeOf(&controller.LvmsVendorProvisioner{}))
		Expect(registry["vast"]).To(BeNil())
	})

	It("marks future provider keys as unimplemented", func() {
		client := fake.NewClientBuilder().Build()
		registry, err := newVendorProvisionerRegistry(
			client,
			client,
			"osac-system",
			map[string]string{"netapp": "netapp.svc:50052"},
			"",
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(registry).To(HaveLen(1))
		Expect(registry["netapp"]).To(BeNil())
	})
})

var _ = Describe("controllerFlags.validate", func() {
	It("accepts all controllers enabled", func() {
		f := &controllerFlags{
			Tenant: true, Storage: true, Volume: true,
			ComputeInstance: true, Cluster: true,
			Networking: true, BareMetalInstance: true,
		}
		Expect(f.validate()).To(Succeed())
	})

	It("accepts CaaS with VMaaS", func() {
		f := &controllerFlags{Cluster: true, ComputeInstance: true}
		Expect(f.validate()).To(Succeed())
	})

	It("accepts CaaS with BMaaS", func() {
		f := &controllerFlags{Cluster: true, BareMetalInstance: true}
		Expect(f.validate()).To(Succeed())
	})

	It("accepts CaaS with both VMaaS and BMaaS", func() {
		f := &controllerFlags{Cluster: true, ComputeInstance: true, BareMetalInstance: true}
		Expect(f.validate()).To(Succeed())
	})

	It("rejects CaaS without VMaaS or BMaaS", func() {
		f := &controllerFlags{Cluster: true, Tenant: true, Networking: true}
		Expect(f.validate()).To(MatchError(ContainSubstring("ComputeInstance")))
		Expect(f.validate()).To(MatchError(ContainSubstring("BareMetalInstance")))
	})

	It("accepts VMaaS without CaaS", func() {
		f := &controllerFlags{ComputeInstance: true, Tenant: true}
		Expect(f.validate()).To(Succeed())
	})

	It("accepts BMaaS without CaaS", func() {
		f := &controllerFlags{BareMetalInstance: true, Tenant: true}
		Expect(f.validate()).To(Succeed())
	})

	It("accepts no controllers enabled", func() {
		f := &controllerFlags{}
		Expect(f.validate()).To(Succeed())
	})
})

var _ = Describe("targetClusterFromManager", func() {
	It("returns LocalCluster when manager provider is nil", func() {
		mgr := &mockManager{provider: nil}
		Expect(targetClusterFromManager(mgr)).To(Equal(mcmanager.LocalCluster))
	})

	It("returns remote cluster name when manager provider is non-nil", func() {
		mgr := &mockManager{provider: &mockProvider{}}
		Expect(targetClusterFromManager(mgr)).To(Equal(multicluster.ClusterName(remoteClusterName)))
	})
})

var _ = Describe("newClusterFromKubeconfig", func() {
	var remoteScheme *runtime.Scheme

	BeforeEach(func() {
		localScheme := runtime.NewScheme()
		remoteScheme = runtime.NewScheme()
		addSchemesForRemoteControllers(localScheme, remoteScheme, false, false, false, true, true, false)
	})

	It("rejects empty or whitespace-only kubeconfig paths without falling back to in-cluster config", func() {
		cl, err := newClusterFromKubeconfig("", remoteScheme)
		Expect(err).To(MatchError(ContainSubstring("remote cluster kubeconfig path is empty")))
		Expect(cl).To(BeNil())

		cl, err = newClusterFromKubeconfig("   ", remoteScheme)
		Expect(err).To(MatchError(ContainSubstring("remote cluster kubeconfig path is empty")))
		Expect(cl).To(BeNil())
	})

	It("returns an error when the kubeconfig file does not exist", func() {
		missingPath := filepath.Join(GinkgoT().TempDir(), "does-not-exist-kubeconfig")
		cl, err := newClusterFromKubeconfig(missingPath, remoteScheme)
		Expect(err).To(MatchError(ContainSubstring("build config from kubeconfig")))
		Expect(cl).To(BeNil())
	})

	It("returns an error when the kubeconfig content is invalid", func() {
		dir := GinkgoT().TempDir()

		malformedPath := filepath.Join(dir, "malformed-kubeconfig")
		Expect(os.WriteFile(malformedPath, []byte("not: [valid: yaml"), 0o600)).To(Succeed())
		cl, err := newClusterFromKubeconfig(malformedPath, remoteScheme)
		Expect(err).To(HaveOccurred())
		Expect(cl).To(BeNil())

		emptyConfigPath := filepath.Join(dir, "empty-config-kubeconfig")
		Expect(os.WriteFile(emptyConfigPath, []byte("apiVersion: v1\nkind: Config\n"), 0o600)).To(Succeed())
		cl, err = newClusterFromKubeconfig(emptyConfigPath, remoteScheme)
		Expect(err).To(HaveOccurred())
		Expect(cl).To(BeNil())
	})

	It("creates a cluster from a valid kubeconfig file with remoteScheme", func() {
		testKubeconfigFixture := []byte(`apiVersion: v1
kind: Config
clusters:
- name: remote
  cluster:
    server: https://127.0.0.1:6443
contexts:
- name: remote
  context:
    cluster: remote
    user: remote
current-context: remote
users:
- name: remote
  user: {}
`)
		testKubeconfigPath := filepath.Join(GinkgoT().TempDir(), "valid-kubeconfig")
		Expect(os.WriteFile(testKubeconfigPath, testKubeconfigFixture, 0o600)).To(Succeed())

		cl, err := newClusterFromKubeconfig(testKubeconfigPath, remoteScheme)
		Expect(err).NotTo(HaveOccurred())
		Expect(cl).NotTo(BeNil())
		Expect(cl.GetScheme()).To(Equal(remoteScheme))

		trailingSpacePath := filepath.Join(GinkgoT().TempDir(), "valid-kubeconfig ")
		Expect(os.WriteFile(trailingSpacePath, testKubeconfigFixture, 0o600)).To(Succeed())

		clWithTrailingSpace, err := newClusterFromKubeconfig(trailingSpacePath, remoteScheme)
		Expect(err).NotTo(HaveOccurred())
		Expect(clWithTrailingSpace).NotTo(BeNil())
		Expect(clWithTrailingSpace.GetScheme()).To(Equal(remoteScheme))
	})
})

var _ = Describe("controllerFlags.validateRemoteCluster", func() {
	It("rejects Cluster controller when remoteClusterKubeconfig is set", func() {
		f := &controllerFlags{Cluster: true, ComputeInstance: true}
		Expect(f.validateRemoteCluster("/etc/osac/remote-cluster-kubeconfig")).To(
			MatchError(ContainSubstring("remote cluster kubeconfig option is not supported along with cluster controller")),
		)
	})

	It("rejects BareMetalInstance controller when remoteClusterKubeconfig is set", func() {
		f := &controllerFlags{BareMetalInstance: true, Tenant: true}
		Expect(f.validateRemoteCluster("/etc/osac/remote-cluster-kubeconfig")).To(
			MatchError(ContainSubstring(
				"remote cluster kubeconfig option is not supported along with bare metal instance controller",
			)),
		)
	})

	It("rejects default enableAllIfNoneSet flags when remoteClusterKubeconfig is set", func() {
		f := &controllerFlags{}
		f.enableAllIfNoneSet()
		Expect(f.validateRemoteCluster("/etc/osac/remote-cluster-kubeconfig")).To(HaveOccurred())
	})

	It("rejects whitespace-only remoteClusterKubeconfig instead of falling back to local mode", func() {
		compatible := &controllerFlags{
			Tenant:  true,
			Storage: true,
		}
		Expect(compatible.validateRemoteCluster("   ")).To(
			MatchError(ContainSubstring("remote cluster kubeconfig path is empty")),
		)
	})

	It("accepts compatible controllers when remoteClusterKubeconfig is set and all combinations when empty", func() {
		compatible := &controllerFlags{
			Tenant:          true,
			Storage:         true,
			ComputeInstance: true,
			Networking:      true,
			Volume:          true,
		}
		Expect(compatible.validateRemoteCluster("/etc/osac/remote-cluster-kubeconfig")).To(Succeed())

		all := &controllerFlags{}
		all.enableAllIfNoneSet()
		Expect(all.validateRemoteCluster("")).To(Succeed())
	})
})

var _ = Describe("addSchemesForRemoteControllers", func() {
	It("registers StorageClass on remoteScheme and HostedControlPlane/BareMetalInstance on localScheme", func() {
		localScheme := runtime.NewScheme()
		remoteScheme := runtime.NewScheme()
		addSchemesForRemoteControllers(localScheme, remoteScheme, false, false, false, true, true, false)

		Expect(remoteScheme.Recognizes(storagev1.SchemeGroupVersion.WithKind("StorageClass"))).To(BeTrue())
		Expect(localScheme.Recognizes(hypershiftv1beta1.GroupVersion.WithKind("HostedControlPlane"))).To(BeTrue())
		Expect(localScheme.Recognizes(bmfov1alpha1.GroupVersion.WithKind("BareMetalInstance"))).To(BeTrue())
	})

	It("registers HostedControlPlane on localScheme in local mode when storage is enabled without cluster", func() {
		localScheme := runtime.NewScheme()
		addSchemesForLocalControllers(localScheme, false, false, false, true, false, false)

		Expect(localScheme.Recognizes(hypershiftv1beta1.GroupVersion.WithKind("HostedControlPlane"))).To(BeTrue())
	})
})
