import { useFormikContext } from 'formik';

import { VirtualNetworks } from '@osac/types';

import type { ProvisioningFieldControlProps } from './provisioningFieldValue';
import { useTranslation } from '../../../hooks/useTranslation';
import { ResourceSelectField } from '../../Form/ResourceSelectField';
import { emptyResourceSelectValue } from '../../Form/resourceSelectValue';
import { VIRTUAL_NETWORK_READY_LIST_FILTER } from '../../networking/networking';

interface VirtualNetworkFieldProps extends ProvisioningFieldControlProps {
  subnetName: string;
  securityGroupsName: string;
  isRequired?: boolean;
  onCreate?: () => void;
}

const VirtualNetworkField = ({
  name,
  subnetName,
  securityGroupsName,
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
      request={{ filter: VIRTUAL_NETWORK_READY_LIST_FILTER }}
      autoSelectSingleOption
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
