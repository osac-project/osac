/*
Copyright (c) 2026 Red Hat, Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package grpcserver

import (
	"fmt"
	"log/slog"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/references"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func registerReferenceLookups(
	validator *references.ReferenceValidator,
	logger *slog.Logger,
	tenancyLogic auth.TenancyLogic,
	metricsRegisterer prometheus.Registerer,
) error {
	// Billing references are platform scoped: assignment ownership must not scope a
	// system-owned account name to the billed tenant/project. DAO visibility still applies.
	billingAccountsDAO, err := dao.NewGenericDAO[*privatev1.BillingAccount]().
		SetLogger(logger).
		SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create BillingAccount DAO for reference lookups: %w", err)
	}
	references.RegisterPlatformScopedDAOLookup(validator, "osac.private.v1.BillingAccountReference", billingAccountsDAO)

	// Networking references
	virtualNetworksDAO, err := dao.NewGenericDAO[*privatev1.VirtualNetwork]().
		SetLogger(logger).
		SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create VirtualNetwork DAO for reference lookups: %w", err)
	}
	references.RegisterDAOLookup(validator, "osac.private.v1.VirtualNetworkReference", virtualNetworksDAO)
	references.RegisterDAOLookup(validator, "osac.public.v1.VirtualNetworkReference", virtualNetworksDAO)
	references.RegisterDAOLookup(validator, "osac.private.v1.VirtualNetworkLocalReference", virtualNetworksDAO)
	references.RegisterDAOLookup(validator, "osac.public.v1.VirtualNetworkLocalReference", virtualNetworksDAO)

	networkClassesDAO, err := dao.NewGenericDAO[*privatev1.NetworkClass]().
		SetLogger(logger).
		SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create NetworkClass DAO for reference lookups: %w", err)
	}
	references.RegisterDAOLookup(validator, "osac.private.v1.NetworkClassReference", networkClassesDAO)

	subnetsDAO, err := dao.NewGenericDAO[*privatev1.Subnet]().
		SetLogger(logger).
		SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create Subnet DAO for reference lookups: %w", err)
	}
	references.RegisterDAOLookup(validator, "osac.private.v1.SubnetReference", subnetsDAO)
	references.RegisterDAOLookup(validator, "osac.public.v1.SubnetReference", subnetsDAO)
	references.RegisterDAOLookup(validator, "osac.private.v1.SubnetLocalReference", subnetsDAO)
	references.RegisterDAOLookup(validator, "osac.public.v1.SubnetLocalReference", subnetsDAO)

	securityGroupsDAO, err := dao.NewGenericDAO[*privatev1.SecurityGroup]().
		SetLogger(logger).
		SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create SecurityGroup DAO for reference lookups: %w", err)
	}
	references.RegisterDAOLookup(validator, "osac.private.v1.SecurityGroupLocalReference", securityGroupsDAO)
	references.RegisterDAOLookup(validator, "osac.public.v1.SecurityGroupLocalReference", securityGroupsDAO)

	externalIPsDAO, err := dao.NewGenericDAO[*privatev1.ExternalIP]().
		SetLogger(logger).
		SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create ExternalIP DAO for reference lookups: %w", err)
	}
	references.RegisterDAOLookup(validator, "osac.private.v1.ExternalIPReference", externalIPsDAO)
	references.RegisterDAOLookup(validator, "osac.public.v1.ExternalIPReference", externalIPsDAO)
	references.RegisterDAOLookup(validator, "osac.private.v1.ExternalIPLocalReference", externalIPsDAO)
	references.RegisterDAOLookup(validator, "osac.public.v1.ExternalIPLocalReference", externalIPsDAO)

	natGatewaysDAO, err := dao.NewGenericDAO[*privatev1.NATGateway]().
		SetLogger(logger).
		SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create NATGateway DAO for reference lookups: %w", err)
	}
	// The NATGateway reference is reachable from the ExternalIP status
	// attribution, which callers cannot set but the validator still scans.
	references.RegisterDAOLookup(validator, "osac.private.v1.NATGatewayLocalReference", natGatewaysDAO)
	references.RegisterDAOLookup(validator, "osac.public.v1.NATGatewayLocalReference", natGatewaysDAO)

	externalIPPoolsDAO, err := dao.NewGenericDAO[*privatev1.ExternalIPPool]().
		SetLogger(logger).
		SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create ExternalIPPool DAO for reference lookups: %w", err)
	}
	// ExternalIPPools are platform-scoped; searches are limited to caller-visible pools.
	references.RegisterPlatformScopedDAOLookup(
		validator,
		"osac.private.v1.ExternalIPPoolReference",
		externalIPPoolsDAO,
	)
	references.RegisterPlatformScopedDAOLookup(
		validator,
		"osac.public.v1.ExternalIPPoolReference",
		externalIPPoolsDAO,
	)

	// Compute references
	computeInstancesDAO, err := dao.NewGenericDAO[*privatev1.ComputeInstance]().
		SetLogger(logger).
		SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create ComputeInstance DAO for reference lookups: %w", err)
	}
	references.RegisterDAOLookup(validator, "osac.private.v1.ComputeInstanceReference", computeInstancesDAO)
	references.RegisterDAOLookup(validator, "osac.public.v1.ComputeInstanceReference", computeInstancesDAO)
	references.RegisterDAOLookup(validator, "osac.private.v1.ComputeInstanceLocalReference", computeInstancesDAO)
	references.RegisterDAOLookup(validator, "osac.public.v1.ComputeInstanceLocalReference", computeInstancesDAO)

	computeInstanceTemplatesDAO, err := dao.NewGenericDAO[*privatev1.ComputeInstanceTemplate]().
		SetLogger(logger).
		SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create ComputeInstanceTemplate DAO for reference lookups: %w", err)
	}
	references.RegisterDAOLookup(validator, "osac.private.v1.ComputeInstanceTemplateReference", computeInstanceTemplatesDAO)
	references.RegisterDAOLookup(validator, "osac.public.v1.ComputeInstanceTemplateReference", computeInstanceTemplatesDAO)

	computeInstanceCatalogItemsDAO, err := dao.NewGenericDAO[*privatev1.ComputeInstanceCatalogItem]().
		SetLogger(logger).
		SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create ComputeInstanceCatalogItem DAO for reference lookups: %w", err)
	}
	references.RegisterDAOLookup(validator, "osac.private.v1.ComputeInstanceCatalogItemReference", computeInstanceCatalogItemsDAO)
	references.RegisterDAOLookup(validator, "osac.public.v1.ComputeInstanceCatalogItemReference", computeInstanceCatalogItemsDAO)

	instanceTypesDAO, err := dao.NewGenericDAO[*privatev1.InstanceType]().
		SetLogger(logger).
		SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create InstanceType DAO for reference lookups: %w", err)
	}
	references.RegisterDAOLookup(validator, "osac.private.v1.InstanceTypeReference", instanceTypesDAO)
	references.RegisterDAOLookup(validator, "osac.private.v1.InstanceTypeLocalReference", instanceTypesDAO)
	references.RegisterDAOLookup(validator, "osac.public.v1.InstanceTypeReference", instanceTypesDAO)
	references.RegisterDAOLookup(validator, "osac.public.v1.InstanceTypeLocalReference", instanceTypesDAO)

	diskImagesDAO, err := dao.NewGenericDAO[*privatev1.DiskImage]().
		SetLogger(logger).
		SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create DiskImage DAO for reference lookups: %w", err)
	}
	references.RegisterDAOLookup(validator, "osac.private.v1.DiskImageReference", diskImagesDAO)
	references.RegisterDAOLookup(validator, "osac.public.v1.DiskImageReference", diskImagesDAO)

	storageTiersDAO, err := dao.NewGenericDAO[*privatev1.StorageTier]().
		SetLogger(logger).
		SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create StorageTier DAO for reference lookups: %w", err)
	}
	// OSAC-7515: StorageTiers are platform-scoped; resolve names across the
	// caller-visible tiers instead of restricting them to the instance tenant.
	references.RegisterPlatformScopedDAOLookup(
		validator,
		"osac.private.v1.StorageTierReference",
		storageTiersDAO,
	)
	references.RegisterPlatformScopedDAOLookup(
		validator,
		"osac.public.v1.StorageTierReference",
		storageTiersDAO,
	)

	// Cluster and bare metal references
	clustersDAO, err := dao.NewGenericDAO[*privatev1.Cluster]().
		SetLogger(logger).
		SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create Cluster DAO for reference lookups: %w", err)
	}
	references.RegisterDAOLookup(validator, "osac.private.v1.ClusterReference", clustersDAO)
	references.RegisterDAOLookup(validator, "osac.public.v1.ClusterReference", clustersDAO)
	references.RegisterDAOLookup(validator, "osac.private.v1.ClusterLocalReference", clustersDAO)
	references.RegisterDAOLookup(validator, "osac.public.v1.ClusterLocalReference", clustersDAO)

	clusterTemplatesDAO, err := dao.NewGenericDAO[*privatev1.ClusterTemplate]().
		SetLogger(logger).
		SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create ClusterTemplate DAO for reference lookups: %w", err)
	}
	references.RegisterDAOLookup(validator, "osac.private.v1.ClusterTemplateReference", clusterTemplatesDAO)
	references.RegisterDAOLookup(validator, "osac.public.v1.ClusterTemplateReference", clusterTemplatesDAO)

	addOnOperatorsDAO, err := dao.NewGenericDAO[*privatev1.AddOnOperator]().
		SetLogger(logger).
		SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create AddOnOperator DAO for reference lookups: %w", err)
	}
	references.RegisterDAOLookup(validator, "osac.private.v1.AddOnOperatorLocalReference", addOnOperatorsDAO)
	references.RegisterDAOLookup(validator, "osac.public.v1.AddOnOperatorLocalReference", addOnOperatorsDAO)

	clusterCatalogItemsDAO, err := dao.NewGenericDAO[*privatev1.ClusterCatalogItem]().
		SetLogger(logger).
		SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create ClusterCatalogItem DAO for reference lookups: %w", err)
	}
	references.RegisterDAOLookup(validator, "osac.private.v1.ClusterCatalogItemReference", clusterCatalogItemsDAO)
	references.RegisterDAOLookup(validator, "osac.public.v1.ClusterCatalogItemReference", clusterCatalogItemsDAO)

	bareMetalInstancesDAO, err := dao.NewGenericDAO[*privatev1.BareMetalInstance]().
		SetLogger(logger).
		SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create BareMetalInstance DAO for reference lookups: %w", err)
	}
	references.RegisterDAOLookup(validator, "osac.private.v1.BareMetalInstanceReference", bareMetalInstancesDAO)
	references.RegisterDAOLookup(validator, "osac.public.v1.BareMetalInstanceReference", bareMetalInstancesDAO)
	references.RegisterDAOLookup(validator, "osac.private.v1.BareMetalInstanceLocalReference", bareMetalInstancesDAO)
	references.RegisterDAOLookup(validator, "osac.public.v1.BareMetalInstanceLocalReference", bareMetalInstancesDAO)

	bareMetalInstanceCatalogItemsDAO, err := dao.NewGenericDAO[*privatev1.BareMetalInstanceCatalogItem]().
		SetLogger(logger).
		SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create BareMetalInstanceCatalogItem DAO for reference lookups: %w", err)
	}
	references.RegisterDAOLookup(validator, "osac.private.v1.BareMetalInstanceCatalogItemReference", bareMetalInstanceCatalogItemsDAO)
	references.RegisterDAOLookup(validator, "osac.public.v1.BareMetalInstanceCatalogItemReference", bareMetalInstanceCatalogItemsDAO)

	bareMetalInstanceTemplatesDAO, err := dao.NewGenericDAO[*privatev1.BareMetalInstanceTemplate]().
		SetLogger(logger).
		SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create BareMetalInstanceTemplate DAO for reference lookups: %w", err)
	}
	references.RegisterDAOLookup(validator, "osac.private.v1.BareMetalInstanceTemplateReference", bareMetalInstanceTemplatesDAO)
	references.RegisterDAOLookup(validator, "osac.public.v1.BareMetalInstanceTemplateReference", bareMetalInstanceTemplatesDAO)

	bareMetalInstanceTypesDAO, err := dao.NewGenericDAO[*privatev1.BareMetalInstanceType]().
		SetLogger(logger).
		SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create BareMetalInstanceType DAO for reference lookups: %w", err)
	}
	references.RegisterDAOLookup(validator, "osac.private.v1.BareMetalInstanceTypeReference", bareMetalInstanceTypesDAO)
	references.RegisterDAOLookup(validator, "osac.public.v1.BareMetalInstanceTypeReference", bareMetalInstanceTypesDAO)

	// IAM references
	rolesDAO, err := dao.NewGenericDAO[*privatev1.Role]().
		SetLogger(logger).
		SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create Role DAO for reference lookups: %w", err)
	}
	// Role names are globally unique and roles are not tenant- or project-scoped.
	roleLookup := references.NewDAOLookupFunc(rolesDAO)
	validator.Register("osac.private.v1.RoleReference", roleLookup)
	validator.Register("osac.public.v1.RoleReference", roleLookup)

	refUsersDAO, err := dao.NewGenericDAO[*privatev1.User]().
		SetLogger(logger).
		SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create User DAO for reference lookups: %w", err)
	}
	references.RegisterDAOLookup(validator, "osac.private.v1.UserReference", refUsersDAO)
	references.RegisterDAOLookup(validator, "osac.public.v1.UserReference", refUsersDAO)

	// Cluster version references
	clusterVersionsDAO, err := dao.NewGenericDAO[*privatev1.ClusterVersion]().
		SetLogger(logger).
		SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create ClusterVersion DAO for reference lookups: %w", err)
	}
	references.RegisterDAOLookup(validator, "osac.private.v1.ClusterVersionReference", clusterVersionsDAO)
	references.RegisterDAOLookup(validator, "osac.public.v1.ClusterVersionReference", clusterVersionsDAO)

	// Secret references. One registration covers every SecretLocalReference field (cluster
	// pull_secret_secret, hub kubeconfig_secret, cluster template defaults, and identity
	// provider client_secret_secret). Without this, the interceptor returns Internal
	// ("no lookup registered") on Create/Update before handlers run.
	secretsDAO, err := dao.NewGenericDAO[*privatev1.Secret]().
		SetLogger(logger).
		SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create Secret DAO for reference lookups: %w", err)
	}
	validator.Register(
		"osac.private.v1.SecretLocalReference",
		references.NewScopedDAOLookupFunc(secretsDAO),
	)
	validator.Register(
		"osac.public.v1.SecretLocalReference",
		references.NewScopedDAOLookupFunc(secretsDAO),
	)

	// WorkloadCluster registrations and their source Hubs are provider-owned in the shared tenant.
	hubsDAO, err := dao.NewGenericDAO[*privatev1.Hub]().
		SetLogger(logger).
		SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create Hub DAO for WorkloadCluster reference lookups: %w", err)
	}
	references.RegisterPlatformScopedDAOLookup(validator, "osac.private.v1.HubLocalReference", hubsDAO)

	workloadClustersDAO, err := dao.NewGenericDAO[*privatev1.WorkloadCluster]().
		SetLogger(logger).
		SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create WorkloadCluster DAO for reference lookups: %w", err)
	}
	references.RegisterPlatformScopedDAOLookup(
		validator,
		"osac.private.v1.WorkloadClusterLocalReference",
		workloadClustersDAO,
	)

	// Notification subscription references on delivery objects.
	notificationSubscriptionsDAO, err := dao.NewGenericDAO[*privatev1.NotificationSubscription]().
		SetLogger(logger).
		SetTenancyLogic(tenancyLogic).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create NotificationSubscription DAO for reference lookups: %w", err)
	}
	references.RegisterDAOLookup(validator,
		"osac.private.v1.NotificationSubscriptionLocalReference", notificationSubscriptionsDAO)
	references.RegisterDAOLookup(validator,
		"osac.public.v1.NotificationSubscriptionLocalReference", notificationSubscriptionsDAO)

	return nil
}
