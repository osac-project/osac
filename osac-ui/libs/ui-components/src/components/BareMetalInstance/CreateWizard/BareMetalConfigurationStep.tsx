import { useEffect } from 'react';
import { Alert, Stack, StackItem } from '@patternfly/react-core';
import { useFormikContext } from 'formik';

import { getErrorMessage } from '@osac/ui-components/utils/error';

import {
  BM_DISK_IMAGE_FORM_PATH,
  BM_INSTANCE_TYPE_FORM_PATH,
  type BareMetalInstanceWizardValues,
} from './fields';
import { secureBootIntentionOptions } from '../secureBoot';
import BareMetalInstanceTypeField from './fields/BareMetalInstanceTypeField';
import { useHydrateBareMetalCpuArchitectureFields } from './useHydrateBareMetalCpuArchitectureFields';
import { useTranslation } from '../../../hooks/useTranslation';
import OsacForm from '../../Form/OsacForm';
import { SelectField } from '../../Form/SelectField';
import DiskImageField from '../../ProvisioningWizard/fields/DiskImageField';
import ProvisioningField from '../../ProvisioningWizard/fields/ProvisioningField';

const BareMetalConfigurationStep = () => {
  const { t } = useTranslation();
  const { values, setFieldValue } = useFormikContext<BareMetalInstanceWizardValues>();

  const { isLoading, error } = useHydrateBareMetalCpuArchitectureFields();

  useEffect(() => {
    if (!values.spec.instanceType.value.id) {
      void setFieldValue('instanceTypeArchitecture', '', false);
    }
  }, [setFieldValue, values.spec.instanceType.value.id]);

  useEffect(() => {
    if (!values.spec.diskImage.value.id) {
      void setFieldValue('diskImageArchitectures', [], false);
    }
  }, [setFieldValue, values.spec.diskImage.value.id]);

  return (
    <Stack hasGutter>
      {error ? (
        <StackItem>
          <Alert variant="danger" isInline title={t('Could not load configuration details')}>
            {getErrorMessage(error)}
          </Alert>
        </StackItem>
      ) : null}
      <StackItem>
        <OsacForm>
          <ProvisioningField name={BM_INSTANCE_TYPE_FORM_PATH}>
            {({ valueName, isDisabled }) => (
              <BareMetalInstanceTypeField
                name={valueName}
                isDisabled={isDisabled || isLoading}
                onSelectInstanceType={(instanceType) => {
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
                isDisabled={isDisabled || isLoading}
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
          <SelectField
            name="spec.secureBoot"
            label={t('Secure Boot')}
            fieldId="baremetal-instance-secure-boot"
            options={secureBootIntentionOptions(t)}
            isRequired
            helperText={t(
              'Choose how Fulfillment should handle UEFI Secure Boot for this instance.',
            )}
          />
        </OsacForm>
      </StackItem>
    </Stack>
  );
};

export default BareMetalConfigurationStep;
