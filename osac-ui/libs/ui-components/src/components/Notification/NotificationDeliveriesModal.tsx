import { useMemo } from 'react';
import {
  EmptyState,
  EmptyStateBody,
  Label,
  Modal,
  ModalBody,
  ModalHeader,
} from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';
import type { TFunction } from 'i18next';

import {
  NotificationSubscriptionDeliveries,
  NotificationSubscriptionDeliveryState,
  type NotificationSubscription,
  type NotificationSubscriptionDelivery,
} from '@osac/types';
import { useListResource } from '@osac/ui-components/api/use-resource';
import { subscriptionDeliveriesFilter } from '@osac/ui-components/api/v1/notifications';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import { Timestamp } from '@osac/ui-components/components/Primitives/Timestamp';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

const DELIVERY_LIMIT = 20;

const deliveryStateLabel = (
  state: NotificationSubscriptionDeliveryState | undefined,
  t: TFunction,
) => {
  switch (state) {
    case NotificationSubscriptionDeliveryState.PENDING:
      return { label: t('Pending'), color: 'blue' as const };
    case NotificationSubscriptionDeliveryState.RETAINED:
      return { label: t('Retained'), color: 'grey' as const };
    case NotificationSubscriptionDeliveryState.DELIVERED:
      return { label: t('Delivered'), color: 'green' as const };
    case NotificationSubscriptionDeliveryState.FAILED:
      return { label: t('Failed'), color: 'red' as const };
    default:
      return { label: t('Unknown'), color: 'grey' as const };
  }
};

interface NotificationDeliveriesModalProps {
  subscription: NotificationSubscription;
  onClose: () => void;
}

const byCreationTimestampDesc = (
  a: NotificationSubscriptionDelivery,
  b: NotificationSubscriptionDelivery,
) => {
  const aSeconds = a.metadata?.creationTimestamp?.seconds ?? 0n;
  const bSeconds = b.metadata?.creationTimestamp?.seconds ?? 0n;
  if (aSeconds === bSeconds) {
    return (b.metadata?.creationTimestamp?.nanos ?? 0) - (a.metadata?.creationTimestamp?.nanos ?? 0);
  }
  return aSeconds > bSeconds ? -1 : 1;
};

const NotificationDeliveriesModal = ({
  subscription,
  onClose,
}: NotificationDeliveriesModalProps) => {
  const { t } = useTranslation();
  const name = subscription.metadata?.name ?? subscription.id;

  const { data, isLoading, error } = useListResource(NotificationSubscriptionDeliveries, {
    filter: subscriptionDeliveriesFilter(subscription.id),
    limit: DELIVERY_LIMIT,
  });

  const deliveries = useMemo(
    () => [...(data?.items ?? [])].sort(byCreationTimestampDesc),
    [data?.items],
  );

  return (
    <Modal variant="large" isOpen onClose={onClose} aria-label={t('Deliveries — {{name}}', { name })}>
      <ModalHeader title={t('Deliveries — {{name}}', { name })} />
      <ModalBody>
        <ListPageBody isLoading={isLoading} error={error}>
          {deliveries.length === 0 ? (
            <EmptyState
              titleText={t('No deliveries yet.')}
              headingLevel="h3"
              aria-label={t('No deliveries yet.')}
            >
              <EmptyStateBody>
                {t('Deliveries appear when the rule matches a notification.')}
              </EmptyStateBody>
            </EmptyState>
          ) : (
            <Table
              aria-label={t('Deliveries for {{name}}', { name })}
              variant="compact"
              borders
            >
              <Thead>
                <Tr>
                  <Th>{t('State')}</Th>
                  <Th>{t('Attempts')}</Th>
                  <Th>{t('HTTP')}</Th>
                  <Th>{t('Last error')}</Th>
                  <Th>{t('First failure')}</Th>
                  <Th>{t('Next attempt')}</Th>
                </Tr>
              </Thead>
              <Tbody>
                {deliveries.map((delivery) => {
                  const state = delivery.status?.state;
                  const { label, color } = deliveryStateLabel(state, t);
                  const lastHttpStatus = delivery.status?.lastHttpStatus ?? 0;
                  const lastError = delivery.status?.lastError ?? '';
                  return (
                    <Tr key={delivery.id}>
                      <Td dataLabel={t('State')}>
                        <Label color={color} isCompact>
                          {label}
                        </Label>
                      </Td>
                      <Td dataLabel={t('Attempts')}>{delivery.status?.attemptCount ?? 0}</Td>
                      <Td dataLabel={t('HTTP')}>{lastHttpStatus === 0 ? '—' : lastHttpStatus}</Td>
                      <Td dataLabel={t('Last error')} modifier="truncate">
                        <span title={lastError || undefined}>{lastError || '—'}</span>
                      </Td>
                      <Td dataLabel={t('First failure')}>
                        <Timestamp value={delivery.status?.firstFailureTime || undefined} />
                      </Td>
                      <Td dataLabel={t('Next attempt')}>
                        <Timestamp value={delivery.status?.nextAttemptTime || undefined} />
                      </Td>
                    </Tr>
                  );
                })}
              </Tbody>
            </Table>
          )}
        </ListPageBody>
      </ModalBody>
    </Modal>
  );
};

export default NotificationDeliveriesModal;
