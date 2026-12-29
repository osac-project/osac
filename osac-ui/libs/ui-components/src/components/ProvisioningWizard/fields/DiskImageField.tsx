import { useEffect } from 'react';
import { Alert, Button, Stack, StackItem } from '@patternfly/react-core';
import { useField, useFormikContext } from 'formik';

import { type DiskImage, DiskImages, GuestOSFamily } from '@osac/types';
import { useGetResource } from '@osac/ui-components/api/use-resource';
import { DISK_IMAGE_NON_OBSOLETE_FILTER } from '@osac/ui-components/components/DiskImage/disk-image';
import { diskImageArchitectureMismatchReason } from '@osac/ui-components/components/DiskImage/utils';
import { ResourceSelectField } from '@osac/ui-components/components/Form/ResourceSelectField';

import GuestOsFamilyField from './GuestOsFamilyField';
import ProvisioningFieldGroup from './ProvisioningFieldGroup';
import type { ProvisioningFieldControlProps } from './provisioningFieldValue';
import { cel } from '../../../api/cel';
import { useTranslation } from '../../../hooks/useTranslation';
import { getErrorMessage } from '../../../utils/error';
import { type ResourceSelectValue, emptyResourceSelectValue } from '../../Form/resourceSelectValue';

interface DiskImageFieldProps extends ProvisioningFieldControlProps {
  fieldId?: string;
  guestOsFamilyName: string;
  /** Called when switching between specified families, never on the first selection. */
  onGuestOsFamilyChange?: (previous: GuestOSFamily, next: GuestOSFamily) => void;
  autoSelectSingleOption?: boolean;
  /** When set, incompatible images stay listed but disabled with an architecture reason. */
  instanceTypeCpuArchitecture?: string;
  /** Called when the user selects a disk image from the list (not on clear). */
  onSelectDiskImage?: (diskImage: DiskImage | undefined) => void | Promise<void>;
}

const DiskImageField = ({
  name,
  fieldId = 'disk-image',
  guestOsFamilyName,
  onGuestOsFamilyChange,
  isDisabled = false,
  isRequired = true,
  labelInfo,
  autoSelectSingleOption = true,
  instanceTypeCpuArchitecture,
  onSelectDiskImage,
}: DiskImageFieldProps) => {
  const { t } = useTranslation();
  const [diskImageField] = useField<ResourceSelectValue>(name);
  const [guestOsFamilyField] = useField<GuestOSFamily | undefined>(guestOsFamilyName);
  const { setFieldValue } = useFormikContext();
  const diskImageId = diskImageField.value?.id;
  const {
    data: initialDiskImageResponse,
    isLoading: isInitialDiskImageLoading,
    error: initialDiskImageError,
    refetch: refetchInitialDiskImage,
  } = useGetResource(
    DiskImages,
    { id: diskImageId },
    {
      enabled: Boolean(diskImageId),
    },
  );
  const initialDiskImage = initialDiskImageResponse?.object;
  const rawGuestOsFamily = guestOsFamilyField.value;
  const guestOsFamily = guestOsFamilyField.value ?? GuestOSFamily.GUEST_OS_FAMILY_UNSPECIFIED;
  const guestOsFamilyLabel =
    {
      [GuestOSFamily.GUEST_OS_FAMILY_LINUX]: t('Linux'),
      [GuestOSFamily.GUEST_OS_FAMILY_WINDOWS]: t('Microsoft Windows'),
      [GuestOSFamily.GUEST_OS_FAMILY_UNSPECIFIED]: t('Unspecified'),
    }[guestOsFamily] ?? t('Unspecified');

  useEffect(() => {
    if (
      rawGuestOsFamily !== undefined ||
      !diskImageId ||
      isInitialDiskImageLoading ||
      initialDiskImageError
    ) {
      return;
    }

    const initialGuestOsFamily = initialDiskImage?.spec?.guestOsFamily;
    if (
      initialGuestOsFamily === undefined ||
      initialGuestOsFamily === GuestOSFamily.GUEST_OS_FAMILY_UNSPECIFIED
    ) {
      return;
    }

    void setFieldValue(guestOsFamilyName, initialGuestOsFamily);
  }, [
    diskImageId,
    guestOsFamilyName,
    initialDiskImage,
    initialDiskImageError,
    isInitialDiskImageLoading,
    rawGuestOsFamily,
    setFieldValue,
  ]);

  const diskImageFilter = cel<DiskImage>((filter) =>
    filter.and(
      DISK_IMAGE_NON_OBSOLETE_FILTER,
      guestOsFamily === GuestOSFamily.GUEST_OS_FAMILY_UNSPECIFIED
        ? undefined
        : filter.field('spec.guestOsFamily').equals(guestOsFamily),
    ),
  );

  const handleGuestOsFamilySelect = (selectedGuestOsFamily: GuestOSFamily) => {
    if (guestOsFamily !== selectedGuestOsFamily) {
      void setFieldValue(name, emptyResourceSelectValue(), false);
      if (
        guestOsFamily !== GuestOSFamily.GUEST_OS_FAMILY_UNSPECIFIED &&
        selectedGuestOsFamily !== GuestOSFamily.GUEST_OS_FAMILY_UNSPECIFIED
      ) {
        onGuestOsFamilyChange?.(guestOsFamily, selectedGuestOsFamily);
      }
    }
  };

  const getDiskImageDisabledReason = instanceTypeCpuArchitecture
    ? (diskImage: DiskImage) =>
        diskImageArchitectureMismatchReason(
          t,
          instanceTypeCpuArchitecture,
          diskImage.spec?.architecture ?? [],
        )
    : undefined;

  return (
    <ProvisioningFieldGroup
      title={t('Disk image')}
      titleId={`${fieldId}-group`}
      actions={labelInfo}
    >
      <GuestOsFamilyField
        name={guestOsFamilyName}
        isDisabled={isDisabled}
        onSelect={handleGuestOsFamilySelect}
      />
      {initialDiskImageError && diskImageId && rawGuestOsFamily === undefined ? (
        <Alert variant="danger" isInline title={t('Could not load disk images')}>
          <Stack hasGutter>
            <StackItem>{getErrorMessage(initialDiskImageError)}</StackItem>
            <StackItem>
              <Button variant="link" isInline onClick={() => void refetchInitialDiskImage()}>
                {t('Retry')}
              </Button>
            </StackItem>
          </Stack>
        </Alert>
      ) : null}
      <ResourceSelectField<DiskImage>
        // Remount so PatternFly's internally managed typeahead reflects Formik resets.
        key={diskImageField.value?.id ?? ''}
        name={name}
        label={t('Select the image reference')}
        fieldId={fieldId}
        service={DiskImages}
        request={{ filter: diskImageFilter }}
        isRequired={isRequired}
        isDisabled={isDisabled}
        autoSelectSingleOption={autoSelectSingleOption}
        placeholder={t('Select a disk image')}
        loadErrorTitle={t('Could not load disk images')}
        emptyTitle={t('No disk images available of guest OS family: {{guestOsFamily}}', {
          guestOsFamily: guestOsFamilyLabel,
        })}
        getItemDisabledReason={getDiskImageDisabledReason}
        onSelectResource={async (_value, diskImage) => {
          await onSelectDiskImage?.(diskImage);
        }}
      />
    </ProvisioningFieldGroup>
  );
};

export default DiskImageField;
