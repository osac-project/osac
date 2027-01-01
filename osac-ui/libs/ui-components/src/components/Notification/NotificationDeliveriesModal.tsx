import {
  Content,
  EmptyState,
  EmptyStateBody,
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
import {
  ResourceStatusLabel,
  type StatusKind,
} from '@osac/ui-components/components/Resource/ResourceStatusLabel';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

const DELIVERY_LIMIT = 20;

const DELIVERY_STATE: Record<
  NotificationSubscriptionDeliveryState,
  { status: StatusKind; label: (t: TFunction) => string }
> = {
  [NotificationSubscriptionDeliveryState.UNSPECIFIED]: {
    status: 'unspecified',
    label: (t) => t('Unspecified'),
  },
  [NotificationSubscriptionDeliveryState.PENDING]: {
    status: 'progressing',
    label: (t) => t('Pending'),
  },
  [NotificationSubscriptionDeliveryState.RETAINED]: {
    status: 'unspecified',
    label: (t) => t('Retained'),
  },
  [NotificationSubscriptionDeliveryState.DELIVERED]: {
    status: 'ready',
    label: (t) => t('Delivered'),
  },
  [NotificationSubscriptionDeliveryState.FAILED]: { status: 'failed', label: (t) => t('Failed') },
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
  const name = subscription.metadata?.name;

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
        <ListPageBody isLoading={isLoading} error={error} mode="inline">
          {deliveries.length === 0 ? (
            <EmptyState titleText={t('No deliveries yet.')} headingLevel="h3">
              <EmptyStateBody>
                {t('Deliveries appear when the subscription matches a notification.')}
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
                    const deliveryState =
                      DELIVERY_STATE[state ?? NotificationSubscriptionDeliveryState.UNSPECIFIED];
                    const lastHttpStatus = delivery.status?.lastHttpStatus ?? 0;
                    const lastError = delivery.status?.lastError;
                    return (
                      <Tr key={delivery.id}>
                        <Td dataLabel={t('State')}>
                          <ResourceStatusLabel
                            status={deliveryState.status}
                            text={deliveryState.label(t)}
                            isCompact
                          />
                        </Td>
                        <Td dataLabel={t('Attempts')}>{delivery.status?.attemptCount ?? 0}</Td>
                        <Td dataLabel={t('HTTP')}>{lastHttpStatus === 0 ? '—' : lastHttpStatus}</Td>
                        <Td dataLabel={t('Last error')}>
                          <TruncatedText content={lastError || undefined} maxCharsDisplayed={64} />
                        </Td>
                        <Td dataLabel={t('First failure')}>
                          <Timestamp value={delivery.status?.firstFailureTimestamp} />
                        </Td>
                        <Td dataLabel={t('Next attempt')}>
                          <Timestamp value={delivery.status?.nextAttemptTimestamp} />
                        </Td>
                      </Tr>
                    );
                  })}
                </Tbody>
              </Table>
              {deliveries.length >= DELIVERY_LIMIT ? (
                <Content component="small" className="pf-v6-u-text-color-subtle">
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
