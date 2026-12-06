import { Button, Divider, Popover, Stack, StackItem, Title } from '@patternfly/react-core';
import HelpIcon from '@patternfly/react-icons/dist/esm/icons/help-icon';

import type { ComputeInstance } from '@osac/types';

import VmStorageVolumesTable, { type VmStorageEntry } from './VmStorageVolumesTable';
import { useTranslation } from '../../../hooks/useTranslation';
import { ResourceConditionsTable } from '../../Resource/ResourceConditionsTable';

import './VmStorageSection.css';

interface VmStorageSectionProps {
  vm: ComputeInstance;
}

/**
 * Builds one table entry per declared disk: the boot disk plus each additional
 * disk, keyed like the backend does ("boot", "disk-<index+1>"). Status Volume
 * references are matched onto the spec disks by key; status entries for
 * unknown keys are kept so no reported volume is hidden.
 */
const storageEntries = (vm: ComputeInstance): VmStorageEntry[] => {
  const entries = new Map<string, VmStorageEntry>();
  const addDisk = (
    diskKey: string,
    disk: { sizeGib?: number; storageTier?: { name?: string } },
  ) => {
    entries.set(diskKey, {
      diskKey,
      sizeGib: disk.sizeGib,
      storageTier: disk.storageTier?.name,
    });
  };
  if (vm.spec?.bootDisk) {
    addDisk('boot', vm.spec.bootDisk);
  }
  // TODO: Resolve this backend gap by reporting additional disks in status before
  // their Volume resources are registered, rather than reconstructing them here.
  (vm.spec?.additionalDisks?.items ?? []).forEach((disk, index) => {
    addDisk(`disk-${index + 1}`, disk);
  });
  (vm.status?.volumes ?? []).forEach((volume) => {
    const existing = entries.get(volume.diskKey);
    if (existing) {
      existing.volumeId = volume.volumeId;
    } else {
      entries.set(volume.diskKey, { diskKey: volume.diskKey, volumeId: volume.volumeId });
    }
  });
  return [...entries.values()];
};

const VmStorageSection = ({ vm }: VmStorageSectionProps) => {
  const { t } = useTranslation();
  const entries = storageEntries(vm);

  return (
    <Stack hasGutter>
      <StackItem>
        <Title headingLevel="h2" size="lg">
          {t('Storage ({{total}})', { total: entries.length })}{' '}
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
        <VmStorageVolumesTable entries={entries} />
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
