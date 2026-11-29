import { Stack, StackItem } from '@patternfly/react-core';
import { useFormikContext } from 'formik';

import {
  BM_DISK_IMAGE_FORM_PATH,
  BM_INSTANCE_TYPE_FORM_PATH,
  type BareMetalInstanceWizardValues,
} from './fields';
import BareMetalInstanceTypeField from './fields/BareMetalInstanceTypeField';
import { useLoadBareMetalEffectiveTypeArchitecture } from './useLoadBareMetalEffectiveTypeArchitecture';
import OsacForm from '../../Form/OsacForm';
import DiskImageField from '../../ProvisioningWizard/fields/DiskImageField';
import ProvisioningField from '../../ProvisioningWizard/fields/ProvisioningField';

const BareMetalConfigurationStep = () => {
  const { values } = useFormikContext<BareMetalInstanceWizardValues>();
  useLoadBareMetalEffectiveTypeArchitecture();

  return (
    <Stack hasGutter>
      <StackItem>
        <OsacForm>
          <ProvisioningField name={BM_INSTANCE_TYPE_FORM_PATH}>
            {({ valueName, isDisabled }) => (
              <BareMetalInstanceTypeField name={valueName} isDisabled={isDisabled} />
            )}
          </ProvisioningField>
          <ProvisioningField name={BM_DISK_IMAGE_FORM_PATH}>
            {({ valueName, isDisabled }) => (
              <DiskImageField
                name={valueName}
                guestOsFamilyName="spec.guestOsFamily"
                isDisabled={isDisabled}
                instanceTypeCpuArchitecture={values.instanceTypeArchitecture}
              />
            )}
          </ProvisioningField>
        </OsacForm>
      </StackItem>
    </Stack>
  );
};

export default BareMetalConfigurationStep;
