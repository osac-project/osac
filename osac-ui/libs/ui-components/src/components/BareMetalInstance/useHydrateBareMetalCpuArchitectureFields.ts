import { useEffect } from 'react';
import type { FormikHelpers } from 'formik';

import { type Architecture, BareMetalInstanceTypes, DiskImages } from '@osac/types';
import { useGetResource } from '@osac/ui-components/api/use-resource';

/**
 * Fills UI-only `instanceTypeArchitecture` and `diskImageArchitectures` when the form
 * already has instance type / disk image refs (catalog item, edit, or locked policy)
 * but architecture was not set by initial values or `onSelectResource`.
 */
export const useHydrateBareMetalCpuArchitectureFields = ({
  instanceTypeId = '',
  diskImageId,
  instanceTypeArchitecture,
  diskImageArchitectures,
  setFieldValue,
}: {
  instanceTypeId?: string;
  diskImageId: string;
  instanceTypeArchitecture: string;
  diskImageArchitectures: Architecture[];
  setFieldValue: FormikHelpers<{
    instanceTypeArchitecture: string;
    diskImageArchitectures: Architecture[];
  }>['setFieldValue'];
}) => {
  const needsInstanceTypeArchitecture = Boolean(instanceTypeId) && !instanceTypeArchitecture;
  const needsDiskImageArchitectures = Boolean(diskImageId) && diskImageArchitectures.length === 0;

  const { data: instanceTypeByIdResponse } = useGetResource(
    BareMetalInstanceTypes,
    { id: instanceTypeId },
    { enabled: needsInstanceTypeArchitecture },
  );
  const { data: diskImageResponse } = useGetResource(
    DiskImages,
    { id: diskImageId },
    { enabled: needsDiskImageArchitectures },
  );

  useEffect(() => {
    if (needsInstanceTypeArchitecture) {
      const architecture = instanceTypeByIdResponse?.object?.spec?.hardware?.cpu?.architecture;
      if (architecture) {
        void setFieldValue('instanceTypeArchitecture', architecture, false);
      }
    }
  }, [
    instanceTypeByIdResponse?.object?.spec?.hardware?.cpu?.architecture,
    needsInstanceTypeArchitecture,
    setFieldValue,
  ]);

  useEffect(() => {
    if (needsDiskImageArchitectures) {
      const architectures = diskImageResponse?.object?.spec?.architecture ?? [];
      if (architectures.length > 0) {
        void setFieldValue('diskImageArchitectures', architectures, false);
      }
    }
  }, [diskImageResponse?.object?.spec?.architecture, needsDiskImageArchitectures, setFieldValue]);
};
