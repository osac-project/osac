import { useEffect, useMemo } from 'react';
import { useFormikContext } from 'formik';

import {
  type Architecture,
  BareMetalInstanceTemplates,
  BareMetalInstanceTypes,
  DiskImages,
} from '@osac/types';
import { useGetResource } from '@osac/ui-components/api/use-resource';

import type { BareMetalCatalogItemValues } from './values';

const EMPTY_DISK_IMAGE_ARCHITECTURES: Architecture[] = [];

const architecturesEqual = (left: Architecture[], right: Architecture[]): boolean =>
  left.length === right.length && left.every((value, index) => value === right[index]);

/**
 * Fetches the effective BareMetalInstanceType and selected DiskImage, then copies
 * their architecture fields into Formik so Yup can validate the pair on Next.
 * UI-only; not sent on create/update.
 */
export const useLoadCatalogTypeAndDiskImageArchitectures = () => {
  const { values, setFieldValue } = useFormikContext<BareMetalCatalogItemValues>();

  const instanceTypeId = values.instanceType.value.id;
  const templateId = values.template.id;
  const diskImageId = values.diskImage.value.id;

  const { data: templateResponse } = useGetResource(
    BareMetalInstanceTemplates,
    { id: templateId },
    { enabled: Boolean(templateId) && !instanceTypeId },
  );
  const effectiveTypeId = instanceTypeId || templateResponse?.object?.instanceType?.id;
  const { data: typeResponse } = useGetResource(
    BareMetalInstanceTypes,
    { id: effectiveTypeId },
    { enabled: Boolean(effectiveTypeId) },
  );
  const { data: imageResponse } = useGetResource(
    DiskImages,
    { id: diskImageId },
    { enabled: Boolean(diskImageId) },
  );

  const instanceTypeArchitecture = typeResponse?.object?.spec?.hardware?.cpu?.architecture ?? '';
  const diskImageArchitectures = useMemo(
    () => imageResponse?.object?.spec?.architecture ?? EMPTY_DISK_IMAGE_ARCHITECTURES,
    [imageResponse?.object?.spec?.architecture],
  );

  useEffect(() => {
    if (values.instanceTypeArchitecture !== instanceTypeArchitecture) {
      void setFieldValue('instanceTypeArchitecture', instanceTypeArchitecture, false);
    }
    if (!architecturesEqual(values.diskImageArchitectures, diskImageArchitectures)) {
      void setFieldValue('diskImageArchitectures', diskImageArchitectures, false);
    }
  }, [
    diskImageArchitectures,
    instanceTypeArchitecture,
    setFieldValue,
    values.diskImageArchitectures,
    values.instanceTypeArchitecture,
  ]);
};
