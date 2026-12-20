import { type ReactNode, useEffect, useState } from 'react';
import { Alert, Button, Stack, StackItem } from '@patternfly/react-core';
import { useFormikContext } from 'formik';

import { DiskImages, GuestOSFamily, type Secret, Secrets } from '@osac/types';
import { cel } from '@osac/ui-components/api/cel';
import { useGetResource, useListResource } from '@osac/ui-components/api/use-resource';

import {
  type ComputeInstanceWizardValues,
  VM_USER_DATA_FORM_PATH,
  getVmUserDataSecretType,
} from './fields';
import { useSession } from '../../../hooks/use-session';
import { useTranslation } from '../../../hooks/useTranslation';
import { getErrorMessage } from '../../../utils/error';
import { wizardPreloadQueryOptions } from '../../ProvisioningWizard/wizardPreloadQueryOptions';

interface Props {
  initializeFamily: boolean;
  children: (state: {
    isSecretCleared: boolean;
    isCheckingSecret: boolean;
    secretError: unknown;
    imageError: ReactNode;
  }) => ReactNode;
}

const VmUserData = ({ initializeFamily, children }: Props) => {
  const { t } = useTranslation();
  const { tenantId } = useSession();
  const { values, initialValues, setFieldValue } = useFormikContext<ComputeInstanceWizardValues>();
  const { guestOsFamily: family, userData } = values.spec;
  const catalogId = values.catalogItemReference.id;
  const [isSecretCleared, setIsSecretCleared] = useState(false);
  const diskImageId = values.spec.diskImage.value.id;
  // Initialize the existing form field once. Keep this mounted so leaving
  // Configuration cannot interrupt a pending catalog-image lookup.
  const shouldInitialize =
    initializeFamily &&
    family === undefined &&
    Boolean(diskImageId) &&
    diskImageId === initialValues.spec.diskImage.value.id;
  const imageLookup = useGetResource(
    DiskImages,
    { id: diskImageId },
    {
      ...wizardPreloadQueryOptions,
      enabled: shouldInitialize,
    },
  );
  const image = imageLookup.data?.object;
  useEffect(() => {
    if (shouldInitialize && imageLookup.isSuccess && imageLookup.fetchStatus === 'idle' && image) {
      void setFieldValue(
        'spec.guestOsFamily',
        image.spec?.guestOsFamily ?? GuestOSFamily.GUEST_OS_FAMILY_UNSPECIFIED,
        false,
      );
    }
  }, [shouldInitialize, imageLookup.isSuccess, imageLookup.fetchStatus, image, setFieldValue]);

  const secretName = userData.value.secret;
  const shouldCheckSecret =
    family !== undefined &&
    userData.value.source === 'secret' &&
    !userData.locked &&
    Boolean(secretName) &&
    Boolean(tenantId);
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
      limit: 1,
    },
    { ...wizardPreloadQueryOptions, enabled: shouldCheckSecret },
  );
  const secret = secretLookup.data?.items[0];
  const isIncompatibleSecret = Boolean(
    shouldCheckSecret &&
    secretLookup.isSuccess &&
    secretLookup.fetchStatus === 'idle' &&
    !secretLookup.isPlaceholderData &&
    secret &&
    secret.type !== getVmUserDataSecretType(family),
  );
  const isCheckingSecret =
    shouldCheckSecret &&
    (secretLookup.isPending ||
      secretLookup.fetchStatus !== 'idle' ||
      secretLookup.isPlaceholderData ||
      isIncompatibleSecret);

  useEffect(() => setIsSecretCleared(false), [catalogId]);
  useEffect(() => {
    if (isIncompatibleSecret) {
      setIsSecretCleared(true);
      void setFieldValue(`${VM_USER_DATA_FORM_PATH}.value.secret`, '', false);
    } else if (secretName || userData.value.source !== 'secret') {
      setIsSecretCleared(false);
    }
  }, [isIncompatibleSecret, secretName, userData.value.source, setFieldValue]);

  const imageError =
    shouldInitialize && imageLookup.error ? (
      <Alert variant="danger" isInline title={t('Could not load disk images')}>
        <Stack hasGutter>
          <StackItem>{getErrorMessage(imageLookup.error)}</StackItem>
          <StackItem>
            <Button variant="link" isInline onClick={() => void imageLookup.refetch()}>
              {t('Retry')}
            </Button>
          </StackItem>
        </Stack>
      </Alert>
    ) : null;

  return children({
    isSecretCleared,
    isCheckingSecret,
    secretError: shouldCheckSecret ? secretLookup.error : null,
    imageError,
  });
};

export default VmUserData;
