/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "may not use this file except in compliance with
the License. You may obtain a copy of the License at

   http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

func newDocumentOwnerRegistry(
	logger *slog.Logger,
	tenancy auth.TenancyLogic,
	evaluator auth.AuthorizationEvaluator,
	registerer prometheus.Registerer,
	notificationsIssuer string,
) (*documentOwnerRegistry, error) {
	if logger == nil {
		return nil, errors.New("logger is mandatory")
	}
	if tenancy == nil {
		return nil, errors.New("tenancy logic is mandatory")
	}
	if evaluator == nil {
		return nil, errors.New("authorization evaluator is mandatory")
	}
	registry := &documentOwnerRegistry{
		logger:    logger,
		tenancy:   tenancy,
		evaluator: evaluator,
		branches:  make(map[protoreflect.Name]documentOwnerDescriptor),
	}
	registrations := []func() error{
		func() error {
			return registerDocumentOwner[*privatev1.AddOnOperator](registry, registerer, "add_on_operator",
				ownerMethods(publicv1.AddOnOperators_Get_FullMethodName, privatev1.AddOnOperators_Get_FullMethodName),
				ownerMethods("", privatev1.AddOnOperators_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.BareMetalInstance](registry, registerer, "bare_metal_instance",
				ownerMethods(publicv1.BareMetalInstances_Get_FullMethodName, privatev1.BareMetalInstances_Get_FullMethodName),
				ownerMethods(publicv1.BareMetalInstances_Update_FullMethodName, privatev1.BareMetalInstances_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.BareMetalInstanceCatalogItem](registry, registerer, "bare_metal_instance_catalog_item",
				ownerMethods(publicv1.BareMetalInstanceCatalogItems_Get_FullMethodName, privatev1.BareMetalInstanceCatalogItems_Get_FullMethodName),
				ownerMethods(publicv1.BareMetalInstanceCatalogItems_Update_FullMethodName, privatev1.BareMetalInstanceCatalogItems_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.BareMetalInstanceTemplate](registry, registerer, "bare_metal_instance_template",
				ownerMethods(publicv1.BareMetalInstanceTemplates_Get_FullMethodName, privatev1.BareMetalInstanceTemplates_Get_FullMethodName),
				ownerMethods(publicv1.BareMetalInstanceTemplates_Update_FullMethodName, privatev1.BareMetalInstanceTemplates_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.BareMetalInstanceType](registry, registerer, "bare_metal_instance_type",
				ownerMethods(publicv1.BareMetalInstanceTypes_Get_FullMethodName, privatev1.BareMetalInstanceTypes_Get_FullMethodName),
				ownerMethods("", privatev1.BareMetalInstanceTypes_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.Cluster](registry, registerer, "cluster",
				ownerMethods(publicv1.Clusters_Get_FullMethodName, privatev1.Clusters_Get_FullMethodName),
				ownerMethods(publicv1.Clusters_Update_FullMethodName, privatev1.Clusters_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.ClusterCatalogItem](registry, registerer, "cluster_catalog_item",
				ownerMethods(publicv1.ClusterCatalogItems_Get_FullMethodName, privatev1.ClusterCatalogItems_Get_FullMethodName),
				ownerMethods(publicv1.ClusterCatalogItems_Update_FullMethodName, privatev1.ClusterCatalogItems_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.ClusterTemplate](registry, registerer, "cluster_template",
				ownerMethods(publicv1.ClusterTemplates_Get_FullMethodName, privatev1.ClusterTemplates_Get_FullMethodName),
				ownerMethods(publicv1.ClusterTemplates_Update_FullMethodName, privatev1.ClusterTemplates_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.ClusterVersion](registry, registerer, "cluster_version",
				ownerMethods(publicv1.ClusterVersions_Get_FullMethodName, privatev1.ClusterVersions_Get_FullMethodName),
				ownerMethods(publicv1.ClusterVersions_Update_FullMethodName, privatev1.ClusterVersions_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.ComputeInstance](registry, registerer, "compute_instance",
				ownerMethods(publicv1.ComputeInstances_Get_FullMethodName, privatev1.ComputeInstances_Get_FullMethodName),
				ownerMethods(publicv1.ComputeInstances_Update_FullMethodName, privatev1.ComputeInstances_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.ComputeInstanceCatalogItem](registry, registerer, "compute_instance_catalog_item",
				ownerMethods(publicv1.ComputeInstanceCatalogItems_Get_FullMethodName, privatev1.ComputeInstanceCatalogItems_Get_FullMethodName),
				ownerMethods(publicv1.ComputeInstanceCatalogItems_Update_FullMethodName, privatev1.ComputeInstanceCatalogItems_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.ComputeInstanceTemplate](registry, registerer, "compute_instance_template",
				ownerMethods(publicv1.ComputeInstanceTemplates_Get_FullMethodName, privatev1.ComputeInstanceTemplates_Get_FullMethodName),
				ownerMethods(publicv1.ComputeInstanceTemplates_Update_FullMethodName, privatev1.ComputeInstanceTemplates_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.DiskImage](registry, registerer, "disk_image",
				ownerMethods(publicv1.DiskImages_Get_FullMethodName, privatev1.DiskImages_Get_FullMethodName),
				ownerMethods(publicv1.DiskImages_Update_FullMethodName, privatev1.DiskImages_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.ExternalIP](registry, registerer, "external_ip",
				ownerMethods(publicv1.ExternalIPs_Get_FullMethodName, privatev1.ExternalIPs_Get_FullMethodName),
				ownerMethods("", privatev1.ExternalIPs_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.ExternalIPAttachment](registry, registerer, "external_ip_attachment",
				ownerMethods(publicv1.ExternalIPAttachments_Get_FullMethodName, privatev1.ExternalIPAttachments_Get_FullMethodName),
				ownerMethods("", privatev1.ExternalIPAttachments_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.ExternalIPPool](registry, registerer, "external_ip_pool",
				ownerMethods(publicv1.ExternalIPPools_Get_FullMethodName, privatev1.ExternalIPPools_Get_FullMethodName),
				ownerMethods("", privatev1.ExternalIPPools_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.FabricDomain](registry, registerer, "fabric_domain",
				ownerMethods(publicv1.FabricDomains_Get_FullMethodName, privatev1.FabricDomains_Get_FullMethodName),
				ownerMethods("", privatev1.FabricDomains_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.Hub](registry, registerer, "hub",
				ownerMethods("", privatev1.Hubs_Get_FullMethodName),
				ownerMethods("", privatev1.Hubs_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.IdentityProvider](registry, registerer, "identity_provider",
				ownerMethods(publicv1.IdentityProviders_Get_FullMethodName, privatev1.IdentityProviders_Get_FullMethodName),
				ownerMethods(publicv1.IdentityProviders_Update_FullMethodName, privatev1.IdentityProviders_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.InstanceType](registry, registerer, "instance_type",
				ownerMethods(publicv1.InstanceTypes_Get_FullMethodName, privatev1.InstanceTypes_Get_FullMethodName),
				ownerMethods(publicv1.InstanceTypes_Update_FullMethodName, privatev1.InstanceTypes_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.NATGateway](registry, registerer, "nat_gateway",
				ownerMethods(publicv1.NATGateways_Get_FullMethodName, privatev1.NATGateways_Get_FullMethodName),
				ownerMethods("", privatev1.NATGateways_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.NetworkClass](registry, registerer, "network_class",
				ownerMethods("", privatev1.NetworkClasses_Get_FullMethodName),
				ownerMethods("", privatev1.NetworkClasses_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.Project](registry, registerer, "project",
				ownerMethods(publicv1.Projects_Get_FullMethodName, privatev1.Projects_Get_FullMethodName),
				ownerMethods(publicv1.Projects_Update_FullMethodName, privatev1.Projects_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.ProjectMembership](registry, registerer, "project_membership",
				ownerMethods(publicv1.ProjectMemberships_Get_FullMethodName, privatev1.ProjectMemberships_Get_FullMethodName),
				ownerMethods(publicv1.ProjectMemberships_Update_FullMethodName, privatev1.ProjectMemberships_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.QuotaDefaultLimit](registry, registerer, "quota_default_limit",
				ownerMethods(publicv1.QuotaDefaultLimits_Get_FullMethodName, privatev1.QuotaDefaultLimits_Get_FullMethodName),
				ownerMethods(publicv1.QuotaDefaultLimits_Update_FullMethodName, privatev1.QuotaDefaultLimits_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.QuotaLimit](registry, registerer, "quota_limit",
				ownerMethods(publicv1.QuotaLimits_Get_FullMethodName, privatev1.QuotaLimits_Get_FullMethodName),
				ownerMethods(publicv1.QuotaLimits_Update_FullMethodName, privatev1.QuotaLimits_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.QuotaLimitRequest](registry, registerer, "quota_limit_request",
				ownerMethods(publicv1.QuotaLimitRequests_Get_FullMethodName, privatev1.QuotaLimitRequests_Get_FullMethodName),
				ownerMethods(publicv1.QuotaLimitRequests_Update_FullMethodName, privatev1.QuotaLimitRequests_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.QuotaThreshold](registry, registerer, "quota_threshold",
				ownerMethods(publicv1.QuotaThresholds_Get_FullMethodName, privatev1.QuotaThresholds_Get_FullMethodName),
				ownerMethods(publicv1.QuotaThresholds_Update_FullMethodName, privatev1.QuotaThresholds_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.Role](registry, registerer, "role",
				ownerMethods(publicv1.Roles_Get_FullMethodName, privatev1.Roles_Get_FullMethodName),
				ownerMethods(publicv1.Roles_Update_FullMethodName, privatev1.Roles_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.RoleBinding](registry, registerer, "role_binding",
				ownerMethods(publicv1.RoleBindings_Get_FullMethodName, privatev1.RoleBindings_Get_FullMethodName),
				ownerMethods(publicv1.RoleBindings_Update_FullMethodName, privatev1.RoleBindings_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.Secret](registry, registerer, "secret",
				ownerMethods(publicv1.Secrets_Get_FullMethodName, privatev1.Secrets_Get_FullMethodName),
				ownerMethods(publicv1.Secrets_Update_FullMethodName, privatev1.Secrets_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.SecurityGroup](registry, registerer, "security_group",
				ownerMethods(publicv1.SecurityGroups_Get_FullMethodName, privatev1.SecurityGroups_Get_FullMethodName),
				ownerMethods(publicv1.SecurityGroups_Update_FullMethodName, privatev1.SecurityGroups_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.ServiceAccount](registry, registerer, "service_account",
				ownerMethods(publicv1.ServiceAccounts_Get_FullMethodName, privatev1.ServiceAccounts_Get_FullMethodName),
				ownerMethods(publicv1.ServiceAccounts_Update_FullMethodName, privatev1.ServiceAccounts_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.StorageBackend](registry, registerer, "storage_backend",
				ownerMethods("", privatev1.StorageBackends_Get_FullMethodName),
				ownerMethods("", privatev1.StorageBackends_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.StorageTier](registry, registerer, "storage_tier",
				ownerMethods(publicv1.StorageTiers_Get_FullMethodName, privatev1.StorageTiers_Get_FullMethodName),
				ownerMethods("", privatev1.StorageTiers_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.Subnet](registry, registerer, "subnet",
				ownerMethods(publicv1.Subnets_Get_FullMethodName, privatev1.Subnets_Get_FullMethodName),
				ownerMethods("", privatev1.Subnets_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.Tenant](registry, registerer, "tenant",
				ownerMethods(publicv1.Tenants_Get_FullMethodName, privatev1.Tenants_Get_FullMethodName),
				ownerMethods(publicv1.Tenants_Update_FullMethodName, privatev1.Tenants_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.User](registry, registerer, "user",
				ownerMethods(publicv1.Users_Get_FullMethodName, privatev1.Users_Get_FullMethodName),
				ownerMethods(publicv1.Users_Update_FullMethodName, privatev1.Users_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.VirtualNetwork](registry, registerer, "virtual_network",
				ownerMethods(publicv1.VirtualNetworks_Get_FullMethodName, privatev1.VirtualNetworks_Get_FullMethodName),
				ownerMethods("", privatev1.VirtualNetworks_Update_FullMethodName),
			)
		},
		func() error {
			return registerDocumentOwner[*privatev1.Volume](registry, registerer, "volume",
				ownerMethods(publicv1.Volumes_Get_FullMethodName, privatev1.Volumes_Get_FullMethodName),
				ownerMethods(publicv1.Volumes_Update_FullMethodName, privatev1.Volumes_Update_FullMethodName),
			)
		},
	}
	for _, register := range registrations {
		if err := register(); err != nil {
			return nil, err
		}
	}

	secretPolicy := secretAccessPolicy{
		logger:              logger,
		tenancyLogic:        tenancy,
		notificationsIssuer: notificationsIssuer,
	}
	secretDescriptor, ok := registry.branches["secret"]
	if !ok {
		return nil, fmt.Errorf("document owner branch %q is not registered", "secret")
	}
	secretDescriptor.AuthorizeRead = func(ctx context.Context, metadata *documentOwnerMetadata) error {
		secret, ok := metadata.Object.(*privatev1.Secret)
		if !ok || secret == nil {
			return grpcstatus.Error(codes.Internal, "document owner object is not a Secret")
		}
		if err := secretPolicy.authorizePlatformSecretManagement(ctx, secret); err != nil {
			return err
		}
		if err := secretPolicy.authorizeProtectedSecret(ctx, secret, false); err != nil {
			return err
		}
		return secretPolicy.authorizeNotificationsSigningSecret(ctx, secret)
	}
	secretDescriptor.AuthorizeUpdate = func(ctx context.Context, metadata *documentOwnerMetadata) error {
		secret, ok := metadata.Object.(*privatev1.Secret)
		if !ok || secret == nil {
			return grpcstatus.Error(codes.Internal, "document owner object is not a Secret")
		}
		if err := secretPolicy.authorizePlatformSecretManagement(ctx, secret); err != nil {
			return err
		}
		return secretPolicy.authorizeProtectedSecret(ctx, secret, true)
	}
	registry.branches["secret"] = secretDescriptor
	return registry, nil
}

func ownerMethods(publicMethod, privateMethod string) []string {
	methods := make([]string, 0, 2)
	if publicMethod != "" {
		methods = append(methods, publicMethod)
	}
	if privateMethod != "" {
		methods = append(methods, privateMethod)
	}
	return methods
}

func registerDocumentOwner[O documentOwnerObject](
	r *documentOwnerRegistry,
	registerer prometheus.Registerer,
	branch protoreflect.Name,
	readMethods, updateMethods []string,
) error {
	if _, exists := r.branches[branch]; exists {
		return fmt.Errorf("document owner branch %q is registered more than once", branch)
	}
	var object O
	resourceName := string(object.ProtoReflect().Descriptor().Name())
	ownerDAO, err := dao.NewGenericDAO[O]().
		SetLogger(r.logger).
		SetTenancyLogic(r.tenancy).
		SetMetricsRegisterer(registerer).
		Build()
	if err != nil {
		return fmt.Errorf("create DAO for document owner %s: %w", resourceName, err)
	}
	r.branches[branch] = newDocumentOwnerDescriptor(
		branch, readMethods, updateMethods, ownerDAO,
	)
	return nil
}

func newDocumentOwnerDescriptor[O documentOwnerObject](
	branch protoreflect.Name,
	readMethods, updateMethods []string,
	ownerDAO *dao.GenericDAO[O],
) documentOwnerDescriptor {
	getLocked := func(ctx context.Context, id string, mutationTarget bool) (*documentOwnerMetadata, error) {
		requestCtx := ctx
		if mutationTarget {
			requestCtx = auth.ContextForMutationTarget(ctx)
		}
		response, err := ownerDAO.Get().
			SetId(id).
			SetLock(true).
			Do(requestCtx)
		if err != nil {
			return nil, ConvertDAOErrorToGRPC(err, "get", id)
		}
		return newDocumentOwnerMetadata(response.GetObject(), branch, readMethods, updateMethods), nil
	}

	updateDescription := func(ctx context.Context, id string, description *string) error {
		response, err := ownerDAO.Get().
			SetId(id).
			SetLock(true).
			Do(auth.ContextForMutationTarget(ctx))
		if err != nil {
			return ConvertDAOErrorToGRPC(err, "get", id)
		}
		object := response.GetObject()
		if object.GetMetadata() == nil {
			return grpcstatus.Error(codes.Internal, "owner metadata is required")
		}
		if description == nil {
			object.GetMetadata().ClearDescription()
		} else {
			object.GetMetadata().SetDescription(*description)
		}
		if _, err = ownerDAO.Update().SetObject(object).Do(ctx); err != nil {
			return ConvertDAOErrorToGRPC(err, "update", id)
		}
		return nil
	}

	return documentOwnerDescriptor{
		Branch:        branch,
		ReadMethods:   readMethods,
		UpdateMethods: updateMethods,
		AuthorizeRead: func(context.Context, *documentOwnerMetadata) error {
			return nil
		},
		AuthorizeUpdate: func(context.Context, *documentOwnerMetadata) error {
			return nil
		},
		GetVisibleLocked: func(ctx context.Context, id string) (*documentOwnerMetadata, error) {
			return getLocked(ctx, id, false)
		},
		GetLocked: func(ctx context.Context, id string) (*documentOwnerMetadata, error) {
			return getLocked(ctx, id, true)
		},
		ListVisible: func(ctx context.Context, ids []string) (map[string]*documentOwnerMetadata, error) {
			result := make(map[string]*documentOwnerMetadata, len(ids))
			const maxLookupIDs = 1000
			for start := 0; start < len(ids); start += maxLookupIDs {
				end := start + maxLookupIDs
				if end > len(ids) {
					end = len(ids)
				}
				batch := ids[start:end]
				predicates := make([]string, 0, len(batch))
				for _, id := range batch {
					predicates = append(predicates, "this.id == "+strconv.Quote(id))
				}
				response, err := ownerDAO.List().
					SetFilter(strings.Join(predicates, " || ")).
					SetLimit(int32(len(batch))). // #nosec G115 -- batch size is bounded
					Do(ctx)
				if err != nil {
					return nil, ConvertDAOErrorToGRPC(err, "list", strings.Join(ids, ","))
				}
				for _, item := range response.GetItems() {
					result[item.GetId()] = newDocumentOwnerMetadata(item, branch, readMethods, updateMethods)
				}
			}
			return result, nil
		},
		SetDescription: func(ctx context.Context, id, documentID string) error {
			return updateDescription(ctx, id, &documentID)
		},
		ClearDescription: func(ctx context.Context, id string) error {
			return updateDescription(ctx, id, nil)
		},
	}
}
