import { useEffect, useState } from 'react';
import type { FormikProps } from 'formik';

import { DiskImages, GuestOSFamily, type Secret, Secrets } from '@osac/types';
import { cel } from '@osac/ui-components/api/cel';
import { useGetResource, useListResource } from '@osac/ui-components/api/use-resource';
import { wizardPreloadQueryOptions } from '@osac/ui-components/components/ProvisioningWizard/wizardPreloadQueryOptions';
import { useSession } from '@osac/ui-components/hooks/use-session';

import {
  type ComputeInstanceWizardValues,
  VM_USER_DATA_FORM_PATH,
  getVmUserDataSecretType,
} from './fields';

const accessQueryOptions = {
  ...wizardPreloadQueryOptions,
  staleTime: 0,
  refetchOnMount: 'always',
} as const;

export const useVmImageMetadata = ({
  values,
  setFieldValue,
}: Pick<FormikProps<ComputeInstanceWizardValues>, 'values' | 'setFieldValue'>) => {
  const { tenantId } = useSession();
  const [isSecretCleared, setIsSecretCleared] = useState(false);
  const diskImageId = values.spec.diskImage.value.id;
  const imageLookup = useGetResource(
    DiskImages,
    { id: diskImageId },
    {
      ...accessQueryOptions,
      enabled: Boolean(diskImageId),
    },
  );
  const image = imageLookup.data?.object;
  const isImageResolved =
    imageLookup.isSuccess && imageLookup.fetchStatus === 'idle' && Boolean(image);
  const family = image?.spec?.guestOsFamily ?? GuestOSFamily.GUEST_OS_FAMILY_UNSPECIFIED;
  const userData = values.spec.userData;
  const secretName = userData.value.secret;
  const shouldCheckSecret =
    Boolean(diskImageId) &&
    !userData.locked &&
    userData.value.source === 'secret' &&
    Boolean(secretName);
  const secretLookup = useListResource(
    Secrets,
    {
      filter: cel<Secret>((filter) =>
        filter.and(
          filter.field('metadata.tenant').equals(tenantId),
          filter.field('metadata.project').equals(values.metadata.project),
          filter.field('metadata.name').equals(secretName),
        ),
      ),
    },
    { ...accessQueryOptions, enabled: shouldCheckSecret },
  );
  // List queries retain previous data while their filter changes. Only the
  // current reference's response may determine compatibility.
  const isSecretResolved =
    secretLookup.isSuccess &&
    secretLookup.fetchStatus === 'idle' &&
    !secretLookup.isPlaceholderData;
  const secret = secretLookup.data?.items.find((item) => item.metadata?.name === secretName);
  const isIncompatibleSecret =
    isImageResolved &&
    shouldCheckSecret &&
    isSecretResolved &&
    Boolean(secret) &&
    secret?.type !== getVmUserDataSecretType(family);

  useEffect(() => {
    if (isIncompatibleSecret) {
      setIsSecretCleared(true);
      void setFieldValue(`${VM_USER_DATA_FORM_PATH}.value.secret`, '', false);
    } else if (secretName || userData.value.source !== 'secret') {
      setIsSecretCleared(false);
    }
  }, [isIncompatibleSecret, secretName, userData.value.source, setFieldValue]);

  return {
    family,
    isSecretCleared,
    secretError: shouldCheckSecret ? secretLookup.error : null,
    isCheckingSecret:
      imageLookup.fetchStatus !== 'idle' ||
      (shouldCheckSecret && secretLookup.fetchStatus !== 'idle'),
    isSecretDisabled:
      !isImageResolved ||
      (shouldCheckSecret && secretLookup.fetchStatus !== 'idle') ||
      isIncompatibleSecret,
    error: imageLookup.error,
    refetchImage: imageLookup.refetch,
  };
};
