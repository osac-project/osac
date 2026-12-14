import { useEffect } from 'react';
import { Stack, StackItem, Title } from '@patternfly/react-core';
import { useFormikContext } from 'formik';

import { type BareMetalInstanceType, BareMetalInstanceTypes } from '@osac/types';

import type { BareMetalCatalogItemValues } from './values';
import { useTranslation } from '../../../hooks/useTranslation';
import CatalogField from '../../CatalogItem/CatalogField';
import CatalogFieldPolicyDescription from '../../CatalogItem/CatalogFieldPolicyDescription';
import CatalogUserDataInput from '../../CatalogItem/CatalogUserDataInput';
import OsacForm from '../../Form/OsacForm';
import { ResourceSelectField } from '../../Form/ResourceSelectField';
import DiskImageField from '../../ProvisioningWizard/fields/DiskImageField';

const BareMetalCatalogConfigurationStep = () => {
  const { t } = useTranslation();
  const { values, setFieldValue } = useFormikContext<BareMetalCatalogItemValues>();

  useEffect(() => {
    if (!values.instanceType.value.id) {
      void setFieldValue('instanceTypeArchitecture', '', false);
    }
  }, [setFieldValue, values.instanceType.value.id]);

  useEffect(() => {
    if (!values.diskImage.value.id) {
      void setFieldValue('diskImageArchitectures', [], false);
    }
  }, [setFieldValue, values.diskImage.value.id]);

  return (
    <Stack hasGutter>
      <StackItem>
        <Title headingLevel="h2" size="lg">
          {t('Configuration')}
        </Title>
      </StackItem>
      <StackItem>
        <CatalogFieldPolicyDescription
          description={t(
            'Configure the instance type, disk image, and user data for bare metal instances created from this catalog item.',
          )}
        />
      </StackItem>
      <StackItem>
        <OsacForm>
          <CatalogField name="instanceType">
            {({ valueName, isDisabled, isRequired, labelInfo }) => (
              <ResourceSelectField<BareMetalInstanceType>
                name={valueName}
                label={t('Instance type')}
                fieldId="bare-metal-catalog-instance-type"
                service={BareMetalInstanceTypes}
                isDisabled={isDisabled}
                isRequired={isRequired}
                labelInfo={labelInfo}
                autoSelectSingleOption={false}
                placeholder={t('Select an instance type')}
                loadErrorTitle={t('Could not load instance types')}
                onSelectResource={async (_value, instanceType) => {
                  await setFieldValue(
                    'instanceTypeArchitecture',
                    instanceType?.spec?.hardware?.cpu?.architecture ?? '',
                    false,
                  );
                }}
              />
            )}
          </CatalogField>
          <CatalogField name="diskImage">
            {({ valueName, isDisabled, isRequired, labelInfo }) => (
              <DiskImageField
                name={valueName}
                guestOsFamilyName="guestOsFamily"
                fieldId="bare-metal-catalog-disk-image"
                isDisabled={isDisabled}
                isRequired={isRequired}
                labelInfo={labelInfo}
                autoSelectSingleOption={false}
                instanceTypeCpuArchitecture={values.instanceTypeArchitecture}
                onSelectDiskImage={async (diskImage) => {
                  await setFieldValue(
                    'diskImageArchitectures',
                    diskImage?.spec?.architecture ?? [],
                    false,
                  );
                }}
              />
            )}
          </CatalogField>
          <CatalogField name="userData">
            {({ valueName, isDisabled, isRequired, labelInfo }) => (
              <CatalogUserDataInput
                valueName={valueName}
                isDisabled={isDisabled}
                isRequired={isRequired}
                labelInfo={labelInfo}
              />
            )}
          </CatalogField>
        </OsacForm>
      </StackItem>
    </Stack>
  );
};

export default BareMetalCatalogConfigurationStep;
