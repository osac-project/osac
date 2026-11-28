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

package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	. "github.com/onsi/ginkgo/v2" //nolint:revive,staticcheck
	. "github.com/onsi/gomega"    //nolint:revive,staticcheck

	metal3api "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	osacv1alpha1 "github.com/osac-project/osac/bare-metal-fulfillment-operator/api/v1alpha1"
	"github.com/osac-project/osac/bare-metal-fulfillment-operator/internal/inventory"
	"github.com/osac-project/osac/bare-metal-fulfillment-operator/internal/management"
)

func TestMain(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Main Suite")
}

const (
	testMetal3Backend = "metal3"
	testNetBoxBackend = "netbox"
)

type startupTestManager struct {
	ctrl.Manager
	config *rest.Config
	scheme *runtime.Scheme
	mapper meta.RESTMapper
}

func (m *startupTestManager) GetClient() client.Client {
	return fake.NewClientBuilder().WithScheme(m.scheme).Build()
}

func (m *startupTestManager) GetConfig() *rest.Config {
	return m.config
}

func (m *startupTestManager) GetScheme() *runtime.Scheme {
	return m.scheme
}

func (m *startupTestManager) GetRESTMapper() meta.RESTMapper {
	return m.mapper
}

var _ = Describe("createSecretAPIClientFromEnv", func() {
	DescribeTable("requires an endpoint before reading credentials",
		func(endpoint string) {
			GinkgoT().Setenv(envSecretAPIURL, endpoint)
			secretsClient, err := createSecretAPIClientFromEnv()
			Expect(secretsClient).To(BeNil())
			Expect(err).To(MatchError("OSAC_SECRET_API_URL is required"))
		},
		Entry("missing", ""),
		Entry("blank", " \t\n"),
	)

	DescribeTable("identifies invalid endpoint configuration without exposing the input",
		func(endpoint string) {
			GinkgoT().Setenv(envSecretAPIURL, endpoint)
			secretsClient, err := createSecretAPIClientFromEnv()
			Expect(secretsClient).To(BeNil())
			Expect(err).To(MatchError("failed to configure Secret API client " +
				"(OSAC_SECRET_API_URL): Secret API endpoint must be a valid URL with a host"))
			Expect(err.Error()).NotTo(ContainSubstring(endpoint))
		},
		Entry("malformed", "https://example.test:invalid"),
		Entry("hostless", "https:///api"),
		Entry("port-only", "https://:8001"),
	)

	DescribeTable("preserves the cause of non-endpoint configuration errors",
		func(issuerURL, caFile, wantCause string) {
			credentialFile := filepath.Join(GinkgoT().TempDir(), "credential")
			Expect(os.WriteFile(credentialFile, []byte("test-value"), 0o600)).To(Succeed())
			GinkgoT().Setenv(envSecretAPIURL, "https://secrets.example.test:8001")
			GinkgoT().Setenv(envSecretAPIIssuerURL, issuerURL)
			GinkgoT().Setenv(envSecretAPIClientIDFile, credentialFile)
			GinkgoT().Setenv(envSecretAPIClientSecretFile, credentialFile)
			GinkgoT().Setenv(envSecretAPICAFile, caFile)
			secretsClient, err := createSecretAPIClientFromEnv()
			Expect(secretsClient).To(BeNil())
			Expect(err).To(MatchError(ContainSubstring("failed to configure Secret API client " +
				"(OSAC_SECRET_API_URL): " + wantCause)))
			Expect(err.Error()).NotTo(ContainSubstring("endpoint must be a valid URL"))
		},
		Entry("issuer", "", "", "Secret API issuer URL must use HTTPS"),
		Entry("CA", "https://issuer.example.test", "/missing/secret-api-ca.pem", "failed to read Secret API CA file"),
	)
})

var _ = Describe("Scheme Initialization", func() {
	It("should register all expected schemes", func() {
		// Verify the global scheme variable is initialized
		Expect(scheme).NotTo(BeNil())

		// Verify client-go scheme types are registered
		Expect(scheme.IsGroupRegistered(corev1.SchemeGroupVersion.Group)).To(BeTrue(),
			"client-go core types should be registered")

		// Verify OSAC BareMetalInstance types are registered
		Expect(scheme.IsGroupRegistered(osacv1alpha1.GroupVersion.Group)).To(BeTrue(),
			"OSAC bare-metal-fulfillment-operator types should be registered")
	})

	It("should recognize BareMetalInstance type", func() {
		gvks, _, err := scheme.ObjectKinds(&osacv1alpha1.BareMetalInstance{})
		Expect(err).NotTo(HaveOccurred())
		Expect(gvks).To(HaveLen(1))
		Expect(gvks[0].Kind).To(Equal("BareMetalInstance"))
		Expect(gvks[0].Group).To(Equal(osacv1alpha1.GroupVersion.Group))
		Expect(gvks[0].Version).To(Equal(osacv1alpha1.GroupVersion.Version))
	})

	It("should recognize BareMetalInstanceList type", func() {
		gvks, _, err := scheme.ObjectKinds(&osacv1alpha1.BareMetalInstanceList{})
		Expect(err).NotTo(HaveOccurred())
		Expect(gvks).To(HaveLen(1))
		Expect(gvks[0].Kind).To(Equal("BareMetalInstanceList"))
		Expect(gvks[0].Group).To(Equal(osacv1alpha1.GroupVersion.Group))
		Expect(gvks[0].Version).To(Equal(osacv1alpha1.GroupVersion.Version))
	})

	It("should support creating new schemes with the same registrations", func() {
		testScheme := runtime.NewScheme()
		Expect(clientgoscheme.AddToScheme(testScheme)).To(Succeed())
		Expect(osacv1alpha1.AddToScheme(testScheme)).To(Succeed())

		// Verify the test scheme has the same registrations as the global scheme
		Expect(testScheme.IsGroupRegistered(corev1.SchemeGroupVersion.Group)).To(BeTrue())
		Expect(testScheme.IsGroupRegistered(osacv1alpha1.GroupVersion.Group)).To(BeTrue())
	})

	It("should handle core Kubernetes types", func() {
		pod := &corev1.Pod{}
		gvks, _, err := scheme.ObjectKinds(pod)
		Expect(err).NotTo(HaveOccurred())
		Expect(gvks).NotTo(BeEmpty())
		Expect(gvks[0].Kind).To(Equal("Pod"))
	})

	It("should register metal3 BareMetalHost types", func() {
		Expect(scheme.IsGroupRegistered("metal3.io")).To(BeTrue())

		bmh := &metal3api.BareMetalHost{}
		gvks, _, err := scheme.ObjectKinds(bmh)
		Expect(err).NotTo(HaveOccurred())
		Expect(gvks).NotTo(BeEmpty())
		Expect(gvks[0].Kind).To(Equal("BareMetalHost"))
	})
})

var _ = Describe("createInventoryClient", func() {
	newStartupTestManager := func() *startupTestManager {
		testScheme := runtime.NewScheme()
		Expect(clientgoscheme.AddToScheme(testScheme)).To(Succeed())
		Expect(metal3api.AddToScheme(testScheme)).To(Succeed())
		mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{
			corev1.SchemeGroupVersion,
			metal3api.GroupVersion,
		})
		return &startupTestManager{
			config: &rest.Config{Host: "https://kubernetes.example.test"},
			scheme: testScheme,
			mapper: mapper,
		}
	}

	It("should return error for unsupported inventory type", func() {
		inventoryCfg := &inventory.Config{
			Type: "unknown",
		}
		managementCfg := &management.Config{
			Type: "metal3",
		}

		client, err := createInventoryClient(context.Background(), inventoryCfg, managementCfg, nil, nil)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("unsupported inventory type"))
		Expect(client).To(BeNil())
	})

	It("requires Metal3 management when NetBox is selected", func() {
		inventoryCfg := &inventory.Config{
			Type:      testNetBoxBackend,
			HostClass: testMetal3Backend,
		}
		managementCfg := &management.Config{Type: "openstack"}

		inventoryClient, err := createInventoryClient(context.Background(), inventoryCfg, managementCfg, nil, nil)
		Expect(err).To(MatchError(ContainSubstring("NetBox backend requires management.type=metal3")))
		Expect(inventoryClient).To(BeNil())
	})

	It("requires the Metal3 host class when NetBox is selected", func() {
		mgr := newStartupTestManager()
		inventoryCfg := &inventory.Config{
			Type:      testNetBoxBackend,
			HostClass: testNetBoxBackend,
		}
		managementCfg := &management.Config{
			Type: testMetal3Backend,
			Options: map[string]any{
				testMetal3Backend: map[string]any{"namespace": "metal3-system"},
			},
		}

		inventoryClient, err := createInventoryClient(context.Background(), inventoryCfg, managementCfg, mgr, nil)
		Expect(err).To(MatchError(ContainSubstring("NetBox backend requires inventory.hostClass=metal3")))
		Expect(inventoryClient).To(BeNil())
	})

	It("rejects NetBox configuration without the Metal3 namespace", func() {
		inventoryCfg := &inventory.Config{
			Type:      testNetBoxBackend,
			HostClass: testMetal3Backend,
		}
		managementCfg := &management.Config{
			Type:    testMetal3Backend,
			Options: map[string]any{testMetal3Backend: map[string]any{}},
		}

		inventoryClient, err := createInventoryClient(context.Background(), inventoryCfg, managementCfg, nil, nil)
		Expect(err).To(MatchError(ContainSubstring("metal3 namespace is required in management config")))
		Expect(inventoryClient).To(BeNil())
	})

	It("constructs a NetBox backend with Metal3 startup configuration", func() {
		tokenFile := filepath.Join(GinkgoT().TempDir(), "netbox-token")
		Expect(os.WriteFile(tokenFile, []byte(
			"nbt_aaaaaaaaaaaa.bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n"), 0o600)).To(Succeed())
		clientIDFile := filepath.Join(GinkgoT().TempDir(), "secret-api-client-id")
		Expect(os.WriteFile(clientIDFile, []byte("osac-controller\n"), 0o600)).To(Succeed())
		clientSecretFile := filepath.Join(GinkgoT().TempDir(), "secret-api-client-secret")
		Expect(os.WriteFile(clientSecretFile, []byte("test-client-secret\n"), 0o600)).To(Succeed())
		GinkgoT().Setenv(envSecretAPIURL, "https://fulfillment.example.test:8001")
		GinkgoT().Setenv(envSecretAPIIssuerURL, "https://keycloak.example.test/realms/osac")
		GinkgoT().Setenv(envSecretAPIClientIDFile, clientIDFile)
		GinkgoT().Setenv(envSecretAPIClientSecretFile, clientSecretFile)

		mgr := newStartupTestManager()
		inventoryCfg := &inventory.Config{
			Type:      testNetBoxBackend,
			HostClass: testMetal3Backend,
			Options: map[string]any{
				testNetBoxBackend: map[string]any{
					"url":       "https://netbox.example.test",
					"tokenFile": tokenFile,
				},
			},
		}
		managementCfg := &management.Config{
			Type: testMetal3Backend,
			Options: map[string]any{
				testMetal3Backend: map[string]any{"namespace": "metal3-system"},
			},
		}

		inventoryClient, err := createInventoryClient(context.Background(), inventoryCfg, managementCfg, mgr, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(inventoryClient).To(BeAssignableToTypeOf(&inventory.NetBoxClient{}))
		closer, ok := inventoryClient.(io.Closer)
		Expect(ok).To(BeTrue())
		Expect(closer.Close()).To(Succeed())
	})
})
