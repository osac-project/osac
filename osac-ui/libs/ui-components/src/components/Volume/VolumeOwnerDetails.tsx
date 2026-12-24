import {
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
} from '@patternfly/react-core';

import type { VolumeSpec } from '@osac/types';

import VolumeOwnerValue from './VolumeOwnerValue';
import { useTranslation } from '../../hooks/useTranslation';

interface VolumeOwnerDetailsProps {
  owner?: VolumeSpec['owner'];
}

const VolumeOwnerDetails = ({ owner }: VolumeOwnerDetailsProps) => {
  const { t } = useTranslation();

  if (owner?.case === undefined) {
    return null;
  }

  return (
    <DescriptionListGroup>
      <DescriptionListTerm>{t('Owner')}</DescriptionListTerm>
      <DescriptionListDescription>
        <VolumeOwnerValue owner={owner} />
      </DescriptionListDescription>
    </DescriptionListGroup>
  );
};

export default VolumeOwnerDetails;
