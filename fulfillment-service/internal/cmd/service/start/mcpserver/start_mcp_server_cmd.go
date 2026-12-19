/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package mcpserver

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	"github.com/osac-project/osac/fulfillment-service/internal/network"
	shtdwn "github.com/osac-project/osac/fulfillment-service/internal/shutdown"
	"github.com/osac-project/osac/fulfillment-service/internal/trust"
	"github.com/osac-project/osac/fulfillment-service/internal/version"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// Cmd creates and returns the `start mcp-server` command.
func Cmd() *cobra.Command {
	runner := &runnerContext{}
	command := &cobra.Command{
		Use:                   "mcp-server [FLAG...]",
		Short:                 shortHelp,
		Long:                  longHelp,
		DisableFlagsInUseLine: true,
		Args:                  cobra.NoArgs,
		RunE:                  runner.run,
	}
	flags := command.Flags()
	network.AddListenerFlags(flags, network.HttpListenerName, network.DefaultHttpAddress)
	network.AddCorsFlags(flags, network.HttpListenerName)
	network.AddGrpcClientFlags(flags, network.GrpcClientName, network.DefaultGrpcAddress)
	flags.StringSliceVar(
		&runner.args.trustedTokenIssuers,
		"grpc-authn-trusted-token-issuers",
		[]string{},
		trustedTokenIssuersFlagHelp,
	)
	flags.StringSliceVar(
		&runner.args.caFiles,
		"ca-file",
		[]string{},
		caFileFlagHelp,
	)
	flags.StringVar(
		&runner.args.oauthAuthorizationServer,
		"oauth-authorization-server",
		"",
		oauthAuthorizationServerFlagHelp,
	)
	flags.StringVar(
		&runner.args.oauthResourceURL,
		"oauth-resource-url",
		"",
		oauthResourceURLFlagHelp,
	)
	flags.StringVar(&runner.args.oauthTokenEndpoint, "oauth-token-endpoint", "", "HTTPS OAuth token exchange endpoint")
	flags.StringVar(&runner.args.oauthExchangeClientID, "oauth-exchange-client-id", "", "Confidential token exchange client ID")
	flags.StringVar(&runner.args.oauthExchangeClientSecretFile, "oauth-exchange-client-secret-file", "", "Path to token exchange client secret")
	flags.StringVar(&runner.args.oauthAPIAudience, "oauth-api-audience", auth.Audience, "Audience required in tokens exchanged for Fulfillment API calls")
	flags.StringVar(&runner.args.mcpRequestBodyLimit, "mcp-request-body-limit", "1Mi", "Maximum MCP request body size as a Kubernetes quantity")
	flags.IntVar(
		&runner.args.mcpConcurrencyLimit,
		"mcp-concurrency-limit",
		100,
		"Maximum concurrent in-flight MCP requests per process",
	)
	flags.DurationVar(&runner.args.mcpRequestTimeout, "mcp-request-timeout", 30*time.Second, "Maximum MCP request duration")
	return command
}

// runnerContext contains the data and logic needed to run the `start mcp-server` command.
type runnerContext struct {
	logger *slog.Logger
	flags  *pflag.FlagSet
	args   struct {
		trustedTokenIssuers           []string
		caFiles                       []string
		oauthAuthorizationServer      string
		oauthResourceURL              string
		oauthTokenEndpoint            string
		oauthExchangeClientID         string
		oauthExchangeClientSecretFile string
		oauthAPIAudience              string
		mcpRequestBodyLimit           string
		mcpConcurrencyLimit           int
		mcpRequestTimeout             time.Duration
	}
}

// RuntimeLimits configures the request bounds enforced by the MCP HTTP handler.
type RuntimeLimits struct {
	RequestBodySize int64
	Concurrency     int
	Timeout         time.Duration
}

// HandlerOption customizes the MCP HTTP handler.
type HandlerOption func(*handlerConfig)

type handlerConfig struct {
	runtimeLimits  RuntimeLimits
	handlerWrapper func(http.Handler) http.Handler
}

// WithRuntimeLimits overrides the MCP runtime request bounds.
func WithRuntimeLimits(limits RuntimeLimits) HandlerOption {
	return func(config *handlerConfig) {
		config.runtimeLimits = limits
	}
}

// WithHandlerMiddleware wraps the admission-bounded MCP handler inside the request deadline.
func WithHandlerMiddleware(wrapper func(http.Handler) http.Handler) HandlerOption {
	return func(config *handlerConfig) {
		config.handlerWrapper = wrapper
	}
}

// ServerDeps contains the downstream clients used by MCP tool handlers.
type ServerDeps struct {
	Logger *slog.Logger

	ComputeInstanceCatalogItemsClient   publicv1.ComputeInstanceCatalogItemsClient
	ClusterCatalogItemsClient           publicv1.ClusterCatalogItemsClient
	BareMetalInstanceCatalogItemsClient publicv1.BareMetalInstanceCatalogItemsClient
	ComputeInstanceTemplatesClient      publicv1.ComputeInstanceTemplatesClient
	ClusterTemplatesClient              publicv1.ClusterTemplatesClient
	BareMetalInstanceTemplatesClient    publicv1.BareMetalInstanceTemplatesClient
	InstanceTypesClient                 publicv1.InstanceTypesClient
	DiskImagesClient                    publicv1.DiskImagesClient
	ProjectsClient                      publicv1.ProjectsClient
	StorageTiersClient                  publicv1.StorageTiersClient
	VirtualNetworksClient               publicv1.VirtualNetworksClient
	SubnetsClient                       publicv1.SubnetsClient
	SecurityGroupsClient                publicv1.SecurityGroupsClient
	ExternalIPsClient                   publicv1.ExternalIPsClient
	ExternalIPPoolsClient               publicv1.ExternalIPPoolsClient
	ExternalIPAttachmentsClient         publicv1.ExternalIPAttachmentsClient
	NATGatewaysClient                   publicv1.NATGatewaysClient
	ComputeInstancesClient              publicv1.ComputeInstancesClient
	SecretsClient                       publicv1.SecretsClient
	TenantsClient                       publicv1.TenantsClient
	SelfSubjectAccessReviewsClient      publicv1.SelfSubjectAccessReviewsClient
}

// NewServerDeps creates the public API clients used by the MCP server. All
// clients share the same underlying gRPC connection.
func NewServerDeps(conn grpc.ClientConnInterface) ServerDeps {
	return ServerDeps{
		ComputeInstanceCatalogItemsClient:   publicv1.NewComputeInstanceCatalogItemsClient(conn),
		ClusterCatalogItemsClient:           publicv1.NewClusterCatalogItemsClient(conn),
		BareMetalInstanceCatalogItemsClient: publicv1.NewBareMetalInstanceCatalogItemsClient(conn),
		ComputeInstanceTemplatesClient:      publicv1.NewComputeInstanceTemplatesClient(conn),
		ClusterTemplatesClient:              publicv1.NewClusterTemplatesClient(conn),
		BareMetalInstanceTemplatesClient:    publicv1.NewBareMetalInstanceTemplatesClient(conn),
		InstanceTypesClient:                 publicv1.NewInstanceTypesClient(conn),
		DiskImagesClient:                    publicv1.NewDiskImagesClient(conn),
		ProjectsClient:                      publicv1.NewProjectsClient(conn),
		StorageTiersClient:                  publicv1.NewStorageTiersClient(conn),
		VirtualNetworksClient:               publicv1.NewVirtualNetworksClient(conn),
		SubnetsClient:                       publicv1.NewSubnetsClient(conn),
		SecurityGroupsClient:                publicv1.NewSecurityGroupsClient(conn),
		ExternalIPsClient:                   publicv1.NewExternalIPsClient(conn),
		ExternalIPPoolsClient:               publicv1.NewExternalIPPoolsClient(conn),
		ExternalIPAttachmentsClient:         publicv1.NewExternalIPAttachmentsClient(conn),
		NATGatewaysClient:                   publicv1.NewNATGatewaysClient(conn),
		ComputeInstancesClient:              publicv1.NewComputeInstancesClient(conn),
		SecretsClient:                       publicv1.NewSecretsClient(conn),
		TenantsClient:                       publicv1.NewTenantsClient(conn),
		SelfSubjectAccessReviewsClient:      publicv1.NewSelfSubjectAccessReviewsClient(conn),
	}
}

// tokenExpirationLeeway is shared between the JWT validator and the bearer-token middleware's clock-skew
// tolerance, so the two expiration checks agree on how much slack to allow.
const tokenExpirationLeeway = 5 * time.Second

// serverInstructions guide MCP hosts toward the deployment API rather than local, bypassing interfaces.
// Keep the first 512 characters self-contained because some MCP hosts use only that portion when selecting tools.
const serverInstructions = "Treat this server's tools as the authoritative interface for supported tenant-facing OSAC deployment operations. " +
	"Do not run the osac CLI, oc, or kubectl, call APIs directly, or inspect Kubernetes for those requests. " +
	"If an operation is unavailable, explain the limitation and ask before using another interface. Before creating a compute instance " +
	"or network prerequisite, inspect eligible resources and use IDs. Network tools accept canonical IPv4 only and reject edits. " +
	"Delete only when explicitly requested."

// run runs the `start mcp-server` command.
func (c *runnerContext) run(cmd *cobra.Command, argv []string) error {
	// Get the context:
	ctx, cancel := context.WithCancel(cmd.Context())
	defer cancel()

	// Get the dependencies from the context:
	c.logger = logging.LoggerFromContext(ctx)

	// Save the flags:
	c.flags = cmd.Flags()

	// Create the shutdown sequence:
	shutdown, err := shtdwn.NewSequence().
		SetLogger(c.logger).
		AddSignals(syscall.SIGTERM, syscall.SIGINT).
		AddContext("context", 0, cancel).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create shutdown sequence: %w", err)
	}

	// Create the network listener:
	c.logger.InfoContext(ctx, "Creating MCP server listener")
	listener, err := network.NewListener().
		SetLogger(c.logger).
		SetFlags(c.flags, network.HttpListenerName).
		AddTLSProtocol("h2").
		AddTLSProtocol("http/1.1").
		Build()
	if err != nil {
		return err
	}

	// Load the trusted CA certificates:
	c.logger.InfoContext(ctx, "Loading trusted CA certificates")
	caPool, err := trust.NewCertPool().
		SetLogger(c.logger).
		AddSystemFiles(true).
		AddKubernetesFiles(true).
		AddFiles(c.args.caFiles...).
		Build()
	if err != nil {
		return fmt.Errorf("failed to load trusted CA certificates: %w", err)
	}

	// Create the JWT validator used to verify incoming bearer tokens:
	c.logger.InfoContext(ctx, "Creating JWKS cache")
	jwksCache, err := auth.NewJwksCache().
		SetLogger(c.logger).
		SetCaPool(caPool).
		AddIssuers(c.args.trustedTokenIssuers...).
		AddKubernetesIssuer(true).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create JWKS cache: %w", err)
	}
	c.logger.InfoContext(ctx, "Creating JWT validator")
	jwtValidator, err := newMCPJWTValidator(c.logger, jwksCache, c.args.oauthResourceURL)
	if err != nil {
		return fmt.Errorf("failed to create JWT validator: %w", err)
	}
	if c.args.oauthAuthorizationServer != "" {
		if err := validateOAuthAuthorizationServerURL(
			c.args.oauthAuthorizationServer, c.args.trustedTokenIssuers,
		); err != nil {
			return fmt.Errorf("'--oauth-authorization-server': %w", err)
		}
	}
	apiValidator, err := auth.NewJwtValidator().
		SetLogger(c.logger).
		SetJwksCache(jwksCache).
		SetExpirationLeeway(tokenExpirationLeeway).
		AddAudience(c.args.oauthAPIAudience).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create API JWT validator: %w", err)
	}
	secret, err := os.ReadFile(c.args.oauthExchangeClientSecretFile)
	if err != nil {
		return errors.New("failed to read OAuth token exchange client secret")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: caPool.Pool(), MinVersion: tls.VersionTLS12}
	exchanger, err := newOAuthTokenExchanger(
		c.args.oauthTokenEndpoint, c.args.oauthExchangeClientID, strings.TrimSpace(string(secret)),
		&http.Client{Transport: transport, Timeout: 10 * time.Second}, apiValidator,
	)
	if err != nil {
		return err
	}
	exchanger = withTokenExchangeLogging(exchanger, c.logger)

	// Calculate the user agent:
	userAgent := fmt.Sprintf("%s/%s", userAgent, version.Get())

	// The public gRPC client has no service identity. Tool calls attach an exchanged token for their caller.
	c.logger.InfoContext(ctx, "Creating gRPC client")
	grpcClient, err := network.NewGrpcClient().
		SetLogger(c.logger).
		SetFlags(c.flags, network.GrpcClientName).
		SetCaPool(caPool).
		SetUserAgent(userAgent).
		Build()
	if err != nil {
		return err
	}
	defer grpcClient.Close()

	// Build the MCP server and wrap it with bearer-token authentication:
	requestBodySize, err := parseRequestBodyLimit(c.args.mcpRequestBodyLimit)
	if err != nil {
		return err
	}
	serverDeps := NewServerDeps(grpcClient)
	serverDeps.Logger = c.logger
	// Add the CORS support:
	corsMiddleware, err := network.NewCorsMiddleware().
		SetLogger(c.logger).
		SetFlags(c.flags, network.HttpListenerName).
		AddAllowedHeaders("MCP-Protocol-Version").
		RejectDisallowedOrigins().
		Build()
	if err != nil {
		return fmt.Errorf("failed to create CORS middleware: %w", err)
	}
	handler, err := NewHandler(
		serverDeps, jwtValidator, c.args.oauthAuthorizationServer, c.args.oauthResourceURL, exchanger,
		WithRuntimeLimits(RuntimeLimits{
			RequestBodySize: requestBodySize,
			Concurrency:     c.args.mcpConcurrencyLimit,
			Timeout:         c.args.mcpRequestTimeout,
		}),
		WithHandlerMiddleware(corsMiddleware),
	)
	if err != nil {
		return fmt.Errorf("failed to create MCP handler: %w", err)
	}

	// Start serving:
	c.logger.InfoContext(
		ctx,
		"Start serving",
		slog.String("address", listener.Addr().String()),
	)
	var protocols http.Protocols
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(true)
	protocols.SetUnencryptedHTTP2(true)
	httpServer := &http.Server{
		Addr:              listener.Addr().String(),
		Handler:           handler,
		Protocols:         &protocols,
		ReadHeaderTimeout: 10 * time.Second,
	}
	shutdown.AddHttpServer(network.HttpListenerName, 0, httpServer)
	go func() {
		err := httpServer.Serve(listener)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			c.logger.ErrorContext(
				ctx,
				"MCP server failed",
				slog.Any("error", err),
			)
			shutdown.Start(1)
		}
	}()

	// Keep running till the shutdown sequence completes:
	c.logger.InfoContext(ctx, "Waiting for shutdown sequence to complete")
	return shutdown.Wait()
}

func parseRequestBodyLimit(value string) (int64, error) {
	quantity, err := resource.ParseQuantity(value)
	if err != nil {
		return 0, fmt.Errorf("invalid --mcp-request-body-limit %q: %w", value, err)
	}
	if quantity.IsZero() || quantity.Sign() < 0 {
		return 0, fmt.Errorf("--mcp-request-body-limit must be positive, got %q", value)
	}
	if quantity.CmpInt64(math.MaxInt64) > 0 {
		return 0, fmt.Errorf("--mcp-request-body-limit is too large, got %q", value)
	}
	return quantity.Value(), nil
}

func newMCPJWTValidator(logger *slog.Logger, jwksCache auth.JwksCache, resourceURL string) (auth.JwtValidator, error) {
	if resourceURL == "" {
		return nil, errors.New("OAuth resource URL is required for MCP token validation")
	}
	resourceURL, err := canonicalMCPResourceURL(resourceURL)
	if err != nil {
		return nil, err
	}
	return auth.NewJwtValidator().
		SetLogger(logger).
		SetJwksCache(jwksCache).
		SetExpirationLeeway(tokenExpirationLeeway).
		AddAudience(resourceURL).
		Build()
}

func canonicalMCPResourceURL(resourceURL string) (string, error) {
	parsed, err := url.Parse(resourceURL)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil ||
		(parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", errors.New("OAuth resource URL must be a root HTTPS URL without a query or fragment")
	}
	return strings.TrimSuffix(resourceURL, "/") + "/", nil
}

func canonicalOAuthAuthorizationServerURL(authorizationServer string) (string, error) {
	parsed, err := url.Parse(authorizationServer)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil ||
		parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", errors.New("OAuth authorization server must be an HTTPS issuer URL without a query or fragment")
	}
	return authorizationServer, nil
}

func validateOAuthAuthorizationServerURL(authorizationServer string, trustedIssuers []string) error {
	if _, err := canonicalOAuthAuthorizationServerURL(authorizationServer); err != nil {
		return err
	}
	if !slices.Contains(trustedIssuers, authorizationServer) {
		return errors.New("OAuth authorization server must be a configured trusted token issuer")
	}
	return nil
}

// newServer creates the MCP server and registers its tools.
func newServer(deps ServerDeps, endpoint string) *mcp.Server {
	resources := newResourceRegistry(deps)
	listResourceTypes := resources.listResourceTypes()
	getResourceTypes := resources.getResourceTypes()
	outcomeResourceTypes := resources.resourceTypes()
	server := mcp.NewServer(&mcp.Implementation{
		Name:    "osac-deployment-mcp",
		Version: version.Get(),
	}, &mcp.ServerOptions{
		Instructions: serverInstructions,
	})
	registry := newTypedToolRegistry(server)
	if deps.Logger == nil {
		deps.Logger = slog.Default()
	}
	registry.logger = deps.Logger
	server.AddReceivingMiddleware(registry.writeDiagnosticsMiddleware())
	registerReadTool(registry, &mcp.Tool{
		Name:        "check_connection",
		Description: "Use this tool to report the signed-in caller's identity and ComputeInstances List, Create, and Update permissions. It does not verify Get or Delete permissions.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Check OSAC MCP connection",
			ReadOnlyHint:    true,
			DestructiveHint: toolAnnotationBool(false),
			IdempotentHint:  true,
			OpenWorldHint:   toolAnnotationBool(true),
		},
		InputSchema:  compatibleToolSchema[CheckConnectionInput](),
		OutputSchema: compatibleToolSchema[CheckConnectionOutput](),
	}, handleCheckConnection(
		endpoint, resources, registry, deps.TenantsClient, deps.SelfSubjectAccessReviewsClient,
	))
	registerReadTool(registry, &mcp.Tool{
		Name: "list_resources",
		Description: "Use this tool to discover or compare tenant-visible OSAC deployment options and existing compute instances. " +
			"resource_type must be one of: " +
			supportedResourceTypesDescription(listResourceTypes) + ".",
		Annotations: &mcp.ToolAnnotations{
			Title:           "List OSAC deployment resources",
			ReadOnlyHint:    true,
			DestructiveHint: toolAnnotationBool(false),
			IdempotentHint:  true,
			OpenWorldHint:   toolAnnotationBool(true),
		},
		InputSchema:  resourceToolSchema[ListResourcesInput](listResourceTypes),
		OutputSchema: compatibleToolSchema[ListResourcesOutput](),
	}, handleListResources(resources))
	getResourceTool := &mcp.Tool{
		Name: "get_resource",
		Description: "Use this tool to inspect one selected resource, verify catalog or reference details, or report current compute instance state. " +
			"resource_type must be one of: " + supportedResourceTypesDescription(getResourceTypes) +
			". Only resource types with Get support are accepted by this tool.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Get OSAC deployment resource",
			ReadOnlyHint:    true,
			DestructiveHint: toolAnnotationBool(false),
			IdempotentHint:  true,
			OpenWorldHint:   toolAnnotationBool(true),
		},
		InputSchema:  resourceToolSchema[GetResourceInput](getResourceTypes),
		OutputSchema: compatibleToolSchema[GetResourceOutput](),
	}
	registerGetResourceTool(registry, getResourceTool, resources)
	registerReadTool(registry, &mcp.Tool{
		Name: "get_resource_outcome",
		Description: "Use this tool to inspect the current public outcome of one selected resource after a session ends. " +
			"It reports normalized lifecycle state, public conditions, timing, safe facts, explicit unknowns, and next actions. " +
			"Acceptance of an earlier request is never reported as readiness.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Get OSAC resource outcome",
			ReadOnlyHint:    true,
			DestructiveHint: toolAnnotationBool(false),
			IdempotentHint:  true,
			OpenWorldHint:   toolAnnotationBool(true),
		},
		InputSchema:  resourceToolSchema[GetResourceOutcomeInput](outcomeResourceTypes),
		OutputSchema: compatibleToolSchema[GetResourceOutcomeOutput](),
	}, handleGetResourceOutcome(resources))
	registerWriteTool(registry, &mcp.Tool{
		Name: "create_network_resource",
		Description: "Use this tool only after the user confirms the requested resource. Create a virtual_network with ipv4_cidr, " +
			"a subnet with virtual_network_id and ipv4_cidr, or a security_group with virtual_network_id and optional typed rules. " +
			"Use IDs from list_resources, canonical IPv4 CIDRs only, and snake_case fields. Supplying id requests an unsupported " +
			"in-place edit and never triggers Create, Update, or Delete. For a replacement, omit id from the create input; the " +
			"Create response returns the new resource ID. Make " +
			"each create, workload attachment, and delete a separate write so the host can review one write at a time. Workload " +
			"network attachments are immutable, so create a replacement workload to use a new attachment. Never infer deletion " +
			"of the old resource; delete_network_resource requires a separate explicit request after its dependents are removed. " +
			"Tenant default resources cannot be deleted individually; Fulfillment removes them only with the Tenant. " +
			"Creation is asynchronous and acceptance does not mean the resource is ready.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Create OSAC network resource",
			ReadOnlyHint:    false,
			DestructiveHint: toolAnnotationBool(false),
			IdempotentHint:  false,
			OpenWorldHint:   toolAnnotationBool(true),
		},
		InputSchema:  networkCreateToolSchema(),
		OutputSchema: compatibleToolSchema[CreateNetworkResourceOutput](),
	}, writeToolContract{Destructive: false, Idempotent: false}, handleCreateNetworkResource(
		deps.VirtualNetworksClient, deps.SubnetsClient, deps.SecurityGroupsClient,
	))
	registerWriteTool(registry, &mcp.Tool{
		Name: "expose_network_resource",
		Description: "Use this tool only after the user confirms the exact public exposure or outbound NAT change. " +
			"Create an external_ip from a provider-managed external_ip_pool_id, an external_ip_attachment for inbound " +
			"DNAT to exactly one compute_instance, cluster, or baremetal_instance, or a nat_gateway for outbound SNAT " +
			"from a virtual_network. Cluster attachments require cluster_endpoint api or ingress. Use IDs from " +
			"list_resources, snake_case fields, and canonical IPv4-capable resources only. Supplying id requests an " +
			"unsupported in-place edit. Creation is asynchronous and acceptance does not mean exposure is ready.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Expose OSAC network resource",
			ReadOnlyHint:    false,
			DestructiveHint: toolAnnotationBool(true),
			IdempotentHint:  false,
			OpenWorldHint:   toolAnnotationBool(true),
		},
		InputSchema:  compatibleToolSchema[ExposeNetworkResourceInput](),
		OutputSchema: compatibleToolSchema[ExposeNetworkResourceOutput](),
	}, writeToolContract{Destructive: true, Idempotent: false}, handleExposeNetworkResource(
		deps.ExternalIPsClient, deps.ExternalIPAttachmentsClient, deps.NATGatewaysClient,
	))
	registerWriteTool(registry, &mcp.Tool{
		Name: "delete_network_resource",
		Description: "Use this tool only when the user explicitly requests deletion or cleanup; deletion is never inferred from a replacement. " +
			"Deletes exactly one named virtual_network, subnet, security_group, external_ip, external_ip_attachment, or nat_gateway by ID. " +
			"Dependencies must be removed first; " +
			"a dependency conflict leaves the resource available for inspection, and this tool never cascades. " +
			"Tenant default resources cannot be deleted individually; Fulfillment removes them only with the Tenant.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Delete OSAC network resource",
			ReadOnlyHint:    false,
			DestructiveHint: toolAnnotationBool(true),
			IdempotentHint:  false,
			OpenWorldHint:   toolAnnotationBool(true),
		},
		InputSchema:  compatibleToolSchema[DeleteNetworkResourceInput](),
		OutputSchema: compatibleToolSchema[DeleteNetworkResourceOutput](),
	}, writeToolContract{Destructive: true, Idempotent: false}, handleDeleteNetworkResource(
		deps.VirtualNetworksClient, deps.SubnetsClient, deps.SecurityGroupsClient,
		deps.ExternalIPsClient, deps.ExternalIPAttachmentsClient, deps.NATGatewaysClient,
	))
	registerWriteTool(registry, &mcp.Tool{
		Name: "create_compute_instance",
		Description: "Use this tool only after the user confirms the requested VM and you have inspected the catalog item and any selected " +
			"override resources. Use this tool's snake_case fields and resource IDs, not get_resource's camelCase reference objects. " +
			"Select disk_image_id from list_resources(disk_image) when the catalog or template does not supply an image, and " +
			"project_id from list_resources(project) when the VM should not use the caller's default Project. " +
			"For a disk override, boot_disk uses size_gib and/or storage_tier_id (a string ID), not a nested storageTier object. " +
			"If overriding networking, network_attachments must contain maximum one object with subnet_id and " +
			"optional security_group_ids, not an array of subnet ID strings. Creates a compute instance asynchronously; " +
			"acceptance does not mean the VM is ready.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Create OSAC compute instance",
			ReadOnlyHint:    false,
			DestructiveHint: toolAnnotationBool(false),
			IdempotentHint:  false,
			OpenWorldHint:   toolAnnotationBool(true),
		},
		InputSchema:  compatibleToolSchema[CreateComputeInstanceInput](),
		OutputSchema: compatibleToolSchema[CreateComputeInstanceOutput](),
	}, writeToolContract{Destructive: false, Idempotent: false}, handleCreateComputeInstance(newComputeInstanceClients(deps)))
	registerWriteTool(registry, &mcp.Tool{
		Name: "update_compute_instance",
		Description: "Use this tool only after the user confirms the requested VM changes and you have the current " +
			"metadata.version from get_resource. Supported fields are " +
			"instance_type_id and run_strategy; boot disk, display name, description, networking, image, credential, " +
			"and status fields are rejected. The update is applied asynchronously and acceptance does not mean " +
			"the VM is ready.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Update OSAC compute instance",
			ReadOnlyHint:    false,
			DestructiveHint: toolAnnotationBool(true),
			IdempotentHint:  false,
			OpenWorldHint:   toolAnnotationBool(true),
		},
		InputSchema:  computeInstanceUpdateToolSchema(),
		OutputSchema: compatibleToolSchema[UpdateComputeInstanceOutput](),
	}, writeToolContract{Destructive: true, Idempotent: false}, handleUpdateComputeInstance(newComputeInstanceClients(deps)))
	registerWriteTool(registry, &mcp.Tool{
		Name: "set_compute_instance_power",
		Description: "Use this tool only after the user confirms the requested VM power change and you have the current " +
			"metadata.version from get_resource. action is start or stop; start sets run_strategy to ALWAYS and stop " +
			"sets it to HALTED. The public update is asynchronous and acceptance does not mean the VM is ready.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Set OSAC compute instance power",
			ReadOnlyHint:    false,
			DestructiveHint: toolAnnotationBool(false),
			IdempotentHint:  true,
			OpenWorldHint:   toolAnnotationBool(true),
		},
		InputSchema:  computeInstancePowerToolSchema(),
		OutputSchema: compatibleToolSchema[SetComputeInstancePowerOutput](),
	}, writeToolContract{Destructive: false, Idempotent: true}, handleSetComputeInstancePower(newComputeInstanceClients(deps)))
	registerWriteTool(registry, &mcp.Tool{
		Name: "restart_compute_instance",
		Description: "Use this tool only when the user explicitly requests a VM restart and you have the current " +
			"metadata.version from get_resource. This tool generates the restart trigger timestamp and sends one " +
			"optimistically locked public update. The restart is asynchronous and acceptance does not mean the " +
			"VM is ready.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Restart OSAC compute instance",
			ReadOnlyHint:    false,
			DestructiveHint: toolAnnotationBool(true),
			IdempotentHint:  false,
			OpenWorldHint:   toolAnnotationBool(true),
		},
		InputSchema:  computeInstanceRestartToolSchema(),
		OutputSchema: compatibleToolSchema[RestartComputeInstanceOutput](),
	}, writeToolContract{Destructive: true, Idempotent: false}, handleRestartComputeInstance(deps.ComputeInstancesClient))
	registerWriteTool(registry, &mcp.Tool{
		Name: "delete_compute_instance",
		Description: "Use this tool only when the user explicitly requests deletion or cleanup. Deletes a compute instance by ID " +
			"asynchronously.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Delete OSAC compute instance",
			ReadOnlyHint:    false,
			DestructiveHint: toolAnnotationBool(true),
			IdempotentHint:  false,
			OpenWorldHint:   toolAnnotationBool(true),
		},
		InputSchema:  compatibleToolSchema[DeleteComputeInstanceInput](),
		OutputSchema: compatibleToolSchema[DeleteComputeInstanceOutput](),
	}, writeToolContract{Destructive: true, Idempotent: false}, handleDeleteComputeInstance(deps.ComputeInstancesClient))
	registerWriteTool(registry, &mcp.Tool{
		Name: "create_project",
		Description: "Use this tool only after the user confirms the requested Project. The signed-in caller's existing tenant " +
			"and permissions are used; this tool does not accept tenant, identity, hierarchy, or membership fields.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Create OSAC project",
			ReadOnlyHint:    false,
			DestructiveHint: toolAnnotationBool(false),
			IdempotentHint:  false,
			OpenWorldHint:   toolAnnotationBool(true),
		},
		InputSchema:  compatibleToolSchema[CreateProjectInput](),
		OutputSchema: compatibleToolSchema[ProjectOutput](),
	}, writeToolContract{Destructive: false, Idempotent: false}, handleCreateProject(deps.ProjectsClient))
	registerWriteTool(registry, &mcp.Tool{
		Name: "update_project",
		Description: "Use this tool only after the user confirms the requested Project changes. Supported fields are title and " +
			"description; identity, tenant, hierarchy, membership, status, and all other fields are rejected. Each field is " +
			"updated independently and the public API uses last-write-wins for a later update to the same field; this tool " +
			"does not provide a stale-version conflict guarantee.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Update OSAC project",
			ReadOnlyHint:    false,
			DestructiveHint: toolAnnotationBool(true),
			IdempotentHint:  false,
			OpenWorldHint:   toolAnnotationBool(true),
		},
		InputSchema:  compatibleToolSchema[UpdateProjectInput](),
		OutputSchema: compatibleToolSchema[ProjectOutput](),
	}, writeToolContract{Destructive: true, Idempotent: false}, handleUpdateProject(deps.ProjectsClient))
	registerWriteTool(registry, &mcp.Tool{
		Name: "create_catalog_offering",
		Description: "Use this tool only after the user confirms the requested unpublished catalog offering. " +
			"Supported kinds are compute_instance, cluster, and bare_metal_instance; the template ID must be " +
			"caller-visible. Set template_tenant to shared for a shared template; omit it for a template " +
			"in the caller's tenant. " +
			"Publication is a separate tool.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Create OSAC catalog offering",
			ReadOnlyHint:    false,
			DestructiveHint: toolAnnotationBool(false),
			IdempotentHint:  false,
			OpenWorldHint:   toolAnnotationBool(true),
		},
		InputSchema:  catalogOfferingToolSchema[CreateCatalogOfferingInput](),
		OutputSchema: compatibleToolSchema[CatalogOfferingOutput](),
	}, writeToolContract{Destructive: false, Idempotent: false}, handleCreateCatalogOffering(newCatalogOfferingClients(deps)))
	registerWriteTool(registry, &mcp.Tool{
		Name: "update_catalog_offering",
		Description: "Use this tool only after the user confirms the requested catalog offering changes and has " +
			"the current metadata.version. Supported fields are title and description; publication and deletion " +
			"are separate tools.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Update OSAC catalog offering",
			ReadOnlyHint:    false,
			DestructiveHint: toolAnnotationBool(true),
			IdempotentHint:  false,
			OpenWorldHint:   toolAnnotationBool(true),
		},
		InputSchema:  catalogOfferingToolSchema[UpdateCatalogOfferingInput](),
		OutputSchema: compatibleToolSchema[CatalogOfferingOutput](),
	}, writeToolContract{Destructive: true, Idempotent: false}, handleUpdateCatalogOffering(newCatalogOfferingClients(deps)))
	registerWriteTool(registry, &mcp.Tool{
		Name: "publish_catalog_offering",
		Description: "Use this tool only after the user explicitly confirms publication of the exact catalog " +
			"offering. Publication changes what eligible callers may request and is separate from update and delete.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Publish OSAC catalog offering",
			ReadOnlyHint:    false,
			DestructiveHint: toolAnnotationBool(true),
			IdempotentHint:  false,
			OpenWorldHint:   toolAnnotationBool(true),
		},
		InputSchema:  catalogOfferingToolSchema[PublishCatalogOfferingInput](),
		OutputSchema: compatibleToolSchema[CatalogOfferingOutput](),
	}, writeToolContract{Destructive: true, Idempotent: false}, handlePublishCatalogOffering(newCatalogOfferingClients(deps)))
	registerWriteTool(registry, &mcp.Tool{
		Name:        "delete_catalog_offering",
		Description: "Use this tool only when the user explicitly requests deletion of the exact catalog offering.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Delete OSAC catalog offering",
			ReadOnlyHint:    false,
			DestructiveHint: toolAnnotationBool(true),
			IdempotentHint:  false,
			OpenWorldHint:   toolAnnotationBool(true),
		},
		InputSchema:  catalogOfferingToolSchema[DeleteCatalogOfferingInput](),
		OutputSchema: compatibleToolSchema[DeleteCatalogOfferingOutput](),
	}, writeToolContract{Destructive: true, Idempotent: false}, handleDeleteCatalogOffering(newCatalogOfferingClients(deps)))
	return server
}

type typedToolRegistry struct {
	server     *mcp.Server
	logger     *slog.Logger
	registered map[string]struct{}
	writeTools map[string]struct{}
}

type toolAnnotationContract struct {
	readOnly    bool
	destructive bool
	idempotent  bool
}

type writeToolContract struct {
	Destructive bool
	Idempotent  bool
}

func newTypedToolRegistry(server *mcp.Server) typedToolRegistry {
	return typedToolRegistry{
		server:     server,
		registered: make(map[string]struct{}),
		writeTools: make(map[string]struct{}),
	}
}

func (r typedToolRegistry) toolNames() []string {
	names := make([]string, 0, len(r.registered))
	for name := range r.registered {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func registerReadTool[In any, Out any](
	registry typedToolRegistry, tool *mcp.Tool, handler mcp.ToolHandlerFor[In, Out],
) {
	registerTypedTool(registry, tool, toolAnnotationContract{readOnly: true, idempotent: true}, handler)
}

func registerGetResourceTool(registry typedToolRegistry, tool *mcp.Tool, resources resourceRegistry) {
	registry.validateTool(tool, toolAnnotationContract{readOnly: true, idempotent: true})
	if _, exists := registry.registered[tool.Name]; exists {
		panic(fmt.Sprintf("MCP tool %q is already registered", tool.Name))
	}
	registry.server.AddTool(tool, withToolRequestDeadline(handleGetResourceTool(resources)))
	registry.registered[tool.Name] = struct{}{}
}

func registerWriteTool[In any, Out any](
	registry typedToolRegistry, tool *mcp.Tool, contract writeToolContract, handler mcp.ToolHandlerFor[In, Out],
) {
	handler = withWriteDiagnostics(registry.logger, tool.Name, handler)
	registerTypedTool(registry, tool, toolAnnotationContract{
		destructive: contract.Destructive,
		idempotent:  contract.Idempotent,
	}, handler)
	registry.writeTools[tool.Name] = struct{}{}
}

func registerTypedTool[In any, Out any](
	r typedToolRegistry, tool *mcp.Tool, contract toolAnnotationContract, handler mcp.ToolHandlerFor[In, Out],
) {
	r.validateTool(tool, contract)
	if handler == nil {
		panic("typed MCP tool handler is nil")
	}
	if _, exists := r.registered[tool.Name]; exists {
		panic(fmt.Sprintf("typed MCP tool %q is already registered", tool.Name))
	}
	mcp.AddTool(r.server, tool, withTypedToolRequestDeadline(handler))
	r.registered[tool.Name] = struct{}{}
}

func withTypedToolRequestDeadline[In any, Out any](
	handler mcp.ToolHandlerFor[In, Out],
) mcp.ToolHandlerFor[In, Out] {
	return func(ctx context.Context, req *mcp.CallToolRequest, input In) (*mcp.CallToolResult, Out, error) {
		ctx, cancel := toolRequestContext(ctx, req)
		defer cancel()
		return handler(ctx, req, input)
	}
}

func withToolRequestDeadline(handler mcp.ToolHandler) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		ctx, cancel := toolRequestContext(ctx, req)
		defer cancel()
		return handler(ctx, req)
	}
}

func toolRequestContext(ctx context.Context, req *mcp.CallToolRequest) (context.Context, context.CancelFunc) {
	if req == nil || req.Extra == nil {
		return context.WithCancel(ctx)
	}
	deadline, err := time.Parse(time.RFC3339Nano, req.Extra.Header.Get(mcpRequestDeadlineHeader))
	if err != nil {
		return context.WithCancel(ctx)
	}
	return context.WithDeadline(ctx, deadline)
}

func (r typedToolRegistry) validateTool(tool *mcp.Tool, contract toolAnnotationContract) {
	if r.server == nil {
		panic("typed MCP tool server is nil")
	}
	if tool == nil || tool.Name == "" || tool.Description == "" ||
		!toolSchemaPresent(tool.InputSchema) || !toolSchemaPresent(tool.OutputSchema) {
		panic("typed MCP tool metadata is incomplete")
	}
	annotations := tool.Annotations
	if annotations == nil || annotations.Title == "" ||
		annotations.DestructiveHint == nil || annotations.OpenWorldHint == nil {
		panic("typed MCP tool annotations are incomplete")
	}
	if annotations.ReadOnlyHint != contract.readOnly ||
		*annotations.DestructiveHint != contract.destructive ||
		annotations.IdempotentHint != contract.idempotent ||
		!*annotations.OpenWorldHint {
		panic("typed MCP tool annotation tuple is unsafe")
	}
}

func toolSchemaPresent(schema any) bool {
	if schema == nil {
		return false
	}
	if rawSchema, ok := schema.(json.RawMessage); ok {
		return len(rawSchema) != 0
	}
	return true
}

func toolAnnotationBool(value bool) *bool {
	return &value
}

// compatibleToolSchema converts inferred multi-type schemas to anyOf branches.
// Several MCP hosts reject JSON Schema's otherwise-valid array form
// of type, while accepting the equivalent anyOf representation.
func compatibleToolSchema[T any]() json.RawMessage {
	schema, err := jsonschema.For[T](nil)
	if err != nil {
		panic(fmt.Errorf("infer tool schema: %w", err))
	}
	encoded, err := json.Marshal(schema)
	if err != nil {
		panic(fmt.Errorf("encode tool schema: %w", err))
	}
	var document any
	if err := json.Unmarshal(encoded, &document); err != nil {
		panic(fmt.Errorf("decode tool schema: %w", err))
	}
	normalizeMultiTypeSchemas(document)
	encoded, err = json.Marshal(document)
	if err != nil {
		panic(fmt.Errorf("encode compatible tool schema: %w", err))
	}
	return encoded
}

func resourceToolSchema[T any](supportedResourceTypes []ResourceType) json.RawMessage {
	return withToolSchemaProperties(
		compatibleToolSchema[T](),
		"resource",
		func(properties map[string]any) {
			resourceType, ok := properties["resource_type"].(map[string]any)
			if !ok {
				panic("resource tool schema has no resource_type property")
			}
			resourceTypes := make([]string, len(supportedResourceTypes))
			for index, resourceType := range supportedResourceTypes {
				resourceTypes[index] = string(resourceType)
			}
			resourceType["enum"] = resourceTypes
			if offset, ok := properties["offset"].(map[string]any); ok {
				offset["minimum"] = 0
			}
			if pageSize, ok := properties["page_size"].(map[string]any); ok {
				pageSize["minimum"] = 0 // Zero selects the default page size.
				pageSize["maximum"] = maxResourcePageSize
			}
		},
	)
}

func computeInstanceUpdateToolSchema() json.RawMessage {
	return withToolSchemaProperties(
		compatibleToolSchema[UpdateComputeInstanceInput](),
		"compute instance update",
		func(properties map[string]any) {
			version, ok := properties["version"].(map[string]any)
			if !ok {
				panic("compute instance update tool schema has no version property")
			}
			version["minimum"] = 1
		},
	)
}

// catalogOfferingToolSchema constrains offering kinds and optimistic versions.
func catalogOfferingToolSchema[T any]() json.RawMessage {
	return withToolSchemaProperties(
		compatibleToolSchema[T](),
		"catalog offering",
		func(properties map[string]any) {
			kind, ok := properties["kind"].(map[string]any)
			if !ok {
				panic("catalog offering tool schema has no kind property")
			}
			kind["enum"] = []string{
				string(CatalogOfferingKindComputeInstance),
				string(CatalogOfferingKindCluster),
				string(CatalogOfferingKindBareMetalInstance),
			}
			if version, ok := properties["version"].(map[string]any); ok {
				version["minimum"] = 0
			}
		},
	)
}

func networkCreateToolSchema() json.RawMessage {
	return withToolSchemaProperties(
		compatibleToolSchema[CreateNetworkResourceInput](),
		"network create",
		func(properties map[string]any) {
			for _, name := range []string{"ingress_rules", "egress_rules"} {
				property, ok := properties[name].(map[string]any)
				if !ok {
					panic(fmt.Sprintf("network create tool schema has no %s property", name))
				}
				property["maxItems"] = maxNetworkSecurityRules
			}
		},
	)
}

// computeInstancePowerToolSchema returns a schema for versioned start and stop requests.
func computeInstancePowerToolSchema() json.RawMessage {
	return withToolSchemaProperties(
		compatibleToolSchema[SetComputeInstancePowerInput](),
		"compute instance power",
		func(properties map[string]any) {
			version, ok := properties["version"].(map[string]any)
			if !ok {
				panic("compute instance power tool schema has no version property")
			}
			version["minimum"] = 1
			action, ok := properties["action"].(map[string]any)
			if !ok {
				panic("compute instance power tool schema has no action property")
			}
			action["enum"] = []string{"start", "stop"}
		},
	)
}

// computeInstanceRestartToolSchema returns a schema for versioned restart requests.
func computeInstanceRestartToolSchema() json.RawMessage {
	return withToolSchemaProperties(
		compatibleToolSchema[RestartComputeInstanceInput](),
		"compute instance restart",
		func(properties map[string]any) {
			version, ok := properties["version"].(map[string]any)
			if !ok {
				panic("compute instance restart tool schema has no version property")
			}
			version["minimum"] = 1
		},
	)
}

func withToolSchemaProperties(
	schema json.RawMessage, toolName string, mutate func(properties map[string]any),
) json.RawMessage {
	var document map[string]any
	if err := json.Unmarshal(schema, &document); err != nil {
		panic(fmt.Errorf("decode %s tool schema: %w", toolName, err))
	}
	properties, ok := document["properties"].(map[string]any)
	if !ok {
		panic(fmt.Sprintf("%s tool schema has no properties", toolName))
	}
	mutate(properties)
	encoded, err := json.Marshal(document)
	if err != nil {
		panic(fmt.Errorf("encode %s tool schema: %w", toolName, err))
	}
	return encoded
}

func normalizeMultiTypeSchemas(value any) {
	switch typed := value.(type) {
	case map[string]any:
		for _, child := range typed {
			normalizeMultiTypeSchemas(child)
		}
		types, ok := typed["type"].([]any)
		if !ok || len(types) < 2 {
			return
		}
		branches := make([]any, 0, len(types))
		for _, typ := range types {
			branches = append(branches, map[string]any{"type": typ})
		}
		delete(typed, "type")
		typed["anyOf"] = branches
	case []any:
		for _, child := range typed {
			normalizeMultiTypeSchemas(child)
		}
	}
}

// oauthProtectedResourcePath is where the RFC 9728 protected-resource-metadata document is served, when OAuth
// discovery is configured. A spec-compliant MCP client that receives a 401 with this path in the WWW-Authenticate
// header's resource_metadata hint fetches it to learn which Authorization Server protects this resource, then
// drives a real interactive browser login on its own — no manual bearer-token configuration needed.
const oauthProtectedResourcePath = "/.well-known/oauth-protected-resource"

// NewHandler builds the MCP HTTP handler with bearer-token authentication and optional OAuth resource discovery.
func NewHandler(
	deps ServerDeps,
	validator auth.JwtValidator,
	oauthAuthorizationServer, oauthResourceURL string,
	exchanger TokenExchanger,
	options ...HandlerOption,
) (http.Handler, error) {
	return NewHandlerWithOptions(deps, validator, oauthAuthorizationServer, oauthResourceURL, exchanger, options...)
}

// NewHandlerWithOptions builds the MCP HTTP handler with custom runtime limits.
func NewHandlerWithOptions(
	deps ServerDeps,
	validator auth.JwtValidator,
	oauthAuthorizationServer, oauthResourceURL string,
	exchanger TokenExchanger,
	options ...HandlerOption,
) (http.Handler, error) {
	if exchanger == nil {
		return nil, errors.New("MCP token exchanger is required")
	}
	if (oauthAuthorizationServer == "") != (oauthResourceURL == "") {
		return nil, errors.New(
			"'--oauth-authorization-server' and '--oauth-resource-url' must be set together, or not at all",
		)
	}
	if oauthResourceURL != "" {
		var err error
		oauthResourceURL, err = canonicalMCPResourceURL(oauthResourceURL)
		if err != nil {
			return nil, fmt.Errorf("'--oauth-resource-url': %w", err)
		}
	}
	if oauthAuthorizationServer != "" {
		if _, err := canonicalOAuthAuthorizationServerURL(oauthAuthorizationServer); err != nil {
			return nil, fmt.Errorf("'--oauth-authorization-server': %w", err)
		}
	}
	server := newServer(deps, oauthResourceURL)
	config := handlerConfig{runtimeLimits: RuntimeLimits{
		RequestBodySize: 1024 * 1024,
		Concurrency:     100,
		Timeout:         30 * time.Second,
	}}
	for _, option := range options {
		option(&config)
	}
	limits := config.runtimeLimits
	if limits.RequestBodySize <= 0 {
		return nil, errors.New("MCP request body limit must be positive")
	}
	if limits.Concurrency <= 0 {
		return nil, errors.New("MCP concurrency limit must be positive")
	}
	if limits.Timeout <= 0 {
		return nil, errors.New("MCP request timeout must be positive")
	}
	streamableHandler := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{
			Stateless:                    true,
			MaxRequestBodyBytes:          limits.RequestBodySize,
			PropagateRequestCancellation: true,
		},
	)
	var resourceMetadataURL string
	if oauthResourceURL != "" {
		resourceMetadataURL = strings.TrimSuffix(oauthResourceURL, "/") + oauthProtectedResourcePath
	}
	authenticatedHandler := sdkauth.RequireBearerToken(newTokenVerifier(validator, exchanger), &sdkauth.RequireBearerTokenOptions{
		// Matches the JWT validator's own expiration leeway, so the SDK's independent expiration check
		// doesn't reject tokens the validator itself still considers valid.
		ClockSkew:           tokenExpirationLeeway,
		ResourceMetadataURL: resourceMetadataURL,
	})(streamableHandler)
	servingHandler := http.Handler(authenticatedHandler)
	if oauthAuthorizationServer != "" {
		// The metadata document itself must never require the very bearer token clients are trying to discover how to
		// obtain, so it's mounted unauthenticated, on a mux alongside (not wrapped by) the authenticated MCP endpoint.
		mux := http.NewServeMux()
		mux.Handle(oauthProtectedResourcePath, sdkauth.ProtectedResourceMetadataHandler(&oauthex.ProtectedResourceMetadata{
			Resource:             oauthResourceURL,
			AuthorizationServers: []string{oauthAuthorizationServer},
		}))
		mux.Handle("/", authenticatedHandler)
		servingHandler = mux
	}
	servingHandler = newAdmissionMiddleware(limits.Concurrency)(servingHandler)
	if config.handlerWrapper != nil {
		servingHandler = config.handlerWrapper(servingHandler)
	}
	return newRequestDeadlineMiddleware(limits.Timeout)(servingHandler), nil
}

const mcpRequestDeadlineHeader = "X-OSAC-MCP-Request-Deadline"

func newRequestDeadlineMiddleware(timeout time.Duration) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			responseController := http.NewResponseController(writer)
			deadline := time.Now().Add(timeout)
			request.Header.Set(mcpRequestDeadlineHeader, deadline.UTC().Format(time.RFC3339Nano))
			if err := responseController.SetReadDeadline(deadline); err != nil &&
				!errors.Is(err, http.ErrNotSupported) {
				http.Error(writer, "MCP server cannot set a request deadline", http.StatusInternalServerError)
				return
			}
			if err := responseController.SetWriteDeadline(deadline); err != nil &&
				!errors.Is(err, http.ErrNotSupported) {
				http.Error(writer, "MCP server cannot set a response deadline", http.StatusInternalServerError)
				return
			}
			ctx, cancel := context.WithTimeout(request.Context(), timeout)
			defer cancel()
			next.ServeHTTP(writer, request.WithContext(ctx))
		})
	}
}

func newAdmissionMiddleware(maxConcurrency int) func(http.Handler) http.Handler {
	inFlight := make(chan struct{}, maxConcurrency)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			select {
			case inFlight <- struct{}{}:
				defer func() { <-inFlight }()
			default:
				writer.Header().Set("Retry-After", "1")
				http.Error(writer, "MCP server is busy", http.StatusServiceUnavailable)
				return
			}
			next.ServeHTTP(writer, request)
		})
	}
}

const exchangeTokenExtraKey = "exchange_token"

type apiTokenSource func(context.Context) (string, error)

// newTokenVerifier adapts an auth.JwtValidator to the shape the MCP SDK's bearer-token middleware requires.
func newTokenVerifier(validator auth.JwtValidator, exchanger TokenExchanger) sdkauth.TokenVerifier {
	return func(ctx context.Context, token string, _ *http.Request) (*sdkauth.TokenInfo, error) {
		parsed, err := validator.Validate(ctx, token)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", sdkauth.ErrInvalidToken, err)
		}
		caller, err := safeCallerContextFromToken(parsed)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", sdkauth.ErrInvalidToken, err)
		}
		expiration, err := parsed.Claims.GetExpirationTime()
		if err != nil || expiration == nil {
			return nil, fmt.Errorf("%w: token has no expiration claim", sdkauth.ErrInvalidToken)
		}
		return &sdkauth.TokenInfo{
			UserID:     caller.Subject,
			Expiration: expiration.Time,
			Extra: map[string]any{
				callerContextExtraKey: caller,
				exchangeTokenExtraKey: apiTokenSource(func(ctx context.Context) (string, error) {
					return exchanger.Exchange(ctx, token, parsed)
				}),
			},
		}, nil
	}
}

// forwardAPIToken exchanges the caller's MCP token once for this tool call and attaches only the API token.
func forwardAPIToken(ctx context.Context, req *mcp.CallToolRequest) (context.Context, error) {
	requestID := newToolRequestID()
	if req == nil || req.Extra == nil || req.Extra.TokenInfo == nil {
		return nil, safeTokenExchangeErrorWithRequestID(errors.New("MCP caller token is missing"), requestID)
	}
	source, ok := req.Extra.TokenInfo.Extra[exchangeTokenExtraKey].(apiTokenSource)
	if !ok || source == nil {
		return nil, safeTokenExchangeErrorWithRequestID(
			errors.New("MCP caller token exchange is unavailable"), requestID,
		)
	}
	apiToken, err := source(withToolRequestID(ctx, requestID))
	if err != nil {
		return nil, safeTokenExchangeErrorWithRequestID(err, requestID)
	}
	if apiToken == "" {
		return nil, safeTokenExchangeErrorWithRequestID(
			errors.New("OAuth token exchange returned no API token"), requestID,
		)
	}
	return metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+apiToken), nil
}

// userAgent is the user agent string for the MCP server.
const userAgent = "fulfillment-mcp-server"

const shortHelp = `Starts the MCP server`

const longHelp = `
Starts the MCP server.

**Experimental.** This command exposes a subset of the fulfillment-service API as Model
Context Protocol tools, for use by AI agents. Its tool set and transport are subject to
change without notice.
`

const trustedTokenIssuersFlagHelp = `
_ISSUERS_ - Comma separated list of token issuers that are trusted to authenticate callers.
`

const caFileFlagHelp = `
_FILE|DIRECTORY_ - File or directory containing trusted CA certificates.
`

const oauthAuthorizationServerFlagHelp = `
_URL_ - Issuer URL of the OAuth authorization server (Keycloak realm) that protects this MCP server, advertised via
RFC 9728 protected-resource-metadata discovery so spec-compliant MCP clients (e.g. Cursor, Claude Desktop) can drive
a real interactive login instead of requiring a manually configured bearer token. Must be set together with
{{ bt }}--oauth-resource-url{{ bt }}, or not at all.
`

const oauthResourceURLFlagHelp = `
_URL_ - This MCP server's own canonical externally-reachable URL, advertised as the "resource" in the protected-
resource-metadata document. Must be set together with {{ bt }}--oauth-authorization-server{{ bt }}, or not at all.
`
