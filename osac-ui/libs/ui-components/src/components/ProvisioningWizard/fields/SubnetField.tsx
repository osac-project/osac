import { useField } from 'formik';

import { type Subnet, Subnets } from '@osac/types';

import type { ProvisioningFieldControlProps } from './provisioningFieldValue';
import { useTranslation } from '../../../hooks/useTranslation';
import { type ResourceListItem, ResourceSelectField } from '../../Form/ResourceSelectField';
import type { ResourceSelectValue } from '../../Form/resourceSelectValue';
import { virtualNetworkFilterForSubnetList } from '../../networking/networking';

interface SubnetFieldProps extends ProvisioningFieldControlProps {
  virtualNetworkName: string;
  isRequired?: boolean;
}

const getSubnetCidr = (item: ResourceListItem): string | undefined =>
  (item as Subnet).spec?.ipv4Cidr;

const SubnetField = ({
  name,
  virtualNetworkName,
  isRequired = false,
  isDisabled = false,
}: SubnetFieldProps) => {
  const { t } = useTranslation();
  const [virtualNetwork] = useField<ResourceSelectValue>(virtualNetworkName);
  const virtualNetworkId = virtualNetwork.value?.id ?? '';

  return (
    <ResourceSelectField
      name={name}
      label={t('Subnet')}
      fieldId={name}
      service={Subnets}
      request={
        virtualNetworkId ? { filter: virtualNetworkFilterForSubnetList(virtualNetworkId) } : {}
      }
      isDisabled={isDisabled || !virtualNetworkId}
      autoSelectSingleOption
      isClearable={false}
      isRequired={isRequired}
      getOptionDescription={getSubnetCidr}
      placeholder={t('Select subnet')}
      emptyTitle={t('No ready subnets')}
      emptyDescription={t(
        'Create a subnet in the selected virtual network first, then return to this step.',
      )}
      loadErrorTitle={t('Could not load subnets')}
    />
  );
};

export default SubnetField;
