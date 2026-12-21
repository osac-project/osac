import { useState } from 'react';
import { useNavigate } from 'react-router-dom';
import {
  Alert,
  Button,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Label,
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
  Notifications,
} from '@osac/types';
import { useDeleteResource, useUpdateResource } from '@osac/ui-components/api/use-resource';
import {
  canDismiss,
  isInboxKind,
  notificationResourcePath,
} from '@osac/ui-components/components/Notification/notifications';
import {
  severityPresentation,
  severityText,
} from '@osac/ui-components/components/Notification/severity';
import { Timestamp } from '@osac/ui-components/components/Primitives/Timestamp';
import DeleteResourceModal from '@osac/ui-components/components/Resource/DeleteResourceModal';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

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
  const { role } = useSession();
  const { addToast } = useToast();
  const navigate = useNavigate();
  const [confirmDismiss, setConfirmDismiss] = useState(false);

  const updateResource = useUpdateResource(Notifications);
  const deleteResource = useDeleteResource(Notifications);

  const spec = notification.spec;
  const severity = spec?.severity ?? NotificationSeverity.UNSPECIFIED;
  const kind = spec?.kind ?? NotificationKind.UNSPECIFIED;
  const presentation = severityPresentation[severity];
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
  const markState = async (state: NotificationState) => {
    try {
      await updateResource.mutateAsync({
        object: { id: notification.id, spec: { state } },
      });
      addToast({
        title: state === NotificationState.READ ? t('Marked as read') : t('Marked as unread'),
        variant: 'success',
      });
      onClose();
    } catch {
      // Surfaced via updateResource.error in the alert below.
    }
  };

  return (
    <>
      <Modal variant="medium" isOpen onClose={onClose} aria-labelledby={detailModalIds.title}>
        <ModalHeader
          title={spec?.title || t('Notification')}
          titleIconVariant={presentation.iconStatus}
          labelId={detailModalIds.title}
        />
        <ModalBody>
          <Stack hasGutter>
            {updateResource.error ? (
              <StackItem>
                <Alert variant="danger" title={t('Failed to update the notification')} isInline>
                  {getErrorMessage(updateResource.error)}
                </Alert>
              </StackItem>
            ) : null}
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
                    <Label color={presentation.color} isCompact>
                      {severityText(severity, t)}
                    </Label>
                  </DescriptionListDescription>
                </DescriptionListGroup>
                <DescriptionListGroup>
                  <DescriptionListTerm>{t('Type')}</DescriptionListTerm>
                  <DescriptionListDescription>{spec?.type || '—'}</DescriptionListDescription>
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
          {isInbox && spec?.state === NotificationState.UNREAD ? (
            <Button
              variant="secondary"
              isDisabled={updateResource.isPending}
              isLoading={updateResource.isPending}
              onClick={() => markState(NotificationState.READ)}
            >
              {t('Mark as read')}
            </Button>
          ) : null}
          {isInbox && spec?.state === NotificationState.READ ? (
            <Button
              variant="secondary"
              isDisabled={updateResource.isPending}
              isLoading={updateResource.isPending}
              onClick={() => markState(NotificationState.UNREAD)}
            >
              {t('Mark as unread')}
            </Button>
          ) : null}
          {canDismiss(notification, role) ? (
            <Button variant="danger" onClick={() => setConfirmDismiss(true)}>
              {t('Dismiss')}
            </Button>
          ) : null}
          <Button variant="link" onClick={onClose}>
            {t('Close')}
          </Button>
        </ModalFooter>
      </Modal>
      {confirmDismiss ? (
        <DeleteResourceModal
          resourceName={spec?.title ?? notification.id}
          label={
            isAnnouncement
              ? t(
                  'This deletes the announcement for everyone in its audience. This cannot be undone.',
                )
              : t('This removes the notification from your inbox.')
          }
          errorLabel={t('Failed to dismiss the notification')}
          title={t('Dismiss notification?')}
          confirmLabel={t('Dismiss')}
          mutation={deleteResource}
          variables={{ id: notification.id }}
          onClose={() => setConfirmDismiss(false)}
          onSuccess={() => {
            addToast({ title: t('Notification dismissed'), variant: 'success' });
            onClose();
          }}
        />
      ) : null}
    </>
  );
};

export default NotificationDetailModal;
