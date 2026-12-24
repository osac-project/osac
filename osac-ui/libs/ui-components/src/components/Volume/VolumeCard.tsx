import {
  CardBody,
  CardFooter,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
} from '@patternfly/react-core';
import VolumeIcon from '@patternfly/react-icons/dist/esm/icons/volume-icon';

import type { Volume } from '@osac/types';
import ListPageCard from '@osac/ui-components/components/Page/ListPageCard';
import OsacCardFooterRow from '@osac/ui-components/components/Primitives/OsacCardFooterRow';
import ResourceNameField from '@osac/ui-components/components/Resource/ResourceNameField';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { VolumeAccessModeLabel } from './VolumeAccessModeLabel';
import VolumeActionsMenu from './VolumeActionsMenu';
import VolumeOwnerDetails from './VolumeOwnerDetails';
import { VolumeStatusLabel } from './VolumeStatusLabel';
import { formatSizeGib } from '../../utils/detailFormatters';
import { Timestamp } from '../Primitives/Timestamp';

interface VolumeCardProps {
  volume: Volume;
}

const VolumeCard = ({ volume }: VolumeCardProps) => {
  const { t } = useTranslation();

  return (
    <ListPageCard
      title={<ResourceNameField resource={volume} detailsUrl={`/storage/volumes/${volume.id}`} />}
      icon={<VolumeIcon />}
      actionMenu={<VolumeActionsMenu volume={volume} />}
      statusLabel={<VolumeStatusLabel state={volume.status?.state} />}
    >
      <CardBody>
        <DescriptionList isCompact isHorizontal>
          <DescriptionListGroup>
            <DescriptionListTerm>{t('Project')}</DescriptionListTerm>
            <DescriptionListDescription>
              {volume.metadata?.project || t('Default')}
            </DescriptionListDescription>
          </DescriptionListGroup>
          <VolumeOwnerDetails owner={volume.spec?.owner} />
          <DescriptionListGroup>
            <DescriptionListTerm>{t('Storage Tier')}</DescriptionListTerm>
            <DescriptionListDescription>
              {volume.spec?.storageTier ?? '—'}
            </DescriptionListDescription>
          </DescriptionListGroup>
          <DescriptionListGroup>
            <DescriptionListTerm>{t('Size')}</DescriptionListTerm>
            <DescriptionListDescription>
              {formatSizeGib(volume.spec?.sizeGib)}
            </DescriptionListDescription>
          </DescriptionListGroup>
          <DescriptionListGroup>
            <DescriptionListTerm>{t('Access Mode')}</DescriptionListTerm>
            <DescriptionListDescription>
              <VolumeAccessModeLabel accessMode={volume.spec?.accessMode} />
            </DescriptionListDescription>
          </DescriptionListGroup>
        </DescriptionList>
      </CardBody>
      <CardFooter>
        <OsacCardFooterRow
          term={t('Created')}
          description={<Timestamp value={volume.metadata?.creationTimestamp} />}
        />
      </CardFooter>
    </ListPageCard>
  );
};

export default VolumeCard;
