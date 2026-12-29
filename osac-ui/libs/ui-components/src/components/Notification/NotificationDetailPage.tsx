import { useEffect, useRef } from 'react';
import { useNavigate, useParams } from 'react-router-dom';
import {
  Button,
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

import {
  type Notification,
  NotificationKind,
  NotificationScope,
  NotificationState,
  Notifications,
} from '@osac/types';
import { useGetResource } from '@osac/ui-components/api/use-resource';
import { notificationResourcePath } from '@osac/ui-components/components/Notification/notifications';
import SeverityLabel from '@osac/ui-components/components/Notification/SeverityLabel';
import { useNotificationRowActions } from '@osac/ui-components/components/Notification/useNotificationRowActions';
import { Timestamp } from '@osac/ui-components/components/Primitives/Timestamp';
import TruncatedText from '@osac/ui-components/components/Primitives/TruncatedText';
import { ResourceDetailHeader } from '@osac/ui-components/components/Resource/ResourceDetailHeader';
import ResourceDetailsPage from '@osac/ui-components/components/Resource/ResourceDetailsPage';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

/**
 * The detail view a notification click opens. Open marks the row read —
 * reading is implicit in looking — and the kebab on any row offers "Mark as
 * unread" to undo it. The description renders in the details card (Message
 * row); the page keeps no read-state chrome of its own.
 */
const NotificationDetails = ({ notification }: { notification: Notification }) => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const spec = notification.spec;
  const resourcePath = notificationResourcePath(spec?.object);
  const isAnnouncement = spec?.kind === NotificationKind.ANNOUNCEMENT;
  // Master announcements (no recipient) belong to every managing admin;
  // opening one must not mark it read for the whole audience.
  const isMaster = spec?.kind === NotificationKind.ANNOUNCEMENT && (spec?.recipientId ?? '') === '';
  // Explicit "seen" tracking, not an effect dependency on the spec: the
  // auto-mark fires once per notification id, never in a loop.
  const marked = useRef(false);
  const { canDelete, requestDelete, deleteModal, markState } = useNotificationRowActions(
    notification,
    { onDeleted: () => navigate('/notifications') },
  );

  useEffect(() => {
    if (marked.current) {
      return;
    }
    if (spec?.state === NotificationState.UNREAD && !isMaster) {
      marked.current = true;
      markState(NotificationState.READ);
    }
  }, [spec?.state, isMaster, markState]);

  const scopeLabel: Partial<Record<NotificationScope, string>> = {
    [NotificationScope.TENANT]: t('Tenant'),
    [NotificationScope.PLATFORM]: t('Platform'),
  };
  const scope = spec?.scope === undefined ? '—' : (scopeLabel[spec.scope] ?? '—');

  return (
    <>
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
                  parents={[{ to: '/notifications', label: t('Notifications') }]}
                  resourceName={<TruncatedText content={spec?.title} maxCharsDisplayed={48} />}
                  titleAddon={<SeverityLabel severity={spec?.severity} />}
                />
              </FlexItem>
              <FlexItem>
                {canDelete ? (
                  <Button variant="danger" onClick={requestDelete}>
                    {t('Delete')}
                  </Button>
                ) : null}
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
                <DescriptionListTerm>{t('Received')}</DescriptionListTerm>
                <DescriptionListDescription>
                  <Timestamp value={notification.metadata?.creationTimestamp} />
                </DescriptionListDescription>
              </DescriptionListGroup>
              {spec?.description ? (
                <DescriptionListGroup>
                  <DescriptionListTerm>{t('Message')}</DescriptionListTerm>
                  <DescriptionListDescription>
                    <span className="pf-v6-u-text-break-word">{spec.description}</span>
                  </DescriptionListDescription>
                </DescriptionListGroup>
              ) : null}
              {isAnnouncement ? (
                <DescriptionListGroup>
                  <DescriptionListTerm>{t('Scope')}</DescriptionListTerm>
                  <DescriptionListDescription>{scope}</DescriptionListDescription>
                </DescriptionListGroup>
              ) : null}
              {resourcePath ? (
                <DescriptionListGroup>
                  <DescriptionListTerm>{t('Resource')}</DescriptionListTerm>
                  <DescriptionListDescription>
                    <Button variant="link" isInline onClick={() => navigate(resourcePath)}>
                      {t('Open')}
                    </Button>
                  </DescriptionListDescription>
                </DescriptionListGroup>
              ) : null}
            </DescriptionList>
          </CardBody>
        </Card>
      </PageSection>
      {deleteModal}
    </>
  );
};

const NotificationDetailPage = () => {
  const { t } = useTranslation();
  const { id = '' } = useParams<{ id: string }>();
  const { data, isLoading, error, refetch } = useGetResource(Notifications, { id });
  const notification = data?.object;

  return (
    <ResourceDetailsPage
      isLoading={isLoading}
      error={error}
      found={!!notification}
      refetch={() => void refetch()}
      parentTo="/notifications"
      parentLabel={t('Notifications')}
      resourceLabel={t('notification')}
      cardCount={1}
    >
      {notification ? <NotificationDetails notification={notification} /> : null}
    </ResourceDetailsPage>
  );
};

export default NotificationDetailPage;
