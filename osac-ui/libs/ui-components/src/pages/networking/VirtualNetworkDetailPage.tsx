import { useMemo, useState } from 'react';
import { useNavigate, useParams } from 'react-router-dom';
import {
  Alert,
  Breadcrumb,
  BreadcrumbItem,
  Button,
  Dropdown,
  DropdownList,
  Flex,
  FlexItem,
  MenuToggle,
  Stack,
  StackItem,
} from '@patternfly/react-core';

import {
  type NATGateway,
  SecurityGroups,
  Subnets,
  VirtualNetworkState,
  VirtualNetworks,
} from '@osac/types';
import {
  useDeleteResource,
  useGetResource,
  useListResource,
} from '@osac/ui-components/api/use-resource';
import {
  isDefaultNetworkingResource,
  useNatGateway,
  virtualNetworkScopeFilter,
} from '@osac/ui-components/api/v1/networking';
import { useProjectsByPath } from '@osac/ui-components/api/v1/projects';
import { DetachNatGatewayModal } from '@osac/ui-components/components/networking/DetachNatGatewayModal';
import SystemManagedBadge from '@osac/ui-components/components/networking/SystemManagedBadge';
import {
  type VirtualNetworkDeleteGuard,
  virtualNetworkDeleteGuard,
} from '@osac/ui-components/components/networking/virtual-network-delete-reason';
import VirtualNetworkOverviewCard from '@osac/ui-components/components/networking/VirtualNetworkOverviewCard';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import DeleteResourceButton from '@osac/ui-components/components/Resource/DeleteResourceButton';
import DeleteResourceModal from '@osac/ui-components/components/Resource/DeleteResourceModal';

import { useTranslation } from '../../hooks/useTranslation';

export const VirtualNetworkDetailPage = () => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const { id = '' } = useParams<{ id: string }>();
  const [isDeleteModalOpen, setIsDeleteModalOpen] = useState(false);
  const [isActionsOpen, setIsActionsOpen] = useState(false);
  const [detachTarget, setDetachTarget] = useState<NATGateway>();

  const { data: vnResponse, isLoading, error } = useGetResource(VirtualNetworks, { id });
  const vn = vnResponse?.object;
  const deleteVirtualNetwork = useDeleteResource(VirtualNetworks);
  const projectsByPath = useProjectsByPath(
    useMemo(() => [{ tenant: vn?.metadata?.tenant, path: vn?.metadata?.project }], [vn]),
  );

  // The inventory only needs the counts, so one row per list returns the total.
  const {
    data: subnetsResponse,
    isLoading: isLoadingSubnets,
    error: subnetsError,
  } = useListResource(
    Subnets,
    { filter: virtualNetworkScopeFilter(id), limit: 1 },
    { enabled: Boolean(id) },
  );
  const subnetCount = subnetsResponse?.total ?? 0;

  const {
    data: securityGroupsResponse,
    isLoading: isLoadingSecurityGroups,
    error: securityGroupsError,
  } = useListResource(
    SecurityGroups,
    { filter: virtualNetworkScopeFilter(id), limit: 1 },
    { enabled: Boolean(id) },
  );
  const securityGroupCount = securityGroupsResponse?.total ?? 0;

  const {
    natGateway,
    natAddress,
    isLoading: isLoadingNatGateway,
    error: natGatewayError,
  } = useNatGateway(id);

  const vnName = vn?.metadata?.name ?? id;
  const isFailed = vn?.status?.state === VirtualNetworkState.FAILED;
  const isDefault = isDefaultNetworkingResource(vn);
  const deleteGuard: VirtualNetworkDeleteGuard = vn
    ? virtualNetworkDeleteGuard(t, vn, {
        subnetCount,
        securityGroupCount,
        hasNatGateway: Boolean(natGateway),
      })
    : { canDelete: false };

  return (
    <>
      <ListPage
        title={
          <Flex
            alignItems={{ default: 'alignItemsCenter' }}
            spaceItems={{ default: 'spaceItemsSm' }}
          >
            <FlexItem>{vnName}</FlexItem>
            {isDefault ? (
              <FlexItem>
                <SystemManagedBadge />
              </FlexItem>
            ) : null}
          </Flex>
        }
        description={t('View the virtual network configuration and related resources.')}
        actions={
          <Dropdown
            isOpen={isActionsOpen}
            onOpenChange={setIsActionsOpen}
            toggle={(ref) => (
              <MenuToggle
                ref={ref}
                variant="secondary"
                onClick={() => setIsActionsOpen((open) => !open)}
                isExpanded={isActionsOpen}
              >
                {t('Actions')}
              </MenuToggle>
            )}
            popperProps={{ position: 'right' }}
          >
            <DropdownList>
              <DeleteResourceButton
                isDropdown
                canDelete={deleteGuard.canDelete}
                disabledReason={deleteGuard.disabledReason}
                onClick={() => {
                  if (!deleteGuard.canDelete) {
                    return;
                  }
                  setIsDeleteModalOpen(true);
                  setIsActionsOpen(false);
                }}
              />
            </DropdownList>
          </Dropdown>
        }
        breadcrumb={
          <Breadcrumb>
            <BreadcrumbItem>
              <Button
                variant="link"
                isInline
                onClick={() => navigate('/networking/virtual-networks')}
              >
                {t('Virtual networks')}
              </Button>
            </BreadcrumbItem>
            <BreadcrumbItem isActive>{vnName}</BreadcrumbItem>
          </Breadcrumb>
        }
      >
        <ListPageBody isLoading={isLoading} error={error}>
          <Stack hasGutter>
            {isFailed && vn?.status?.message && (
              <StackItem>
                <Alert variant="danger" title={t('Provisioning failed')} isInline>
                  {vn.status.message}
                </Alert>
              </StackItem>
            )}

            {isDefault ? (
              <StackItem>
                <Alert variant="info" isInline title={t('Tenant default network')}>
                  {t('This virtual network is automatically created and managed by the system.')}
                </Alert>
              </StackItem>
            ) : null}

            {vn ? (
              <StackItem>
                <VirtualNetworkOverviewCard
                  virtualNetwork={vn}
                  projectsByPath={projectsByPath}
                  subnetCount={subnetCount}
                  subnetsLoading={isLoadingSubnets}
                  subnetsError={subnetsError}
                  securityGroupCount={securityGroupCount}
                  securityGroupsLoading={isLoadingSecurityGroups}
                  securityGroupsError={securityGroupsError}
                  natGateway={natGateway}
                  natAddress={natAddress}
                  natGatewayLoading={isLoadingNatGateway}
                  natGatewayError={natGatewayError}
                  onAttachNatGateway={() =>
                    navigate(`/networking/virtual-networks/${id}/nat-gateway/attach`)
                  }
                  onDetachNatGateway={setDetachTarget}
                />
              </StackItem>
            ) : null}
          </Stack>
        </ListPageBody>
      </ListPage>

      {detachTarget && (
        <DetachNatGatewayModal
          natGateway={detachTarget}
          onClose={() => setDetachTarget(undefined)}
        />
      )}

      {isDeleteModalOpen && deleteGuard.canDelete && (
        <DeleteResourceModal
          resourceName={vnName}
          label={t(
            'This will permanently delete the virtual network. This action cannot be undone. Remove all dependent resources first.',
          )}
          errorLabel={t('Failed to delete virtual network')}
          onClose={() => setIsDeleteModalOpen(false)}
          onSuccess={() => navigate('/networking/virtual-networks')}
          mutation={deleteVirtualNetwork}
          variables={{ id }}
        />
      )}
    </>
  );
};
