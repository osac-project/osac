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
import ExclamationCircleIcon from '@patternfly/react-icons/dist/esm/icons/exclamation-circle-icon';
import InfoCircleIcon from '@patternfly/react-icons/dist/esm/icons/info-circle-icon';
import WarningTriangleIcon from '@patternfly/react-icons/dist/esm/icons/warning-triangle-icon';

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
  announcementScopeLabel,
  notificationResourcePath,
} from '@osac/ui-components/api/v1/notifications';
import { severityPresentation } from '@osac/ui-components/components/Notification/severity';
import { Timestamp } from '@osac/ui-components/components/Primitives/Timestamp';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import type { UserRole } from '@osac/ui-components/shellTypes';
import { getErrorMessage } from '@osac/ui-components/utils/error';

export const SEVERITY_ICON = {
  [NotificationSeverity.UNSPECIFIED]: InfoCircleIcon,
  [NotificationSeverity.INFO]: InfoCircleIcon,
  [NotificationSeverity.WARNING]: WarningTriangleIcon,
  [NotificationSeverity.CRITICAL]: ExclamationCircleIcon,
} as const;

export const canDismiss = (notification: Notification, role: UserRole): boolean => {
  if (notification.spec?.kind === NotificationKind.EVENT) {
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

const RESOURCE_KIND_LABEL: Record<string, string> = {
  cluster: 'cluster',
  computeInstance: 'virtual machine',
  bareMetalInstance: 'bare metal instance',
  subnet: 'subnet',
  virtualNetwork: 'virtual network',
  externalIp: 'external IP',
};

const detailModalIds = {
  title: 'notification-detail-modal-title',
  dismissConfirmTitle: 'notification-dismiss-confirm-title',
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
  const [dismissError, setDismissError] = useState<string>();

  const updateResource = useUpdateResource(Notifications);
  const deleteResource = useDeleteResource(Notifications);

  const spec = notification.spec;
  const severity = spec?.severity ?? NotificationSeverity.UNSPECIFIED;
  const kind = spec?.kind ?? NotificationKind.UNSPECIFIED;
  const presentation = severityPresentation[severity];
  const isInbox = kind === NotificationKind.EVENT;
  const isAnnouncement = kind === NotificationKind.ANNOUNCEMENT;
  const resourcePath = notificationResourcePath(spec?.object);
  const resourceKind = spec?.object?.object?.case;
  const scope = announcementScopeLabel(spec?.scope);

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

  const dismiss = async () => {
    setDismissError(undefined);
    try {
      await deleteResource.mutateAsync({ id: notification.id });
      addToast({ title: t('Notification dismissed'), variant: 'success' });
      setConfirmDismiss(false);
      onClose();
    } catch (error) {
      setDismissError(getErrorMessage(error));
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
                <p style={{ whiteSpace: 'pre-wrap' }}>{spec.description}</p>
              </StackItem>
            ) : null}
            <StackItem>
              <DescriptionList isCompact>
                <DescriptionListGroup>
                  <DescriptionListTerm>{t('Severity')}</DescriptionListTerm>
                  <DescriptionListDescription>
                    <Label color={presentation.color} isCompact>
                      {t(presentation.labelKey)}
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
                    <DescriptionListDescription>
                      {scope === 'platform'
                        ? t('Platform')
                        : scope === 'tenant'
                          ? t('Tenant')
                          : '—'}
                    </DescriptionListDescription>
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
                        {t('Open {{kind}}', {
                          kind:
                            (resourceKind && RESOURCE_KIND_LABEL[resourceKind]) ??
                            t('related resource'),
                        })}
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
        <Modal
          variant="small"
          isOpen
          onClose={deleteResource.isPending ? undefined : () => setConfirmDismiss(false)}
          aria-labelledby={detailModalIds.dismissConfirmTitle}
        >
          <ModalHeader
            title={t('Dismiss notification?')}
            titleIconVariant="warning"
            labelId={detailModalIds.dismissConfirmTitle}
          />
          <ModalBody>
            <Stack hasGutter>
              <StackItem>
                <p>{t('Dismiss this notification? It will be removed from your inbox.')}</p>
              </StackItem>
              {dismissError ? (
                <StackItem>
                  <Alert variant="danger" title={t('Failed to dismiss the notification')} isInline>
                    {dismissError}
                  </Alert>
                </StackItem>
              ) : null}
            </Stack>
          </ModalBody>
          <ModalFooter>
            <Button
              variant="danger"
              isDisabled={deleteResource.isPending}
              isLoading={deleteResource.isPending}
              onClick={dismiss}
            >
              {t('Dismiss')}
            </Button>
            <Button
              variant="link"
              isDisabled={deleteResource.isPending}
              onClick={() => setConfirmDismiss(false)}
            >
              {t('Cancel')}
            </Button>
          </ModalFooter>
        </Modal>
      ) : null}
    </>
  );
};

export default NotificationDetailModal;
