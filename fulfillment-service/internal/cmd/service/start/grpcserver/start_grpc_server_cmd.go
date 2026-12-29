/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package grpcserver

import (
	"context"
	stderrors "errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/IBM/sarama"
	"github.com/go-logr/logr"
	"github.com/pkg/errors"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	grpccodes "google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	healthv1 "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/reflection"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoregistry"
	"k8s.io/klog/v2"
	crlog "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/auth/jwe"
	"github.com/osac-project/osac/fulfillment-service/internal/authz/catalog"
	"github.com/osac-project/osac/fulfillment-service/internal/billing"
	"github.com/osac-project/osac/fulfillment-service/internal/billing/pricing"
	"github.com/osac-project/osac/fulfillment-service/internal/console"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/delegation"
	"github.com/osac-project/osac/fulfillment-service/internal/kafka"
	hubscheme "github.com/osac-project/osac/fulfillment-service/internal/kubernetes/scheme"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	"github.com/osac-project/osac/fulfillment-service/internal/metrics"
	modelcatalog "github.com/osac-project/osac/fulfillment-service/internal/models"
	"github.com/osac-project/osac/fulfillment-service/internal/network"
	"github.com/osac-project/osac/fulfillment-service/internal/provisioners"
	"github.com/osac-project/osac/fulfillment-service/internal/recovery"
	"github.com/osac-project/osac/fulfillment-service/internal/servers"
	"github.com/osac-project/osac/fulfillment-service/internal/servers/audit"
	"github.com/osac-project/osac/fulfillment-service/internal/serviceaccounts"
	"github.com/osac-project/osac/fulfillment-service/internal/services"
	shtdwn "github.com/osac-project/osac/fulfillment-service/internal/shutdown"
	"github.com/osac-project/osac/fulfillment-service/internal/startup"
	"github.com/osac-project/osac/fulfillment-service/internal/trust"
	"github.com/osac-project/osac/fulfillment-service/internal/validation"
	"github.com/osac-project/osac/fulfillment-service/internal/vault"
	"github.com/osac-project/osac/fulfillment-service/internal/version"
	_ "github.com/osac-project/osac/proto/gen/cleanapi"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

const auditTopicPrefix = "osac.audit."

// userIDResolver implements auth.UserIDResolver by querying the users DAO.
type userIDResolver struct {
	usersDAO *dao.GenericDAO[*privatev1.User]
}

func (r *userIDResolver) GetID(ctx context.Context, username string) (string, error) {
	filter := fmt.Sprintf("this.spec.username==%q", username)
	listResponse, err := r.usersDAO.List().
		SetFilter(filter).
		SetLimit(1).
		Do(ctx)
	if err != nil {
		return "", fmt.Errorf("failed to get user ID: %w", err)
	}
	if listResponse.GetSize() == 0 {
		return "", nil
	}
	user := listResponse.GetItems()[0]
	return user.GetId(), nil
}

// Cmd creates and returns the `start grpc-server` command.
func Cmd() *cobra.Command {
	var err error
	runner := &runnerContext{}
	command := &cobra.Command{
		Use:                   "grpc-server [FLAG...]",
		Short:                 shortHelp,
		Long:                  longHelp,
		DisableFlagsInUseLine: true,
		Args:                  cobra.NoArgs,
		RunE:                  runner.run,
	}
	flags := command.Flags()
	network.AddListenerFlags(flags, network.GrpcListenerName, network.DefaultGrpcAddress)
	network.AddListenerFlags(flags, network.MetricsListenerName, network.DefaultMetricsAddress)
	network.AddListenerFlags(flags, "delegated", "")
	flags.String("delegated-provider-group", "", "Exact provider-controlled group in verified human tokens.")
	flags.String("delegated-client-id", "", "Trusted interactive OAuth client for delegated workload access.")
	database.AddFlags(flags)
	kafka.AddFlags(flags)
	flags.BoolVar(
		&runner.args.auditProducerEnabled,
		"audit-producer-enabled",
		true,
		"Enable API audit capture and Kafka publication.",
	)
	flags.StringVar(
		&runner.args.auditKafkaPropertiesFile,
		"audit-kafka-properties-file",
		"",
		"File or directory containing Kafka brokers, user and password for the dedicated audit publisher identity.",
	)
	flags.StringVar(
		&runner.args.authType,
		"grpc-authn-type",
		"guest",
		grpcAuthnTypeFlagHelp,
	)
	err = flags.MarkDeprecated(
		"grpc-authn-type",
		"this flag is ignored, authentication is now always enabled",
	)
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to mark deprecated flag 'grpc-authn-type': %v\n", err)
		return command
	}
	flags.StringVar(
		&runner.args.externalAuthAddress,
		"grpc-authn-external-address",
		"",
		grpcAuthnExternalAddressFlagHelp,
	)
	err = flags.MarkDeprecated(
		"grpc-authn-external-address",
		"this flag is ignored, external authentication via Authorino is no longer used",
	)
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to mark deprecated flag 'grpc-authn-external-address': %v\n", err)
		return command
	}
	flags.StringSliceVar(
		&runner.args.caFiles,
		"ca-file",
		[]string{},
		caFileFlagHelp,
	)
	flags.StringVar(
		&runner.args.kafkaTopicPrefix,
		"kafka-topic-prefix",
		servers.DefaultEventTopicPrefix,
		kafkaTopicPrefixFlagHelp,
	)
	flags.StringSliceVar(
		&runner.args.trustedTokenIssuers,
		"grpc-authn-trusted-token-issuers",
		[]string{},
		grpcAuthnTrustedTokenIssuersFlagHelp,
	)
	flags.StringVar(
		&runner.args.bootstrapAdminIssuer,
		"bootstrap-admin-issuer",
		"",
		"Trusted Keycloak issuer for User RoleBindings and cloud provider admin bootstrap. Defaults to the sole trusted issuer. "+
			"With multiple trusted issuers, User RoleBinding authorization requires an explicit selection.",
	)
	flags.StringVar(
		&runner.args.aapSecretReaderIssuer,
		"aap-secret-reader-issuer",
		"",
		"Trusted OIDC issuer for the AAP Secret reader grant. Defaults to the sole trusted issuer. "+
			"With multiple trusted issuers, the grant requires an explicit selection.",
	)
	flags.StringVar(
		&runner.args.controllerOAuthIssuer,
		"controller-oauth-issuer",
		"",
		"Trusted OIDC issuer for the osac-controller OAuth client. Defaults to the sole trusted issuer; "+
			"with multiple trusted issuers, set it explicitly. With no external trusted issuer, the grant is disabled.",
	)
	flags.StringVar(
		&runner.args.tenancyLogic,
		"tenancy-logic",
		"default",
		tenancyLogicFlagHelp,
	)
	err = flags.MarkDeprecated(
		"tenancy-logic",
		"this flag is ignored, tenancy logic is now always the default",
	)
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to mark deprecated flag 'tenancy-logic': %v\n", err)
		return command
	}
	flags.StringVar(
		&runner.args.tokenSignerCrt,
		"token-signer-crt",
		"",
		tokenSignerCrtFlagHelp,
	)
	flags.StringVar(
		&runner.args.tokenSignerKey,
		"token-signer-key",
		"",
		tokenSignerKeyFlagHelp,
	)
	flags.StringVar(
		&runner.args.tokenEncryptionCrt,
		"token-encryption-crt",
		"",
		tokenEncryptionCrtFlagHelp,
	)
	flags.StringVar(
		&runner.args.tokenIssuer,
		"token-issuer",
		"",
		tokenIssuerFlagHelp,
	)
	flags.StringSliceVar(
		&runner.args.emergencyServiceAccounts,
		"emergency-service-accounts",
		[]string{
			"admin",
			"osac-operator",
			"osac-operator-controller-manager",
			"template-publisher",
		},
		emergencyServiceAccountsFlagHelp,
	)
	flags.BoolVar(
		&runner.args.networkingProvisioningEnabled,
		"networking-provisioning-enabled",
		true,
		"Value of global.networking.provisioningEnabled: whether OSAC runs provider networking jobs. "+
			"It can't change after installation.",
	)
	flags.StringSliceVar(
		&runner.args.networkingExcludedIPv4CIDRs,
		"networking-excluded-ipv4-cidrs",
		nil,
		"Value of global.networking.excludedIpv4Cidrs: comma separated canonical IPv4 CIDRs that the "+
			"provider's infrastructure uses.",
	)
	modelcatalog.AddSubscriptionNamespaceFlag(flags, &runner.args.subscriptionNamespace)
	billing.AddFlags(flags)
	pricing.AddFlags(flags)
	vault.AddBaseFlags(flags)
	network.AddGrpcKeepaliveFlags(flags)
	runner.args.services = services.RegisterFlags(flags)
	return command
}

// flagValue returns the value of the named flag, or the empty string when the flag is not set.
func (c *runnerContext) flagValue(name string) string {
	value, _ := c.flags.GetString(name)
	return value
}

// runnerContext contains the data and logic needed to run the `start grpc-server` command.
type runnerContext struct {
	logger *slog.Logger
	flags  *pflag.FlagSet
	args   struct {
		caFiles                  []string
		kafkaTopicPrefix         string
		auditKafkaPropertiesFile string
		auditProducerEnabled     bool
		authType                 string
		externalAuthAddress      string
		trustedTokenIssuers      []string
		aapSecretReaderIssuer    string
		controllerOAuthIssuer    string
		bootstrapAdminIssuer     string
		tenancyLogic             string
		tokenSignerCrt           string
		tokenSignerKey           string
		tokenEncryptionCrt       string
		tokenIssuer              string
		emergencyServiceAccounts []string
		vaultBase                vault.BaseConfig
		services                 *services.Flags

		networkingProvisioningEnabled bool
		networkingExcludedIPv4CIDRs   []string
		subscriptionNamespace         string
	}
}

// run runs the `start grpc-server` command.
func (c *runnerContext) run(cmd *cobra.Command, argv []string) error { //nolint:gocyclo
	// Apply service flag defaults and validate (before context creation to avoid cancel leak):
	c.args.services.EnableAllIfNoneSet(cmd.Flags())
	if err := c.args.services.Validate(); err != nil {
		return fmt.Errorf("invalid service flags: %w", err)
	}
	if c.args.auditProducerEnabled && c.args.auditKafkaPropertiesFile == "" {
		return errors.New("--audit-kafka-properties-file is required for the dedicated audit publisher identity")
	}
	aapSecretReaderIssuer, err := auth.ResolveAAPSecretReaderIssuer(
		c.args.trustedTokenIssuers, c.args.aapSecretReaderIssuer,
	)
	if err != nil {
		return fmt.Errorf("failed to resolve AAP Secret reader issuer: %w", err)
	}
	controllerOAuthIssuer, err := auth.ResolveControllerOAuthIssuer(
		c.args.trustedTokenIssuers, c.args.controllerOAuthIssuer,
	)
	if err != nil {
		return fmt.Errorf("failed to resolve controller OAuth issuer: %w", err)
	}
	bootstrapAdminIssuer, err := auth.ResolveBootstrapAdminIssuer(c.args.trustedTokenIssuers, c.args.bootstrapAdminIssuer)
	if err != nil {
		return fmt.Errorf("invalid --bootstrap-admin-issuer configuration: %w", err)
	}
	c.flags = cmd.Flags()
	if err := c.validateDelegation(bootstrapAdminIssuer); err != nil {
		return err
	}
	excludedIPv4CIDRs, err := servers.ParseExcludedIPv4CIDRs(c.args.networkingExcludedIPv4CIDRs)
	if err != nil {
		return fmt.Errorf("invalid --networking-excluded-ipv4-cidrs: %w", err)
	}
	catalogOptions, err := pricing.LoadOptions(cmd.Flags())
	if err != nil {
		return fmt.Errorf("failed to load catalog pricing options: %w", err)
	}
	if err := modelcatalog.ValidateSubscriptionNamespace(c.args.subscriptionNamespace); err != nil {
		return err
	}
	networkingSettings := servers.NetworkingSettings{
		ProvisioningEnabled: c.args.networkingProvisioningEnabled,
		ExcludedIPv4CIDRs:   excludedIPv4CIDRs,
		BareMetalEnabled:    c.args.services.BMaaS,
		QuotaEnabled:        c.args.services.Quota,
	}

	// Publish the installation's networking settings before building any server. The quota
	// check and the usage counters both derive their uncreated-kinds list from them, and the
	// first server built freezes that list: publishing later would leave servers built
	// earlier charging for resources this install never creates.
	servers.SetInstallationNetworkingSettings(&networkingSettings)

	// Get the context and create a cancellable version:
	ctx, cancel := context.WithCancel(cmd.Context())

	// Get the dependencies from the context:
	c.logger = logging.LoggerFromContext(ctx)
	if bootstrapAdminIssuer == "" {
		c.logger.WarnContext(ctx, "User RoleBinding authorization and cloud provider admin bootstrap are disabled because no trusted issuer was selected",
			slog.String("issuer_flag", "--bootstrap-admin-issuer"))
	}
	c.logger.InfoContext(ctx, "Service enablement",
		slog.Any("enabled", c.args.services.EnabledServices()),
		slog.Bool("quota", c.args.services.Quota),
	)

	// Configure the Kubernetes libraries to use the logger:
	logrLogger := logr.FromSlogHandler(c.logger.Handler())
	crlog.SetLogger(logrLogger)
	klog.SetLogger(logrLogger)

	// Prepare the metrics registerer:
	metricsRegisterer := prometheus.DefaultRegisterer

	// Create the shutdown sequence triggered by typical stop signals:
	c.logger.InfoContext(ctx, "Creating shutdown sequence")
	shutdown, err := shtdwn.NewSequence().
		SetLogger(c.logger).
		AddSignals(syscall.SIGTERM, syscall.SIGINT).
		AddContext("context", 0, cancel).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create shutdown sequence: %w", err)
	}

	// Load the trusted CA certificates:
	caPool, err := trust.NewCertPool().
		SetLogger(c.logger).
		AddSystemFiles(true).
		AddKubernetesFiles(true).
		AddFiles(c.args.caFiles...).
		Build()
	if err != nil {
		return fmt.Errorf("failed to load trusted CA certificates: %w", err)
	}

	// Read the vault flags:
	c.args.vaultBase, err = vault.BaseConfigFromFlags(c.flags)
	if err != nil {
		return fmt.Errorf("failed to read vault flags: %w", err)
	}

	// Set up vault:
	if err = vault.ValidateBaseConfig(c.args.vaultBase); err != nil {
		return fmt.Errorf("invalid vault configuration: %w", err)
	}
	c.logger.InfoContext(ctx, "Performing vault health check")
	vaultCaPool := caPool
	if c.args.vaultBase.CaCertFile != "" {
		vaultCaPool, err = trust.NewCertPool().
			SetLogger(c.logger).
			AddSystemFiles(true).
			AddKubernetesFiles(true).
			AddFiles(c.args.caFiles...).
			AddFile(c.args.vaultBase.CaCertFile).
			Build()
		if err != nil {
			return fmt.Errorf("failed to load vault CA certificates: %w", err)
		}
	}
	healthChecker, healthErr := vault.NewHealthChecker().
		SetLogger(c.logger).
		SetAddress(c.args.vaultBase.Endpoint).
		SetCaPool(vaultCaPool).
		Build()
	if healthErr != nil {
		return fmt.Errorf("failed to create Vault health checker: %w", healthErr)
	}
	healthCheckCtx, cancelHealthCheck := context.WithTimeout(ctx, 10*time.Second)
	healthErr = healthChecker.Check(healthCheckCtx)
	cancelHealthCheck()
	if healthErr != nil {
		c.logger.ErrorContext(ctx, "Vault health check failed",
			slog.String("error", healthErr.Error()),
		)
	}

	tenantTokenSource, tokenErr := vault.NewServiceTenantTokenSourceFromConfig(
		c.logger, c.args.vaultBase, vaultCaPool,
	)
	if tokenErr != nil {
		return fmt.Errorf("failed to create service tenant token source: %w", tokenErr)
	}

	secretStore, err := vault.NewVaultSecretStore().
		SetLogger(c.logger).
		SetAddress(c.args.vaultBase.Endpoint).
		SetTokenSource(tenantTokenSource).
		SetParentNamespace(c.args.vaultBase.Namespace).
		SetKVMountPath(c.args.vaultBase.KVMountPath).
		SetCaPool(vaultCaPool).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create vault secret store: %w", err)
	}

	// Create the Kafka configuration:
	c.logger.InfoContext(ctx, "Creating Kafka configuration")
	kafkaTool, err := kafka.NewTool().
		SetLogger(c.logger).
		SetFlags(c.flags).
		SetCAPool(caPool).
		Build()
	if err != nil {
		return err
	}
	kafkaConfig := kafkaTool.Config()
	kafkaBrokers := kafkaTool.Brokers()
	var auditKafkaTool kafka.Tool
	if c.args.auditProducerEnabled {
		auditKafkaTool, err = kafka.NewTool().
			SetLogger(c.logger).
			SetPropertiesFile(c.args.auditKafkaPropertiesFile).
			SetCAPool(caPool).
			Build()
		if err != nil {
			return fmt.Errorf("failed to create audit Kafka configuration: %w", err)
		}
	}

	// Wait till the database is available:
	dbTool, err := database.NewTool().
		SetLogger(c.logger).
		SetFlags(c.flags).
		Build()
	if err != nil {
		return err
	}
	c.logger.InfoContext(ctx, "Waiting for database")
	err = dbTool.Wait(ctx)
	if err != nil {
		return err
	}

	// Run the migrations:
	c.logger.InfoContext(ctx, "Running database migrations")
	err = dbTool.Migrate(ctx, math.MaxInt64)
	if err != nil {
		return err
	}

	// Create the database connection pool:
	c.logger.InfoContext(ctx, "Creating database connection pool")
	dbPool, err := dbTool.Pool(ctx)
	if err != nil {
		return err
	}
	shutdown.AddDatabasePool("database", 0, dbPool)

	// Compare the installation settings with the ones stored at the first start, and refuse to start on a change
	// that the installation doesn't support:
	c.logger.InfoContext(ctx, "Checking installation settings")
	err = startup.CheckInstallationSettings(ctx, c.logger, dbPool, startup.InstallationSettings{
		ProvisioningEnabled: networkingSettings.ProvisioningEnabled,
		EnabledServices:     c.args.services.EnabledServices(),
		Release:             version.Get(),
		ExcludedIPv4CIDRs:   networkingSettings.ExcludedIPv4CIDRs,
	})
	if err != nil {
		return err
	}

	// Create the network listener:
	listener, err := network.NewListener().
		SetLogger(c.logger).
		SetFlags(c.flags, network.GrpcListenerName).
		Build()
	if err != nil {
		return err
	}

	// Prepare the logging interceptor:
	c.logger.InfoContext(ctx, "Creating logging interceptor")
	loggingInterceptor, err := logging.NewInterceptor().
		SetLogger(c.logger).
		SetFlags(c.flags).
		Build()
	if err != nil {
		return err
	}

	// Prepare the validation interceptor:
	c.logger.InfoContext(ctx, "Creating validation interceptor")
	validationInterceptor, err := validation.NewProtovalidateInterceptor().
		SetLogger(c.logger).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create validation interceptor: %w", err)
	}

	// Create metadata fetchers for project and project membership authorization.
	metadataFetcher, err := dao.NewMetadataFetcher().
		SetLogger(c.logger).
		SetTable("projects").
		Build()
	if err != nil {
		return fmt.Errorf("failed to create metadata fetcher: %w", err)
	}
	pmMetadataFetcher, err := dao.NewMetadataFetcher().
		SetLogger(c.logger).
		SetTable("project_memberships").
		Build()
	if err != nil {
		return fmt.Errorf("failed to create project membership metadata fetcher: %w", err)
	}

	// Prepare the authentication interceptor:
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
	jwtValidator, err := auth.NewJwtValidator().
		SetLogger(c.logger).
		SetJwksCache(jwksCache).
		SetExpirationLeeway(5 * time.Second).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create JWT validator: %w", err)
	}

	// Create the tenancy logic (needed by both authz interceptor and DAO):
	c.logger.InfoContext(
		ctx,
		"Creating tenancy logic",
		slog.String("type", c.args.tenancyLogic),
	)
	var tenancyLogic auth.TenancyLogic
	tenancyLogic, err = auth.NewDefaultTenancyLogic().
		SetLogger(c.logger).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create default tenancy logic: %w", err)
	}

	// Prepare the transactions manager:
	c.logger.InfoContext(ctx, "Creating transactions manager")
	txManager, err := database.NewTxManager().
		SetLogger(c.logger).
		SetPool(dbPool).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create transactions manager: %w", err)
	}

	permissionCatalog, err := catalog.Build(protoregistry.GlobalFiles)
	if err != nil {
		return fmt.Errorf("failed to create permission catalog: %w", err)
	}

	// Create the authorization evaluator:
	evaluator, err := auth.NewEvaluator().
		AddEmergencyServiceAccounts(c.args.emergencyServiceAccounts).
		SetManagedServiceAccountResolver(serviceaccounts.ResolveAuthorization).
		SetUserRoleBindings(bootstrapAdminIssuer, database.LoadUserRoleBindings).
		SetRolePermissions(database.LoadRolePermissions, permissionCatalog).
		SetAAPSecretReaderIssuer(aapSecretReaderIssuer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create authorization evaluator: %w", err)
	}

	// Prepare the authentication interceptor with the shared subject resolver:
	c.logger.InfoContext(ctx, "Creating authentication interceptor")
	authnInterceptor, err := auth.NewGrpcAuthnInterceptor().
		SetLogger(c.logger).
		SetJwtValidator(jwtValidator).
		SetSubjectResolver(evaluator).
		SetStreamTxManager(txManager).
		AddAnonymousMethodRegex(anonymousMethodsRegex).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create authentication interceptor: %w", err)
	}

	// Prepare the authorization interceptor:
	c.logger.InfoContext(ctx, "Creating authorization interceptor")
	authzInterceptor, err := auth.NewGrpcAuthzInterceptor().
		SetLogger(c.logger).
		SetMetadataFetcher(metadataFetcher).
		SetProjectMembershipMetadataFetcher(pmMetadataFetcher).
		SetEvaluator(evaluator).
		SetStreamTxManager(txManager).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create authorization interceptor: %w", err)
	}

	// Create the private attribution logic:
	c.logger.InfoContext(ctx, "Creating private attribution logic")
	privateAttributionLogic, err := auth.NewSystemAttributionLogic().
		SetLogger(c.logger).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create system attribution logic: %w", err)
	}

	// Create the private users server:
	c.logger.InfoContext(ctx, "Creating private users server")
	privateUsersServer, err := servers.NewPrivateUsersServer().
		SetLogger(c.logger).
		SetAttributionLogic(privateAttributionLogic).
		SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create private users server: %w", err)
	}

	privateRoleBindingsServer, err := newPrivateRoleBindingsServer(ResourceServerDeps{
		Logger: c.logger, PrivateAttributionLogic: privateAttributionLogic,
		TenancyLogic: tenancyLogic, MetricsRegisterer: metricsRegisterer,
	}, permissionCatalog)
	if err != nil {
		return err
	}

	// Create the user provisioner:
	c.logger.InfoContext(ctx, "Creating user provisioner for JIT provisioning")
	userProvisioner, err := provisioners.NewUserProvisioner().
		SetLogger(c.logger).
		SetUsersServer(privateUsersServer).
		SetBootstrapAdmin(bootstrapAdminIssuer, privateRoleBindingsServer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create user provisioner: %w", err)
	}

	c.logger.InfoContext(ctx, "Creating JIT provisioning interceptor")
	jitProvisioningInterceptor, err := auth.NewGrpcJitProvisioningInterceptor().
		SetLogger(c.logger).
		SetProvisioner(userProvisioner).
		SetBootstrapAdminIssuer(bootstrapAdminIssuer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create JIT provisioning interceptor: %w", err)
	}

	// Resolve the billing provider once; this makes no provider call. It is resolved before the
	// interceptor chain so that billing availability can be reported ahead of request validation:
	billingProvider := newBillingProvider(c.flagValue, os.ReadFile, c.logger)

	// Prepare the reference validation interceptor:
	c.logger.InfoContext(ctx, "Creating reference validation interceptor")
	referenceValidator, err := newReferenceValidator(c.logger, tenancyLogic, metricsRegisterer)
	if err != nil {
		return err
	}

	// Create the collector that reports the depth of the quota outbox. It counts on the pool
	// the process already has, at scrape time, so a stuck outbox is visible in the metrics
	// before the publisher exists:
	c.logger.InfoContext(ctx, "Creating quota outbox collector")
	_, err = metrics.NewQuotaOutboxCollector().
		SetLogger(c.logger).
		SetPool(dbPool).
		SetRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create quota outbox collector: %w", err)
	}

	// Fail provider-dependent billing methods with the stable availability error before reference
	// resolution. A disabled deployment must report BILLING_NOT_CONFIGURED even when the request names
	// an account that cannot be resolved.
	billingAvailabilityInterceptor := servers.NewBillingAvailabilityInterceptor(
		billingProvider,
		billingAssignmentMethods()...,
	)

	// Prepare the panic interceptor:
	c.logger.InfoContext(ctx, "Creating panic interceptor")
	panicInterceptor, err := recovery.NewGrpcPanicInterceptor().
		SetLogger(c.logger).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create panic interceptor: %w", err)
	}

	// Prepare the metrics interceptor:
	c.logger.InfoContext(ctx, "Creating metrics interceptor")
	metricsInterceptor, err := metrics.NewGrpcInterceptor().
		SetSubsystem("inbound").
		SetRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create metrics interceptor: %w", err)
	}

	// Prepare the transactions interceptor:
	c.logger.InfoContext(ctx, "Creating transactions interceptor")
	txInterceptor, err := database.NewTxInterceptor().
		SetLogger(c.logger).
		SetManager(txManager).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create transactions interceptor: %w", err)
	}

	// Read gRPC keepalive configuration:
	keepaliveConfig, err := network.GrpcKeepaliveConfigFromFlags(c.flags)
	if err != nil {
		return fmt.Errorf("failed to read gRPC keepalive configuration: %w", err)
	}

	// Create the disabled-service request counter and handler:
	disabledServiceHandler, err := NewDisabledServiceHandler().
		SetDisabledServices(buildDisabledServiceMap(c.args.services)).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create disabled-service handler: %w", err)
	}

	unaryInterceptors := []grpc.UnaryServerInterceptor{
		panicInterceptor.UnaryServer,
		metricsInterceptor.UnaryServer,
		loggingInterceptor.UnaryServer,
		validationInterceptor.UnaryServer,
		txInterceptor.UnaryServer,
		authnInterceptor.UnaryServer,
	}
	streamInterceptors := []grpc.StreamServerInterceptor{
		panicInterceptor.StreamServer,
		metricsInterceptor.StreamServer,
		loggingInterceptor.StreamServer,
		validationInterceptor.StreamServer,
		authnInterceptor.StreamServer,
	}
	var delegatedAudit grpc.UnaryServerInterceptor
	if c.args.auditProducerEnabled {
		auditKafkaConfig := *auditKafkaTool.Config()
		auditKafkaConfig.Admin.Timeout = 10 * time.Second
		auditKafkaConfig.Producer.Return.Successes = true
		auditSyncProducer, err := sarama.NewSyncProducer(auditKafkaTool.Brokers(), &auditKafkaConfig)
		if err != nil {
			return fmt.Errorf("failed to create audit Kafka producer: %w", err)
		}
		auditProducer, ok := auditSyncProducer.(sarama.SyncProducerContext)
		if !ok {
			_ = auditSyncProducer.Close()
			return errors.New("audit Kafka producer does not support context-bounded sends")
		}
		auditAdmin, err := sarama.NewClusterAdmin(auditKafkaTool.Brokers(), &auditKafkaConfig)
		if err != nil {
			_ = auditSyncProducer.Close()
			return fmt.Errorf("failed to create audit Kafka admin: %w", err)
		}
		auditPublisher, err := audit.NewPublisher().
			SetLogger(c.logger).
			SetProducer(auditProducer).
			SetRegisterer(metricsRegisterer).
			SetAdmin(auditAdmin).
			SetTopicPrefix(auditTopicPrefix).
			SetQueueCapacity(1024).
			SetRetryCount(3).
			SetRetryDelay(100 * time.Millisecond).
			SetRetryCap(time.Second).
			SetDrainTimeout(10 * time.Second).
			Build()
		if err != nil {
			_ = auditAdmin.Close()
			_ = auditSyncProducer.Close()
			return fmt.Errorf("failed to create audit publisher: %w", err)
		}
		auditInterceptor, err := audit.NewInterceptor().SetPublisher(auditPublisher).Build()
		if err != nil {
			_ = auditPublisher.Close()
			_ = auditSyncProducer.Close()
			_ = auditAdmin.Close()
			return fmt.Errorf("failed to create audit interceptors: %w", err)
		}
		delegatedAudit = auditInterceptor.OnBehalfUnaryServer
		unaryInterceptors = append(unaryInterceptors, auditInterceptor.UnaryServer)
		streamInterceptors = append(streamInterceptors, auditInterceptor.StreamServer)
		shutdown.AddFunction("audit Kafka clients", 1, func(context.Context) error {
			return stderrors.Join(auditSyncProducer.Close(), auditAdmin.Close())
		})
		shutdown.AddFunction("audit publisher", 0, func(context.Context) error {
			return auditPublisher.Close()
		})
	}
	unaryInterceptors = append(unaryInterceptors,
		jitProvisioningInterceptor.BootstrapUnaryServer,
		authzInterceptor.UnaryServer,
		jitProvisioningInterceptor.UnaryServer,
		billingAvailabilityInterceptor,
		referenceValidator.UnaryServer,
	)
	streamInterceptors = append(streamInterceptors,
		authzInterceptor.StreamServer,
		jitProvisioningInterceptor.StreamServer,
		referenceValidator.StreamServer,
	)

	// Create the gRPC server:
	c.logger.InfoContext(ctx, "Creating gRPC server")
	grpcServer := grpc.NewServer(
		grpc.KeepaliveParams(keepalive.ServerParameters{
			Time:    keepaliveConfig.Time,
			Timeout: keepaliveConfig.Timeout,
		}),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{
			MinTime:             keepaliveConfig.MinTime,
			PermitWithoutStream: true,
		}),
		grpc.InTapHandle(disabledServiceHandler),
		grpc.ChainUnaryInterceptor(unaryInterceptors...),
		grpc.ChainStreamInterceptor(streamInterceptors...),
	)
	shutdown.AddGrpcServer(network.GrpcListenerName, 0, grpcServer)

	// Register the reflection server:
	c.logger.InfoContext(ctx, "Registering gRPC reflection server")
	reflection.RegisterV1(grpcServer)

	// Register the health server:
	c.logger.InfoContext(ctx, "Registering gRPC health server")
	healthServer := health.NewServer()
	healthv1.RegisterHealthServer(grpcServer, healthServer)

	// Create the users DAO for user ID resolution in attribution:
	c.logger.InfoContext(ctx, "Creating users DAO for attribution")
	usersDAO, err2 := dao.NewGenericDAO[*privatev1.User]().
		SetLogger(c.logger).
		SetTableName("users").
		SetTenancyLogic(tenancyLogic).
		Build()
	if err2 != nil {
		return fmt.Errorf("failed to create users DAO: %w", err2)
	}

	// Create user ID resolver implementation:
	userIDResolver := &userIDResolver{usersDAO: usersDAO}

	// Create the public attribution logic:
	c.logger.InfoContext(ctx, "Creating public attribution logic")
	publicAttributionLogic, err := auth.NewDefaultAttributionLogic().
		SetLogger(c.logger).
		SetUserIDResolver(userIDResolver).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create public attribution logic: %w", err)
	}

	// Create the private billing provider statuses server:
	c.logger.InfoContext(ctx, "Creating private billing provider statuses server")
	privateBillingProviderStatusesServer, err := servers.NewPrivateBillingProviderStatusesServer().
		SetLogger(c.logger).
		SetProvider(billingProvider).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create private billing provider statuses server: %w", err)
	}
	// filterable-resource-exempt: singleton status read, no List RPC or CEL filter field
	privatev1.RegisterBillingProviderStatusesServer(grpcServer, privateBillingProviderStatusesServer)

	if err := registerBillingResourceServers(ctx, grpcServer, c.logger, billingProvider); err != nil {
		return err
	}
	// Create the catalog pricing inputs servers:
	c.logger.InfoContext(ctx, "Creating catalog pricing inputs servers")
	privateCatalogPricingInputsServer, err := servers.NewPrivateCatalogPricingInputsServer().
		SetLogger(c.logger).
		SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create private catalog pricing inputs server: %w", err)
	}
	// filterable-resource-exempt: derived aggregation over two existing catalog-item DAOs; the List RPC does have a
	// CEL filter field, but it's evaluated in-memory against the aggregated rows (see
	// filterCatalogPricingInputs in private_catalog_pricing_inputs_server.go), not through a DAO-backed
	// GenericServer.List(), so it doesn't fit RegisterResourceServers's shared code path.
	privatev1.RegisterCatalogPricingInputsServer(grpcServer, privateCatalogPricingInputsServer)

	// Create the provider rate card items servers
	c.logger.InfoContext(ctx, "Creating provider rate card items servers")
	privateProviderRateCardItemsServer, err := servers.NewPrivateProviderRateCardItemsServer().
		SetLogger(c.logger).
		SetProvider(billingProvider).
		SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create private provider rate card items server: %w", err)
	}
	// filterable-resource-exempt: derived, provider-computed rows, not DB-backed; the List RPC does have a CEL
	// filter field, but it's evaluated in-memory against the normalized rows (see filterProviderRateCardItems in
	// private_provider_rate_card_items_server.go), not through a DAO-backed GenericServer.List(), so it doesn't
	// fit RegisterResourceServers's shared code path.
	privatev1.RegisterProviderRateCardItemsServer(grpcServer, privateProviderRateCardItemsServer)

	// Create the capabilities servers:
	c.logger.InfoContext(ctx, "Creating capabilities servers")
	capabilitiesServer, err := servers.NewCapabilitiesServer().
		SetLogger(c.logger).
		SetServiceFlags(c.args.services).
		SetNetworkingProvisioningEnabled(networkingSettings.ProvisioningEnabled).
		AddAutnTrustedTokenIssuers(c.args.trustedTokenIssuers...).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create public capabilities server: %w", err)
	}
	// filterable-resource-exempt: static introspection endpoint, no List RPC or CEL filter field
	publicv1.RegisterCapabilitiesServer(grpcServer, capabilitiesServer)
	privateCapabilitiesServer, err := servers.NewPrivateCapabilitiesServer().
		SetLogger(c.logger).
		SetServiceFlags(c.args.services).
		SetNetworkingProvisioningEnabled(networkingSettings.ProvisioningEnabled).
		AddAuthnTrustedTokenIssuers(c.args.trustedTokenIssuers...).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create private capabilities server: %w", err)
	}
	// filterable-resource-exempt: static introspection endpoint, no List RPC or CEL filter field
	privatev1.RegisterCapabilitiesServer(grpcServer, privateCapabilitiesServer)
	// filterable-resource-exempt: installation settings has only a Get RPC, with no CEL filter field
	privatev1.RegisterInstallationSettingsServer(grpcServer, &installationSettingsServer{store: dbPool})

	// Create the runtime scheme for typed OSAC API objects:
	hubScheme, err := hubscheme.NewHub()
	if err != nil {
		return fmt.Errorf("failed to create hub scheme: %w", err)
	}

	// Create the tier resolver for the volumes server. The resolver looks up a
	// StorageTier by name and returns the first backend association.
	storageTiersDAO, err := dao.NewGenericDAO[*privatev1.StorageTier]().
		SetLogger(c.logger).
		SetTenancyLogic(tenancyLogic).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create storage tiers DAO: %w", err)
	}
	storageBackendsDAO, err := dao.NewGenericDAO[*privatev1.StorageBackend]().
		SetLogger(c.logger).
		SetTenancyLogic(tenancyLogic).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create storage backends DAO: %w", err)
	}
	tierResolver := newDAOTierResolver(storageTiersDAO, storageBackendsDAO)

	// Create the worker that writes default-limit warnings. It runs with enforcement on or off.
	c.logger.InfoContext(ctx, "Creating quota default limit scanner")
	quotaDefaultLimitScanner, err := servers.NewQuotaDefaultLimitScanner().
		SetLogger(c.logger).
		SetTxManager(txManager).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create quota default limit scanner: %w", err)
	}
	shutdown.AddFunction("quota default limit scanner", 0, func(context.Context) error {
		return quotaDefaultLimitScanner.Close()
	})

	var delegatedServer *grpc.Server
	resources := delegation.Registrar{Ordinary: grpcServer, Writes: delegatedAudit != nil}
	// Only the delegated backend authorizes this listener. Never bootstrap a User,
	// run ordinary authorization, or expose private services or reflection here.
	if c.flagValue("delegated-listener-address") != "" {
		backend := &delegation.Backend{
			ProviderIssuer: bootstrapAdminIssuer,
			ProviderGroup:  c.flagValue("delegated-provider-group"),
			HumanClientID:  c.flagValue("delegated-client-id"),
			Roles:          evaluator,
			Billing:        billingAvailabilityInterceptor,
			References:     referenceValidator.UnaryServer,
		}
		chain := []grpc.UnaryServerInterceptor{
			panicInterceptor.UnaryServer, metricsInterceptor.UnaryServer,
			validationInterceptor.UnaryServer, txInterceptor.UnaryServer, authnInterceptor.UnaryServer,
		}
		if delegatedAudit != nil {
			chain = append(chain, delegatedAudit)
		} else {
			c.logger.WarnContext(ctx, "Delegated reads enabled without audit delivery")
		}
		chain = append(chain, delegation.Transport(resources.Writes, backend.Authorize))
		delegatedServer = grpc.NewServer(grpc.ChainUnaryInterceptor(chain...))
		resources.Delegated = delegatedServer
		publicv1.RegisterSelfSubjectAccessReviewsServer(delegation.Registrar{Delegated: delegatedServer}, backend)
	}

	// Register all filterable resources' public and private servers:
	resourceServers, err := RegisterResourceServers(ctx, resources, ResourceServerDeps{
		Logger:                    c.logger,
		PrivateAttributionLogic:   privateAttributionLogic,
		PublicAttributionLogic:    publicAttributionLogic,
		TenancyLogic:              tenancyLogic,
		ControllerOAuthIssuer:     controllerOAuthIssuer,
		MetricsRegisterer:         metricsRegisterer,
		BillingProvider:           billingProvider,
		CatalogOptions:            catalogOptions,
		HubScheme:                 hubScheme,
		SecretStore:               secretStore,
		TierResolver:              tierResolver,
		PrivateUsersServer:        privateUsersServer,
		PrivateRoleBindingsServer: privateRoleBindingsServer,
		PermissionCatalog:         permissionCatalog,
		Services:                  c.args.services,
		NetworkingSettings:        networkingSettings,
		QuotaDefaultLimitScanner:  quotaDefaultLimitScanner,
		SubscriptionNamespace:     c.args.subscriptionNamespace,
	})
	if err != nil {
		return err
	}
	privateHubsServer := resourceServers.PrivateHubsServer
	privateComputeInstancesServer := resourceServers.PrivateComputeInstancesServer
	privateSecretsServer := resourceServers.PrivateSecretsServer

	// Create the token sealer (sign + encrypt infrastructure):
	c.logger.InfoContext(ctx, "Creating token sealer")
	tokenSealer, err := jwe.NewSealer().
		SetLogger(c.logger).
		SetSigningCertFile(c.args.tokenSignerCrt).
		SetSigningKeyFile(c.args.tokenSignerKey).
		SetEncryptionCertFile(c.args.tokenEncryptionCrt).
		SetIssuer(c.args.tokenIssuer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create token sealer: %w", err)
	}

	// Wrap the token sealer for console-specific ticket claim mapping:
	ticketSealer := console.NewTicketSealer(tokenSealer)

	// Create the JSON Web Key Set server (serves JWKS at /.well-known/jwks.json):
	c.logger.InfoContext(ctx, "Creating JSON Web Key Set server")
	jsonWebKeySetServer, err := servers.NewJsonWebKeySetServer().
		SetLogger(c.logger).
		SetSealer(tokenSealer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create JSON Web Key Set server: %w", err)
	}
	// filterable-resource-exempt: singleton JWKS fetch, no List RPC or CEL filter field
	publicv1.RegisterJsonWebKeySetServer(grpcServer, jsonWebKeySetServer)

	if c.args.services.VMaaS {
		// Build the console target resolver (lookup/policy only):
		hubLookup := servers.NewPrivateServerHubLookup(privateHubsServer, privateSecretsServer)
		consoleResolver, err := servers.NewConsoleTargetResolver().
			SetLogger(c.logger).
			SetComputeInstanceLookup(servers.NewPrivateServerCILookup(privateComputeInstancesServer)).
			SetHubLookup(hubLookup).
			SetHubClientFactory(servers.NewDefaultHubClientFactory(hubScheme)).
			Build()
		if err != nil {
			return fmt.Errorf("failed to create console target resolver: %w", err)
		}

		// Build the console session service (orchestration):
		sessionService, err := console.NewSessionService().
			SetLogger(c.logger).
			SetResolver(consoleResolver).
			SetSealer(ticketSealer).
			Build()
		if err != nil {
			return fmt.Errorf("failed to create console session service: %w", err)
		}

		// Create the console sessions server (thin adapter):
		c.logger.InfoContext(ctx, "Creating console server")
		consoleServer, err := servers.NewConsoleServer().
			SetLogger(c.logger).
			SetSessionService(sessionService).
			Build()
		if err != nil {
			return fmt.Errorf("failed to create console server: %w", err)
		}
		// filterable-resource-exempt: session/action RPC, no List RPC or CEL filter field; also depends on
		// privateHubsServer/privateComputeInstancesServer from RegisterResourceServers, so it must be built after
		publicv1.RegisterConsoleSessionsServer(grpcServer, consoleServer)
	}

	// Create the self subject access reviews servers:
	c.logger.InfoContext(ctx, "Creating self subject access reviews server")
	selfSubjectAccessReviewsServer, err := servers.NewSelfSubjectAccessReviewsServer().
		SetLogger(c.logger).
		SetEvaluator(evaluator).
		SetTenancyLogic(tenancyLogic).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create self subject access reviews server: %w", err)
	}
	// filterable-resource-exempt: create-only permission check API, no List RPC or CEL filter field
	publicv1.RegisterSelfSubjectAccessReviewsServer(grpcServer, selfSubjectAccessReviewsServer)

	c.logger.InfoContext(ctx, "Creating private self subject access reviews server")
	privateSelfSubjectAccessReviewsServer, err := servers.NewPrivateSelfSubjectAccessReviewsServer().
		SetLogger(c.logger).
		SetEvaluator(evaluator).
		SetTenancyLogic(tenancyLogic).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create private self subject access reviews server: %w", err)
	}
	// filterable-resource-exempt: create-only permission check API, no List RPC or CEL filter field
	privatev1.RegisterSelfSubjectAccessReviewsServer(grpcServer, privateSelfSubjectAccessReviewsServer)

	privateSelfSubjectRulesReviewsServer := &servers.PrivateSelfSubjectRulesReviewsServer{}
	selfSubjectRulesReviewsServer, err := servers.NewSelfSubjectRulesReviewsServer(c.logger, privateSelfSubjectRulesReviewsServer)
	if err != nil {
		return fmt.Errorf("failed to create self subject rules reviews server: %w", err)
	}
	// filterable-resource-exempt: create-only permission review API, no List RPC or CEL filter field
	publicv1.RegisterSelfSubjectRulesReviewsServer(grpcServer, selfSubjectRulesReviewsServer)
	// filterable-resource-exempt: create-only permission review API, no List RPC or CEL filter field
	privatev1.RegisterSelfSubjectRulesReviewsServer(grpcServer, privateSelfSubjectRulesReviewsServer)

	// Create the events server:
	c.logger.InfoContext(ctx, "Creating events server")
	eventsServer, err := servers.NewEventsServer().
		SetLogger(c.logger).
		SetKafkaConfig(kafkaConfig).
		SetKafkaBrokers(kafkaBrokers...).
		SetKafkaTopicPrefix(c.args.kafkaTopicPrefix).
		SetTenancyLogic(tenancyLogic).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create events server: %w", err)
	}
	shutdown.AddFunction("events", 0, func(context.Context) error {
		return eventsServer.Close()
	})
	// filterable-resource-exempt: streaming Watch RPC, no List RPC or CEL filter field
	publicv1.RegisterEventsServer(grpcServer, eventsServer)

	// Create the private events server:
	c.logger.InfoContext(ctx, "Creating private events server")
	privateEventsServer, err := servers.NewPrivateEventsServer().
		SetLogger(c.logger).
		SetKafkaConfig(kafkaConfig).
		SetKafkaBrokers(kafkaBrokers...).
		SetKafkaTopicPrefix(c.args.kafkaTopicPrefix).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create private events server: %w", err)
	}
	shutdown.AddFunction("private events", 0, func(context.Context) error {
		return privateEventsServer.Close()
	})
	// filterable-resource-exempt: streaming Watch RPC, no List RPC or CEL filter field
	privatev1.RegisterEventsServer(grpcServer, privateEventsServer)

	// Create the metrics listener:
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
	shutdown.AddHttpServer(network.MetricsListenerName, 0, metricsServer)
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

	if delegatedServer != nil {
		delegatedListener, err := network.NewListener().SetLogger(c.logger).
			SetFlags(c.flags, "delegated").AddTLSProtocol("h2").Build()
		if err != nil {
			return fmt.Errorf("creating delegated listener: %w", err)
		}
		shutdown.AddGrpcServer("delegated", 0, delegatedServer)
		c.logger.InfoContext(ctx, "Serving delegated workload requests", slog.Bool("writes", delegatedAudit != nil), slog.String("address", delegatedListener.Addr().String()))
		go func() {
			if err := delegatedServer.Serve(delegatedListener); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
				c.logger.ErrorContext(ctx, "Delegated gRPC server failed", slog.Any("error", err))
			}
		}()
	}

	// Start serving:
	c.logger.InfoContext(
		ctx,
		"Start serving",
		slog.String("address", listener.Addr().String()),
	)
	go func() {
		err := grpcServer.Serve(listener)
		if err != nil {
			c.logger.ErrorContext(
				ctx,
				"gRPC server failed",
				slog.Any("error", err),
			)
		}
	}()

	// Keep running till the shutdown sequence finishes:
	c.logger.InfoContext(ctx, "Waiting for shutdown to sequence to complete")
	return shutdown.Wait()
}

func (c *runnerContext) validateDelegation(issuer string) error {
	if c.flagValue("delegated-listener-address") == "" {
		return nil
	}
	if !strings.HasPrefix(issuer, "https://") {
		return errors.New("delegation requires a trusted HTTPS User RoleBinding issuer")
	}
	for _, name := range []string{"delegated-listener-tls-crt", "delegated-listener-tls-key", "delegated-provider-group", "delegated-client-id"} {
		if strings.TrimSpace(c.flagValue(name)) == "" {
			return fmt.Errorf("--%s is required for delegated workloads", name)
		}
	}
	return nil
}

var anonymousMethodsRegex = catalog.AnonymousMethodRegex()

const shortHelp = `Starts the gRPC server`

const longHelp = `
Starts the gRPC server.
`

const grpcAuthnTypeFlagHelp = `
_TYPE_ - **Deprecated and ignored.** The service now always uses
the built-in JWKS authentication and Role authorization. This flag
is accepted for backward compatibility but has no effect.
 auth service.`

const grpcAuthnExternalAddressFlagHelp = `
_ADDRESS_ - **Deprecated and ignored.** External authentication via
Authorino is no longer used. The service now validates JWT tokens
directly using JWKS endpoints discovered from the trusted token
issuers. This flag is accepted for backward compatibility but has
no effect.
`

const caFileFlagHelp = `
_FILE_ - Files or directories containing trusted CA certificates in PEM format. Used for TLS connections to the external
services.
`

const kafkaTopicPrefixFlagHelp = `
_PREFIX_ - Prefix of the Kafka topics that contain fulfillment events.
`

const grpcAuthnTrustedTokenIssuersFlagHelp = `
_ISSUERS_ - Comma separated list of token issuers that
are advertised as trusted by the gRPC server.
`

const tenancyLogicFlagHelp = `
_LOGIC_ - **Deprecated and ignored.** The service now always uses the default tenancy logic.
`

const tokenSignerCrtFlagHelp = `
_FILE_ - Path to the PEM-encoded signing certificate used to sign
JWT tokens issued by this server.
`

const tokenSignerKeyFlagHelp = `
_FILE_ - Path to the PEM-encoded private key used to sign
JWT tokens issued by this server.
`

const tokenEncryptionCrtFlagHelp = `
_FILE_ - Path to the PEM-encoded encryption certificate (public key)
of the token recipient. Used to encrypt the JWE envelope of issued tokens.
`

const tokenIssuerFlagHelp = `
_URL_ - Issuer URL for JWT tokens. Used as the iss claim. Token
consumers derive the JWKS endpoint as <issuer>/.well-known/jwks.json.
`

// storageTierNotFoundReason is the ErrorInfo reason, in the "osac" domain, of a
// Volume create that names a storage tier that does not exist. The OSAC CSI
// driver matches it (osac-csi-driver/pkg/driver/controller.go) to tell the PVC
// which tier is missing.
const storageTierNotFoundReason = "STORAGE_TIER_NOT_FOUND"

// storageTierNotFound returns the NotFound error for a missing storage tier,
// with storageTierNotFoundReason attached so that callers do not have to parse
// the message.
func storageTierNotFound(tierName string) error {
	status := grpcstatus.Newf(grpccodes.NotFound, "storage tier %q not found", tierName)
	detailed, err := status.WithDetails(&errdetails.ErrorInfo{Reason: storageTierNotFoundReason, Domain: "osac"})
	if err != nil {
		return status.Err()
	}
	return detailed.Err()
}

func newDAOTierResolver(
	tiersDAO *dao.GenericDAO[*privatev1.StorageTier],
	backendsDAO *dao.GenericDAO[*privatev1.StorageBackend],
) servers.TierResolverFunc {
	return func(ctx context.Context, tierName string) (*servers.TierResolution, error) {
		filter := fmt.Sprintf("this.metadata.name == %s", strconv.Quote(tierName))
		listResp, err := tiersDAO.List().
			SetFilter(filter).
			SetLimit(1).
			Do(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to look up storage tier %q: %w", tierName, err)
		}
		items := listResp.GetItems()
		if len(items) == 0 {
			return nil, storageTierNotFound(tierName)
		}
		// Hold a shared tier lock through Volume insertion in the same request
		// transaction. Concurrent creates can share it, while deletion must wait
		// until their Volume references are committed or rolled back.
		locked, err := tiersDAO.Get().SetId(items[0].GetId()).SetShareLock(true).Do(ctx)
		if err != nil {
			var notFound *dao.ErrNotFound
			if errors.As(err, &notFound) {
				return nil, storageTierNotFound(tierName)
			}
			return nil, fmt.Errorf("failed to lock storage tier %q: %w", tierName, err)
		}
		tier := locked.GetObject()
		if tier.GetMetadata().GetDeletionTimestamp() != nil {
			return nil, grpcstatus.Errorf(grpccodes.FailedPrecondition, "storage tier %q is being deleted", tierName)
		}

		if tier.GetStatus().GetState() != privatev1.StorageTierState_STORAGE_TIER_STATE_ACTIVE {
			return nil, grpcstatus.Errorf(grpccodes.FailedPrecondition, "storage tier %q is not active", tierName)
		}

		backends := tier.GetSpec().GetBackends()
		if len(backends) == 0 {
			return nil, grpcstatus.Errorf(grpccodes.FailedPrecondition,
				"storage tier %q has no backend associations", tierName)
		}

		selected := backends[0]
		backendID := selected.GetBackendId()

		// Volume.status.provider (and the CSI vendor routing context downstream)
		// identifies the vendor routing target, not this specific StorageBackend row, so
		// it must carry the backend's provider (e.g. "vast") rather than its
		// server-generated id -- osac-csi-driver's --vendor-controllers and
		// --vendor-sockets maps are keyed by provider, set once in the Helm
		// chart, long before any StorageBackend id exists.
		backendResp, err := backendsDAO.Get().SetId(backendID).Do(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to look up storage backend %q: %w", backendID, err)
		}
		backend := backendResp.GetObject()
		if backend == nil {
			return nil, grpcstatus.Errorf(grpccodes.NotFound, "storage backend %q not found", backendID)
		}

		return &servers.TierResolution{
			Provider: backend.GetSpec().GetProvider(),
			Protocol: tier.GetSpec().GetProtocol(),
		}, nil
	}
}

const emergencyServiceAccountsFlagHelp = `
_NAMES_ - Comma-separated list of Kubernetes service account names that are allowed to access the private API with
administrator permissions. These are intended only for emergency situations, for example when the regular authentication
mechanisms are not working. The service accounts are expected to be in the namespace where the service is deployed.
`
