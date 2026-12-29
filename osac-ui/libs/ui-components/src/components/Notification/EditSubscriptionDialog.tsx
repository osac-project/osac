import { useMemo } from 'react';
import {
  Alert,
  Button,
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

import { type NotificationSubscription, NotificationSubscriptions } from '@osac/types';
import { useUpdateResource } from '@osac/ui-components/api/use-resource';
import TextAreaField from '@osac/ui-components/components/Form/base/TextAreaField';
import TextField from '@osac/ui-components/components/Form/base/TextField';
import OsacForm from '@osac/ui-components/components/Form/OsacForm';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import { MAX_FILTER_LENGTH, filterSyntaxError, isValidWebhookUrl } from './webhookUrl';

interface EditSubscriptionDialogProps {
  subscription: NotificationSubscription;
  onClose: () => void;
}

const EditSubscriptionDialog = ({ subscription, onClose }: EditSubscriptionDialogProps) => {
  const { t } = useTranslation();
  const { addToast } = useToast();
  const updateSubscription = useUpdateResource(NotificationSubscriptions);

  // The server compiles the CEL filter at save; the structural check below
  // only catches truncated or garbled input before the round-trip, and
  // semantic errors still come back with the submit and render verbatim.
  const validationSchema = useMemo(
    () =>
      Yup.object({
        target: Yup.string()
          .required(t('Webhook URL is required'))
          .test('https-url', t('Enter a valid https URL.'), isValidWebhookUrl),
        filter: Yup.string()
          .trim()
          .required(t('Filter is required'))
          .max(MAX_FILTER_LENGTH, ({ max }) =>
            t('Filter must be at most {{max}} characters.', { max }),
          )
          .test(
            'cel-syntax',
            t('Check the filter syntax. It must be a valid CEL expression.'),
            (value) => !value || !filterSyntaxError(value),
          ),
      }),
    [t],
  );

  const initialValues = {
    target: subscription.spec?.channel?.target,
    filter: subscription.spec?.filter,
  };

  return (
    <Modal
      variant={ModalVariant.medium}
      isOpen
      onClose={onClose}
      aria-label={t('Edit notification subscriptions')}
    >
      <Formik
        initialValues={initialValues}
        validationSchema={validationSchema}
        onSubmit={async (values) => {
          // The dialog edits the destination and the filter only; channel.type
          // never travels with the update.
          try {
            await updateSubscription.mutateAsync({
              object: {
                id: subscription.id,
                spec: {
                  channel: { target: values.target },
                  filter: values.filter,
                },
              },
            });
            addToast({ title: t('Subscription updated'), variant: 'success' });
            onClose();
          } catch {
            // The mutation error is rendered between the form and the footer.
          }
        }}
      >
        {({ isSubmitting, isValid, dirty, submitForm }) => (
          <>
            <ModalHeader title={t('Edit notification subscriptions')} />
            <ModalBody>
              <Stack hasGutter>
                <StackItem>
                  <OsacForm>
                    <TextField
                      name="target"
                      label={t('Webhook URL')}
                      fieldId="edit-subscription-target"
                      isRequired
                      helperText={t('An https endpoint that receives the webhook POST.')}
                    />
                    <TextAreaField
                      name="filter"
                      label={t('Filter (CEL)')}
                      fieldId="edit-subscription-filter"
                      isRequired
                      rows={4}
                      helperText={t(
                        'CEL expression over a notification, for example this.spec.severity in [2, 3].',
                      )}
                    />
                  </OsacForm>
                </StackItem>
                {updateSubscription.error ? (
                  <StackItem>
                    <Alert variant="danger" isInline title={t('Failed to update the subscription')}>
                      {getErrorMessage(updateSubscription.error)}
                    </Alert>
                  </StackItem>
                ) : null}
              </Stack>
            </ModalBody>
            <ModalFooter>
              <Button
                variant="primary"
                onClick={() => void submitForm()}
                isDisabled={!isValid || !dirty || isSubmitting}
                isLoading={isSubmitting}
              >
                {t('Save')}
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

export default EditSubscriptionDialog;
