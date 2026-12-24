import { type MessageInitShape, create } from '@bufbuild/protobuf';
import { Code, ConnectError, type Transport, createRouterTransport } from '@connectrpc/connect';

import type {
  ComputeInstance,
  ComputeInstancesListRequest,
  Notification,
  NotificationSubscription,
  NotificationSubscriptionDelivery,
  NotificationSubscriptionsCreateRequest,
  NotificationSubscriptionsUpdateRequest,
  NotificationsCreateRequest,
  NotificationsDeleteRequest,
  NotificationsListRequest,
  NotificationsUpdateRequest,
  QuotaDefaultLimit,
  QuotaDefaultLimitsListRequest,
  QuotaLimit,
  QuotaLimitRequest,
  QuotaLimitRequestsCreateRequest,
  QuotaLimitRequestsDeleteRequest,
  QuotaLimitRequestsListRequest,
  QuotaLimitRequestsUpdateRequest,
  QuotaLimitsListRequest,
  QuotaUsageGetRequest,
  QuotaUsageReport,
  SelfSubjectAccessReviewsCreateRequest,
} from '@osac/types';
import {
  AddOnOperator,
  AddOnOperators,
  type AddOnOperatorsGetRequest,
  type AddOnOperatorsListRequest,
  AddOnOperatorsListResponseSchema,
  BareMetalInstanceCatalogItem,
  BareMetalInstanceCatalogItemsCreateRequest,
  BareMetalInstanceCatalogItemsCreateResponse,
  type BareMetalInstanceCatalogItemsDeleteRequest,
  type BareMetalInstanceCatalogItemsUpdateRequest,
  BareMetalInstanceTemplate,
  BareMetalInstancesCreateRequest,
  BareMetalInstancesCreateResponse,
  Cluster,
  ClusterCatalogItem,
  type ClusterCatalogItemsCreateRequest,
  type ClusterCatalogItemsCreateResponse,
  type ClusterCatalogItemsDeleteRequest,
  type ClusterCatalogItemsUpdateRequest,
  ClusterTemplate,
  ClusterVersion,
  ClusterVersionsListRequest,
  ClustersCreateRequest,
  ClustersCreateResponse,
  ClustersGetRequest,
  ClustersUpdateRequest,
  ComputeInstanceCatalogItem,
  type ComputeInstanceCatalogItemsCreateRequest,
  ComputeInstanceCatalogItemsCreateResponse,
  type ComputeInstanceCatalogItemsDeleteRequest,
  type ComputeInstanceCatalogItemsUpdateRequest,
  ComputeInstanceTemplate,
  ComputeInstancesCreateRequest,
  ComputeInstancesCreateResponse,
  DiskImage,
  DiskImagesCreateRequest,
  DiskImagesCreateResponse,
  DiskImagesDeleteRequest,
  DiskImagesDeleteResponse,
  DiskImagesGetRequest,
  DiskImagesListRequest,
  DiskImagesUpdateRequest,
  DiskImagesUpdateResponse,
  ExternalIP,
  ExternalIPAttachment,
  ExternalIPAttachmentsCreateRequest,
  ExternalIPAttachmentsCreateResponse,
  ExternalIPAttachmentsDeleteRequest,
  ExternalIPAttachmentsDeleteResponse,
  ExternalIPsCreateRequest,
  ExternalIPsCreateResponse,
  ExternalIPsListRequest,
  IdentityProvider,
  IdentityProvidersCreateRequest,
  IdentityProvidersCreateResponse,
  IdentityProvidersUpdateRequest,
  IdentityProvidersUpdateResponse,
  InstanceType,
  NATGateway,
  NATGatewaysCreateRequest,
  NATGatewaysCreateResponse,
  NATGatewaysDeleteRequest,
  NATGatewaysDeleteResponse,
  NATGatewaysListRequest,
  NATGatewaysListResponse,
  NotificationKind,
  NotificationSchema,
  NotificationSubscriptionDeliveries,
  NotificationSubscriptionSchema,
  NotificationSubscriptions,
  Notifications,
  Project,
  ProjectMembership,
  ExternalIPPool as PublicExternalIPPool,
  InstanceTypesGetRequest as PublicInstanceTypesGetRequest,
  InstanceTypesGetResponse as PublicInstanceTypesGetResponse,
  StorageTier as PublicStorageTier,
  StorageTiersGetRequest as PublicStorageTiersGetRequest,
  StorageTiersListRequest as PublicStorageTiersListRequest,
  QuotaDefaultLimits,
  QuotaDefaultLimitsListResponseSchema,
  QuotaLimitRequests,
  QuotaLimitRequestsCreateResponseSchema,
  QuotaLimitRequestsDeleteResponseSchema,
  QuotaLimitRequestsListResponseSchema,
  QuotaLimitRequestsUpdateResponseSchema,
  QuotaLimits,
  QuotaLimitsListResponseSchema,
  QuotaUsage,
  QuotaUsageGetResponseSchema,
  Role,
  RoleBinding,
  Secret,
  SecurityGroup,
  SecurityGroupSchema,
  type SecurityGroupsCreateRequest,
  type SecurityGroupsCreateResponse,
  type SecurityGroupsDeleteRequest,
  type SecurityGroupsDeleteResponse,
  type SecurityGroupsGetRequest,
  type SecurityGroupsUpdateRequest,
  type SecurityGroupsUpdateResponse,
  SelfSubjectAccessReviews,
  SelfSubjectAccessReviewsCreateResponseSchema,
  ServiceTier,
  Subnet,
  SubnetsCreateRequest,
  SubnetsCreateResponse,
  SubnetsDeleteRequest,
  SubnetsDeleteResponse,
  SubnetsGetRequest,
  User,
  VirtualNetwork,
  VirtualNetworksDeleteRequest,
  VirtualNetworksDeleteResponse,
  VirtualNetworksGetRequest,
  Volume,
  VolumesCreateRequest,
  VolumesCreateResponse,
  VolumesDeleteRequest,
  VolumesDeleteResponse,
  VolumesGetRequest,
  VolumesGetResponse,
  VolumesListRequest,
  VolumesListResponse,
} from '@osac/types';
import {
  BareMetalInstanceCatalogItems,
  BareMetalInstanceCatalogItemsDeleteResponseSchema,
  BareMetalInstanceCatalogItemsUpdateResponseSchema,
  BareMetalInstanceTemplates,
  BareMetalInstances,
  Capabilities,
  ClusterCatalogItems,
  ClusterCatalogItemsDeleteResponseSchema,
  ClusterCatalogItemsUpdateResponseSchema,
  ClusterTemplates,
  ClusterVersionState,
  ClusterVersions,
  ClusterVersionsListResponseSchema,
  Clusters,
  ClustersGetResponseSchema,
  ClustersUpdateResponseSchema,
  ComputeInstanceCatalogItems,
  ComputeInstanceCatalogItemsDeleteResponseSchema,
  ComputeInstanceCatalogItemsUpdateResponseSchema,
  ComputeInstanceTemplates,
  ComputeInstances,
  ComputeInstancesListResponseSchema,
  DiskImageLifecycle,
  DiskImages,
  DiskImagesGetResponseSchema,
  DiskImagesListResponseSchema,
  ExternalIPAttachments,
  ExternalIPState,
  ExternalIPs,
  IdentityProviders,
  InstanceTypeState,
  InstanceTypes,
  NATGateways,
  ProjectMemberships,
  Projects,
  type BareMetalInstanceType as PublicBareMetalInstanceType,
  BareMetalInstanceTypes as PublicBareMetalInstanceTypes,
  type BareMetalInstanceTypesGetRequest as PublicBareMetalInstanceTypesGetRequest,
  ExternalIPPools as PublicExternalIPPools,
  StorageTiers as PublicStorageTiers,
  StorageTiersGetResponseSchema as PublicStorageTiersGetResponseSchema,
  StorageTiersListResponseSchema as PublicStorageTiersListResponseSchema,
  RoleBindings,
  Roles,
  Secrets,
  SecurityGroups,
  Subnets,
  Users,
  VirtualNetworkState,
  VirtualNetworks,
  Volumes,
} from '@osac/types';
import type {
  BareMetalInstanceTypesCreateRequest,
  BareMetalInstanceTypesCreateResponse,
  BareMetalInstanceTypesDeleteRequest,
  BareMetalInstanceTypesGetRequest,
  BareMetalInstanceTypesListRequest,
  BareMetalInstanceTypesUpdateRequest,
  BareMetalInstanceTypesUpdateResponse,
  BillingAccountsListRequest,
  ExternalIPPool,
  ExternalIPPoolsCreateRequest,
  ExternalIPPoolsCreateResponse,
  ExternalIPPoolsListRequest,
  ExternalIPPoolsUpdateRequest,
  ExternalIPPoolsUpdateResponse,
  InstanceTypesCreateRequest,
  InstanceTypesCreateResponse,
  InstanceTypesDeleteRequest,
  InstanceTypesDeleteResponse,
  InstanceTypesGetRequest,
  InstanceTypesGetResponse,
  InstanceTypesListRequest,
  InstanceTypesListResponse,
  InstanceTypesUpdateRequest,
  InstanceTypesUpdateResponse,
  AddOnOperator as PrivateAddOnOperator,
  AddOnOperatorsGetRequest as PrivateAddOnOperatorsGetRequest,
  AddOnOperatorsListRequest as PrivateAddOnOperatorsListRequest,
  AddOnOperatorsUpdateRequest as PrivateAddOnOperatorsUpdateRequest,
  BareMetalInstanceType as PrivateBareMetalInstanceType,
  InstanceType as PrivateInstanceType,
  Tenant as PrivateTenant,
  StorageBackend,
  StorageBackendsCreateRequest,
  StorageBackendsCreateResponse,
  StorageBackendsDeleteRequest,
  StorageBackendsGetRequest,
  StorageBackendsListRequest,
  StorageBackendsUpdateRequest,
  StorageBackendsUpdateResponse,
  StorageTier,
  StorageTiersCreateRequest,
  StorageTiersCreateResponse,
  StorageTiersDeleteRequest,
  StorageTiersGetRequest,
  StorageTiersListRequest,
  StorageTiersUpdateRequest,
  StorageTiersUpdateResponse,
  TenantBillingAssignmentsCreateRequest,
  TenantBillingAssignmentsListRequest,
  TenantBillingAssignmentsUpdateRequest,
  TenantsCreateRequest,
  TenantsCreateResponse,
  TenantsDeleteRequest,
  TenantsDeleteResponse,
  TenantsListRequest,
  TenantsUpdateRequest,
  TenantsUpdateResponse,
} from '@osac/types/private';
import {
  BareMetalInstanceTypesCreateResponseSchema,
  BareMetalInstanceTypesDeleteResponseSchema,
  BareMetalInstanceTypesListResponseSchema,
  BareMetalInstanceTypesUpdateResponseSchema,
  BillingAccounts,
  BillingAccountsListResponseSchema,
  BillingProviderState,
  BillingProviderStatuses,
  BillingProviderStatusesGetResponseSchema,
  ExternalIPPoolState,
  ExternalIPPools,
  ExternalIPPoolsListResponseSchema,
  AddOnOperators as PrivateAddOnOperators,
  AddOnOperatorsGetResponseSchema as PrivateAddOnOperatorsGetResponseSchema,
  AddOnOperatorsListResponseSchema as PrivateAddOnOperatorsListResponseSchema,
  AddOnOperatorsUpdateResponseSchema as PrivateAddOnOperatorsUpdateResponseSchema,
  BareMetalInstanceTypes as PrivateBareMetalInstanceTypes,
  InstanceTypes as PrivateInstanceTypes,
  Tenants as PrivateTenants,
  StorageBackendState,
  StorageBackends,
  StorageBackendsDeleteResponseSchema,
  StorageBackendsGetResponseSchema,
  StorageBackendsListResponseSchema,
  StorageTierState,
  StorageTiers,
  StorageTiersDeleteResponseSchema,
  StorageTiersGetResponseSchema,
  StorageTiersListResponseSchema,
  TenantBillingAssignments,
  TenantBillingAssignmentsCreateResponseSchema,
  TenantBillingAssignmentsListResponseSchema,
  TenantBillingAssignmentsUpdateResponseSchema,
  TenantsListResponseSchema,
} from '@osac/types/private';

import { catalogItemMatchesListFilter } from './catalog-item-list-filter';
import { UnauthorizedError } from '../utils/unauthorizedError';

export type MockApiFixtures = {
  addOnOperators?: AddOnOperator[];
  privateAddOnOperators?: PrivateAddOnOperator[];
  enabledServices?: ServiceTier[];
  catalogItems?: ComputeInstanceCatalogItem[];
  computeInstances?: ComputeInstance[];
  clusters?: Cluster[];
  clusterCatalogItems?: ClusterCatalogItem[];
  bareMetalCatalogItems?: BareMetalInstanceCatalogItem[];
  bareMetalInstanceTemplates?: BareMetalInstanceTemplate[];
  clusterTemplates?: ClusterTemplate[];
  computeInstanceTemplates?: ComputeInstanceTemplate[];
  clusterVersions?: ClusterVersion[];
  tenants?: PrivateTenant[];
  virtualNetworks?: VirtualNetwork[];
  subnets?: Subnet[];
  securityGroups?: SecurityGroup[];
  identityProviders?: IdentityProvider[];
  instanceTypes?: InstanceType[];
  publicBaremetalInstanceTypes?: PublicBareMetalInstanceType[];
  diskImages?: DiskImage[];
  projects?: Project[];
  projectMemberships?: ProjectMembership[];
  privateInstanceTypes?: PrivateInstanceType[];
  privateBaremetalInstanceTypes?: PrivateBareMetalInstanceType[];
  storageBackends?: StorageBackend[];
  privateExternalIpPools?: ExternalIPPool[];
  externalIpPools?: PublicExternalIPPool[];
  storageTiers?: StorageTier[];
  publicStorageTiers?: PublicStorageTier[];
  roles?: Role[];
  roleBindings?: RoleBinding[];
  secrets?: Secret[];
  users?: User[];
  natGateways?: NATGateway[];
  externalIps?: ExternalIP[];
  externalIpAttachments?: ExternalIPAttachment[];
  volumes?: Volume[];
  notifications?: Notification[];
  quotaDefaultLimits?: QuotaDefaultLimit[];
  quotaLimits?: QuotaLimit[];
  quotaLimitRequests?: QuotaLimitRequest[];
  quotaUsageReports?: Record<string, QuotaUsageReport>;
  notificationSubscriptions?: NotificationSubscription[];
};

export const wrapWithAuthInterceptor = (transport: Transport): Transport => {
  const wrapped: Transport = {
    ...transport,
    unary: async (...args) => {
      try {
        return await transport.unary(...args);
      } catch (err) {
        if (err instanceof ConnectError && err.code === Code.Unauthenticated) {
          throw new UnauthorizedError();
        }
        throw err;
      }
    },
  };
  return wrapped;
};

const matchesReadyStateFilter = (
  filter: string | undefined,
  state: number | undefined,
): boolean => {
  if (!filter?.includes('this.status.state ==')) {
    return true;
  }
  return state === VirtualNetworkState.READY;
};

const matchesStringEqualityFilter = (
  filter: string | undefined,
  field: string,
  value: string | undefined,
): boolean => {
  if (!filter) {
    return true;
  }
  const escapedField = field.replaceAll('.', '\\.');
  const match = filter.match(new RegExp(`${escapedField} == "([^"]+)"`));
  return !match || match[1] === value;
};

const matchesProjectSearchFilter = (filter: string | undefined, project: Project): boolean => {
  const searchLiteral = filter?.match(/this\.metadata\.name\.contains\(("(?:\\.|[^"\\])*")\)/)?.[1];
  if (!searchLiteral) {
    return true;
  }
  const search = JSON.parse(searchLiteral) as string;
  return (
    (project.metadata?.name ?? '').includes(search) || (project.spec?.title ?? '').includes(search)
  );
};

const matchesVirtualNetworkIdInFilter = (
  filter: string | undefined,
  virtualNetwork: string | undefined,
): boolean => {
  const inMarker = 'this.spec.virtual_network.id in ';
  const inIndex = filter?.indexOf(inMarker) ?? -1;
  if (inIndex < 0) {
    return true;
  }
  if (!filter) {
    return false;
  }
  const afterIn = filter.slice(inIndex + inMarker.length);
  const bracketEnd = afterIn.indexOf(']');
  if (bracketEnd < 0) {
    return false;
  }
  const ids = JSON.parse(afterIn.slice(0, bracketEnd + 1)) as string[];
  return virtualNetwork !== undefined && ids.includes(virtualNetwork);
};

const matchesVirtualNetworkScopeFilter = (
  filter: string | undefined,
  virtualNetwork: string | undefined,
): boolean => {
  if (!matchesVirtualNetworkIdInFilter(filter, virtualNetwork)) {
    return false;
  }
  return matchesStringEqualityFilter(filter, 'this.spec.virtual_network.id', virtualNetwork);
};

const matchesNameContainsFilter = (
  filter: string | undefined,
  name: string | undefined,
): boolean => {
  const searchLiteral = filter?.match(/this\.metadata\.name\.contains\(("(?:\\.|[^"\\])*")\)/)?.[1];
  if (!searchLiteral) {
    return true;
  }
  const search = JSON.parse(searchLiteral) as string;
  return (name ?? '').includes(search);
};

const matchesMetadataProjectFilter = (
  filter: string | undefined,
  project: string | undefined,
): boolean => {
  if (!filter?.includes('this.metadata.project')) {
    return true;
  }
  const inMatch = filter.match(/this\.metadata\.project in (\[[^\]]*\])/);
  if (inMatch) {
    return (JSON.parse(inMatch[1]) as string[]).includes(project ?? '');
  }
  const equalityMatch = filter.match(/this\.metadata\.project == ("(?:\\.|[^"\\])*")/);
  return equalityMatch ? JSON.parse(equalityMatch[1]) === (project ?? '') : true;
};

/** The `osac.openshift.io/default` label filter shared by the tenant default queries. */
const matchesDefaultLabelFilter = (
  filter: string | undefined,
  labels: Record<string, string> | undefined,
): boolean => {
  if (!filter?.includes('osac.openshift.io/default')) {
    return true;
  }
  return labels?.['osac.openshift.io/default'] === 'true';
};

const matchesStatusStateInFilter = (
  filter: string | undefined,
  state: number | undefined,
): boolean => {
  const inMarker = 'this.status.state in ';
  const inIndex = filter?.indexOf(inMarker) ?? -1;
  if (inIndex < 0) {
    return true;
  }
  if (!filter) {
    return false;
  }
  const afterIn = filter.slice(inIndex + inMarker.length);
  const bracketEnd = afterIn.indexOf(']');
  if (bracketEnd < 0) {
    return false;
  }
  const states = afterIn
    .slice(1, bracketEnd)
    .split(',')
    .map((value) => Number(value.trim()))
    .filter((value) => !Number.isNaN(value));
  return states.includes(state ?? 0);
};

const matchesExternalIpPoolListFilter = (
  filter: string | undefined,
  pool: ExternalIPPool,
): boolean =>
  matchesNameContainsFilter(filter, pool.metadata?.name) &&
  matchesStatusStateInFilter(filter, pool.status?.state);

const matchesUnallocatedExternalIpFilter = (
  filter: string | undefined,
  state: number | undefined,
  attached: boolean | undefined,
): boolean => {
  if (!filter) {
    return true;
  }
  if (
    filter.includes('this.status.state ==') &&
    state !== ExternalIPState.EXTERNAL_IP_STATE_ALLOCATED
  ) {
    return false;
  }
  if (filter.includes('this.status.attached == false') && attached !== false) {
    return false;
  }
  return true;
};

const matchesIdInFilter = (filter: string | undefined, id: string | undefined): boolean => {
  if (!filter?.startsWith('this.id in ')) {
    return true;
  }
  const ids = JSON.parse(filter.slice('this.id in '.length)) as string[];
  return id !== undefined && ids.includes(id);
};

const matchesSpecExternalIpIdInFilter = (
  filter: string | undefined,
  externalIpId: string | undefined,
): boolean => {
  const prefix = 'this.spec.external_ip.id in ';
  if (!filter?.startsWith(prefix)) {
    return true;
  }
  const ids = JSON.parse(filter.slice(prefix.length)) as string[];
  return externalIpId !== undefined && ids.includes(externalIpId);
};

const matchesInstanceTypeActiveFilter = (
  filter: string | undefined,
  state: number | undefined,
): boolean => {
  if (!filter?.includes('this.spec.state ==')) {
    return true;
  }
  return state === InstanceTypeState.ACTIVE;
};

export const matchesDiskImageLifecycleFilter = (
  filter: string | undefined,
  lifecycle: number | undefined,
): boolean => {
  if (!filter?.includes('this.spec.lifecycle')) {
    return true;
  }
  if (filter.includes(`!= ${DiskImageLifecycle.OBSOLETE}`)) {
    return lifecycle !== DiskImageLifecycle.OBSOLETE;
  }
  return true;
};

const matchesClusterVersionActiveFilter = (
  filter: string | undefined,
  state: number | undefined,
  enabled: boolean | undefined,
): boolean => {
  if (!filter) {
    return true;
  }
  if (!filter.includes('this.spec.state')) {
    return true;
  }
  // The all-states filter enumerates every state, including OBSOLETE — no filtering
  // applied (mirrors the backend: referencing every state defeats the default hiding).
  if (filter.includes(`== ${ClusterVersionState.OBSOLETE}`) || filter.includes(' in [')) {
    return true;
  }
  const stateAllowed =
    state === ClusterVersionState.ACTIVE || state === ClusterVersionState.DEPRECATED;
  if (filter.includes('this.spec.enabled')) {
    return stateAllowed && enabled === true;
  }
  return stateAllowed;
};

const matchesStorageBackendReadyFilter = (
  filter: string | undefined,
  state: number | undefined,
): boolean => {
  if (!filter?.includes('this.status.state ==')) {
    return true;
  }
  return state === StorageBackendState.READY;
};

const matchesStorageTierActiveFilter = (
  filter: string | undefined,
  state: number | undefined,
  protocol: number | undefined,
): boolean => {
  if (filter?.includes('this.status.state ==') && state !== StorageTierState.ACTIVE) {
    return false;
  }
  const protocolMatch = filter?.match(/this\.spec\.protocol == (\d+)/);
  return !protocolMatch || protocol === Number(protocolMatch[1]);
};

export type MockTransportOverrides = {
  onBillingProviderStatusGet?: () =>
    | MessageInitShape<typeof BillingProviderStatusesGetResponseSchema>
    | Promise<MessageInitShape<typeof BillingProviderStatusesGetResponseSchema>>;
  onBillingAccountsList?: (
    req: BillingAccountsListRequest,
  ) =>
    | MessageInitShape<typeof BillingAccountsListResponseSchema>
    | Promise<MessageInitShape<typeof BillingAccountsListResponseSchema>>;
  onTenantBillingAssignmentsList?: (
    req: TenantBillingAssignmentsListRequest,
  ) =>
    | MessageInitShape<typeof TenantBillingAssignmentsListResponseSchema>
    | Promise<MessageInitShape<typeof TenantBillingAssignmentsListResponseSchema>>;
  onTenantBillingAssignmentCreate?: (
    req: TenantBillingAssignmentsCreateRequest,
  ) =>
    | MessageInitShape<typeof TenantBillingAssignmentsCreateResponseSchema>
    | Promise<MessageInitShape<typeof TenantBillingAssignmentsCreateResponseSchema>>;
  onTenantBillingAssignmentUpdate?: (
    req: TenantBillingAssignmentsUpdateRequest,
  ) =>
    | MessageInitShape<typeof TenantBillingAssignmentsUpdateResponseSchema>
    | Promise<MessageInitShape<typeof TenantBillingAssignmentsUpdateResponseSchema>>;
  onAddOnOperatorList?: (
    req: AddOnOperatorsListRequest,
  ) =>
    | MessageInitShape<typeof AddOnOperatorsListResponseSchema>
    | Promise<MessageInitShape<typeof AddOnOperatorsListResponseSchema>>;
  onNotificationList?: (
    req: NotificationsListRequest,
  ) =>
    | { items: Notification[]; size: number; total: number }
    | Promise<{ items: Notification[]; size: number; total: number }>;
  onNotificationCreate?: (
    req: NotificationsCreateRequest,
  ) => { object?: Notification } | Promise<{ object?: Notification }>;
  onNotificationUpdate?: (
    req: NotificationsUpdateRequest,
  ) => { object?: Notification } | Promise<{ object?: Notification }>;
  onNotificationDelete?: (req: NotificationsDeleteRequest) => object | Promise<object>;
  onNotificationSubscriptionCreate?: (
    req: NotificationSubscriptionsCreateRequest,
  ) =>
    | { object?: NotificationSubscription; signingSecret: string }
    | Promise<{ object?: NotificationSubscription; signingSecret: string }>;
  onPrivateAddOnOperatorGet?: (
    req: PrivateAddOnOperatorsGetRequest,
  ) =>
    | MessageInitShape<typeof PrivateAddOnOperatorsGetResponseSchema>
    | Promise<MessageInitShape<typeof PrivateAddOnOperatorsGetResponseSchema>>;
  onPrivateAddOnOperatorList?: (
    req: PrivateAddOnOperatorsListRequest,
  ) =>
    | MessageInitShape<typeof PrivateAddOnOperatorsListResponseSchema>
    | Promise<MessageInitShape<typeof PrivateAddOnOperatorsListResponseSchema>>;
  onPrivateAddOnOperatorUpdate?: (
    req: PrivateAddOnOperatorsUpdateRequest,
  ) =>
    | MessageInitShape<typeof PrivateAddOnOperatorsUpdateResponseSchema>
    | Promise<MessageInitShape<typeof PrivateAddOnOperatorsUpdateResponseSchema>>;
  onAddOnOperatorGet?: (
    req: AddOnOperatorsGetRequest,
  ) => { object?: AddOnOperator } | Promise<{ object?: AddOnOperator }>;
  onComputeInstanceCatalogItemGet?: () =>
    | { object?: ComputeInstanceCatalogItem | undefined }
    | Promise<{ object?: ComputeInstanceCatalogItem | undefined }>;
  onSelfSubjectAccessReview?: (
    req: SelfSubjectAccessReviewsCreateRequest,
  ) =>
    | MessageInitShape<typeof SelfSubjectAccessReviewsCreateResponseSchema>
    | Promise<MessageInitShape<typeof SelfSubjectAccessReviewsCreateResponseSchema>>;
  onComputeInstanceCatalogItemCreate?: (
    req: ComputeInstanceCatalogItemsCreateRequest,
  ) =>
    | ComputeInstanceCatalogItemsCreateResponse
    | Promise<ComputeInstanceCatalogItemsCreateResponse>;
  onComputeInstanceCatalogItemUpdate?: (
    req: ComputeInstanceCatalogItemsUpdateRequest,
  ) =>
    | MessageInitShape<typeof ComputeInstanceCatalogItemsUpdateResponseSchema>
    | Promise<MessageInitShape<typeof ComputeInstanceCatalogItemsUpdateResponseSchema>>;
  onComputeInstanceCatalogItemDelete?: (
    req: ComputeInstanceCatalogItemsDeleteRequest,
  ) =>
    | MessageInitShape<typeof ComputeInstanceCatalogItemsDeleteResponseSchema>
    | Promise<MessageInitShape<typeof ComputeInstanceCatalogItemsDeleteResponseSchema>>;
  onClusterCatalogItemCreate?: (
    req: ClusterCatalogItemsCreateRequest,
  ) => ClusterCatalogItemsCreateResponse | Promise<ClusterCatalogItemsCreateResponse>;
  onClusterCatalogItemUpdate?: (
    req: ClusterCatalogItemsUpdateRequest,
  ) =>
    | MessageInitShape<typeof ClusterCatalogItemsUpdateResponseSchema>
    | Promise<MessageInitShape<typeof ClusterCatalogItemsUpdateResponseSchema>>;
  onClusterCatalogItemDelete?: (
    req: ClusterCatalogItemsDeleteRequest,
  ) =>
    | MessageInitShape<typeof ClusterCatalogItemsDeleteResponseSchema>
    | Promise<MessageInitShape<typeof ClusterCatalogItemsDeleteResponseSchema>>;
  onBareMetalInstanceCatalogItemCreate?: (
    req: BareMetalInstanceCatalogItemsCreateRequest,
  ) =>
    | BareMetalInstanceCatalogItemsCreateResponse
    | Promise<BareMetalInstanceCatalogItemsCreateResponse>;
  onBareMetalInstanceCatalogItemUpdate?: (
    req: BareMetalInstanceCatalogItemsUpdateRequest,
  ) =>
    | MessageInitShape<typeof BareMetalInstanceCatalogItemsUpdateResponseSchema>
    | Promise<MessageInitShape<typeof BareMetalInstanceCatalogItemsUpdateResponseSchema>>;
  onBareMetalInstanceCatalogItemDelete?: (
    req: BareMetalInstanceCatalogItemsDeleteRequest,
  ) =>
    | MessageInitShape<typeof BareMetalInstanceCatalogItemsDeleteResponseSchema>
    | Promise<MessageInitShape<typeof BareMetalInstanceCatalogItemsDeleteResponseSchema>>;
  onClusterCreate?: (req: ClustersCreateRequest) => ClustersCreateResponse;
  onClusterGet?: (
    req: ClustersGetRequest,
  ) =>
    | MessageInitShape<typeof ClustersGetResponseSchema>
    | Promise<MessageInitShape<typeof ClustersGetResponseSchema>>;
  onClusterUpdate?: (
    req: ClustersUpdateRequest,
  ) => MessageInitShape<typeof ClustersUpdateResponseSchema>;
  onComputeInstanceCreate?: (
    req: ComputeInstancesCreateRequest,
  ) => ComputeInstancesCreateResponse | Promise<ComputeInstancesCreateResponse>;
  onComputeInstanceList?: (
    req: ComputeInstancesListRequest,
  ) => MessageInitShape<typeof ComputeInstancesListResponseSchema>;
  onBareMetalInstanceCreate?: (
    req: BareMetalInstancesCreateRequest,
  ) => BareMetalInstancesCreateResponse | Promise<BareMetalInstancesCreateResponse>;
  onClusterVersionList?: (
    req: ClusterVersionsListRequest,
  ) => MessageInitShape<typeof ClusterVersionsListResponseSchema>;
  onClusterVersionGet?: () => { object?: ClusterVersion } | Promise<{ object?: ClusterVersion }>;
  onIdentityProviderCreate?: (
    req: IdentityProvidersCreateRequest,
  ) => IdentityProvidersCreateResponse;
  onIdentityProviderUpdate?: (
    req: IdentityProvidersUpdateRequest,
  ) => IdentityProvidersUpdateResponse;
  onTenantCreate?: (req: TenantsCreateRequest) => TenantsCreateResponse;
  onTenantUpdate?: (req: TenantsUpdateRequest) => TenantsUpdateResponse;
  onTenantDelete?: (req: TenantsDeleteRequest) => TenantsDeleteResponse;
  onTenantList?: (
    req: TenantsListRequest,
  ) =>
    | MessageInitShape<typeof TenantsListResponseSchema>
    | Promise<MessageInitShape<typeof TenantsListResponseSchema>>;
  onStorageBackendList?: (
    req: StorageBackendsListRequest,
  ) => MessageInitShape<typeof StorageBackendsListResponseSchema>;
  onStorageBackendGet?: (
    req: StorageBackendsGetRequest,
  ) =>
    | MessageInitShape<typeof StorageBackendsGetResponseSchema>
    | Promise<MessageInitShape<typeof StorageBackendsGetResponseSchema>>;
  onStorageBackendCreate?: (
    req: StorageBackendsCreateRequest,
  ) => StorageBackendsCreateResponse | Promise<StorageBackendsCreateResponse>;
  onStorageBackendUpdate?: (req: StorageBackendsUpdateRequest) => StorageBackendsUpdateResponse;
  onStorageBackendDelete?: (
    req: StorageBackendsDeleteRequest,
  ) =>
    | MessageInitShape<typeof StorageBackendsDeleteResponseSchema>
    | Promise<MessageInitShape<typeof StorageBackendsDeleteResponseSchema>>;
  onExternalIPPoolList?: (
    req: ExternalIPPoolsListRequest,
  ) =>
    | MessageInitShape<typeof ExternalIPPoolsListResponseSchema>
    | Promise<MessageInitShape<typeof ExternalIPPoolsListResponseSchema>>;
  onExternalIPPoolCreate?: (
    req: ExternalIPPoolsCreateRequest,
  ) => ExternalIPPoolsCreateResponse | Promise<ExternalIPPoolsCreateResponse>;
  onExternalIPPoolUpdate?: (req: ExternalIPPoolsUpdateRequest) => ExternalIPPoolsUpdateResponse;
  onStorageTierList?: (
    req: StorageTiersListRequest,
  ) =>
    | MessageInitShape<typeof StorageTiersListResponseSchema>
    | Promise<MessageInitShape<typeof StorageTiersListResponseSchema>>;
  onPublicStorageTierList?: (
    req: PublicStorageTiersListRequest,
  ) => MessageInitShape<typeof PublicStorageTiersListResponseSchema>;
  onPublicStorageTierGet?: (
    req: PublicStorageTiersGetRequest,
  ) =>
    | MessageInitShape<typeof PublicStorageTiersGetResponseSchema>
    | Promise<MessageInitShape<typeof PublicStorageTiersGetResponseSchema>>;
  onStorageTierGet?: (
    req: StorageTiersGetRequest,
  ) =>
    | MessageInitShape<typeof StorageTiersGetResponseSchema>
    | Promise<MessageInitShape<typeof StorageTiersGetResponseSchema>>;
  onStorageTierCreate?: (
    req: StorageTiersCreateRequest,
  ) => StorageTiersCreateResponse | Promise<StorageTiersCreateResponse>;
  onStorageTierUpdate?: (req: StorageTiersUpdateRequest) => StorageTiersUpdateResponse;
  onStorageTierDelete?: (
    req: StorageTiersDeleteRequest,
  ) => MessageInitShape<typeof StorageTiersDeleteResponseSchema>;
  onPublicInstanceTypeList?: () => { items: InstanceType[] };
  onNotificationSubscriptionUpdate?: (
    req: NotificationSubscriptionsUpdateRequest,
  ) => { object?: NotificationSubscription } | Promise<{ object?: NotificationSubscription }>;
  onPublicInstanceTypeGet?: (
    req: PublicInstanceTypesGetRequest,
  ) => PublicInstanceTypesGetResponse | Promise<PublicInstanceTypesGetResponse>;
  onInstanceTypeList?: (req: InstanceTypesListRequest) => InstanceTypesListResponse;
  onInstanceTypeGet?: (
    req: InstanceTypesGetRequest,
  ) => InstanceTypesGetResponse | Promise<InstanceTypesGetResponse>;
  onInstanceTypeCreate?: (req: InstanceTypesCreateRequest) => InstanceTypesCreateResponse;
  onInstanceTypeUpdate?: (req: InstanceTypesUpdateRequest) => InstanceTypesUpdateResponse;
  onInstanceTypeDelete?: (req: InstanceTypesDeleteRequest) => InstanceTypesDeleteResponse;
  onPublicBaremetalInstanceTypeList?: () => {
    items: PublicBareMetalInstanceType[];
    size: number;
    total: number;
  };
  onPublicBaremetalInstanceTypeGet?: (
    req: PublicBareMetalInstanceTypesGetRequest,
  ) => { object?: PublicBareMetalInstanceType } | Promise<{ object?: PublicBareMetalInstanceType }>;
  onBaremetalInstanceTypeList?: (
    req: BareMetalInstanceTypesListRequest,
  ) => MessageInitShape<typeof BareMetalInstanceTypesListResponseSchema>;
  onBaremetalInstanceTypeGet?: (req: BareMetalInstanceTypesGetRequest) => {
    object?: PrivateBareMetalInstanceType;
  };
  onBaremetalInstanceTypeCreate?: (
    req: BareMetalInstanceTypesCreateRequest,
  ) =>
    | MessageInitShape<typeof BareMetalInstanceTypesCreateResponseSchema>
    | BareMetalInstanceTypesCreateResponse;
  onBaremetalInstanceTypeUpdate?: (
    req: BareMetalInstanceTypesUpdateRequest,
  ) =>
    | MessageInitShape<typeof BareMetalInstanceTypesUpdateResponseSchema>
    | BareMetalInstanceTypesUpdateResponse;
  onBaremetalInstanceTypeDelete?: (
    req: BareMetalInstanceTypesDeleteRequest,
  ) => MessageInitShape<typeof BareMetalInstanceTypesDeleteResponseSchema>;
  onDiskImageList?: (
    req: DiskImagesListRequest,
  ) => MessageInitShape<typeof DiskImagesListResponseSchema>;
  onDiskImageGet?: (
    req: DiskImagesGetRequest,
  ) =>
    | MessageInitShape<typeof DiskImagesGetResponseSchema>
    | Promise<MessageInitShape<typeof DiskImagesGetResponseSchema>>;
  onDiskImageCreate?: (req: DiskImagesCreateRequest) => DiskImagesCreateResponse;
  onDiskImageUpdate?: (req: DiskImagesUpdateRequest) => DiskImagesUpdateResponse;
  onDiskImageDelete?: (req: DiskImagesDeleteRequest) => DiskImagesDeleteResponse;
  onSubnetGet?: (req: SubnetsGetRequest) => { object?: Subnet } | Promise<{ object?: Subnet }>;
  onSubnetList?: (req: unknown) => void;
  onSubnetCreate?: (
    req: SubnetsCreateRequest,
  ) => SubnetsCreateResponse | Promise<SubnetsCreateResponse>;
  onVirtualNetworkGet?: (
    req: VirtualNetworksGetRequest,
  ) => { object?: VirtualNetwork } | Promise<{ object?: VirtualNetwork }>;
  onSubnetDelete?: (
    req: SubnetsDeleteRequest,
  ) => SubnetsDeleteResponse | Promise<SubnetsDeleteResponse>;
  onVirtualNetworkDelete?: (
    req: VirtualNetworksDeleteRequest,
  ) => VirtualNetworksDeleteResponse | Promise<VirtualNetworksDeleteResponse>;
  onSecurityGroupList?: (req: unknown) => void;
  onSecurityGroupGet?: (
    req: SecurityGroupsGetRequest,
  ) => { object?: SecurityGroup } | Promise<{ object?: SecurityGroup }>;
  onSecurityGroupCreate?: (
    req: SecurityGroupsCreateRequest,
  ) => SecurityGroupsCreateResponse | Promise<SecurityGroupsCreateResponse>;
  onSecurityGroupUpdate?: (
    req: SecurityGroupsUpdateRequest,
  ) => SecurityGroupsUpdateResponse | Promise<SecurityGroupsUpdateResponse>;
  onSecurityGroupDelete?: (
    req: SecurityGroupsDeleteRequest,
  ) => SecurityGroupsDeleteResponse | Promise<SecurityGroupsDeleteResponse>;
  onNatGatewayList?: (req: NATGatewaysListRequest) => void;
  onNatGatewayCreate?: (
    req: NATGatewaysCreateRequest,
  ) => NATGatewaysCreateResponse | Promise<NATGatewaysCreateResponse>;
  onNatGatewayDelete?: (
    req: NATGatewaysDeleteRequest,
  ) => NATGatewaysDeleteResponse | Promise<NATGatewaysDeleteResponse>;
  onExternalIpList?: (req: ExternalIPsListRequest) => void;
  onExternalIpCreate?: (
    req: ExternalIPsCreateRequest,
  ) => ExternalIPsCreateResponse | Promise<ExternalIPsCreateResponse>;
  onExternalIpAttachmentCreate?: (
    req: ExternalIPAttachmentsCreateRequest,
  ) => ExternalIPAttachmentsCreateResponse | Promise<ExternalIPAttachmentsCreateResponse>;
  onExternalIpAttachmentDelete?: (
    req: ExternalIPAttachmentsDeleteRequest,
  ) => ExternalIPAttachmentsDeleteResponse | Promise<ExternalIPAttachmentsDeleteResponse>;
  onVolumeList?: (req: VolumesListRequest) => VolumesListResponse | Promise<VolumesListResponse>;
  onVolumeGet?: (req: VolumesGetRequest) => VolumesGetResponse | Promise<VolumesGetResponse>;
  onVolumeCreate?: (
    req: VolumesCreateRequest,
  ) => VolumesCreateResponse | Promise<VolumesCreateResponse>;
  onVolumeDelete?: (req: VolumesDeleteRequest) => VolumesDeleteResponse;
  onQuotaDefaultLimitsList?: (
    req: QuotaDefaultLimitsListRequest,
  ) =>
    | MessageInitShape<typeof QuotaDefaultLimitsListResponseSchema>
    | Promise<MessageInitShape<typeof QuotaDefaultLimitsListResponseSchema>>;
  onQuotaLimitsList?: (
    req: QuotaLimitsListRequest,
  ) =>
    | MessageInitShape<typeof QuotaLimitsListResponseSchema>
    | Promise<MessageInitShape<typeof QuotaLimitsListResponseSchema>>;
  onQuotaLimitRequestsList?: (
    req: QuotaLimitRequestsListRequest,
  ) =>
    | MessageInitShape<typeof QuotaLimitRequestsListResponseSchema>
    | Promise<MessageInitShape<typeof QuotaLimitRequestsListResponseSchema>>;
  onQuotaLimitRequestsCreate?: (
    req: QuotaLimitRequestsCreateRequest,
  ) =>
    | MessageInitShape<typeof QuotaLimitRequestsCreateResponseSchema>
    | Promise<MessageInitShape<typeof QuotaLimitRequestsCreateResponseSchema>>;
  onQuotaLimitRequestsUpdate?: (
    req: QuotaLimitRequestsUpdateRequest,
  ) =>
    | MessageInitShape<typeof QuotaLimitRequestsUpdateResponseSchema>
    | Promise<MessageInitShape<typeof QuotaLimitRequestsUpdateResponseSchema>>;
  onQuotaLimitRequestsDelete?: (
    req: QuotaLimitRequestsDeleteRequest,
  ) =>
    | MessageInitShape<typeof QuotaLimitRequestsDeleteResponseSchema>
    | Promise<MessageInitShape<typeof QuotaLimitRequestsDeleteResponseSchema>>;
  onQuotaUsageGet?: (
    req: QuotaUsageGetRequest,
  ) =>
    | MessageInitShape<typeof QuotaUsageGetResponseSchema>
    | Promise<MessageInitShape<typeof QuotaUsageGetResponseSchema>>;
};

export const createMockConnectTransport = (
  fixtures: MockApiFixtures = {},
  overrides: MockTransportOverrides = {},
) => {
  const enabledServices = fixtures.enabledServices ?? [
    ServiceTier.CAAS,
    ServiceTier.VMAAS,
    ServiceTier.BMAAS,
  ];
  const privateAddOnOperators = [...(fixtures.privateAddOnOperators ?? [])];
  const catalogItems = fixtures.catalogItems ?? [];
  const clusters = fixtures.clusters ?? [];
  const computeInstances = fixtures.computeInstances ?? [];
  const clusterCatalogItems = fixtures.clusterCatalogItems ?? [];
  const addOnOperators = fixtures.addOnOperators ?? [];
  const bareMetalCatalogItems = fixtures.bareMetalCatalogItems ?? [];
  const bareMetalInstanceTemplates = fixtures.bareMetalInstanceTemplates ?? [];
  const clusterTemplates = fixtures.clusterTemplates ?? [];
  const computeInstanceTemplates = fixtures.computeInstanceTemplates ?? [];
  const clusterVersions = fixtures.clusterVersions ?? [];
  const tenants = fixtures.tenants ?? [];
  const identityProviders = fixtures.identityProviders ?? [];
  const projects = fixtures.projects ?? [];
  const projectMemberships = fixtures.projectMemberships ?? [];
  const virtualNetworks = [...(fixtures.virtualNetworks ?? [])];
  const subnets = [...(fixtures.subnets ?? [])];
  const securityGroups = [...(fixtures.securityGroups ?? [])];
  const instanceTypes = fixtures.instanceTypes ?? [];
  const publicBaremetalInstanceTypes = fixtures.publicBaremetalInstanceTypes ?? [];
  const diskImages = fixtures.diskImages ?? [];
  const privateInstanceTypes = fixtures.privateInstanceTypes ?? [];
  const privateBaremetalInstanceTypes = fixtures.privateBaremetalInstanceTypes ?? [];
  const storageBackends = [...(fixtures.storageBackends ?? [])];
  const privateExternalIpPools = [...(fixtures.privateExternalIpPools ?? [])];
  const externalIpPools = [...(fixtures.externalIpPools ?? [])];
  const storageTiers = [...(fixtures.storageTiers ?? [])];
  const publicStorageTiers = fixtures.publicStorageTiers ?? [];
  const roles = fixtures.roles ?? [];
  const roleBindingsFixtures = fixtures.roleBindings ?? [];
  const secrets = fixtures.secrets ?? [];
  const usersFixtures = fixtures.users ?? [];
  const natGateways = [...(fixtures.natGateways ?? [])];
  const externalIps = [...(fixtures.externalIps ?? [])];
  const externalIpAttachments = [...(fixtures.externalIpAttachments ?? [])];
  const volumes = [...(fixtures.volumes ?? [])];
  const notifications = [...(fixtures.notifications ?? [])];
  let notificationIdCounter = 0;
  let subscriptionIdCounter = 0;
  const allocateSubscriptionId = () => {
    let id: string;
    do {
      subscriptionIdCounter += 1;
      id = `subscription-${subscriptionIdCounter}`;
    } while (notificationSubscriptions.some((subscription) => subscription.id === id));
    return id;
  };
  const allocateNotificationId = () => {
    let id: string;
    do {
      notificationIdCounter += 1;
      id = `notification-${notificationIdCounter}`;
    } while (notifications.some((notification) => notification.id === id));
    return id;
  };
  // Numeric CEL matchers must not see text inside string literals, otherwise a
  // title search for "this.spec.kind == 1" would filter on the kind.
  const withoutStringLiterals = (filter: string) => filter.replace(/"(?:\\.|[^"\\])*"/g, '""');
  const compareNotifications = (left: Notification, right: Notification) => {
    const leftTimestamp = left.metadata?.creationTimestamp;
    const rightTimestamp = right.metadata?.creationTimestamp;
    const leftSeconds = leftTimestamp?.seconds ?? 0n;
    const rightSeconds = rightTimestamp?.seconds ?? 0n;
    if (leftSeconds !== rightSeconds) {
      return leftSeconds < rightSeconds ? -1 : 1;
    }
    const leftNanos = leftTimestamp?.nanos ?? 0;
    const rightNanos = rightTimestamp?.nanos ?? 0;
    if (leftNanos !== rightNanos) {
      return leftNanos - rightNanos;
    }
    return left.id.localeCompare(right.id);
  };
  const quotaDefaultLimits = [...(fixtures.quotaDefaultLimits ?? [])];
  const quotaLimits = [...(fixtures.quotaLimits ?? [])];
  const quotaLimitRequests = [...(fixtures.quotaLimitRequests ?? [])];
  const quotaUsageReports = fixtures.quotaUsageReports ?? {};
  const notificationSubscriptions = [...(fixtures.notificationSubscriptions ?? [])];
  const notificationSubscriptionDeliveries: NotificationSubscriptionDelivery[] = [];

  return wrapWithAuthInterceptor(
    createRouterTransport((router) => {
      router.service(Capabilities, {
        get: () => ({ enabledServices }),
      });

      router.service(QuotaDefaultLimits, {
        list: (req) =>
          overrides.onQuotaDefaultLimitsList?.(req) ?? {
            items: quotaDefaultLimits,
            size: quotaDefaultLimits.length,
            total: quotaDefaultLimits.length,
          },
      });

      router.service(QuotaLimits, {
        list: (req) =>
          overrides.onQuotaLimitsList?.(req) ?? {
            items: quotaLimits,
            size: quotaLimits.length,
            total: quotaLimits.length,
          },
      });

      router.service(QuotaLimitRequests, {
        list: (req) =>
          overrides.onQuotaLimitRequestsList?.(req) ?? {
            items: quotaLimitRequests,
            size: quotaLimitRequests.length,
            total: quotaLimitRequests.length,
          },
        create: (req) => overrides.onQuotaLimitRequestsCreate?.(req) ?? { object: req.object },
        update: (req) => overrides.onQuotaLimitRequestsUpdate?.(req) ?? { object: req.object },
        delete: (req) => overrides.onQuotaLimitRequestsDelete?.(req) ?? {},
      });

      router.service(QuotaUsage, {
        get: (req) => overrides.onQuotaUsageGet?.(req) ?? { report: quotaUsageReports[req.tenant] },
      });

      router.service(BillingProviderStatuses, {
        get: () =>
          overrides.onBillingProviderStatusGet?.() ?? {
            object: { state: BillingProviderState.NOT_CONFIGURED },
          },
      });

      router.service(BillingAccounts, {
        list: (req) => overrides.onBillingAccountsList?.(req) ?? { items: [], size: 0, total: 0 },
      });

      router.service(TenantBillingAssignments, {
        list: (req) =>
          overrides.onTenantBillingAssignmentsList?.(req) ?? { items: [], size: 0, total: 0 },
        create: (req) => overrides.onTenantBillingAssignmentCreate?.(req) ?? { object: req.object },
        update: (req) => overrides.onTenantBillingAssignmentUpdate?.(req) ?? { object: req.object },
      });

      router.service(SelfSubjectAccessReviews, {
        create: (req) =>
          overrides.onSelfSubjectAccessReview?.(req) ?? { object: { status: { allowed: true } } },
      });

      router.service(Notifications, {
        list: (req) => {
          if (overrides.onNotificationList) {
            return overrides.onNotificationList(req);
          }
          let items = notifications.filter((notification) => {
            const rawFilter = req.filter;
            if (!rawFilter) {
              return true;
            }
            const filter = withoutStringLiterals(rawFilter);
            // "My rows" surfaces exclude master announcements with a
            // disjunction (kind != ANNOUNCEMENT || recipient_id != ""). The
            // matchers below are conjunctive, so the disjunction is evaluated
            // as one unit and stripped before the per-field checks.
            const masterExclusion = filter.match(
              /\(this\.spec\.kind != (\d+) \|\| this\.spec\.recipient_id != ""\)/,
            );
            if (
              masterExclusion &&
              notification.spec?.kind === Number(masterExclusion[1]) &&
              !notification.spec?.recipientId
            ) {
              return false;
            }
            // Master-only surfaces pin recipient_id == "" (absent reads empty).
            if (/this\.spec\.recipient_id == ""/.test(filter) && notification.spec?.recipientId) {
              return false;
            }
            const conjunctiveFilter = masterExclusion
              ? filter.replace(masterExclusion[0], '')
              : filter;
            const matchesNumber = (field: string, actual: number | undefined) => {
              const equals = conjunctiveFilter.match(new RegExp(`${field} == (\\d+)`));
              if (equals && actual !== Number(equals[1])) {
                return false;
              }
              const notEquals = conjunctiveFilter.match(new RegExp(`${field} != (\\d+)`));
              if (notEquals && actual === Number(notEquals[1])) {
                return false;
              }
              const inList = conjunctiveFilter.match(new RegExp(`${field} in \\[([^\\]]*)\\]`));
              if (
                inList &&
                !inList[1]
                  .split(',')
                  .map((value) => Number(value.trim()))
                  .includes(actual ?? -1)
              ) {
                return false;
              }
              return true;
            };
            if (!matchesNumber('this\\.spec\\.kind', notification.spec?.kind)) {
              return false;
            }
            if (!matchesNumber('this\\.spec\\.scope', notification.spec?.scope)) {
              return false;
            }
            if (
              !matchesStringEqualityFilter(
                req.filter,
                'this.metadata.tenant',
                notification.metadata?.tenant,
              )
            ) {
              return false;
            }
            if (!matchesNumber('this\\.spec\\.state', notification.spec?.state)) {
              return false;
            }
            if (!matchesNumber('this\\.spec\\.severity', notification.spec?.severity)) {
              return false;
            }
            const search = rawFilter.match(/this\.spec\.title\.contains\(("(?:\\.|[^"\\])*")\)/);
            if (
              search &&
              !(notification.spec?.title ?? '').includes(JSON.parse(search[1]) as string)
            ) {
              return false;
            }
            return true;
          });
          const applyOrder = (value: string) => {
            const tokens = value.toLowerCase().split(/\s+/).filter(Boolean);
            const [column, direction] = tokens;
            if (
              tokens.length > 2 ||
              (column !== 'id' && column !== 'metadata.creation_timestamp') ||
              (direction !== undefined && direction !== 'asc' && direction !== 'desc')
            ) {
              throw new ConnectError(`unsupported order ${value}`, Code.InvalidArgument);
            }
            const descending = direction === 'desc';
            const compare =
              column === 'id'
                ? (left: Notification, right: Notification) => left.id.localeCompare(right.id)
                : compareNotifications;
            return [...items].sort((left, right) =>
              descending ? compare(right, left) : compare(left, right),
            );
          };
          const rawOrder = req.order?.trim();
          items = applyOrder(
            rawOrder === '' || rawOrder === undefined
              ? 'metadata.creation_timestamp desc'
              : rawOrder,
          );
          const total = items.length;
          if (req.limit === 0) {
            return { items: [], size: 0, total };
          }
          if (req.limit !== undefined && req.limit < 0) {
            throw new ConnectError(
              `limit must be a non-negative integer, but it is ${req.limit}`,
              Code.InvalidArgument,
            );
          }
          const offset = Math.max(req.offset ?? 0, 0);
          const limit = Math.min(req.limit ?? 100, 1000);
          items = items.slice(offset, offset + limit);
          return { items, size: items.length, total };
        },
        get: (req) => {
          const notification = notifications.find((item) => item.id === req.id);
          if (!notification) {
            throw new ConnectError(`object with identifier '${req.id}' not found`, Code.NotFound);
          }
          return { object: notification };
        },
        create: (req) => {
          if (overrides.onNotificationCreate) {
            return overrides.onNotificationCreate(req);
          }
          if (req.object?.spec?.kind !== NotificationKind.ANNOUNCEMENT) {
            throw new ConnectError(
              'public Create only accepts announcements',
              Code.InvalidArgument,
            );
          }
          if (!req.object?.spec?.title?.trim()) {
            throw new ConnectError("field 'spec.title' is required", Code.InvalidArgument);
          }
          if (!req.object?.spec?.scope) {
            throw new ConnectError(
              "field 'spec.scope' is required for announcements",
              Code.InvalidArgument,
            );
          }
          const object = create(NotificationSchema, {
            ...req.object,
            id: req.object?.id || allocateNotificationId(),
          });
          notifications.push(object);
          return { object };
        },
        update: (req) => {
          if (overrides.onNotificationUpdate) {
            return overrides.onNotificationUpdate(req);
          }
          const index = notifications.findIndex(
            (notification) => notification.id === req.object?.id,
          );
          if (index === -1) {
            throw new ConnectError(
              `object with identifier '${req.object?.id}' not found`,
              Code.NotFound,
            );
          }
          const existing = notifications[index];
          // The contract: a master announcement rejects updates; a per-user
          // copy accepts spec.state only (enforced by the path checks below).
          if (
            existing.spec?.kind === NotificationKind.ANNOUNCEMENT &&
            !existing.spec?.recipientId
          ) {
            throw new ConnectError('announcements do not support update', Code.InvalidArgument);
          }
          if (
            req.updateMask?.paths?.includes('spec.state') &&
            (req.object?.spec?.state === undefined || req.object?.spec?.state === 0)
          ) {
            throw new ConnectError("field 'spec.state' is required", Code.InvalidArgument);
          }
          const updated = create(NotificationSchema, notifications[index]);
          for (const path of req.updateMask?.paths ?? []) {
            if (path !== 'spec.state') {
              throw new ConnectError(`field '${path}' is immutable`, Code.InvalidArgument);
            }
            if (updated.spec && req.object?.spec) {
              updated.spec.state = req.object.spec.state;
            }
          }
          notifications[index] = updated;
          return { object: updated };
        },
        delete: (req) => {
          if (overrides.onNotificationDelete) {
            return overrides.onNotificationDelete(req);
          }
          const index = notifications.findIndex((notification) => notification.id === req.id);
          if (index === -1) {
            throw new ConnectError(`object with identifier '${req.id}' not found`, Code.NotFound);
          }
          notifications.splice(index, 1);
          return {};
        },
      });

      router.service(NotificationSubscriptions, {
        list: (req) => {
          const total = notificationSubscriptions.length;
          if (req.limit === 0) {
            return { items: [], size: 0, total };
          }
          const offset = req.offset ?? 0;
          const limit = req.limit ?? total;
          const items = notificationSubscriptions.slice(offset, offset + limit);
          return { items, size: items.length, total };
        },
        get: (req) => ({
          object: notificationSubscriptions.find((subscription) => subscription.id === req.id),
        }),
        create: (req) => {
          if (overrides.onNotificationSubscriptionCreate) {
            return overrides.onNotificationSubscriptionCreate(req);
          }
          const object = create(NotificationSubscriptionSchema, {
            ...req.object,
            id: req.object?.id || allocateSubscriptionId(),
          });
          notificationSubscriptions.push(object);
          return { object, signingSecret: `mock-signing-${object.id}` };
        },
        update: (req) => {
          if (overrides.onNotificationSubscriptionUpdate) {
            return overrides.onNotificationSubscriptionUpdate(req);
          }
          const index = notificationSubscriptions.findIndex(
            (subscription) => subscription.id === req.object?.id,
          );
          if (index === -1) {
            throw new ConnectError(
              `object with identifier '${req.object?.id}' not found`,
              Code.NotFound,
            );
          }
          const allowedMaskPaths = new Set([
            'spec.channel',
            'spec.channel.type',
            'spec.channel.target',
            'spec.filter',
            'spec.paused',
            'status.last_delivery_status',
            'status.auto_paused',
          ]);
          for (const path of req.updateMask?.paths ?? []) {
            if (!allowedMaskPaths.has(path)) {
              throw new ConnectError(`field '${path}' is immutable`, Code.InvalidArgument);
            }
          }
          const current = notificationSubscriptions[index];
          const updated = create(NotificationSubscriptionSchema, {
            ...current,
            ...req.object,
            spec: { ...current.spec, ...req.object?.spec } as NotificationSubscription['spec'],
            status: {
              ...current.status,
              ...req.object?.status,
            } as NotificationSubscription['status'],
          });
          if (
            req.updateMask?.paths.includes('spec.paused') &&
            !updated.spec?.paused &&
            updated.status?.autoPaused
          ) {
            updated.status.autoPaused = false;
          }
          notificationSubscriptions[index] = updated;
          return { object: updated };
        },
        delete: (req) => {
          const index = notificationSubscriptions.findIndex(
            (subscription) => subscription.id === req.id,
          );
          if (index !== -1) {
            notificationSubscriptions.splice(index, 1);
          }
          return {};
        },
      });

      router.service(NotificationSubscriptionDeliveries, {
        list: (req) => {
          const subscriptionId = req.filter?.match(
            /this\.spec\.subscription\.id == "([^"]*)"/,
          )?.[1];
          let items = notificationSubscriptionDeliveries.filter(
            (delivery) => !subscriptionId || delivery.spec?.subscription?.id === subscriptionId,
          );
          if (req.order?.startsWith('metadata.creation_timestamp')) {
            const descending = req.order.endsWith('desc');
            const timestamp = (delivery: NotificationSubscriptionDelivery) => {
              const value = delivery.metadata?.creationTimestamp;
              return (
                Number(value?.seconds ?? 0) * 1000 + Math.floor((value?.nanos ?? 0) / 1_000_000)
              );
            };
            items = [...items].sort((left, right) =>
              descending ? timestamp(right) - timestamp(left) : timestamp(left) - timestamp(right),
            );
          }
          const total = items.length;
          if (req.limit === 0) {
            return { items: [], size: 0, total };
          }
          const offset = req.offset ?? 0;
          const limit = req.limit ?? total;
          items = items.slice(offset, offset + limit);
          return { items, size: items.length, total };
        },
        get: (req) => ({
          object: notificationSubscriptionDeliveries.find((delivery) => delivery.id === req.id),
        }),
      });

      router.service(AddOnOperators, {
        list: (req) => {
          if (overrides.onAddOnOperatorList) {
            return overrides.onAddOnOperatorList(req);
          }
          const match = req.filter?.match(/\.contains\(("(?:[^"\\]|\\.)*")\)/);
          const search = match ? (JSON.parse(match[1]) as string) : '';
          const idMatch = req.filter?.match(/this\.id in \[([^\]]*)\]/);
          const ids = idMatch ? (JSON.parse(`[${idMatch[1]}]`) as string[]) : undefined;
          const nameMatch = req.filter?.match(/this\.metadata\.name in \[([^\]]*)\]/);
          const names = nameMatch ? (JSON.parse(`[${nameMatch[1]}]`) as string[]) : undefined;
          const matching = addOnOperators.filter(
            (operator) =>
              ((!ids && !names) ||
                ids?.includes(operator.id) ||
                names?.includes(operator.metadata?.name ?? '')) &&
              (!search ||
                operator.title.includes(search) ||
                operator.metadata?.name.includes(search)),
          );
          const items = matching.slice(
            req.offset ?? 0,
            (req.offset ?? 0) + (req.limit ?? matching.length),
          );
          return { items, size: items.length, total: matching.length };
        },
        get: (req) =>
          overrides.onAddOnOperatorGet?.(req) ?? {
            object: addOnOperators.find((operator) => operator.id === req.id),
          },
      });

      router.service(PrivateAddOnOperators, {
        list: (req) => {
          if (overrides.onPrivateAddOnOperatorList) {
            return overrides.onPrivateAddOnOperatorList(req);
          }
          const searchLiteral = req.filter?.match(/^this\.title\.contains\((.+)\)$/)?.[1];
          const search = searchLiteral ? (JSON.parse(searchLiteral) as string) : '';
          const matches = privateAddOnOperators.filter((operator) =>
            operator.title.includes(search),
          );
          const items = matches.slice(
            req.offset ?? 0,
            (req.offset ?? 0) + (req.limit ?? matches.length),
          );
          return { items, size: items.length, total: matches.length };
        },
        get: (req) =>
          overrides.onPrivateAddOnOperatorGet?.(req) ?? {
            object: privateAddOnOperators.find((item) => item.id === req.id),
          },
        create: (req) => ({ object: req.object }),
        update: (req) => {
          if (overrides.onPrivateAddOnOperatorUpdate) {
            return overrides.onPrivateAddOnOperatorUpdate(req);
          }
          const operator = privateAddOnOperators.find((item) => item.id === req.object?.id);
          if (!operator) {
            throw new ConnectError('Add-on operator not found in test', Code.NotFound);
          }
          operator.published = req.object?.published;
          return { object: operator };
        },
        delete: () => ({}),
        signal: () => ({}),
      });

      router.service(ComputeInstanceCatalogItems, {
        list: (req) => ({
          items: catalogItems.filter((item) => catalogItemMatchesListFilter(item, req.filter)),
        }),
        get: (req) =>
          overrides.onComputeInstanceCatalogItemGet?.() ?? {
            object: catalogItems.find((i) => i.id === req.id),
          },
        create: (req) => {
          if (overrides.onComputeInstanceCatalogItemCreate) {
            return overrides.onComputeInstanceCatalogItemCreate(req);
          }
          return { object: req.object };
        },
        update: (req) => {
          if (overrides.onComputeInstanceCatalogItemUpdate) {
            return overrides.onComputeInstanceCatalogItemUpdate(req);
          }
          return { object: req.object };
        },
        delete: (req) => {
          if (overrides.onComputeInstanceCatalogItemDelete) {
            return overrides.onComputeInstanceCatalogItemDelete(req);
          }
          return {};
        },
      });

      router.service(ComputeInstances, {
        list: (req) => {
          if (overrides.onComputeInstanceList) {
            return overrides.onComputeInstanceList(req);
          }
          return {
            items: computeInstances,
            size: computeInstances.length,
            total: computeInstances.length,
          };
        },
        create: (req) => {
          if (overrides.onComputeInstanceCreate) {
            return overrides.onComputeInstanceCreate(req);
          }
          return { object: { ...req.object, id: req.object?.id || 'compute-instance-1' } };
        },
      });

      router.service(ComputeInstanceTemplates, {
        list: () => ({ items: computeInstanceTemplates }),
        get: (req) => {
          const template = computeInstanceTemplates.find((i) => i.id === req.id);
          if (!template) {
            throw new ConnectError(
              `Compute instance template not found in test: ${req.id}`,
              Code.NotFound,
            );
          }
          return { object: template };
        },
      });

      router.service(ClusterCatalogItems, {
        list: (req) => ({
          items: clusterCatalogItems.filter((item) =>
            catalogItemMatchesListFilter(item, req.filter),
          ),
        }),
        get: (req) => ({
          object: clusterCatalogItems.find((i) => i.id === req.id),
        }),
        create: (req) => {
          if (overrides.onClusterCatalogItemCreate) {
            return overrides.onClusterCatalogItemCreate(req);
          }
          return { object: req.object };
        },
        update: (req) => {
          if (overrides.onClusterCatalogItemUpdate) {
            return overrides.onClusterCatalogItemUpdate(req);
          }
          return { object: req.object };
        },
        delete: (req) => {
          if (overrides.onClusterCatalogItemDelete) {
            return overrides.onClusterCatalogItemDelete(req);
          }
          return {};
        },
      });

      router.service(BareMetalInstanceCatalogItems, {
        list: (req) => ({
          items: bareMetalCatalogItems.filter((item) =>
            catalogItemMatchesListFilter(item, req.filter),
          ),
        }),
        get: (req) => ({
          object: bareMetalCatalogItems.find((i) => i.id === req.id),
        }),
        create: (req) => {
          if (overrides.onBareMetalInstanceCatalogItemCreate) {
            return overrides.onBareMetalInstanceCatalogItemCreate(req);
          }
          return { object: req.object };
        },
        update: (req) => {
          if (overrides.onBareMetalInstanceCatalogItemUpdate) {
            return overrides.onBareMetalInstanceCatalogItemUpdate(req);
          }
          return { object: req.object };
        },
        delete: (req) => {
          if (overrides.onBareMetalInstanceCatalogItemDelete) {
            return overrides.onBareMetalInstanceCatalogItemDelete(req);
          }
          return {};
        },
      });

      router.service(BareMetalInstanceTemplates, {
        list: () => ({ items: bareMetalInstanceTemplates }),
        get: (req) => ({
          object: bareMetalInstanceTemplates.find((i) => i.id === req.id),
        }),
      });

      router.service(BareMetalInstances, {
        create: (req) => {
          if (overrides.onBareMetalInstanceCreate) {
            return overrides.onBareMetalInstanceCreate(req);
          }
          return { object: { ...req.object, id: req.object?.id || 'baremetal-instance-1' } };
        },
      });

      router.service(Secrets, {
        list: () => ({ items: secrets, size: secrets.length, total: secrets.length }),
        get: (req) => ({
          object: secrets.find((secret) => secret.id === req.id),
        }),
      });

      router.service(ClusterTemplates, {
        list: () => ({ items: clusterTemplates }),
        get: (req) => {
          const template = clusterTemplates.find((i) => i.id === req.id);
          if (!template) {
            throw new ConnectError(`Cluster template not found in test: ${req.id}`, Code.NotFound);
          }
          return {
            object: template,
          };
        },
      });

      router.service(ClusterVersions, {
        list: (req) => {
          if (overrides.onClusterVersionList) {
            return overrides.onClusterVersionList(req);
          }
          return {
            items: clusterVersions.filter((item) =>
              matchesClusterVersionActiveFilter(req.filter, item.spec?.state, item.spec?.enabled),
            ),
          };
        },
        get: (req) =>
          overrides.onClusterVersionGet?.() ?? {
            object: clusterVersions.find((i) => i.id === req.id),
          },
      });

      router.service(VirtualNetworks, {
        list: (req) => {
          const items = virtualNetworks.filter(
            (item) =>
              matchesIdInFilter(req.filter, item.id) &&
              matchesReadyStateFilter(req.filter, item.status?.state) &&
              matchesVirtualNetworkScopeFilter(req.filter, undefined) &&
              matchesNameContainsFilter(req.filter, item.metadata?.name) &&
              matchesStatusStateInFilter(req.filter, item.status?.state),
          );
          const total = items.length;
          if (req.limit === 0) {
            return { items: [], size: 0, total };
          }
          return { items, size: items.length, total };
        },
        get: async (req) => {
          if (overrides.onVirtualNetworkGet) {
            return await overrides.onVirtualNetworkGet(req);
          }
          return {
            object: virtualNetworks.find((i) => i.id === req.id),
          };
        },
        delete: async (req) => {
          if (overrides.onVirtualNetworkDelete) {
            return overrides.onVirtualNetworkDelete(req);
          }
          const index = virtualNetworks.findIndex((item) => item.id === req.id);
          if (index >= 0) {
            virtualNetworks.splice(index, 1);
          }
          return {};
        },
      });

      router.service(Subnets, {
        list: (req) => {
          overrides.onSubnetList?.(req);
          const items = subnets.filter(
            (item) =>
              matchesReadyStateFilter(req.filter, item.status?.state) &&
              matchesVirtualNetworkScopeFilter(req.filter, item.spec?.virtualNetwork?.id) &&
              matchesNameContainsFilter(req.filter, item.metadata?.name) &&
              matchesMetadataProjectFilter(req.filter, item.metadata?.project) &&
              matchesDefaultLabelFilter(req.filter, item.metadata?.labels),
          );
          return { items, size: items.length, total: items.length };
        },
        get: async (req) => {
          if (overrides.onSubnetGet) {
            return await overrides.onSubnetGet(req);
          }
          return {
            object: subnets.find((i) => i.id === req.id),
          };
        },
        create: async (req) => {
          if (overrides.onSubnetCreate) {
            return overrides.onSubnetCreate(req);
          }
          const created = {
            ...req.object,
            id: req.object?.id || `subnet-${subnets.length + 1}`,
          } as Subnet;
          subnets.push(created);
          return { object: created };
        },
        delete: async (req) => {
          if (overrides.onSubnetDelete) {
            return overrides.onSubnetDelete(req);
          }
          const index = subnets.findIndex((item) => item.id === req.id);
          if (index >= 0) {
            subnets.splice(index, 1);
          }
          return {};
        },
      });

      router.service(SecurityGroups, {
        list: (req) => {
          overrides.onSecurityGroupList?.(req);
          const items = securityGroups.filter(
            (item) =>
              matchesReadyStateFilter(req.filter, item.status?.state) &&
              matchesVirtualNetworkScopeFilter(req.filter, item.spec?.virtualNetwork?.id) &&
              matchesNameContainsFilter(req.filter, item.metadata?.name),
          );
          const total = items.length;
          if (req.limit === 0) {
            return { items: [], size: 0, total };
          }
          return { items, size: items.length, total };
        },
        get: async (req) => {
          if (overrides.onSecurityGroupGet) {
            return await overrides.onSecurityGroupGet(req);
          }
          return { object: securityGroups.find((group) => group.id === req.id) };
        },
        create: async (req) => {
          if (overrides.onSecurityGroupCreate) {
            return await overrides.onSecurityGroupCreate(req);
          }
          const object = create(SecurityGroupSchema, {
            ...req.object,
            id: `sg-${securityGroups.length + 1}`,
          });
          securityGroups.push(object);
          return { object };
        },
        update: async (req) => {
          if (overrides.onSecurityGroupUpdate) {
            return await overrides.onSecurityGroupUpdate(req);
          }
          const index = securityGroups.findIndex((group) => group.id === req.object?.id);
          if (index !== -1) {
            securityGroups[index] = create(SecurityGroupSchema, {
              ...securityGroups[index],
              ...req.object,
            });
          }
          return { object: securityGroups[index] };
        },
        delete: (req) => {
          if (overrides.onSecurityGroupDelete) {
            return overrides.onSecurityGroupDelete(req);
          }
          const index = securityGroups.findIndex((group) => group.id === req.id);
          if (index !== -1) {
            securityGroups.splice(index, 1);
          }
          return {};
        },
      });

      router.service(InstanceTypes, {
        list: (req) => {
          if (overrides.onPublicInstanceTypeList) {
            return overrides.onPublicInstanceTypeList();
          }
          return {
            items: instanceTypes.filter((item) =>
              matchesInstanceTypeActiveFilter(req.filter, item.spec?.state),
            ),
          };
        },
        get: (req) => {
          if (overrides.onPublicInstanceTypeGet) {
            return overrides.onPublicInstanceTypeGet(req);
          }
          return { object: instanceTypes.find((i) => i.id === req.id) };
        },
      });

      router.service(DiskImages, {
        list: (req) => {
          if (overrides.onDiskImageList) {
            return overrides.onDiskImageList(req);
          }
          const items = diskImages.filter((item) =>
            matchesDiskImageLifecycleFilter(req.filter, item.spec?.lifecycle),
          );
          return { items, size: items.length, total: items.length };
        },
        get: (req) => {
          if (overrides.onDiskImageGet) {
            return overrides.onDiskImageGet(req);
          }
          return { object: diskImages.find((i) => i.id === req.id) };
        },
        create: (req) => {
          if (overrides.onDiskImageCreate) {
            return overrides.onDiskImageCreate(req);
          }
          return { object: { id: 'new-disk-image-1', ...req.object } };
        },
        update: (req) => {
          if (overrides.onDiskImageUpdate) {
            return overrides.onDiskImageUpdate(req);
          }
          return { object: req.object };
        },
        delete: (req) => {
          if (overrides.onDiskImageDelete) {
            return overrides.onDiskImageDelete(req);
          }
          return {};
        },
      });

      router.service(IdentityProviders, {
        list: () => ({
          items: identityProviders,
          size: identityProviders.length,
          total: identityProviders.length,
        }),
        get: (req) => ({
          object: identityProviders.find((idp) => idp.id === req.id),
        }),
        create: (req) => {
          if (overrides.onIdentityProviderCreate) {
            return overrides.onIdentityProviderCreate(req);
          }
          return {
            object: { id: 'new-idp-1', ...req.object },
          };
        },
        update: (req) => {
          if (overrides.onIdentityProviderUpdate) {
            return overrides.onIdentityProviderUpdate(req);
          }
          return {
            object: req.object,
          };
        },
        delete: () => ({}),
      });

      router.service(StorageBackends, {
        list: (req) => {
          if (overrides.onStorageBackendList) {
            return overrides.onStorageBackendList(req);
          }
          const items = storageBackends.filter(
            (item) =>
              matchesStorageBackendReadyFilter(req.filter, item.status?.state) &&
              matchesNameContainsFilter(req.filter, item.metadata?.name),
          );
          return {
            items: req.limit === 0 ? [] : items,
            size: req.limit === 0 ? 0 : items.length,
            total: items.length,
          };
        },
        get: (req) => {
          if (overrides.onStorageBackendGet) {
            return overrides.onStorageBackendGet(req);
          }
          return { object: storageBackends.find((b) => b.id === req.id) };
        },
        create: (req) => {
          if (overrides.onStorageBackendCreate) {
            return overrides.onStorageBackendCreate(req);
          }
          return {
            object: {
              id: 'new-storage-backend-1',
              metadata: req.object?.metadata,
              spec: req.object?.spec,
              status: { state: StorageBackendState.READY },
            },
          };
        },
        update: (req) => {
          if (overrides.onStorageBackendUpdate) {
            return overrides.onStorageBackendUpdate(req);
          }
          return { object: req.object };
        },
        delete: (req) => {
          if (overrides.onStorageBackendDelete) {
            return overrides.onStorageBackendDelete(req);
          }
          const index = storageBackends.findIndex((b) => b.id === req.id);
          if (index !== -1) {
            storageBackends.splice(index, 1);
          }
          return {};
        },
      });

      router.service(PublicExternalIPPools, {
        list: (req) => {
          const items = externalIpPools.filter((pool) => matchesIdInFilter(req.filter, pool.id));
          return {
            items,
            size: items.length,
            total: items.length,
          };
        },
        get: (req) => ({
          object: externalIpPools.find((pool) => pool.id === req.id),
        }),
      });

      router.service(ExternalIPPools, {
        list: (req) => {
          if (overrides.onExternalIPPoolList) {
            return overrides.onExternalIPPoolList(req);
          }
          const items = privateExternalIpPools.filter((pool) =>
            matchesExternalIpPoolListFilter(req.filter, pool),
          );
          return {
            items: req.limit === 0 ? [] : items,
            size: items.length,
            total: items.length,
          };
        },
        get: (req) => ({
          object: privateExternalIpPools.find((p) => p.id === req.id),
        }),
        create: (req) => {
          if (overrides.onExternalIPPoolCreate) {
            return overrides.onExternalIPPoolCreate(req);
          }
          return {
            object: {
              id: 'new-external-ip-pool-1',
              metadata: req.object?.metadata,
              spec: req.object?.spec,
              status: { state: ExternalIPPoolState.EXTERNAL_IP_POOL_STATE_READY },
            },
          };
        },
        update: (req) => {
          if (overrides.onExternalIPPoolUpdate) {
            return overrides.onExternalIPPoolUpdate(req);
          }
          return { object: req.object };
        },
        delete: (req) => {
          const index = privateExternalIpPools.findIndex((p) => p.id === req.id);
          if (index !== -1) {
            privateExternalIpPools.splice(index, 1);
          }
          return {};
        },
      });

      router.service(StorageTiers, {
        list: (req) => {
          if (overrides.onStorageTierList) {
            return overrides.onStorageTierList(req);
          }
          const items = storageTiers.filter(
            (item) =>
              matchesStorageTierActiveFilter(req.filter, item.status?.state, item.spec?.protocol) &&
              matchesNameContainsFilter(req.filter, item.metadata?.name),
          );
          return {
            items: req.limit === 0 ? [] : items,
            size: req.limit === 0 ? 0 : items.length,
            total: items.length,
          };
        },
        get: (req) => {
          if (overrides.onStorageTierGet) {
            return overrides.onStorageTierGet(req);
          }
          return { object: storageTiers.find((t) => t.id === req.id) };
        },
        create: (req) => {
          if (overrides.onStorageTierCreate) {
            return overrides.onStorageTierCreate(req);
          }
          return {
            object: {
              id: 'new-storage-tier-1',
              metadata: req.object?.metadata,
              spec: req.object?.spec,
              status: { state: StorageTierState.ACTIVE },
            },
          };
        },
        update: (req) => {
          if (overrides.onStorageTierUpdate) {
            return overrides.onStorageTierUpdate(req);
          }
          return { object: req.object };
        },
        delete: (req) => {
          if (overrides.onStorageTierDelete) {
            return overrides.onStorageTierDelete(req);
          }
          const index = storageTiers.findIndex((tier) => tier.id === req.id);
          if (index !== -1) {
            storageTiers.splice(index, 1);
          }
          return {};
        },
      });

      router.service(PublicStorageTiers, {
        list: (req) => {
          if (overrides.onPublicStorageTierList) {
            return overrides.onPublicStorageTierList(req);
          }
          const items = publicStorageTiers.filter((item) =>
            matchesStorageTierActiveFilter(req.filter, item.status?.state, item.spec?.protocol),
          );
          return {
            items,
            size: items.length,
            total: items.length,
          };
        },
        get: (req) => {
          if (overrides.onPublicStorageTierGet) {
            return overrides.onPublicStorageTierGet(req);
          }
          return { object: publicStorageTiers.find((t) => t.id === req.id) };
        },
      });

      router.service(PrivateInstanceTypes, {
        list: (req) => {
          if (overrides.onInstanceTypeList) {
            return overrides.onInstanceTypeList(req);
          }
          return {
            items: privateInstanceTypes,
            size: privateInstanceTypes.length,
            total: privateInstanceTypes.length,
          };
        },
        get: (req) => {
          if (overrides.onInstanceTypeGet) {
            return overrides.onInstanceTypeGet(req);
          }
          return { object: privateInstanceTypes.find((item) => item.id === req.id) };
        },
        create: (req) => {
          if (overrides.onInstanceTypeCreate) {
            return overrides.onInstanceTypeCreate(req);
          }
          return { object: { id: 'new-instance-type-1', ...req.object } };
        },
        update: (req) => {
          if (overrides.onInstanceTypeUpdate) {
            return overrides.onInstanceTypeUpdate(req);
          }
          return { object: req.object };
        },
        delete: (req) => {
          if (overrides.onInstanceTypeDelete) {
            return overrides.onInstanceTypeDelete(req);
          }
          return {};
        },
      });

      router.service(PublicBareMetalInstanceTypes, {
        list: () => {
          if (overrides.onPublicBaremetalInstanceTypeList) {
            return overrides.onPublicBaremetalInstanceTypeList();
          }
          return {
            items: publicBaremetalInstanceTypes,
            size: publicBaremetalInstanceTypes.length,
            total: publicBaremetalInstanceTypes.length,
          };
        },
        get: (req) => {
          if (overrides.onPublicBaremetalInstanceTypeGet) {
            return overrides.onPublicBaremetalInstanceTypeGet(req);
          }
          return {
            object: publicBaremetalInstanceTypes.find((item) => item.id === req.id),
          };
        },
      });

      router.service(PrivateBareMetalInstanceTypes, {
        list: (req) => {
          if (overrides.onBaremetalInstanceTypeList) {
            return overrides.onBaremetalInstanceTypeList(req);
          }
          return {
            items: privateBaremetalInstanceTypes,
            size: privateBaremetalInstanceTypes.length,
            total: privateBaremetalInstanceTypes.length,
          };
        },
        get: (req) => {
          if (overrides.onBaremetalInstanceTypeGet) {
            return overrides.onBaremetalInstanceTypeGet(req);
          }
          return { object: privateBaremetalInstanceTypes.find((item) => item.id === req.id) };
        },
        create: (req) => {
          if (overrides.onBaremetalInstanceTypeCreate) {
            return overrides.onBaremetalInstanceTypeCreate(req);
          }
          return { object: { id: 'new-baremetal-instance-type-1', ...req.object } };
        },
        update: (req) => {
          if (overrides.onBaremetalInstanceTypeUpdate) {
            return overrides.onBaremetalInstanceTypeUpdate(req);
          }
          return { object: req.object };
        },
        delete: (req) => {
          if (overrides.onBaremetalInstanceTypeDelete) {
            return overrides.onBaremetalInstanceTypeDelete(req);
          }
          return {};
        },
      });

      router.service(PrivateTenants, {
        list: (req) => {
          if (overrides.onTenantList) {
            return overrides.onTenantList(req);
          }
          return {
            items: tenants,
            size: tenants.length,
            total: tenants.length,
          };
        },
        get: (req) => ({
          object: tenants.find((t) => t.id === req.id),
        }),
        create: (req) => {
          if (overrides.onTenantCreate) {
            return overrides.onTenantCreate(req);
          }
          return {
            object: {
              id: 'new-tenant-1',
              metadata: req.object?.metadata,
              spec: req.object?.spec,
              status: {},
            },
          };
        },
        update: (req) =>
          overrides.onTenantUpdate?.(req) ?? ({ object: req.object } as TenantsUpdateResponse),
        delete: (req) => overrides.onTenantDelete?.(req) ?? {},
      });

      router.service(Clusters, {
        list: () => ({ items: clusters, size: clusters.length, total: clusters.length }),
        get: (req) =>
          overrides.onClusterGet?.(req) ?? { object: clusters.find((c) => c.id === req.id) },
        create: (req) => {
          if (overrides.onClusterCreate) {
            return overrides.onClusterCreate(req);
          }
          return { object: { id: 'cluster-1', ...req.object } };
        },
        update: (req) => {
          if (overrides.onClusterUpdate) {
            return overrides.onClusterUpdate(req);
          }
          throw new ConnectError('Cluster update not configured in test', Code.Unimplemented);
        },
      });

      router.service(Projects, {
        list: (req) => {
          const items = projects.filter((project) =>
            matchesProjectSearchFilter(req.filter, project),
          );
          return { items, size: items.length, total: items.length };
        },
        get: (req) => ({
          object: projects.find((p) => p.id === req.id),
        }),
        create: (req) => ({
          object: { ...req.object, id: 'new-project-1' },
        }),
        delete: () => ({}),
      });

      router.service(ProjectMemberships, {
        list: () => ({
          items: projectMemberships,
          size: projectMemberships.length,
          total: projectMemberships.length,
        }),
        get: (req) => ({
          object: projectMemberships.find((pm) => pm.id === req.id),
        }),
        create: (req) => ({
          object: { ...req.object, id: 'new-pm-1' },
        }),
        delete: () => ({}),
      });

      router.service(Roles, {
        list: () => ({
          items: roles,
          size: roles.length,
          total: roles.length,
        }),
        get: (req) => ({
          object: roles.find((r) => r.id === req.id),
        }),
      });

      router.service(RoleBindings, {
        list: () => ({
          items: roleBindingsFixtures,
          size: roleBindingsFixtures.length,
          total: roleBindingsFixtures.length,
        }),
        get: (req) => ({
          object: roleBindingsFixtures.find((rb) => rb.id === req.id),
        }),
        create: (req) => ({
          object: { id: 'new-rb-1', ...req.object },
        }),
        delete: () => ({}),
      });

      router.service(NATGateways, {
        list: (req) => {
          overrides.onNatGatewayList?.(req);
          return {
            items: natGateways.filter(
              (item) =>
                matchesVirtualNetworkScopeFilter(req.filter, item.spec?.virtualNetwork?.id) &&
                matchesSpecExternalIpIdInFilter(req.filter, item.spec?.externalIp?.id),
            ),
          } satisfies Pick<NATGatewaysListResponse, 'items'>;
        },
        get: (req) => ({
          object: natGateways.find((item) => item.id === req.id),
        }),
        create: async (req) => {
          if (overrides.onNatGatewayCreate) {
            return overrides.onNatGatewayCreate(req);
          }
          const created = {
            ...req.object,
            id: req.object?.id || `nat-${natGateways.length + 1}`,
          } as NATGateway;
          natGateways.push(created);
          return { object: created };
        },
        delete: async (req) => {
          if (overrides.onNatGatewayDelete) {
            return overrides.onNatGatewayDelete(req);
          }
          const index = natGateways.findIndex((item) => item.id === req.id);
          if (index >= 0) {
            natGateways.splice(index, 1);
          }
          return {};
        },
      });

      router.service(ExternalIPs, {
        list: (req) => {
          overrides.onExternalIpList?.(req);
          const items = externalIps.filter(
            (item) =>
              matchesIdInFilter(req.filter, item.id) &&
              matchesUnallocatedExternalIpFilter(
                req.filter,
                item.status?.state,
                item.status?.attached,
              ),
          );
          return {
            items: req.limit === 0 ? [] : items,
            size: items.length,
            total: items.length,
          };
        },
        get: (req) => ({
          object: externalIps.find((item) => item.id === req.id),
        }),
        create: (req) => {
          if (overrides.onExternalIpCreate) {
            return overrides.onExternalIpCreate(req);
          }
          const created = {
            ...req.object,
            id: req.object?.id || `eip-${externalIps.length + 1}`,
          } as ExternalIP;
          externalIps.push(created);
          return { object: created };
        },
        delete: (req) => {
          const index = externalIps.findIndex((item) => item.id === req.id);
          if (index >= 0) {
            externalIps.splice(index, 1);
          }
          return {};
        },
      });

      router.service(ExternalIPAttachments, {
        list: (req) => {
          const items = externalIpAttachments.filter((item) => {
            const clusterId =
              item.spec?.target?.case === 'cluster' ? item.spec.target.value.id : undefined;
            return (
              matchesSpecExternalIpIdInFilter(req.filter, item.spec?.externalIp?.id) &&
              matchesStringEqualityFilter(req.filter, 'this.spec.cluster.id', clusterId)
            );
          });
          return {
            items,
            size: items.length,
            total: items.length,
          };
        },
        get: (req) => ({
          object: externalIpAttachments.find((item) => item.id === req.id),
        }),
        create: async (req) => {
          if (overrides.onExternalIpAttachmentCreate) {
            return overrides.onExternalIpAttachmentCreate(req);
          }
          const created = {
            ...req.object,
            id: req.object?.id || `attachment-${externalIpAttachments.length + 1}`,
          } as ExternalIPAttachment;
          externalIpAttachments.push(created);
          return { object: created };
        },
        delete: async (req) => {
          if (overrides.onExternalIpAttachmentDelete) {
            return overrides.onExternalIpAttachmentDelete(req);
          }
          const index = externalIpAttachments.findIndex((item) => item.id === req.id);
          if (index >= 0) {
            externalIpAttachments.splice(index, 1);
          }
          return {};
        },
      });

      router.service(Users, {
        list: () => ({
          items: usersFixtures,
          size: usersFixtures.length,
          total: usersFixtures.length,
        }),
        get: (req) => ({
          object: usersFixtures.find((u) => u.id === req.id),
        }),
      });

      router.service(Volumes, {
        list: (req) => {
          if (overrides.onVolumeList) {
            return overrides.onVolumeList(req);
          }
          return {
            items: volumes,
            size: volumes.length,
            total: volumes.length,
          };
        },
        get: (req) => {
          if (overrides.onVolumeGet) {
            return overrides.onVolumeGet(req);
          }
          return { object: volumes.find((v) => v.id === req.id) };
        },
        create: (req) =>
          overrides.onVolumeCreate?.(req) ?? {
            object: { id: 'new-volume-1', ...req.object },
          },
        update: (req) => ({ object: req.object }),
        delete: (req) => {
          if (overrides.onVolumeDelete) {
            return overrides.onVolumeDelete(req);
          }
          const index = volumes.findIndex((v) => v.id === req.id);
          if (index !== -1) {
            volumes.splice(index, 1);
          }
          return {};
        },
      });
    }),
  );
};
