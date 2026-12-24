import { useMemo } from 'react';
import {
  Alert,
  Button,
  ExpandableSection,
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

import { subscriptionSummary, subscriptionValuesFromFilter } from './CreateWizard/utils';
import { MAX_FILTER_LENGTH, filterSyntaxError, isValidWebhookUrl } from './webhookUrl';

interface EditSubscriptionDialogProps {
  subscription: NotificationSubscription;
  onClose: () => void;
}

const EditSubscriptionDialog = ({ subscription, onClose }: EditSubscriptionDialogProps) => {
  const { t } = useTranslation();
  const { addToast } = useToast();
  const updateSubscription = useUpdateResource(NotificationSubscriptions);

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

  const channel = subscription.spec?.channel;
  const storedFilter = subscription.spec?.filter;
  if (!channel || storedFilter === undefined) {
    // The server contract stores a spec/channel on every subscription; a
    // missing one is a bug, not a state to paper over.
    throw new Error('notification subscription is missing its spec/channel');
  }

  const initialValues = {
    target: channel.target,
    filter: storedFilter,
  };

  return (
    <Modal
      variant={ModalVariant.medium}
      isOpen
      onClose={onClose}
      aria-label={t('Edit notification preference')}
    >
      <Formik
        initialValues={initialValues}
        validationSchema={validationSchema}
        onSubmit={async (values) => {
          // channel.type travels with the update object because the server
          // validates the mask; only changed spec props are sent.
          const spec: { channel?: { type: typeof channel.type; target: string }; filter?: string } =
            {};
          if (values.target !== channel.target) {
            spec.channel = { type: channel.type, target: values.target };
          }
          if (values.filter !== storedFilter) {
            spec.filter = values.filter;
          }
          try {
            await updateSubscription.mutateAsync({
              object: {
                id: subscription.id,
                spec,
              },
            });
            addToast({ title: t('Notification preference updated'), variant: 'success' });
            onClose();
          } catch {
            // The mutation error is rendered between the form and the footer.
          }
        }}
      >
        {({ values, isSubmitting, isValid, submitForm }) => {
          // An unchanged Save would send an empty spec and an empty update
          // mask; require an actual change before submitting.
          const hasChanges = values.target !== channel.target || values.filter !== storedFilter;
          return (
            <>
              <ModalHeader title={t('Edit notification preference')} />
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
                      <ExpandableSection toggleText={t('Filter (CEL)')}>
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
                      </ExpandableSection>
                    </OsacForm>
                  </StackItem>
                  <StackItem>
                    {subscriptionSummary(subscriptionValuesFromFilter(values.filter), t)}
                  </StackItem>
                  {updateSubscription.error ? (
                    <StackItem>
                      <Alert
                        variant="danger"
                        isInline
                        title={t('Failed to update the notification preference')}
                      >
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
                  isDisabled={!isValid || !hasChanges || isSubmitting}
                  isLoading={isSubmitting}
                >
                  {t('Save')}
                </Button>
                <Button variant="link" onClick={onClose} isDisabled={isSubmitting}>
                  {t('Cancel')}
                </Button>
              </ModalFooter>
            </>
          );
        }}
      </Formik>
    </Modal>
  );
};

export default EditSubscriptionDialog;
