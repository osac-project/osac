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
import { ANNOUNCEMENT_TYPE_BROADCAST } from '@osac/ui-components/api/v1/notifications';
import { useCreateResource } from '@osac/ui-components/api/use-resource';
import OsacForm from '@osac/ui-components/components/Form/OsacForm';
import TextAreaField from '@osac/ui-components/components/Form/base/TextAreaField';
import TextField from '@osac/ui-components/components/Form/base/TextField';
import { SelectField } from '@osac/ui-components/components/Form/SelectField';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

interface SendBroadcastDialogProps {
  onClose: () => void;
  onSent: () => void;
}

interface SendBroadcastValues {
  title: string;
  severity: NotificationSeverity;
  message: string;
}

const SendBroadcastDialog = ({ onClose, onSent }: SendBroadcastDialogProps) => {
  const { t } = useTranslation();
  const { addToast } = useToast();
  const createNotification = useCreateResource(Notifications);

  const validationSchema = useMemo(
    () =>
      Yup.object({
        title: Yup.string().trim().required(t('Title is required')),
        severity: Yup.number().required(t('Severity is required')),
        message: Yup.string().trim().required(t('Message is required')),
      }),
    [t],
  );

  const initialValues: SendBroadcastValues = {
    title: '',
    severity: NotificationSeverity.WARNING,
    message: '',
  };

  const severityOptions = useMemo(
    () => [
      { value: NotificationSeverity.INFO, label: t('Info') },
      { value: NotificationSeverity.WARNING, label: t('Warning') },
      { value: NotificationSeverity.CRITICAL, label: t('Critical') },
    ],
    [t],
  );

  return (
    <Modal
      variant={ModalVariant.medium}
      isOpen
      onClose={onClose}
      aria-label={t('Send broadcast')}
    >
      <Formik<SendBroadcastValues>
        initialValues={initialValues}
        validationSchema={validationSchema}
        onSubmit={async (values) => {
          try {
            await createNotification.mutateAsync({
              object: {
                metadata: { name: `broadcast-${Date.now().toString(36)}` },
                spec: {
                  kind: NotificationKind.ANNOUNCEMENT,
                  severity: values.severity,
                  type: ANNOUNCEMENT_TYPE_BROADCAST,
                  scope: NotificationScope.PLATFORM,
                  title: values.title.trim(),
                  description: values.message.trim(),
                },
              },
            });
            addToast({ title: t('Broadcast sent'), variant: 'success' });
            onSent();
          } catch {
            // The mutation error is rendered between the form and the footer.
          }
        }}
      >
        {({ isSubmitting, isValid, submitForm }) => (
          <>
            <ModalHeader title={t('Send broadcast')} />
            <ModalBody>
              <Stack hasGutter>
                <StackItem>
                  <Content component="p">
                    {t(
                      'Send a maintenance or system alert to every persona’s in-console inbox.',
                    )}
                  </Content>
                </StackItem>
                <StackItem>
                  <OsacForm>
                    <TextField
                      name="title"
                      label={t('Title')}
                      fieldId="broadcast-title"
                      isRequired
                    />
                    <SelectField
                      name="severity"
                      label={t('Severity')}
                      fieldId="broadcast-severity"
                      options={severityOptions}
                      isRequired
                    />
                    <TextAreaField
                      name="message"
                      label={t('Message')}
                      fieldId="broadcast-message"
                      isRequired
                      rows={5}
                      helperText={t('Describe impact, window, and any required tenant action.')}
                    />
                  </OsacForm>
                </StackItem>
                {createNotification.error ? (
                  <StackItem>
                    <Alert variant="danger" isInline title={t('Failed to send the broadcast')}>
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
                isDisabled={!isValid || isSubmitting || createNotification.isPending}
                isLoading={isSubmitting || createNotification.isPending}
              >
                {t('Broadcast to all tenants')}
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

export default SendBroadcastDialog;
