import { type ComponentProps, useEffect } from 'react';
import { Alert, Button } from '@patternfly/react-core';
import { useFormikContext } from 'formik';

import { DiskImages, GuestOSFamily } from '@osac/types';
import { useGetResource } from '@osac/ui-components/api/use-resource';
import { OSACWizardFooter } from '@osac/ui-components/components/Wizard/OSACWizardFooter';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import type { ComputeInstanceWizardValues } from './fields';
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
      // Image hydration must not clear catalog-provided user data. An image with
      // no family is resolved as UNSPECIFIED, independently of loading state.
      void setFieldValue('spec.guestOsFamily', family, false);
    }
  }, [currentFamily, family, image, isSuccess, setFieldValue]);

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
