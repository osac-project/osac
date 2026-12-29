/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package restgateway

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"syscall"
	"time"

	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"github.com/pkg/errors"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"google.golang.org/grpc"
	healthv1 "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/osac-project/osac/fulfillment-service/internal/delegation"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	"github.com/osac-project/osac/fulfillment-service/internal/network"
	"github.com/osac-project/osac/fulfillment-service/internal/servers"
	"github.com/osac-project/osac/fulfillment-service/internal/services"
	shtdwn "github.com/osac-project/osac/fulfillment-service/internal/shutdown"
	"github.com/osac-project/osac/fulfillment-service/internal/trust"
	"github.com/osac-project/osac/fulfillment-service/internal/version"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// Cmd creates and returns the `start rest-gateway` command.
func Cmd() *cobra.Command {
	runner := &runnerContext{}
	command := &cobra.Command{
		Use:                   "rest-gateway [FLAG...]",
		Short:                 shortHelp,
		Long:                  longHelp,
		DisableFlagsInUseLine: true,
		Args:                  cobra.NoArgs,
		RunE:                  runner.run,
	}
	flags := command.Flags()
	network.AddListenerFlags(flags, network.HttpListenerName, network.DefaultHttpAddress)
	network.AddListenerFlags(flags, network.MetricsListenerName, network.DefaultMetricsAddress)
	network.AddCorsFlags(flags, network.HttpListenerName)
	flags.StringVar(&runner.args.delegatedAddress, "delegated-grpc-address", "", "Dedicated TLS backend for delegated workloads (host:port).")
	network.AddGrpcClientFlags(flags, network.GrpcClientName, network.DefaultGrpcAddress)
	flags.StringArrayVar(
		&runner.args.caFiles,
		"ca-file",
		[]string{},
		caFileFlagHelp,
	)
	runner.args.services = services.RegisterFlags(flags)
	return command
}

// runnerContext contains the data and logic needed to run the `start rest-gateway` command.
type runnerContext struct {
	logger       *slog.Logger
	flags        *pflag.FlagSet
	grpcClient   *grpc.ClientConn
	healthClient healthv1.HealthClient
	args         struct {
		delegatedAddress string
		caFiles          []string
		tokenFile        string
		services         *services.Flags
	}
}

// run runs the `start rest-gateway` command.
func (c *runnerContext) run(cmd *cobra.Command, argv []string) error {
	// Apply service flag defaults and validate (before context creation to avoid cancel leak):
	c.args.services.EnableAllIfNoneSet(cmd.Flags())
	if err := c.args.services.Validate(); err != nil {
		return fmt.Errorf("invalid service flags: %w", err)
	}

	// Get the context:
	ctx, cancel := context.WithCancel(cmd.Context())

	// Get the dependencies from the context:
	c.logger = logging.LoggerFromContext(ctx)
	c.logger.InfoContext(ctx, "Service enablement",
		slog.Any("enabled", c.args.services.EnabledServices()),
		slog.Bool("quota", c.args.services.Quota),
	)

	// Save the flags:
	c.flags = cmd.Flags()

	// prepare the metrics registerer:
	metricsRegisterer := prometheus.DefaultRegisterer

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
	c.logger.InfoContext(ctx, "Creating REST gateway listener")
	gwListener, err := network.NewListener().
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

	// Calculate the user agent:
	c.logger.InfoContext(ctx, "Calculating user agent")
	userAgent := fmt.Sprintf("%s/%s", userAgent, version.Get())

	// Create the gRPC client:
	c.logger.InfoContext(ctx, "Creating gRPC client")
	c.grpcClient, err = network.NewGrpcClient().
		SetLogger(c.logger).
		SetFlags(c.flags, network.GrpcClientName).
		SetCaPool(caPool).
		SetUserAgent(userAgent).
		SetMetricsSubsystem("outbound").
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return err
	}

	// Create the gateway multiplexer:
	c.logger.InfoContext(ctx, "Creating REST gateway server")
	gatewayMux := newGatewayMux()

	// Register the public and private API service handlers:
	err = c.registerHandlers(ctx, gatewayMux)
	if err != nil {
		return err
	}

	// Add the health endpoint:
	c.logger.InfoContext(ctx, "Adding health endpoint")
	c.healthClient = healthv1.NewHealthClient(c.grpcClient)
	err = gatewayMux.HandlePath(http.MethodGet, "/healthz", c.handleHealth)
	if err != nil {
		return fmt.Errorf("failed to register health endpoint: %w", err)
	}

	// Add the CORS support:
	corsMiddleware, err := network.NewCorsMiddleware().
		SetLogger(c.logger).
		SetFlags(c.flags, network.HttpListenerName).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create CORS middleware: %w", err)
	}
	var routes http.Handler = gatewayMux
	if address := c.args.delegatedAddress; address != "" {
		conn, err := network.NewGrpcClient().SetLogger(c.logger).SetAddress(address).
			AddUnaryInterceptor(delegation.UnaryClient).AddStreamInterceptor(delegation.RejectStream).
			SetCaPool(caPool).SetUserAgent(userAgent).Build()
		if err != nil {
			return fmt.Errorf("creating delegated gRPC client: %w", err)
		}
		defer conn.Close()
		if strings.EqualFold(conn.CanonicalTarget(), c.grpcClient.CanonicalTarget()) {
			return errors.New("delegated requests require a separate gRPC listener")
		}
		routes, err = withDelegatedRoutes(ctx, gatewayMux, conn)
		if err != nil {
			return err
		}
	}
	handler := corsMiddleware(routes)

	// Create the metrics server:
	c.logger.InfoContext(ctx, "Creating metrics listener")
	metricsListener, err := network.NewListener().
		SetLogger(c.logger).
		SetFlags(c.flags, network.MetricsListenerName).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create metrics listener: %w", err)
	}

	// Start the metrics server:
	c.logger.InfoContext(
		ctx,
		"Starting metrics server",
		slog.String("address", metricsListener.Addr().String()),
	)
	metricsServer := &http.Server{
		Addr:              metricsListener.Addr().String(),
		Handler:           promhttp.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	go func() {
		err := metricsServer.Serve(metricsListener)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			c.logger.ErrorContext(
				ctx,
				"Metrics server failed",
				slog.Any("error", err),
			)
		}
	}()
	shutdown.AddHttpServer(network.MetricsListenerName, 0, metricsServer)

	// Start serving:
	c.logger.InfoContext(
		ctx,
		"Start serving",
		slog.String("address", gwListener.Addr().String()),
	)
	var protocols http.Protocols
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(true)
	http1Server := &http.Server{
		Addr:              gwListener.Addr().String(),
		Handler:           handler,
		Protocols:         &protocols,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		err := http1Server.Serve(gwListener)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			c.logger.ErrorContext(
				ctx,
				"REST gateway server failed",
				slog.Any("error", err),
			)
		}
	}()
	shutdown.AddHttpServer(network.HttpListenerName, 0, http1Server)

	// Keep running till the shutdown sequence cancels the context:
	c.logger.InfoContext(ctx, "Waiting for shutdown to sequence to complete")
	return shutdown.Wait()
}

func gatewayMarshalerOption() runtime.ServeMuxOption {
	return runtime.WithMarshalerOption(runtime.MIMEWildcard, &runtime.HTTPBodyMarshaler{
		Marshaler: &runtime.JSONPb{UseProtoNames: true},
	})
}

func newGatewayMux() *runtime.ServeMux {
	return runtime.NewServeMux(
		gatewayMarshalerOption(),
		runtime.WithIncomingHeaderMatcher(func(key string) (string, bool) {
			if strings.EqualFold(key, servers.DryRunHTTPHeader) {
				return servers.DryRunMetadataKey, true
			}
			return runtime.DefaultHeaderMatcher(key)
		}),
	)
}

func (c *runnerContext) handleHealth(
	w http.ResponseWriter, r *http.Request, p map[string]string) {
	response, err := c.healthClient.Check(r.Context(), &healthv1.HealthCheckRequest{})
	if err != nil {
		c.logger.ErrorContext(
			r.Context(),
			"Health check failed",
			slog.Any("error", err),
		)
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if response.Status != healthv1.HealthCheckResponse_SERVING {
		c.logger.WarnContext(
			r.Context(),
			"Server is not serving",
			slog.String("status", response.Status.String()),
		)
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// handlerRegistrar is the common signature shared by all generated grpc-gateway Register*Handler functions.
type handlerRegistrar func(context.Context, *runtime.ServeMux, *grpc.ClientConn) error

// registerHandlers registers all public and private API service handlers on the gateway mux.
func (c *runnerContext) registerHandlers(ctx context.Context, mux *runtime.ServeMux) error {
	for _, register := range buildHandlerList() {
		if err := register(ctx, mux, c.grpcClient); err != nil {
			return err
		}
	}
	return nil
}

// buildHandlerList returns the complete set of grpc-gateway handler registrars.
// All handlers are always registered; disabled services are rejected by the gRPC
// server's tap handler, which grpc-gateway translates to HTTP 503.
func buildHandlerList() []handlerRegistrar {
	return []handlerRegistrar{
		// Shared public API:
		publicv1.RegisterCapabilitiesHandler,
		publicv1.RegisterAuditRecordsHandler,
		publicv1.RegisterProjectsHandler,
		publicv1.RegisterVirtualNetworksHandler,
		publicv1.RegisterSubnetsHandler,
		publicv1.RegisterSecurityGroupsHandler,
		publicv1.RegisterFabricDomainsHandler,
		publicv1.RegisterNATGatewaysHandler,
		publicv1.RegisterExternalIPPoolsHandler,
		publicv1.RegisterExternalIPsHandler,
		publicv1.RegisterExternalIPAttachmentsHandler,
		publicv1.RegisterRolesHandler,
		publicv1.RegisterRoleBindingsHandler,
		publicv1.RegisterServiceAccountsHandler,
		publicv1.RegisterUsersHandler,
		publicv1.RegisterSecretsHandler,
		publicv1.RegisterJsonWebKeySetHandler,
		publicv1.RegisterStorageTiersHandler,
		publicv1.RegisterDocumentsHandler,
		publicv1.RegisterVolumesHandler,
		publicv1.RegisterSelfSubjectAccessReviewsHandler,
		publicv1.RegisterSelfSubjectRulesReviewsHandler,
		// Quota:
		publicv1.RegisterQuotaLimitsHandler,
		publicv1.RegisterQuotaThresholdsHandler,
		publicv1.RegisterQuotaLimitRequestsHandler,
		publicv1.RegisterQuotaUsageHandler,
		publicv1.RegisterQuotaDefaultLimitsHandler,
		publicv1.RegisterModelsHandler,
		publicv1.RegisterPlacementClustersHandler,
		publicv1.RegisterSubscriptionsHandler,
		// Shared private API:
		privatev1.RegisterCapabilitiesHandler,
		privatev1.RegisterProjectsHandler,
		privatev1.RegisterBillingAccountsHandler,
		privatev1.RegisterBillingProviderStatusesHandler,
		privatev1.RegisterTenantBillingAssignmentsHandler,
		privatev1.RegisterCatalogPricingInputsHandler,
		privatev1.RegisterProviderRateCardItemsHandler,
		privatev1.RegisterEventsHandler,
		privatev1.RegisterHubsHandler,
		privatev1.RegisterWorkloadClustersHandler,
		privatev1.RegisterNetworkClassesHandler,
		privatev1.RegisterFabricDomainsHandler,
		privatev1.RegisterSecretsHandler,
		privatev1.RegisterStorageBackendsHandler,
		privatev1.RegisterStorageTiersHandler,
		privatev1.RegisterDocumentsHandler,
		privatev1.RegisterVirtualNetworksHandler,
		privatev1.RegisterSubnetsHandler,
		privatev1.RegisterSecurityGroupsHandler,
		privatev1.RegisterNATGatewaysHandler,
		privatev1.RegisterExternalIPPoolsHandler,
		privatev1.RegisterExternalIPsHandler,
		privatev1.RegisterExternalIPAttachmentsHandler,
		privatev1.RegisterRolesHandler,
		privatev1.RegisterRoleBindingsHandler,
		privatev1.RegisterServiceAccountsHandler,
		privatev1.RegisterUsersHandler,
		privatev1.RegisterVolumesHandler,
		privatev1.RegisterSelfSubjectAccessReviewsHandler,
		privatev1.RegisterSelfSubjectRulesReviewsHandler,
		// Quota:
		privatev1.RegisterQuotaLimitsHandler,
		privatev1.RegisterQuotaThresholdsHandler,
		privatev1.RegisterQuotaLimitRequestsHandler,
		privatev1.RegisterQuotaUsageHandler,
		privatev1.RegisterQuotaDefaultLimitsHandler,
		privatev1.RegisterModelsHandler,
		privatev1.RegisterPlacementClustersHandler,
		privatev1.RegisterSubscriptionsHandler,
		// CaaS:
		publicv1.RegisterClusterTemplatesHandler,
		publicv1.RegisterAddOnOperatorsHandler,
		publicv1.RegisterClusterCatalogItemsHandler,
		publicv1.RegisterClustersHandler,
		publicv1.RegisterClusterVersionsHandler,
		privatev1.RegisterClusterTemplatesHandler,
		privatev1.RegisterAddOnOperatorsHandler,
		privatev1.RegisterClusterCatalogItemsHandler,
		privatev1.RegisterClustersHandler,
		privatev1.RegisterClusterVersionsHandler,
		// VMaaS:
		publicv1.RegisterComputeInstanceTemplatesHandler,
		publicv1.RegisterComputeInstanceCatalogItemsHandler,
		publicv1.RegisterComputeInstancesHandler,
		publicv1.RegisterConsoleSessionsHandler,
		publicv1.RegisterInstanceTypesHandler,
		privatev1.RegisterComputeInstanceTemplatesHandler,
		privatev1.RegisterComputeInstanceCatalogItemsHandler,
		privatev1.RegisterComputeInstancesHandler,
		privatev1.RegisterInstanceTypesHandler,
		// Disk images, shared by the VMaaS and BMaaS tiers:
		publicv1.RegisterDiskImagesHandler,
		privatev1.RegisterDiskImagesHandler,
		// BMaaS:
		publicv1.RegisterBareMetalInstanceTemplatesHandler,
		publicv1.RegisterBareMetalInstanceCatalogItemsHandler,
		publicv1.RegisterBareMetalInstancesHandler,
		publicv1.RegisterBareMetalInstanceTypesHandler,
		privatev1.RegisterBareMetalInstanceTemplatesHandler,
		privatev1.RegisterBareMetalInstanceCatalogItemsHandler,
		privatev1.RegisterBareMetalInstancesHandler,
		privatev1.RegisterBareMetalInstanceTypesHandler,
	}
}

// userAgent is the user agent string for the REST gateway.
const userAgent = "fulfillment-rest-gateway"

const shortHelp = `Starts the REST gateway`

const longHelp = `
Starts the REST gateway.
`

const caFileFlagHelp = `
_FILE|DIRECTORY_ - File or directory containing trusted CA certificates.
`
