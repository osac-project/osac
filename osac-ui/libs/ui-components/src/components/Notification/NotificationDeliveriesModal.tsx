import {
  Content,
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
  type NotificationSubscription,
  NotificationSubscriptionDeliveries,
  NotificationSubscriptionDeliveryState,
} from '@osac/types';
import { useListResource } from '@osac/ui-components/api/use-resource';
import {
  NEWEST_FIRST_ORDER,
  subscriptionDeliveriesFilter,
} from '@osac/ui-components/components/Notification/notifications';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import { Timestamp } from '@osac/ui-components/components/Primitives/Timestamp';
import TruncatedText from '@osac/ui-components/components/Primitives/TruncatedText';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

const DELIVERY_LIMIT = 20;

const deliveryStateLabel = (
  state: NotificationSubscriptionDeliveryState | undefined,
  t: TFunction,
): { label: string; color: 'blue' | 'grey' | 'green' | 'red' } => {
  const labels: Record<
    NotificationSubscriptionDeliveryState,
    { label: string; color: 'blue' | 'grey' | 'green' | 'red' }
  > = {
    [NotificationSubscriptionDeliveryState.UNSPECIFIED]: { label: t('Unspecified'), color: 'grey' },
    [NotificationSubscriptionDeliveryState.PENDING]: { label: t('Pending'), color: 'blue' },
    [NotificationSubscriptionDeliveryState.RETAINED]: { label: t('Retained'), color: 'grey' },
    [NotificationSubscriptionDeliveryState.DELIVERED]: { label: t('Delivered'), color: 'green' },
    [NotificationSubscriptionDeliveryState.FAILED]: { label: t('Failed'), color: 'red' },
  };
  return labels[state ?? NotificationSubscriptionDeliveryState.UNSPECIFIED];
};

interface NotificationDeliveriesModalProps {
  subscription: NotificationSubscription;
  onClose: () => void;
}

const NotificationDeliveriesModal = ({
  subscription,
  onClose,
}: NotificationDeliveriesModalProps) => {
  const { t } = useTranslation();
  const name = subscription.metadata?.name ?? t('Notification rule');

  const { data, isLoading, error } = useListResource(NotificationSubscriptionDeliveries, {
    filter: subscriptionDeliveriesFilter(subscription.id),
    order: NEWEST_FIRST_ORDER,
    limit: DELIVERY_LIMIT,
    offset: 0,
  });

  const deliveries = data?.items ?? [];

  return (
    <Modal
      variant="large"
      isOpen
      onClose={onClose}
      aria-label={t('Deliveries — {{name}}', { name })}
    >
      <ModalHeader title={t('Deliveries — {{name}}', { name })} />
      <ModalBody>
        <ListPageBody isLoading={isLoading} error={error}>
          {deliveries.length === 0 ? (
            <EmptyState titleText={t('No deliveries yet.')} headingLevel="h3">
              <EmptyStateBody>
                {t('Deliveries appear when the rule matches a notification.')}
              </EmptyStateBody>
            </EmptyState>
          ) : (
            <>
              <Table aria-label={t('Deliveries for {{name}}', { name })} variant="compact" borders>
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
                          <TruncatedText content={lastError || undefined} maxCharsDisplayed={64} />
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
              {deliveries.length >= DELIVERY_LIMIT ? (
                <Content component="small" className="pf-v6-u-color-text-subtle">
                  {t('Showing the latest {{count}} deliveries.', { count: DELIVERY_LIMIT })}
                </Content>
              ) : null}
            </>
          )}
        </ListPageBody>
      </ModalBody>
    </Modal>
  );
};

export default NotificationDeliveriesModal;
