import { useEffect, useRef } from 'react';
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
  const { setFieldValue, setFieldTouched } = useFormikContext();
  const previousProjectRef = useRef(project);

  // The offered networks are project-scoped, so a project change invalidates
  // the scope of the whole attachment chain. Clear the network and subnet
  // and reset the chain's touched state, so the required errors surface only
  // on the next navigation attempt. The security-group selection follows the
  // network scope through its own hook; the auto-selects re-fill each field
  // for the newly scoped lists.
  useEffect(() => {
    if (previousProjectRef.current !== project) {
      previousProjectRef.current = project;
      void setFieldValue(name, emptyResourceSelectValue(), false);
      void setFieldValue(subnetName, emptyResourceSelectValue(), false);
      void setFieldTouched(name, false, false);
      void setFieldTouched(subnetName, false, false);
      void setFieldTouched(securityGroupsName, false, false);
    }
  }, [name, project, securityGroupsName, setFieldTouched, setFieldValue, subnetName]);

  return (
    <ResourceSelectField
      name={name}
      label={t('Virtual network')}
      fieldId={name}
      service={VirtualNetworks}
      request={{ filter: virtualNetworkReadyListFilterForProject(project) }}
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
      }}
    />
  );
};

export default VirtualNetworkField;
