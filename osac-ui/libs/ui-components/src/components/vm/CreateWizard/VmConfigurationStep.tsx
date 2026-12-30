import { Divider } from '@patternfly/react-core';
import { useFormikContext } from 'formik';

import { GuestOSFamily } from '@osac/types';

import {
  type ComputeInstanceWizardValues,
  VM_DISK_IMAGE_FORM_PATH,
  VM_USER_DATA_FORM_PATH,
} from './fields';
import ComputeInstanceTypeField from './fields/ComputeInstanceTypeField';
import OsacForm from '../../Form/OsacForm';
import DiskImageField from '../../ProvisioningWizard/fields/DiskImageField';
import ProvisioningField from '../../ProvisioningWizard/fields/ProvisioningField';

export const VmConfigurationStep = () => {
  const { values, setFieldValue } = useFormikContext<ComputeInstanceWizardValues>();

  return (
    <OsacForm>
      <ProvisioningField name={VM_DISK_IMAGE_FORM_PATH}>
        {({ valueName, isDisabled }) => (
          <DiskImageField
            name={valueName}
            guestOsFamilyName="spec.guestOsFamily"
            onGuestOsFamilyChange={(previous, next) => {
              const windows = GuestOSFamily.GUEST_OS_FAMILY_WINDOWS;
              if (!values.spec.userData.locked && (previous === windows || next === windows)) {
                void setFieldValue(
                  VM_USER_DATA_FORM_PATH,
                  {
                    locked: false,
                    skipCatalogDefault: true,
                    value: { source: 'inline', inline: '', secret: '' },
                  },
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
