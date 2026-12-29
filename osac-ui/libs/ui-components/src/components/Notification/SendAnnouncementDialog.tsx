import { useMemo } from 'react';
import {
  Alert,
  Button,
  Content,
  Modal,
  ModalBody,
  ModalFooter,
  ModalHeader,
  ModalVariant,
  Stack,
  StackItem,
} from '@patternfly/react-core';
import { Formik } from 'formik';
import * as Yup from 'yup';

import {
  NotificationKind,
  NotificationScope,
  NotificationSeverity,
  Notifications,
} from '@osac/types';
import { useCreateResource } from '@osac/ui-components/api/use-resource';
import TextAreaField from '@osac/ui-components/components/Form/base/TextAreaField';
import TextField from '@osac/ui-components/components/Form/base/TextField';
import OsacForm from '@osac/ui-components/components/Form/OsacForm';
import { SelectField } from '@osac/ui-components/components/Form/SelectField';
import { ANNOUNCEMENT_TYPE_BROADCAST } from '@osac/ui-components/components/Notification/notifications';
import {
  selectableSeverities,
  severityText,
} from '@osac/ui-components/components/Notification/inbox/SeverityLabel';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

interface SendAnnouncementDialogProps {
  scope: NotificationScope;
  onClose: () => void;
}

interface SendAnnouncementValues {
  title: string;
  severity: NotificationSeverity;
  message: string;
}

const SendAnnouncementDialog = ({ scope, onClose }: SendAnnouncementDialogProps) => {
  const { t } = useTranslation();
  const { addToast } = useToast();
  const createNotification = useCreateResource(Notifications);
  const isPlatform = scope === NotificationScope.PLATFORM;

  const validationSchema = useMemo(
    () =>
      Yup.object({
        title: Yup.string().required(t('Title is required')),
        severity: Yup.number().required(t('Severity is required')),
        message: Yup.string(),
      }),
    [t],
  );

  const initialValues: SendAnnouncementValues = {
    title: '',
    severity: NotificationSeverity.WARNING,
    message: '',
  };

  const severityOptions = useMemo(
    () =>
      selectableSeverities.map((severity) => ({
        value: severity,
        label: severityText(severity, t),
      })),
    [t],
  );

  return (
    <Modal
      variant={ModalVariant.medium}
      isOpen
      onClose={onClose}
      aria-label={t('Send announcement')}
    >
      <Formik<SendAnnouncementValues>
        initialValues={initialValues}
        validationSchema={validationSchema}
        onSubmit={async (values) => {
          try {
            await createNotification.mutateAsync({
              object: {
                metadata: { name: `announcement-${crypto.randomUUID()}` },
                spec: {
                  kind: NotificationKind.ANNOUNCEMENT,
                  severity: values.severity,
                  type: ANNOUNCEMENT_TYPE_BROADCAST,
                  scope,
                  title: values.title,
                  description: values.message,
                },
              },
            });
            addToast({ title: t('Announcement sent'), variant: 'success' });
            onClose();
          } catch {
            // The mutation error is rendered between the form and the footer.
          }
        }}
      >
        {({ isSubmitting, isValid, submitForm }) => (
          <>
            <ModalHeader title={t('Send announcement')} />
            <ModalBody>
              <Stack hasGutter>
                <StackItem>
                  <Content component="p">
                    {isPlatform
                      ? t('Publish one shared announcement for every tenant console.')
                      : t('Publish one shared announcement for this tenant console.')}
                  </Content>
                </StackItem>
                <StackItem>
                  <OsacForm>
                    <TextField
                      name="title"
                      label={t('Title')}
                      fieldId="announcement-title"
                      isRequired
                    />
                    <SelectField
                      name="severity"
                      label={t('Severity')}
                      fieldId="announcement-severity"
                      options={severityOptions}
                      isRequired
                    />
                    <TextAreaField
                      name="message"
                      label={t('Message')}
                      fieldId="announcement-message"
                      rows={5}
                      placeholder={t('Describe impact, window, and any required tenant action.')}
                    />
                  </OsacForm>
                </StackItem>
                {createNotification.error ? (
                  <StackItem>
                    <Alert variant="danger" isInline title={t('Failed to send the announcement')}>
                      {getErrorMessage(createNotification.error)}
                    </Alert>
                  </StackItem>
                ) : null}
              </Stack>
            </ModalBody>
            <ModalFooter>
              <Button
                variant="primary"
                onClick={() => void submitForm()}
                isDisabled={!isValid || isSubmitting}
                isLoading={isSubmitting}
              >
                {isPlatform ? t('Announcement to all tenants') : t('Announcement')}
              </Button>
              <Button variant="link" onClick={onClose} isDisabled={isSubmitting}>
                {t('Cancel')}
              </Button>
            </ModalFooter>
          </>
        )}
      </Formik>
    </Modal>
  );
};

export default SendAnnouncementDialog;
