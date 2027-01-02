/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package it

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cenkalti/backoff/v4"
	"google.golang.org/grpc"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/jq"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	"github.com/osac-project/osac/fulfillment-service/internal/network"
	"github.com/osac-project/osac/fulfillment-service/internal/oauth"
	"github.com/osac-project/osac/fulfillment-service/internal/tlsconfig"
	"github.com/osac-project/osac/fulfillment-service/internal/trust"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"

	bmfov1alpha1 "github.com/osac-project/osac/bare-metal-fulfillment-operator/api/v1alpha1"
	"github.com/osac-project/osac/fulfillment-service/internal/version"
	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var ServiceAccountTenants = map[string]string{
	"alice": "a",
	"bob":   "a",
	"carol": "b",
	"dave":  "b",
}

var OIDCTenants = map[string][]string{
	"adam":    {"engineering"},
	"ben":     {"development"},
	"charles": {"sales"},
	// Keep a separate single-tenant user for project access-isolation tests.
	sshKeyProjectOwnerUsername: {usersGroup},
}

// ToolBuilder contains the data and logic needed to create an instance of the integration test tool. Don't create
// instances of this directly, use the NewTool function instead.
type ToolBuilder struct {
	logger     *slog.Logger
	projectDir string
	secret     string
}

// Tool is an instance of the integration test tool that sets up the test environment. Don't create instances of this
// directly, use the NewTool function instead.
type Tool struct {
	logger          *slog.Logger
	projectDir      string
	tmpDir          string
	clusterName     string
	kubeClient      crclient.Client
	kubeClientSet   *kubernetes.Clientset
	caPool          *trust.CertPool
	caFiles         []string
	kubeConfig      clientcmd.ClientConfig
	internalView    *ToolView
	externalView    *ToolView
	secret          string
	jqTool          *jq.Tool
	cliBinaryPath   string
	userTokenSource auth.TokenSource
}

// ToolView contains the gRPC connections and HTTP clients that can be used to connect to the cluster. This is a
// separate type to simplify having two copies: one for the internal API and another one for the external API.
type ToolView struct {
	anonymousConn   *grpc.ClientConn
	emergencyConn   *grpc.ClientConn
	adminConn       *grpc.ClientConn
	controllerConn  *grpc.ClientConn
	userConn        *grpc.ClientConn
	anonymousClient *http.Client
	emergencyClient *http.Client
	adminClient     *http.Client
	userClient      *http.Client
}

// NewLogger creates the redacting setup logger for integration suites outside this component.
func NewLogger(writer io.Writer, level slog.Level) (*slog.Logger, error) {
	return logging.NewLogger().SetWriter(writer).SetLevel(level.String()).Build()
}

// NewTool creates a builder that can then be used to configure and create an instance of the integration test tool.
func NewTool() *ToolBuilder {
	return &ToolBuilder{}
}

// SetLogger sets the logger that the tool will use to write messages to the log. This is mandatory.
func (b *ToolBuilder) SetLogger(value *slog.Logger) *ToolBuilder {
	b.logger = value
	return b
}

// SetProjectDir sets the root directory of the project. This is optional, if not specified, the tool will search for
// the 'go.mod' file starting from the current directory.
func (b *ToolBuilder) SetProjectDir(value string) *ToolBuilder {
	b.projectDir = value
	return b
}

// SetSecret sets the secret used in all places where passwords or secrets are needed, such as service account client
// secrets and user passwords. If not set then a random one will be generated.
func (b *ToolBuilder) SetSecret(value string) *ToolBuilder {
	b.secret = value
	return b
}

// Build uses the data stored in the builder to create a new instance of the integration test tool.
func (b *ToolBuilder) Build() (result *Tool, err error) {
	// Check parameters:
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}

	// Find the project directory if not specified:
	projectDir := b.projectDir
	if projectDir == "" {
		projectDir, err = b.findProjectDir()
		if err != nil {
			return
		}
	}

	// Create the JQ tool:
	jqTool, err := jq.NewTool().
		SetLogger(b.logger).
		Build()
	if err != nil {
		err = fmt.Errorf("failed to create JQ tool: %w", err)
		return
	}

	// Create and populate the object:
	result = &Tool{
		logger:     b.logger,
		projectDir: projectDir,
		secret:     b.secret,
		jqTool:     jqTool,
	}
	return
}

// findProjectDir finds the project directory by searching for the go.mod file starting from the current directory.
func (b *ToolBuilder) findProjectDir() (result string, err error) {
	currentDir, err := os.Getwd()
	if err != nil {
		err = fmt.Errorf("failed to get current directory: %w", err)
		return
	}
	for {
		modFile := filepath.Join(currentDir, "go.mod")
		_, statErr := os.Stat(modFile)
		if statErr == nil {
			result = currentDir
			return
		}
		if !errors.Is(statErr, os.ErrNotExist) {
			err = fmt.Errorf("failed to stat '%s': %w", modFile, statErr)
			return
		}
		parentDir := filepath.Dir(currentDir)
		if parentDir == currentDir {
			err = fmt.Errorf("failed to find 'go.mod' file starting from '%s'", currentDir)
			return
		}
		currentDir = parentDir
	}
}

// Setup prepares the integration test environment. Assumes a pre-existing Kind cluster with
// infrastructure (cert-manager, Keycloak, Envoy Gateway) and OSAC services already deployed
// via `make dev-env`. Creates test users, tenants, service accounts, and gRPC/HTTP clients.
func (t *Tool) Setup(ctx context.Context) (err error) {
	// Check that the required host names are resolvable:
	err = t.checkAddress(ctx, keycloakAddr)
	if err != nil {
		return err
	}
	err = t.checkAddress(ctx, externalServiceAddr)
	if err != nil {
		return err
	}
	err = t.checkAddress(ctx, internalServiceAddr)
	if err != nil {
		return err
	}

	// Create a temporary directory:
	t.tmpDir, err = os.MkdirTemp("", "*.it")
	if err != nil {
		return fmt.Errorf("failed to create temporary directory: %w", err)
	}

	// Check that the required command line tools are available:
	err = t.checkCommands(ctx)
	if err != nil {
		return err
	}

	// Build the CLI binary:
	err = t.buildCLI(ctx)
	if err != nil {
		return err
	}

	if err = t.openKubernetes(); err != nil {
		return err
	}

	// Resolve the secret to use for passwords and credentials:
	err = t.resolveRandomSecret(ctx, true)
	if err != nil {
		return err
	}

	// Load the CA bundle:
	err = t.loadCaBundle(ctx)
	if err != nil {
		return err
	}
	if endpoint := os.Getenv("IT_MCP_DEPLOYED_URL"); endpoint != "" {
		if err := t.waitForMCPReady(ctx, endpoint); err != nil {
			return err
		}
	}

	// Ensure Keycloak trusts the cluster CA so that the OIDC broker can complete
	// back-channel token exchanges with intra-cluster realm endpoints over TLS.
	// The function is idempotent and is a no-op if KC is already patched.
	err = t.EnsureKCTrustsClusterCA(ctx)
	if err != nil {
		return err
	}

	// Create test users in Keycloak and set up admin org membership before
	// creating clients — the admin token source needs admin to be in an org
	// for the password flow to succeed:
	err = t.createKeycloakTestUsers(ctx)
	if err != nil {
		return err
	}
	err = t.ensureUsersInKeycloakOrganizations(ctx)
	if err != nil {
		return err
	}

	// Create the gRPC and HTTP clients:
	err = t.createClients(ctx)
	if err != nil {
		return err
	}

	// Wait for the servers to be ready:
	err = t.waitForServersReady(ctx)
	if err != nil {
		return err
	}

	// Seed the quota defaults before the first tenant is created: the tenant reconciler gives
	// each new tenant default networking, and the quota check refuses that VirtualNetwork
	// create when the dimension has no default:
	err = t.seedQuotaDefaults(ctx)
	if err != nil {
		return err
	}

	// Create the hub namespace:
	err = t.createHubNamespace(ctx)
	if err != nil {
		return err
	}
	// Create the test tenants:
	err = t.createTenants(ctx)
	if err != nil {
		return err
	}

	// The controller's initial sync loop processes tenants asynchronously —
	// IDP org creation and break-glass credential setup must complete before
	// tests can create their own tenants with a 60s timeout.
	err = t.waitForTenantsSynced(ctx)
	if err != nil {
		return err
	}

	// Add users to Keycloak Organizations (tenant orgs created by the controller):
	err = t.addUsersToKeycloakOrganizations(ctx)
	if err != nil {
		return err
	}

	// Create the test user service accounts:
	err = t.createUserServiceAccounts(ctx)
	if err != nil {
		return err
	}

	// Register the hub:
	if err = t.registerHub(ctx); err != nil {
		return err
	}

	return nil
}

// Connect opens API clients using identities and credentials prepared by Setup.
// It leaves shared prerequisites unchanged and omits the CLI build.
func (t *Tool) Connect(ctx context.Context) error {
	var err error
	t.tmpDir, err = os.MkdirTemp("", "*.it")
	if err != nil {
		return err
	}
	if err = t.openKubernetes(); err != nil {
		return err
	}
	if err = t.resolveRandomSecret(ctx, false); err != nil {
		return err
	}
	if err = t.loadCaBundle(ctx); err != nil {
		return err
	}
	if err = t.createClients(ctx); err != nil {
		return err
	}
	return t.waitForServersReady(ctx)
}

// openKubernetes opens the existing cluster without changing its resources.
func (t *Tool) openKubernetes() error {
	// Connect to the pre-existing Kind cluster:
	t.clusterName = os.Getenv("KIND_CLUSTER")
	if t.clusterName == "" {
		t.clusterName = "osac-dev"
	}
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if os.Getenv("KUBECONFIG") == "" {
		rules.ExplicitPath = filepath.Join(os.Getenv("HOME"), ".kube", t.clusterName+"-kind.kubeconfig")
	}
	configuration, err := rules.Load()
	if err != nil {
		return fmt.Errorf("failed to load kubeconfig: %w", err)
	}
	t.kubeConfig = clientcmd.NewNonInteractiveClientConfig(
		*configuration, configuration.CurrentContext, &clientcmd.ConfigOverrides{}, rules,
	)

	// Create the Kubernetes clients from the selected, merged context:
	restConfig, err := t.kubeConfig.ClientConfig()
	if err != nil {
		return fmt.Errorf("failed to build rest config from kubeconfig: %w", err)
	}
	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(osacv1alpha1.AddToScheme(scheme))
	utilruntime.Must(bmfov1alpha1.AddToScheme(scheme))
	t.kubeClient, err = crclient.New(restConfig, crclient.Options{Scheme: scheme})
	if err != nil {
		return fmt.Errorf("failed to create kubernetes client: %w", err)
	}
	t.kubeClientSet, err = kubernetes.NewForConfig(restConfig)
	if err != nil {
		return fmt.Errorf("failed to create kubernetes clientset: %w", err)
	}

	return nil
}

// checkAddress checks that the given address is resolvable.
func (t *Tool) checkAddress(ctx context.Context, addr string) error {
	t.logger.DebugContext(ctx, "Checking address", "address", addr)
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("failed to split host and port from '%s': %w", addr, err)
	}
	_, err = net.LookupHost(host)
	if err != nil {
		return fmt.Errorf(
			"failed to lookup host '%[1]s', you may need to add a '127.0.0.1 %[1]s' entry to the "+
				"'/etc/hosts' file: %[2]w",
			host, err,
		)
	}
	return nil
}

// waitForMCPReady checks the deployed TLS route before the suite creates test
// users and resource fixtures. A missing TLSRoute can otherwise go unnoticed
// until the MCP spec runs after the expensive BeforeSuite setup.
func (t *Tool) waitForMCPReady(ctx context.Context, rawURL string) error {
	endpoint := strings.TrimSuffix(rawURL, "/")
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil ||
		parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return errors.New("IT_MCP_DEPLOYED_URL must be an HTTPS root URL")
	}
	t.logger.DebugContext(ctx, "Checking MCP endpoint", "url", endpoint)
	transport := &http.Transport{TLSClientConfig: &tls.Config{
		RootCAs: t.caPool.Pool(), MinVersion: tls.VersionTLS12,
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport: transport,
		Timeout:   5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	probeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var lastErr error
	for {
		lastErr = probeMCPMetadata(probeCtx, client, endpoint)
		if lastErr == nil {
			return nil
		}
		select {
		case <-probeCtx.Done():
			return fmt.Errorf("MCP endpoint %s is not ready: %w; check its deployment, route, and TLS certificate in the selected cluster", endpoint, lastErr)
		case <-time.After(2 * time.Second):
		}
	}
}

func probeMCPMetadata(ctx context.Context, client *http.Client, endpoint string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"/.well-known/oauth-protected-resource", nil)
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("OAuth metadata returned HTTP %d", response.StatusCode)
	}
	var metadata struct {
		Resource string `json:"resource"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&metadata); err != nil {
		return fmt.Errorf("invalid OAuth metadata: %w", err)
	}
	if metadata.Resource != endpoint+"/" {
		return fmt.Errorf("OAuth metadata resource %q does not match %q", metadata.Resource, endpoint+"/")
	}
	return nil
}

// checkCommands checks that the required command line tools are available.
func (t *Tool) checkCommands(ctx context.Context) error {
	t.logger.DebugContext(ctx, "Checking command line tools")
	commands := []string{
		kubectlCmd,
	}
	for _, command := range commands {
		_, err := exec.LookPath(command)
		if err != nil {
			return fmt.Errorf("command '%s' is not available: %w", command, err)
		}
	}
	return nil
}

func (t *Tool) runCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = t.projectDir
	t.logger.DebugContext(ctx, "Running command", "command", name, "args", args)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return output, fmt.Errorf("%s %s failed: %w\n%s", name, strings.Join(args, " "), err, output)
	}
	return output, nil
}

// resolveRandomSecret determines the secret to use for all passwords and credentials. If the secret was explicitly
// provided (via the 'IT_SECRET' environment variable) it is used and persisted to the cluster. Otherwise, the method
// tries to read an existing secret from the cluster. If none exists, a random one is generated and saved. This ensures
// that re-runs against an existing cluster reuse the same secret.
// Connect requires existing credentials; Setup may create them.
func (t *Tool) resolveRandomSecret(ctx context.Context, create bool) error {
	t.logger.DebugContext(ctx, "Resolving secret")

	// Try to fetch the current secret from the cluster:
	secretKey := crclient.ObjectKey{
		Namespace: "default",
		Name:      randomSecretName,
	}
	secretObject := &corev1.Secret{}
	err := t.kubeClient.Get(ctx, secretKey, secretObject)
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf(
			"failed to get random secret '%s/%s': %w",
			randomSecretNamespace, randomSecretName, err,
		)
	}

	// If the secret didn't exist then generate a new one if needed, and save it to the cluster:
	if apierrors.IsNotFound(err) {
		if !create {
			return fmt.Errorf("shared integration credentials have not been prepared")
		}
		if t.secret == "" {
			t.secret = uuid.New()
		}
		secretObject = &corev1.Secret{
			Namespace: secretKey.Namespace,
			Name:      secretKey.Name,
			Data: map[string][]byte{
				randomSecretKey: []byte(t.secret),
			},
		}
		err = t.kubeClient.Create(ctx, secretObject)
		if err != nil {
			return fmt.Errorf(
				"failed to create random secret '%s/%s': %w",
				randomSecretNamespace, randomSecretName, err,
			)
		}
		return nil
	}

	// Make sure that the secret loaded from the cluster does contain the expected key and that it matches the one
	// explicitly provided, as otherwise things will break:
	secretBytes, ok := secretObject.Data[randomSecretKey]
	if !ok {
		return fmt.Errorf(
			"secret '%s/%s' does not contain the expected key '%s'",
			randomSecretNamespace, randomSecretName, randomSecretKey,
		)
	}
	secretText := string(secretBytes)
	if t.secret != "" && t.secret != secretText {
		return fmt.Errorf(
			"provided integration credentials differ from secret '%s/%s'",
			randomSecretNamespace, randomSecretName,
		)
	}

	// If we are here then we can use the secret loaded from the cluster:
	t.secret = secretText

	return nil
}

func (t *Tool) loadCaBundle(ctx context.Context) error {
	t.logger.DebugContext(ctx, "Loading CA bundle")

	// Wait for the CA bundle to be available:
	caBundleKey := crclient.ObjectKey{
		Namespace: "osac",
		Name:      "ca-bundle",
	}
	caBundleMap := &corev1.ConfigMap{}
	var err error
	for range 60 {
		err = t.kubeClient.Get(ctx, caBundleKey, caBundleMap)
		if err == nil {
			break
		}
		if !apierrors.IsNotFound(err) {
			return fmt.Errorf("failed to get CA bundle: %w", err)
		}
		time.Sleep(time.Second)
	}
	if err != nil {
		return fmt.Errorf("CA bundle not available after waiting: %w", err)
	}

	// Write CA files:
	var caFiles []string
	for caKey, caText := range caBundleMap.Data {
		caFile := filepath.Join(t.tmpDir, caKey)
		err = os.WriteFile(caFile, []byte(caText), 0400)
		if err != nil {
			return fmt.Errorf("failed to write CA file: %w", err)
		}
		caFiles = append(caFiles, caFile)
	}
	t.caFiles = caFiles

	// Create the CA pool:
	t.caPool, err = trust.NewCertPool().
		SetLogger(t.logger).
		AddFiles(caFiles...).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create CA pool: %w", err)
	}
	return nil
}

func (t *Tool) createClients(ctx context.Context) error {
	// Create token sources:
	emergencyTokenSource, err := t.makeKubernetesTokenSource(ctx, emergencyServiceAccount, "osac")
	if err != nil {
		return err
	}
	adminTokenSource, err := t.makeKeycloakTokenSource(ctx, adminUsername, adminsPassword)
	if err != nil {
		return err
	}
	controllerTokenSource, err := t.makeControllerTokenSource()
	if err != nil {
		return err
	}
	userTokenSource, err := t.makeKeycloakTokenSource(ctx, userUsername, usersPassword)
	if err != nil {
		return err
	}
	t.userTokenSource = userTokenSource

	// Create gRPC clients:
	t.internalView = &ToolView{}
	t.internalView.anonymousConn, err = t.makeGrpcConn(internalServiceAddr, nil)
	if err != nil {
		return err
	}
	t.internalView.emergencyConn, err = t.makeGrpcConn(internalServiceAddr, emergencyTokenSource)
	if err != nil {
		return err
	}
	t.internalView.adminConn, err = t.makeGrpcConn(internalServiceAddr, adminTokenSource)
	if err != nil {
		return err
	}
	t.internalView.controllerConn, err = t.makeGrpcConn(internalServiceAddr, controllerTokenSource)
	if err != nil {
		return err
	}
	t.internalView.userConn, err = t.makeGrpcConn(internalServiceAddr, userTokenSource)
	if err != nil {
		return err
	}
	t.externalView = &ToolView{}
	t.externalView.anonymousConn, err = t.makeGrpcConn(externalServiceAddr, nil)
	if err != nil {
		return err
	}
	t.externalView.emergencyConn, err = t.makeGrpcConn(externalServiceAddr, emergencyTokenSource)
	if err != nil {
		return err
	}
	t.externalView.adminConn, err = t.makeGrpcConn(externalServiceAddr, adminTokenSource)
	if err != nil {
		return err
	}
	t.externalView.userConn, err = t.makeGrpcConn(externalServiceAddr, userTokenSource)
	if err != nil {
		return err
	}

	// Create HTTP clients:
	t.internalView.anonymousClient = t.makeHttpClient(internalServiceAddr, nil)
	t.internalView.emergencyClient = t.makeHttpClient(internalServiceAddr, emergencyTokenSource)
	t.internalView.adminClient = t.makeHttpClient(internalServiceAddr, adminTokenSource)
	t.internalView.userClient = t.makeHttpClient(internalServiceAddr, userTokenSource)
	t.externalView.anonymousClient = t.makeHttpClient(externalServiceAddr, nil)
	t.externalView.emergencyClient = t.makeHttpClient(externalServiceAddr, emergencyTokenSource)
	t.externalView.adminClient = t.makeHttpClient(externalServiceAddr, adminTokenSource)
	t.externalView.userClient = t.makeHttpClient(externalServiceAddr, userTokenSource)

	return nil
}

// createTenants creates the tenants that are used by the tests.
func (t *Tool) createTenants(ctx context.Context) error {
	// Currently we map Keycloak groups to tenants, so we need to have a tenant for each group. In the tests we only
	// have two tenants, one for regular users and one for system administrators. System administrators belong to
	// the 'system' tenant, which is built-in and doesn't need to be explicitly created, so we only need to create
	// the tenant for regular users. Tests may create additional tenants as needed.
	uniqueTenants := make(map[string]bool)
	uniqueTenants[usersGroup] = true
	for _, tenants := range OIDCTenants {
		for _, tenant := range tenants {
			uniqueTenants[tenant] = true
		}
	}
	tenantsClient := privatev1.NewTenantsClient(t.internalView.adminConn)
	for tenant := range uniqueTenants {
		_, err := tenantsClient.Create(ctx, privatev1.TenantsCreateRequest_builder{
			Object: privatev1.Tenant_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   tenant,
					Tenant: tenant,
				}.Build(),
			}.Build(),
		}.Build())
		status, ok := grpcstatus.FromError(err)
		if ok && status.Code() == grpccodes.AlreadyExists {
			existing, getErr := tenantsClient.Get(ctx, privatev1.TenantsGetRequest_builder{
				Id: tenant,
			}.Build())
			if getErr != nil {
				return fmt.Errorf("failed to get existing tenant %q: %w", tenant, getErr)
			}
			tenantStatus := existing.GetObject().GetStatus()
			switch tenantStatus.GetState() {
			case privatev1.TenantState_TENANT_STATE_SYNCED:
			case privatev1.TenantState_TENANT_STATE_FAILED:
				return fmt.Errorf("existing tenant %q is FAILED: %s", tenant, tenantStatus.GetMessage())
			case privatev1.TenantState_TENANT_STATE_PENDING, privatev1.TenantState_TENANT_STATE_UNSPECIFIED:
				_, signalErr := tenantsClient.Signal(ctx, privatev1.TenantsSignalRequest_builder{
					Id: tenant,
				}.Build())
				if signalErr != nil {
					return fmt.Errorf("failed to signal existing tenant %q: %w", tenant, signalErr)
				}
			default:
				return fmt.Errorf("existing tenant %q has unexpected state %v: %s",
					tenant, tenantStatus.GetState(), tenantStatus.GetMessage())
			}
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (t *Tool) waitForTenantsSynced(ctx context.Context) error {
	t.logger.InfoContext(ctx, "Waiting for setup tenants to reach SYNCED")

	uniqueTenants := make(map[string]bool)
	uniqueTenants[usersGroup] = true
	for _, tenants := range OIDCTenants {
		for _, tenant := range tenants {
			uniqueTenants[tenant] = true
		}
	}

	tenantsClient := privatev1.NewTenantsClient(t.internalView.adminConn)
	for tenant := range uniqueTenants {
		bo := backoff.NewExponentialBackOff()
		bo.InitialInterval = 1 * time.Second
		bo.MaxInterval = 5 * time.Second
		bo.MaxElapsedTime = 120 * time.Second
		tenantName := tenant
		err := backoff.Retry(func() error {
			resp, getErr := tenantsClient.Get(ctx, privatev1.TenantsGetRequest_builder{
				Id: tenantName,
			}.Build())
			if getErr != nil {
				return fmt.Errorf("failed to get tenant %q: %w", tenantName, getErr)
			}
			tenantStatus := resp.GetObject().GetStatus()
			state := tenantStatus.GetState()
			switch state {
			case privatev1.TenantState_TENANT_STATE_SYNCED:
				return nil
			case privatev1.TenantState_TENANT_STATE_FAILED:
				return backoff.Permanent(fmt.Errorf("tenant %q is FAILED: %s", tenantName, tenantStatus.GetMessage()))
			case privatev1.TenantState_TENANT_STATE_PENDING, privatev1.TenantState_TENANT_STATE_UNSPECIFIED:
				return fmt.Errorf("tenant %q is %v: %s", tenantName, state, tenantStatus.GetMessage())
			default:
				return backoff.Permanent(fmt.Errorf("tenant %q has unexpected state %v: %s",
					tenantName, state, tenantStatus.GetMessage()))
			}
		}, backoff.WithContext(bo, ctx))
		if err != nil {
			return fmt.Errorf("failed waiting for tenant %q to reach SYNCED: %w", tenant, err)
		}
		t.logger.DebugContext(ctx, "Tenant synced", slog.String("tenant", tenant))
	}

	t.logger.InfoContext(ctx, "All setup tenants synced")
	return nil
}

// createKeycloakTestUsers creates the test users in Keycloak via the admin API. The prereqs chart
// deploys Keycloak with its own realm but does not include the test-specific users. This method
// creates them idempotently (409 Conflict is acceptable).
func (t *Tool) createKeycloakTestUsers(ctx context.Context) error {
	t.logger.DebugContext(ctx, "Creating test users in Keycloak")

	users := []string{adminUsername, userUsername}
	for user := range OIDCTenants {
		users = append(users, user)
	}

	for _, username := range users {
		payload := map[string]any{
			"username":      username,
			"enabled":       true,
			"email":         fmt.Sprintf("%s@test.local", username),
			"emailVerified": true,
			"firstName":     username,
			"lastName":      "Test",
			"credentials": []map[string]any{{
				"type":      "password",
				"value":     usersPassword,
				"temporary": false,
			}},
		}
		code, body, err := t.KeycloakAdminRequest(ctx, http.MethodPost, "/users", payload)
		if err != nil {
			return fmt.Errorf("failed to create user '%s': %w", username, err)
		}
		if code != http.StatusCreated && code != http.StatusConflict {
			return fmt.Errorf("failed to create user '%s': status=%d body=%s", username, code, string(body))
		}

		// Ensure emailVerified and password are set even if the user already existed
		userId, err := t.keycloakEnsureUserReady(ctx, username)
		if err != nil {
			return err
		}
		_ = userId

		t.logger.InfoContext(ctx, "Created Keycloak test user", "!user", username)
	}
	return nil
}

// ensureUserRole creates test fixture grants through the API, independently of production bootstrap.
func (t *Tool) ensureUserRole(ctx context.Context, conn *grpc.ClientConn, tenant, username, role string) error {
	userID, err := t.ensureUser(ctx, conn, tenant, username)
	if err != nil {
		return err
	}
	digest := sha256.Sum256([]byte(userID + "\x00" + role))
	name := fmt.Sprintf("it-user-role-%x", digest[:16])
	_, err = createUserRoleBinding(ctx, conn, tenant, userID, role, name)
	if grpcstatus.Code(err) == grpccodes.AlreadyExists {
		return nil
	}
	return err
}

func (t *Tool) ensureUser(ctx context.Context, conn *grpc.ClientConn, tenant, username string) (string, error) {
	users := privatev1.NewUsersClient(conn)
	filter := fmt.Sprintf("this.metadata.tenant == %q && this.spec.username == %q", tenant, username)
	page, err := users.List(ctx, privatev1.UsersListRequest_builder{Filter: &filter}.Build())
	if err != nil {
		return "", err
	}
	if len(page.GetItems()) > 0 {
		return page.GetItems()[0].GetId(), nil
	}
	keycloakID, err := t.keycloakUserID(ctx, username)
	if err != nil {
		return "", err
	}
	response, err := users.Create(ctx, privatev1.UsersCreateRequest_builder{
		Object: privatev1.User_builder{
			Metadata: privatev1.Metadata_builder{Name: strings.ReplaceAll(username, "_", "-"), Tenant: tenant}.Build(),
			Spec:     privatev1.UserSpec_builder{Username: username, Enabled: true}.Build(),
			Status:   privatev1.UserStatus_builder{KeycloakUserId: keycloakID}.Build(),
		}.Build(),
	}.Build())
	return response.GetObject().GetId(), err
}

func createUserRoleBinding(ctx context.Context, conn *grpc.ClientConn, tenant, userID, role, name string) (string, error) {
	bindings := privatev1.NewRoleBindingsClient(conn)
	response, err := bindings.Create(ctx, privatev1.RoleBindingsCreateRequest_builder{
		Object: privatev1.RoleBinding_builder{
			Metadata: privatev1.Metadata_builder{Name: name, Tenant: tenant}.Build(),
			Spec: privatev1.RoleBindingSpec_builder{
				Role:  privatev1.RoleReference_builder{Name: role, Tenant: auth.SharedTenant}.Build(),
				Users: []*privatev1.UserReference{privatev1.UserReference_builder{Id: userID}.Build()},
			}.Build(),
		}.Build(),
	}.Build())
	return response.GetObject().GetId(), err
}

// keycloakEnsureUserReady updates a Keycloak user to have email, emailVerified, and resets
// their password. Needed because POST /users with 409 Conflict doesn't update attributes.
func (t *Tool) keycloakEnsureUserReady(ctx context.Context, username string) (string, error) {
	userId, err := t.keycloakUserID(ctx, username)
	if err != nil {
		return "", err
	}

	updatePayload := map[string]any{
		"email":         fmt.Sprintf("%s@test.local", username),
		"emailVerified": true,
		"enabled":       true,
	}
	code, body, err := t.KeycloakAdminRequest(ctx, http.MethodPut,
		fmt.Sprintf("/users/%s", userId), updatePayload)
	if err != nil {
		return "", fmt.Errorf("failed to update user '%s': %w", username, err)
	}
	if code != http.StatusOK && code != http.StatusNoContent {
		return "", fmt.Errorf("failed to update user '%s': status=%d body=%s", username, code, string(body))
	}

	credPayload := map[string]any{
		"type":      "password",
		"value":     usersPassword,
		"temporary": false,
	}
	code, body, err = t.KeycloakAdminRequest(ctx, http.MethodPut,
		fmt.Sprintf("/users/%s/reset-password", userId), credPayload)
	if err != nil {
		return "", fmt.Errorf("failed to reset password for '%s': %w", username, err)
	}
	if code != http.StatusOK && code != http.StatusNoContent {
		return "", fmt.Errorf("failed to reset password for '%s': status=%d body=%s", username, code, string(body))
	}

	return userId, nil
}

func (t *Tool) keycloakUserID(ctx context.Context, username string) (string, error) {
	query := url.Values{}
	query.Set("username", username)
	query.Set("exact", "true")
	code, body, err := t.KeycloakAdminRequest(ctx, http.MethodGet, "/users?"+query.Encode(), nil)
	if err != nil {
		return "", fmt.Errorf("failed to get user '%s': %w", username, err)
	}
	if code != http.StatusOK {
		return "", fmt.Errorf("failed to get user '%s': status=%d body=%s", username, code, string(body))
	}
	var usersResult []map[string]any
	if err := json.Unmarshal(body, &usersResult); err != nil || len(usersResult) != 1 {
		return "", fmt.Errorf("user '%s' not found after creation", username)
	}
	userId, ok := usersResult[0]["id"].(string)
	if !ok || userId == "" {
		return "", fmt.Errorf("user '%s' has no Keycloak ID", username)
	}
	return userId, nil
}

// ensureUsersInKeycloakOrganizations creates placeholder Keycloak organizations and adds
// the admin and user accounts to them with group membership. This must happen before
// creating gRPC/HTTP clients because the token sources use the password flow, which
// requires org membership in Keycloak 26.
func (t *Tool) ensureUsersInKeycloakOrganizations(ctx context.Context) error {
	t.logger.DebugContext(ctx, "Ensuring test users are in Keycloak organizations")

	userOrgs := map[string]string{
		adminUsername: "system",
		userUsername:  usersGroup,
	}
	for username, orgName := range userOrgs {
		if err := t.ensureUserInOrg(ctx, username, orgName); err != nil {
			return err
		}
	}
	return nil
}

func (t *Tool) ensureUserInOrg(ctx context.Context, username, orgName string) error {
	orgPayload := map[string]any{"name": orgName, "enabled": true}
	code, body, err := t.KeycloakAdminRequest(ctx, http.MethodPost, "/organizations", orgPayload)
	if err != nil {
		return fmt.Errorf("failed to create org '%s': %w", orgName, err)
	}
	if code != http.StatusCreated && code != http.StatusConflict {
		return fmt.Errorf("failed to create org '%s': status=%d body=%s", orgName, code, string(body))
	}

	query := url.Values{}
	query.Set("exact", "true")
	query.Set("search", orgName)
	_, body, err = t.KeycloakAdminRequest(ctx, http.MethodGet, "/organizations?"+query.Encode(), nil)
	if err != nil {
		return fmt.Errorf("failed to get org '%s': %w", orgName, err)
	}
	var orgs []map[string]any
	if err := json.Unmarshal(body, &orgs); err != nil || len(orgs) == 0 {
		return fmt.Errorf("org '%s' not found after creation", orgName)
	}
	orgId := orgs[0]["id"].(string)

	userId, err := t.keycloakUserID(ctx, username)
	if err != nil {
		return err
	}

	code, _, err = t.KeycloakAdminRequest(ctx, http.MethodPost,
		fmt.Sprintf("/organizations/%s/members", orgId), userId)
	if err != nil {
		return fmt.Errorf("failed to add '%s' to org '%s': %w", username, orgName, err)
	}
	if code != http.StatusCreated && code != http.StatusNoContent && code != http.StatusConflict {
		return fmt.Errorf("failed to add '%s' to org '%s': status=%d", username, orgName, code)
	}

	groupPayload := map[string]any{"name": "/members"}
	code, body, err = t.KeycloakAdminRequest(ctx, http.MethodPost,
		fmt.Sprintf("/organizations/%s/groups", orgId), groupPayload)
	if err != nil {
		return fmt.Errorf("failed to create members group in org '%s': %w", orgName, err)
	}

	var groupId string
	if code == http.StatusCreated {
		var g map[string]any
		if err := json.Unmarshal(body, &g); err == nil {
			groupId, _ = g["id"].(string)
		}
	}
	if groupId == "" {
		_, body, err = t.KeycloakAdminRequest(ctx, http.MethodGet,
			fmt.Sprintf("/organizations/%s/groups", orgId), nil)
		if err != nil {
			return fmt.Errorf("failed to get groups for org '%s': %w", orgName, err)
		}
		var groups []map[string]any
		if err := json.Unmarshal(body, &groups); err == nil {
			for _, g := range groups {
				if name, ok := g["name"].(string); ok && name == "/members" {
					groupId, _ = g["id"].(string)
					break
				}
			}
		}
	}
	if groupId == "" {
		return fmt.Errorf("failed to find /members group in org '%s'", orgName)
	}

	code, _, err = t.KeycloakAdminRequest(ctx, http.MethodPut,
		fmt.Sprintf("/organizations/%s/groups/%s/members/%s", orgId, groupId, userId), nil)
	if err != nil {
		return fmt.Errorf("failed to add '%s' to members group: %w", username, err)
	}
	if code != http.StatusOK && code != http.StatusCreated && code != http.StatusNoContent && code != http.StatusConflict {
		return fmt.Errorf("failed to add '%s' to members group: status=%d", username, code)
	}

	t.logger.InfoContext(ctx, "User added to organization", "!user", username, "!org", orgName)
	return nil
}

// addUsersToKeycloakOrganizations adds test users to their corresponding tenant (Keycloak organization)
// so that the organization claim is included in their JWT tokens.
func (t *Tool) addUsersToKeycloakOrganizations(ctx context.Context) error {
	// Build a map of tenant name to list of users
	tenantUsers := make(map[string][]string)
	tenantUsers[usersGroup] = []string{userUsername}
	for user, tenants := range OIDCTenants {
		for _, tenant := range tenants {
			tenantUsers[tenant] = append(tenantUsers[tenant], user)
		}
	}

	// For each tenant, get its Keycloak Organization ID and add all users to it
	for tenantName, users := range tenantUsers {
		// Wait for the tenant to be synced to Keycloak by the controller
		var tenantId string
		backOff := backoff.NewExponentialBackOff()
		backOff.InitialInterval = 1 * time.Second
		backOff.MaxInterval = 10 * time.Second
		backOff.MaxElapsedTime = 60 * time.Second
		err := backoff.Retry(func() error {
			query := url.Values{}
			query.Set("exact", "true")
			query.Set("search", tenantName)
			code, body, err := t.KeycloakAdminRequest(ctx, http.MethodGet,
				"/organizations?"+query.Encode(), nil)
			if err != nil {
				return fmt.Errorf("failed to get tenant '%s': %w", tenantName, err)
			}
			if code != http.StatusOK {
				return fmt.Errorf("failed to get tenant '%s': status=%d body=%s", tenantName, code, string(body))
			}

			var orgs []map[string]any
			if err := json.Unmarshal(body, &orgs); err != nil {
				return fmt.Errorf("failed to parse organizations response: %w", err)
			}
			if len(orgs) == 0 {
				t.logger.DebugContext(
					ctx,
					"Tenant not yet synced to Keycloak, will retry",
					"tenant", tenantName,
				)
				return fmt.Errorf("tenant '%s' not found in Keycloak", tenantName)
			}

			id, ok := orgs[0]["id"].(string)
			if !ok {
				return fmt.Errorf("tenant '%s' has no id", tenantName)
			}
			tenantId = id
			return nil
		}, backoff.WithContext(backOff, ctx))
		if err != nil {
			return err
		}

		// Add each user to this tenant
		for _, username := range users {
			// Get user ID by username
			query := url.Values{}
			query.Set("username", username)
			query.Set("exact", "true")
			code, body, err := t.KeycloakAdminRequest(ctx, http.MethodGet,
				"/users?"+query.Encode(), nil)
			if err != nil {
				return fmt.Errorf("failed to get user '%s': %w", username, err)
			}
			if code != http.StatusOK {
				return fmt.Errorf("failed to get user '%s': status=%d body=%s", username, code, string(body))
			}

			var usersResult []map[string]any
			if err := json.Unmarshal(body, &usersResult); err != nil {
				return fmt.Errorf("failed to parse users response: %w", err)
			}
			if len(usersResult) == 0 {
				return fmt.Errorf("user '%s' not found in Keycloak", username)
			}

			userId, ok := usersResult[0]["id"].(string)
			if !ok {
				return fmt.Errorf("user '%s' has no id", username)
			}

			// Add user to organization
			code, body, err = t.KeycloakAdminRequest(ctx, http.MethodPost,
				fmt.Sprintf("/organizations/%s/members", tenantId), userId)
			if err != nil {
				return fmt.Errorf("failed to add user '%s' to tenant '%s': %w", username, tenantName, err)
			}
			// 201 Created, 204 No Content, or 409 Conflict (already a member) are all acceptable
			if code != http.StatusCreated && code != http.StatusNoContent && code != http.StatusConflict {
				return fmt.Errorf("failed to add user '%s' to organization '%s': status=%d body=%s",
					username, tenantName, code, string(body))
			}

			t.logger.InfoContext(ctx, "Added user to Keycloak tenant",
				"!user", username, "!tenant", tenantName)
		}

		// Create a default group in the tenant and add all users to it.
		// This is required for the oidc-tenant-group-membership-mapper to include
		// the tenant in the JWT token's tenant claim.
		defaultGroupName := "/members"
		groupPayload := map[string]any{
			"name": defaultGroupName,
		}
		code, body, err := t.KeycloakAdminRequest(ctx, http.MethodPost,
			fmt.Sprintf("/organizations/%s/groups", tenantId), groupPayload)
		if err != nil {
			return fmt.Errorf("failed to create group '%s' in tenant '%s': %w",
				defaultGroupName, tenantName, err)
		}
		// 201 Created or 409 Conflict (already exists) are acceptable
		if code != http.StatusCreated && code != http.StatusConflict {
			return fmt.Errorf("failed to create group '%s' in tenant '%s': status=%d body=%s",
				defaultGroupName, tenantName, code, string(body))
		}

		// Get the group ID
		var groupId string
		if code == http.StatusCreated {
			// Parse the created group response to get the ID
			var groupResp map[string]any
			if err := json.Unmarshal(body, &groupResp); err != nil {
				return fmt.Errorf("failed to parse group creation response: %w", err)
			}
			groupId, _ = groupResp["id"].(string)
		}

		if groupId == "" {
			// Group already existed, need to fetch it
			code, body, err = t.KeycloakAdminRequest(ctx, http.MethodGet,
				fmt.Sprintf("/organizations/%s/groups", tenantId), nil)
			if err != nil {
				return fmt.Errorf("failed to get groups for tenant '%s': %w", tenantName, err)
			}
			if code != http.StatusOK {
				return fmt.Errorf("failed to get groups for tenant '%s': status=%d body=%s",
					tenantName, code, string(body))
			}

			var groups []map[string]any
			if err := json.Unmarshal(body, &groups); err != nil {
				return fmt.Errorf("failed to parse groups response: %w", err)
			}

			for _, g := range groups {
				if name, ok := g["name"].(string); ok && name == defaultGroupName {
					groupId, _ = g["id"].(string)
					break
				}
			}

			if groupId == "" {
				return fmt.Errorf("failed to find group '%s' in tenant '%s'",
					defaultGroupName, tenantName)
			}
		}

		// Add all users in this organization to the default group
		for _, username := range users {
			// Get user ID by username
			query := url.Values{}
			query.Set("username", username)
			query.Set("exact", "true")
			code, body, err = t.KeycloakAdminRequest(ctx, http.MethodGet,
				"/users?"+query.Encode(), nil)
			if err != nil {
				return fmt.Errorf("failed to get user '%s': %w", username, err)
			}
			if code != http.StatusOK {
				return fmt.Errorf("failed to get user '%s': status=%d body=%s",
					username, code, string(body))
			}

			var usersResult []map[string]any
			if err := json.Unmarshal(body, &usersResult); err != nil {
				return fmt.Errorf("failed to parse users response: %w", err)
			}
			if len(usersResult) == 0 {
				return fmt.Errorf("user '%s' not found in Keycloak", username)
			}

			userId, ok := usersResult[0]["id"].(string)
			if !ok {
				return fmt.Errorf("user '%s' has no id", username)
			}

			// Add user to the group
			code, body, err = t.KeycloakAdminRequest(ctx, http.MethodPut,
				fmt.Sprintf("/organizations/%s/groups/%s/members/%s", tenantId, groupId, userId), nil)
			if err != nil {
				return fmt.Errorf("failed to add user '%s' to group '%s' in tenant '%s': %w",
					username, defaultGroupName, tenantName, err)
			}
			// 200 OK, 201 Created, 204 No Content, or 409 Conflict (already a member) are all acceptable
			if code != http.StatusOK && code != http.StatusCreated && code != http.StatusNoContent && code != http.StatusConflict {
				return fmt.Errorf("failed to add user '%s' to group '%s' in tenant '%s': status=%d body=%s",
					username, defaultGroupName, tenantName, code, string(body))
			}

			t.logger.InfoContext(ctx, "Added user to tenant group",
				"!user", username, "!tenant", tenantName, "group", defaultGroupName)
		}
	}

	return nil
}

func (t *Tool) createUserServiceAccounts(ctx context.Context) error {
	var tenantNamespaces []string
	for user, group := range ServiceAccountTenants {
		if !slices.Contains(tenantNamespaces, group) {
			err := t.kubeClient.Create(ctx, &corev1.Namespace{
				Name: group,
			})

			if err != nil && !apierrors.IsAlreadyExists(err) {
				return fmt.Errorf("failed to create namespace '%s': %w", group, err)
			}

			tenantNamespaces = append(tenantNamespaces, group)
		}
		err := t.kubeClient.Create(ctx, &corev1.ServiceAccount{
			Name:      user,
			Namespace: group,
		})
		if err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("failed to create service account '%s': %w", user, err)
		}
	}
	return nil
}

func (t *Tool) makeKeycloakTokenSource(ctx context.Context, username, password string) (result auth.TokenSource, err error) {
	store, err := auth.NewMemoryTokenStore().
		SetLogger(t.logger).
		Build()
	if err != nil {
		return
	}
	result, err = oauth.NewTokenSource().
		SetLogger(t.logger).
		SetStore(store).
		SetCaPool(t.caPool).
		SetIssuer(fmt.Sprintf("https://%s/realms/osac", keycloakAddr)).
		SetFlow(oauth.PasswordFlow).
		SetClientId("osac-cli").
		SetUsername(username).
		SetPassword(password).
		SetScopes("openid", "organization").
		Build()
	return
}

func (t *Tool) makeControllerTokenSource() (result auth.TokenSource, err error) {
	store, err := auth.NewMemoryTokenStore().SetLogger(t.logger).Build()
	if err != nil {
		return nil, err
	}
	return oauth.NewTokenSource().
		SetLogger(t.logger).
		SetStore(store).
		SetCaPool(t.caPool).
		SetIssuer(fmt.Sprintf("https://%s/realms/osac", keycloakAddr)).
		SetFlow(oauth.CredentialsFlow).
		SetClientId(controllerClientId).
		SetClientSecret(t.Secret()).
		SetScopes("openid", "organization").
		Build()
}

// KeycloakAdminRequest makes an authenticated request to the Keycloak admin API for the 'osac' realm.
// The path is relative to /admin/realms/osac (e.g., "/organizations", "/users/{id}").
func (t *Tool) KeycloakAdminRequest(ctx context.Context, method, path string, input any) (
	code int, output []byte, err error,
) {
	store, err := auth.NewMemoryTokenStore().
		SetLogger(t.logger).
		Build()
	if err != nil {
		err = fmt.Errorf("failed to create Keycloak admin token store: %w", err)
		return
	}
	tokenSource, err := oauth.NewTokenSource().
		SetLogger(t.logger).
		SetStore(store).
		SetCaPool(t.caPool).
		SetIssuer(fmt.Sprintf("https://%s/realms/master", keycloakAddr)).
		SetFlow(oauth.PasswordFlow).
		SetClientId("admin-cli").
		SetUsername("admin").
		SetPassword("admin").
		SetScopes("openid").
		Build()
	if err != nil {
		err = fmt.Errorf("failed to create Keycloak admin token source: %w", err)
		return
	}
	tlsConfig := tlsconfig.NewClientTLSConfig()
	tlsConfig.RootCAs = t.caPool.Pool()
	// This helper runs once per Keycloak admin call, so release the pooled idle connections when it returns.
	// The suite makes hundreds of these calls, and leaving them open is what exhausts the proxy in front of
	// Keycloak during a long run.
	transport := &http.Transport{
		TLSClientConfig: tlsConfig,
	}
	defer transport.CloseIdleConnections()
	httpClient := &http.Client{
		Transport: transport,
	}
	var body io.Reader
	if input != nil {
		var data []byte
		data, err = json.Marshal(input)
		if err != nil {
			err = fmt.Errorf("failed to marshal request body: %w", err)
			return
		}
		body = bytes.NewReader(data)
	}
	url := fmt.Sprintf("https://%s/admin/realms/osac%s", keycloakAddr, path)
	request, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		err = fmt.Errorf("failed to create request: %w", err)
		return
	}
	if input != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	token, err := tokenSource.Token(ctx)
	if err != nil {
		err = fmt.Errorf("failed to get token: %w", err)
		return
	}
	request.Header.Set("Authorization", fmt.Sprintf("Bearer %s", token.Access))
	response, err := httpClient.Do(request)
	if err != nil {
		err = fmt.Errorf("failed to send request: %w", err)
		return
	}
	defer response.Body.Close()
	output, err = io.ReadAll(response.Body)
	if err != nil {
		err = fmt.Errorf("failed to read response body: %w", err)
		return
	}
	code = response.StatusCode
	return
}

// KeycloakAdminRequestForRealm is the generalized form of KeycloakAdminRequest.
// Pass an empty realm to target the root admin endpoint (e.g. for realm creation/deletion).
func (t *Tool) KeycloakAdminRequestForRealm(ctx context.Context, realm, method, path string, input any) (
	code int, output []byte, err error,
) {
	var fullURL string
	if realm == "" {
		fullURL = fmt.Sprintf("https://%s/admin%s", keycloakAddr, path)
	} else {
		fullURL = fmt.Sprintf("https://%s/admin/realms/%s%s", keycloakAddr, realm, path)
	}

	store, err := auth.NewMemoryTokenStore().
		SetLogger(t.logger).
		Build()
	if err != nil {
		err = fmt.Errorf("failed to create Keycloak admin token store: %w", err)
		return
	}
	tokenSource, err := oauth.NewTokenSource().
		SetLogger(t.logger).
		SetStore(store).
		SetCaPool(t.caPool).
		SetIssuer(fmt.Sprintf("https://%s/realms/master", keycloakAddr)).
		SetFlow(oauth.PasswordFlow).
		SetClientId("admin-cli").
		SetUsername("admin").
		SetPassword("admin").
		SetScopes("openid").
		Build()
	if err != nil {
		err = fmt.Errorf("failed to create Keycloak admin token source: %w", err)
		return
	}
	tlsConfig := tlsconfig.NewClientTLSConfig()
	tlsConfig.RootCAs = t.caPool.Pool()
	// This helper runs once per Keycloak admin call, so release the pooled idle connections when it returns.
	// The suite makes hundreds of these calls, and leaving them open is what exhausts the proxy in front of
	// Keycloak during a long run.
	transport := &http.Transport{
		TLSClientConfig: tlsConfig,
	}
	defer transport.CloseIdleConnections()
	httpClient := &http.Client{
		Transport: transport,
	}
	var body io.Reader
	if input != nil {
		var data []byte
		data, err = json.Marshal(input)
		if err != nil {
			err = fmt.Errorf("failed to marshal request body: %w", err)
			return
		}
		body = bytes.NewReader(data)
	}
	request, err := http.NewRequestWithContext(ctx, method, fullURL, body)
	if err != nil {
		err = fmt.Errorf("failed to create request: %w", err)
		return
	}
	if input != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	token, err := tokenSource.Token(ctx)
	if err != nil {
		err = fmt.Errorf("failed to get token: %w", err)
		return
	}
	request.Header.Set("Authorization", fmt.Sprintf("Bearer %s", token.Access))
	response, err := httpClient.Do(request)
	if err != nil {
		err = fmt.Errorf("failed to send request: %w", err)
		return
	}
	defer response.Body.Close()
	output, err = io.ReadAll(response.Body)
	if err != nil {
		err = fmt.Errorf("failed to read response body: %w", err)
		return
	}
	code = response.StatusCode
	return
}

// MakeUserConnection creates a gRPC connection authenticated as the specified user.
// This is useful for creating connections for test users created during test execution.
func (t *Tool) MakeUserConnection(ctx context.Context, username, password string) (*grpc.ClientConn, error) {
	tokenSource, err := t.makeKeycloakTokenSource(ctx, username, password)
	if err != nil {
		return nil, err
	}
	return t.makeGrpcConn(externalServiceAddr, tokenSource)
}

// makeGrpcConn creates a gRPC connection that automatically adds the token to the request. The
// connection also seeds the quota defaults of the templated dimensions when the suite creates
// a storage tier, a bare metal instance type or a GPU instance type through it (see
// seedQuotaDefaultsForType).
func (t *Tool) makeGrpcConn(addr string, tokenSource auth.TokenSource) (result *grpc.ClientConn, err error) {
	userAgent := fmt.Sprintf("%s/%s", userAgent, version.Get())
	result, err = network.NewGrpcClient().
		SetLogger(t.logger).
		SetCaPool(t.caPool).
		SetAddress(addr).
		SetTokenSource(tokenSource).
		SetUserAgent(userAgent).
		AddUnaryInterceptor(t.seedQuotaDefaultsForType).
		Build()
	return
}

// viewTransport rewrites the request address and adds a bearer token. It forwards CloseIdleConnections to the
// transport underneath, because http.Client.CloseIdleConnections only reaches a round tripper that implements
// it: a plain function round tripper would silently make the call a no-op.
type viewTransport struct {
	addr        string
	tokenSource auth.TokenSource
	base        *http.Transport
}

// RoundTrip replaces the scheme and host, so that users of the client only need to provide the path, then adds
// the token if there is a token source available, and forwards the request.
func (v *viewTransport) RoundTrip(request *http.Request) (response *http.Response, err error) {
	request.URL.Scheme = "https"
	request.URL.Host = v.addr
	if v.tokenSource != nil {
		token, tokenErr := v.tokenSource.Token(request.Context())
		if tokenErr != nil {
			return nil, tokenErr
		}
		request.Header.Set("Authorization", fmt.Sprintf("Bearer %s", token.Access))
	}
	return v.base.RoundTrip(request)
}

// CloseIdleConnections releases the idle connections of the wrapped transport.
func (v *viewTransport) CloseIdleConnections() {
	v.base.CloseIdleConnections()
}

// makeHttpClient creates an HTTP client that automatically adds the scheme, host and token to the request. Users of the
// client only need to provide the URL path, and other headers as needed.
func (t *Tool) makeHttpClient(addr string, tokenSource auth.TokenSource) *http.Client {
	tlsConfig := tlsconfig.NewClientTLSConfig()
	tlsConfig.RootCAs = t.caPool.Pool()
	return &http.Client{
		Transport: &viewTransport{
			addr:        addr,
			tokenSource: tokenSource,
			base: &http.Transport{
				TLSClientConfig: tlsConfig,
			},
		},
	}
}

func (t *Tool) waitForServersReady(ctx context.Context) error {
	err := t.waitForGrpcServerReady(ctx)
	if err != nil {
		return err
	}
	return t.waitForRestGatewayReady(ctx)
}

func (t *Tool) waitForGrpcServerReady(ctx context.Context) error {
	t.logger.DebugContext(ctx, "Waiting for gRPC server to be ready")
	client := publicv1.NewCapabilitiesClient(t.externalView.adminConn)
	request := publicv1.CapabilitiesGetRequest_builder{}.Build()
	backOff := backoff.NewExponentialBackOff()
	backOff.InitialInterval = 1 * time.Second
	backOff.MaxInterval = 10 * time.Second
	backOff.MaxElapsedTime = 60 * time.Second
	return backoff.Retry(func() error {
		_, err := client.Get(ctx, request)
		if err != nil {
			t.logger.DebugContext(
				ctx,
				"gRPC server not ready yet, will retry",
				slog.Any("error", err),
			)
		}
		return err
	}, backoff.WithContext(backOff, ctx))
}

func (t *Tool) waitForRestGatewayReady(ctx context.Context) error {
	t.logger.DebugContext(ctx, "Waiting for REST gateway to be ready")
	request, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		"/api/fulfillment/v1/capabilities",
		nil,
	)
	if err != nil {
		return fmt.Errorf("failed to create REST health check request: %w", err)
	}
	backOff := backoff.NewExponentialBackOff()
	backOff.InitialInterval = 1 * time.Second
	backOff.MaxInterval = 10 * time.Second
	backOff.MaxElapsedTime = 60 * time.Second
	return backoff.Retry(func() error {
		response, err := t.externalView.adminClient.Do(request)
		if err != nil {
			t.logger.DebugContext(
				ctx,
				"REST gateway not ready yet, will retry",
				slog.Any("error", err),
			)
			return err
		}
		response.Body.Close()
		if response.StatusCode != http.StatusOK {
			err = fmt.Errorf("REST gateway returned status %d", response.StatusCode)
			t.logger.DebugContext(
				ctx,
				"REST gateway not ready yet, will retry",
				slog.Any("error", err),
			)
			return err
		}
		return nil
	}, backoff.WithContext(backOff, ctx))
}

func (t *Tool) createHubNamespace(ctx context.Context) error {
	t.logger.DebugContext(ctx, "Creating hub namespace")
	hubNamespaceObject := &corev1.Namespace{
		Name: hubNamespace,
	}
	err := t.kubeClient.Create(ctx, hubNamespaceObject)
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("failed to create hub namespace: %w", err)
	}
	return nil
}

// hubKubeconfig publishes only the selected context with embedded credential data
// and an in-cluster API address. Other contexts and credentials stay on the host.
func (t *Tool) hubKubeconfig() ([]byte, error) {
	configuration, err := t.kubeConfig.RawConfig()
	if err != nil {
		return nil, fmt.Errorf("failed to load hub kubeconfig: %w", err)
	}
	configuration = *configuration.DeepCopy()
	if err := clientcmdapi.MinifyConfig(&configuration); err != nil {
		return nil, fmt.Errorf("failed to select hub context: %w", err)
	}
	if err := clientcmdapi.FlattenConfig(&configuration); err != nil {
		return nil, fmt.Errorf("failed to embed hub credentials: %w", err)
	}
	for _, user := range configuration.AuthInfos {
		if user.TokenFile == "" {
			continue
		}
		data, readErr := os.ReadFile(user.TokenFile)
		token := strings.TrimSpace(string(data))
		if readErr == nil && token != "" {
			user.Token = token
		} else if user.Token == "" {
			if readErr != nil {
				return nil, fmt.Errorf("failed to embed hub token file: %w", readErr)
			}
			return nil, fmt.Errorf("hub token file is empty")
		}
		user.TokenFile = ""
	}
	for _, cluster := range configuration.Clusters {
		cluster.Server = "https://kubernetes.default.svc"
	}
	return clientcmd.Write(configuration)
}

// registerHub reuses the active hub or registers the selected cluster.
func (t *Tool) registerHub(ctx context.Context) error {
	t.logger.DebugContext(ctx, "Registering hub")

	hubKcBytes, err := t.hubKubeconfig()
	if err != nil {
		return err
	}

	// Create the hubs client:
	hubsClient := privatev1.NewHubsClient(t.internalView.adminConn)

	// Wait for the API to be ready:
	var hubsResponse *privatev1.HubsListResponse
	for range 30 {
		hubsResponse, err = hubsClient.List(ctx, privatev1.HubsListRequest_builder{}.Build())
		if err == nil {
			break
		}
		time.Sleep(time.Second)
	}
	if err != nil {
		return fmt.Errorf("API not ready after waiting: %w", err)
	}

	// The installer registers the in-cluster hub as "hub" before the
	// integration suite starts. Reuse that hub instead of creating a second
	// active hub: NetworkClass reconciliation requires exactly one active hub
	// to resolve the canonical hub reference.
	activeHubs := make([]*privatev1.Hub, 0, len(hubsResponse.GetItems()))
	for _, hub := range hubsResponse.GetItems() {
		if hub.GetMetadata().GetDeletionTimestamp() == nil {
			activeHubs = append(activeHubs, hub)
		}
	}
	switch len(activeHubs) {
	case 1:
		hubId = activeHubs[0].GetId()
		if namespace := activeHubs[0].GetSpec().GetNamespace(); namespace != "" {
			hubNamespace = namespace
		}
		t.logger.InfoContext(ctx, "Reusing existing hub", "hub_id", hubId, "namespace", hubNamespace)
		return nil
	case 0:
		// Continue below and create the local hub for standalone integration
		// environments that do not provision one through the installer.
	default:
		return fmt.Errorf("cannot register integration hub: found %d active hubs", len(activeHubs))
	}

	// Create the hub:
	_, err = hubsClient.Create(ctx, privatev1.HubsCreateRequest_builder{
		Object: privatev1.Hub_builder{
			Id: hubId,
			Metadata: privatev1.Metadata_builder{
				Name: hubId,
			}.Build(),
			Spec: privatev1.HubSpec_builder{
				Kubeconfig: hubKcBytes,
				Namespace:  hubNamespace,
			}.Build(),
		}.Build(),
	}.Build())
	if err != nil {
		status, ok := grpcstatus.FromError(err)
		if ok && status.Code() == grpccodes.AlreadyExists {
			return nil
		}
		return fmt.Errorf("failed to create hub: %w", err)
	}
	return nil
}

// buildCLI builds the osac CLI binary and stores its path for use in CLI integration tests.
func (t *Tool) buildCLI(ctx context.Context) error {
	t.logger.DebugContext(ctx, "Building CLI binary")
	t.cliBinaryPath = filepath.Join(t.tmpDir, "osac")
	_, err := t.runCommand(ctx, "go", "build", "-o", t.cliBinaryPath, "./cmd/osac")
	if err != nil {
		return fmt.Errorf("failed to build CLI binary: %w", err)
	}
	return nil
}

// CLIBinaryPath returns the path to the built osac CLI binary.
func (t *Tool) CLIBinaryPath() string {
	return t.cliBinaryPath
}

// Secret returns the controller client secret from the cluster. The prereqs chart creates
// the fulfillment-controller-credentials Secret with a randomly generated client secret.
func (t *Tool) Secret() string {
	secret := &corev1.Secret{}
	key := crclient.ObjectKey{Namespace: "osac", Name: "fulfillment-controller-credentials"}
	if err := t.kubeClient.Get(context.Background(), key, secret); err != nil {
		return t.secret
	}
	if v, ok := secret.Data["client-secret"]; ok {
		return string(v)
	}
	return t.secret
}

// NewCLIHomeDir creates an isolated temporary directory suitable for use as a HOME directory
// during CLI tests. Each test should call this to get credential isolation. The caller is
// responsible for cleaning up the directory (typically via DeferCleanup).
func (t *Tool) NewCLIHomeDir() (string, error) {
	return os.MkdirTemp("", "*.cli-home")
}

// RunCLI executes the osac CLI binary with the given arguments and a custom HOME directory
// for credential isolation. Returns stdout, stderr, and the process exit code.
func (t *Tool) RunCLI(ctx context.Context, homeDir string, args ...string) (stdout, stderr string, exitCode int) {
	return t.runCLI(ctx, homeDir, nil, args...)
}

// RunCLIWithEnv executes the osac binary with additional environment variables beyond the HOME
// override. Each entry in extraEnv should be in "KEY=VALUE" format. Use "KEY=" to unset a variable.
func (t *Tool) RunCLIWithEnv(ctx context.Context, homeDir string, extraEnv []string, args ...string) (stdout, stderr string, exitCode int) {
	return t.runCLI(ctx, homeDir, extraEnv, args...)
}

// runCLI is the shared implementation for RunCLI and RunCLIWithEnv. We intentionally use
// exec.CommandContext directly rather than runCommand because the CLI tests need custom
// environment sandboxing and explicit exit-code extraction for non-zero exits (expected
// behavior, not errors).
func (t *Tool) runCLI(ctx context.Context, homeDir string, extraEnv []string, args ...string) (stdout, stderr string, exitCode int) {
	cmd := exec.CommandContext(ctx, t.cliBinaryPath, args...)
	cmd.Env = append(cliEnv(homeDir), extraEnv...)
	cmd.Dir = t.projectDir
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	exitCode = 0
	if err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
			t.logger.ErrorContext(ctx, "CLI command failed with unexpected error",
				slog.String("binary", t.cliBinaryPath),
				slog.Any("args", redactCLIArgs(args)),
				slog.String("error", err.Error()),
			)
		}
	}
	t.logger.DebugContext(ctx, "CLI command completed",
		slog.String("binary", t.cliBinaryPath),
		slog.Any("args", redactCLIArgs(args)),
		slog.Int("code", exitCode),
	)
	return outBuf.String(), errBuf.String(), exitCode
}

// cliEnv builds a minimal sandboxed environment for CLI subprocess execution. Only the
// variables strictly required by the CLI binary are set; everything else from the host
// is excluded to guarantee full test isolation.
func cliEnv(homeDir string) []string {
	return []string{
		"HOME=" + homeDir,
		"PATH=" + os.Getenv("PATH"),
		"OSAC_CONFIG=" + filepath.Join(homeDir, ".config", "osac"),
		"OSAC_CACHE=" + filepath.Join(homeDir, ".cache", "osac"),
	}
}

// redactCLIArgs returns a copy of args with sensitive flag values masked.
func redactCLIArgs(args []string) []string {
	out := make([]string, len(args))
	copy(out, args)
	for i, a := range out {
		switch {
		case strings.HasPrefix(a, "--password="):
			out[i] = "--password=<redacted>"
		case strings.HasPrefix(a, "--client-secret="):
			out[i] = "--client-secret=<redacted>"
		}
	}
	return out
}

// LoginCLI authenticates the CLI using the password flow against the external API with the
// given user credentials. The homeDir parameter provides credential isolation between tests.
func (t *Tool) LoginCLI(ctx context.Context, homeDir, user, password string) (stdout, stderr string, exitCode int) {
	return t.RunCLI(ctx, homeDir,
		"login", fmt.Sprintf("https://%s", externalServiceAddr),
		"--flow=password",
		"--user="+user,
		"--password="+password,
		"--insecure",
	)
}

// Cleanup closes local clients and exports the shared cluster logs.
func (t *Tool) Cleanup(ctx context.Context) error {
	return t.cleanup(ctx, true)
}

// Close releases this process's clients and temporary files.
func (t *Tool) Close(ctx context.Context) error {
	return t.cleanup(ctx, false)
}

// cleanup closes clients, optionally exports logs, then removes temporary files.
func (t *Tool) cleanup(ctx context.Context, exportLogs bool) error {
	var errs []error

	// Close gRPC views:
	if t.internalView != nil {
		err := t.internalView.Close()
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to close internal gRPC view: %w", err))
		}
	}
	if t.externalView != nil {
		err := t.externalView.Close()
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to close external gRPC view: %w", err))
		}
	}

	if exportLogs {
		// Dump the logs:
		logsDir := filepath.Join(t.projectDir, "logs")
		_, dumpErr := t.runCommand(ctx, "kind", "export", "logs", logsDir, "--name", t.clusterName)
		if dumpErr != nil {
			errs = append(errs, fmt.Errorf("failed to dump cluster logs: %w", dumpErr))
		}
	}

	// Remove temporary directory:
	if t.tmpDir != "" {
		err := os.RemoveAll(t.tmpDir)
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to remove temporary directory: %w", err))
		}
	}

	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	return nil
}

// KubeClient returns the Kubernetes client.
func (t *Tool) KubeClient() crclient.Client {
	return t.kubeClient
}

// KubeClientSet returns the Kubernetes clientset.
func (t *Tool) KubeClientSet() *kubernetes.Clientset {
	return t.kubeClientSet
}

// deploymentRolloutRequestTimeout bounds each API read while waiting for a
// deployment rollout so a stalled call cannot hold setup or teardown open.
const deploymentRolloutRequestTimeout = 10 * time.Second

// waitForDeploymentRollout waits until the Deployment's current generation is
// fully rolled out. Each API read is bounded by requestTimeout.
func waitForDeploymentRollout(ctx context.Context, kube crclient.Client, key crclient.ObjectKey, requestTimeout time.Duration) error {
	return wait.PollUntilContextTimeout(ctx, time.Second, 3*time.Minute, true, func(ctx context.Context) (bool, error) {
		callCtx, cancel := context.WithTimeout(ctx, requestTimeout)
		defer cancel()
		current := &appsv1.Deployment{}
		if err := kube.Get(callCtx, key, current); err != nil {
			return false, err
		}
		replicas := current.Spec.Replicas
		return replicas != nil &&
			current.Status.ObservedGeneration >= current.Generation &&
			current.Status.UpdatedReplicas == *replicas &&
			current.Status.Replicas == *replicas &&
			current.Status.AvailableReplicas == *replicas, nil
	})
}

// InternalView returns the view of the internal API.
func (t *Tool) InternalView() *ToolView {
	return t.internalView
}

// ExternalView returns the view of the external API.
func (t *Tool) ExternalView() *ToolView {
	return t.externalView
}

// AnonymousConn returns the gRPC connection for the anonymous user.
func (v *ToolView) AnonymousConn() *grpc.ClientConn {
	return v.anonymousConn
}

// EmergencyConn returns the gRPC connection for the emergency administration service account.
func (v *ToolView) EmergencyConn() *grpc.ClientConn {
	return v.emergencyConn
}

// AdminConn returns the gRPC connection for the administrator user.
func (v *ToolView) AdminConn() *grpc.ClientConn {
	return v.adminConn
}

// ControllerConn returns the gRPC connection authenticated as the controller service account.
func (v *ToolView) ControllerConn() *grpc.ClientConn {
	return v.controllerConn
}

// UserConn returns the gRPC connection for the regular user.
func (v *ToolView) UserConn() *grpc.ClientConn {
	return v.userConn
}

// AnonymousClient returns the HTTP client for the anonymous user.
func (v *ToolView) AnonymousClient() *http.Client {
	return v.anonymousClient
}

// EmergencyClient returns the HTTP client for the emergency administration service account.
func (v *ToolView) EmergencyClient() *http.Client {
	return v.emergencyClient
}

// AdminClient returns the HTTP client for the administrator user.
func (v *ToolView) AdminClient() *http.Client {
	return v.adminClient
}

// UserClient returns the HTTP client for the regular user.
func (v *ToolView) UserClient() *http.Client {
	return v.userClient
}

// Close closes the gRPC connections and HTTP clients of the view.
func (v *ToolView) Close() error {
	closeConn := func(conn *grpc.ClientConn) error {
		if conn != nil {
			return conn.Close()
		}
		return nil
	}
	closeClient := func(client *http.Client) error {
		if client != nil {
			client.CloseIdleConnections()
		}
		return nil
	}
	return errors.Join(
		closeConn(v.anonymousConn),
		closeConn(v.emergencyConn),
		closeConn(v.adminConn),
		closeConn(v.controllerConn),
		closeConn(v.userConn),
		closeClient(v.anonymousClient),
		closeClient(v.emergencyClient),
		closeClient(v.adminClient),
		closeClient(v.userClient),
	)
}

// ProjectDir returns the project directory.
func (t *Tool) ProjectDir() string {
	return t.projectDir
}

// UserTokenSource returns the regular user's token source for another HTTP listener.
func (t *Tool) UserTokenSource() auth.TokenSource {
	return t.userTokenSource
}

// CaPool returns the CA pool used by the integration clients.
func (t *Tool) CaPool() *trust.CertPool {
	return t.caPool
}

// CAFiles returns the CA files used by integration clients.
func (t *Tool) CAFiles() []string {
	return t.caFiles
}

// Names of the command line tools:
const kubectlCmd = "kubectl"

// Name and namespace of the hub:
var hubId = "local"
var hubNamespace = "osac"

// userAgent is the user agent string for the integration test tool.
const userAgent = "fulfillment-it-tool"

// Service addresses route through the host-side Kind ingress port. A dedicated
// port lets concurrent integration runs use separate clusters on the same host.
// Keycloak's in-cluster broker calls must use the Service port even when the
// test runner uses a different host-side ingress port.
const keycloakInternalAddr = "keycloak.keycloak.svc.cluster.local:8443"

var (
	keycloakAddr        = integrationServiceAddress("keycloak.keycloak.svc.cluster.local")
	externalServiceAddr = integrationServiceAddress("fulfillment-api.osac.svc.cluster.local")
	internalServiceAddr = integrationServiceAddress("fulfillment-internal-api.osac.svc.cluster.local")
)

func integrationServiceAddress(host string) string {
	port := os.Getenv("IT_HTTPS_PORT")
	if port == "" {
		port = "8443"
	}
	return net.JoinHostPort(host, port)
}

// Namespace, name and key of the Kubernetes secret that contains the random secret used for passwords and credentials.
const (
	randomSecretNamespace = "default"
	randomSecretName      = "random"
	randomSecretKey       = "secret"
)

// Name of the Kubernetes service account that is used for emergency administration access.
const emergencyServiceAccount = "admin"

// Keycloak client ID for the controller service account.
const controllerClientId = "osac-controller"

// Details of the Keycloak administrator user:
const (
	adminUsername  = "admin"
	adminsPassword = "password"
)

// Details of the Keycloak regular user:
const (
	userUsername               = "user"
	usersPassword              = "password"
	usersGroup                 = "users"
	sshKeyProjectOwnerUsername = "ssh-key-project-owner"
)
