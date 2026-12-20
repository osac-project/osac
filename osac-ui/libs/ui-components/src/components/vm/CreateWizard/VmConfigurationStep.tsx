import type { ReactNode } from 'react';
import { Divider } from '@patternfly/react-core';
import { useFormikContext } from 'formik';

import { GuestOSFamily } from '@osac/types';

import { type ComputeInstanceWizardValues, VM_DISK_IMAGE_FORM_PATH } from './fields';
import ComputeInstanceTypeField from './fields/ComputeInstanceTypeField';
import OsacForm from '../../Form/OsacForm';
import DiskImageField from '../../ProvisioningWizard/fields/DiskImageField';
import ProvisioningField from '../../ProvisioningWizard/fields/ProvisioningField';

interface Props {
  imageError?: ReactNode;
}

export const VmConfigurationStep = ({ imageError }: Props) => {
  const { setFieldValue } = useFormikContext<ComputeInstanceWizardValues>();
  return (
    <OsacForm>
      {imageError}
      <ProvisioningField name={VM_DISK_IMAGE_FORM_PATH}>
        {({ valueName, isDisabled }) => (
          <DiskImageField
            name={valueName}
            guestOsFamilyName="spec.guestOsFamily"
            initializeGuestOsFamily={false}
            onSelectDiskImage={async (image) => {
              if (image) {
                await setFieldValue(
                  'spec.guestOsFamily',
                  image.spec?.guestOsFamily ?? GuestOSFamily.GUEST_OS_FAMILY_UNSPECIFIED,
                  false,
                );
              }
            }}
            isDisabled={isDisabled}
          />
        )}
      </ProvisioningField>
      <Divider />
      <ProvisioningField name="spec.instanceType">
        {({ valueName, isDisabled }) => (
          <ComputeInstanceTypeField name={valueName} isDisabled={isDisabled} />
        )}
      </ProvisioningField>
    </OsacForm>
  );
};
