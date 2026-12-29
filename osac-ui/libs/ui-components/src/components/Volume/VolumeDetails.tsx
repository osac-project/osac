import { useState } from 'react';
import { useNavigate } from 'react-router-dom';
import {
  Card,
  CardBody,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Divider,
  Flex,
  FlexItem,
  PageSection,
  Stack,
  StackItem,
} from '@patternfly/react-core';

import type { Volume } from '@osac/types';
import { VolumeState } from '@osac/types';
import DeleteResourceButton from '@osac/ui-components/components/Resource/DeleteResourceButton';

import { VOLUMES_LIST_PATH } from './values';
import { VolumeAccessModeLabel } from './VolumeAccessModeLabel';
import VolumeDeleteConfirmModal from './VolumeDeleteConfirmModal';
import VolumeOwnerDetails from './VolumeOwnerDetails';
import { VolumeStatusLabel } from './VolumeStatusLabel';
import { useTranslation } from '../../hooks/useTranslation';
import { displayValue, formatSizeGib } from '../../utils/detailFormatters';
import { Timestamp } from '../Primitives/Timestamp';
import { ResourceDetailHeader } from '../Resource/ResourceDetailHeader';

interface VolumeDetailsProps {
  volume: Volume;
}

const VolumeDetails = ({ volume }: VolumeDetailsProps) => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const [deleteOpen, setDeleteOpen] = useState(false);

  const state = volume.status?.state;
  const canDelete = state === VolumeState.AVAILABLE || state === VolumeState.FAILED;

  return (
    <>
      {deleteOpen && (
        <VolumeDeleteConfirmModal
          volume={volume}
          onClose={() => setDeleteOpen(false)}
          onSuccess={() => navigate(VOLUMES_LIST_PATH)}
        />
      )}

      <PageSection hasBodyWrapper={false}>
        <Stack hasGutter>
          <StackItem>
            <Flex
              justifyContent={{ default: 'justifyContentSpaceBetween' }}
              alignItems={{ default: 'alignItemsFlexStart' }}
              flexWrap={{ default: 'wrap' }}
              spaceItems={{ default: 'spaceItemsMd' }}
            >
              <FlexItem>
                <ResourceDetailHeader
                  parents={[{ to: VOLUMES_LIST_PATH, label: t('Volumes') }]}
                  resourceName={volume.metadata?.name ?? volume.id}
                  titleAddon={<VolumeStatusLabel state={volume.status?.state} />}
                />
              </FlexItem>
              <FlexItem>
                <Flex spaceItems={{ default: 'spaceItemsSm' }} flexWrap={{ default: 'wrap' }}>
                  <FlexItem>
                    <DeleteResourceButton
                      canDelete={canDelete}
                      onClick={() => {
                        if (canDelete) {
                          setDeleteOpen(true);
                        }
                      }}
                    />
                  </FlexItem>
                </Flex>
              </FlexItem>
            </Flex>
          </StackItem>
          <StackItem>
            <Divider />
          </StackItem>
        </Stack>
      </PageSection>

      <PageSection hasBodyWrapper={false}>
        <Card>
          <CardBody>
            <DescriptionList isHorizontal>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Name')}</DescriptionListTerm>
                <DescriptionListDescription>
                  {displayValue(volume.metadata?.name)}
                </DescriptionListDescription>
              </DescriptionListGroup>

              <VolumeOwnerDetails owner={volume.spec?.owner} />

              <DescriptionListGroup>
                <DescriptionListTerm>{t('Storage Tier')}</DescriptionListTerm>
                <DescriptionListDescription>
                  {displayValue(volume.spec?.storageTier)}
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

              <DescriptionListGroup>
                <DescriptionListTerm>{t('Tenant')}</DescriptionListTerm>
                <DescriptionListDescription>
                  {displayValue(volume.metadata?.tenant)}
                </DescriptionListDescription>
              </DescriptionListGroup>

              <DescriptionListGroup>
                <DescriptionListTerm>{t('Created')}</DescriptionListTerm>
                <DescriptionListDescription>
                  <Timestamp value={volume.metadata?.creationTimestamp} />
                </DescriptionListDescription>
              </DescriptionListGroup>

              {volume.status?.message ? (
                <DescriptionListGroup>
                  <DescriptionListTerm>{t('Message')}</DescriptionListTerm>
                  <DescriptionListDescription>{volume.status.message}</DescriptionListDescription>
                </DescriptionListGroup>
              ) : null}
            </DescriptionList>
          </CardBody>
        </Card>
      </PageSection>
    </>
  );
};

export default VolumeDetails;
