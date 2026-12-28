import { useNavigate } from 'react-router-dom';
import {
  Button,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Modal,
  ModalBody,
  ModalFooter,
  ModalHeader,
  Stack,
  StackItem,
} from '@patternfly/react-core';
import type { TFunction } from 'i18next';

import {
  type Notification,
  NotificationKind,
  NotificationScope,
  NotificationSeverity,
  NotificationState,
} from '@osac/types';
import {
  isInboxKind,
  notificationResourcePath,
} from '@osac/ui-components/components/Notification/notifications';
import { severityStatus } from '@osac/ui-components/components/Notification/severity';
import { Timestamp } from '@osac/ui-components/components/Primitives/Timestamp';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import SeverityLabel from './SeverityLabel';
import { useNotificationRowActions } from './useNotificationRowActions';

import './NotificationDetailModal.css';

const resourceLinkText = (resourceKind: string | undefined, t: TFunction): string => {
  switch (resourceKind) {
    case 'cluster':
      return t('Open cluster');
    case 'computeInstance':
      return t('Open virtual machine');
    case 'bareMetalInstance':
      return t('Open bare metal instance');
    case 'subnet':
      return t('Open subnet');
    case 'virtualNetwork':
      return t('Open virtual network');
    case 'externalIp':
      return t('Open external IPs');
    default:
      return t('Open related resource');
  }
};

const detailModalIds = {
  title: 'notification-detail-modal-title',
} as const;

interface NotificationDetailModalProps {
  notification: Notification;
  onClose: () => void;
}

const NotificationDetailModal = ({ notification, onClose }: NotificationDetailModalProps) => {
  const { t } = useTranslation();
  const navigate = useNavigate();

  const {
    canDismiss,
    canMarkRead,
    canMarkUnread,
    markState,
    markStatePending,
    requestDismiss,
    dismissModal,
  } = useNotificationRowActions(notification, { onUpdated: onClose, onDismissed: onClose });

  const spec = notification.spec;
  const severity = spec?.severity ?? NotificationSeverity.UNSPECIFIED;
  const kind = spec?.kind ?? NotificationKind.UNSPECIFIED;
  const isInbox = isInboxKind(kind);
  const isAnnouncement = kind === NotificationKind.ANNOUNCEMENT;
  const resourcePath = notificationResourcePath(spec?.object);
  const resourceKind = spec?.object?.object?.case;
  const scopeLabel: Record<NotificationScope, string> = {
    [NotificationScope.UNSPECIFIED]: '—',
    [NotificationScope.PLATFORM]: t('Platform'),
    [NotificationScope.TENANT]: t('Tenant'),
  };
  const stateLabel: Record<NotificationState, string> = {
    [NotificationState.UNSPECIFIED]: t('Unspecified'),
    [NotificationState.UNREAD]: t('Unread'),
    [NotificationState.READ]: t('Read'),
  };
  const scope = spec?.scope === undefined ? '—' : scopeLabel[spec.scope];
  const state = spec?.state === undefined ? '—' : stateLabel[spec.state];

  return (
    <>
      <Modal variant="medium" isOpen onClose={onClose} aria-labelledby={detailModalIds.title}>
        <ModalHeader
          title={spec?.title}
          titleIconVariant={severityStatus[severity]}
          labelId={detailModalIds.title}
        />
        <ModalBody>
          <Stack hasGutter>
            {spec?.description ? (
              <StackItem>
                <p className="notification-description">{spec.description}</p>
              </StackItem>
            ) : null}
            <StackItem>
              <DescriptionList isCompact>
                <DescriptionListGroup>
                  <DescriptionListTerm>{t('Severity')}</DescriptionListTerm>
                  <DescriptionListDescription>
                    <SeverityLabel severity={spec?.severity} />
                  </DescriptionListDescription>
                </DescriptionListGroup>
                <DescriptionListGroup>
                  <DescriptionListTerm>{t('Source')}</DescriptionListTerm>
                  <DescriptionListDescription>
                    {spec?.source || (isAnnouncement ? t('Announcement') : '—')}
                  </DescriptionListDescription>
                </DescriptionListGroup>
                <DescriptionListGroup>
                  <DescriptionListTerm>{t('Created')}</DescriptionListTerm>
                  <DescriptionListDescription>
                    <Timestamp value={notification.metadata?.creationTimestamp} />
                  </DescriptionListDescription>
                </DescriptionListGroup>
                {isInbox ? (
                  <DescriptionListGroup>
                    <DescriptionListTerm>{t('State')}</DescriptionListTerm>
                    <DescriptionListDescription>{state}</DescriptionListDescription>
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
                      <Button
                        variant="link"
                        isInline
                        onClick={() => {
                          navigate(resourcePath);
                          onClose();
                        }}
                      >
                        {resourceLinkText(resourceKind, t)}
                      </Button>
                    </DescriptionListDescription>
                  </DescriptionListGroup>
                ) : null}
              </DescriptionList>
            </StackItem>
          </Stack>
        </ModalBody>
        <ModalFooter>
          {canMarkRead ? (
            <Button
              variant="secondary"
              isDisabled={markStatePending}
              isLoading={markStatePending}
              onClick={() => markState(NotificationState.READ)}
            >
              {t('Mark as read')}
            </Button>
          ) : null}
          {canMarkUnread ? (
            <Button
              variant="secondary"
              isDisabled={markStatePending}
              isLoading={markStatePending}
              onClick={() => markState(NotificationState.UNREAD)}
            >
              {t('Mark as unread')}
            </Button>
          ) : null}
          {canDismiss ? (
            <Button variant="danger" onClick={requestDismiss}>
              {t('Dismiss')}
            </Button>
          ) : null}
          <Button variant="link" onClick={onClose}>
            {t('Close')}
          </Button>
        </ModalFooter>
      </Modal>
      {dismissModal}
    </>
  );
};

export default NotificationDetailModal;
