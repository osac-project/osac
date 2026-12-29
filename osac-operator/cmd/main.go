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

// Main entrypoint for the operator
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	// Import all Kubernetes client auth plugins (e.g. Azure, GCP, OIDC, etc.)
	// to ensure that exec-entrypoint and run can make use of them.
	_ "k8s.io/client-go/plugin/pkg/client/auth"

	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	"golang.org/x/oauth2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	insecurecredentials "google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/credentials/oauth"
	experimentalcredentials "google.golang.org/grpc/experimental/credentials"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/utils/ptr"
	kubevirtv1 "kubevirt.io/api/core/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	cluster "sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/metrics/filters"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	"sigs.k8s.io/multicluster-runtime/providers/single"

	bmfov1alpha1 "github.com/osac-project/osac/bare-metal-fulfillment-operator/api/v1alpha1"
	v1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/helpers"
	"github.com/osac-project/osac/osac-operator/internal/controller"
	"github.com/osac-project/osac/osac-operator/internal/controller/baremetalworker"
	"github.com/osac-project/osac/osac-operator/internal/networktask"
	"github.com/osac-project/osac/osac-operator/pkg/aap"
	"github.com/osac-project/osac/osac-operator/pkg/provisioning"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	// +kubebuilder:scaffold:imports
)

var (
	setupLog = ctrl.Log.WithName("setup")
)

const (
	// Namespace environment variables
	envComputeInstanceNamespace   = "OSAC_COMPUTE_INSTANCE_NAMESPACE"
	envNetworkingNamespace        = "OSAC_NETWORKING_NAMESPACE"
	envClusterOrderNamespace      = "OSAC_CLUSTER_ORDER_NAMESPACE"
	envBareMetalInstanceNamespace = "OSAC_BARE_METAL_INSTANCE_NAMESPACE"
	envVolumeNamespace            = "OSAC_VOLUME_NAMESPACE"
	// envStorageConfigNamespace is the namespace holding the per-tenant
	// "lvms-tenant-config-<tenant>" Secrets the storage controller reads.
	envStorageConfigNamespace = "OSAC_STORAGE_CONFIG_NAMESPACE"
	// envVendorControllers maps provider identifiers to vendor CSI controller
	// gRPC endpoints, comma-separated (e.g.
	// "vast=vast-csi-controller.osac-csi-backends.svc:50051").
	envVendorControllers = "OSAC_VENDOR_CONTROLLERS"
	envVendorCSICAFile   = "OSAC_VENDOR_CSI_CA_FILE"
	// defaultStorageConfigNamespace mirrors the osac-aap/storage controller
	// default used when OSAC_STORAGE_CONFIG_NAMESPACE is unset
	defaultStorageConfigNamespace = "osac-system"

	// AAP configuration
	envAAPURL                 = "OSAC_AAP_URL"
	envAAPToken               = "OSAC_AAP_TOKEN"
	envAAPProvisionTemplate   = "OSAC_AAP_PROVISION_TEMPLATE"
	envAAPDeprovisionTemplate = "OSAC_AAP_DEPROVISION_TEMPLATE"
	envAAPStatusPollInterval  = "OSAC_AAP_STATUS_POLL_INTERVAL"
	envAAPInsecureSkipVerify  = "OSAC_AAP_INSECURE_SKIP_VERIFY"
	envAAPTemplatePrefix      = "OSAC_AAP_TEMPLATE_PREFIX"

	// External fulfillment configuration passed to tenant-cluster AAP jobs
	envFulfillmentEndpoint  = "OSAC_FULFILLMENT_ENDPOINT"
	envFulfillmentIssuerURL = "OSAC_FULFILLMENT_ISSUER_URL"
	envFulfillmentCredsNS   = "OSAC_FULFILLMENT_CREDENTIALS_NAMESPACE"

	// Cluster (ClusterOrder) AAP template overrides
	envIgnitionTrustIngressCA                       = "OSAC_IGNITION_TRUST_INGRESS_CA"
	envClusterAAPProvisionTemplate                  = "OSAC_CLUSTER_AAP_PROVISION_TEMPLATE"
	envClusterAAPDeprovisionTemplate                = "OSAC_CLUSTER_AAP_DEPROVISION_TEMPLATE"
	envClusterPreparingInfrastructureStallThreshold = "OSAC_CLUSTER_PREPARING_INFRASTRUCTURE_STALL_THRESHOLD"
	envClusterControlPlaneStartingStallThreshold    = "OSAC_CLUSTER_CONTROL_PLANE_STARTING_STALL_THRESHOLD"
	envClusterWorkersJoiningStallThreshold          = "OSAC_CLUSTER_WORKERS_JOINING_STALL_THRESHOLD"
	envClusterWorkersJoiningStallThresholdOverrides = "OSAC_CLUSTER_WORKERS_JOINING_STALL_THRESHOLD_OVERRIDES"
	envClusterUpgradePendingTimeout                 = "OSAC_CLUSTER_UPGRADE_PENDING_TIMEOUT"
	envClusterUpgradeControlPlaneTimeout            = "OSAC_CLUSTER_UPGRADE_CONTROL_PLANE_TIMEOUT"
	envClusterUpgradeNodePoolPerNodeTimeout         = "OSAC_CLUSTER_UPGRADE_NODE_POOL_PER_NODE_TIMEOUT"
	envClusterWorkersAgentRegistrationTimeout       = "OSAC_CLUSTER_WORKERS_AGENT_REGISTRATION_TIMEOUT"
	envEnableFulfillmentTrust                       = "OSAC_ENABLE_FULFILLMENT_TRUST_RECONCILER"
	envFulfillmentTrustTenantNamespace              = "OSAC_FULFILLMENT_TRUST_TENANT_NAMESPACE"

	// Storage controller AAP template overrides
	envStorageBackendProvisionTemplate   = "OSAC_STORAGE_BACKEND_AAP_PROVISION_TEMPLATE"
	envStorageBackendDeprovisionTemplate = "OSAC_STORAGE_BACKEND_AAP_DEPROVISION_TEMPLATE"
	envClusterStorageProvisionTemplate   = "OSAC_STORAGE_CLUSTER_AAP_PROVISION_TEMPLATE"
	envClusterStorageDeprovisionTemplate = "OSAC_STORAGE_CLUSTER_AAP_DEPROVISION_TEMPLATE"

	// Per-ClusterOrder CSI install job
	envCSIInstallEnabled           = "OSAC_CSI_INSTALL_ENABLED"
	envCSIInstallProvisionTemplate = "OSAC_CSI_INSTALL_AAP_PROVISION_TEMPLATE"

	// Tenant storage-dispatch CSI driver install gate.
	// Temporary rollout gate for the VMaaS CSI driver install; tracked for
	// removal by OSAC-9424 once the full VMaaS volume lifecycle lands
	// (StorageClass flip, per-tenant credentials, attach/detach).
	envVMaaSCSIDriverInstallEnabled = "OSAC_VMAAS_CSI_DRIVER_INSTALL_ENABLED"

	// Job history configuration
	envMaxJobHistory = "OSAC_MAX_JOB_HISTORY"

	// Resource namespaces
	envTenantNamespace          = "OSAC_TENANT_NAMESPACE"
	envWorkloadClusterNamespace = "OSAC_WORKLOAD_CLUSTER_NAMESPACE"

	// Run identity on a shared outer cluster (the umbrella chart's
	// global.instanceId). Empty when the deployment is alone on its cluster.
	envOSACInstanceID = "OSAC_INSTANCE_ID"

	// Remote cluster (tenant, compute-instance, storage, networking, cluster
	// and bare-metal-instance controllers)
	envRemoteClusterKubeconfig = "OSAC_REMOTE_CLUSTER_KUBECONFIG"

	// Controller enable flags (defaults when flag is not set)
	envEnableTenantController            = "OSAC_ENABLE_TENANT_CONTROLLER"
	envEnableStorageController           = "OSAC_ENABLE_STORAGE_CONTROLLER"
	envEnableVolumeController            = "OSAC_ENABLE_VOLUME_CONTROLLER"
	envEnableComputeInstanceController   = "OSAC_ENABLE_COMPUTE_INSTANCE_CONTROLLER"
	envEnableClusterController           = "OSAC_ENABLE_CLUSTER_CONTROLLER"
	envEnableNetworkingController        = "OSAC_ENABLE_NETWORKING_CONTROLLER"
	envEnableBareMetalInstanceController = "OSAC_ENABLE_BAREMETAL_INSTANCE_CONTROLLER"

	// global.networking.provisioningEnabled
	envNetworkingProvisioningEnabled = "OSAC_PROVISIONING_ENABLED"

	// global.networking.markerAwareEndpointDNS
	envMarkerAwareEndpointDNS = "OSAC_MARKER_AWARE_ENDPOINT_DNS"

	// AAP organization where networking job labels are created
	envAAPOrganization = "OSAC_AAP_ORGANIZATION"

	remoteClusterName = "remote"
)

// controllerFlags holds the enable flags for all controllers.
type controllerFlags struct {
	Tenant            bool
	Storage           bool
	Volume            bool
	ComputeInstance   bool
	Cluster           bool
	Networking        bool
	BareMetalInstance bool
}

// registerControllerFlags registers controller enable flags with the flag package
// and returns a function that should be called after flag.Parse() to get the final values.
func registerControllerFlags() *controllerFlags {
	flags := &controllerFlags{}
	flag.BoolVar(&flags.Tenant, "enable-tenant-controller",
		helpers.GetEnvWithDefault(envEnableTenantController, false),
		"Enable the tenant controller.")
	flag.BoolVar(&flags.Storage, "enable-storage-controller",
		helpers.GetEnvWithDefault(envEnableStorageController, false),
		"Enable the storage controller (tenant StorageClass management, ClusterOrder storage provisioning).")
	flag.BoolVar(&flags.Volume, "enable-volume-controller",
		helpers.GetEnvWithDefault(envEnableVolumeController, false),
		"Enable the volume controller (block volume provisioning via vendor CSI).")
	flag.BoolVar(&flags.ComputeInstance, "enable-compute-instance-controller",
		helpers.GetEnvWithDefault(envEnableComputeInstanceController, false),
		"Enable the compute-instance controller.")
	flag.BoolVar(&flags.Cluster, "enable-cluster-controller",
		helpers.GetEnvWithDefault(envEnableClusterController, false),
		"Enable the cluster controller.")
	flag.BoolVar(&flags.Networking, "enable-networking-controller",
		helpers.GetEnvWithDefault(envEnableNetworkingController, false),
		"Enable the networking controllers (VirtualNetwork, Subnet, SecurityGroup).")
	flag.BoolVar(&flags.BareMetalInstance, "enable-baremetal-instance-controller",
		helpers.GetEnvWithDefault(envEnableBareMetalInstanceController, false),
		"Enable the bare metal instance controller.")
	return flags
}

// enableAllIfNoneSet enables all controllers if none are explicitly enabled.
//
// The Volume controller is included now that it has real vendor provisioners.
// When no vendor controllers are configured (OSAC_VENDOR_CONTROLLERS unset), the
// controller still starts but runs with provisioning disabled: it never fails
// the operator startup, so an unconfigured vendor backend cannot take down the
// operator or the other controllers.
func (f *controllerFlags) enableAllIfNoneSet() {
	if !f.Tenant && !f.Storage && !f.Volume && !f.ComputeInstance && !f.Cluster && !f.Networking && !f.BareMetalInstance {
		f.Tenant = true
		f.Storage = true
		f.Volume = true
		f.ComputeInstance = true
		f.Cluster = true
		f.Networking = true
		f.BareMetalInstance = true
		setupLog.Info("no controller flags set, enabling all controllers")
	}
}

func (f *controllerFlags) validate() error {
	if f.Cluster && !f.ComputeInstance && !f.BareMetalInstance {
		return fmt.Errorf(
			"CaaS (Cluster) requires at least one of VMaaS (ComputeInstance) or BMaaS (BareMetalInstance)")
	}
	return nil
}

// validateRemoteCluster rejects whitespace-only kubeconfig paths before trimming.
func (f *controllerFlags) validateRemoteCluster(remoteClusterKubeconfig string) error {
	if remoteClusterKubeconfig == "" {
		return nil
	}
	if strings.TrimSpace(remoteClusterKubeconfig) == "" {
		return fmt.Errorf("remote cluster kubeconfig path is empty")
	}
	return nil
}

// addSchemesForLocalControllers registers only the API schemes required by the enabled controllers.
// Must be called before creating the manager.
func addSchemesForLocalControllers(
	localScheme *runtime.Scheme,
	enableCluster, enableComputeInstance, enableTenant, enableStorage, enableNetworking, enableBareMetalInstance bool,
) {
	utilruntime.Must(clientgoscheme.AddToScheme(localScheme))
	utilruntime.Must(v1alpha1.AddToScheme(localScheme))
	if enableCluster || enableStorage {
		utilruntime.Must(hypershiftv1beta1.AddToScheme(localScheme))
	}
	if enableComputeInstance {
		utilruntime.Must(kubevirtv1.AddToScheme(localScheme))
	}
	// The ClusterOrder controller reads the worker BareMetalInstance CRs.
	if enableBareMetalInstance || enableNetworking || enableCluster {
		utilruntime.Must(bmfov1alpha1.AddToScheme(localScheme))
	}
	// +kubebuilder:scaffold:scheme
}

// addSchemesForRemoteControllers registers only the API schemes required by the enabled controllers.
// Must be called before creating the manager. Hub objects (ClusterOrders, BareMetalInstances,
// networking resources) resolve through the local scheme; infrastructure objects
// (HostedClusters, NodePools, StorageClasses, VirtualMachines) through the remote scheme.
func addSchemesForRemoteControllers(
	localScheme *runtime.Scheme,
	remoteScheme *runtime.Scheme,
	enableCluster, enableComputeInstance, enableTenant, enableStorage, enableNetworking, enableBareMetalInstance bool,
) {
	utilruntime.Must(clientgoscheme.AddToScheme(localScheme))
	utilruntime.Must(v1alpha1.AddToScheme(localScheme))
	if enableStorage {
		utilruntime.Must(hypershiftv1beta1.AddToScheme(localScheme))
	}
	// BareMetalInstance CRs are hub objects: the cleanup and feedback
	// controllers watch them on the local cluster, as the networking
	// controllers do for NetworkAttachment targets.
	if enableBareMetalInstance || enableNetworking || enableCluster {
		utilruntime.Must(bmfov1alpha1.AddToScheme(localScheme))
	}

	utilruntime.Must(clientgoscheme.AddToScheme(remoteScheme))
	// The ClusterOrder, storage and add-on controllers read HostedClusters,
	// NodePools and HostedControlPlanes on the cluster that hosts them.
	if enableCluster || enableStorage {
		utilruntime.Must(hypershiftv1beta1.AddToScheme(remoteScheme))
	}
	if enableComputeInstance {
		utilruntime.Must(kubevirtv1.AddToScheme(remoteScheme))
	}
	// +kubebuilder:scaffold:scheme
}

// newClusterFromKubeconfig creates a controller-runtime cluster from a kubeconfig file path.
// The cluster uses the given scheme for type resolution. The caller is responsible for
// starting the cluster (e.g. in a goroutine with cl.Start(ctx)) so it runs with the manager.
func newClusterFromKubeconfig(kubeconfigPath string, scheme *runtime.Scheme) (cluster.Cluster, error) {
	if strings.TrimSpace(kubeconfigPath) == "" {
		return nil, fmt.Errorf("remote cluster kubeconfig path is empty")
	}
	config, err := clientcmd.BuildConfigFromFlags("", kubeconfigPath)
	if err != nil {
		return nil, fmt.Errorf("build config from kubeconfig %q: %w", kubeconfigPath, err)
	}
	cl, err := cluster.New(config, func(o *cluster.Options) {
		o.Scheme = scheme
	})
	if err != nil {
		return nil, fmt.Errorf("create cluster from kubeconfig: %w", err)
	}
	return cl, nil
}

// createAAPProvider creates and validates AAP direct provider configuration.
func createAAPProvider(
	aapURL, aapToken, provisionTemplate, deprovisionTemplate, templatePrefix string,
	aapInsecureSkipVerify bool,
) (provisioning.ProvisioningProvider, time.Duration, error) {
	statusPollInterval := helpers.GetEnvWithDefault(envAAPStatusPollInterval, provisioning.DefaultStatusPollInterval)

	aapClient := aap.NewClient(aapURL, aapToken, aapInsecureSkipVerify)
	fulfillmentEndpoint, fulfillmentIssuerURL := fulfillmentConfigFromEnv()
	config := provisioning.ProviderConfig{
		AAPClient:                       aapClient,
		ProvisionTemplate:               provisionTemplate,
		DeprovisionTemplate:             deprovisionTemplate,
		TemplatePrefix:                  templatePrefix,
		FulfillmentEndpoint:             fulfillmentEndpoint,
		FulfillmentIssuerURL:            fulfillmentIssuerURL,
		FulfillmentCredentialsNamespace: os.Getenv(envFulfillmentCredsNS),
	}

	provider, err := provisioning.NewProvider(config)
	if err != nil {
		return nil, 0, err
	}

	setupLog.Info("using AAP direct provider",
		"url", aapURL,
		"provisionTemplate", provisionTemplate,
		"deprovisionTemplate", deprovisionTemplate,
		"templatePrefix", templatePrefix,
		"statusPollInterval", statusPollInterval,
		"insecureSkipVerify", aapInsecureSkipVerify)

	return provider, statusPollInterval, nil
}

func fulfillmentConfigFromEnv() (string, string) {
	return os.Getenv(envFulfillmentEndpoint), os.Getenv(envFulfillmentIssuerURL)
}

// createAAPProviderFromEnv creates an AAP provider by reading shared env vars
// and optional per-resource-type template overrides.
func createAAPProviderFromEnv(
	templateOverrideProvisionEnv, templateOverrideDeprovisionEnv string,
) (provisioning.ProvisioningProvider, time.Duration, error) {
	aapURL := os.Getenv(envAAPURL)
	aapToken := os.Getenv(envAAPToken)
	provisionTemplate := helpers.GetEnvWithDefault(templateOverrideProvisionEnv, os.Getenv(envAAPProvisionTemplate))
	deprovisionTemplate := helpers.GetEnvWithDefault(templateOverrideDeprovisionEnv, os.Getenv(envAAPDeprovisionTemplate))
	templatePrefix := helpers.GetEnvWithDefault(envAAPTemplatePrefix, "osac")
	aapInsecureSkipVerify := helpers.GetEnvWithDefault(envAAPInsecureSkipVerify, false)
	return createAAPProvider(
		aapURL, aapToken, provisionTemplate, deprovisionTemplate,
		templatePrefix, aapInsecureSkipVerify,
	)
}

// setupProvisioningController handles the shared flow: feedback setup, provider creation, reconciler setup.
func setupProvisioningController(
	aapProvisionTemplateEnv, aapDeprovisionTemplateEnv string,
	setupFeedback func() error,
	setupReconciler func(provisioning.ProvisioningProvider, time.Duration) error,
) error {
	if err := setupFeedback(); err != nil {
		return err
	}
	provider, statusPollInterval, err := createAAPProviderFromEnv(
		aapProvisionTemplateEnv, aapDeprovisionTemplateEnv,
	)
	if err != nil {
		return err
	}
	return setupReconciler(provider, statusPollInterval)
}

func targetClusterFromManager(mgr mcmanager.Manager) multicluster.ClusterName {
	if mgr.GetProvider() != nil {
		return remoteClusterName
	}
	return mcmanager.LocalCluster
}

// newDiscoveryIgnitionFetcher verifies Assisted Service URLs with system roots and,
// when configured, the OpenShift ingress CA used for the re-encrypt Route.
func newDiscoveryIgnitionFetcher(reader client.Reader) (baremetalworker.IgnitionFetcher, error) {
	roots, err := newIgnitionTrustRootCAs(reader)
	if err != nil {
		return nil, err
	}
	return newDiscoveryIgnitionFetcherWithRoots(roots)
}

func newIgnitionTrustRootCAs(reader client.Reader) (*x509.CertPool, error) {
	if !helpers.GetEnvWithDefault(envIgnitionTrustIngressCA, false) {
		return nil, nil
	}
	if reader == nil {
		return nil, fmt.Errorf("cannot load OpenShift ingress CA bundle without a Kubernetes reader")
	}
	var bundle corev1.ConfigMap
	key := client.ObjectKey{Name: "default-ingress-cert", Namespace: "openshift-config-managed"}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := reader.Get(ctx, key, &bundle); err != nil {
		return nil, fmt.Errorf("reading OpenShift ingress CA bundle %s: %w", key, err)
	}
	roots, err := x509.SystemCertPool()
	if err != nil {
		return nil, fmt.Errorf("loading system certificates: %w", err)
	}
	if !roots.AppendCertsFromPEM([]byte(bundle.Data["ca-bundle.crt"])) {
		return nil, fmt.Errorf("OpenShift ingress CA bundle %s has no valid certificates", key)
	}
	return roots, nil
}

// newManagementTrustRootCAs adds the OpenShift ingress CA to the system roots
// for ClusterOrder management Route probes. The bundle is optional on clusters
// that do not publish it; those probes still verify against system roots.
func newManagementTrustRootCAs(reader client.Reader) (*x509.CertPool, error) {
	roots, err := x509.SystemCertPool()
	if err != nil {
		return nil, fmt.Errorf("loading system certificates: %w", err)
	}
	if reader == nil {
		return roots, nil
	}
	var bundle corev1.ConfigMap
	key := client.ObjectKey{Name: "default-ingress-cert", Namespace: "openshift-config-managed"}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := reader.Get(ctx, key, &bundle); err != nil {
		if apierrors.IsNotFound(err) {
			return roots, nil
		}
		return nil, fmt.Errorf("reading OpenShift ingress CA bundle %s: %w", key, err)
	}
	if !roots.AppendCertsFromPEM([]byte(bundle.Data["ca-bundle.crt"])) {
		return nil, fmt.Errorf("OpenShift ingress CA bundle %s has no valid certificates", key)
	}
	return roots, nil
}

func newDiscoveryIgnitionFetcherWithRoots(roots *x509.CertPool) (baremetalworker.IgnitionFetcher, error) {
	if roots == nil {
		return baremetalworker.NewIgnitionFetcher(nil), nil
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: roots}
	return baremetalworker.NewIgnitionFetcher(&http.Client{Transport: transport}), nil
}

// setupAddOnOperatorController registers the ClusterOrder add-on operator controller.
func setupAddOnOperatorController(mgr mcmanager.Manager, maxJobHistory int) error {
	localMgr := mgr.GetLocalManager()
	aapURL := os.Getenv(envAAPURL)
	aapToken := os.Getenv(envAAPToken)
	aapInsecureSkipVerify := helpers.GetEnvWithDefault(envAAPInsecureSkipVerify, false)
	templatePrefix := helpers.GetEnvWithDefault(envAAPTemplatePrefix, "osac")
	provider, pollInterval, err := createAAPProvider(
		aapURL, aapToken,
		fmt.Sprintf("%s-install-addon-operator", templatePrefix), "", "", aapInsecureSkipVerify,
	)
	if err != nil {
		return fmt.Errorf("create add-on operator provider: %w", err)
	}

	reconciler := controller.NewAddOnOperatorReconciler(
		localMgr.GetClient(), localMgr.GetAPIReader(),
		os.Getenv(envClusterOrderNamespace), provider, pollInterval,
	)
	reconciler.MaxJobHistory = maxJobHistory
	// The HostedControlPlanes whose admin kubeconfigs feed add-on jobs are
	// infrastructure: read them from the target cluster in remote mode.
	reconciler.SetTargetCluster(mgr, targetClusterFromManager(mgr))
	if err := reconciler.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("add-on operator controller: %w", err)
	}
	return nil
}

// csiInstallEnabled reports whether the operator launches a CSI install job
// for each Ready ClusterOrder.
func csiInstallEnabled() bool {
	return helpers.GetEnvWithDefault(envCSIInstallEnabled, false)
}

// vmaasCSIDriverInstallEnabled reports whether the storage controller passes
// csi_driver_install_enabled to the Tenant storage-dispatch AAP jobs, which
// makes the osac.service.csi_driver_install role install the OSAC CSI driver
// during tenant onboarding.
func vmaasCSIDriverInstallEnabled() bool {
	return helpers.GetEnvWithDefault(envVMaaSCSIDriverInstallEnabled, false)
}

// csiInstallProvisionTemplate returns the AAP template of the CSI install job:
// OSAC_CSI_INSTALL_AAP_PROVISION_TEMPLATE, or <prefix>-install-cluster-csi.
func csiInstallProvisionTemplate() string {
	templatePrefix := helpers.GetEnvWithDefault(envAAPTemplatePrefix, "osac")
	return helpers.GetEnvWithDefault(envCSIInstallProvisionTemplate,
		fmt.Sprintf("%s-install-cluster-csi", templatePrefix))
}

// setupCSIInstallController registers the ClusterOrder CSI install controller.
// It is registered even when launches are disabled, so install jobs started
// before the flag was turned off are still cancelled on deletion.
func setupCSIInstallController(mgr mcmanager.Manager, maxJobHistory int) error {
	localMgr := mgr.GetLocalManager()
	provider, pollInterval, err := createAAPProvider(
		os.Getenv(envAAPURL), os.Getenv(envAAPToken),
		csiInstallProvisionTemplate(), "", "",
		helpers.GetEnvWithDefault(envAAPInsecureSkipVerify, false),
	)
	if err != nil {
		return fmt.Errorf("create CSI install provider: %w", err)
	}

	reconciler := controller.NewCSIInstallReconciler(
		localMgr.GetClient(), localMgr.GetAPIReader(),
		os.Getenv(envClusterOrderNamespace), provider, pollInterval,
		csiInstallEnabled(),
	)
	reconciler.MaxJobHistory = maxJobHistory
	if err := reconciler.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("CSI install controller: %w", err)
	}
	return nil
}

// infrastructureCAReader returns the reader for the OpenShift ingress CA
// bundle: the remote cluster in remote mode, whose Routes terminate there,
// and the local cluster otherwise.
func infrastructureCAReader(localMgr ctrl.Manager, remoteCluster cluster.Cluster) client.Reader {
	if remoteCluster != nil {
		return remoteCluster.GetAPIReader()
	}
	return localMgr.GetAPIReader()
}

// setupClusterControllers registers the ClusterOrder, add-on operator and CSI install
// controllers and, when grpcConn is set, the cluster Feedback controller.
func setupClusterControllers(
	mgr mcmanager.Manager, grpcConn grpc.ClientConnInterface,
	maxJobHistory int, engine *networktask.Engine, remoteCluster cluster.Cluster,
) error {
	localMgr := mgr.GetLocalManager()
	targetCluster := targetClusterFromManager(mgr)

	// BareMetalWorkerReconciler watches the same ClusterOrders and manages bare-metal worker
	// provisioning (currently: ensure the cluster InfraEnv + fetch discovery ignition).
	var bmwFulfillment baremetalworker.FulfillmentClient
	if grpcConn != nil {
		bmwFulfillment = baremetalworker.NewFulfillmentClientFromConn(grpcConn)
	}
	// The ignition and management probes verify endpoints published by the
	// infrastructure: their CA bundle is the infrastructure cluster's ingress
	// CA, read here once at startup.
	caReader := infrastructureCAReader(localMgr, remoteCluster)
	ignitionRoots, err := newIgnitionTrustRootCAs(caReader)
	if err != nil {
		return err
	}
	managementRoots := ignitionRoots
	if managementRoots == nil {
		managementRoots, err = newManagementTrustRootCAs(caReader)
		if err != nil {
			return err
		}
	}
	ignitionFetcher, err := newDiscoveryIgnitionFetcherWithRoots(ignitionRoots)
	if err != nil {
		return err
	}
	baremetalworkerReconciler := baremetalworker.NewReconciler(
		localMgr.GetClient(), localMgr.GetAPIReader(), localMgr.GetScheme(),
		bmwFulfillment,
		ignitionFetcher,
		localMgr.GetEventRecorder("baremetalworker"),
		os.Getenv(envClusterOrderNamespace),
	)
	baremetalworkerReconciler.NetworkingProvisioningEnabled = networkingProvisioningEnabled()
	baremetalworkerReconciler.AgentRegistrationTimeout = agentRegistrationTimeoutFromEnv()
	// The MAC-driven worker NMStateConfig producer is not part of this change
	// yet; keep the approval gate off until it ships.
	baremetalworkerReconciler.SetWorkerNetworkConfigGate(false)
	baremetalworkerReconciler.SetNetworkingNamespace(os.Getenv(envNetworkingNamespace))
	// ClusterOrders stay local; the InfraEnv, its pull secret, the Agents and
	// the NodePools are managed on the target cluster.
	baremetalworkerReconciler.SetTargetCluster(mgr, targetCluster)
	if grpcConn != nil {
		baremetalworkerReconciler.SetSecretsClient(privatev1.NewSecretsClient(grpcConn))
	}
	if err := baremetalworkerReconciler.SetupWithManager(mgr); err != nil {
		return err
	}

	if err := setupProvisioningController(
		envClusterAAPProvisionTemplate, envClusterAAPDeprovisionTemplate,
		func() error {
			if grpcConn == nil {
				return nil
			}
			feedbackConfig := controller.FeedbackReconcilerConfig{
				ClusterOrderNamespace: os.Getenv(envClusterOrderNamespace),
				UpgradeTimeouts:       clusterUpgradeTimeoutsFromEnv(),
			}
			// HostedClusters and NodePools are infrastructure: read them
			// from the target cluster in remote mode.
			if remoteCluster != nil {
				feedbackConfig.InfrastructureClient = remoteCluster.GetClient()
			}
			return controller.NewFeedbackReconciler(
				localMgr.GetClient(), grpcConn, feedbackConfig,
			).SetupWithManager(mgr)
		},
		func(provider provisioning.ProvisioningProvider, pollInterval time.Duration) error {
			reconciler := controller.NewClusterOrderReconciler(
				localMgr.GetClient(), localMgr.GetAPIReader(), localMgr.GetScheme(),
				os.Getenv(envClusterOrderNamespace),
				os.Getenv(envNetworkingNamespace),
				provider, pollInterval, maxJobHistory,
			)
			reconciler.NetworkingProvisioningEnabled = networkingProvisioningEnabled()
			reconciler.MarkerAwareEndpointDNS = markerAwareEndpointDNS()
			reconciler.ManagementRootCAs = managementRoots
			reconciler.Engine = engine
			reconciler.StallThresholds = clusterOrderStallThresholdsFromEnv()
			reconciler.Recorder = localMgr.GetEventRecorder(controller.ClusterOrderControllerName)
			// The cluster namespace, its objects and the HyperShift objects
			// are managed on the target cluster.
			reconciler.SetTargetCluster(mgr, targetCluster)
			if grpcConn != nil {
				reconciler.ClustersClient = privatev1.NewClustersClient(grpcConn)
				reconciler.ExternalIPAttachmentsClient = privatev1.NewExternalIPAttachmentsClient(grpcConn)
				reconciler.SecretsClient = privatev1.NewSecretsClient(grpcConn)
			}
			if err := reconciler.SetupWithManager(mgr); err != nil {
				return err
			}
			return nil
		},
	); err != nil {
		return err
	}
	if err := setupAddOnOperatorController(mgr, maxJobHistory); err != nil {
		return err
	}
	return setupCSIInstallController(mgr, maxJobHistory)
}

func clusterOrderStallThresholdsFromEnv() controller.ClusterOrderStallThresholds {
	thresholds := controller.DefaultClusterOrderStallThresholds()
	thresholds.PreparingInfrastructure = helpers.GetEnvWithDefault(
		envClusterPreparingInfrastructureStallThreshold,
		thresholds.PreparingInfrastructure,
		func(value time.Duration) bool { return value > 0 },
	)
	thresholds.ControlPlaneStarting = helpers.GetEnvWithDefault(
		envClusterControlPlaneStartingStallThreshold,
		thresholds.ControlPlaneStarting,
		func(value time.Duration) bool { return value > 0 },
	)
	thresholds.WorkersJoining = helpers.GetEnvWithDefault(
		envClusterWorkersJoiningStallThreshold,
		thresholds.WorkersJoining,
		func(value time.Duration) bool { return value > 0 },
	)

	rawOverrides := os.Getenv(envClusterWorkersJoiningStallThresholdOverrides)
	if rawOverrides == "" {
		return thresholds
	}
	var encodedOverrides map[string]string
	if err := json.Unmarshal([]byte(rawOverrides), &encodedOverrides); err != nil {
		setupLog.Error(err, "invalid worker-join stall threshold overrides; ignoring",
			"envVar", envClusterWorkersJoiningStallThresholdOverrides)
		return thresholds
	}
	for instanceType, encodedDuration := range encodedOverrides {
		duration, err := time.ParseDuration(encodedDuration)
		if err != nil || duration <= 0 {
			setupLog.Info("invalid worker-join stall threshold override; ignoring",
				"instanceType", instanceType, "value", encodedDuration)
			continue
		}
		thresholds.WorkersJoiningByInstanceType[instanceType] = duration
	}
	return thresholds
}

// agentRegistrationTimeoutFromEnv reads the bare-metal agent registration
// window override from OSAC_CLUSTER_WORKERS_AGENT_REGISTRATION_TIMEOUT.
// Non-positive or unparsable values keep the built-in 45m default.
func agentRegistrationTimeoutFromEnv() time.Duration {
	return helpers.GetEnvWithDefault(envClusterWorkersAgentRegistrationTimeout,
		baremetalworker.DefaultAgentRegistrationTimeout,
		func(value time.Duration) bool { return value > 0 })
}

// clusterUpgradeTimeoutsFromEnv reads positive upgrade timeout overrides from
// the environment and retains deployment defaults for invalid values.
func clusterUpgradeTimeoutsFromEnv() controller.ClusterUpgradeTimeouts {
	timeouts := controller.DefaultClusterUpgradeTimeouts()
	positive := func(value time.Duration) bool { return value > 0 }
	timeouts.Pending = helpers.GetEnvWithDefault(envClusterUpgradePendingTimeout, timeouts.Pending, positive)
	timeouts.ControlPlane = helpers.GetEnvWithDefault(
		envClusterUpgradeControlPlaneTimeout, timeouts.ControlPlane, positive,
	)
	timeouts.NodePoolPerNode = helpers.GetEnvWithDefault(
		envClusterUpgradeNodePoolPerNodeTimeout, timeouts.NodePoolPerNode, positive,
	)
	return timeouts
}

// setupComputeInstanceControllers registers the ComputeInstance controller and, when grpcConn is set,
// the ComputeInstance Feedback controller.
func setupComputeInstanceControllers(
	mgr mcmanager.Manager,
	grpcConn grpc.ClientConnInterface,
	engine *networktask.Engine,
) error {
	localMgr := mgr.GetLocalManager()
	computeInstanceNamespace := os.Getenv(envComputeInstanceNamespace)
	tenantNamespace := os.Getenv(envTenantNamespace)
	networkingNamespace := os.Getenv(envNetworkingNamespace)
	targetCluster := targetClusterFromManager(mgr)
	templatePrefix := helpers.GetEnvWithDefault(envAAPTemplatePrefix, "osac")
	provisionTemplate := helpers.GetEnvWithDefault(envAAPProvisionTemplate, templatePrefix+"-create-compute-instance")
	deprovisionTemplate := helpers.GetEnvWithDefault(envAAPDeprovisionTemplate, templatePrefix+"-delete-compute-instance")
	statusPollInterval := helpers.GetEnvWithDefault(envAAPStatusPollInterval, provisioning.DefaultStatusPollInterval)
	if grpcConn != nil {
		if err := (controller.NewComputeInstanceFeedbackReconciler(
			localMgr.GetClient(),
			grpcConn,
			computeInstanceNamespace,
		)).SetupWithManager(mgr); err != nil {
			return fmt.Errorf("computeinstance feedback controller: %w", err)
		}
	}
	ciReconciler := controller.NewComputeInstanceReconciler(
		mgr,
		computeInstanceNamespace,
		tenantNamespace,
		networkingNamespace,
		engine,
		provisionTemplate,
		deprovisionTemplate,
		statusPollInterval,
		targetCluster,
	)
	if grpcConn != nil {
		ciReconciler.TiersClient = privatev1.NewStorageTiersClient(grpcConn)
		ciReconciler.BackendsClient = privatev1.NewStorageBackendsClient(grpcConn)
		ciReconciler.SecretsClient = privatev1.NewSecretsClient(grpcConn)
	}
	if err := ciReconciler.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("computeinstance controller: %w", err)
	}
	return nil
}

// setupTenantController registers the Tenant lifecycle and feedback controllers.
func setupTenantController(mgr mcmanager.Manager, grpcConn grpc.ClientConnInterface) error {
	tenantNamespace := os.Getenv(envTenantNamespace)

	if err := (controller.NewTenantReconciler(
		mgr,
		tenantNamespace,
		targetClusterFromManager(mgr),
	)).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("tenant controller: %w", err)
	}
	if grpcConn != nil {
		if err := controller.NewTenantFeedbackReconciler(
			mgr.GetLocalManager().GetClient(),
			grpcConn,
			tenantNamespace,
		).SetupWithManager(mgr); err != nil {
			return fmt.Errorf("tenant feedback controller: %w", err)
		}
	}
	return nil
}

// setupStorageController registers the OSAC Storage Controller with two AAP
// provider instances (backend and cluster-storage). When grpcConn is non-nil,
// the controller queries the Backend API to determine whether a storage backend
// is registered before entering the AAP provisioning path, and wires the Tier
// and Backend API clients used to validate and pass through storage tier
// definitions.
func setupStorageController(mgr mcmanager.Manager, grpcConn grpc.ClientConnInterface, maxJobHistory int) error {
	targetCluster := targetClusterFromManager(mgr)
	tenantNamespace := os.Getenv(envTenantNamespace)

	var backendProvider provisioning.ProvisioningProvider
	var clusterStorageProvider provisioning.ProvisioningProvider
	var pollInterval time.Duration

	aapURL := os.Getenv(envAAPURL)
	aapToken := os.Getenv(envAAPToken)
	if aapURL != "" && aapToken != "" {
		aapInsecureSkipVerify := helpers.GetEnvWithDefault(envAAPInsecureSkipVerify, false)

		backendProvisionTemplate := helpers.GetEnvWithDefault(
			envStorageBackendProvisionTemplate, "osac-create-tenant-storage-backend")
		backendDeprovisionTemplate := helpers.GetEnvWithDefault(
			envStorageBackendDeprovisionTemplate, "osac-delete-tenant-storage-backend")
		clusterStorageProvisionTemplate := helpers.GetEnvWithDefault(
			envClusterStorageProvisionTemplate, "osac-create-tenant-cluster-storage")
		clusterStorageDeprovisionTemplate := helpers.GetEnvWithDefault(
			envClusterStorageDeprovisionTemplate, "osac-delete-tenant-cluster-storage")

		var err error
		backendProvider, pollInterval, err = createAAPProvider(
			aapURL, aapToken, backendProvisionTemplate, backendDeprovisionTemplate,
			"", aapInsecureSkipVerify,
		)
		if err != nil {
			return fmt.Errorf("storage backend provider: %w", err)
		}

		clusterStorageProvider, _, err = createAAPProvider(
			aapURL, aapToken, clusterStorageProvisionTemplate, clusterStorageDeprovisionTemplate,
			"", aapInsecureSkipVerify,
		)
		if err != nil {
			return fmt.Errorf("cluster storage provider: %w", err)
		}

		setupLog.Info("storage provisioning configured",
			"backendProvision", backendProvisionTemplate,
			"backendDeprovision", backendDeprovisionTemplate,
			"clusterStorageProvision", clusterStorageProvisionTemplate,
			"clusterStorageDeprovision", clusterStorageDeprovisionTemplate)
	}

	reconciler := controller.NewStorageReconciler(
		mgr,
		tenantNamespace,
		targetCluster,
		backendProvider,
		clusterStorageProvider,
		pollInterval,
		maxJobHistory,
	)
	reconciler.CSIInstallEnabled = csiInstallEnabled()
	reconciler.VMaaSCSIDriverInstallEnabled = vmaasCSIDriverInstallEnabled()
	if grpcConn != nil {
		reconciler.BackendsClient = privatev1.NewStorageBackendsClient(grpcConn)
		reconciler.TiersClient = privatev1.NewStorageTiersClient(grpcConn)
		secretsClient := privatev1.NewSecretsClient(grpcConn)
		reconciler.SecretsClient = secretsClient
		reconciler.VASTNFSSecretsClient = secretsClient
	}
	if err := reconciler.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("storage controller: %w", err)
	}
	return nil
}

func setupWorkloadClusterControllers(mgr mcmanager.Manager, grpcConn grpc.ClientConnInterface) error {
	if grpcConn == nil {
		return nil
	}
	namespace := os.Getenv(envWorkloadClusterNamespace)
	if namespace == "" {
		setupLog.Info("skipping WorkloadCluster controllers because OSAC_WORKLOAD_CLUSTER_NAMESPACE is unset")
		return nil
	}
	client := mgr.GetLocalManager().GetClient()
	if err := controller.NewWorkloadClusterReconciler(client, grpcConn, namespace).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("WorkloadCluster controller: %w", err)
	}
	feedback := controller.NewWorkloadClusterFeedbackReconciler(client, grpcConn, namespace)
	if err := feedback.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("WorkloadCluster feedback controller: %w", err)
	}
	return nil
}

// setupControllers registers all enabled controllers with the manager.
func setupControllers(
	mgr mcmanager.Manager, grpcConn grpc.ClientConnInterface,
	flags *controllerFlags, maxJobHistory int, fulfillmentTrustSourceName string,
	remoteCluster cluster.Cluster,
) error {
	if err := setupWorkloadClusterControllers(mgr, grpcConn); err != nil {
		return err
	}
	// Runs sharing one cluster have same-named tenants; the run id keeps their StorageClasses apart.
	controller.SetStorageInstanceID(os.Getenv(envOSACInstanceID))

	if flags.Cluster || flags.ComputeInstance || flags.BareMetalInstance {
		if err := controller.RegisterAutoExternalIPAttachmentOwnerIndex(mgr.GetLocalManager().GetFieldIndexer()); err != nil {
			return fmt.Errorf("register ExternalIPAttachment owner index: %w", err)
		}
	}
	// One network task engine is shared by every controller that runs networking
	// tasks: its in-memory clocks, backoff counters and locks are operator-wide.
	var engine *networktask.Engine
	if flags.Cluster || flags.ComputeInstance || flags.Networking {
		engine = newNetworkTaskEngine(mgr.GetLocalManager())
		setupLog.Info("network task engine ready", "provisioningEnabled", engine.ProvisioningEnabled())
	}
	if flags.Cluster {
		if err := setupClusterControllers(mgr, grpcConn, maxJobHistory, engine, remoteCluster); err != nil {
			return fmt.Errorf("cluster controllers: %w", err)
		}
		if helpers.GetEnvWithDefault(envEnableFulfillmentTrust, false) {
			local := mgr.GetLocalManager()
			namespace := os.Getenv(envClusterOrderNamespace)
			if namespace == "" {
				return fmt.Errorf("fulfillment trust requires a ClusterOrder namespace")
			}
			tenantNamespace := os.Getenv(envFulfillmentTrustTenantNamespace)
			if tenantNamespace == "" {
				return fmt.Errorf("fulfillment trust requires a tenant namespace")
			}
			reconciler := &controller.FulfillmentTrustReconciler{
				Client: local.GetClient(), APIReader: local.GetAPIReader(), Enabled: true,
				ClusterOrderNamespace: namespace, SourceNamespace: namespace,
				SourceName:      fulfillmentTrustSourceName,
				TenantNamespace: tenantNamespace,
				Targets: &controller.HostedClusterTrustTargetResolver{
					Kubeconfigs: &controller.HostedClusterKubeconfigResolver{Management: local.GetAPIReader()},
					Namespace:   tenantNamespace,
				},
			}
			if err := reconciler.SetupWithManager(mgr); err != nil {
				return fmt.Errorf("fulfillment trust controller: %w", err)
			}
		}
	}
	if flags.ComputeInstance {
		if err := setupComputeInstanceControllers(mgr, grpcConn, engine); err != nil {
			return fmt.Errorf("computeinstance controllers: %w", err)
		}
	}
	if flags.Tenant {
		if err := setupTenantController(mgr, grpcConn); err != nil {
			return fmt.Errorf("tenant controller: %w", err)
		}
	}
	if flags.Storage {
		if err := setupStorageController(mgr, grpcConn, maxJobHistory); err != nil {
			return fmt.Errorf("storage controller: %w", err)
		}
	}
	if flags.Volume {
		if err := setupVolumeControllers(mgr, grpcConn); err != nil {
			return fmt.Errorf("volume controllers: %w", err)
		}
	}
	if flags.Networking {
		if err := setupNetworkingControllers(mgr, grpcConn, engine); err != nil {
			return fmt.Errorf("networking controllers: %w", err)
		}
	}
	if flags.BareMetalInstance {
		if err := setupBareMetalInstanceControllers(mgr, grpcConn); err != nil {
			return fmt.Errorf("baremetalinstance controllers: %w", err)
		}
	}
	return nil
}

// setupVolumeControllers registers the Volume resource controller and, when
// grpcConn is set, the Volume feedback controller. Vendor implementations are
// selected by the provider-keyed registry built from OSAC_VENDOR_CONTROLLERS.
func setupVolumeControllers(mgr mcmanager.Manager, grpcConn grpc.ClientConnInterface) error {
	localMgr := mgr.GetLocalManager()
	volumeNamespace := os.Getenv(envVolumeNamespace)

	if grpcConn != nil {
		if err := controller.NewVolumeFeedbackReconciler(
			localMgr.GetClient(),
			grpcConn,
			volumeNamespace,
		).SetupWithManager(mgr); err != nil {
			return fmt.Errorf("volume feedback controller: %w", err)
		}
	}

	// Construct the provider registry from OSAC_VENDOR_CONTROLLERS. A missing or
	// invalid configuration is deliberately NOT fatal: an unconfigured or
	// misconfigured vendor backend can never take down the operator or the other
	// controllers. When one provider fails to initialize, keep any providers
	// that initialized successfully available.
	var provisioners controller.VendorProvisionerRegistry
	endpoints, err := parseVendorControllers(os.Getenv(envVendorControllers))
	switch {
	case err != nil:
		setupLog.Error(err, "invalid vendor controller config; volume provisioning disabled",
			"env", envVendorControllers)
	case len(endpoints) == 0:
		setupLog.Info("no vendor controllers configured; volume provisioning disabled",
			"env", envVendorControllers)
	default:
		configNamespace := os.Getenv(envStorageConfigNamespace)
		if configNamespace == "" {
			configNamespace = defaultStorageConfigNamespace
		}
		var perr error
		provisioners, perr = newVendorProvisionerRegistry(
			localMgr.GetAPIReader(), localMgr.GetClient(), configNamespace, endpoints, os.Getenv(envVendorCSICAFile),
		)
		if perr != nil {
			setupLog.Error(perr, "vendor provisioner registry init failed; some configured providers may be unavailable")
		}
	}

	reconciler := controller.NewVolumeReconciler(
		mgr,
		volumeNamespace,
		provisioners,
	)
	if grpcConn != nil {
		reconciler.TiersClient = privatev1.NewStorageTiersClient(grpcConn)
		reconciler.BackendsClient = privatev1.NewStorageBackendsClient(grpcConn)
		reconciler.SecretsClient = privatev1.NewSecretsClient(grpcConn)
	}
	if err := reconciler.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("volume controller: %w", err)
	}
	return nil
}

// newVendorProvisionerRegistry constructs the provider implementations known
// to this operator. Configured provider/protocol routes are normalized to
// their provider key so Lookup can select a provider provisioner. Unsupported
// providers retain a nil entry and report ProviderNotImplementedError instead
// of leaving volumes stuck in Progressing.
func newVendorProvisionerRegistry(
	reader client.Reader,
	writer client.Client,
	configNamespace string,
	endpoints map[string]string,
	vendorCSICAFile string,
) (controller.VendorProvisionerRegistry, error) {
	registry := make(controller.VendorProvisionerRegistry)

	// Seed every configured provider as a nil entry so that Lookup returns
	// ProviderNotImplementedError for unsupported providers instead of
	// silently treating the registry as empty (→ VolumePhaseFailed, not
	// Progressing).
	for key := range endpoints {
		provider := key
		if providerName, _, protocolScoped := strings.Cut(key, "/"); protocolScoped {
			provider = providerName
		}
		registry[provider] = nil
	}
	if _, ok := endpoints["lvms"]; ok {
		// LVMS is in-cluster and uses Kubernetes resources directly; the
		// configured endpoint value is only an enablement marker. Reads use the
		// uncached API reader to avoid a second cache racing the metadata-only watch.
		registry["lvms"] = controller.NewLvmsVendorProvisioner(writer, reader)
	}

	if _, ok := endpoints["pure"]; ok {
		// Pure FlashBlade uses per-tenant Portworx controllers.
		// The configured endpoint value is only an enablement marker; actual
		// endpoints are read from each tenant's hub Secret at provision time.
		provisioner, err := controller.NewPureVendorProvisioner(reader, configNamespace)
		if err != nil {
			return registry, err
		}
		registry["pure"] = provisioner
	}

	vastEndpoints := vastVendorControllerEndpoints(endpoints)
	if len(vastEndpoints) == 0 {
		return registry, nil
	}

	provisioner, err := controller.NewVastVendorProvisioner(
		reader,
		configNamespace,
		vastEndpoints,
		vendorCSICAFile,
	)
	if err != nil {
		return registry, err
	}
	registry["vast"] = provisioner

	return registry, nil
}

func vastVendorControllerEndpoints(endpoints map[string]string) map[string]string {
	result := make(map[string]string, 3)
	for _, key := range []string{"vast", "vast/block", "vast/nfs"} {
		if endpoint, ok := endpoints[key]; ok {
			result[key] = endpoint
		}
	}
	return result
}

// parseVendorControllers accepts provider=endpoint and
// provider/protocol=endpoint pairs, then returns a route-to-endpoint map. The
// in-cluster LVMS provider uses "lvms=none" as an enablement marker. Empty
// input disables volume provisioning.
func parseVendorControllers(s string) (map[string]string, error) {
	result := make(map[string]string)
	if s == "" {
		return result, nil
	}
	for pair := range strings.SplitSeq(s, ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		parts := strings.SplitN(pair, "=", 2)
		if len(parts) != 2 {
			return nil, fmt.Errorf("invalid pair %q: expected format backend=endpoint", pair)
		}
		backend := strings.TrimSpace(parts[0])
		endpoint := strings.TrimSpace(parts[1])
		if backend == "" || endpoint == "" {
			return nil, fmt.Errorf("invalid pair %q: backend and endpoint must not be empty", pair)
		}
		result[backend] = endpoint
	}
	return result, nil
}

// networkingProvisioningEnabled reads global.networking.provisioningEnabled
// (OSAC_PROVISIONING_ENABLED, default true). When false no
// networking job runs (Unified design, Provider networking control).
func networkingProvisioningEnabled() bool {
	return helpers.GetEnvWithDefault(envNetworkingProvisioningEnabled, true)
}

// markerAwareEndpointDNS reads global.networking.markerAwareEndpointDNS
// (OSAC_MARKER_AWARE_ENDPOINT_DNS, default false). New endpoints then
// claim a generation through the persisted BIND identity contract
// instead of the legacy publication: under the RFC 2136 backend the
// marker-aware jobs are the only calls the AAP driver accepts
// (OSAC-8246/8247, design OSAC-2281).
func markerAwareEndpointDNS() bool {
	return helpers.GetEnvWithDefault(envMarkerAwareEndpointDNS, false)
}

// newNetworkTaskEngine creates the network task engine shared by the
// networking, ClusterOrder and ComputeInstance controllers (network manager
// contract §4.3-§4.7).
func newNetworkTaskEngine(localMgr ctrl.Manager) *networktask.Engine {
	aapClient := aap.NewClient(
		os.Getenv(envAAPURL),
		os.Getenv(envAAPToken),
		helpers.GetEnvWithDefault(envAAPInsecureSkipVerify, false),
	)
	return networktask.New(localMgr.GetClient(), localMgr.GetAPIReader(), aapClient, networktask.Config{
		TemplatePrefix:      helpers.GetEnvWithDefault(envAAPTemplatePrefix, "osac"),
		Organization:        helpers.GetEnvWithDefault(envAAPOrganization, "osac"),
		ProvisioningEnabled: networkingProvisioningEnabled(),
		PollInterval:        helpers.GetEnvWithDefault(envAAPStatusPollInterval, provisioning.DefaultStatusPollInterval),
	})
}

// setupNetworkingControllers registers the NetworkClass controllers, the
// networking resource controllers, which run on the shared network task
// engine, and the networking feedback controllers.
func setupNetworkingControllers(
	mgr mcmanager.Manager,
	grpcConn grpc.ClientConnInterface,
	engine *networktask.Engine,
) error {
	localMgr := mgr.GetLocalManager()
	networkingNamespace := os.Getenv(envNetworkingNamespace)

	if err := (&controller.NetworkClassReconciler{
		Client:                localMgr.GetClient(),
		APIReader:             localMgr.GetAPIReader(),
		NetworkingNamespace:   networkingNamespace,
		RegistrationNamespace: networkingNamespace,
		ProvisioningEnabled:   networkingProvisioningEnabled(),
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("networkclass controller: %w", err)
	}

	hubClient := localMgr.GetClient()
	c, e, ns := hubClient, engine, networkingNamespace
	fabricDomain := &controller.FabricDomainReconciler{Client: c, Engine: e, NetworkingNamespace: ns,
		Recorder: localMgr.GetEventRecorder("fabricdomain-controller")}
	resources := map[string]interface {
		SetupWithManager(mcmanager.Manager) error
	}{
		"virtualnetwork":       &controller.VirtualNetworkReconciler{Client: c, Engine: e, NetworkingNamespace: ns},
		"subnet":               &controller.SubnetReconciler{Client: c, Engine: e, NetworkingNamespace: ns},
		"securitygroup":        &controller.SecurityGroupReconciler{Client: c, Engine: e, NetworkingNamespace: ns},
		"externalippool":       &controller.ExternalIPPoolReconciler{Client: c, Engine: e, NetworkingNamespace: ns},
		"externalip":           &controller.ExternalIPReconciler{Client: c, Engine: e, NetworkingNamespace: ns},
		"externalipattachment": &controller.ExternalIPAttachmentReconciler{Client: c, Engine: e, NetworkingNamespace: ns},
		"natgateway":           &controller.NATGatewayReconciler{Client: c, Engine: e, NetworkingNamespace: ns},
		"fabricdomain":         fabricDomain,
		"networkattachment":    &controller.NetworkAttachmentReconciler{Client: c, Engine: e, NetworkingNamespace: ns},
	}
	for name, reconciler := range resources {
		if err := reconciler.SetupWithManager(mgr); err != nil {
			return fmt.Errorf("%s controller: %w", name, err)
		}
	}

	if grpcConn == nil {
		return nil
	}
	feedbacks := map[string]interface {
		SetupWithManager(mcmanager.Manager) error
	}{
		"networkclass":         controller.NewNetworkClassFeedbackReconciler(hubClient, grpcConn, networkingNamespace),
		"virtualnetwork":       controller.NewVirtualNetworkFeedbackReconciler(hubClient, grpcConn, networkingNamespace),
		"subnet":               controller.NewSubnetFeedbackReconciler(hubClient, grpcConn, networkingNamespace),
		"securitygroup":        controller.NewSecurityGroupFeedbackReconciler(hubClient, grpcConn, networkingNamespace),
		"externalippool":       controller.NewExternalIPPoolFeedbackReconciler(hubClient, grpcConn, networkingNamespace),
		"externalip":           controller.NewExternalIPFeedbackReconciler(hubClient, grpcConn, networkingNamespace),
		"externalipattachment": controller.NewExternalIPAttachmentFeedbackReconciler(hubClient, grpcConn, ns),
		"natgateway":           controller.NewNATGatewayFeedbackReconciler(hubClient, grpcConn, networkingNamespace),
		"fabricdomain":         controller.NewFabricDomainFeedbackReconciler(hubClient, grpcConn, networkingNamespace),
	}
	for name, reconciler := range feedbacks {
		if err := reconciler.SetupWithManager(mgr); err != nil {
			return fmt.Errorf("%s feedback controller: %w", name, err)
		}
	}
	return nil
}

// setupBareMetalInstanceControllers registers BareMetalInstance controllers.
func setupBareMetalInstanceControllers(
	mgr mcmanager.Manager,
	grpcConn grpc.ClientConnInterface,
) error {
	localMgr := mgr.GetLocalManager()
	bareMetalInstanceNamespace := os.Getenv(envBareMetalInstanceNamespace)
	if bareMetalInstanceNamespace == "" {
		bareMetalInstanceNamespace = controller.DefaultBareMetalInstanceNamespace
	}
	reconciler := controller.NewBareMetalInstanceCleanupReconciler(
		localMgr.GetClient(), bareMetalInstanceNamespace, os.Getenv(envNetworkingNamespace),
	)
	reconciler.NetworkingProvisioningEnabled = networkingProvisioningEnabled()
	if grpcConn != nil {
		reconciler.BareMetalInstancesClient = privatev1.NewBareMetalInstancesClient(grpcConn)
		reconciler.ExternalIPAttachmentsClient = privatev1.NewExternalIPAttachmentsClient(grpcConn)
	}
	if err := reconciler.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("baremetalinstance cleanup controller: %w", err)
	}

	if grpcConn != nil {
		if err := (controller.NewBareMetalInstanceFeedbackReconciler(
			localMgr.GetClient(),
			grpcConn,
			bareMetalInstanceNamespace,
		)).SetupWithManager(mgr); err != nil {
			return fmt.Errorf("baremetalinstance feedback controller: %w", err)
		}
	}
	return nil
}

// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch
// +kubebuilder:rbac:urls=/metrics,verbs=get

func main() { //nolint:gocyclo // Startup orchestrates many optional controllers.
	var err error

	var metricsAddr string
	var enableLeaderElection bool
	var probeAddr string
	var secureMetrics bool
	var enableHTTP2 bool
	var grpcPlaintext bool
	var grpcInsecure bool
	var fulfillmentCAFile string
	var fulfillmentServerAddress string
	var remoteClusterKubeconfig string
	var tlsOpts []func(*tls.Config)
	flag.StringVar(&metricsAddr, "metrics-bind-address", "0", "The address the metrics endpoint binds to. "+
		"Use :8443 for HTTPS or :8080 for HTTP, or leave as 0 to disable the metrics service.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.BoolVar(&enableLeaderElection, "leader-elect", false,
		"Enable leader election for controller manager. "+
			"Enabling this will ensure there is only one active controller manager.")
	flag.BoolVar(&secureMetrics, "metrics-secure", true,
		"If set, the metrics endpoint is served securely via HTTPS. Use --metrics-secure=false to use HTTP instead.")
	flag.BoolVar(&enableHTTP2, "enable-http2", false,
		"If set, HTTP/2 will be enabled for the metrics and webhook servers")
	flag.BoolVar(&grpcPlaintext,
		"grpc-plaintext",
		false,
		"Enable gRPC without TLS.",
	)
	flag.BoolVar(
		&grpcInsecure,
		"grpc-insecure",
		false,
		"Enable insecure gRPC, without checking the server TLS certificates.",
	)
	flag.StringVar(
		&fulfillmentServerAddress,
		"fulfillment-server-address",
		os.Getenv("OSAC_FULFILLMENT_SERVER_ADDRESS"),
		"Address of the fulfillment server.",
	)
	flag.StringVar(&fulfillmentCAFile, "fulfillment-ca-file", "", "Management CA bundle for verified fulfillment TLS.")
	flag.StringVar(
		&remoteClusterKubeconfig,
		"remote-cluster-kubeconfig",
		os.Getenv(envRemoteClusterKubeconfig),
		"Path to the kubeconfig for the remote cluster hosting the infrastructure objects.",
	)

	// Controller enable flags. Defaults from env; if none are set (flag or env), all controllers are enabled.
	ctrlFlags := registerControllerFlags()
	opts := zap.Options{
		Development: true,
	}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()
	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))

	ctrlFlags.enableAllIfNoneSet()

	if err := ctrlFlags.validate(); err != nil {
		setupLog.Error(err, "invalid controller flag combination")
		os.Exit(1)
	}

	// Network managers run on the hub, so VMs must too: a remote cluster for
	// ComputeInstances works only with provider networking disabled. A run
	// without the ComputeInstance controller (a CaaS-only run) drives no
	// VMs, so the remote cluster and provider networking coexist: the
	// endpoint DNS jobs are manager-free and the Fabric Manager state is
	// CRDs on the hub (OSAC-8246/8247, design OSAC-2281).
	if remoteClusterKubeconfig != "" && networkingProvisioningEnabled() && ctrlFlags.ComputeInstance {
		setupLog.Error(nil, "remote cluster kubeconfig is not supported with provider networking "+
			"enabled and the ComputeInstance controller on; set global.networking.provisioningEnabled=false, "+
			"disable the ComputeInstance controller (global.services.vmaas.enabled=false), or remove the remote cluster")
		os.Exit(1)
	}

	// The fulfillment trust reconciler reads HostedControlPlane kubeconfigs on
	// the cluster it runs against; it has no remote-cluster wiring.
	if remoteClusterKubeconfig != "" && helpers.GetEnvWithDefault(envEnableFulfillmentTrust, false) {
		setupLog.Error(nil, "remote cluster kubeconfig is not supported with the fulfillment trust "+
			"reconciler enabled; set global.fulfillmentTrust.enabled=false or remove the remote cluster")
		os.Exit(1)
	}

	if err := ctrlFlags.validateRemoteCluster(remoteClusterKubeconfig); err != nil {
		setupLog.Error(err, err.Error())
		os.Exit(1)
	}

	// if the enable-http2 flag is false (the default), http/2 should be disabled
	// due to its vulnerabilities. More specifically, disabling http/2 will
	// prevent from being vulnerable to the HTTP/2 Stream Cancellation and
	// Rapid Reset CVEs. For more information see:
	// - https://github.com/advisories/GHSA-qppj-fm5r-hxr3
	// - https://github.com/advisories/GHSA-4374-p667-p6c8
	disableHTTP2 := func(c *tls.Config) {
		setupLog.Info("disabling http/2")
		c.NextProtos = []string{"http/1.1"}
	}

	if !enableHTTP2 {
		tlsOpts = append(tlsOpts, disableHTTP2)
	}

	webhookServer := webhook.NewServer(webhook.Options{
		TLSOpts: tlsOpts,
	})

	// Metrics endpoint is enabled in 'config/default/kustomization.yaml'. The Metrics options configure the server.
	// More info:
	// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.19.0/pkg/metrics/server
	// - https://book.kubebuilder.io/reference/metrics.html
	metricsServerOptions := metricsserver.Options{
		BindAddress:   metricsAddr,
		SecureServing: secureMetrics,
		// TODO(user): TLSOpts is used to allow configuring the TLS config used for the server. If certificates are
		// not provided, self-signed certificates will be generated by default. This option is not recommended for
		// production environments as self-signed certificates do not offer the same level of trust and security
		// as certificates issued by a trusted Certificate Authority (CA). The primary risk is potentially allowing
		// unauthorized access to sensitive metrics data. Consider replacing with CertDir, CertName, and KeyName
		// to provide certificates, ensuring the server communicates using trusted and secure certificates.
		TLSOpts: tlsOpts,
	}

	if secureMetrics {
		// FilterProvider is used to protect the metrics endpoint with authn/authz.
		// These configurations ensure that only authorized users and service accounts
		// can access the metrics endpoint. The RBAC are configured in 'config/rbac/kustomization.yaml'. More info:
		// https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.19.0/pkg/metrics/filters#WithAuthenticationAndAuthorization
		metricsServerOptions.FilterProvider = filters.WithAuthenticationAndAuthorization
	}

	// Add the schemes depending if controllers reconcile locally or remotely
	localScheme := runtime.NewScheme()
	var remoteScheme *runtime.Scheme
	var remoteProvider multicluster.Provider
	var remoteCluster cluster.Cluster
	var remoteKubeconfigDigest string
	if remoteClusterKubeconfig == "" {
		localScheme = runtime.NewScheme()
		addSchemesForLocalControllers(localScheme,
			ctrlFlags.Cluster,
			ctrlFlags.ComputeInstance,
			ctrlFlags.Tenant,
			ctrlFlags.Storage,
			ctrlFlags.Networking,
			ctrlFlags.BareMetalInstance,
		)
	} else {
		remoteKubeconfigDigest, err = readRemoteKubeconfigDigest(remoteClusterKubeconfig)
		if err != nil {
			setupLog.Error(err, "unable to read remote cluster kubeconfig")
			os.Exit(1)
		}
		remoteScheme = runtime.NewScheme()
		addSchemesForRemoteControllers(localScheme, remoteScheme,
			ctrlFlags.Cluster,
			ctrlFlags.ComputeInstance,
			ctrlFlags.Tenant,
			ctrlFlags.Storage,
			ctrlFlags.Networking,
			ctrlFlags.BareMetalInstance,
		)
		remoteCluster, err = newClusterFromKubeconfig(remoteClusterKubeconfig, remoteScheme)
		if err != nil {
			setupLog.Error(err, "unable to create remote cluster from kubeconfig")
			os.Exit(1)
		}
		remoteProvider = single.New(remoteClusterName, remoteCluster)
	}

	cfg := ctrl.GetConfigOrDie()

	fulfillmentTrustSourceName := controller.DefaultFulfillmentTrustSourceName
	managerOptions := manager.Options{
		Scheme:                 localScheme,
		Metrics:                metricsServerOptions,
		WebhookServer:          webhookServer,
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         enableLeaderElection,
		LeaderElectionID:       "95f7e044.openshift.io",
		// main() exits immediately after startComponentsWithRemoteKubeconfigWatch returns,
		// so releasing the lease on context cancellation is safe and avoids waiting
		// LeaseDuration (35s) during rollouts and watchRemoteKubeconfig restarts.
		LeaderElectionReleaseOnCancel: true,
		LeaseDuration:                 ptr.To(35 * time.Second),
		RenewDeadline:                 ptr.To(25 * time.Second),
		RetryPeriod:                   ptr.To(5 * time.Second),
	}
	var cacheOptions []cache.Options
	if fulfillmentServerAddress != "" {
		if namespace := os.Getenv(envWorkloadClusterNamespace); namespace != "" {
			cacheOptions = append(cacheOptions, workloadClusterCacheOptions(namespace))
		}
	}
	if helpers.GetEnvWithDefault(envEnableFulfillmentTrust, false) && ctrlFlags.Cluster {
		sourceNamespace := os.Getenv(envClusterOrderNamespace)
		if sourceNamespace == "" {
			setupLog.Error(
				fmt.Errorf("fulfillment trust requires a ClusterOrder namespace"),
				"invalid fulfillment trust cache configuration",
			)
			os.Exit(1)
		}
		cacheOptions = append(cacheOptions, fulfillmentTrustCacheOptions(
			sourceNamespace, fulfillmentTrustSourceName, os.Getenv(envNetworkingNamespace),
		))
	}
	if len(cacheOptions) > 0 {
		managerOptions.Cache = mergeCacheOptions(cacheOptions...)
	}
	mgr, err := mcmanager.New(cfg, remoteProvider, managerOptions)
	if err != nil {
		setupLog.Error(err, "unable to start manager")
		os.Exit(1)
	}

	// Create the gRPC connection:
	var grpcConn grpc.ClientConnInterface
	if fulfillmentServerAddress != "" {
		setupLog.Info("gRPC connection to fulfillment service is enabled")
		tokenSource, tokenErr := newFulfillmentTokenSource(fulfillmentOAuthConfig{
			IssuerURL:    os.Getenv(envFulfillmentIssuerURL),
			ClientID:     os.Getenv("OSAC_FULFILLMENT_CLIENT_ID"),
			ClientSecret: os.Getenv("OSAC_FULFILLMENT_CLIENT_SECRET"),
			CAFile:       fulfillmentCAFile,
		})
		if tokenErr != nil {
			setupLog.Error(tokenErr, "invalid fulfillment OAuth configuration")
			os.Exit(1)
		}
		if helpers.GetEnvWithDefault(envEnableFulfillmentTrust, false) {
			if fulfillmentCAFile == "" || grpcPlaintext || grpcInsecure {
				setupLog.Error(
					fmt.Errorf("verified fulfillment TLS requires --fulfillment-ca-file and forbids insecure transport"),
					"invalid fulfillment TLS configuration",
				)
				os.Exit(1)
			}
			verified := &verifiedFulfillmentConn{
				address: fulfillmentServerAddress, caFile: fulfillmentCAFile, tokenSource: tokenSource,
			}
			if err := verified.validateCAFile(); err != nil {
				setupLog.Error(err, "invalid fulfillment CA bundle")
				os.Exit(1)
			}
			defer verified.close()
			if err := mgr.GetLocalManager().Add(manager.RunnableFunc(verified.watch)); err != nil {
				setupLog.Error(err, "failed to register fulfillment CA watcher")
				os.Exit(1)
			}
			grpcConn = verified
		} else {
			legacy, dialErr := createGrpcConn(
				grpcPlaintext, grpcInsecure, tokenSource, fulfillmentServerAddress, fulfillmentCAFile,
			)
			if dialErr != nil {
				setupLog.Error(dialErr, "failed to create gRPC connection to fulfillment service")
				os.Exit(1)
			}
			defer legacy.Close() //nolint:errcheck
			grpcConn = legacy
		}
	} else {
		setupLog.Info("gRPC connection to fulfillment service is disabled")
	}
	if grpcConn != nil {
		if err := checkInstallationProvisioningAtStartup(
			context.Background(), grpcConn, networkingProvisioningEnabled(),
		); err != nil {
			setupLog.Error(err, "unable to verify installation networking setting")
			os.Exit(1)
		}
	}

	maxJobHistory := helpers.GetEnvWithDefault(envMaxJobHistory, provisioning.DefaultMaxJobHistory, func(v int) bool {
		return v >= 1
	})
	setupLog.Info("job history configuration", "maxJobs", maxJobHistory)

	if err := setupControllers(
		mgr, grpcConn, ctrlFlags, maxJobHistory, fulfillmentTrustSourceName, remoteCluster,
	); err != nil {
		setupLog.Error(err, "unable to setup controllers")
		os.Exit(1)
	}

	// +kubebuilder:scaffold:builder

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("starting manager")
	if err := startComponentsWithRemoteKubeconfigWatch(
		ctrl.SetupSignalHandler(), remoteCluster, remoteProvider, mgr,
		remoteClusterKubeconfig, remoteKubeconfigDigest,
	); err != nil {
		setupLog.Error(err, "problem running manager")
		os.Exit(1)
	}
}

// startComponents runs the remote cluster, remote provider, and manager
// concurrently using errgroup. If any component returns an error, the shared
// context is cancelled and all other components are signaled to stop.
// Context cancellation errors are filtered since they represent normal shutdown.
func startComponents(
	ctx context.Context,
	remoteCluster cluster.Cluster,
	remoteProvider multicluster.Provider,
	mgr mcmanager.Manager,
) error {
	g, ctx := errgroup.WithContext(ctx)
	if remoteCluster != nil {
		g.Go(func() error {
			return ignoreCanceled(remoteCluster.Start(ctx))
		})
	}
	if remoteProvider != nil {
		g.Go(func() error {
			return ignoreCanceled(remoteProvider.(multicluster.ProviderRunnable).Start(ctx, mgr))
		})
	}
	g.Go(func() error {
		return ignoreCanceled(mgr.Start(ctx))
	})
	return g.Wait()
}

func startComponentsWithRemoteKubeconfigWatch(
	ctx context.Context,
	remoteCluster cluster.Cluster,
	remoteProvider multicluster.Provider,
	mgr mcmanager.Manager,
	remoteKubeconfigPath string,
	initialDigest string,
) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if remoteKubeconfigPath != "" {
		go func() {
			if watchRemoteKubeconfig(ctx, remoteKubeconfigPath, initialDigest, remoteKubeconfigWatchInterval) {
				cancel()
			}
		}()
	}
	return startComponents(ctx, remoteCluster, remoteProvider, mgr)
}

// ignoreCanceled returns nil if the error is exactly context.Canceled,
// since that's the expected shutdown path when errgroup cancels the context.
// Only pure cancellation is filtered — mixed/wrapped errors are preserved.
func ignoreCanceled(err error) error {
	if err == context.Canceled {
		return nil
	}
	return err
}

//nolint:nakedret
func createGrpcConn(
	plaintext, insecure bool,
	tokenSource oauth2.TokenSource, serverAddress string,
	caFiles ...string,
) (result *grpc.ClientConn, err error) {
	if tokenSource != nil && (plaintext || insecure) {
		return nil, fmt.Errorf("fulfillment OAuth credentials require verified TLS")
	}
	// Configure use of TLS:
	var dialOpts []grpc.DialOption
	var transportCreds credentials.TransportCredentials
	if plaintext {
		transportCreds = insecurecredentials.NewCredentials()
	} else {
		tlsConfig := &tls.Config{}
		if insecure {
			tlsConfig.InsecureSkipVerify = true
		} else if len(caFiles) > 0 && caFiles[0] != "" {
			tlsConfig.RootCAs, err = loadFulfillmentCAPool(caFiles[0])
			if err != nil {
				return nil, err
			}
		}

		// TODO: This should have been the non-experimental package, but we need to use this one because
		// currently the OpenShift router doesn't seem to support ALPN, and the regular credentials package
		// requires it since version 1.67. See here for details:
		//
		// https://github.com/grpc/grpc-go/issues/434
		// https://github.com/grpc/grpc-go/pull/7980
		//
		// Is there a way to configure the OpenShift router to avoid this?
		transportCreds = experimentalcredentials.NewTLSWithALPNDisabled(tlsConfig)
	}
	if transportCreds != nil {
		dialOpts = append(dialOpts, grpc.WithTransportCredentials(transportCreds))
	}

	// Configure OAuth credentials:
	if tokenSource != nil {
		dialOpts = append(dialOpts, grpc.WithPerRPCCredentials(oauth.TokenSource{
			TokenSource: tokenSource,
		}))
	}

	// Create the connection:
	conn, err := grpc.NewClient(serverAddress, dialOpts...)
	if err != nil {
		return
	}

	result = conn
	return
}

func loadFulfillmentCAPool(caFile string) (*x509.CertPool, error) {
	bundle, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("read fulfillment CA bundle: %w", err)
	}
	return verifiedCAPool(bundle)
}
