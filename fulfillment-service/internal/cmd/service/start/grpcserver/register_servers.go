/*
Copyright (c) 2026 Red Hat Inc.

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
	"fmt"
	"log/slog"

	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/reflect/protoregistry"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/authz/catalog"
	"github.com/osac-project/osac/fulfillment-service/internal/billing"
	"github.com/osac-project/osac/fulfillment-service/internal/billing/pricing"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/references"
	"github.com/osac-project/osac/fulfillment-service/internal/servers"
	"github.com/osac-project/osac/fulfillment-service/internal/services"
	"github.com/osac-project/osac/fulfillment-service/internal/vault"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// ResourceServerDeps bundles the dependencies needed to construct every filterable resource's public/private
// server pair.
type ResourceServerDeps struct {
	Logger                  *slog.Logger
	PrivateAttributionLogic auth.AttributionLogic
	PublicAttributionLogic  auth.AttributionLogic
	TenancyLogic            auth.TenancyLogic
	ControllerOAuthIssuer   string
	MetricsRegisterer       prometheus.Registerer
	BillingProvider         *billing.Provider
	CatalogOptions          pricing.CatalogOptions
	HubScheme               *runtime.Scheme
	SecretStore             vault.SecretStore
	TierResolver            servers.TierResolverFunc

	// PrivateUsersServer is already constructed by the caller — the JIT provisioning interceptor needs it
	// before the gRPC server's interceptor chain is built, which happens before RegisterResourceServers is
	// called. It's threaded through here so registration still happens in one place.
	PrivateUsersServer privatev1.UsersServer

	// PrivateRoleBindingsServer is built early when used by the JIT user provisioner.
	PrivateRoleBindingsServer privatev1.RoleBindingsServer

	PermissionCatalog *catalog.Catalog

	Services *services.Flags

	// QuotaDefaultLimitScanner is the shared worker that writes the warnings a default limit
	// change leaves behind. Both default limits servers, the public one and the private one,
	// schedule their after-commit scans on it, so one worker serializes every scan. Optional:
	// without it the servers change defaults but schedule no scan.
	QuotaDefaultLimitScanner *servers.QuotaDefaultLimitScanner

	// NetworkingSettings are the networking settings of this installation. The
	// startup publishes them before it builds any server. Set them; a zero
	// value means networking and BMaaS are off, not that defaults apply.
	NetworkingSettings servers.NetworkingSettings

	// SubscriptionNamespace is the namespace of the objects that the AI Grid
	// catalog projects for subscriptions, from the
	// --ai-grid-subscription-namespace flag. Empty means
	// modelcatalog.DefaultSubscriptionNamespace.
	SubscriptionNamespace string
}

// ResourceServers exposes the constructed servers and shared infrastructure that code outside the
// registration block still needs directly.
type ResourceServers struct {
	PrivateHubsServer             privatev1.HubsServer
	PrivateComputeInstancesServer privatev1.ComputeInstancesServer
	PrivateSecretsServer          privatev1.SecretsServer
	HubClientProvider             servers.HubClientProvider
}

func newPrivateRoleBindingsServer(deps ResourceServerDeps, permissionCatalog *catalog.Catalog) (*servers.PrivateRoleBindingsServer, error) {
	server, err := servers.NewPrivateRoleBindingsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PrivateAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		SetPermissionCatalog(permissionCatalog).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create private role bindings server: %w", err)
	}
	return server, nil
}

// registerBillingResourceServers registers the private billing APIs separately from the ordinary resource servers
// because the provider is constructed by the caller. Unsupported CRUD methods use generated Unimplemented scaffolds
// and are denied by the closed billing authorization allow-list.
func registerBillingResourceServers(ctx context.Context, registrar grpc.ServiceRegistrar, logger *slog.Logger,
	provider *billing.Provider, tenancyLogic auth.TenancyLogic, metricsRegisterer prometheus.Registerer) error {
	logger.InfoContext(ctx, "Creating billing accounts servers")
	privateBillingAccountsServer, err := servers.NewPrivateBillingAccountsServer().
		SetLogger(logger).
		SetProvider(provider).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create private billing accounts server: %w", err)
	}
	privatev1.RegisterBillingAccountsServer(registrar, privateBillingAccountsServer)

	logger.InfoContext(ctx, "Creating tenant billing assignments servers")
	privateTenantBillingAssignmentsServer, err := servers.NewPrivateTenantBillingAssignmentsServer().
		SetLogger(logger).
		SetProvider(provider).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create private tenant billing assignments server: %w", err)
	}
	privatev1.RegisterTenantBillingAssignmentsServer(registrar, privateTenantBillingAssignmentsServer)

	logger.InfoContext(ctx, "Creating private price estimates server")
	privatePriceEstimatesServer, err := servers.NewPrivatePriceEstimatesServer().
		SetLogger(logger).SetProvider(provider).SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).Build()
	if err != nil {
		return fmt.Errorf("failed to create private price estimates server: %w", err)
	}
	privatev1.RegisterPriceEstimatesServer(registrar, privatePriceEstimatesServer)

	logger.InfoContext(ctx, "Creating public price estimates server")
	priceEstimatesServer, err := servers.NewPriceEstimatesServer().
		SetLogger(logger).SetProvider(provider).SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).Build()
	if err != nil {
		return fmt.Errorf("failed to create public price estimates server: %w", err)
	}
	publicv1.RegisterPriceEstimatesServer(registrar, priceEstimatesServer)
	return nil
}

// RegisterResourceServers constructs and registers every filterable resource's public and private server onto
// registrar. Takes a grpc.ServiceRegistrar, not a concrete *grpc.Server, so production and tests share the exact
// same code path.
func RegisterResourceServers(ctx context.Context, registrar grpc.ServiceRegistrar, //nolint:gocyclo
	deps ResourceServerDeps) (*ResourceServers, error) {
	auditRecordsServer, err := servers.NewAuditRecordsServer().
		SetLogger(deps.Logger).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create audit records server: %w", err)
	}
	publicv1.RegisterAuditRecordsServer(registrar, auditRecordsServer)

	var privateModelsServer *servers.PrivateModelsServer
	var privatePlacementClustersServer *servers.PrivatePlacementClustersServer
	var privateSubscriptionsServer *servers.PrivateSubscriptionsServer

	// The catalog pricing component serves only the catalog servers, so it is built only when one of them is enabled.
	var catalogPricing *servers.CatalogPricing
	if deps.Services.CaaS || deps.Services.VMaaS {
		var err error
		catalogPricing, err = servers.NewCatalogPricing().
			SetLogger(deps.Logger).
			SetProvider(deps.BillingProvider).
			SetCatalogOptions(deps.CatalogOptions).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create catalog pricing: %w", err)
		}
	}

	// CaaS: public cluster templates and catalog items
	if deps.Services.CaaS {
		deps.Logger.InfoContext(ctx, "Creating cluster templates server")
		clusterTemplatesServer, err := servers.NewClusterTemplatesServer().
			SetLogger(deps.Logger).
			SetAttributionLogic(deps.PublicAttributionLogic).
			SetTenancyLogic(deps.TenancyLogic).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			SetSecretStore(deps.SecretStore).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create cluster templates server: %w", err)
		}
		publicv1.RegisterClusterTemplatesServer(registrar, clusterTemplatesServer)

		deps.Logger.InfoContext(ctx, "Creating add-on operators server")
		addOnOperatorsServer, err := servers.NewAddOnOperatorsServer().
			SetLogger(deps.Logger).
			SetAttributionLogic(deps.PublicAttributionLogic).
			SetTenancyLogic(deps.TenancyLogic).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create add-on operators server: %w", err)
		}
		publicv1.RegisterAddOnOperatorsServer(registrar, addOnOperatorsServer)

		deps.Logger.InfoContext(ctx, "Creating cluster catalog items server")
		clusterCatalogItemsServer, err := servers.NewClusterCatalogItemsServer().
			SetLogger(deps.Logger).
			SetCatalogPricing(catalogPricing).
			SetAttributionLogic(deps.PublicAttributionLogic).
			SetTenancyLogic(deps.TenancyLogic).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create cluster catalog items server: %w", err)
		}
		publicv1.RegisterClusterCatalogItemsServer(registrar, clusterCatalogItemsServer)
	}

	if deps.Services.VMaaS {
		deps.Logger.InfoContext(ctx, "Creating compute instance catalog items server")
		computeInstanceCatalogItemsServer, err := servers.NewComputeInstanceCatalogItemsServer().
			SetLogger(deps.Logger).
			SetCatalogPricing(catalogPricing).
			SetAttributionLogic(deps.PublicAttributionLogic).
			SetTenancyLogic(deps.TenancyLogic).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create compute instance catalog items server: %w", err)
		}
		publicv1.RegisterComputeInstanceCatalogItemsServer(registrar, computeInstanceCatalogItemsServer)
	}

	if deps.Services.CaaS {
		deps.Logger.InfoContext(ctx, "Creating private cluster templates server")
		privateClusterTemplatesServer, err := servers.NewPrivateClusterTemplatesServer().
			SetLogger(deps.Logger).
			SetAttributionLogic(deps.PrivateAttributionLogic).
			SetTenancyLogic(deps.TenancyLogic).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			SetSecretStore(deps.SecretStore).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create private cluster templates server: %w", err)
		}
		privatev1.RegisterClusterTemplatesServer(registrar, privateClusterTemplatesServer)

		deps.Logger.InfoContext(ctx, "Creating private add-on operators server")
		privateAddOnOperatorsServer, err := servers.NewPrivateAddOnOperatorsServer().
			SetLogger(deps.Logger).
			SetAttributionLogic(deps.PrivateAttributionLogic).
			SetTenancyLogic(deps.TenancyLogic).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create private add-on operators server: %w", err)
		}
		privatev1.RegisterAddOnOperatorsServer(registrar, privateAddOnOperatorsServer)

		deps.Logger.InfoContext(ctx, "Creating private cluster catalog items server")
		privateClusterCatalogItemsServer, err := servers.NewPrivateClusterCatalogItemsServer().
			SetLogger(deps.Logger).
			SetAttributionLogic(deps.PrivateAttributionLogic).
			SetTenancyLogic(deps.TenancyLogic).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create private cluster catalog items server: %w", err)
		}
		privatev1.RegisterClusterCatalogItemsServer(registrar, privateClusterCatalogItemsServer)
	}

	if deps.Services.VMaaS {
		deps.Logger.InfoContext(ctx, "Creating private compute instance catalog items server")
		privateComputeInstanceCatalogItemsServer, err := servers.NewPrivateComputeInstanceCatalogItemsServer().
			SetLogger(deps.Logger).
			SetAttributionLogic(deps.PrivateAttributionLogic).
			SetTenancyLogic(deps.TenancyLogic).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create private compute instance catalog items server: %w", err)
		}
		privatev1.RegisterComputeInstanceCatalogItemsServer(registrar, privateComputeInstanceCatalogItemsServer)
	}

	if deps.Services.CaaS {
		deps.Logger.InfoContext(ctx, "Creating clusters server")
		clustersServer, err := servers.NewClustersServer().
			SetLogger(deps.Logger).
			SetAttributionLogic(deps.PublicAttributionLogic).
			SetTenancyLogic(deps.TenancyLogic).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			SetNetworkingSettings(deps.NetworkingSettings).
			SetSecretStore(deps.SecretStore).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create clusters server: %w", err)
		}
		publicv1.RegisterClustersServer(registrar, clustersServer)

		deps.Logger.InfoContext(ctx, "Creating private clusters server")
		privateClustersServer, err := servers.NewPrivateClustersServer().
			SetLogger(deps.Logger).
			SetAttributionLogic(deps.PrivateAttributionLogic).
			SetTenancyLogic(deps.TenancyLogic).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			SetNetworkingSettings(deps.NetworkingSettings).
			SetSecretStore(deps.SecretStore).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create private clusters server: %w", err)
		}
		privatev1.RegisterClustersServer(registrar, privateClustersServer)
	}

	// VMaaS: compute instance templates and compute instances.
	var privateComputeInstancesServer privatev1.ComputeInstancesServer
	if deps.Services.VMaaS {
		deps.Logger.InfoContext(ctx, "Creating compute instance templates server")
		computeInstanceTemplatesServer, err := servers.NewComputeInstanceTemplatesServer().
			SetLogger(deps.Logger).
			SetAttributionLogic(deps.PublicAttributionLogic).
			SetTenancyLogic(deps.TenancyLogic).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create compute instance templates server: %w", err)
		}
		publicv1.RegisterComputeInstanceTemplatesServer(registrar, computeInstanceTemplatesServer)

		deps.Logger.InfoContext(ctx, "Creating private compute instance templates server")
		privateComputeInstanceTemplatesServer, err := servers.NewPrivateComputeInstanceTemplatesServer().
			SetLogger(deps.Logger).
			SetAttributionLogic(deps.PrivateAttributionLogic).
			SetTenancyLogic(deps.TenancyLogic).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create private compute instance templates server: %w", err)
		}
		privatev1.RegisterComputeInstanceTemplatesServer(registrar, privateComputeInstanceTemplatesServer)

		deps.Logger.InfoContext(ctx, "Creating compute instances server")
		computeInstancesServer, err := servers.NewComputeInstancesServer().
			SetLogger(deps.Logger).
			SetAttributionLogic(deps.PublicAttributionLogic).
			SetTenancyLogic(deps.TenancyLogic).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			SetSecretStore(deps.SecretStore).
			SetNetworkingSettings(deps.NetworkingSettings).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create compute instances server: %w", err)
		}
		publicv1.RegisterComputeInstancesServer(registrar, computeInstancesServer)

		deps.Logger.InfoContext(ctx, "Creating private compute instances server")
		privateComputeInstancesServer, err = servers.NewPrivateComputeInstancesServer().
			SetLogger(deps.Logger).
			SetAttributionLogic(deps.PrivateAttributionLogic).
			SetTenancyLogic(deps.TenancyLogic).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			SetSecretStore(deps.SecretStore).
			SetNetworkingSettings(deps.NetworkingSettings).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create private compute instances server: %w", err)
		}
		privatev1.RegisterComputeInstancesServer(registrar, privateComputeInstancesServer)
	}

	// Disk images are required by both VMaaS and BMaaS workflows.
	if deps.Services.VMaaS || deps.Services.BMaaS {
		deps.Logger.InfoContext(ctx, "Creating disk images server")
		diskImagesServer, err := servers.NewDiskImagesServer().
			SetLogger(deps.Logger).
			SetAttributionLogic(deps.PublicAttributionLogic).
			SetTenancyLogic(deps.TenancyLogic).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create disk images server: %w", err)
		}
		publicv1.RegisterDiskImagesServer(registrar, diskImagesServer)

		deps.Logger.InfoContext(ctx, "Creating private disk images server")
		privateDiskImagesServer, err := servers.NewPrivateDiskImagesServer().
			SetLogger(deps.Logger).
			SetAttributionLogic(deps.PrivateAttributionLogic).
			SetTenancyLogic(deps.TenancyLogic).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create private disk images server: %w", err)
		}
		privatev1.RegisterDiskImagesServer(registrar, privateDiskImagesServer)
	}

	if deps.Services.BMaaS {
		deps.Logger.InfoContext(ctx, "Creating bare metal instance templates server")
		bareMetalInstanceTemplatesServer, err := servers.NewBareMetalInstanceTemplatesServer().
			SetLogger(deps.Logger).
			SetAttributionLogic(deps.PublicAttributionLogic).
			SetTenancyLogic(deps.TenancyLogic).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create bare metal instance templates server: %w", err)
		}
		publicv1.RegisterBareMetalInstanceTemplatesServer(registrar, bareMetalInstanceTemplatesServer)

		deps.Logger.InfoContext(ctx, "Creating bare metal instance catalog items server")
		bareMetalInstanceCatalogItemsServer, err := servers.NewBareMetalInstanceCatalogItemsServer().
			SetLogger(deps.Logger).
			SetAttributionLogic(deps.PublicAttributionLogic).
			SetTenancyLogic(deps.TenancyLogic).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create bare metal instance catalog items server: %w", err)
		}
		publicv1.RegisterBareMetalInstanceCatalogItemsServer(registrar, bareMetalInstanceCatalogItemsServer)

		deps.Logger.InfoContext(ctx, "Creating bare metal instances server")
		bareMetalInstancesServer, err := servers.NewBareMetalInstancesServer().
			SetLogger(deps.Logger).
			SetAttributionLogic(deps.PublicAttributionLogic).
			SetTenancyLogic(deps.TenancyLogic).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			SetSecretStore(deps.SecretStore).
			SetNetworkingSettings(deps.NetworkingSettings).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create bare metal instances server: %w", err)
		}
		publicv1.RegisterBareMetalInstancesServer(registrar, bareMetalInstancesServer)

		deps.Logger.InfoContext(ctx, "Creating private bare metal instance templates server")
		privateBareMetalInstanceTemplatesServer, err := servers.NewPrivateBareMetalInstanceTemplatesServer().
			SetLogger(deps.Logger).
			SetAttributionLogic(deps.PrivateAttributionLogic).
			SetTenancyLogic(deps.TenancyLogic).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create private bare metal instance templates server: %w", err)
		}
		privatev1.RegisterBareMetalInstanceTemplatesServer(registrar, privateBareMetalInstanceTemplatesServer)

		deps.Logger.InfoContext(ctx, "Creating private bare metal instance catalog items server")
		privateBareMetalInstanceCatalogItemsServer, err := servers.NewPrivateBareMetalInstanceCatalogItemsServer().
			SetLogger(deps.Logger).
			SetAttributionLogic(deps.PrivateAttributionLogic).
			SetTenancyLogic(deps.TenancyLogic).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create private bare metal instance catalog items server: %w", err)
		}
		privatev1.RegisterBareMetalInstanceCatalogItemsServer(registrar, privateBareMetalInstanceCatalogItemsServer)

		deps.Logger.InfoContext(ctx, "Creating private bare metal instances server")
		privateBareMetalInstancesServer, err := servers.NewPrivateBareMetalInstancesServer().
			SetLogger(deps.Logger).
			SetAttributionLogic(deps.PrivateAttributionLogic).
			SetTenancyLogic(deps.TenancyLogic).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			SetSecretStore(deps.SecretStore).
			SetNetworkingSettings(deps.NetworkingSettings).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create private bare metal instances server: %w", err)
		}
		privatev1.RegisterBareMetalInstancesServer(registrar, privateBareMetalInstancesServer)
	}

	// Create the private hubs server:
	deps.Logger.InfoContext(ctx, "Creating private hubs server")
	hubClientFactory := servers.NewDefaultHubClientFactory(deps.HubScheme)
	hubsBuilder := servers.NewPrivateHubsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PrivateAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		SetSecretStore(deps.SecretStore)
	if deps.Services.CaaS {
		hubsBuilder.SetClusterOrderHubClientFactory(servers.NewClusterOrderHubClientFactory(deps.HubScheme))
	}
	privateHubsServer, err := hubsBuilder.Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create hubs server: %w", err)
	}
	privatev1.RegisterHubsServer(registrar, privateHubsServer)

	// WorkloadClusters are private-cloud registrations in the shared tenant.
	deps.Logger.InfoContext(ctx, "Creating private WorkloadClusters server")
	privateWorkloadClustersServer, err := servers.NewPrivateWorkloadClustersServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PrivateAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create WorkloadClusters server: %w", err)
	}
	privatev1.RegisterWorkloadClustersServer(registrar, privateWorkloadClustersServer)

	// Create the shared hub client infrastructure for on-demand retrieval of hub K8s clients:
	deps.Logger.InfoContext(ctx, "Creating hub client infrastructure")
	secretsDAO, err := dao.NewGenericDAO[*privatev1.Secret]().
		SetLogger(deps.Logger).
		SetTenancyLogic(deps.TenancyLogic).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create secrets DAO for hub lookup: %w", err)
	}

	hubLookup := servers.NewHubLookupWithDAO(privateHubsServer, secretsDAO)
	hubClientProvider, err := servers.NewHubClientProvider().
		SetHubLookup(hubLookup).
		SetHubClientFactory(hubClientFactory).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create hub client provider: %w", err)
	}

	if deps.Services.MaaS {
		deps.Logger.InfoContext(ctx, "Creating private models server")
		privateModelsServer, err = servers.NewPrivateModelsServer().
			SetLogger(deps.Logger).
			SetAttributionLogic(deps.PrivateAttributionLogic).
			SetTenancyLogic(deps.TenancyLogic).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			SetFilterDesc((*publicv1.Model)(nil).ProtoReflect().Descriptor()).
			SetWorkloadClustersServer(privateWorkloadClustersServer).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create private models server: %w", err)
		}
		privatev1.RegisterModelsServer(registrar, privateModelsServer)

		deps.Logger.InfoContext(ctx, "Creating private placement clusters server")
		privatePlacementClustersServer, err = servers.NewPrivatePlacementClustersServer().
			SetLogger(deps.Logger).
			SetWorkloadClustersServer(privateWorkloadClustersServer).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create private placement clusters server: %w", err)
		}
		privatev1.RegisterPlacementClustersServer(registrar, privatePlacementClustersServer)
	}

	hubSecretFetcher, err := servers.NewHubSecretFetcher().
		SetHubClientProvider(hubClientProvider).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create hub secret fetcher: %w", err)
	}

	// Create the virtual networks server:
	deps.Logger.InfoContext(ctx, "Creating virtual networks server")
	virtualNetworksServer, err := servers.NewVirtualNetworksServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PublicAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		SetNetworkingSettings(deps.NetworkingSettings).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create virtual networks server: %w", err)
	}
	publicv1.RegisterVirtualNetworksServer(registrar, virtualNetworksServer)

	// Create the private virtual networks server:
	deps.Logger.InfoContext(ctx, "Creating private virtual networks server")
	privateVirtualNetworksServer, err := servers.NewPrivateVirtualNetworksServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PrivateAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		SetNetworkingSettings(deps.NetworkingSettings).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create private virtual networks server: %w", err)
	}
	privatev1.RegisterVirtualNetworksServer(registrar, privateVirtualNetworksServer)

	// Create the subnets server:
	deps.Logger.InfoContext(ctx, "Creating subnets server")
	subnetsServer, err := servers.NewSubnetsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PublicAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create subnets server: %w", err)
	}
	publicv1.RegisterSubnetsServer(registrar, subnetsServer)

	// Create the private subnets server:
	deps.Logger.InfoContext(ctx, "Creating private subnets server")
	privateSubnetsServer, err := servers.NewPrivateSubnetsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PrivateAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create private subnets server: %w", err)
	}
	privatev1.RegisterSubnetsServer(registrar, privateSubnetsServer)

	// Create the security groups server:
	deps.Logger.InfoContext(ctx, "Creating security groups server")
	securityGroupsServer, err := servers.NewSecurityGroupsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PublicAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		SetNetworkingSettings(deps.NetworkingSettings).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create security groups server: %w", err)
	}
	publicv1.RegisterSecurityGroupsServer(registrar, securityGroupsServer)

	// Create the private security groups server:
	deps.Logger.InfoContext(ctx, "Creating private security groups server")
	privateSecurityGroupsServer, err := servers.NewPrivateSecurityGroupsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PrivateAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		SetNetworkingSettings(deps.NetworkingSettings).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create private security groups server: %w", err)
	}
	privatev1.RegisterSecurityGroupsServer(registrar, privateSecurityGroupsServer)

	// Create the private network classes server:
	deps.Logger.InfoContext(ctx, "Creating private network classes server")
	privateNetworkClassesServer, err := servers.NewPrivateNetworkClassesServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PrivateAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		SetNetworkingSettings(deps.NetworkingSettings).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create private network classes server: %w", err)
	}
	privatev1.RegisterNetworkClassesServer(registrar, privateNetworkClassesServer)

	// Create the fabric domains server:
	deps.Logger.InfoContext(ctx, "Creating fabric domains server")
	fabricDomainsServer, err := servers.NewFabricDomainsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PublicAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		SetNetworkingSettings(deps.NetworkingSettings).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create fabric domains server: %w", err)
	}
	publicv1.RegisterFabricDomainsServer(registrar, fabricDomainsServer)

	// Create the private fabric domains server:
	deps.Logger.InfoContext(ctx, "Creating private fabric domains server")
	privateFabricDomainsServer, err := servers.NewPrivateFabricDomainsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PrivateAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		SetNetworkingSettings(deps.NetworkingSettings).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create private fabric domains server: %w", err)
	}
	privatev1.RegisterFabricDomainsServer(registrar, privateFabricDomainsServer)

	// VMaaS: instance types
	if deps.Services.VMaaS {
		deps.Logger.InfoContext(ctx, "Creating instance types server")
		instanceTypesServer, err := servers.NewInstanceTypesServer().
			SetLogger(deps.Logger).
			SetAttributionLogic(deps.PublicAttributionLogic).
			SetTenancyLogic(deps.TenancyLogic).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create instance types server: %w", err)
		}
		publicv1.RegisterInstanceTypesServer(registrar, instanceTypesServer)

		deps.Logger.InfoContext(ctx, "Creating private instance types server")
		privateInstanceTypesServer, err := servers.NewPrivateInstanceTypesServer().
			SetLogger(deps.Logger).
			SetAttributionLogic(deps.PrivateAttributionLogic).
			SetTenancyLogic(deps.TenancyLogic).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create private instance types server: %w", err)
		}
		privatev1.RegisterInstanceTypesServer(registrar, privateInstanceTypesServer)
	}

	// BMaaS: bare metal instance types
	if deps.Services.BMaaS {
		deps.Logger.InfoContext(ctx, "Creating bare metal instance types server")
		bareMetalInstanceTypesServer, err := servers.NewBareMetalInstanceTypesServer().
			SetLogger(deps.Logger).
			SetAttributionLogic(deps.PublicAttributionLogic).
			SetTenancyLogic(deps.TenancyLogic).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create bare metal instance types server: %w", err)
		}
		publicv1.RegisterBareMetalInstanceTypesServer(registrar, bareMetalInstanceTypesServer)

		deps.Logger.InfoContext(ctx, "Creating private bare metal instance types server")
		privateBareMetalInstanceTypesServer, err := servers.NewPrivateBareMetalInstanceTypesServer().
			SetLogger(deps.Logger).
			SetAttributionLogic(deps.PrivateAttributionLogic).
			SetTenancyLogic(deps.TenancyLogic).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create private bare metal instance types server: %w", err)
		}
		privatev1.RegisterBareMetalInstanceTypesServer(registrar, privateBareMetalInstanceTypesServer)
	}

	if deps.Services.CaaS {
		deps.Logger.InfoContext(ctx, "Creating cluster versions server")
		clusterVersionsServer, err := servers.NewClusterVersionsServer().
			SetLogger(deps.Logger).
			SetAttributionLogic(deps.PublicAttributionLogic).
			SetTenancyLogic(deps.TenancyLogic).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create cluster versions server: %w", err)
		}
		publicv1.RegisterClusterVersionsServer(registrar, clusterVersionsServer)

		deps.Logger.InfoContext(ctx, "Creating private cluster versions server")
		privateClusterVersionsServer, err := servers.NewPrivateClusterVersionsServer().
			SetLogger(deps.Logger).
			SetAttributionLogic(deps.PrivateAttributionLogic).
			SetTenancyLogic(deps.TenancyLogic).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create private cluster versions server: %w", err)
		}
		privatev1.RegisterClusterVersionsServer(registrar, privateClusterVersionsServer)
	}

	// Create the private storage backends server:
	deps.Logger.InfoContext(ctx, "Creating private storage backends server")
	privateStorageBackendsServer, err := servers.NewPrivateStorageBackendsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PrivateAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create private storage backends server: %w", err)
	}
	privatev1.RegisterStorageBackendsServer(registrar, privateStorageBackendsServer)

	// Create the private secrets server:
	deps.Logger.InfoContext(ctx, "Creating private secrets server")
	privateSecretsServer, err := servers.NewPrivateSecretsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PrivateAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		SetSecretStore(deps.SecretStore).
		SetHubSecretFetcher(hubSecretFetcher).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create private secrets server: %w", err)
	}
	privatev1.RegisterSecretsServer(registrar, privateSecretsServer)

	// Create the public secrets server:
	deps.Logger.InfoContext(ctx, "Creating public secrets server")
	publicSecretsServer, err := servers.NewSecretsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PublicAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		SetSecretStore(deps.SecretStore).
		SetHubSecretFetcher(hubSecretFetcher).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create public secrets server: %w", err)
	}
	publicv1.RegisterSecretsServer(registrar, publicSecretsServer)

	// Create the storage backends DAO for cross-resource validation in the storage tiers server:
	storageBackendsDAO, err := dao.NewGenericDAO[*privatev1.StorageBackend]().
		SetLogger(deps.Logger).
		SetTenancyLogic(deps.TenancyLogic).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create storage backends DAO: %w", err)
	}

	// Create the private storage tiers server:
	deps.Logger.InfoContext(ctx, "Creating private storage tiers server")
	privateStorageTiersServer, err := servers.NewPrivateStorageTiersServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PrivateAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		SetStorageBackendsDAO(storageBackendsDAO).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create private storage tiers server: %w", err)
	}
	privatev1.RegisterStorageTiersServer(registrar, privateStorageTiersServer)

	// Create the storage tiers server:
	deps.Logger.InfoContext(ctx, "Creating storage tiers server")
	storageTiersServer, err := servers.NewStorageTiersServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PublicAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		SetStorageBackendsDAO(storageBackendsDAO).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create storage tiers server: %w", err)
	}
	publicv1.RegisterStorageTiersServer(registrar, storageTiersServer)

	// Create the private documents server:
	deps.Logger.InfoContext(ctx, "Creating private documents server")
	privateDocumentsServer, err := servers.NewPrivateDocumentsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PrivateAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create private documents server: %w", err)
	}
	privatev1.RegisterDocumentsServer(registrar, privateDocumentsServer)

	// Create the documents server:
	deps.Logger.InfoContext(ctx, "Creating documents server")
	documentsServer, err := servers.NewDocumentsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PublicAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create documents server: %w", err)
	}
	publicv1.RegisterDocumentsServer(registrar, documentsServer)

	permissionCatalog := deps.PermissionCatalog
	if permissionCatalog == nil {
		permissionCatalog, err = catalog.Build(protoregistry.GlobalFiles)
		if err != nil {
			return nil, fmt.Errorf("failed to create permission catalog: %w", err)
		}
	}

	// Create the roles server:
	deps.Logger.InfoContext(ctx, "Creating roles server")
	rolesServer, err := servers.NewRolesServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PublicAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		SetPermissionCatalog(permissionCatalog).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create roles server: %w", err)
	}
	publicv1.RegisterRolesServer(registrar, rolesServer)

	// Create the private roles server:
	deps.Logger.InfoContext(ctx, "Creating private roles server")
	privateRolesServer, err := servers.NewPrivateRolesServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PrivateAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		SetPermissionCatalog(permissionCatalog).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create private roles server: %w", err)
	}
	privatev1.RegisterRolesServer(registrar, privateRolesServer)

	userReferenceDAO, err := dao.NewGenericDAO[*privatev1.User]().
		SetLogger(deps.Logger).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create User DAO for public reference redaction: %w", err)
	}
	userReferenceLookup := references.NewTenantScopedDAOLookupFunc(userReferenceDAO)

	// Create the role bindings server:
	deps.Logger.InfoContext(ctx, "Creating role bindings server")
	roleBindingsServer, err := servers.NewRoleBindingsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PublicAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		SetUserReferenceLookup(userReferenceLookup).
		SetPermissionCatalog(permissionCatalog).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create role bindings server: %w", err)
	}
	publicv1.RegisterRoleBindingsServer(registrar, roleBindingsServer)

	privateRoleBindingsServer := deps.PrivateRoleBindingsServer
	if privateRoleBindingsServer == nil {
		privateRoleBindingsServer, err = newPrivateRoleBindingsServer(deps, permissionCatalog)
		if err != nil {
			return nil, err
		}
	}
	privatev1.RegisterRoleBindingsServer(registrar, privateRoleBindingsServer)

	serviceAccountsServer, err := servers.NewServiceAccountsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PublicAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create service accounts server: %w", err)
	}
	publicv1.RegisterServiceAccountsServer(registrar, serviceAccountsServer)

	privateServiceAccountsServer, err := servers.NewPrivateServiceAccountsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PrivateAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create private service accounts server: %w", err)
	}
	privatev1.RegisterServiceAccountsServer(registrar, privateServiceAccountsServer)

	deps.Logger.InfoContext(ctx, "Creating notifications server")
	notificationsServer, err := servers.NewNotificationsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PublicAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create notifications server: %w", err)
	}
	publicv1.RegisterNotificationsServer(registrar, notificationsServer)

	deps.Logger.InfoContext(ctx, "Creating private notifications server")
	privateNotificationsServer, err := servers.NewPrivateNotificationsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PrivateAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create private notifications server: %w", err)
	}
	privatev1.RegisterNotificationsServer(registrar, privateNotificationsServer)

	deps.Logger.InfoContext(ctx, "Creating notification subscriptions server")
	notificationSubscriptionsServer, err := servers.NewNotificationSubscriptionsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PublicAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		SetSecretsServer(privateSecretsServer).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create notification subscriptions server: %w", err)
	}
	publicv1.RegisterNotificationSubscriptionsServer(registrar, notificationSubscriptionsServer)

	deps.Logger.InfoContext(ctx, "Creating private notification subscriptions server")
	privateNotificationSubscriptionsServer, err := servers.NewPrivateNotificationSubscriptionsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PrivateAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		SetSecretsServer(privateSecretsServer).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create private notification subscriptions server: %w", err)
	}
	privatev1.RegisterNotificationSubscriptionsServer(registrar, privateNotificationSubscriptionsServer)

	deps.Logger.InfoContext(ctx, "Creating notification subscription deliveries server")
	notificationSubscriptionDeliveriesServer, err := servers.NewNotificationSubscriptionDeliveriesServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PublicAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create notification subscription deliveries server: %w", err)
	}
	publicv1.RegisterNotificationSubscriptionDeliveriesServer(registrar, notificationSubscriptionDeliveriesServer)

	deps.Logger.InfoContext(ctx, "Creating notification subscriptions DAO")
	notificationSubscriptionsDAO, err := dao.NewGenericDAO[*privatev1.NotificationSubscription]().
		SetLogger(deps.Logger).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create notification subscriptions DAO: %w", err)
	}

	deps.Logger.InfoContext(ctx, "Creating private notification subscription deliveries server")
	privateNotificationSubscriptionDeliveriesServer, err := servers.NewPrivateNotificationSubscriptionDeliveriesServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PrivateAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		SetSubscriptionsDAO(notificationSubscriptionsDAO).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create private notification subscription deliveries server: %w", err)
	}
	privatev1.RegisterNotificationSubscriptionDeliveriesServer(registrar, privateNotificationSubscriptionDeliveriesServer)

	// Create the project memberships server:
	deps.Logger.InfoContext(ctx, "Creating project memberships server")
	projectMembershipsServer, err := servers.NewProjectMembershipsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PublicAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		SetUserReferenceLookup(userReferenceLookup).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create project memberships server: %w", err)
	}
	publicv1.RegisterProjectMembershipsServer(registrar, projectMembershipsServer)

	// Create the private project memberships server:
	deps.Logger.InfoContext(ctx, "Creating private project memberships server")
	privateProjectMembershipsServer, err := servers.NewPrivateProjectMembershipsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PrivateAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create private project memberships server: %w", err)
	}
	privatev1.RegisterProjectMembershipsServer(registrar, privateProjectMembershipsServer)

	// Create the external IP pools server (read-only: List + Get):
	deps.Logger.InfoContext(ctx, "Creating external IP pools server")
	externalIPPoolsServer, err := servers.NewExternalIPPoolsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PublicAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		SetNetworkingSettings(deps.NetworkingSettings).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create external IP pools server: %w", err)
	}
	publicv1.RegisterExternalIPPoolsServer(registrar, externalIPPoolsServer)

	// Create the private external IP pools server:
	deps.Logger.InfoContext(ctx, "Creating private external IP pools server")
	privateExternalIPPoolsServer, err := servers.NewPrivateExternalIPPoolsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PrivateAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		SetNetworkingSettings(deps.NetworkingSettings).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create private external IP pools server: %w", err)
	}
	privatev1.RegisterExternalIPPoolsServer(registrar, privateExternalIPPoolsServer)

	// Create the external IPs server:
	deps.Logger.InfoContext(ctx, "Creating external IPs server")
	externalIPsServer, err := servers.NewExternalIPsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PublicAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		SetNetworkingSettings(deps.NetworkingSettings).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create external IPs server: %w", err)
	}
	publicv1.RegisterExternalIPsServer(registrar, externalIPsServer)

	// Create the private external IPs server:
	deps.Logger.InfoContext(ctx, "Creating private external IPs server")
	privateExternalIPsServer, err := servers.NewPrivateExternalIPsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PrivateAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		SetNetworkingSettings(deps.NetworkingSettings).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create private external IPs server: %w", err)
	}
	privatev1.RegisterExternalIPsServer(registrar, privateExternalIPsServer)

	// Create the external IP attachments server:
	deps.Logger.InfoContext(ctx, "Creating external IP attachments server")
	externalIPAttachmentsServer, err := servers.NewExternalIPAttachmentsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PublicAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		SetNetworkingSettings(deps.NetworkingSettings).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create external IP attachments server: %w", err)
	}
	publicv1.RegisterExternalIPAttachmentsServer(registrar, externalIPAttachmentsServer)

	// Create the private external IP attachments server:
	deps.Logger.InfoContext(ctx, "Creating private external IP attachments server")
	privateExternalIPAttachmentsServer, err := servers.NewPrivateExternalIPAttachmentsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PrivateAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		SetNetworkingSettings(deps.NetworkingSettings).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create private external IP attachments server: %w", err)
	}
	privatev1.RegisterExternalIPAttachmentsServer(registrar, privateExternalIPAttachmentsServer)

	// Create the NAT gateways server:
	deps.Logger.InfoContext(ctx, "Creating NAT gateways server")
	natGatewaysServer, err := servers.NewNATGatewaysServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PublicAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create NAT gateways server: %w", err)
	}
	publicv1.RegisterNATGatewaysServer(registrar, natGatewaysServer)

	// Create the private NAT gateways server:
	deps.Logger.InfoContext(ctx, "Creating private NAT gateways server")
	privateNATGatewaysServer, err := servers.NewPrivateNATGatewaysServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PrivateAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create private NAT gateways server: %w", err)
	}
	privatev1.RegisterNATGatewaysServer(registrar, privateNATGatewaysServer)

	// Quota APIs stay registered when enforcement is off: the provider seeds limits and the
	// tenant/project controllers delete quota rows.
	// Create the public quota limits server:
	deps.Logger.InfoContext(ctx, "Creating quota limits server")
	quotaLimitsServer, err := servers.NewQuotaLimitsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PublicAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create quota limits server: %w", err)
	}
	publicv1.RegisterQuotaLimitsServer(registrar, quotaLimitsServer)

	// Create the private quota limits server:
	deps.Logger.InfoContext(ctx, "Creating private quota limits server")
	privateQuotaLimitsServer, err := servers.NewPrivateQuotaLimitsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PrivateAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create private quota limits server: %w", err)
	}
	privatev1.RegisterQuotaLimitsServer(registrar, privateQuotaLimitsServer)

	// Create the public quota default limits server:
	deps.Logger.InfoContext(ctx, "Creating quota default limits server")
	quotaDefaultLimitsServer, err := servers.NewQuotaDefaultLimitsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PublicAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		SetScanner(deps.QuotaDefaultLimitScanner).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create quota default limits server: %w", err)
	}
	publicv1.RegisterQuotaDefaultLimitsServer(registrar, quotaDefaultLimitsServer)

	// Create the private quota default limits server:
	deps.Logger.InfoContext(ctx, "Creating private quota default limits server")
	privateQuotaDefaultLimitsServer, err := servers.NewPrivateQuotaDefaultLimitsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PrivateAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		SetScanner(deps.QuotaDefaultLimitScanner).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create private quota default limits server: %w", err)
	}
	privatev1.RegisterQuotaDefaultLimitsServer(registrar, privateQuotaDefaultLimitsServer)

	// Create the public quota thresholds server:
	deps.Logger.InfoContext(ctx, "Creating quota thresholds server")
	quotaThresholdsServer, err := servers.NewQuotaThresholdsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PublicAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create quota thresholds server: %w", err)
	}
	publicv1.RegisterQuotaThresholdsServer(registrar, quotaThresholdsServer)

	// Create the private quota thresholds server:
	deps.Logger.InfoContext(ctx, "Creating private quota thresholds server")
	privateQuotaThresholdsServer, err := servers.NewPrivateQuotaThresholdsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PrivateAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create private quota thresholds server: %w", err)
	}
	privatev1.RegisterQuotaThresholdsServer(registrar, privateQuotaThresholdsServer)

	// Create the public quota limit requests server:
	deps.Logger.InfoContext(ctx, "Creating quota limit requests server")
	quotaLimitRequestsServer, err := servers.NewQuotaLimitRequestsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PublicAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create quota limit requests server: %w", err)
	}
	publicv1.RegisterQuotaLimitRequestsServer(registrar, quotaLimitRequestsServer)

	// Create the private quota limit requests server:
	deps.Logger.InfoContext(ctx, "Creating private quota limit requests server")
	privateQuotaLimitRequestsServer, err := servers.NewPrivateQuotaLimitRequestsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PrivateAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create private quota limit requests server: %w", err)
	}
	privatev1.RegisterQuotaLimitRequestsServer(registrar, privateQuotaLimitRequestsServer)

	// Create the public quota usage server:
	deps.Logger.InfoContext(ctx, "Creating quota usage server")
	quotaUsageServer, err := servers.NewQuotaUsageServer().
		SetLogger(deps.Logger).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create quota usage server: %w", err)
	}
	publicv1.RegisterQuotaUsageServer(registrar, quotaUsageServer)

	// Create the private quota usage server:
	deps.Logger.InfoContext(ctx, "Creating private quota usage server")
	privateQuotaUsageServer, err := servers.NewPrivateQuotaUsageServer().
		SetLogger(deps.Logger).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create private quota usage server: %w", err)
	}
	privatev1.RegisterQuotaUsageServer(registrar, privateQuotaUsageServer)

	// Create the public tenants server:
	deps.Logger.InfoContext(ctx, "Creating public tenants server")
	publicTenantsServer, err := servers.NewTenantsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PublicAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create public tenants server: %w", err)
	}
	publicv1.RegisterTenantsServer(registrar, publicTenantsServer)
	// Create the private tenants server:
	deps.Logger.InfoContext(ctx, "Creating private tenants server")
	privateTenantsServer, err := servers.NewPrivateTenantsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PrivateAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create private tenants server: %w", err)
	}
	privatev1.RegisterTenantsServer(registrar, privateTenantsServer)
	if deps.Services.MaaS {
		deps.Logger.InfoContext(ctx, "Creating private subscriptions server")
		privateSubscriptionsServer, err = servers.NewPrivateSubscriptionsServer().
			SetLogger(deps.Logger).
			SetAttributionLogic(deps.PrivateAttributionLogic).
			SetTenancyLogic(deps.TenancyLogic).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			SetFilterDesc((*publicv1.Subscription)(nil).ProtoReflect().Descriptor()).
			SetModelsServer(privateModelsServer).
			SetTenantsServer(privateTenantsServer).
			SetNamespace(deps.SubscriptionNamespace).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create private subscriptions server: %w", err)
		}
		privatev1.RegisterSubscriptionsServer(registrar, privateSubscriptionsServer)

		deps.Logger.InfoContext(ctx, "Creating public subscriptions server")
		subscriptionsServer, err := servers.NewSubscriptionsServer().
			SetLogger(deps.Logger).
			SetAttributionLogic(deps.PublicAttributionLogic).
			SetTenancyLogic(deps.TenancyLogic).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			// No delegate: the builder creates a private server with the public
			// attribution logic, so public creates record the calling user.
			SetTenantsServer(privateTenantsServer).
			SetModelsServer(privateModelsServer).
			SetNamespace(deps.SubscriptionNamespace).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create subscriptions server: %w", err)
		}
		publicv1.RegisterSubscriptionsServer(registrar, subscriptionsServer)

		deps.Logger.InfoContext(ctx, "Creating public models server")
		modelsServer, err := servers.NewModelsServer().
			SetLogger(deps.Logger).
			SetAttributionLogic(deps.PublicAttributionLogic).
			SetTenancyLogic(deps.TenancyLogic).
			SetMetricsRegisterer(deps.MetricsRegisterer).
			SetWorkloadClustersServer(privateWorkloadClustersServer).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create public models server: %w", err)
		}
		publicv1.RegisterModelsServer(registrar, modelsServer)

		deps.Logger.InfoContext(ctx, "Creating public placement clusters server")
		placementClustersServer, err := servers.NewPlacementClustersServer().
			SetLogger(deps.Logger).
			SetDelegate(privatePlacementClustersServer).
			Build()
		if err != nil {
			return nil, fmt.Errorf("failed to create public placement clusters server: %w", err)
		}
		publicv1.RegisterPlacementClustersServer(registrar, placementClustersServer)
	}

	// Create the public identity providers server:
	deps.Logger.InfoContext(ctx, "Creating public identity providers server")
	publicIdentityProvidersServer, err := servers.NewIdentityProvidersServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PublicAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create public identity providers server: %w", err)
	}
	publicv1.RegisterIdentityProvidersServer(registrar, publicIdentityProvidersServer)

	// Create the private identity providers server:
	deps.Logger.InfoContext(ctx, "Creating private identity providers server")
	privateIdentityProvidersServer, err := servers.NewPrivateIdentityProvidersServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PrivateAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		SetSecretStore(deps.SecretStore).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create private identity providers server: %w", err)
	}
	privatev1.RegisterIdentityProvidersServer(registrar, privateIdentityProvidersServer)

	// Create the public projects server:
	deps.Logger.InfoContext(ctx, "Creating public projects server")
	publicProjectsServer, err := servers.NewProjectsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PublicAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create public projects server: %w", err)
	}
	publicv1.RegisterProjectsServer(registrar, publicProjectsServer)

	// Create the private projects server:
	deps.Logger.InfoContext(ctx, "Creating private projects server")
	privateProjectsServer, err := servers.NewPrivateProjectsServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PrivateAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetControllerOAuthIssuer(deps.ControllerOAuthIssuer).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create private projects server: %w", err)
	}
	privatev1.RegisterProjectsServer(registrar, privateProjectsServer)

	// Create the volumes server:
	deps.Logger.InfoContext(ctx, "Creating volumes server")
	volumesServer, err := servers.NewVolumesServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PublicAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		SetTierResolver(deps.TierResolver).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create volumes server: %w", err)
	}
	publicv1.RegisterVolumesServer(registrar, volumesServer)

	// Create the private volumes server:
	deps.Logger.InfoContext(ctx, "Creating private volumes server")
	privateVolumesServer, err := servers.NewPrivateVolumesServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PrivateAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		SetTierResolver(deps.TierResolver).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create private volumes server: %w", err)
	}
	privatev1.RegisterVolumesServer(registrar, privateVolumesServer)

	// Create the public users server:
	deps.Logger.InfoContext(ctx, "Creating public users server")
	publicUsersServer, err := servers.NewUsersServer().
		SetLogger(deps.Logger).
		SetAttributionLogic(deps.PublicAttributionLogic).
		SetTenancyLogic(deps.TenancyLogic).
		SetMetricsRegisterer(deps.MetricsRegisterer).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create public users server: %w", err)
	}
	publicv1.RegisterUsersServer(registrar, publicUsersServer)

	// Register the private users server. It's already constructed — see the PrivateUsersServer doc comment.
	privatev1.RegisterUsersServer(registrar, deps.PrivateUsersServer)

	return &ResourceServers{
		PrivateHubsServer:             privateHubsServer,
		PrivateComputeInstancesServer: privateComputeInstancesServer,
		PrivateSecretsServer:          privateSecretsServer,
		HubClientProvider:             hubClientProvider,
	}, nil
}
