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
  NotificationSeverity,
  NotificationState,
  Notifications,
} from '@osac/types';
import { NotificationScope } from '@osac/types';
import { useDeleteResource, useUpdateResource } from '@osac/ui-components/api/use-resource';
import {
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
import type { UserRole } from '@osac/ui-components/shellTypes';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import './NotificationDetailModal.css';

export const canDismiss = (notification: Notification, role: UserRole): boolean => {
  if (isInboxKind(notification.spec?.kind)) {
    return true;
  }
  return canDismissAnnouncement(role, notification.spec?.scope);
};

export const canDismissAnnouncement = (
  role: UserRole | undefined,
  scope: NotificationScope | undefined,
): boolean => {
  if (scope === NotificationScope.PLATFORM) {
    return role === 'admin';
  }
  if (scope === NotificationScope.TENANT) {
    return role === 'admin' || role === 'tenant-admin';
  }
  return false;
};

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
  const [actionError, setActionError] = useState<string>();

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
  const scope =
    spec?.scope === NotificationScope.PLATFORM
      ? t('Platform')
      : spec?.scope === NotificationScope.TENANT
        ? t('Tenant')
        : '—';

  const markState = async (state: NotificationState) => {
    setActionError(undefined);
    try {
      await updateResource.mutateAsync({
        object: { id: notification.id, spec: { state } },
        updateMask: { paths: ['spec.state'] },
      });
      addToast({
        title: state === NotificationState.READ ? t('Marked as read') : t('Marked as unread'),
        variant: 'success',
      });
      onClose();
    } catch (error) {
      setActionError(getErrorMessage(error));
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
            {actionError ? (
              <StackItem>
                <Alert variant="danger" title={t('Failed to update the notification')} isInline>
                  {actionError}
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
                    <DescriptionListDescription>
                      {spec?.state === NotificationState.UNREAD ? t('Unread') : t('Read')}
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
