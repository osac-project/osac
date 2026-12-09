import {
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
} from '@patternfly/react-core';

import type { VolumeSpec } from '@osac/types';

import { getVolumeOwnerDisplay } from './utils';
import { useTranslation } from '../../hooks/useTranslation';

interface VolumeOwnerDetailsProps {
  owner?: VolumeSpec['owner'];
}

const VolumeOwnerDetails = ({ owner }: VolumeOwnerDetailsProps) => {
  const { t } = useTranslation();
  const display = getVolumeOwnerDisplay(owner, t);

  if (!display) {
    return null;
  }

  return (
    <>
      <DescriptionListGroup>
        <DescriptionListTerm>{t('Owner Type')}</DescriptionListTerm>
        <DescriptionListDescription>{display.type}</DescriptionListDescription>
      </DescriptionListGroup>
      <DescriptionListGroup>
        <DescriptionListTerm>{t('Owner')}</DescriptionListTerm>
        <DescriptionListDescription>{display.name}</DescriptionListDescription>
      </DescriptionListGroup>
    </>
  );
};

export default VolumeOwnerDetails;
