import { useFormikContext } from 'formik';

import { VirtualNetworks } from '@osac/types';

import type { ProvisioningFieldControlProps } from './provisioningFieldValue';
import { useTranslation } from '../../../hooks/useTranslation';
import { ResourceSelectField } from '../../Form/ResourceSelectField';
import { emptyResourceSelectValue } from '../../Form/resourceSelectValue';
import { virtualNetworkReadyListFilterForProject } from '../../networking/networking';

interface VirtualNetworkFieldProps extends ProvisioningFieldControlProps {
  subnetName: string;
  securityGroupsName: string;
  project: string;
  isRequired?: boolean;
  onCreate?: () => void;
}

const VirtualNetworkField = ({
  name,
  subnetName,
  securityGroupsName,
  project,
  isRequired = false,
  onCreate,
  isDisabled = false,
}: VirtualNetworkFieldProps) => {
  const { t } = useTranslation();
  const { setFieldValue } = useFormikContext();

  return (
    <ResourceSelectField
      name={name}
      label={t('Virtual network')}
      fieldId={name}
      service={VirtualNetworks}
      request={{ filter: virtualNetworkReadyListFilterForProject(project) }}
      autoSelectSingleOption
      isClearable={false}
      isRequired={isRequired}
      createOption={
        onCreate ? { label: t('Create virtual network'), onSelect: onCreate } : undefined
      }
      isDisabled={isDisabled}
      placeholder={t('Select virtual network')}
      loadErrorTitle={t('Could not load virtual networks')}
      onSelectResource={async () => {
        await setFieldValue(subnetName, emptyResourceSelectValue(), false);
        await setFieldValue(securityGroupsName, [], false);
      }}
    />
  );
};

export default VirtualNetworkField;
