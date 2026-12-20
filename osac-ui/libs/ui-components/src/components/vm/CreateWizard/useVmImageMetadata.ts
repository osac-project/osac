import { useEffect, useState } from 'react';
import type { FormikProps } from 'formik';

import { DiskImages, GuestOSFamily } from '@osac/types';
import { useGetResource } from '@osac/ui-components/api/use-resource';
import { wizardPreloadQueryOptions } from '@osac/ui-components/components/ProvisioningWizard/wizardPreloadQueryOptions';

import {
  type ComputeInstanceWizardValues,
  VM_USER_DATA_FORM_PATH,
  getVmUserDataSecretType,
} from './fields';

export const useVmImageMetadata = ({
  values,
  setFieldValue,
  previousFamily,
  onFamilyResolved,
}: Pick<FormikProps<ComputeInstanceWizardValues>, 'values' | 'setFieldValue'> & {
  previousFamily: GuestOSFamily | undefined;
  onFamilyResolved: (family: GuestOSFamily) => void;
}) => {
  const [isSecretCleared, setIsSecretCleared] = useState(false);
  const diskImageId = values.spec.diskImage.value.id;
  const imageLookup = useGetResource(
    DiskImages,
    { id: diskImageId },
    {
      ...wizardPreloadQueryOptions,
      enabled: Boolean(diskImageId),
    },
  );
  const image = imageLookup.data?.object;
  const isImageResolved =
    imageLookup.isSuccess && imageLookup.fetchStatus === 'idle' && Boolean(image);
  const family = image?.spec?.guestOsFamily ?? GuestOSFamily.GUEST_OS_FAMILY_UNSPECIFIED;
  const userData = values.spec.userData;
  const secretName = userData.value.secret;
  const shouldClearSecret =
    isImageResolved &&
    previousFamily !== undefined &&
    getVmUserDataSecretType(previousFamily) !== getVmUserDataSecretType(family) &&
    !userData.locked &&
    Boolean(secretName);

  useEffect(() => {
    if (isImageResolved && previousFamily !== family) {
      onFamilyResolved(family);
    }
    if (shouldClearSecret) {
      setIsSecretCleared(userData.value.source === 'secret');
      void setFieldValue(`${VM_USER_DATA_FORM_PATH}.value.secret`, '', false);
    } else if (previousFamily === undefined || secretName || userData.value.source !== 'secret') {
      setIsSecretCleared(false);
    }
  }, [
    isImageResolved,
    previousFamily,
    family,
    onFamilyResolved,
    shouldClearSecret,
    secretName,
    userData.value.source,
    setFieldValue,
  ]);

  return {
    family: isImageResolved ? family : (previousFamily ?? family),
    isSecretCleared,
    isCheckingImage: imageLookup.fetchStatus !== 'idle',
    isSecretDisabled: !isImageResolved || shouldClearSecret,
    error: imageLookup.error,
    refetchImage: imageLookup.refetch,
  };
};
