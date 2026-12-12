import { type ComponentProps, useEffect } from 'react';
import { Alert, Button } from '@patternfly/react-core';
import { useFormikContext } from 'formik';

import { DiskImages, GuestOSFamily } from '@osac/types';
import { useGetResource } from '@osac/ui-components/api/use-resource';
import { OSACWizardFooter } from '@osac/ui-components/components/Wizard/OSACWizardFooter';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import {
  type ComputeInstanceWizardValues,
  VM_USER_DATA_FORM_PATH,
  getVmUserDataSecretType,
} from './fields';
import type { VmWizardStepId } from './schemas';

type Props = ComponentProps<typeof OSACWizardFooter> & { activeStep: VmWizardStepId };

const VmCreateWizardFooter = ({ activeStep, ...props }: Props) => {
  const { t } = useTranslation();
  const { values, setFieldValue } = useFormikContext<ComputeInstanceWizardValues>();
  const diskImageId = values.spec.diskImage.value.id;
  const { data, isSuccess, error, refetch } = useGetResource(
    DiskImages,
    { id: diskImageId },
    { enabled: Boolean(diskImageId) && activeStep === 'configuration' },
  );
  const image = data?.object;
  const family = image?.spec?.guestOsFamily ?? GuestOSFamily.GUEST_OS_FAMILY_UNSPECIFIED;
  const currentFamily = values.spec.guestOsFamily;

  useEffect(() => {
    if (isSuccess && image && currentFamily !== family) {
      // An undefined family marks initial catalog hydration. Later image changes
      // must clear incompatible editable Secret references before advancing.
      if (
        currentFamily !== undefined &&
        !values.spec.userData.locked &&
        getVmUserDataSecretType(currentFamily) !== getVmUserDataSecretType(family)
      ) {
        void setFieldValue(`${VM_USER_DATA_FORM_PATH}.value.secret`, '', false);
      }
      void setFieldValue('spec.guestOsFamily', family, false);
    }
  }, [currentFamily, family, image, isSuccess, setFieldValue, values.spec.userData.locked]);

  const isResolvingImage =
    Boolean(diskImageId) && (!isSuccess || !image || currentFamily !== family);

  return (
    <>
      {/* DiskImageField already shows lookup errors before initial hydration. */}
      {activeStep === 'configuration' && error && currentFamily !== undefined ? (
        <Alert variant="danger" isInline title={t('Could not load disk images')}>
          {getErrorMessage(error)}{' '}
          <Button variant="link" isInline onClick={() => void refetch()}>
            {t('Retry')}
          </Button>
        </Alert>
      ) : null}
      <OSACWizardFooter
        {...props}
        isNextDisabled={activeStep === 'configuration' && isResolvingImage}
      />
    </>
  );
};

export default VmCreateWizardFooter;
