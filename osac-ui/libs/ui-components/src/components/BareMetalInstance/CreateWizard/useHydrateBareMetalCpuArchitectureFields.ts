import { useEffect, useState } from 'react';
import { useFormikContext } from 'formik';

import { BareMetalInstanceTypes, DiskImages } from '@osac/types';

import type { BareMetalInstanceWizardValues } from './fields';
import { useApiFetch } from '../../../api/api-context';

export const useHydrateBareMetalCpuArchitectureFields = () => {
  const { values, setFieldValue } = useFormikContext<BareMetalInstanceWizardValues>();

  const bmiTypeClient = useApiFetch(BareMetalInstanceTypes);
  const diskImagesClient = useApiFetch(DiskImages);
  const [isLoading, setIsLoading] = useState(false);
  const [error, setError] = useState<unknown>();

  const instanceTypeId = values.spec.instanceType.value.id;
  const diskImageId = values.spec.diskImage.value.id;
  const needsInstanceTypeArchitecture = instanceTypeId && values.instanceTypeArchitecture === '';
  const needsDiskImageArchitectures = diskImageId && values.diskImageArchitectures.length === 0;

  useEffect(() => {
    void (async () => {
      setIsLoading(true);
      setError(undefined);
      try {
        if (needsInstanceTypeArchitecture) {
          const bmiType = await bmiTypeClient.get({ id: instanceTypeId });
          await setFieldValue(
            'instanceTypeArchitecture',
            bmiType.object?.spec?.hardware?.cpu?.architecture ?? '',
          );
        }
        if (needsDiskImageArchitectures) {
          const diskImage = await diskImagesClient.get({ id: diskImageId });
          await setFieldValue('diskImageArchitectures', diskImage.object?.spec?.architecture ?? []);
        }
        setIsLoading(false);
      } catch (err) {
        setError(err);
        setIsLoading(false);
      }
    })();
  }, [
    bmiTypeClient,
    diskImageId,
    diskImagesClient,
    instanceTypeId,
    needsDiskImageArchitectures,
    needsInstanceTypeArchitecture,
    setFieldValue,
  ]);

  return { isLoading, error };
};
