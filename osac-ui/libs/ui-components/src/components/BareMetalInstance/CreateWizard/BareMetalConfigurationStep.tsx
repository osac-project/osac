import { useEffect } from 'react';
import { Stack, StackItem } from '@patternfly/react-core';
import { useFormikContext } from 'formik';

import { useHydrateBareMetalCpuArchitectureFields } from '../useHydrateBareMetalCpuArchitectureFields';
import {
  BM_DISK_IMAGE_FORM_PATH,
  BM_INSTANCE_TYPE_FORM_PATH,
  type BareMetalInstanceWizardValues,
} from './fields';
import BareMetalInstanceTypeField from './fields/BareMetalInstanceTypeField';
import OsacForm from '../../Form/OsacForm';
import DiskImageField from '../../ProvisioningWizard/fields/DiskImageField';
import ProvisioningField from '../../ProvisioningWizard/fields/ProvisioningField';

const BareMetalConfigurationStep = () => {
  const { values, setFieldValue } = useFormikContext<BareMetalInstanceWizardValues>();

  useHydrateBareMetalCpuArchitectureFields({
    instanceTypeId: values.instanceTypeId,
    diskImageId: values.spec.diskImage.value.id,
    instanceTypeArchitecture: values.instanceTypeArchitecture,
    diskImageArchitectures: values.diskImageArchitectures,
    setFieldValue,
  });

  useEffect(() => {
    if (!values.spec.instanceType.value) {
      void setFieldValue('instanceTypeId', '', false);
      void setFieldValue('instanceTypeArchitecture', '', false);
    }
  }, [setFieldValue, values.spec.instanceType.value]);

  useEffect(() => {
    if (!values.spec.diskImage.value.id) {
      void setFieldValue('diskImageArchitectures', [], false);
    }
  }, [setFieldValue, values.spec.diskImage.value.id]);

  return (
    <Stack hasGutter>
      <StackItem>
        <OsacForm>
          <ProvisioningField name={BM_INSTANCE_TYPE_FORM_PATH}>
            {({ valueName, isDisabled }) => (
              <BareMetalInstanceTypeField
                name={valueName}
                isDisabled={isDisabled}
                onSelectInstanceType={(instanceType) => {
                  void setFieldValue('instanceTypeId', instanceType?.id ?? '', false);
                  void setFieldValue(
                    'instanceTypeArchitecture',
                    instanceType?.spec?.hardware?.cpu?.architecture ?? '',
                    false,
                  );
                }}
              />
            )}
          </ProvisioningField>
          <ProvisioningField name={BM_DISK_IMAGE_FORM_PATH}>
            {({ valueName, isDisabled }) => (
              <DiskImageField
                name={valueName}
                guestOsFamilyName="spec.guestOsFamily"
                isDisabled={isDisabled}
                instanceTypeCpuArchitecture={values.instanceTypeArchitecture}
                onSelectDiskImage={(diskImage) => {
                  void setFieldValue(
                    'diskImageArchitectures',
                    diskImage?.spec?.architecture ?? [],
                    false,
                  );
                }}
              />
            )}
          </ProvisioningField>
        </OsacForm>
      </StackItem>
    </Stack>
  );
};

export default BareMetalConfigurationStep;
