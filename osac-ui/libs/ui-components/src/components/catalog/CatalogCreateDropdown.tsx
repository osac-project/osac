import { useMemo } from 'react';
import { Stack, StackItem, Tooltip } from '@patternfly/react-core';

import {
  BareMetalInstanceCatalogItems,
  ClusterCatalogItems,
  ComputeInstanceCatalogItems,
  ServiceTier,
} from '@osac/types';
import {
  catalogCreateLabelForKind,
  enabledCatalogCreateKinds,
} from '@osac/ui-components/components/catalog/catalogItemDisplay';
import CreateDropdownButton from '@osac/ui-components/components/Primitives/CreateDropdownButton';
import { usePermissions } from '@osac/ui-components/hooks/use-permissions';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

interface CatalogCreateDropdownProps {
  enabledServices: ServiceTier[];
}

const CatalogCreateDropdown = ({ enabledServices }: CatalogCreateDropdownProps) => {
  const { t } = useTranslation();
  const bmCreatePerm = usePermissions(BareMetalInstanceCatalogItems, 'create');
  const clusterCreatePerm = usePermissions(ClusterCatalogItems, 'create');
  const vmCreatePerm = usePermissions(ComputeInstanceCatalogItems, 'create');

  const enabledKinds = useMemo(() => enabledCatalogCreateKinds(enabledServices), [enabledServices]);

  const permissionByKind = useMemo(
    () =>
      ({
        bm: bmCreatePerm,
        cluster: clusterCreatePerm,
        vm: vmCreatePerm,
      }) as const,
    [bmCreatePerm, clusterCreatePerm, vmCreatePerm],
  );

  const dropdownItems = useMemo(
    () =>
      enabledKinds
        .filter((kind) => permissionByKind[kind].allowed)
        .map((kind) => ({
          to: `/catalog/${kind}/create`,
          title: catalogCreateLabelForKind(kind, t),
        })),
    [enabledKinds, permissionByKind, t],
  );

  const isLoading = enabledKinds.some((kind) => permissionByKind[kind].isLoading);

  const permissionError = useMemo(() => {
    for (const kind of enabledKinds) {
      const error = permissionByKind[kind].error;
      if (error) {
        return error;
      }
    }
    return null;
  }, [enabledKinds, permissionByKind]);

  if (dropdownItems.length === 0 && !isLoading && !permissionError) {
    return null;
  }

  const isCreateDisabled = isLoading || dropdownItems.length === 0;

  const dropdown = (
    <CreateDropdownButton items={dropdownItems} isDisabled={isCreateDisabled}>
      {t('Create catalog item')}
    </CreateDropdownButton>
  );

  const showPermissionErrorTooltip = !!permissionError && !isLoading;

  if (!showPermissionErrorTooltip) {
    return dropdown;
  }

  return (
    <Tooltip
      content={
        <Stack>
          <StackItem>{t('Failed to check create permissions')}</StackItem>
          <StackItem>{getErrorMessage(permissionError)}</StackItem>
        </Stack>
      }
    >
      {isCreateDisabled ? <span tabIndex={0}>{dropdown}</span> : dropdown}
    </Tooltip>
  );
};

export default CatalogCreateDropdown;
