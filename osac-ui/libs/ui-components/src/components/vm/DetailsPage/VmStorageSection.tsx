import { Button, Divider, Popover, Stack, StackItem, Title } from '@patternfly/react-core';
import HelpIcon from '@patternfly/react-icons/dist/esm/icons/help-icon';

import type { ComputeInstance } from '@osac/types';
import { ComputeInstanceConditionType } from '@osac/types';

import VmStorageEmptyState from './VmStorageEmptyState';
import VmStorageVolumesTable from './VmStorageVolumesTable';
import { useTranslation } from '../../../hooks/useTranslation';
import { ResourceConditionsTable } from '../../Resource/ResourceConditionsTable';

interface VmStorageSectionProps {
  vm: ComputeInstance;
}

const VmStorageSection = ({ vm }: VmStorageSectionProps) => {
  const { t } = useTranslation();
  const volumes = vm.status?.volumes ?? [];
  const provisionedCondition = vm.status?.conditions?.find(
    (condition) => condition.type === ComputeInstanceConditionType.PROVISIONED,
  );

  return (
    <Stack hasGutter>
      <StackItem>
        <Title headingLevel="h2" size="lg">
          {t('Storage ({{total}})', { total: volumes.length })}{' '}
          <Popover
            aria-label={t('Storage information')}
            headerContent={t('Storage')}
            bodyContent={t(
              'Disks come from virtual machine create, including optional additional disks. You cannot add disks on this page after create. Attached disks are deleted with the virtual machine.',
            )}
            position="right"
          >
            <Button
              variant="plain"
              aria-label={t('Storage help')}
              icon={<HelpIcon aria-hidden />}
            />
          </Popover>
        </Title>
      </StackItem>
      <StackItem>
        {volumes.length > 0 ? (
          <VmStorageVolumesTable volumes={volumes} />
        ) : (
          <VmStorageEmptyState condition={provisionedCondition} />
        )}
      </StackItem>
      <StackItem>
        <Divider />
      </StackItem>
      <StackItem>
        <Title headingLevel="h3" size="md">
          {t('Conditions')}
        </Title>
      </StackItem>
      <StackItem>
        <ResourceConditionsTable
          ariaLabel={t('Virtual machine conditions')}
          conditions={vm.status?.conditions ?? []}
          conditionResourceKind="compute_instance"
        />
      </StackItem>
    </Stack>
  );
};

export default VmStorageSection;
