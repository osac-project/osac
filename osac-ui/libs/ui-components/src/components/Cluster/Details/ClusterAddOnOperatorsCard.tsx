import { useEffect, useRef, useState } from 'react';
import { Content, Gallery, Stack, StackItem, Title } from '@patternfly/react-core';

import { AddOnOperatorInstallState, type AddOnOperatorStatus, type Cluster } from '@osac/types';

import ClusterAddOnOperatorStatus, { operatorStateLabel } from './ClusterAddOnOperatorStatus';
import { useTranslation } from '../../../hooks/useTranslation';

interface ClusterAddOnOperatorsCardProps {
  cluster: Cluster;
}

const NO_STATUSES: AddOnOperatorStatus[] = [];

const ClusterAddOnOperatorsCard = ({ cluster }: ClusterAddOnOperatorsCardProps) => {
  const { t } = useTranslation();
  const statuses = cluster.status?.addOnOperators ?? NO_STATUSES;
  const references = cluster.spec?.addOnOperators ?? [];
  const previous = useRef<typeof statuses>(undefined);
  const [announcement, setAnnouncement] = useState('');

  useEffect(() => {
    const changed = statuses.filter((status, index) => {
      const prior = previous.current?.[index];
      if (prior) {
        return (
          prior.name !== status.name ||
          prior.state !== status.state ||
          prior.message !== status.message
        );
      }
      return previous.current !== undefined || status.state === AddOnOperatorInstallState.FAILED;
    });
    if (changed.length > 0) {
      setAnnouncement(
        changed
          .map(
            (status) =>
              `${status.name}: ${operatorStateLabel(status.state, t)}${status.message ? `. ${status.message}` : ''}`,
          )
          .join(' '),
      );
    }
    previous.current = statuses;
  }, [statuses, t]);

  return (
    <Stack hasGutter>
      <StackItem>
        <Title headingLevel="h2" size="lg">
          {t('Add-on operators')}
        </Title>
      </StackItem>
      <StackItem>
        {statuses.length === 0 ? (
          <Content component="p">{t('No add-on operator status reported.')}</Content>
        ) : (
          <Gallery hasGutter minWidths={{ default: '320px' }}>
            {statuses.map((status, index) => {
              const matches = references.filter((reference) => reference.name === status.name);
              return (
                <ClusterAddOnOperatorStatus
                  key={`${status.name}-${index}`}
                  status={status}
                  reference={matches.length === 1 ? matches[0] : undefined}
                />
              );
            })}
          </Gallery>
        )}
        <span role="status" aria-live="polite" aria-atomic="true" className="pf-v6-u-screen-reader">
          {announcement}
        </span>
      </StackItem>
    </Stack>
  );
};

export default ClusterAddOnOperatorsCard;
